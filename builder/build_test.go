package builder

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/ctrsploit/dqd/builder/internal/disk"
	"github.com/ctrsploit/dqd/builder/internal/fsstream"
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
	addReg("usr/lib/modules/"+kver+"/modules.builtin", 0o644, []byte("kernel/fs/ext4/ext4.ko\nkernel/fs/overlayfs/overlay.ko\nkernel/fs/squashfs/squashfs.ko\nkernel/drivers/block/virtio_blk.ko\n"))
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
		"usr/lib/modules/" + kver + "/modules.builtin":           []byte("kernel/fs/ext4/ext4.ko\nkernel/fs/overlayfs/overlay.ko\nkernel/fs/squashfs/squashfs.ko\nkernel/drivers/block/virtio_blk.ko\n"),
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
	if disk.HasTool(spec.FormatQCOW2) || disk.HasTool(spec.FormatExt4) {
		if seededMounts["/var/lib/containerd"] != spec.DataMountSeeded {
			t.Fatalf("expected populated /var/lib/containerd to promote to seeded mount, got %+v", seededRes.Manifest.DataMounts)
		}
	} else if _, shadowed := seededMounts["/var/lib/containerd"]; shadowed {
		t.Fatalf("expected inherited empty /var/lib/containerd mount to be dropped when child populates it: %+v", seededRes.Manifest.DataMounts)
	}
	if seededMounts["/var/lib/docker"] != spec.DataMountEmpty {
		t.Fatalf("expected untouched /var/lib/docker empty mount to remain, got %+v", seededRes.Manifest.DataMounts)
	}
	if len(seededRes.Manifest.RWDisk.Ext4DisableFeatures) != 1 || seededRes.Manifest.RWDisk.Ext4DisableFeatures[0] != "orphan_file" {
		t.Fatalf("expected RWDisk.Ext4DisableFeatures refreshed from swapped older kernel, got %+v", seededRes.Manifest.RWDisk.Ext4DisableFeatures)
	}
}

