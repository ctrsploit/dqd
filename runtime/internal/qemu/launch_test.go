package qemu

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ctrsploit/dqd/builder/spec"
)

func shaFile(t *testing.T, p string, data []byte) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func TestPrepareDirectKernelBootArgs(t *testing.T) {
	bundleDir := t.TempDir()
	kver := "6.8.0-79-generic"
	kdir := filepath.Join(bundleDir, "kernel", kver)

	vmlinuzSHA := shaFile(t, filepath.Join(kdir, "vmlinuz"), []byte("FAKE-VMLINUZ"))
	bootModSHA := shaFile(t, filepath.Join(kdir, "boot-modules.cpio.gz"), []byte("FAKE-BOOTMOD"))
	modsImgSHA := shaFile(t, filepath.Join(kdir, "modules.img"), []byte("FAKE-MODSIMG"))
	layerSHA := shaFile(t, filepath.Join(bundleDir, "layers", "00-base.erofs"), []byte("FAKE-EROFS"))
	_ = shaFile(t, filepath.Join(bundleDir, "initramfs", "micro-initramfs.amd64.cpio.gz"), []byte("FAKE-INITRD"))

	km := &spec.KernelMeta{
		SchemaVersion: spec.CurrentSchemaVersion,
		Arch:          spec.ArchAMD64,
		Version:       kver,
		KernelRelease: spec.KernelRelease{Major: 6, Minor: 8, Patch: 0},
		Artifacts: spec.KernelArtifacts{
			Image:             "vmlinuz",
			ImageSHA256:       vmlinuzSHA,
			BootModules:       "boot-modules.cpio.gz",
			BootModulesSHA256: bootModSHA,
			ModulesImg:        "modules.img",
			ModulesImgSHA256:  modsImgSHA,
			ModulesFormat:     spec.FormatEROFS,
		},
		Capabilities: spec.KernelCapabilities{
			FS: spec.FSCapabilities{
				EROFS:        true,
				EROFSProfile: spec.EROFSProfile54LZ4HC,
				OverlayFS:    true,
				Ext4:         true,
			},
			Virtio: spec.VirtioCapabilities{Blk: true, Serial: true},
		},
		CmdlineDefaults: []string{"net.ifnames=0"},
	}
	kmBytes, err := spec.MarshalKernelMeta(km)
	if err != nil {
		t.Fatalf("MarshalKernelMeta: %v", err)
	}
	metaSHA := shaFile(t, filepath.Join(kdir, "kernel-meta.json"), kmBytes)

	m := &spec.VMManifest{
		SchemaVersion: spec.CurrentSchemaVersion,
		Arch:          spec.ArchAMD64,
		StorageMode:   spec.StorageModeLayeredOverlay,
		Kernel: spec.KernelRef{
			Version:    kver,
			Dir:        "kernel/" + kver,
			MetaSHA256: metaSHA,
		},
		RootfsLayers: []spec.RootfsLayer{{
			ID:        "00-base",
			Serial:    spec.LayerSerial(0),
			Path:      "layers/00-base.erofs",
			Format:    spec.FormatEROFS,
			SizeBytes: 10,
			SHA256:    layerSHA,
		}},
		RWDisk: spec.RWDisk{
			Serial: spec.RWDiskSerial,
			SizeMB: 32,
			Format: spec.FormatQCOW2,
		},
		Guest: spec.GuestSpec{
			Init:    "/sbin/init",
			Console: "ttyS0",
			SSHPort: 22,
		},
		Provenance: spec.Provenance{
			SourceImageDigest: layerSHA,
		},
	}
	mBytes, err := spec.MarshalManifest(m)
	if err != nil {
		t.Fatalf("MarshalManifest: %v", err)
	}
	manifestPath := filepath.Join(bundleDir, "vm-manifest.json")
	_ = os.WriteFile(manifestPath, mBytes, 0o644)

	workDir := t.TempDir()
	prep, err := Prepare(LaunchConfig{
		ManifestPath:  manifestPath,
		WorkDir:       workDir,
		VerifyHashes:  true,
		SSHHostPort:   "10022",
		QemuHostFwd:   "hostfwd=tcp::8080-:80",
		QemuDualNet:   true,
		QemuSocketList: ":12345",
		EnableGDB:     true,
		AppendCmd:     "nokaslr",
	})
	if err != nil {
		t.Fatalf("Prepare failed: %v", err)
	}
	if prep.Binary != "qemu-system-x86_64" {
		t.Fatalf("got binary %q, want qemu-system-x86_64", prep.Binary)
	}
	cmdStr := prep.FormatCommandLine()
	for _, want := range []string{
		"serial=dqd-root-rw",
		"serial=dqd-layer-00",
		"serial=dqd-mods",
		"dqd.mode=layered_overlay",
		"dqd.layers=dqd-layer-00:erofs",
		"dqd.mods=dqd-mods:erofs",
		"nokaslr",
		"hostfwd=tcp::10022-:22,hostfwd=tcp::8080-:80",
		"socket,listen=:12345,model=virtio",
		"-gdb tcp:0.0.0.0:1234",
	} {
		if !strings.Contains(cmdStr, want) {
			t.Fatalf("expected %q in QEMU args:\n%s", want, cmdStr)
		}
	}

	// Verify concatenated initrd contains both micro-initramfs and boot-modules bytes.
	initrdBytes, err := os.ReadFile(filepath.Join(workDir, "initrd.img"))
	if err != nil {
		t.Fatalf("read initrd.img: %v", err)
	}
	if string(initrdBytes) != "FAKE-INITRDFAKE-BOOTMOD" {
		t.Fatalf("unexpected concatenated initrd: %q", string(initrdBytes))
	}
}

