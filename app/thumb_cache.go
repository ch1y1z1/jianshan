package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	thumbDiskCacheMaxBytes   int64 = 256 << 20
	thumbDiskCachePruneEvery int64 = 128
)

type thumbWriteJob struct {
	key  string
	data []byte
	gen  uint64
}

// thumbDiskCache stores already-oriented, grid-sized (~15-25 KiB) JPEG
// thumbnails under the OS cache directory (<PathCache>/thumbs). Reopening a
// large RAW/SD-card folder or scrolling back after eviction serves thumbnails
// from local SSD with zero RAW container parsing or full-image decoding.
type thumbDiskCache struct {
	dir        string
	maxBytes   int64
	mu         sync.Mutex
	writes     chan thumbWriteJob
	writeCount atomic.Int64
	clearGen   atomic.Uint64
}

var (
	globalThumbCacheMu sync.RWMutex
	globalThumbCache   *thumbDiskCache
)

func initThumbDiskCache(dir string) {
	if dir == "" {
		return
	}
	c := newThumbDiskCache(dir, thumbDiskCacheMaxBytes)
	globalThumbCacheMu.Lock()
	globalThumbCache = c
	globalThumbCacheMu.Unlock()
}

func currentThumbDiskCache() *thumbDiskCache {
	globalThumbCacheMu.RLock()
	c := globalThumbCache
	globalThumbCacheMu.RUnlock()
	return c
}

func newThumbDiskCache(dir string, maxBytes int64) *thumbDiskCache {
	if maxBytes <= 0 {
		maxBytes = thumbDiskCacheMaxBytes
	}
	c := &thumbDiskCache{
		dir:      dir,
		maxBytes: maxBytes,
		writes:   make(chan thumbWriteJob, 64),
	}
	go c.writeLoop()
	return c
}

func thumbCacheKey(path string, size, modNano int64, edge int) string {
	if path == "" || size <= 0 || modNano == 0 || edge <= 0 {
		return ""
	}
	h := sha256.New()
	_, _ = h.Write([]byte(canonicalFolderKey(filepath.Dir(path))))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(filepath.Base(path)))
	_, _ = h.Write([]byte{0})
	var num [64]byte
	b := strconv.AppendInt(num[:0], size, 10)
	b = append(b, ':')
	b = strconv.AppendInt(b, modNano, 10)
	b = append(b, ':')
	b = strconv.AppendInt(b, int64(edge), 10)
	_, _ = h.Write(b)
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:12]) + ".jpg"
}

func (c *thumbDiskCache) pathFor(key string) string {
	return filepath.Join(c.dir, key)
}

func (c *thumbDiskCache) Get(key string) ([]byte, bool) {
	if c == nil || c.dir == "" || key == "" {
		return nil, false
	}
	data, err := os.ReadFile(c.pathFor(key))
	if err != nil || len(data) < 16 || data[0] != 0xff || data[1] != 0xd8 {
		return nil, false
	}
	return data, true
}

// PutAsync enqueues a non-blocking atomic write for a compressed thumbnail.
// If the writer queue is temporarily full, the write is dropped rather than
// stalling decode workers.
func (c *thumbDiskCache) PutAsync(key string, data []byte) {
	if c == nil || c.dir == "" || key == "" || len(data) < 16 || len(data) > 512<<10 {
		return
	}
	gen := c.clearGen.Load()
	select {
	case c.writes <- thumbWriteJob{key: key, data: data, gen: gen}:
	default:
	}
}

func (c *thumbDiskCache) writeLoop() {
	for job := range c.writes {
		c.writeOne(job)
	}
}

func (c *thumbDiskCache) writeOne(job thumbWriteJob) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if job.gen != c.clearGen.Load() {
		return
	}
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return
	}
	target := c.pathFor(job.key)
	tmp, err := os.CreateTemp(c.dir, ".th-*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(job.data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	// Prune on the first write of a session as well as every 128 writes so
	// repeated short sessions never let disk cache exceed maxBytes.
	if (c.writeCount.Add(1)-1)%thumbDiskCachePruneEvery == 0 {
		c.pruneLocked()
	}
}

func (c *thumbDiskCache) pruneLocked() {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	type item struct {
		path string
		size int64
		mod  int64
	}
	var items []item
	var total int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jpg") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		sz := info.Size()
		total += sz
		items = append(items, item{
			path: filepath.Join(c.dir, e.Name()),
			size: sz,
			mod:  info.ModTime().UnixNano(),
		})
	}
	if total <= c.maxBytes {
		return
	}
	slices.SortFunc(items, func(a, b item) int {
		if a.mod < b.mod {
			return -1
		}
		if a.mod > b.mod {
			return 1
		}
		return 0
	})
	goal := c.maxBytes * 80 / 100
	for _, it := range items {
		if total <= goal {
			break
		}
		if os.Remove(it.path) == nil {
			total -= it.size
		}
	}
}

func (c *thumbDiskCache) Clear() {
	if c == nil || c.dir == "" {
		return
	}
	c.clearGen.Add(1)
	c.drainQueuedWrites()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removeFilesLocked()
}

// ClearAsync bumps clearGen immediately so in-flight writes from before the
// clear are dropped, and removes cached files off the UI thread so clearing a
// full 256 MiB cache never stalls the interface.
func (c *thumbDiskCache) ClearAsync() {
	if c == nil || c.dir == "" {
		return
	}
	c.clearGen.Add(1)
	c.drainQueuedWrites()
	go func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.removeFilesLocked()
	}()
}

func (c *thumbDiskCache) drainQueuedWrites() {
	for {
		select {
		case <-c.writes:
		default:
			return
		}
	}
}

func (c *thumbDiskCache) removeFilesLocked() {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() && (strings.HasSuffix(e.Name(), ".jpg") || strings.HasSuffix(e.Name(), ".tmp")) {
			_ = os.Remove(filepath.Join(c.dir, e.Name()))
		}
	}
}