func TestBuildSeededDataSharingAcrossMasterAndWorker(t *testing.T) {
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

	kver := "6.8.0-163-generic"
	baseLayer := makeTar(map[string][]byte{
		"usr/lib/systemd/systemd":                              []byte("ELF-SYSTEMD"),
		"usr/lib/systemd/system/serial-getty@.service":         []byte("[Unit]\n"),
		"usr/local/bin/containerd":                             []byte("ELF-CONTAINERD"),
		"boot/vmlinuz-" + kver:                                 []byte("FAKE-VMLINUZ"),
		"boot/config-" + kver:                                  []byte("CONFIG_EROFS_FS=m\nCONFIG_EROFS_FS_ZIP=y\nCONFIG_SQUASHFS=m\nCONFIG_SQUASHFS_LZ4=y\nCONFIG_OVERLAY_FS=y\nCONFIG_EXT4_FS=y\nCONFIG_VIRTIO_BLK=y\n"),
		"usr/lib/modules/" + kver + "/modules.dep":             []byte("kernel/fs/erofs/erofs.ko:\n"),
		"usr/lib/modules/" + kver + "/modules.builtin":         []byte("kernel/fs/ext4/ext4.ko\nkernel/fs/overlayfs/overlay.ko\nkernel/fs/squashfs/squashfs.ko\nkernel/drivers/block/virtio_blk.ko\n"),
		"usr/lib/modules/" + kver + "/kernel/fs/erofs/erofs.ko": []byte("\x7fELF-EROFS"),
	})
	masterDelta := makeTar(map[string][]byte{
		"etc/kubernetes/admin.conf":                                        []byte("MASTER-KUBECONFIG"),
		"var/lib/containerd/io.containerd.content.v1.content/blobs/k8s":    []byte("PREPULLED-K8S-IMAGES"),
		"var/lib/containerd-fuse-overlayfs/metadata.db":                    []byte("PREUNPACKED-SNAPSHOTS"),
	})
	workerDelta := makeTar(map[string][]byte{
		"etc/kubernetes/kubelet.conf":                                      []byte("WORKER-KUBELET"),
		"var/lib/containerd/io.containerd.content.v1.content/blobs/subset": []byte("WORKER-SUBSET"),
	})

	baseOCI := t.TempDir()
	writeMultiLayerOCILayout(t, baseOCI, [][]byte{baseLayer})
	masterOCI := t.TempDir()
	writeMultiLayerOCILayout(t, masterOCI, [][]byte{baseLayer, masterDelta})
	workerOCI := t.TempDir()
	writeMultiLayerOCILayout(t, workerOCI, [][]byte{baseLayer, workerDelta})

	baseOut := t.TempDir()
	baseRes, err := Build(context.Background(), BuildRequest{
		OCILayoutDir: baseOCI,
		OutDir:       baseOut,
		LayerID:      "00-k8s-base",
	})
	if err != nil {
		t.Fatalf("Build base: %v", err)
	}

	// Create a synthetic shared seeded base image (runs even on hosts without dqd-tar2ext4 in PATH).
	sharedBasePath := filepath.Join(t.TempDir(), "shared-containerd.base.qcow2")
	if err := os.WriteFile(sharedBasePath, []byte("SYNTHETIC-SHARED-SEEDED-QCOW2"), 0o644); err != nil {
		t.Fatal(err)
	}

	masterOut := t.TempDir()
	masterRes, err := Build(context.Background(), BuildRequest{
		OCILayoutDir:       masterOCI,
		ParentOCILayoutDir: baseOCI,
		ParentBundleDir:    baseOut,
		OutDir:             masterOut,
		LayerID:            "01-k8s-master",
		DisableAutoDataMnt: true,
		DataMounts: []spec.DataMount{{
			ID:         "containerd",
			Mountpoint: "/var/lib/containerd",
			Mode:       spec.DataMountSeeded,
		}},
		SeededDataSources: map[string]string{
			"/var/lib/containerd": sharedBasePath,
		},
	})
	if err != nil {
		t.Fatalf("Build master: %v", err)
	}

	workerOut := t.TempDir()
	workerRes, err := Build(context.Background(), BuildRequest{
		OCILayoutDir:        workerOCI,
		ParentOCILayoutDir:  baseOCI,
		ParentBundleDir:     baseOut,
		SharedDataBundleDir: masterOut,
		OutDir:              workerOut,
		LayerID:             "01-k8s-worker",
		DisableAutoDataMnt:  true,
	})
	if err != nil {
		t.Fatalf("Build worker: %v", err)
	}

	// Verify shared base layer + shared seeded data base disk have identical SHA256.
	if masterRes.Manifest.RootfsLayers[0].SHA256 != baseRes.LayerSHA256 ||
		workerRes.Manifest.RootfsLayers[0].SHA256 != baseRes.LayerSHA256 {
		t.Fatalf("expected identical base rootfs layer SHA256 across master and worker")
	}
	if len(masterRes.Manifest.DataMounts) != 1 || len(workerRes.Manifest.DataMounts) != 1 {
		t.Fatalf("expected 1 seeded data mount on master and worker, got master=%+v worker=%+v",
			masterRes.Manifest.DataMounts, workerRes.Manifest.DataMounts)
	}
	mDM, wDM := masterRes.Manifest.DataMounts[0], workerRes.Manifest.DataMounts[0]
	if mDM.Mode != spec.DataMountSeeded || wDM.Mode != spec.DataMountSeeded {
		t.Fatalf("expected seeded mode on both nodes, got master=%+v worker=%+v", mDM, wDM)
	}
	if mDM.Serial != "dqd-data-00" || wDM.Serial != "dqd-data-00" {
		t.Fatalf("expected serial dqd-data-00, got master=%q worker=%q", mDM.Serial, wDM.Serial)
	}
	if mDM.BaseSHA256 != wDM.BaseSHA256 || mDM.BaseImage != wDM.BaseImage {
		t.Fatalf("seeded data disk mismatch: master=%+v worker=%+v", mDM, wDM)
	}

	// Verify worker stripped /var/lib/containerd from its delta rootfs provenance.
	stripped := false
	for _, sp := range workerRes.Manifest.Provenance.StrippedPaths {
		if sp == "/var/lib/containerd" {
			stripped = true
		}
	}
	if !stripped {
		t.Fatalf("expected /var/lib/containerd recorded in worker stripped_paths, got %v", workerRes.Manifest.Provenance.StrippedPaths)
	}

	// Verify oci.Pack emits identical shared data:containerd OCI layer digests for master & worker.
	rtOCI := t.TempDir()
	writeSyntheticOCILayout(t, rtOCI, makeTar(map[string][]byte{"usr/local/bin/dqd-launch": []byte("LAUNCH")}))

	mPack, err := oci.Pack(oci.PackRequest{RuntimeOCIDir: rtOCI, BundleDir: masterOut, OutOCIDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Pack master: %v", err)
	}
	wPack, err := oci.Pack(oci.PackRequest{RuntimeOCIDir: rtOCI, BundleDir: workerOut, OutOCIDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Pack worker: %v", err)
	}
	findRole := func(layers []oci.PackedLayerInfo, role string) string {
		for _, l := range layers {
			if l.Role == role {
				return l.Digest
			}
		}
		return ""
	}
	if d1, d2 := findRole(mPack.Layers, "data:containerd"), findRole(wPack.Layers, "data:containerd"); d1 == "" || d1 != d2 {
		t.Fatalf("expected identical packed data:containerd OCI digest across master & worker, got %q vs %q", d1, d2)
	}

	// Guard: OutDir == SharedDataBundleDir must fail instead of mutating shared bundle in place.
	if _, err := Build(context.Background(), BuildRequest{
		OCILayoutDir:        workerOCI,
		ParentOCILayoutDir:  baseOCI,
		ParentBundleDir:     baseOut,
		SharedDataBundleDir: masterOut,
		OutDir:              masterOut,
	}); err == nil {
		t.Fatal("expected error when OutDir equals SharedDataBundleDir")
	}

	// Verify a child inheriting a parent's seeded /var/lib/containerd does NOT get
	// downgraded back to empty even when auto-detection sees /usr/local/bin/containerd
	// in its delta layer without modifying /var/lib/containerd files.
	childDelta := makeTar(map[string][]byte{
		"usr/local/bin/containerd": []byte("UPDATED-CONTAINERD-BIN"),
		"root/cve-poc.sh":          []byte("#!/bin/sh\n"),
	})
	childOCI := t.TempDir()
	writeMultiLayerOCILayout(t, childOCI, [][]byte{baseLayer, masterDelta, childDelta})
	childOut := t.TempDir()
	childRes, err := Build(context.Background(), BuildRequest{
		OCILayoutDir:       childOCI,
		ParentOCILayoutDir: masterOCI,
		ParentBundleDir:    masterOut,
		OutDir:             childOut,
		LayerID:            "02-cve-child",
	})
	if err != nil {
		t.Fatalf("Build child inheriting seeded parent: %v", err)
	}
	if len(childRes.Manifest.DataMounts) != 1 || childRes.Manifest.DataMounts[0].Mode != spec.DataMountSeeded ||
		childRes.Manifest.DataMounts[0].BaseSHA256 != mDM.BaseSHA256 {
		t.Fatalf("expected inherited seeded mount preserved verbatim, got %+v", childRes.Manifest.DataMounts)
	}
}

func TestDetectRuntimeDataMountsBuildkit(t *testing.T) {
	makeTree := func(files map[string][]byte) *fsstream.Tree {
		t.Helper()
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
		raw := buf.Bytes()
		openers := []fsstream.LayerOpener{
			func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(raw)), nil },
		}
		tree, err := fsstream.MergeLayers(openers, fsstream.MergeOptions{})
		if err != nil {
			t.Fatalf("MergeLayers: %v", err)
		}
		return tree
	}

	t.Run("empty_buildkit_detected", func(t *testing.T) {
		tree := makeTree(map[string][]byte{
			"usr/local/bin/buildkitd": []byte("ELF-BUILDKITD"),
		})
		mounts := detectRuntimeDataMounts(tree, nil)
		if len(mounts) != 1 || mounts[0].ID != "buildkit" || mounts[0].Mountpoint != "/var/lib/buildkit" || mounts[0].Mode != spec.DataMountEmpty {
			t.Fatalf("expected empty buildkit mount, got %+v", mounts)
		}
	})

	t.Run("seeded_buildkit_detected_when_ext4_tools_present", func(t *testing.T) {
		stubDir := t.TempDir()
		for _, bin := range []string{"mke2fs", "dqd-tar2ext4"} {
			if _, err := exec.LookPath(bin); err != nil {
				p := filepath.Join(stubDir, bin)
				if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
		}
		t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		tree := makeTree(map[string][]byte{
			"usr/bin/buildkitd":         []byte("ELF-BUILDKITD"),
			"var/lib/buildkit/cache.db": []byte("BUILDKIT-CACHE"),
		})
		mounts := detectRuntimeDataMounts(tree, nil)
		if len(mounts) != 1 || mounts[0].ID != "buildkit" || mounts[0].Mountpoint != "/var/lib/buildkit" || mounts[0].Mode != spec.DataMountSeeded {
			t.Fatalf("expected seeded buildkit mount, got %+v", mounts)
		}
	})

	t.Run("seeded_buildkit_omitted_when_ext4_tools_absent", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		tree := makeTree(map[string][]byte{
			"usr/bin/buildkitd":         []byte("ELF-BUILDKITD"),
			"var/lib/buildkit/cache.db": []byte("BUILDKIT-CACHE"),
		})
		mounts := detectRuntimeDataMounts(tree, nil)
		if len(mounts) != 0 {
			t.Fatalf("expected populated buildkit mount omitted without ext4 tools, got %+v", mounts)
		}
	})
}

