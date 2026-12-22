package oci

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/ctrsploit/dqd/builder/spec"
)

// WriteTestLayout builds a valid OCI Image Layout on disk from raw uncompressed tar layers.
func WriteTestLayout(t *testing.T, dir string, arch spec.Arch, tarLayers [][]byte, gzipCompress bool) string {
	t.Helper()
	blobDir := filepath.Join(dir, "blobs", "sha256")
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		t.Fatalf("mkdir blobs: %v", err)
	}
	writeBlob := func(data []byte) (string, int64) {
		sum := sha256.Sum256(data)
		h := hex.EncodeToString(sum[:])
		if err := os.WriteFile(filepath.Join(blobDir, h), data, 0o644); err != nil {
			t.Fatalf("write blob: %v", err)
		}
		return "sha256:" + h, int64(len(data))
	}

	var diffIDs []string
	var layerDescs []Descriptor
	for _, rawTar := range tarLayers {
		diffSum := sha256.Sum256(rawTar)
		diffIDs = append(diffIDs, "sha256:"+hex.EncodeToString(diffSum[:]))

		blobBytes := rawTar
		mt := MediaTypeOCILayerTar
		if gzipCompress {
			var buf bytes.Buffer
			gw := gzip.NewWriter(&buf)
			if _, err := gw.Write(rawTar); err != nil {
				t.Fatalf("gzip write: %v", err)
			}
			if err := gw.Close(); err != nil {
				t.Fatalf("gzip close: %v", err)
			}
			blobBytes = buf.Bytes()
			mt = MediaTypeOCILayerTarGzip
		}
		dgst, sz := writeBlob(blobBytes)
		layerDescs = append(layerDescs, Descriptor{
			MediaType: mt,
			Digest:    dgst,
			Size:      sz,
		})
	}

	cfg := ImageConfig{
		Architecture: string(arch),
		OS:           "linux",
	}
	cfg.RootFS.Type = "layers"
	cfg.RootFS.DiffIDs = diffIDs
	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	cfgDigest, cfgSize := writeBlob(cfgBytes)

	mf := Manifest{
		SchemaVersion: 2,
		MediaType:     MediaTypeOCIImageManifest,
		Config: Descriptor{
			MediaType: MediaTypeOCIImageConfig,
			Digest:    cfgDigest,
			Size:      cfgSize,
		},
		Layers: layerDescs,
	}
	mfBytes, err := json.Marshal(mf)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	mfDigest, mfSize := writeBlob(mfBytes)

	idx := Index{
		SchemaVersion: 2,
		MediaType:     MediaTypeOCIImageIndex,
		Manifests: []Descriptor{
			{
				MediaType: MediaTypeOCIImageManifest,
				Digest:    mfDigest,
				Size:      mfSize,
				Platform: &Platform{
					OS:           "linux",
					Architecture: string(arch),
				},
			},
		},
	}
	idxBytes, err := json.Marshal(idx)
	if err != nil {
		t.Fatalf("marshal index: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), idxBytes, 0o644); err != nil {
		t.Fatalf("write index.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o644); err != nil {
		t.Fatalf("write oci-layout: %v", err)
	}
	return mfDigest
}

func makeSingleFileTar(t *testing.T, name, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{
		Name:     name,
		Typeflag: tar.TypeReg,
		Mode:     0o644,
		Size:     int64(len(body)),
	}); err != nil {
		t.Fatalf("tar header: %v", err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatalf("tar write: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	return buf.Bytes()
}

func TestOpenAndResolveLayoutAndSliceParent(t *testing.T) {
	l0 := makeSingleFileTar(t, "etc/os-release", "ID=ubuntu\n")
	l1 := makeSingleFileTar(t, "usr/local/bin/runc", "ELF-RUNC")

	parentDir := t.TempDir()
	WriteTestLayout(t, parentDir, spec.ArchAMD64, [][]byte{l0}, true)

	childDir := t.TempDir()
	childDigest := WriteTestLayout(t, childDir, spec.ArchAMD64, [][]byte{l0, l1}, true)

	parentLayout, err := OpenLayout(parentDir)
	if err != nil {
		t.Fatalf("OpenLayout parent: %v", err)
	}
	parentImg, err := parentLayout.ResolveImage(spec.ArchAMD64)
	if err != nil {
		t.Fatalf("ResolveImage parent: %v", err)
	}

	childLayout, err := OpenLayout(childDir)
	if err != nil {
		t.Fatalf("OpenLayout child: %v", err)
	}
	childImg, err := childLayout.ResolveImage(spec.ArchAMD64)
	if err != nil {
		t.Fatalf("ResolveImage child: %v", err)
	}
	if childImg.ManifestDigest != childDigest {
		t.Fatalf("manifest digest mismatch: got %s want %s", childImg.ManifestDigest, childDigest)
	}

	delta, parentDiffs, err := childImg.SliceAfterParent(parentImg)
	if err != nil {
		t.Fatalf("SliceAfterParent: %v", err)
	}
	if len(delta) != 1 || len(parentDiffs) != 1 {
		t.Fatalf("expected 1 delta layer and 1 parent diff_id, got %d and %d", len(delta), len(parentDiffs))
	}

	rc, err := childImg.OpenLayerTar(delta[0])
	if err != nil {
		t.Fatalf("OpenLayerTar: %v", err)
	}
	defer rc.Close()

	tr := tar.NewReader(rc)
	hdr, err := tr.Next()
	if err != nil {
		t.Fatalf("tar.Next: %v", err)
	}
	if hdr.Name != "usr/local/bin/runc" {
		t.Fatalf("unexpected entry %q", hdr.Name)
	}
	data, err := io.ReadAll(tr)
	if err != nil {
		t.Fatalf("read entry: %v", err)
	}
	if string(data) != "ELF-RUNC" {
		t.Fatalf("got %q, want ELF-RUNC", string(data))
	}
}

func TestSliceAfterParentRejectsMismatch(t *testing.T) {
	lA := makeSingleFileTar(t, "a.txt", "AAA")
	lB := makeSingleFileTar(t, "b.txt", "BBB")

	dirA := t.TempDir()
	WriteTestLayout(t, dirA, spec.ArchAMD64, [][]byte{lA}, false)
	dirB := t.TempDir()
	WriteTestLayout(t, dirB, spec.ArchAMD64, [][]byte{lB}, false)

	layoutA, _ := OpenLayout(dirA)
	imgA, _ := layoutA.ResolveImage(spec.ArchAMD64)
	layoutB, _ := OpenLayout(dirB)
	imgB, _ := layoutB.ResolveImage(spec.ArchAMD64)

	if _, _, err := imgB.SliceAfterParent(imgA); err == nil {
		t.Fatal("expected diff_id mismatch error, got nil")
	}
}

func TestOpenLayerTarZstdTrailingPaddingCloseClean(t *testing.T) {
	if _, err := exec.LookPath("zstd"); err != nil {
		t.Skip("zstd not installed")
	}
	rawTar := makeSingleFileTar(t, "etc/hello.txt", "world")
	// Append 64 KiB trailing zero padding after tar EOF blocks to exercise early Close().
	paddedTar := append(append([]byte(nil), rawTar...), make([]byte, 64*1024)...)

	cmd := exec.Command("zstd", "-q")
	cmd.Stdin = bytes.NewReader(paddedTar)
	var zstBuf bytes.Buffer
	cmd.Stdout = &zstBuf
	if err := cmd.Run(); err != nil {
		t.Fatalf("zstd compress: %v", err)
	}

	dir := t.TempDir()
	blobDir := filepath.Join(dir, "blobs", "sha256")
	_ = os.MkdirAll(blobDir, 0o755)
	zstBytes := zstBuf.Bytes()
	zstSum := sha256.Sum256(zstBytes)
	zstHex := hex.EncodeToString(zstSum[:])
	_ = os.WriteFile(filepath.Join(blobDir, zstHex), zstBytes, 0o644)

	img := &Image{Layout: &Layout{Dir: dir}}
	rc, err := img.OpenLayerTar(LayerDescriptor{
		Digest:    "sha256:" + zstHex,
		MediaType: MediaTypeOCILayerTarZstd,
		Size:      int64(len(zstBytes)),
	})
	if err != nil {
		t.Fatalf("OpenLayerTar(zstd): %v", err)
	}
	tr := tar.NewReader(rc)
	hdr, err := tr.Next()
	if err != nil || hdr.Name != "etc/hello.txt" {
		t.Fatalf("read first entry: hdr=%+v err=%v", hdr, err)
	}
	if _, err := tr.Next(); err != io.EOF {
		t.Fatalf("expected io.EOF at tar end, got %v", err)
	}
	if err := rc.Close(); err != nil {
		t.Fatalf("expected clean Close() on zstd layer with trailing padding, got: %v", err)
	}
}

