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
	for _, want := range []string{"-M virt", "-cpu max,pauth-impdef=on", "-device virtio-rng-pci", "console=ttyAMA0"} {
		if !strings.Contains(cmdStr, want) {
			t.Fatalf("expected %q in arm64 args:\n%s", want, cmdStr)
		}
	}
	if strings.Contains(cmdStr, "-enable-kvm") || strings.Contains(cmdStr, "-cpu host") {
		t.Fatalf("cross-arch arm64 launch on amd64 must not enable KVM:\n%s", cmdStr)
	}
}

func TestPrepareMultiNodeSeededDataAndDualNet(t *testing.T) {
	bundleDir := t.TempDir()
	kver := "6.8.0-163-generic"
	kdir := filepath.Join(bundleDir, "kernel", kver)

	vmlinuzSHA := shaFile(t, filepath.Join(kdir, "vmlinuz"), []byte("FAKE-VMLINUZ"))
	layer0SHA := shaFile(t, filepath.Join(bundleDir, "layers", "00-base.erofs"), []byte("FAKE-BASE"))
	layer1SHA := shaFile(t, filepath.Join(bundleDir, "layers", "01-worker.erofs"), []byte("FAKE-WORKER"))
	data0SHA := shaFile(t, filepath.Join(bundleDir, "data", "data-containerd.base.ext4"), make([]byte, 4096))
	data1SHA := shaFile(t, filepath.Join(bundleDir, "data", "data-fuse.base.ext4"), make([]byte, 4096))
	_ = shaFile(t, filepath.Join(bundleDir, "initramfs", "micro-initramfs.amd64.cpio.gz"), []byte("FAKE-INITRD"))

	km := &spec.KernelMeta{
		SchemaVersion: spec.CurrentSchemaVersion,
		Arch:          spec.ArchAMD64,
		Version:       kver,
		KernelRelease: spec.KernelRelease{Major: 6, Minor: 8, Patch: 0},
		Artifacts:     spec.KernelArtifacts{Image: "vmlinuz", ImageSHA256: vmlinuzSHA},
		Capabilities: spec.KernelCapabilities{
			FS:     spec.FSCapabilities{EROFS: true, EROFSProfile: spec.EROFSProfile54LZ4HC, OverlayFS: true, Ext4: true},
			Virtio: spec.VirtioCapabilities{Blk: true, Serial: true},
		},
		CmdlineDefaults: []string{"net.ifnames=0"},
	}
	kmBytes, _ := spec.MarshalKernelMeta(km)
	metaSHA := shaFile(t, filepath.Join(kdir, "kernel-meta.json"), kmBytes)

	m := &spec.VMManifest{
		SchemaVersion: spec.CurrentSchemaVersion,
		Arch:          spec.ArchAMD64,
		StorageMode:   spec.StorageModeLayeredOverlay,
		Kernel:        spec.KernelRef{Version: kver, Dir: "kernel/" + kver, MetaSHA256: metaSHA},
		RootfsLayers: []spec.RootfsLayer{
			{ID: "00-base", Serial: "dqd-layer-00", Path: "layers/00-base.erofs", Format: spec.FormatEROFS, SizeBytes: 9, SHA256: layer0SHA},
			{ID: "01-worker", Serial: "dqd-layer-01", Path: "layers/01-worker.erofs", Format: spec.FormatEROFS, SizeBytes: 11, SHA256: layer1SHA},
		},
		RWDisk: spec.RWDisk{Serial: spec.RWDiskSerial, SizeMB: 32, Format: spec.FormatQCOW2},
		DataMounts: []spec.DataMount{
			{ID: "containerd", Mountpoint: "/var/lib/containerd", Mode: spec.DataMountSeeded, Serial: "dqd-data-00", BaseImage: "data/data-containerd.base.ext4", BaseFormat: spec.FormatExt4, BaseSHA256: data0SHA},
			{ID: "containerd-fuse-overlayfs", Mountpoint: "/var/lib/containerd-fuse-overlayfs", Mode: spec.DataMountSeeded, Serial: "dqd-data-01", BaseImage: "data/data-fuse.base.ext4", BaseFormat: spec.FormatExt4, BaseSHA256: data1SHA},
		},
		Guest:      spec.GuestSpec{Init: "/sbin/init", Console: "ttyS0", SSHPort: 22},
		Provenance: spec.Provenance{SourceImageDigest: layer1SHA},
	}
	mBytes, err := spec.MarshalManifest(m)
	if err != nil {
		t.Fatalf("MarshalManifest: %v", err)
	}
	manifestPath := filepath.Join(bundleDir, "vm-manifest.json")
	_ = os.WriteFile(manifestPath, mBytes, 0o644)

	// Two independent node workdirs sharing the exact same read-only base bundle.
	workMaster := t.TempDir()
	workWorker := t.TempDir()
	prepMaster, err := Prepare(LaunchConfig{
		ManifestPath:   manifestPath,
		WorkDir:        workMaster,
		VerifyHashes:   true,
		QemuDualNet:    true,
		QemuSocketList: ":1234",
	})
	if err != nil {
		t.Fatalf("Prepare master: %v", err)
	}
	prepWorker, err := Prepare(LaunchConfig{
		ManifestPath:   manifestPath,
		WorkDir:        workWorker,
		VerifyHashes:   true,
		QemuDualNet:    true,
		QemuSocketConn: "master:1234",
	})
	if err != nil {
		t.Fatalf("Prepare worker: %v", err)
	}

	// Verify both nodes created distinct writable qcow2 overlays for both seeded disks.
	for _, wd := range []string{workMaster, workWorker} {
		for _, fn := range []string{"dqd-data-00.qcow2", "dqd-data-01.qcow2", "dqd-root-rw.qcow2"} {
			if _, err := os.Stat(filepath.Join(wd, fn)); err != nil {
				t.Fatalf("missing overlay %s in %s: %v", fn, wd, err)
			}
		}
	}
	wCmd := prepWorker.FormatCommandLine()
	for _, want := range []string{
		"serial=dqd-data-00",
		"serial=dqd-data-01",
		"dqd.data=containerd:seeded:dqd-data-00:/var/lib/containerd,containerd-fuse-overlayfs:seeded:dqd-data-01:/var/lib/containerd-fuse-overlayfs",
		"socket,connect=master:1234,model=virtio",
	} {
		if !strings.Contains(wCmd, want) {
			t.Fatalf("expected %q in worker QEMU args:\n%s", want, wCmd)
		}
	}
	if !strings.Contains(prepMaster.FormatCommandLine(), "socket,listen=:1234,model=virtio") {
		t.Fatalf("expected socket listen in master QEMU args:\n%s", prepMaster.FormatCommandLine())
	}
}

