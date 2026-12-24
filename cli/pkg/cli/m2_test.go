package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ctrsploit/dqd/cli/pkg/docker"
	"github.com/ctrsploit/dqd/cli/pkg/resolve"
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

func TestWriteV2ComposeOverrideMultiNodeAndWipe(t *testing.T) {
	stateDir := t.TempDir()
	outPath := filepath.Join(stateDir, "override.yml")
	err := writeV2ComposeOverride(outPath, v2UpOverrides{
		Service:   "master",
		Services:  []string{"master", "worker"},
		StateDir:  stateDir,
		KernelDir: "/tmp/kernel-6.8",
		EnableGDB: true,
	})
	if err != nil {
		t.Fatalf("writeV2ComposeOverride(multi): %v", err)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	masterDir := filepath.Join(stateDir, "master")
	workerDir := filepath.Join(stateDir, "worker")
	for _, want := range []string{
		masterDir + ":/dqd-state",
		workerDir + ":/dqd-state",
		"/tmp/kernel-6.8:/dqd-kernel-override:ro",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("expected %q in multi-node override.yml:\n%s", want, s)
		}
	}
	// GDB port 1234 should only be published on the primary service (avoid port collision).
	if strings.Count(s, "127.0.0.1::1234") != 1 {
		t.Fatalf("expected exactly 1 GDB port mapping across multi-node override:\n%s", s)
	}

	// Verify multi-service saveDiskSnapshot / restoreDiskSnapshot and wipeStateDisks.
	_ = os.WriteFile(filepath.Join(masterDir, "dqd-root-rw.qcow2"), []byte("M-RW"), 0o644)
	_ = os.WriteFile(filepath.Join(masterDir, "dqd-data-00.qcow2"), []byte("M-D0"), 0o644)
	_ = os.WriteFile(filepath.Join(workerDir, "dqd-root-rw.qcow2"), []byte("W-RW"), 0o644)
	_ = os.WriteFile(filepath.Join(workerDir, "dqd-data-00.qcow2"), []byte("W-D0"), 0o644)

	saved, err := saveDiskSnapshot(stateDir, "cluster-clean")
	if err != nil {
		t.Fatalf("saveDiskSnapshot(multi): %v", err)
	}
	if saved != 4 {
		t.Fatalf("saved %d disks, want 4", saved)
	}

	// Mutate both nodes, then restore snapshot and verify exact per-service restoration.
	_ = os.WriteFile(filepath.Join(masterDir, "dqd-root-rw.qcow2"), []byte("M-DIRTY"), 0o644)
	_ = os.WriteFile(filepath.Join(workerDir, "dqd-data-00.qcow2"), []byte("W-DIRTY"), 0o644)
	restored, err := restoreDiskSnapshot(stateDir, "cluster-clean")
	if err != nil {
		t.Fatalf("restoreDiskSnapshot(multi): %v", err)
	}
	if restored != 4 {
		t.Fatalf("restored %d disks, want 4", restored)
	}
	if b, _ := os.ReadFile(filepath.Join(masterDir, "dqd-root-rw.qcow2")); string(b) != "M-RW" {
		t.Fatalf("master rw after restore = %q, want M-RW", string(b))
	}
	if b, _ := os.ReadFile(filepath.Join(workerDir, "dqd-data-00.qcow2")); string(b) != "W-D0" {
		t.Fatalf("worker data0 after restore = %q, want W-D0", string(b))
	}

	removed, err := wipeStateDisks(stateDir)
	if err != nil {
		t.Fatalf("wipeStateDisks(multi): %v", err)
	}
	if removed != 4 {
		t.Fatalf("removed %d files, want 4", removed)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "snapshots", "cluster-clean", "master", "dqd-root-rw.qcow2")); err != nil {
		t.Fatalf("snapshots/ must not be wiped: %v", err)
	}
}

func TestPickRunningContainerClusterMemberFallback(t *testing.T) {
	// Build a minimal local repo layout with cluster + master + worker.
	repo := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("k8s/cluster/.env", "COMPOSE_PROJECT_NAME=k8s-cluster\nBUILDER=v2\n")
	write("k8s/cluster/docker-compose.yml", "services:\n  master:\n    extends:\n      file: master/docker-compose.yml\n      service: master\n  worker:\n    extends:\n      file: worker/docker-compose.yml\n      service: worker\n")
	write("k8s/cluster/master/.env", "VERSION=v0.1.3\nIMAGE=k8s-master\n")
	write("k8s/cluster/master/docker-compose.yml", "services:\n  master:\n    image: example/master:v0.1.3\n    ports:\n      - \"13404:22\"\n")
	write("k8s/cluster/worker/.env", "VERSION=v0.1.3\nIMAGE=k8s-worker\n")
	write("k8s/cluster/worker/docker-compose.yml", "services:\n  worker:\n    image: example/worker:v0.1.3\n    ports:\n      - \"13406:22\"\n")

	origWD, _ := os.Getwd()
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	r, err := resolve.New(resolve.Options{})
	if err != nil {
		t.Fatal(err)
	}
	app := &App{Resolver: r}
	byProject := map[string][]docker.Container{
		"k8s-cluster": {
			{Name: "k8s-cluster-master-1", Project: "k8s-cluster", Service: "master"},
			{Name: "k8s-cluster-worker-1", Project: "k8s-cluster", Service: "worker"},
		},
	}

	// Simulate SourceLocal where catalog.Inspect does not set e.Cluster.
	masterRes, err := r.Resolve("k8s/cluster/master")
	if err != nil {
		t.Fatal(err)
	}
	workerRes, err := r.Resolve("k8s/cluster/worker")
	if err != nil {
		t.Fatal(err)
	}

	if got, cluster := app.pickRunningContainer(byProject, masterRes.Env); got == nil || got.Name != "k8s-cluster-master-1" || cluster != "k8s/cluster" {
		t.Fatalf("master pick = (%+v, %q), want (k8s-cluster-master-1, k8s/cluster)", got, cluster)
	}
	if got, cluster := app.pickRunningContainer(byProject, workerRes.Env); got == nil || got.Name != "k8s-cluster-worker-1" || cluster != "k8s/cluster" {
		t.Fatalf("worker pick = (%+v, %q), want (k8s-cluster-worker-1, k8s/cluster)", got, cluster)
	}
}
