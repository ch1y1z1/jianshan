package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

type cullFlag int8

const (
	flagNone     cullFlag = 0
	flagPicked   cullFlag = 1
	flagRejected cullFlag = -1
)

type photoCull struct {
	Flag    cullFlag `json:"flag,omitempty"`
	Rating  uint8    `json:"rating,omitempty"`
	Updated int64    `json:"updated,omitempty"`
}

func (c photoCull) isZero() bool {
	return c.Flag == flagNone && c.Rating == 0
}

type folderCullRecord struct {
	Version int                  `json:"version"`
	Dir     string               `json:"dir"`
	Updated int64                `json:"updated"`
	Items   map[string]photoCull `json:"items"`
}

const cullStoreDebounce = 250 * time.Millisecond

type pendingCull struct {
	dir   string
	seq   uint64
	items map[string]photoCull
}

// cullStore persists per-folder photo flags and 1-5 star ratings inside the
// app's user-data directory as one atomic JSON shard per folder. This avoids
// polluting photo folders (works on read-only SD cards), keeps folder open
// O(folder size) regardless of total library history, requires zero CGO, and
// guarantees crash-safe writes via temp-file + fsync + atomic rename.
//
// Lock order: writeMu -> mu (never reversed). ScheduleSave only acquires mu so
// the UI thread never blocks on disk I/O; Flush and Load serialize via writeMu.
type cullStore struct {
	dir string

	writeMu     sync.Mutex
	lastWritten map[string]uint64

	mu      sync.Mutex
	seq     uint64
	pending map[string]pendingCull
	timer   *time.Timer
}

func newCullStore(baseDir string) *cullStore {
	return &cullStore{
		dir:         baseDir,
		lastWritten: make(map[string]uint64),
	}
}

func canonicalFolderKey(dir string) string {
	clean := filepath.Clean(dir)
	if runtime.GOOS == "windows" {
		clean = strings.ToLower(clean)
	}
	return clean
}

func (s *cullStore) shardPath(folderDir string) string {
	sum := sha256.Sum256([]byte(canonicalFolderKey(folderDir)))
	return filepath.Join(s.dir, hex.EncodeToString(sum[:12])+".json")
}

// Load reads saved culling marks for folderDir. Missing or damaged files
// degrade cleanly to an empty map without surfacing errors to the user.
func (s *cullStore) Load(folderDir string) map[string]photoCull {
	if s == nil || s.dir == "" || folderDir == "" {
		return nil
	}
	key := canonicalFolderKey(folderDir)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.Lock()
	if p, ok := s.pending[key]; ok {
		snap := maps.Clone(p.items)
		s.mu.Unlock()
		return snap
	}
	s.mu.Unlock()

	data, err := os.ReadFile(s.shardPath(folderDir))
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("无法读取选片记录：%v", err)
		}
		return nil
	}
	var rec folderCullRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		log.Printf("无法解析选片记录：%v", err)
		return nil
	}
	if len(rec.Items) == 0 {
		return nil
	}
	cleaned := make(map[string]photoCull, len(rec.Items))
	for name, mark := range rec.Items {
		if mark.Flag != flagPicked && mark.Flag != flagRejected {
			mark.Flag = flagNone
		}
		if mark.Rating > 5 {
			mark.Rating = 5
		}
		if !mark.isZero() {
			cleaned[name] = mark
		}
	}
	return cleaned
}

// ScheduleSave queues a debounced atomic write for folderDir. Rapid keystrokes
// coalesce into a single disk write without blocking the UI thread.
func (s *cullStore) ScheduleSave(folderDir string, items map[string]photoCull) {
	if s == nil || s.dir == "" || folderDir == "" {
		return
	}
	key := canonicalFolderKey(folderDir)
	snap := maps.Clone(items)
	s.mu.Lock()
	s.seq++
	if s.pending == nil {
		s.pending = make(map[string]pendingCull)
	}
	s.pending[key] = pendingCull{
		dir:   folderDir,
		seq:   s.seq,
		items: snap,
	}
	if s.timer != nil {
		s.timer.Reset(cullStoreDebounce)
	} else {
		s.timer = time.AfterFunc(cullStoreDebounce, func() {
			s.Flush()
		})
	}
	s.mu.Unlock()
}

// Flush immediately persists any pending debounced marks (safe to call on
// folder switch, window close, or in tests).
func (s *cullStore) Flush() {
	if s == nil || s.dir == "" {
		return
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.Lock()
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	batch := s.pending
	s.pending = nil
	s.mu.Unlock()

	for _, p := range batch {
		if p.dir != "" {
			s.writeLocked(p.dir, p.seq, p.items)
		}
	}
}

func (s *cullStore) writeLocked(folderDir string, seq uint64, items map[string]photoCull) {
	key := canonicalFolderKey(folderDir)
	if seq > 0 && seq < s.lastWritten[key] {
		return
	}
	target := s.shardPath(folderDir)
	if len(items) == 0 {
		if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
			log.Printf("无法清理空选片记录：%v", err)
			return
		}
		s.lastWritten[key] = seq
		return
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		log.Printf("无法创建选片记录目录：%v", err)
		return
	}
	rec := folderCullRecord{
		Version: 1,
		Dir:     filepath.Clean(folderDir),
		Updated: time.Now().Unix(),
		Items:   items,
	}
	data, err := json.Marshal(rec)
	if err != nil {
		log.Printf("无法序列化选片记录：%v", err)
		return
	}
	tmpFile, err := os.CreateTemp(s.dir, ".cull-*.tmp")
	if err != nil {
		log.Printf("无法创建选片临时文件：%v", err)
		return
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		log.Printf("无法写入选片临时文件：%v", err)
		return
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		log.Printf("无法同步选片临时文件：%v", err)
		return
	}
	if err := tmpFile.Close(); err != nil {
		log.Printf("无法关闭选片临时文件：%v", err)
		return
	}
	if err := os.Rename(tmpPath, target); err != nil {
		log.Printf("无法替换选片记录文件：%v", err)
		return
	}
	cleanupTmp = false
	s.lastWritten[key] = seq
}
