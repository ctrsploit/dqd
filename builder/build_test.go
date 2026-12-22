package builder

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ctrsploit/dqd/builder/internal/disk"
	"github.com/ctrsploit/dqd/builder/internal/oci"
	"github.com/ctrsploit/dqd/builder/spec"
)

func writeSyntheticOCILayout(t *testing.T, dir string, rawTar []byte) {
	t.Helper()
	blobDir := filepath.Join(dir, "blobs", "sha256")
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		t.Fatalf("mkdir blobs: %v", err)
	}
	writeBlob := func(b []byte) (string, int64) {
		sum := sha256.Sum256(b)
		h := hex.EncodeToString(sum[:])
		if err := os.WriteFile(filepath.Join(blobDir, h), b, 0o644); err != nil {
			t.Fatalf("write blob: %v", err)
		}
		return "sha256:" + h, int64(len(b))
	}

	diffSum := sha256.Sum256(rawTar)
	diffID := "sha256:" + hex.EncodeToString(diffSum[:])

	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	_, _ = gw.Write(rawTar)
	_ = gw.Close()
	layerDigest, layerSize := writeBlob(gz.Bytes())

	cfg := oci.ImageConfig{Architecture: "amd64", OS: "linux"}
	cfg.RootFS.Type = "layers"
	cfg.RootFS.DiffIDs = []string{diffID}
	cfgBytes, _ := json.Marshal(cfg)
	cfgDigest, cfgSize := writeBlob(cfgBytes)

	mf := oci.Manifest{
		SchemaVersion: 2,
		MediaType:     oci.MediaTypeOCIImageManifest,
		Config:        oci.Descriptor{MediaType: oci.MediaTypeOCIImageConfig, Digest: cfgDigest, Size: cfgSize},
		Layers:        []oci.Descriptor{{MediaType: oci.MediaTypeOCILayerTarGzip, Digest: layerDigest, Size: layerSize}},
	}
	mfBytes, _ := json.Marshal(mf)
	mfDigest, mfSize := writeBlob(mfBytes)

	idx := oci.Index{
		SchemaVersion: 2,
		MediaType:     oci.MediaTypeOCIImageIndex,
		Manifests: []oci.Descriptor{{
			MediaType: oci.MediaTypeOCIImageManifest,
			Digest:    mfDigest,
			Size:      mfSize,
			Platform:  &oci.Platform{OS: "linux", Architecture: "amd64"},
		}},
	}
	idxBytes, _ := json.Marshal(idx)
	_ = os.WriteFile(filepath.Join(dir, "index.json"), idxBytes, 0o644)
	_ = os.WriteFile(filepath.Join(dir, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o644)
}

