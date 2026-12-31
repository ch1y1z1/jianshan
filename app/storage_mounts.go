package main

import (
	"bufio"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

type storageVolume struct {
	Path      string
	Label     string
	UUID      string
	Primary   bool
	Removable bool
	ReadOnly  bool
}

func isExistingDir(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// unescapeMountField decodes octal escapes used by Linux /proc/mounts and
// /proc/self/mountinfo (e.g. \040 for space).
func unescapeMountField(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && isOctal(s[i+1]) && isOctal(s[i+2]) && isOctal(s[i+3]) {
			v := (s[i+1]-'0')*64 + (s[i+2]-'0')*8 + (s[i+3] - '0')
			b.WriteByte(v)
			i += 3
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }

func isExternalAndroidStorageMount(mountPoint string) (string, bool) {
	clean := path.Clean(mountPoint)
	const prefix = "/storage/"
	if !strings.HasPrefix(clean, prefix) {
		return "", false
	}
	name := strings.TrimPrefix(clean, prefix)
	if name == "" || strings.Contains(name, "/") {
		return "", false
	}
	switch name {
	case "emulated", "self", "persist", "enc_emulated", "knox-emulated":
		return "", false
	}
	return name, true
}

// parseProcMountInfoVolumes extracts external Android storage volumes mounted
// directly under /storage/<id> from Linux /proc/self/mountinfo content.
func parseProcMountInfoVolumes(content string) []storageVolume {
	var out []storageVolume
	seen := map[string]bool{}
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		mp := path.Clean(unescapeMountField(fields[4]))
		name, ok := isExternalAndroidStorageMount(mp)
		if !ok || seen[mp] {
			continue
		}
		seen[mp] = true
		readOnly := false
		if len(fields) > 5 {
			for _, opt := range strings.Split(fields[5], ",") {
				if opt == "ro" {
					readOnly = true
					break
				}
			}
		}
		out = append(out, storageVolume{
			Path:      mp,
			Label:     name,
			UUID:      name,
			Removable: true,
			ReadOnly:  readOnly,
		})
	}
	return out
}

// parseProcMountsVolumes extracts external Android storage volumes mounted
// directly under /storage/<id> from Linux /proc/mounts content.
func parseProcMountsVolumes(content string) []storageVolume {
	var out []storageVolume
	seen := map[string]bool{}
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		mp := path.Clean(unescapeMountField(fields[1]))
		name, ok := isExternalAndroidStorageMount(mp)
		if !ok || seen[mp] {
			continue
		}
		seen[mp] = true
		readOnly := false
		for _, opt := range strings.Split(fields[3], ",") {
			if opt == "ro" {
				readOnly = true
				break
			}
		}
		out = append(out, storageVolume{
			Path:      mp,
			Label:     name,
			UUID:      name,
			Removable: true,
			ReadOnly:  readOnly,
		})
	}
	return out
}

func mergeStorageVolumes(primary, fallback []storageVolume) []storageVolume {
	var out []storageVolume
	seen := map[string]bool{}
	add := func(list []storageVolume) {
		for _, v := range list {
			p := strings.TrimSpace(v.Path)
			if p == "" {
				continue
			}
			p = path.Clean(p)
			if seen[p] {
				continue
			}
			seen[p] = true
			v.Path = p
			out = append(out, v)
		}
	}
	add(primary)
	add(fallback)
	slices.SortStableFunc(out, func(a, b storageVolume) int {
		if a.Primary != b.Primary {
			if !a.Primary {
				return -1
			}
			return 1
		}
		return naturalCompare(a.Path, b.Path)
	})
	return out
}

func formatExternalVolumeLabel(v storageVolume) string {
	label := strings.TrimSpace(v.Label)
	uuid := strings.TrimSpace(v.UUID)
	if uuid == "" {
		uuid = path.Base(path.Clean(v.Path))
	}
	if label == "" || strings.EqualFold(label, "NO NAME") || strings.EqualFold(label, uuid) {
		return "外置存储 · " + uuid
	}
	if uuid != "" && !strings.Contains(strings.ToUpper(label), strings.ToUpper(uuid)) {
		return label + " · " + uuid
	}
	return label
}

func buildAndroidQuickFolders(internalRoot string, volumes []storageVolume, dirExists func(string) bool) []quickFolder {
	internalRoot = path.Clean(internalRoot)
	var out []quickFolder
	seen := map[string]bool{}
	add := func(q quickFolder) {
		p := path.Clean(q.Path)
		if seen[p] {
			return
		}
		seen[p] = true
		q.Path = p
		out = append(out, q)
	}

	// Put mounted external storage / card readers first so photographers can
	// reach SD cards immediately with one tap.
	for _, v := range volumes {
		if v.Primary || v.Path == "" {
			continue
		}
		vp := path.Clean(v.Path)
		if vp == internalRoot || !dirExists(vp) {
			continue
		}
		volLabel := formatExternalVolumeLabel(v)
		add(quickFolder{Label: volLabel, Path: vp, External: true})
		dcim := path.Join(vp, "DCIM")
		if dirExists(dcim) {
			id := strings.TrimSpace(v.UUID)
			if id == "" {
				id = path.Base(vp)
			}
			add(quickFolder{Label: "外置 DCIM · " + id, Path: dcim, External: true})
		}
	}

	candidates := []quickFolder{
		{Label: "相机 DCIM", Path: path.Join(internalRoot, "DCIM", "Camera")},
		{Label: "DCIM", Path: path.Join(internalRoot, "DCIM")},
		{Label: "图片 Pictures", Path: path.Join(internalRoot, "Pictures")},
		{Label: "下载 Download", Path: path.Join(internalRoot, "Download")},
		{Label: "文档 Documents", Path: path.Join(internalRoot, "Documents")},
		{Label: "内部存储", Path: internalRoot},
	}
	internalAdded := false
	for _, c := range candidates {
		if dirExists(c.Path) {
			add(c)
			internalAdded = true
		}
	}
	if !internalAdded {
		add(quickFolder{Label: "内部存储", Path: internalRoot})
	}
	return out
}

func isWithinSlashRoot(p, root string) bool {
	p = path.Clean(p)
	root = path.Clean(root)
	if p == root {
		return true
	}
	if root == "/" {
		return strings.HasPrefix(p, "/")
	}
	return strings.HasPrefix(p, root+"/")
}

// androidVolumeRoot returns the top browsable volume root containing dir.
// Navigating above a volume root into /storage is blocked because Android's
// /storage directory is mode 0710 (not listable by apps); switching volumes
// happens via the quick volume buttons instead.
func androidVolumeRoot(dir, internalRoot string, volumes []storageVolume) string {
	dir = path.Clean(dir)
	internalRoot = path.Clean(internalRoot)
	best := ""
	consider := func(root string) {
		if root == "" {
			return
		}
		root = path.Clean(root)
		if isWithinSlashRoot(dir, root) && len(root) > len(best) {
			best = root
		}
	}
	consider(internalRoot)
	for _, v := range volumes {
		consider(v.Path)
	}
	if best != "" {
		return best
	}
	if strings.HasPrefix(dir, "/storage/") {
		rest := strings.TrimPrefix(dir, "/storage/")
		seg, _, _ := strings.Cut(rest, "/")
		if seg != "" && seg != "emulated" && seg != "self" && seg != "persist" {
			return "/storage/" + seg
		}
	}
	return internalRoot
}

func parentFolderFor(cur string, android bool, internalRoot string, volumes []storageVolume) string {
	if cur == "" {
		return ""
	}
	if !android {
		return filepath.Dir(filepath.Clean(cur))
	}
	cur = path.Clean(cur)
	root := androidVolumeRoot(cur, internalRoot, volumes)
	if cur == root {
		return cur
	}
	parent := path.Dir(cur)
	if parent == cur || !isWithinSlashRoot(parent, root) {
		return root
	}
	return parent
}
