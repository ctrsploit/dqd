//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ctrsploit/dqd/builder/spec"
)

func TestResolveInsideRootClampsRelativeEscape(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "usr", "lib", "modules", "6.8.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Absolute merged-usr symlink: /lib -> /usr/lib
	if err := os.Symlink("/usr/lib", filepath.Join(root, "lib")); err != nil {
		t.Fatal(err)
	}
	// Malicious/deep relative symlink trying to escape root.
	if err := os.Symlink("../../../../../../etc", filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}

	gotMod := resolveInsideRoot(root, "/lib/modules/6.8.0")
	wantMod := filepath.Join(root, "usr", "lib", "modules", "6.8.0")
	if gotMod != wantMod {
		t.Fatalf("resolveInsideRoot(/lib/modules/6.8.0) = %q, want %q", gotMod, wantMod)
	}

	gotEsc := resolveInsideRoot(root, "/escape/passwd")
	wantEsc := filepath.Join(root, "etc", "passwd")
	if gotEsc != wantEsc || !strings.HasPrefix(gotEsc, root+string(filepath.Separator)) {
		t.Fatalf("resolveInsideRoot(/escape/passwd) escaped or mismatched: got %q want %q", gotEsc, wantEsc)
	}
}

func TestParseDataMountSpec(t *testing.T) {
	empty, err := parseDataMountSpec("docker:empty:/var/lib/docker")
	if err != nil {
		t.Fatalf("parse empty: %v", err)
	}
	if empty.id != "docker" || empty.mode != spec.DataMountEmpty || empty.mountpoint != "/var/lib/docker" {
		t.Fatalf("unexpected empty spec: %+v", empty)
	}

	seeded, err := parseDataMountSpec("containerd:seeded:dqd-data-00:/var/lib/containerd")
	if err != nil {
		t.Fatalf("parse seeded: %v", err)
	}
	if seeded.id != "containerd" || seeded.mode != spec.DataMountSeeded || seeded.serial != "dqd-data-00" || seeded.mountpoint != "/var/lib/containerd" {
		t.Fatalf("unexpected seeded spec: %+v", seeded)
	}
}

func TestCollectLayerModuleDirsMergedUsrDelta(t *testing.T) {
	kver := "6.8.0-163-generic"
	layer0 := t.TempDir()
	layer1 := t.TempDir()

	// layer0: merged-usr base with /lib -> usr/lib and /usr/lib/modules/<kver>.
	if err := os.MkdirAll(filepath.Join(layer0, "usr", "lib", "modules", kver), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("usr/lib", filepath.Join(layer0, "lib")); err != nil {
		t.Fatal(err)
	}

	// layer1: delta layer WITHOUT /lib symlink, containing third-party modules under usr/lib/modules/<kver>.
	if err := os.MkdirAll(filepath.Join(layer1, "usr", "lib", "modules", kver, "updates"), 0o755); err != nil {
		t.Fatal(err)
	}

	got := collectLayerModuleDirs([]string{layer0, layer1}, kver)
	want := []string{
		filepath.Join(layer1, "usr", "lib", "modules", kver),
		filepath.Join(layer0, "usr", "lib", "modules", kver),
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("collectLayerModuleDirs = %v, want %v", got, want)
	}
}

func TestParseCmdlineLegacyAndSELinuxRoot(t *testing.T) {
	cfgSingle, err := parseCmdline("console=ttyS0 dqd.mode=single_ext4 dqd.rw=dqd-root-rw:ext4 dqd.mods=dqd-mods:ext4 dqd.init=/sbin/init")
	if err != nil {
		t.Fatalf("parse single_ext4 cmdline: %v", err)
	}
	if cfgSingle.mode != spec.StorageModeSingleExt4 || cfgSingle.rw.serial != "dqd-root-rw" || cfgSingle.mods == nil || cfgSingle.mods.fstype != "ext4" {
		t.Fatalf("unexpected single_ext4 config: %+v", cfgSingle)
	}
	if len(cfgSingle.layers) != 0 {
		t.Fatalf("single_ext4 should have no ro layers, got %+v", cfgSingle.layers)
	}

	cfgSELinux, err := parseCmdline("dqd.mode=layered_overlay dqd.layers=dqd-layer-00:squashfs dqd.rw=dqd-root-rw:ext4 dqd.root_selinux=system_u:object_r:root_t:s0")
	if err != nil {
		t.Fatalf("parse selinux cmdline: %v", err)
	}
	if cfgSELinux.rootSELinux != "system_u:object_r:root_t:s0" {
		t.Fatalf("rootSELinux = %q, want system_u:object_r:root_t:s0", cfgSELinux.rootSELinux)
	}

	cfgK8s, err := parseCmdline("dqd.mode=layered_overlay dqd.layers=dqd-layer-00:erofs,dqd-layer-01:erofs dqd.rw=dqd-root-rw:ext4 dqd.mods=dqd-mods:erofs dqd.data=containerd:seeded:dqd-data-00:/var/lib/containerd,containerd-fuse-overlayfs:seeded:dqd-data-01:/var/lib/containerd-fuse-overlayfs")
	if err != nil {
		t.Fatalf("parse multi-seeded K8s cmdline: %v", err)
	}
	if len(cfgK8s.data) != 2 || cfgK8s.data[0].serial != "dqd-data-00" || cfgK8s.data[1].serial != "dqd-data-01" {
		t.Fatalf("unexpected seeded data mounts: %+v", cfgK8s.data)
	}
	req := requiredSerials(cfgK8s)
	wantReq := map[string]bool{
		"dqd-root-rw":  true,
		"dqd-layer-00": true,
		"dqd-layer-01": true,
		"dqd-mods":     true,
		"dqd-data-00":  true,
		"dqd-data-01":  true,
	}
	for _, s := range req {
		delete(wantReq, s)
	}
	if len(wantReq) != 0 {
		t.Fatalf("missing required serials %v (got %v)", wantReq, req)
	}
}

func TestParseUeventField(t *testing.T) {
	uevent := "MAJOR=253\nMINOR=3\nDEVNAME=vda3\nDEVTYPE=partition\nPARTN=3\nPARTNAME=dqd-layer-00\n"
	if got := parseUeventField(uevent, "PARTNAME"); got != "dqd-layer-00" {
		t.Fatalf("parseUeventField(PARTNAME) = %q, want dqd-layer-00", got)
	}
	if got := parseUeventField(uevent, "DEVNAME"); got != "vda3" {
		t.Fatalf("parseUeventField(DEVNAME) = %q, want vda3", got)
	}
	if got := parseUeventField(uevent, "MISSING"); got != "" {
		t.Fatalf("parseUeventField(MISSING) = %q, want empty", got)
	}
}