func TestBuildEndToEndSingleLayer(t *testing.T) {
	if !disk.HasTool(spec.FormatSquashFS) && !disk.HasTool(spec.FormatEROFS) {
		t.Skip("neither sqfstar nor mkfs.erofs installed")
	}

	var layer bytes.Buffer
	tw := tar.NewWriter(&layer)
	addReg := func(name string, mode int64, body []byte) {
		_ = tw.WriteHeader(&tar.Header{
			Format:   tar.FormatPAX,
			Name:     name,
			Typeflag: tar.TypeReg,
			Mode:     mode,
			Size:     int64(len(body)),
		})
		_, _ = tw.Write(body)
	}
	kver := "6.8.0-79-generic"
	addReg(".dockerenv", 0o644, nil)
	addReg("usr/lib/systemd/systemd", 0o755, []byte("ELF-SYSTEMD"))
	addReg("usr/lib/systemd/system/serial-getty@.service", 0o644, []byte("[Unit]\n"))
	addReg("usr/lib/systemd/system/ssh.service", 0o644, []byte("[Unit]\n"))
	addReg("etc/ssh/sshd_config.d/00-base.conf", 0o644, []byte("# base\n"))
	addReg("boot/vmlinuz-"+kver, 0o644, []byte("FAKE-VMLINUZ"))
	addReg("boot/config-"+kver, 0o644, []byte("CONFIG_EROFS_FS=m\nCONFIG_EROFS_FS_ZIP=y\nCONFIG_SQUASHFS=m\nCONFIG_SQUASHFS_LZ4=y\nCONFIG_OVERLAY_FS=y\nCONFIG_EXT4_FS=y\nCONFIG_VIRTIO_BLK=y\n"))
	addReg("usr/lib/modules/"+kver+"/modules.dep", 0o644, []byte("kernel/fs/erofs/erofs.ko:\n"))
	addReg("usr/lib/modules/"+kver+"/modules.builtin", 0o644, []byte("kernel/fs/ext4/ext4.ko\nkernel/fs/overlayfs/overlay.ko\nkernel/drivers/block/virtio_blk.ko\n"))
	addReg("usr/lib/modules/"+kver+"/kernel/fs/erofs/erofs.ko", 0o644, []byte("\x7fELF-EROFS"))
	_ = tw.Close()

	ociDir := t.TempDir()
	writeSyntheticOCILayout(t, ociDir, layer.Bytes())

	outDir := t.TempDir()
	res, err := Build(context.Background(), BuildRequest{
		OCILayoutDir:     ociDir,
		OutDir:           outDir,
		Hostname:         "ubuntu24",
		SSHAuthorizedKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITest test@dqd",
	})
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}

	if _, err := os.Stat(res.ManifestPath); err != nil {
		t.Fatalf("vm-manifest.json missing: %v", err)
	}
	if err := spec.ValidateCompatibility(res.Manifest, res.KernelMeta); err != nil {
		t.Fatalf("compatibility check failed: %v", err)
	}
	if res.Manifest.Guest.Init != "/usr/lib/systemd/systemd" {
		t.Fatalf("unexpected guest.init %q", res.Manifest.Guest.Init)
	}
	if len(res.Manifest.Provenance.StrippedPaths) == 0 || len(res.Manifest.Provenance.InjectedPaths) == 0 {
		t.Fatalf("expected stripped and injected provenance paths, got %+v", res.Manifest.Provenance)
	}
}

