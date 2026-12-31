package oci

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/ctrsploit/dqd/builder/spec"
)

func TestPackKernelLayerSharingAndDebugSplit(t *testing.T) {
	tmp := t.TempDir()
	kDir := filepath.Join(tmp, "kbundle")
	if err := os.MkdirAll(filepath.Join(kDir, "debug"), 0o755); err != nil {
		t.Fatal(err)
	}

	writeHash := func(rel string, body []byte) string {
		t.Helper()
		p := filepath.Join(kDir, filepath.FromSlash(rel))
		if err := os.WriteFile(p, body, 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(body)
		return "sha256:" + hex.EncodeToString(sum[:])
	}

	imgSHA := writeHash("vmlinuz", []byte("FAKE-VMLINUZ-PAYLOAD"))
	bootSHA := writeHash("boot-modules.cpio.gz", []byte("FAKE-BOOT-MODS"))
	modsSHA := writeHash("modules.img", []byte("FAKE-MODS-IMG"))
	vmlinuxSHA := writeHash("debug/vmlinux", []byte("FAKE-DWARF-VMLINUX-ELF"))
	writeHash("debug/config", []byte("CONFIG_EROFS_FS=y\n"))

	km := &spec.KernelMeta{
		SchemaVersion: spec.CurrentSchemaVersion,
		Arch:          spec.ArchAMD64,
		Version:       "6.8.0-149-generic",
		KernelRelease: spec.KernelRelease{Major: 6, Minor: 8, Patch: 0},
		Artifacts: spec.KernelArtifacts{
			Image:             "vmlinuz",
			ImageSHA256:       imgSHA,
			BootModules:       "boot-modules.cpio.gz",
			BootModulesSHA256: bootSHA,
			ModulesImg:        "modules.img",
			ModulesImgSHA256:  modsSHA,
			ModulesFormat:     spec.FormatEROFS,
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
		Debug: &spec.KernelDebug{
			Vmlinux:       "debug/vmlinux",
			VmlinuxSHA256: vmlinuxSHA,
			Config:        "debug/config",
		},
	}
	metaBytes, err := spec.MarshalKernelMeta(km)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kDir, "kernel-meta.json"), metaBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	stdOut := filepath.Join(tmp, "oci-std")
	dbgOut := filepath.Join(tmp, "oci-dbg")

	stdRes, err := PackKernel(PackKernelRequest{
		KernelBundleDir: kDir,
		OutOCIDir:       stdOut,
		IncludeDebug:    false,
		DockerLoadRefs:  []string{"example.local/kernel:6.8.0-149"},
	})
	if err != nil {
		t.Fatalf("PackKernel(std): %v", err)
	}
	dbgRes, err := PackKernel(PackKernelRequest{
		KernelBundleDir: kDir,
		OutOCIDir:       dbgOut,
		IncludeDebug:    true,
		DockerLoadRefs:  []string{"example.local/kernel:6.8.0-149-dbg"},
	})
	if err != nil {
		t.Fatalf("PackKernel(dbg): %v", err)
	}

	if len(stdRes.Layers) != 2 {
		t.Fatalf("std layers = %d, want 2 (payload + meta)", len(stdRes.Layers))
	}
	if len(dbgRes.Layers) != 3 {
		t.Fatalf("dbg layers = %d, want 3 (payload + debug + meta)", len(dbgRes.Layers))
	}
	if stdRes.Layers[0].Digest != dbgRes.Layers[0].Digest {
		t.Fatalf("Layer 0 digest mismatch between std (%s) and dbg (%s)", stdRes.Layers[0].Digest, dbgRes.Layers[0].Digest)
	}

	// Verify standard image kernel-meta.json strips debug fields.
	stdLayout, err := OpenLayout(stdOut)
	if err != nil {
		t.Fatal(err)
	}
	stdImg, err := stdLayout.ResolveImage(spec.ArchAMD64)
	if err != nil {
		t.Fatal(err)
	}
	metaTarRC, err := stdImg.OpenLayerTar(stdImg.Layers[1])
	if err != nil {
		t.Fatal(err)
	}
	defer metaTarRC.Close()
	tr := tar.NewReader(metaTarRC)
	var stdMeta *spec.KernelMeta
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Name == "dqd/kernel/6.8.0-149-generic/kernel-meta.json" {
			b, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			stdMeta, err = spec.ParseKernelMeta(b)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if stdMeta == nil {
		t.Fatal("missing dqd/kernel/6.8.0-149-generic/kernel-meta.json in standard kernel OCI image")
	}
	if stdMeta.Debug != nil {
		t.Fatalf("expected standard kernel image to omit debug metadata, got %+v", stdMeta.Debug)
	}
}

func TestPackKernelAlignmentWithPackSplitKernelPayload(t *testing.T) {
	tmp := t.TempDir()
	kver := "6.8.0-142-generic"

	// 1. Build a standalone kernel bundle (with debug artifacts so we test both
	//    standard and -dbg PackKernel invocations).
	kDir := filepath.Join(tmp, "kbundle")
	if err := os.MkdirAll(filepath.Join(kDir, "debug"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeHash := func(root, rel string, body []byte) (string, int64) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, body, 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(body)
		return "sha256:" + hex.EncodeToString(sum[:]), int64(len(body))
	}

	vmlinuzBytes := []byte("VMLINUZ-6.8.0-142-GENERIC-BYTES")
	bootBytes := []byte("BOOT-MODULES-6.8.0-142-BYTES")
	modsBytes := []byte("MODULES-IMG-6.8.0-142-BYTES")
	vmlinuxBytes := []byte("VMLINUX-DEBUG-ELF-BYTES")
	cfgBytes := []byte("CONFIG_EROFS_FS=y\n")

	imgSHA, _ := writeHash(kDir, "vmlinuz", vmlinuzBytes)
	bootSHA, _ := writeHash(kDir, "boot-modules.cpio.gz", bootBytes)
	modsSHA, _ := writeHash(kDir, "modules.img", modsBytes)
	vmlinuxSHA, _ := writeHash(kDir, "debug/vmlinux", vmlinuxBytes)
	writeHash(kDir, "debug/config", cfgBytes)

	kmWithDebug := &spec.KernelMeta{
		SchemaVersion: spec.CurrentSchemaVersion,
		Arch:          spec.ArchAMD64,
		Version:       kver,
		KernelRelease: spec.KernelRelease{Major: 6, Minor: 8, Patch: 0},
		Artifacts: spec.KernelArtifacts{
			Image:             "vmlinuz",
			ImageSHA256:       imgSHA,
			BootModules:       "boot-modules.cpio.gz",
			BootModulesSHA256: bootSHA,
			ModulesImg:        "modules.img",
			ModulesImgSHA256:  modsSHA,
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
		Debug: &spec.KernelDebug{
			Vmlinux:       "debug/vmlinux",
			VmlinuxSHA256: vmlinuxSHA,
			Config:        "debug/config",
		},
	}
	kmWithDebugBytes, err := spec.MarshalKernelMeta(kmWithDebug)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kDir, "kernel-meta.json"), kmWithDebugBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	stdKernelRes, err := PackKernel(PackKernelRequest{
		KernelBundleDir: kDir,
		OutOCIDir:       filepath.Join(tmp, "kernel-oci-std"),
		IncludeDebug:    false,
	})
	if err != nil {
		t.Fatalf("PackKernel(std): %v", err)
	}
	dbgKernelRes, err := PackKernel(PackKernelRequest{
		KernelBundleDir: kDir,
		OutOCIDir:       filepath.Join(tmp, "kernel-oci-dbg"),
		IncludeDebug:    true,
	})
	if err != nil {
		t.Fatalf("PackKernel(dbg): %v", err)
	}

	// 2. Build a VM bundle referencing the same kernel (without debug, matching
	//    standard kernel/* extraction via V2_KERNEL_ENV).
	vmBundle := filepath.Join(tmp, "vm-bundle")
	writeHash(vmBundle, "kernel/"+kver+"/vmlinuz", vmlinuzBytes)
	writeHash(vmBundle, "kernel/"+kver+"/boot-modules.cpio.gz", bootBytes)
	writeHash(vmBundle, "kernel/"+kver+"/modules.img", modsBytes)
	kmStd := *kmWithDebug
	kmStd.Debug = nil
	kmStdBytes, err := spec.MarshalKernelMeta(&kmStd)
	if err != nil {
		t.Fatal(err)
	}
	metaSHA, _ := writeHash(vmBundle, "kernel/"+kver+"/kernel-meta.json", kmStdBytes)
	layerSHA, layerSz := writeHash(vmBundle, "layers/00-base.erofs", []byte("ROOTFS-BASE-BYTES"))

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
			ID:        "00-ubuntu-24.04",
			Serial:    spec.LayerSerial(0),
			Path:      "layers/00-base.erofs",
			Format:    spec.FormatEROFS,
			SizeBytes: layerSz,
			SHA256:    layerSHA,
		}},
		RWDisk:     spec.RWDisk{Serial: spec.RWDiskSerial, SizeMB: 10240, Format: spec.FormatQCOW2},
		Guest:      spec.GuestSpec{Init: "/sbin/init", Console: "ttyS0", SSHPort: 22},
		Provenance: spec.Provenance{SourceImageDigest: metaSHA},
	}
	mBytes, err := spec.MarshalManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmBundle, "vm-manifest.json"), mBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	rtDir := filepath.Join(tmp, "rt-oci")
	WriteTestLayout(t, rtDir, spec.ArchAMD64, [][]byte{makeSingleFileTar(t, "usr/local/bin/dqd-launch", "LAUNCH")}, true)

	// 3. Pack with SplitKernelPayload: true -> kernel-payload & kernel-meta digests
	//    must match PackKernel Layer 0 and Top Layer byte-for-byte.
	splitRes, err := Pack(PackRequest{
		RuntimeOCIDir:      rtDir,
		BundleDir:          vmBundle,
		OutOCIDir:          filepath.Join(tmp, "vm-oci-split"),
		SplitKernelPayload: true,
	})
	if err != nil {
		t.Fatalf("Pack(SplitKernelPayload=true): %v", err)
	}

	findRole := func(layers []PackedLayerInfo, role string) (PackedLayerInfo, bool) {
		for _, l := range layers {
			if l.Role == role {
				return l, true
			}
		}
		return PackedLayerInfo{}, false
	}

	splitPayload, ok := findRole(splitRes.Layers, "kernel-payload:"+kver)
	if !ok {
		t.Fatalf("missing kernel-payload:%s layer in SplitKernelPayload=true result: %+v", kver, splitRes.Layers)
	}
	if _, combinedFound := findRole(splitRes.Layers, "kernel:"+kver); combinedFound {
		t.Fatalf("unexpected combined kernel:%s layer when SplitKernelPayload=true", kver)
	}
	splitMeta, ok := findRole(splitRes.Layers, "kernel-meta:"+kver)
	if !ok {
		t.Fatalf("missing kernel-meta:%s layer in SplitKernelPayload=true result: %+v", kver, splitRes.Layers)
	}

	if stdKernelRes.Layers[0].Digest != dbgKernelRes.Layers[0].Digest {
		t.Fatalf("PackKernel std Layer 0 (%s) != dbg Layer 0 (%s)", stdKernelRes.Layers[0].Digest, dbgKernelRes.Layers[0].Digest)
	}
	if splitPayload.Digest != stdKernelRes.Layers[0].Digest || splitPayload.DiffID != stdKernelRes.Layers[0].DiffID {
		t.Fatalf("Pack(SplitKernelPayload=true) kernel-payload (%s, diff=%s) != PackKernel Layer 0 (%s, diff=%s)",
			splitPayload.Digest, splitPayload.DiffID, stdKernelRes.Layers[0].Digest, stdKernelRes.Layers[0].DiffID)
	}
	if splitMeta.Digest != stdKernelRes.Layers[1].Digest || splitMeta.DiffID != stdKernelRes.Layers[1].DiffID {
		t.Fatalf("Pack(SplitKernelPayload=true) kernel-meta (%s, diff=%s) != PackKernel meta layer (%s, diff=%s)",
			splitMeta.Digest, splitMeta.DiffID, stdKernelRes.Layers[1].Digest, stdKernelRes.Layers[1].DiffID)
	}

	// 4. Pack with SplitKernelPayload: false (default) -> preserves legacy combined
	//    kernel:<kver> layer containing kernel-meta.json + kernel artifacts.
	combinedRes, err := Pack(PackRequest{
		RuntimeOCIDir:      rtDir,
		BundleDir:          vmBundle,
		OutOCIDir:          filepath.Join(tmp, "vm-oci-combined"),
		SplitKernelPayload: false,
	})
	if err != nil {
		t.Fatalf("Pack(SplitKernelPayload=false): %v", err)
	}
	if _, ok := findRole(combinedRes.Layers, "kernel:"+kver); !ok {
		t.Fatalf("missing combined kernel:%s layer when SplitKernelPayload=false: %+v", kver, combinedRes.Layers)
	}
	if _, ok := findRole(combinedRes.Layers, "kernel-payload:"+kver); ok {
		t.Fatalf("unexpected kernel-payload:%s layer when SplitKernelPayload=false", kver)
	}
	if _, ok := findRole(combinedRes.Layers, "kernel-meta:"+kver); ok {
		t.Fatalf("unexpected kernel-meta:%s layer when SplitKernelPayload=false", kver)
	}

	// Verify combined layer tar contains both kernel-meta.json and vmlinuz under dqd/kernel/<kver>/.
	combinedLayout, err := OpenLayout(filepath.Join(tmp, "vm-oci-combined"))
	if err != nil {
		t.Fatal(err)
	}
	combinedImg, err := combinedLayout.ResolveImage(spec.ArchAMD64)
	if err != nil {
		t.Fatal(err)
	}
	// Layer order: [0]=runtime, [1]=rootfs:00-ubuntu-24.04, [2]=kernel:<kver>, [3]=manifest
	rc, err := combinedImg.OpenLayerTar(combinedImg.Layers[2])
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	seen := make(map[string]bool)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		seen[hdr.Name] = true
	}
	for _, want := range []string{
		"dqd/kernel/" + kver + "/kernel-meta.json",
		"dqd/kernel/" + kver + "/vmlinuz",
		"dqd/kernel/" + kver + "/boot-modules.cpio.gz",
		"dqd/kernel/" + kver + "/modules.img",
	} {
		if !seen[want] {
			t.Fatalf("combined kernel layer missing %q (seen=%v)", want, seen)
		}
	}
}
