package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteV2ComposeOverride(t *testing.T) {
	tmp := t.TempDir()
	outPath := filepath.Join(tmp, "override.yml")
	err := writeV2ComposeOverride(outPath, v2UpOverrides{
		Service:   "vm",
		StateDir:  "/tmp/dqd-state",
		KernelDir: "/tmp/kernel-5.15",
		Cmdline:   "nokaslr nosmep",
		EnableGDB: true,
		GDBWait:   true,
		ResetRW:   true,
	})
	if err != nil {
		t.Fatalf("writeV2ComposeOverride: %v", err)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, want := range []string{
		"/tmp/dqd-state:/dqd-state",
		"/tmp/kernel-5.15:/dqd-kernel-override:ro",
		"DQD_WORKDIR=/dqd-state",
		"DQD_KERNEL_DIR=/dqd-kernel-override",
		"DQD_APPEND_CMDLINE=nokaslr nosmep",
		"DQD_GDB=1",
		"DQD_GDB_WAIT=1",
		"DQD_RESET=1",
		"127.0.0.1::1234",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("expected %q in override.yml:\n%s", want, s)
		}
	}
}

func TestDiskSnapshotSaveRestoreAndReset(t *testing.T) {
	stateDir := t.TempDir()
	rwPath := filepath.Join(stateDir, "dqd-root-rw.qcow2")
	dataPath := filepath.Join(stateDir, "dqd-data-00.qcow2")
	initrdPath := filepath.Join(stateDir, "initrd.img")

	if err := os.WriteFile(rwPath, []byte("CLEAN-RW-STATE"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataPath, []byte("CLEAN-DATA-STATE"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(initrdPath, []byte("TRANSIENT-INITRD"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Save snapshot "clean"
	n, err := saveDiskSnapshot(stateDir, "clean")
	if err != nil {
		t.Fatalf("saveDiskSnapshot: %v", err)
	}
	if n != 2 {
		t.Fatalf("saved %d disks, want 2", n)
	}

	snaps, err := listDiskSnapshots(stateDir)
	if err != nil || len(snaps) != 1 || snaps[0] != "clean" {
		t.Fatalf("listDiskSnapshots = %v, %v; want [clean]", snaps, err)
	}

	// Mutate live disks
	_ = os.WriteFile(rwPath, []byte("DIRTY-MUTATED-STATE"), 0o644)
	_ = os.WriteFile(dataPath, []byte("DIRTY-DATA-STATE"), 0o644)

	// Restore snapshot "clean"
	n, err = restoreDiskSnapshot(stateDir, "clean")
	if err != nil {
		t.Fatalf("restoreDiskSnapshot: %v", err)
	}
	if n != 2 {
		t.Fatalf("restored %d disks, want 2", n)
	}
	gotRW, _ := os.ReadFile(rwPath)
	if string(gotRW) != "CLEAN-RW-STATE" {
		t.Fatalf("rw disk after restore = %q, want CLEAN-RW-STATE", string(gotRW))
	}
	// initrd.img should be untouched by snapshot wipe/restore
	if _, err := os.Stat(initrdPath); err != nil {
		t.Fatalf("initrd.img should not have been removed: %v", err)
	}

	// Wipe disks via reset
	removed, err := wipeStateDisks(stateDir)
	if err != nil {
		t.Fatalf("wipeStateDisks: %v", err)
	}
	if removed != 2 {
		t.Fatalf("removed %d disks, want 2", removed)
	}
	if _, err := os.Stat(rwPath); !os.IsNotExist(err) {
		t.Fatalf("expected rw disk removed after wipe")
	}
}

func TestIsLocalKernelSpec(t *testing.T) {
	tmp := t.TempDir()
	existingDir := filepath.Join(tmp, "my-kbundle")
	if err := os.MkdirAll(existingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		spec string
		want bool
	}{
		{"/tmp/kernel-5.15", true},
		{"./kernel-5.15", true},
		{"../kernel-5.15", true},
		{"~/kernels/5.15", true},
		{"my-kbundle", true}, // existing relative directory
		{"ghcr.io/ctrsploit/kernel:ubuntu-6.8.0-79-generic", false},
		{"127.0.0.1:5055/dqd/kernel:6.8.0-107", false},
		{"kernel-local:dev", false},
	}
	for _, tc := range cases {
		if got := isLocalKernelSpec(tc.spec); got != tc.want {
			t.Errorf("isLocalKernelSpec(%q) = %v, want %v", tc.spec, got, tc.want)
		}
	}
}