func TestPrepareCrossArchDisablesKVM(t *testing.T) {
	bundleDir := t.TempDir()
	kver := "6.8.0-79-generic"
	kdir := filepath.Join(bundleDir, "kernel", kver)

	imgSHA := shaFile(t, filepath.Join(kdir, "Image"), []byte("FAKE-ARM64-IMAGE"))
	layerSHA := shaFile(t, filepath.Join(bundleDir, "layers", "00-base.erofs"), []byte("FAKE-EROFS"))
	_ = shaFile(t, filepath.Join(bundleDir, "initramfs", "micro-initramfs.arm64.cpio.gz"), []byte("FAKE-INITRD"))

	km := &spec.KernelMeta{
		SchemaVersion: spec.CurrentSchemaVersion,
		Arch:          spec.ArchARM64,
		Version:       kver,
		KernelRelease: spec.KernelRelease{Major: 6, Minor: 8, Patch: 0},
		Artifacts: spec.KernelArtifacts{
			Image:       "Image",
			ImageSHA256: imgSHA,
		},
		Capabilities: spec.KernelCapabilities{
			FS: spec.FSCapabilities{
				EROFS:        true,
				EROFSProfile: spec.EROFSProfile54LZ4HC,
				OverlayFS:    true,
				Ext4:         true,
			},
			Virtio: spec.VirtioCapabilities{Blk: true},
		},
	}
	kmBytes, _ := spec.MarshalKernelMeta(km)
	metaSHA := shaFile(t, filepath.Join(kdir, "kernel-meta.json"), kmBytes)

	m := &spec.VMManifest{
		SchemaVersion: spec.CurrentSchemaVersion,
		Arch:          spec.ArchARM64,
		StorageMode:   spec.StorageModeLayeredOverlay,
		Kernel: spec.KernelRef{
			Version:    kver,
			Dir:        "kernel/" + kver,
			MetaSHA256: metaSHA,
		},
		RootfsLayers: []spec.RootfsLayer{{
			ID:        "00-base",
			Serial:    spec.LayerSerial(0),
			Path:      "layers/00-base.erofs",
			Format:    spec.FormatEROFS,
			SizeBytes: 10,
			SHA256:    layerSHA,
		}},
		RWDisk: spec.RWDisk{
			Serial: spec.RWDiskSerial,
			SizeMB: 32,
			Format: spec.FormatQCOW2,
		},
		Guest: spec.GuestSpec{
			Init:    "/sbin/init",
			Console: "ttyAMA0",
			SSHPort: 22,
		},
		Provenance: spec.Provenance{SourceImageDigest: layerSHA},
	}
	mBytes, _ := spec.MarshalManifest(m)
	manifestPath := filepath.Join(bundleDir, "vm-manifest.json")
	_ = os.WriteFile(manifestPath, mBytes, 0o644)

	prep, err := Prepare(LaunchConfig{
		ManifestPath: manifestPath,
		WorkDir:      t.TempDir(),
		VerifyHashes: true,
	})
	if err != nil {
		t.Fatalf("Prepare(arm64) failed: %v", err)
	}
	if prep.Binary != "qemu-system-aarch64" {
		t.Fatalf("got binary %q, want qemu-system-aarch64", prep.Binary)
	}
	cmdStr := prep.FormatCommandLine()
	if !strings.Contains(cmdStr, "-M virt") || !strings.Contains(cmdStr, "-cpu max") {
		t.Fatalf("expected arm64 virt/max args:\n%s", cmdStr)
	}
	if strings.Contains(cmdStr, "-enable-kvm") || strings.Contains(cmdStr, "-cpu host") {
		t.Fatalf("cross-arch arm64 launch on amd64 must not enable KVM:\n%s", cmdStr)
	}
}

