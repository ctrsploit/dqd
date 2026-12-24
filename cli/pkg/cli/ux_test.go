package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/ctrsploit/dqd/cli/pkg/agentclient"
	"github.com/ctrsploit/dqd/cli/pkg/catalog"
	"github.com/ctrsploit/dqd/cli/pkg/dqdpaths"
	"github.com/ctrsploit/dqd/cli/pkg/resolve"
	"github.com/ctrsploit/dqd/cli/pkg/sshclient"
)

func sampleTestIndex() *catalog.Index {
	return &catalog.Index{
		Commit: "abcdef1234567890",
		Envs: []catalog.Env{
			{Path: "docker/v29.4.1", HasCompose: true, EnvImage: "docker-v29.4.1", EnvVersion: "v0.3.1", Project: "docker-29-4-1", SSHPort: "29410", BuilderVersion: 2},
			{Path: "dqd/v2-builder", HasCompose: false, EnvImage: "dqd-builder", EnvVersion: "v2.0.0", Project: "v2-builder", BuilderVersion: 2},
			{Path: "kubernetes/v1.34.0/cluster", HasCompose: true, Project: "k8s-cluster", BuilderVersion: 2, Services: []string{"master", "worker"}, Includes: []string{"kubernetes/v1.34.0/cluster/master", "kubernetes/v1.34.0/cluster/worker"}},
			{Path: "kubernetes/v1.34.0/cluster/master", HasCompose: true, Project: "master", Cluster: "kubernetes/v1.34.0/cluster", Services: []string{"master"}, SSHPort: "13404", BuilderVersion: 2},
			{Path: "kubernetes/v1.34.0/cluster/worker", HasCompose: true, Project: "worker", Cluster: "kubernetes/v1.34.0/cluster", Services: []string{"worker"}, SSHPort: "13406", BuilderVersion: 2},
			{Path: "ubuntu/22.04", HasCompose: true, EnvImage: "ubuntu-22.04", EnvVersion: "v0.4.0", Project: "ubuntu-22-04", SSHPort: "22040", BuilderVersion: 1},
			{Path: "ubuntu/24.04", HasCompose: true, EnvImage: "ubuntu-24.04", EnvVersion: "v0.5.1", Project: "ubuntu-24-04", SSHPort: "24040", BuilderVersion: 2},
			{Path: "vul/cve-2026-23111/kernel-6.8.0-79", HasCompose: true, EnvImage: "cve-2026-23111_6.8.0-79", EnvVersion: "v0.1.0", Project: "kernel-6-8-0-79", SSHPort: "23111", BuilderVersion: 1},
		},
	}
}

func newTestApp(t *testing.T, name string) (*App, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	t.Setenv("DQD_CACHE", t.TempDir())
	t.Setenv("DQD_CONFIG", t.TempDir())
	ix := sampleTestIndex()
	r, err := resolve.New(resolve.Options{Index: ix})
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	app := &App{
		Identity: Identity{
			Name:             name,
			Short:            "Test CLI",
			StateDirName:     name,
			RegistryFallback: "ghcr.io/example",
			Index:            ix,
		},
		Stdout:   &stdout,
		Stderr:   &stderr,
		Resolver: r,
	}
	return app, &stdout, &stderr
}

