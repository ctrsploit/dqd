package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ctrsploit/dqd/cli/pkg/catalog"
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
		"127.0.0.1::1234",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("expected %q in override.yml:\n%s", want, s)
		}
	}
}

func TestDiskSnapshotSaveRestoreAndWipe(t *testing.T) {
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

	// Wipe disks via wipeStateDisks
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

func TestWipeActiveStatePreservesSnapshotsAndPrunesEmptyDirs(t *testing.T) {
	// Case 1: multi-node state dir WITH saved snapshot -> active files & empty
	// service subdirs removed, snapshots/ preserved.
	stateWithSnap := filepath.Join(t.TempDir(), "k8s-cluster")
	masterDir := filepath.Join(stateWithSnap, "master")
	workerDir := filepath.Join(stateWithSnap, "worker")
	snapDir := filepath.Join(stateWithSnap, "snapshots", "clean", "master")
	for _, d := range []string{masterDir, workerDir, snapDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{
		filepath.Join(stateWithSnap, "override.yml"),
		filepath.Join(stateWithSnap, "runtime-state.json"),
		filepath.Join(masterDir, "dqd-root-rw.qcow2"),
		filepath.Join(masterDir, "dqd-data-00.qcow2"),
		filepath.Join(masterDir, "initrd.img"),
		filepath.Join(masterDir, "seed.img"),
		filepath.Join(masterDir, "network-config"),
		filepath.Join(workerDir, "dqd-root-rw.qcow2"),
		filepath.Join(workerDir, "dqd-data-01.qcow2"),
		filepath.Join(snapDir, "dqd-root-rw.qcow2"),
	} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	removed, err := wipeActiveState(stateWithSnap)
	if err != nil {
		t.Fatalf("wipeActiveState(with snap): %v", err)
	}
	if removed != 9 {
		t.Fatalf("removed %d files, want 9", removed)
	}
	for _, gone := range []string{
		filepath.Join(stateWithSnap, "override.yml"),
		filepath.Join(stateWithSnap, "runtime-state.json"),
		masterDir,
		workerDir,
	} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed, stat err=%v", gone, err)
		}
	}
	if _, err := os.Stat(filepath.Join(snapDir, "dqd-root-rw.qcow2")); err != nil {
		t.Fatalf("expected snapshot file to survive down cleanup: %v", err)
	}

	// Case 2: single-node state dir WITHOUT snapshots -> stateDir itself pruned.
	stateNoSnap := filepath.Join(t.TempDir(), "docker-29-4-1")
	if err := os.MkdirAll(stateNoSnap, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"override.yml", "runtime-state.json", "dqd-root-rw.qcow2", "initrd.img"} {
		if err := os.WriteFile(filepath.Join(stateNoSnap, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	removed, err = wipeActiveState(stateNoSnap)
	if err != nil {
		t.Fatalf("wipeActiveState(no snap): %v", err)
	}
	if removed != 4 {
		t.Fatalf("removed %d files, want 4", removed)
	}
	if _, err := os.Stat(stateNoSnap); !os.IsNotExist(err) {
		t.Fatalf("expected empty stateDir %s to be pruned, stat err=%v", stateNoSnap, err)
	}
}

func TestPsShortFlagAndStopCommand(t *testing.T) {
	app := &App{}
	ps := app.psCmd()
	f := ps.Flags().Lookup("all")
	if f == nil || f.Shorthand != "a" {
		t.Fatalf("ps --all flag = %+v, want shorthand -a", f)
	}
	if err := ps.ParseFlags([]string{"-a"}); err != nil {
		t.Fatalf("ps -a ParseFlags: %v", err)
	}
	if f.Value.String() != "true" {
		t.Fatalf("ps -a value = %q, want true", f.Value.String())
	}

	stop := app.stopCmd()
	if stop.Use != "stop <env>" {
		t.Fatalf("stop.Use = %q, want %q", stop.Use, "stop <env>")
	}
	start := app.startCmd()
	if start.Use != "start <env>" {
		t.Fatalf("start.Use = %q, want %q", start.Use, "start <env>")
	}
}

func TestKernelListCatalogAndEnvListIsolation(t *testing.T) {
	t.Setenv("DQD_CACHE", t.TempDir())
	t.Setenv("DQD_CONFIG", t.TempDir())
	// Run from an empty dir so localRepoCatalog doesn't pick up the checkout's catalog.json.
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	emptyDir := t.TempDir()
	if err := os.Chdir(emptyDir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	ix := &catalog.Index{
		Envs: []catalog.Env{
			{Path: "ubuntu/24.04", HasCompose: true, BuilderVersion: 2},
		},
		Kernels: []catalog.KernelAsset{
			{
				Path:           "kernel/ubuntu-24.04/6.8.0-142",
				Name:           "ubuntu-24.04/6.8.0-142",
				Image:          "ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-142:v0.1.0",
				Mode:           "kernel",
				BuilderVersion: 2,
			},
		},
	}

	var stdout, stderr bytes.Buffer
	app := &App{
		Identity: Identity{
			Name:  "dqd",
			Index: ix,
		},
		Stdout:       &stdout,
		Stderr:       &stderr,
		noUpdateFlag: true,
	}

	// `dqd list --all` must not include kernel/ entries.
	listCmd := app.listCmd()
	listCmd.SetArgs([]string{"--all"})
	if err := listCmd.Execute(); err != nil {
		t.Fatalf("list --all failed: %v", err)
	}
	if strings.Contains(stdout.String(), "kernel/") {
		t.Fatalf("dqd list should exclude kernel/ entries, got:\n%s", stdout.String())
	}

	// `dqd kernel list --catalog --json` must return the official kernel asset.
	stdout.Reset()
	kCmd := app.kernelListCmd()
	kCmd.SetArgs([]string{"--catalog", "--json"})
	if err := kCmd.Execute(); err != nil {
		t.Fatalf("kernel list --catalog --json failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "ubuntu-24.04/6.8.0-142") ||
		!strings.Contains(stdout.String(), "ghcr.io/ctrsploit/kernel-ubuntu-24.04-6.8.0-142:v0.1.0") {
		t.Fatalf("unexpected kernel list --catalog output:\n%s", stdout.String())
	}

	// `dqd kernel pull --remote <short-name>` with --no-update must surface the
	// catalog fetch error directly instead of falling through to docker pull.
	pullCmd := app.kernelPullCmd()
	pullCmd.SetArgs([]string{"--remote", "ubuntu-24.04/6.8.0-142"})
	err = pullCmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "--no-update") {
		t.Fatalf("kernel pull --remote under --no-update: err=%v, want --no-update error", err)
	}
}

func TestFindExtractedKernelBundleDir(t *testing.T) {
	// Legacy v0.2.0 flat layout: /dqd/kernel/kernel-meta.json
	flatDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(flatDir, "kernel-meta.json"), []byte(`{"version":"6.8.0-142-generic"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := findExtractedKernelBundleDir(flatDir)
	if err != nil {
		t.Fatalf("flat layout failed: %v", err)
	}
	if got != flatDir {
		t.Fatalf("flat layout = %q, want %q", got, flatDir)
	}

	// Versioned layout: /dqd/kernel/<kver>/kernel-meta.json
	versionedRoot := t.TempDir()
	kverDir := filepath.Join(versionedRoot, "6.8.0-142-generic")
	if err := os.MkdirAll(kverDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kverDir, "kernel-meta.json"), []byte(`{"version":"6.8.0-142-generic"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = findExtractedKernelBundleDir(versionedRoot)
	if err != nil {
		t.Fatalf("versioned layout failed: %v", err)
	}
	if got != kverDir {
		t.Fatalf("versioned layout = %q, want %q", got, kverDir)
	}

	// Missing kernel-meta.json must fail cleanly.
	emptyDir := t.TempDir()
	if _, err := findExtractedKernelBundleDir(emptyDir); err == nil {
		t.Fatal("expected error for empty extracted kernel dir, got nil")
	}
}
