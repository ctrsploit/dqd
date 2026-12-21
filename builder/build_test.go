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