func TestRootCommandGroupsAndHelp(t *testing.T) {
	app, stdout, _ := newTestApp(t, "dqd-pro")
	root := NewRootCmd(app)
	root.SetArgs([]string{"--help"})
	if err := root.Execute(); err != nil {
		t.Fatalf("root --help failed: %v", err)
	}
	help := stdout.String()

	// Verify exact three-tier Docker-style groups in order and zero orphan Additional Commands.
	idxCommon := strings.Index(help, "\nCommon Commands:\n")
	idxManage := strings.Index(help, "\nManagement Commands:\n")
	idxCmds := strings.Index(help, "\nCommands:\n")
	if idxCommon < 0 || idxManage < 0 || idxCmds < 0 {
		t.Fatalf("missing expected groups in help:\n%s", help)
	}
	if !(idxCommon < idxManage && idxManage < idxCmds) {
		t.Fatalf("unexpected group order (common=%d, manage=%d, commands=%d)", idxCommon, idxManage, idxCmds)
	}
	if strings.Contains(help, "Additional Commands:") {
		t.Fatalf("expected all built-in commands grouped without Additional Commands:\n%s", help)
	}

	wantGroups := map[string]string{
		"list": groupCommon, "up": groupCommon, "ready": groupCommon,
		"ssh": groupCommon, "scp": groupCommon, "ps": groupCommon, "down": groupCommon,
		"snapshot": groupManage, "kernel": groupManage, "builder": groupManage,
		"info": groupCommands, "start": groupCommands, "stop": groupCommands,
		"logs": groupCommands, "gdb": groupCommands,
		"update": groupCommands, "version": groupCommands,
		"completion": groupCommands, "help": groupCommands,
	}
	for _, sub := range root.Commands() {
		want, ok := wantGroups[sub.Name()]
		if !ok {
			t.Errorf("unexpected top-level command %q", sub.Name())
			continue
		}
		if sub.GroupID != want {
			t.Errorf("command %q GroupID = %q, want %q", sub.Name(), sub.GroupID, want)
		}
	}

	// Verify brand neutrality in scp / kernel import / builder vm help text.
	for _, subArgs := range [][]string{
		{"scp", "--help"},
		{"kernel", "import", "--help"},
		{"builder", "vm", "--help"},
	} {
		stdout.Reset()
		r2 := NewRootCmd(app)
		r2.SetArgs(subArgs)
		if err := r2.Execute(); err != nil {
			t.Fatalf("%v failed: %v", subArgs, err)
		}
		out := stdout.String()
		if !strings.Contains(out, "dqd-pro ") {
			t.Errorf("%v help did not use branded Identity.Name:\n%s", subArgs, out)
		}
	}

	// Verify `reset` and `up --reset` are intentionally absent (down destroys active disks; snapshot handles rollback).
	if upCmd, _, err := root.Find([]string{"up"}); err != nil {
		t.Fatal(err)
	} else if f := upCmd.Flags().Lookup("reset"); f != nil {
		t.Fatalf("up should not expose redundant --reset flag")
	}

	// Verify snapshot subcommand aliases & --no-start / hidden --no-restart compatibility.
	snapCmd, _, err := root.Find([]string{"snapshot", "save"})
	if err != nil {
		t.Fatal(err)
	}
	if f := snapCmd.Flags().Lookup("no-start"); f == nil {
		t.Fatalf("snapshot save missing --no-start flag")
	}
	if f := snapCmd.Flags().Lookup("no-restart"); f == nil || !f.Hidden {
		t.Fatalf("snapshot save --no-restart should remain as hidden compat alias, got %+v", f)
	}
	if _, _, err := root.Find([]string{"snapshot", "ls"}); err != nil {
		t.Fatalf("snapshot ls alias missing: %v", err)
	}
	if _, _, err := root.Find([]string{"kernel", "ls"}); err != nil {
		t.Fatalf("kernel ls alias missing: %v", err)
	}
	for _, sub := range [][]string{
		{"kernel", "import"}, {"kernel", "extract"}, {"kernel", "pack"},
		{"kernel", "list"}, {"kernel", "inspect"}, {"kernel", "rm"},
		{"builder", "prebuild"}, {"builder", "vm"}, {"builder", "export"}, {"builder", "validate"},
	} {
		if _, _, err := root.Find(sub); err != nil {
			t.Fatalf("missing subcommand %v: %v", sub, err)
		}
	}
}

