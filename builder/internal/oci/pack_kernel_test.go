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
		if hdr.Name == "dqd/kernel/kernel-meta.json" {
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
		t.Fatal("missing dqd/kernel/kernel-meta.json in standard kernel OCI image")
	}
	if stdMeta.Debug != nil {
		t.Fatalf("expected standard kernel image to omit debug metadata, got %+v", stdMeta.Debug)
	}
}
