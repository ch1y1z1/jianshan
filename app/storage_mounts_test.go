package main

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestParseProcMountInfoVolumes(t *testing.T) {
	sample := `259 202 8:83 /media/log/vold /data/persist_log/storage/op2storagelog rw,nosuid,nodev,noatime shared:8 - ext4 /dev/block/sdf3 rw,seclabel
5571 200 0:246 / /storage/emulated rw,nosuid,nodev,noexec,noatime master:87 - fuse /dev/fuse rw,lazytime,user_id=0,group_id=0,allow_other
1055 23 8:97 / /mnt/media_rw/6B10-EB05 rw,nosuid,nodev,noexec,noatime shared:90 - exfat /dev/block/vold/public:8:97 rw,dirsync
6058 200 0:282 / /storage/6B10-EB05 rw,nosuid,nodev,noexec,noatime master:91 - fuse /dev/fuse rw,lazytime,user_id=0,group_id=0,allow_other
6059 200 0:283 / /storage/MY\040CARD ro,nosuid,nodev,noexec,noatime master:92 - fuse /dev/fuse ro
6060 200 0:284 / /storage/self rw,nosuid - tmpfs tmpfs rw
`
	vols := parseProcMountInfoVolumes(sample)
	if len(vols) != 2 {
		t.Fatalf("got %d volumes: %+v", len(vols), vols)
	}
	if vols[0].Path != "/storage/6B10-EB05" || vols[0].UUID != "6B10-EB05" || vols[0].ReadOnly {
		t.Fatalf("vols[0] = %+v", vols[0])
	}
	if vols[1].Path != "/storage/MY CARD" || !vols[1].ReadOnly {
		t.Fatalf("vols[1] = %+v", vols[1])
	}
}

func TestParseProcMountsVolumes(t *testing.T) {
	sample := `/dev/fuse /storage/emulated fuse rw,nosuid 0 0
/dev/fuse /storage/6B10-EB05 fuse rw,nosuid 0 0
/dev/fuse /storage/6B10-EB05 fuse rw,nosuid 0 0
`
	vols := parseProcMountsVolumes(sample)
	if len(vols) != 1 || vols[0].Path != "/storage/6B10-EB05" {
		t.Fatalf("vols = %+v", vols)
	}
}

func TestMergeAndBuildAndroidQuickFolders(t *testing.T) {
	primary := []storageVolume{
		{Path: "/storage/emulated/0", Label: "内部共享存储空间", Primary: true},
		{Path: "/storage/6B10-EB05", Label: "USB 存储设备", UUID: "6B10-EB05", Removable: true},
	}
	fallback := []storageVolume{
		{Path: "/storage/6B10-EB05", Label: "6B10-EB05", UUID: "6B10-EB05", Removable: true},
		{Path: "/storage/AAAA-1111", Label: "AAAA-1111", UUID: "AAAA-1111", Removable: true},
	}
	merged := mergeStorageVolumes(primary, fallback)
	if len(merged) != 3 {
		t.Fatalf("merged = %+v", merged)
	}
	// Primary volume metadata for 6B10-EB05 must be preserved over fallback.
	var gotCard storageVolume
	for _, v := range merged {
		if v.Path == "/storage/6B10-EB05" {
			gotCard = v
		}
	}
	if gotCard.Label != "USB 存储设备" {
		t.Fatalf("card metadata overwritten: %+v", gotCard)
	}

	existing := map[string]bool{
		"/storage/6B10-EB05":           true,
		"/storage/6B10-EB05/DCIM":      true,
		"/storage/AAAA-1111":           true,
		"/storage/emulated/0":          true,
		"/storage/emulated/0/DCIM":     true,
		"/storage/emulated/0/Pictures": true,
	}
	quick := buildAndroidQuickFolders("/storage/emulated/0", merged, func(p string) bool { return existing[p] })
	if len(quick) < 5 {
		t.Fatalf("quick = %+v", quick)
	}
	// External volumes appear before internal shortcuts.
	if !quick[0].External || quick[0].Path != "/storage/6B10-EB05" || quick[0].Label != "USB 存储设备 · 6B10-EB05" {
		t.Fatalf("quick[0] = %+v", quick[0])
	}
	if !quick[1].External || quick[1].Path != "/storage/6B10-EB05/DCIM" || quick[1].Label != "外置 DCIM · 6B10-EB05" {
		t.Fatalf("quick[1] = %+v", quick[1])
	}
	if !quick[2].External || quick[2].Path != "/storage/AAAA-1111" || quick[2].Label != "外置存储 · AAAA-1111" {
		t.Fatalf("quick[2] = %+v", quick[2])
	}
	if quick[3].External || quick[3].Path != "/storage/emulated/0/DCIM" {
		t.Fatalf("quick[3] = %+v", quick[3])
	}
}

func TestParentFolderForAndroidExternalVolume(t *testing.T) {
	vols := []storageVolume{
		{Path: "/storage/6B10-EB05", UUID: "6B10-EB05", Removable: true},
	}
	cases := []struct {
		cur  string
		want string
	}{
		{"/storage/6B10-EB05/DCIM/100NIKON", "/storage/6B10-EB05/DCIM"},
		{"/storage/6B10-EB05/DCIM", "/storage/6B10-EB05"},
		{"/storage/6B10-EB05", "/storage/6B10-EB05"},
		{"/storage/emulated/0/DCIM", "/storage/emulated/0"},
		{"/storage/emulated/0", "/storage/emulated/0"},
		// Even before volumes list refreshes, /storage/<uuid> subpaths stay on that volume.
		{"/storage/FFFF-9999/DCIM/101NIKON", "/storage/FFFF-9999/DCIM"},
		{"/storage/FFFF-9999", "/storage/FFFF-9999"},
	}
	for _, tc := range cases {
		got := parentFolderFor(tc.cur, true, "/storage/emulated/0", vols)
		if got != tc.want {
			t.Errorf("parentFolderFor(%q) = %q, want %q", tc.cur, got, tc.want)
		}
	}
}

func TestFolderBrowserSheetShowsDynamicExternalQuickFolders(t *testing.T) {
	a := newApp()
	a.folderBrowserOpenSig.Set(true)
	a.browseDirSig.Set("/storage/6B10-EB05/DCIM")
	a.quickFoldersSig.Set([]quickFolder{
		{Label: "USB 存储设备 · 6B10-EB05", Path: "/storage/6B10-EB05", External: true},
		{Label: "外置 DCIM · 6B10-EB05", Path: "/storage/6B10-EB05/DCIM", External: true},
		{Label: "内部存储", Path: "/storage/emulated/0"},
	})
	tt := ui.NewTester(a.view, 900, 700)
	if !tt.HasText("刷新") || !tt.HasText("USB 存储设备 · 6B10-EB05") || !tt.HasText("外置 DCIM · 6B10-EB05") {
		t.Fatalf("folder browser texts = %v", tt.Texts())
	}
}