func TestListTrailingSlashFiltersAndJSON(t *testing.T) {
	app, stdout, _ := newTestApp(t, "dqd")

	// Trailing slash must still match ubuntu/*.
	root := NewRootCmd(app)
	root.SetArgs([]string{"list", "ubuntu/"})
	if err := root.Execute(); err != nil {
		t.Fatalf("list ubuntu/ failed: %v", err)
	}
	out := stdout.String()
	if !strings.Contains(out, "ubuntu/24.04 (v2)") || !strings.Contains(out, "ubuntu/22.04") {
		t.Fatalf("list ubuntu/ missing expected envs:\n%s", out)
	}

	// --v2 --json returns only v2 entries as valid JSON.
	stdout.Reset()
	root2 := NewRootCmd(app)
	root2.SetArgs([]string{"list", "--v2", "--json"})
	if err := root2.Execute(); err != nil {
		t.Fatalf("list --v2 --json failed: %v", err)
	}
	var envs []catalog.Env
	if err := json.Unmarshal(stdout.Bytes(), &envs); err != nil {
		t.Fatalf("invalid JSON from list --json: %v\n%s", err, stdout.String())
	}
	if len(envs) == 0 {
		t.Fatalf("expected non-empty v2 list")
	}
	for _, e := range envs {
		if e.EffectiveBuilderVersion() < 2 {
			t.Fatalf("list --v2 returned v1 env %q", e.Path)
		}
	}

	// --search is case-insensitive.
	stdout.Reset()
	root3 := NewRootCmd(app)
	root3.SetArgs([]string{"list", "--search", "CVE-2026"})
	if err := root3.Execute(); err != nil {
		t.Fatalf("list --search failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "vul/cve-2026-23111/kernel-6.8.0-79") {
		t.Fatalf("list --search missed expected env:\n%s", stdout.String())
	}
}

func TestSSHInterspersedFlagPassthrough(t *testing.T) {
	app, _, _ := newTestApp(t, "dqd")
	ssh := app.sshCmd()
	var captured []string
	ssh.RunE = func(cmd *cobra.Command, args []string) error {
		captured = append([]string(nil), args...)
		return nil
	}
	ssh.SetArgs([]string{"ubuntu/24.04", "uname", "-r", "-m"})
	if err := ssh.Execute(); err != nil {
		t.Fatalf("ssh flag passthrough failed: %v", err)
	}
	want := "ubuntu/24.04 uname -r -m"
	if got := strings.Join(captured, " "); got != want {
		t.Fatalf("captured args = %q, want %q", got, want)
	}
}

func TestExitCodePropagationInterfaces(t *testing.T) {
	var ec interface{ SilentExitCode() int }
	if !errors.As(&agentclient.ExitError{Code: 42}, &ec) || ec.SilentExitCode() != 42 {
		t.Fatalf("agentclient.ExitError did not expose SilentExitCode() == 42")
	}
	ec = nil
	if !errors.As(&sshclient.ExitError{Code: 7}, &ec) || ec.SilentExitCode() != 7 {
		t.Fatalf("sshclient.ExitError did not expose SilentExitCode() == 7")
	}
	ec = nil
	if errors.As(&exec.ExitError{}, &ec) {
		t.Fatalf("os/exec.ExitError must NOT match SilentExitCode()")
	}
}

func TestCompletions(t *testing.T) {
	app, _, _ := newTestApp(t, "dqd")

	// Component + env completion.
	cands, _ := app.envOrComponentCompletion(nil, nil, "ub")
	joined := strings.Join(cands, ",")
	if !strings.Contains(joined, "ubuntu,") || !strings.Contains(joined, "ubuntu/24.04") {
		t.Fatalf("envOrComponentCompletion(ub) = %v", cands)
	}

	// Snapshot arg 1 completion.
	stateDir, err := dqdpaths.StateDir("ubuntu-24-04")
	if err != nil {
		t.Fatal(err)
	}
	for _, snap := range []string{"clean", "pre-test"} {
		if err := os.MkdirAll(filepath.Join(stateDir, "snapshots", snap), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	snaps, _ := app.snapshotArgsCompletion(nil, []string{"ubuntu/24.04"}, "c")
	if len(snaps) != 1 || snaps[0] != "clean" {
		t.Fatalf("snapshotArgsCompletion = %v, want [clean]", snaps)
	}

	// SCP completion: arg 0 suggests <env>:; arg 1 after remote arg 0 switches to local files only.
	scpCands, dir0 := app.scpCompletion(nil, nil, "ubuntu/24")
	if len(scpCands) != 1 || scpCands[0] != "ubuntu/24.04:" || dir0&cobra.ShellCompDirectiveNoSpace == 0 {
		t.Fatalf("scpCompletion arg0 = (%v, %v)", scpCands, dir0)
	}
	scpCands1, dir1 := app.scpCompletion(nil, []string{"ubuntu/24.04:/etc/hosts"}, "./")
	if len(scpCands1) != 0 || dir1 != cobra.ShellCompDirectiveDefault {
		t.Fatalf("scpCompletion arg1 after remote = (%v, %v)", scpCands1, dir1)
	}
}

func TestKernelCacheListInspectRmAndShortNameResolve(t *testing.T) {
	app, stdout, _ := newTestApp(t, "dqd")
	cacheRoot, err := dqdpaths.KernelCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	bundleDir := filepath.Join(cacheRoot, "my-6.8")
	if err := os.MkdirAll(filepath.Join(bundleDir, "debug"), 0o755); err != nil {
		t.Fatal(err)
	}
	metaJSON := `{
  "schema_version": "2.0",
  "version": "6.8.0-79-generic",
  "arch": "amd64",
  "image_format": "bzImage",
  "capabilities": {
    "overlayfs": true,
    "erofs": true,
    "erofs_profile": "6.1-lz4hc",
    "squashfs": true,
    "virtio": { "blk": true, "net": true, "serial": true, "vsock": false }
  },
  "artifacts": {
    "image": "vmlinuz",
    "image_sha256": "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
    "modules_img": "modules.erofs",
    "modules_format": "erofs"
  },
  "debug": {
    "vmlinux": "debug/vmlinux",
    "vmlinux_sha256": "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
  }
}`
	if err := os.WriteFile(filepath.Join(bundleDir, "kernel-meta.json"), []byte(metaJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	// Short-name resolution in resolveKernelSource (used by `dqd up --kernel my-6.8`).
	gotDir, gotRef, err := resolveKernelSource(context.Background(), "my-6.8", nil)
	if err != nil {
		t.Fatalf("resolveKernelSource(my-6.8): %v", err)
	}
	if gotDir != bundleDir || gotRef != "" {
		t.Fatalf("resolveKernelSource(my-6.8) = (%q, %q), want (%q, \"\")", gotDir, gotRef, bundleDir)
	}

	// Kernel flag completion picks up cached short name.
	kCands, _ := app.kernelFlagCompletion(nil, nil, "my-")
	if len(kCands) != 1 || kCands[0] != "my-6.8" {
		t.Fatalf("kernelFlagCompletion = %v, want [my-6.8]", kCands)
	}

	// `dqd kernel list --json`
	root := NewRootCmd(app)
	root.SetArgs([]string{"kernel", "list", "--json"})
	if err := root.Execute(); err != nil {
		t.Fatalf("kernel list --json: %v", err)
	}
	var listOut []kernelListEntry
	if err := json.Unmarshal(stdout.Bytes(), &listOut); err != nil {
		t.Fatalf("unmarshal kernel list: %v", err)
	}
	if len(listOut) != 1 || listOut[0].Name != "my-6.8" || !listOut[0].HasVmlinux || listOut[0].Kind != "local" {
		t.Fatalf("unexpected kernel list: %+v", listOut)
	}

	// `dqd kernel inspect my-6.8 --json`
	stdout.Reset()
	root2 := NewRootCmd(app)
	root2.SetArgs([]string{"kernel", "inspect", "my-6.8", "--json"})
	if err := root2.Execute(); err != nil {
		t.Fatalf("kernel inspect --json: %v", err)
	}
	var inspectOut kernelInspectOutput
	if err := json.Unmarshal(stdout.Bytes(), &inspectOut); err != nil {
		t.Fatalf("unmarshal kernel inspect: %v", err)
	}
	if inspectOut.Meta == nil || inspectOut.Meta.Version != "6.8.0-79-generic" || !inspectOut.Meta.Capabilities.Virtio.Serial {
		t.Fatalf("unexpected kernel inspect: %+v", inspectOut)
	}

	// Path traversal rejected by `kernel rm`.
	rootBad := NewRootCmd(app)
	rootBad.SetArgs([]string{"kernel", "rm", "../escape"})
	if err := rootBad.Execute(); err == nil {
		t.Fatalf("expected kernel rm ../escape to fail")
	}

	// Valid `kernel rm my-6.8` removes directory cleanly.
	stdout.Reset()
	rootRm := NewRootCmd(app)
	rootRm.SetArgs([]string{"kernel", "rm", "my-6.8"})
	if err := rootRm.Execute(); err != nil {
		t.Fatalf("kernel rm my-6.8: %v", err)
	}
	if _, err := os.Stat(bundleDir); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be deleted", bundleDir)
	}
}

func TestReviewGuardsHostPathsAtomicCommitAndVmlinuxOverride(t *testing.T) {
	// 1. statHostPath rejects missing paths and file/dir mismatches before Docker runs.
	tmp := t.TempDir()
	fPath := filepath.Join(tmp, "vmlinuz")
	if err := os.WriteFile(fPath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := statHostPath("--vmlinux", filepath.Join(tmp, "missing"), false); err == nil {
		t.Fatalf("expected statHostPath on missing file to fail")
	}
	if _, err := statHostPath("--modules-dir", fPath, true); err == nil {
		t.Fatalf("expected statHostPath(wantDir=true) on file to fail")
	}
	if _, err := statHostPath("--vmlinux", tmp, false); err == nil {
		t.Fatalf("expected statHostPath(wantDir=false) on dir to fail")
	}

	// 2. commitDirAtomic refuses /, CWD, and staging parent even with force=true.
	stage := filepath.Join(tmp, ".tmp-stage")
	if err := os.MkdirAll(stage, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := commitDirAtomic(stage, "/", true); err == nil {
		t.Fatalf("commitDirAtomic must refuse /")
	}
	if err := commitDirAtomic(stage, tmp, true); err == nil {
		t.Fatalf("commitDirAtomic must refuse staging parent dir")
	}
	if cwd, err := os.Getwd(); err == nil {
		if err := commitDirAtomic(stage, cwd, true); err == nil {
			t.Fatalf("commitDirAtomic must refuse CWD")
		}
	}

	// 3. --name and --out mutual exclusion on kernel import/extract; --ready-probe requires --enable-agent.
	app, _, _ := newTestApp(t, "dqd")
	for _, argv := range [][]string{
		{"kernel", "import", "--kernel-image", fPath, "--name", "k1", "--out", filepath.Join(tmp, "out")},
		{"kernel", "extract", "--from-dir", tmp, "--name", "k1", "--out", filepath.Join(tmp, "out")},
		{"builder", "vm", "--from", "ubuntu:24.04", "--tag", "demo:vm", "--ready-probe", "tcp://127.0.0.1:22"},
		{"builder", "vm", "--from", "ubuntu:24.04", "--tag", "demo:vm", "--rw-size-mb", "-5"},
	} {
		r := NewRootCmd(app)
		r.SetArgs(argv)
		if err := r.Execute(); err == nil {
			t.Fatalf("expected %v to fail validation", argv)
		}
	}

	// prepareOCIInput and statHostPath expand ~/ cleanly and reject invalid local paths.
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	tildeFile := filepath.Join(fakeHome, "bzImage")
	if err := os.WriteFile(tildeFile, []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := statHostPath("--kernel-image", "~/bzImage", false); err != nil || got != tildeFile {
		t.Fatalf("statHostPath(~/bzImage) = (%q, %v), want (%q, nil)", got, err, tildeFile)
	}
	tildeOCI := filepath.Join(fakeHome, "my-oci")
	if err := os.MkdirAll(tildeOCI, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(tildeOCI, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o644)
	_ = os.WriteFile(filepath.Join(tildeOCI, "index.json"), []byte(`{"schemaVersion":2,"manifests":[]}`), 0o644)
	if got, err := prepareOCIInput(context.Background(), "unused", "~/my-oci", "amd64", tmp, nil); err != nil || got != tildeOCI {
		t.Fatalf("prepareOCIInput(~/my-oci) = (%q, %v), want (%q, nil)", got, err, tildeOCI)
	}
	if _, err := prepareOCIInput(context.Background(), "unused", "./nonexistent-oci-dir", "amd64", tmp, nil); err == nil || !strings.Contains(err.Error(), "not a valid OCI Image Layout") {
		t.Fatalf("expected local path error from prepareOCIInput, got: %v", err)
	}
	if _, err := prepareOCIInput(context.Background(), "unused", tmp, "amd64", tmp, nil); err == nil || !strings.Contains(err.Error(), "not a valid OCI Image Layout") {
		t.Fatalf("expected non-OCI dir error from prepareOCIInput, got: %v", err)
	}

	// 4. resolveHostVmlinux must NOT fall through to container built-in vmlinux when override kernel lacks debug/vmlinux.
	stateDir := t.TempDir()
	kDir := t.TempDir()
	if err := saveRuntimeState(stateDir, runtimeState{KernelDir: kDir}); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveHostVmlinux(context.Background(), "nonexistent-container", stateDir); err == nil || !strings.Contains(err.Error(), "override kernel") {
		t.Fatalf("expected explicit override kernel missing debug/vmlinux error, got: %v", err)
	}
}
