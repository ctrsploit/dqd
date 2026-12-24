package docker

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestExtractTarSafeRejectsTraversal(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	body := []byte("evil")
	if err := tw.WriteHeader(&tar.Header{Name: "../escape.txt", Mode: 0o644, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()

	if err := extractTarSafe(&buf, t.TempDir()); err == nil {
		t.Fatalf("expected path traversal tar entry to fail")
	}
}

func TestStreamDirAsTarRoundTrip(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "blobs", "sha256"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "blobs", "sha256", "deadbeef"), []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := streamDirAsTar(src, &buf); err != nil {
		t.Fatalf("streamDirAsTar: %v", err)
	}
	dst := t.TempDir()
	if err := extractTarSafe(&buf, dst); err != nil {
		t.Fatalf("extractTarSafe: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "blobs", "sha256", "deadbeef"))
	if err != nil || string(got) != "payload" {
		t.Fatalf("roundtrip mismatch: %q, %v", string(got), err)
	}
}

func TestConvertLegacyDockerSaveToOCI(t *testing.T) {
	dir := t.TempDir()
	cfg := []byte(`{"architecture":"amd64","os":"linux","rootfs":{"type":"layers","diff_ids":["sha256:0000"]}}`)
	layer := []byte("fake-tar-layer-bytes")
	if err := os.MkdirAll(filepath.Join(dir, "layer1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "layer1", "layer.tar"), layer, 0o644); err != nil {
		t.Fatal(err)
	}
	mf := `[{"Config":"config.json","RepoTags":["demo:v1"],"Layers":["layer1/layer.tar"]}]`
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(mf), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := convertLegacyDockerSaveToOCI(dir); err != nil {
		t.Fatalf("convertLegacyDockerSaveToOCI: %v", err)
	}
	if !hasOCILayout(dir) {
		t.Fatalf("expected valid oci-layout + index.json after legacy conversion")
	}
	idxBytes, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var idx struct {
		Manifests []struct {
			Digest string `json:"digest"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(idxBytes, &idx); err != nil || len(idx.Manifests) != 1 {
		t.Fatalf("invalid converted index.json: %s", string(idxBytes))
	}
	mBlob := filepath.Join(dir, "blobs", "sha256", idx.Manifests[0].Digest[len("sha256:"):])
	if _, err := os.Stat(mBlob); err != nil {
		t.Fatalf("manifest blob missing: %v", err)
	}
}