func TestBuildIncrementalPromotesCustomEmptyDataMountToSeeded(t *testing.T) {
	if !disk.HasTool(spec.FormatSquashFS) && !disk.HasTool(spec.FormatEROFS) {
		t.Skip("neither sqfstar nor mkfs.erofs installed")
	}
	if _, err := exec.LookPath("mke2fs"); err != nil {
		t.Skip("mke2fs not installed")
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
		"usr/lib/systemd/systemd":                              []byte("ELF-SYSTEMD"),
		"usr/lib/systemd/system/serial-getty@.service":         []byte("[Unit]\n"),
		"boot/vmlinuz-" + kver:                                 []byte("FAKE-VMLINUZ"),
		"boot/config-" + kver:                                  []byte("CONFIG_EROFS_FS=m\nCONFIG_EROFS_FS_ZIP=y\nCONFIG_SQUASHFS=y\nCONFIG_SQUASHFS_LZ4=y\nCONFIG_OVERLAY_FS=y\nCONFIG_EXT4_FS=y\nCONFIG_VIRTIO_BLK=y\n"),
		"usr/lib/modules/" + kver + "/modules.dep":             []byte("kernel/fs/erofs/erofs.ko:\n"),
		"usr/lib/modules/" + kver + "/modules.builtin":         []byte("kernel/fs/ext4/ext4.ko\nkernel/fs/overlayfs/overlay.ko\nkernel/fs/squashfs/squashfs.ko\nkernel/drivers/block/virtio_blk.ko\n"),
		"usr/lib/modules/" + kver + "/kernel/fs/erofs/erofs.ko": []byte("\x7fELF-EROFS"),
	})
	childDelta := makeTar(map[string][]byte{
		"var/lib/custom/state.db":                         []byte("CUSTOM-STATE"),
		"var/lib/buildkit/containerd-overlayfs/workerid":  []byte("BUILDKIT-WORKER"),
	})

	baseOCI := t.TempDir()
	writeMultiLayerOCILayout(t, baseOCI, [][]byte{baseLayer})
	childOCI := t.TempDir()
	writeMultiLayerOCILayout(t, childOCI, [][]byte{baseLayer, childDelta})

	baseOut := t.TempDir()
	_, err := Build(context.Background(), BuildRequest{
		OCILayoutDir: baseOCI,
		OutDir:       baseOut,
		LayerID:      "00-base",
		DataMounts: []spec.DataMount{
			{ID: "custom", Mountpoint: "/var/lib/custom", Mode: spec.DataMountEmpty},
			{ID: "buildkit", Mountpoint: "/var/lib/buildkit", Mode: spec.DataMountEmpty},
			{ID: "untouched", Mountpoint: "/var/lib/untouched", Mode: spec.DataMountEmpty},
		},
	})
	if err != nil {
		t.Fatalf("Build base: %v", err)
	}

	// Ensure ext4 tooling is discoverable so promotion -> seeded materialization
	// runs even on hosts without dqd-tar2ext4 installed in PATH.
	if !disk.HasTool(spec.FormatExt4) {
		stubDir := t.TempDir()
		stubPath := filepath.Join(stubDir, "dqd-tar2ext4")
		if err := os.WriteFile(stubPath, []byte("#!/bin/sh\ncat >/dev/null\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}

	childOut := t.TempDir()
	childRes, err := Build(context.Background(), BuildRequest{
		OCILayoutDir:       childOCI,
		ParentOCILayoutDir: baseOCI,
		ParentBundleDir:    baseOut,
		OutDir:             childOut,
		LayerID:            "01-child",
		SeededDataSizeMB:   16,
	})
	if err != nil {
		t.Fatalf("Build child: %v", err)
	}

	byMP := make(map[string]spec.DataMount, len(childRes.Manifest.DataMounts))
	for _, dm := range childRes.Manifest.DataMounts {
		byMP[dm.Mountpoint] = dm
	}
	for _, mp := range []string{"/var/lib/custom", "/var/lib/buildkit"} {
		dm, ok := byMP[mp]
		if !ok {
			t.Fatalf("expected %s to remain present as promoted seeded mount, got %+v", mp, childRes.Manifest.DataMounts)
		}
		if dm.Mode != spec.DataMountSeeded {
			t.Fatalf("expected %s mode=%q, got %+v", mp, spec.DataMountSeeded, dm)
		}
		if dm.BaseImage == "" || dm.BaseSHA256 == "" || dm.Serial == "" {
			t.Fatalf("expected materialized seeded base disk metadata for %s, got %+v", mp, dm)
		}
		if _, err := os.Stat(filepath.Join(childOut, filepath.FromSlash(dm.BaseImage))); err != nil {
			t.Fatalf("seeded base disk missing for %s (%s): %v", mp, dm.BaseImage, err)
		}
	}
	if dm, ok := byMP["/var/lib/untouched"]; !ok || dm.Mode != spec.DataMountEmpty {
		t.Fatalf("expected untouched /var/lib/untouched to remain empty, got %+v", childRes.Manifest.DataMounts)
	}
	if byMP["/var/lib/custom"].ID != "custom" {
		t.Fatalf("expected custom mount ID preserved, got %q", byMP["/var/lib/custom"].ID)
	}
}