func TestPrepareAgentChannelCapabilityGated(t *testing.T) {
	makeFixture := func(virtioSerial bool) string {
		bundleDir := t.TempDir()
		kver := "6.8.0-163-generic"
		kdir := filepath.Join(bundleDir, "kernel", kver)
		vmlinuzSHA := shaFile(t, filepath.Join(kdir, "vmlinuz"), []byte("FAKE-VMLINUZ"))
		layerSHA := shaFile(t, filepath.Join(bundleDir, "layers", "00-base.erofs"), []byte("FAKE-EROFS"))
		_ = shaFile(t, filepath.Join(bundleDir, "initramfs", "micro-initramfs.amd64.cpio.gz"), []byte("FAKE-INITRD"))

		km := &spec.KernelMeta{
			SchemaVersion: spec.CurrentSchemaVersion,
			Arch:          spec.ArchAMD64,
			Version:       kver,
			KernelRelease: spec.KernelRelease{Major: 6, Minor: 8, Patch: 0},
			Artifacts:     spec.KernelArtifacts{Image: "vmlinuz", ImageSHA256: vmlinuzSHA},
			Capabilities: spec.KernelCapabilities{
				FS:     spec.FSCapabilities{EROFS: true, EROFSProfile: spec.EROFSProfile54LZ4HC, OverlayFS: true, Ext4: true},
				Virtio: spec.VirtioCapabilities{Blk: true, Serial: virtioSerial},
			},
		}
		kmBytes, _ := spec.MarshalKernelMeta(km)
		metaSHA := shaFile(t, filepath.Join(kdir, "kernel-meta.json"), kmBytes)

		m := &spec.VMManifest{
			SchemaVersion: spec.CurrentSchemaVersion,
			Arch:          spec.ArchAMD64,
			StorageMode:   spec.StorageModeLayeredOverlay,
			Kernel:        spec.KernelRef{Version: kver, Dir: "kernel/" + kver, MetaSHA256: metaSHA},
			RootfsLayers: []spec.RootfsLayer{{
				ID: "00-base", Serial: "dqd-layer-00", Path: "layers/00-base.erofs",
				Format: spec.FormatEROFS, SizeBytes: 10, SHA256: layerSHA,
			}},
			RWDisk: spec.RWDisk{Serial: spec.RWDiskSerial, SizeMB: 32, Format: spec.FormatQCOW2},
			Guest: spec.GuestSpec{
				Init:    "/sbin/init",
				Console: "ttyS0",
				SSHPort: 22,
				Agent: &spec.GuestAgentSpec{
					Enabled:   true,
					Transport: spec.AgentTransportVirtioSerial,
					PortName:  spec.DefaultAgentPortName,
					TCPPort:   spec.DefaultAgentTCPPort,
				},
			},
			Provenance: spec.Provenance{SourceImageDigest: layerSHA},
		}
		mBytes, err := spec.MarshalManifest(m)
		if err != nil {
			t.Fatalf("MarshalManifest: %v", err)
		}
		manifestPath := filepath.Join(bundleDir, "vm-manifest.json")
		_ = os.WriteFile(manifestPath, mBytes, 0o644)
		return manifestPath
	}

	// 1. Kernel supports virtio-serial -> agent enabled and virtserialport attached.
	prepOK, err := Prepare(LaunchConfig{ManifestPath: makeFixture(true), WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Prepare(serial=true): %v", err)
	}
	if !prepOK.AgentEnabled || prepOK.AgentTCPPort != 2222 || prepOK.AgentSocket == "" {
		t.Fatalf("expected agent enabled on :2222, got %+v", prepOK)
	}
	cmdStr := prepOK.FormatCommandLine()
	for _, want := range []string{"-device virtio-serial-pci", "virtserialport,chardev=dqd_agent,name=org.ctrsploit.dqd.agent"} {
		if !strings.Contains(cmdStr, want) {
			t.Fatalf("expected %q in QEMU args:\n%s", want, cmdStr)
		}
	}

	// 2. Kernel lacks virtio-serial -> agent gracefully disabled (SSH fallback).
	prepNoSerial, err := Prepare(LaunchConfig{ManifestPath: makeFixture(false), WorkDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Prepare(serial=false): %v", err)
	}
	if prepNoSerial.AgentEnabled || strings.Contains(prepNoSerial.FormatCommandLine(), "virtio-serial-pci") {
		t.Fatalf("agent must disable cleanly when kernel lacks virtio-serial: %+v", prepNoSerial)
	}

	// 3. Explicit DisableAgent -> disabled.
	prepDisabled, err := Prepare(LaunchConfig{ManifestPath: makeFixture(true), WorkDir: t.TempDir(), DisableAgent: true})
	if err != nil {
		t.Fatalf("Prepare(DisableAgent): %v", err)
	}
	if prepDisabled.AgentEnabled {
		t.Fatalf("expected agent disabled when DisableAgent=true")
	}
}

