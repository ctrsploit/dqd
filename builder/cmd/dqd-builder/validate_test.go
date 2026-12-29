package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ctrsploit/dqd/builder/internal/disk"
	"github.com/ctrsploit/dqd/builder/spec"
)

func TestRunValidateKernelMeta(t *testing.T) {
	dir := t.TempDir()

	writeArtifact := func(rel, body string) string {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		_, digest, err := disk.FileDigest(p)
		if err != nil {
			t.Fatal(err)
		}
		return digest
	}

	imgSHA := writeArtifact("vmlinuz", "fake-bzimage")
	bootSHA := writeArtifact("boot-modules.cpio.gz", "fake-cpio")
	modsSHA := writeArtifact("modules.img", "fake-erofs")
	vmlinuxSHA := writeArtifact("debug/vmlinux", "fake-elf-vmlinux")
	_ = writeArtifact("debug/config", "CONFIG_OVERLAY_FS=y\n")

	k := &spec.KernelMeta{
		SchemaVersion: "2.0",
		Version:       "6.8.0-142-generic",
		Arch:          spec.ArchAMD64,
		KernelRelease: spec.KernelRelease{Major: 6, Minor: 8, Patch: 0},
		Artifacts: spec.KernelArtifacts{
			Image:             "vmlinuz",
			ImageSHA256:       imgSHA,
			BootModules:       "boot-modules.cpio.gz",
			BootModulesSHA256: bootSHA,
			ModulesImg:        "modules.img",
			ModulesFormat:     spec.FormatEROFS,
			ModulesImgSHA256:  modsSHA,
		},
		Debug: &spec.KernelDebug{
			Vmlinux:       "debug/vmlinux",
			VmlinuxSHA256: vmlinuxSHA,
			Config:        "debug/config",
		},
		Capabilities: spec.KernelCapabilities{
			FS: spec.FSCapabilities{
				OverlayFS:    true,
				EROFS:        true,
				EROFSProfile: "5.4-lz4hc",
				SquashFS:     true,
				SquashFSComp: []string{"gzip", "lz4"},
				Ext4:         true,
			},
			Virtio: spec.VirtioCapabilities{
				Blk:    true,
				Serial: true,
			},
		},
	}
	metaBytes, err := spec.MarshalKernelMeta(k)
	if err != nil {
		t.Fatalf("MarshalKernelMeta: %v", err)
	}
	metaPath := filepath.Join(dir, "kernel-meta.json")
	if err := os.WriteFile(metaPath, metaBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := runValidate([]string{"--kernel-meta", metaPath, "--verify-hashes"}); err != nil {
		t.Fatalf("expected valid kernel-meta to pass, got: %v", err)
	}

	// Missing both flags must fail.
	if err := runValidate([]string{}); err == nil || !strings.Contains(err.Error(), "specify exactly one") {
		t.Fatalf("expected flag error when neither --manifest nor --kernel-meta is passed, got: %v", err)
	}

	// Mutually exclusive flags must fail.
	if err := runValidate([]string{"--manifest", metaPath, "--kernel-meta", metaPath}); err == nil {
		t.Fatalf("expected error when both --manifest and --kernel-meta are passed")
	}

	// Tampering with debug/vmlinux must fail hash check.
	if err := os.WriteFile(filepath.Join(dir, "debug", "vmlinux"), []byte("corrupted"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runValidate([]string{"--kernel-meta", metaPath, "--verify-hashes"}); err == nil || !strings.Contains(err.Error(), "debug.vmlinux sha256 mismatch") {
		t.Fatalf("expected debug.vmlinux sha256 mismatch error, got: %v", err)
	}
}
