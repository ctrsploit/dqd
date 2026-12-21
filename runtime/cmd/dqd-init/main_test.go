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