func TestBuildIncrementalLayeredAndAutoDataMounts(t *testing.T) {
	if !disk.HasTool(spec.FormatSquashFS) && !disk.HasTool(spec.FormatEROFS) {
		t.Skip("neither sqfstar nor mkfs.erofs installed")
	}

	makeTar := func(files map[string][]byte) []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for name, body := range files {
			_ = tw.WriteHeader(&tar.Header{
				Format:   tar.FormatPAX,
				Name:     name,
				Typeflag: tar.TypeReg,
				Mode:     0o755,
				Size:     int64(len(body)),
			})
			_, _ = tw.Write(body)
		}
		_ = tw.Close()
		return buf.Bytes()
	}

	kver := "6.8.0-79-generic"
	baseLayer := makeTar(map[string][]byte{
		"usr/lib/systemd/systemd":                                []byte("ELF-SYSTEMD"),
		"usr/lib/systemd/system/serial-getty@.service":           []byte("[Unit]\n"),
		"boot/vmlinuz-" + kver:                                   []byte("FAKE-VMLINUZ"),
		"boot/config-" + kver:                                    []byte("CONFIG_EROFS_FS=m\nCONFIG_EROFS_FS_ZIP=y\nCONFIG_SQUASHFS=m\nCONFIG_SQUASHFS_LZ4=y\nCONFIG_OVERLAY_FS=y\nCONFIG_EXT4_FS=y\nCONFIG_VIRTIO_BLK=y\n"),
		"usr/lib/modules/" + kver + "/modules.dep":               []byte("kernel/fs/erofs/erofs.ko:\n"),
		"usr/lib/modules/" + kver + "/modules.builtin":           []byte("kernel/fs/ext4/ext4.ko\nkernel/fs/overlayfs/overlay.ko\nkernel/drivers/block/virtio_blk.ko\n"),
		"usr/lib/modules/" + kver + "/kernel/fs/erofs/erofs.ko":  []byte("\x7fELF-EROFS"),
	})
	runcDelta := makeTar(map[string][]byte{
		"usr/local/sbin/runc": []byte("ELF-RUNC-BINARY"),
	})
	dockerDelta := makeTar(map[string][]byte{
		"usr/bin/dockerd":    []byte("ELF-DOCKERD"),
		"usr/bin/containerd": []byte("ELF-CONTAINERD"),
	})

	baseOCI := t.TempDir()
	writeMultiLayerOCILayout(t, baseOCI, [][]byte{baseLayer})
	runcOCI := t.TempDir()
	writeMultiLayerOCILayout(t, runcOCI, [][]byte{baseLayer, runcDelta})
	dockerOCI := t.TempDir()
	writeMultiLayerOCILayout(t, dockerOCI, [][]byte{baseLayer, dockerDelta})

	baseOut := t.TempDir()
	baseRes, err := Build(context.Background(), BuildRequest{
		OCILayoutDir: baseOCI,
		OutDir:       baseOut,
		LayerID:      "00-ubuntu-24.04",
		Hostname:     "ubuntu24",
	})
	if err != nil {
		t.Fatalf("Build base: %v", err)
	}

	runcOut := t.TempDir()
	runcRes, err := Build(context.Background(), BuildRequest{
		OCILayoutDir:       runcOCI,
		ParentOCILayoutDir: baseOCI,
		ParentBundleDir:    baseOut,
		OutDir:             runcOut,
		LayerID:            "01-runc-v1.5.2",
		Hostname:           "runc-1-5-2",
	})
	if err != nil {
		t.Fatalf("Build runc delta: %v", err)
	}

	dockerOut := t.TempDir()
	dockerRes, err := Build(context.Background(), BuildRequest{
		OCILayoutDir:       dockerOCI,
		ParentOCILayoutDir: baseOCI,
		ParentBundleDir:    baseOut,
		OutDir:             dockerOut,
		LayerID:            "01-docker-v29.4.1",
		Hostname:           "docker-29-4-1",
	})
	if err != nil {
		t.Fatalf("Build docker delta: %v", err)
	}

	// Verify shared base layer SHA256 is bit-for-bit identical across all 3 bundles.
	if len(runcRes.Manifest.RootfsLayers) != 2 || len(dockerRes.Manifest.RootfsLayers) != 2 {
		t.Fatalf("expected 2 rootfs layers on delta bundles")
	}
	if runcRes.Manifest.RootfsLayers[0].SHA256 != baseRes.LayerSHA256 ||
		dockerRes.Manifest.RootfsLayers[0].SHA256 != baseRes.LayerSHA256 {
		t.Fatalf("base layer SHA256 drifted across child bundles")
	}
	if runcRes.Manifest.RootfsLayers[1].Serial != spec.LayerSerial(1) {
		t.Fatalf("expected dqd-layer-01, got %q", runcRes.Manifest.RootfsLayers[1].Serial)
	}

	// Verify docker bundle auto-detected empty /var/lib/docker and /var/lib/containerd mounts.
	foundMounts := map[string]spec.DataMountMode{}
	for _, dm := range dockerRes.Manifest.DataMounts {
		foundMounts[dm.Mountpoint] = dm.Mode
	}
	if foundMounts["/var/lib/docker"] != spec.DataMountEmpty || foundMounts["/var/lib/containerd"] != spec.DataMountEmpty {
		t.Fatalf("expected empty data_mounts for docker & containerd, got %+v", dockerRes.Manifest.DataMounts)
	}

	// Guard: OutDir == ParentBundleDir must fail instead of mutating parent in place.
	if _, err := Build(context.Background(), BuildRequest{
		OCILayoutDir:       runcOCI,
		ParentOCILayoutDir: baseOCI,
		ParentBundleDir:    baseOut,
		OutDir:             baseOut,
	}); err == nil {
		t.Fatal("expected error when OutDir equals ParentBundleDir")
	}

	// Child delta populating /var/lib/containerd must drop inherited empty mount
	// (so pre-populated images are never shadowed) while keeping untouched /var/lib/docker.
	seededDelta := makeTar(map[string][]byte{
		"var/lib/containerd/io.containerd.content.v1.content/blobs/sha256/abc": []byte("PRELOADED"),
	})
	seededOCI := t.TempDir()
	writeMultiLayerOCILayout(t, seededOCI, [][]byte{baseLayer, dockerDelta, seededDelta})

	// Build an older kernel bundle (4.15) with Ext4DisableFeatures=["orphan_file"] to verify refresh.
	olderKDir := t.TempDir()
	k415 := "4.15.0-200-generic"
	writeKFile := func(name, content string) string {
		p := filepath.Join(olderKDir, name)
		_ = os.WriteFile(p, []byte(content), 0o644)
		sum := sha256.Sum256([]byte(content))
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	v415SHA := writeKFile("vmlinuz", "FAKE-VMLINUZ-4.15")
	bm415SHA := writeKFile("boot-modules.cpio.gz", "FAKE-BOOT-MODS")
	mod415SHA := writeKFile("modules.img", "FAKE-MODS-IMG")
	km415 := &spec.KernelMeta{
		SchemaVersion: spec.CurrentSchemaVersion,
		Arch:          spec.ArchAMD64,
		Version:       k415,
		KernelRelease: spec.KernelRelease{Major: 4, Minor: 15, Patch: 0},
		Artifacts: spec.KernelArtifacts{
			Image:             "vmlinuz",
			ImageSHA256:       v415SHA,
			BootModules:       "boot-modules.cpio.gz",
			BootModulesSHA256: bm415SHA,
			ModulesImg:        "modules.img",
			ModulesImgSHA256:  mod415SHA,
			ModulesFormat:     spec.FormatSquashFS,
		},
		Capabilities: spec.KernelCapabilities{
			FS: spec.FSCapabilities{
				EROFS:               dockerRes.LayerFormat == spec.FormatEROFS,
				EROFSProfile:        spec.EROFSProfile54LZ4HC,
				SquashFS:            true,
				SquashFSComp:        []string{"gzip", "lz4"},
				OverlayFS:           true,
				Ext4:                true,
				Ext4DisableFeatures: []string{"orphan_file"},
			},
			Virtio: spec.VirtioCapabilities{Blk: true, Serial: true},
		},
	}
	km415Bytes, err := spec.MarshalKernelMeta(km415)
	if err != nil {
		t.Fatalf("MarshalKernelMeta 4.15: %v", err)
	}
	_ = os.WriteFile(filepath.Join(olderKDir, "kernel-meta.json"), km415Bytes, 0o644)

	seededOut := t.TempDir()
	seededRes, err := Build(context.Background(), BuildRequest{
		OCILayoutDir:       seededOCI,
		ParentOCILayoutDir: dockerOCI,
		ParentBundleDir:    dockerOut,
		KernelBundleDir:    olderKDir,
		OutDir:             seededOut,
		LayerID:            "02-seeded-k8s",
	})
	if err != nil {
		t.Fatalf("Build seeded child with older kernel: %v", err)
	}
	seededMounts := map[string]spec.DataMountMode{}
	for _, dm := range seededRes.Manifest.DataMounts {
		seededMounts[dm.Mountpoint] = dm.Mode
	}
	if _, shadowed := seededMounts["/var/lib/containerd"]; shadowed {
		t.Fatalf("expected inherited empty /var/lib/containerd mount to be dropped when child populates it: %+v", seededRes.Manifest.DataMounts)
	}
	if seededMounts["/var/lib/docker"] != spec.DataMountEmpty {
		t.Fatalf("expected untouched /var/lib/docker empty mount to remain, got %+v", seededRes.Manifest.DataMounts)
	}
	if len(seededRes.Manifest.RWDisk.Ext4DisableFeatures) != 1 || seededRes.Manifest.RWDisk.Ext4DisableFeatures[0] != "orphan_file" {
		t.Fatalf("expected RWDisk.Ext4DisableFeatures refreshed from swapped older kernel, got %+v", seededRes.Manifest.RWDisk.Ext4DisableFeatures)
	}
}

