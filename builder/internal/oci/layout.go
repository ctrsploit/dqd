package oci

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ctrsploit/dqd/builder/spec"
)

const (
	MediaTypeOCIImageIndex      = "application/vnd.oci.image.index.v1+json"
	MediaTypeDockerManifestList = "application/vnd.docker.distribution.manifest.list.v2+json"
	MediaTypeOCIImageManifest   = "application/vnd.oci.image.manifest.v1+json"
	MediaTypeDockerManifestV2   = "application/vnd.docker.distribution.manifest.v2+json"
	MediaTypeOCIImageConfig     = "application/vnd.oci.image.config.v1+json"
	MediaTypeOCILayerTar        = "application/vnd.oci.image.layer.v1.tar"
	MediaTypeOCILayerTarGzip    = "application/vnd.oci.image.layer.v1.tar+gzip"
	MediaTypeOCILayerTarZstd    = "application/vnd.oci.image.layer.v1.tar+zstd"
)

// Descriptor follows the OCI Content Descriptor specification.
type Descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Annotations map[string]string `json:"annotations,omitempty"`
	Platform    *Platform         `json:"platform,omitempty"`
}

// Platform identifies OS and architecture on index descriptors.
type Platform struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	Variant      string `json:"variant,omitempty"`
}

// Index represents an OCI Image Index (index.json or nested index blob).
type Index struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType,omitempty"`
	Manifests     []Descriptor `json:"manifests"`
}

// Manifest represents an OCI/Docker image manifest.
type Manifest struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType,omitempty"`
	Config        Descriptor   `json:"config"`
	Layers        []Descriptor `json:"layers"`
}

// ImageConfig holds the subset of OCI image config consumed by dqd-builder.
type ImageConfig struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	RootFS       struct {
		Type    string   `json:"type"`
		DiffIDs []string `json:"diff_ids"`
	} `json:"rootfs"`
}

// Layout provides read-only access to an OCI Image Layout directory on disk.
type Layout struct {
	Dir   string
	Index Index
}

// LayerDescriptor pairs an OCI layer descriptor with its uncompressed diff_id.
type LayerDescriptor struct {
	Digest    string
	MediaType string
	Size      int64
	DiffID    string
}

// Image represents a resolved single-platform OCI image inside a Layout.
type Image struct {
	Layout         *Layout
	ManifestDigest string
	ConfigDigest   string
	Arch           spec.Arch
	DiffIDs        []string
	Layers         []LayerDescriptor
}

// OpenLayout validates and opens an OCI Image Layout directory.
func OpenLayout(dir string) (*Layout, error) {
	layoutMetaPath := filepath.Join(dir, "oci-layout")
	metaBytes, err := os.ReadFile(layoutMetaPath)
	if err != nil {
		return nil, fmt.Errorf("read oci-layout: %w", err)
	}
	var layoutMeta struct {
		ImageLayoutVersion string `json:"imageLayoutVersion"`
	}
	if err := json.Unmarshal(metaBytes, &layoutMeta); err != nil {
		return nil, fmt.Errorf("parse oci-layout: %w", err)
	}
	if layoutMeta.ImageLayoutVersion == "" {
		return nil, errors.New("oci-layout missing imageLayoutVersion")
	}

	indexBytes, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if err != nil {
		return nil, fmt.Errorf("read index.json: %w", err)
	}
	var idx Index
	if err := json.Unmarshal(indexBytes, &idx); err != nil {
		return nil, fmt.Errorf("parse index.json: %w", err)
	}
	if len(idx.Manifests) == 0 {
		return nil, errors.New("oci index.json contains no manifests")
	}
	return &Layout{Dir: dir, Index: idx}, nil
}

// BlobPath resolves a "sha256:<hex>" digest to its on-disk path under blobs/.
func (l *Layout) BlobPath(digest string) (string, error) {
	alg, hexDigest, ok := strings.Cut(digest, ":")
	if !ok || alg != "sha256" || len(hexDigest) != 64 {
		return "", fmt.Errorf("unsupported or malformed digest %q", digest)
	}
	for i := 0; i < len(hexDigest); i++ {
		c := hexDigest[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", fmt.Errorf("invalid hex character in digest %q", digest)
		}
	}
	return filepath.Join(l.Dir, "blobs", alg, hexDigest), nil
}

// ReadBlob reads a small JSON blob and verifies its SHA256 digest.
func (l *Layout) ReadBlob(digest string) ([]byte, error) {
	p, err := l.BlobPath(digest)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("read blob %s: %w", digest, err)
	}
	sum := sha256.Sum256(data)
	got := "sha256:" + hex.EncodeToString(sum[:])
	if got != digest {
		return nil, fmt.Errorf("blob %s digest mismatch: got %s", digest, got)
	}
	return data, nil
}

// ResolveImage resolves a linux image for targetArch (or the single manifest if targetArch == "").
func (l *Layout) ResolveImage(targetArch spec.Arch) (*Image, error) {
	desc, err := l.selectManifestDescriptor(l.Index.Manifests, targetArch)
	if err != nil {
		return nil, err
	}
	manifestBytes, err := l.ReadBlob(desc.Digest)
	if err != nil {
		return nil, err
	}

	// Follow nested image index / manifest list (common in docker buildx --output type=oci).
	if isIndexMediaType(desc.MediaType) || looksLikeIndex(manifestBytes) {
		var nested Index
		if err := json.Unmarshal(manifestBytes, &nested); err != nil {
			return nil, fmt.Errorf("parse nested index %s: %w", desc.Digest, err)
		}
		desc, err = l.selectManifestDescriptor(nested.Manifests, targetArch)
		if err != nil {
			return nil, err
		}
		manifestBytes, err = l.ReadBlob(desc.Digest)
		if err != nil {
			return nil, err
		}
	}

	var mf Manifest
	if err := json.Unmarshal(manifestBytes, &mf); err != nil {
		return nil, fmt.Errorf("parse image manifest %s: %w", desc.Digest, err)
	}
	if mf.Config.Digest == "" {
		return nil, fmt.Errorf("image manifest %s missing config digest", desc.Digest)
	}

	cfgBytes, err := l.ReadBlob(mf.Config.Digest)
	if err != nil {
		return nil, err
	}
	var cfg ImageConfig
	if err := json.Unmarshal(cfgBytes, &cfg); err != nil {
		return nil, fmt.Errorf("parse image config %s: %w", mf.Config.Digest, err)
	}
	if cfg.OS != "" && cfg.OS != "linux" {
		return nil, fmt.Errorf("unsupported image OS %q (expected linux)", cfg.OS)
	}
	arch := spec.Arch(cfg.Architecture)
	if arch == "" && targetArch != "" {
		arch = targetArch
	}
	if arch != spec.ArchAMD64 && arch != spec.ArchARM64 {
		return nil, fmt.Errorf("unsupported image architecture %q (expected amd64 or arm64)", cfg.Architecture)
	}
	if targetArch != "" && arch != targetArch {
		return nil, fmt.Errorf("image architecture %q does not match requested %q", arch, targetArch)
	}
	if len(cfg.RootFS.DiffIDs) != len(mf.Layers) {
		return nil, fmt.Errorf("config rootfs.diff_ids count (%d) != manifest layers count (%d)",
			len(cfg.RootFS.DiffIDs), len(mf.Layers))
	}

	layers := make([]LayerDescriptor, len(mf.Layers))
	for i, ld := range mf.Layers {
		layers[i] = LayerDescriptor{
			Digest:    ld.Digest,
			MediaType: ld.MediaType,
			Size:      ld.Size,
			DiffID:    cfg.RootFS.DiffIDs[i],
		}
	}

	return &Image{
		Layout:         l,
		ManifestDigest: desc.Digest,
		ConfigDigest:   mf.Config.Digest,
		Arch:           arch,
		DiffIDs:        append([]string(nil), cfg.RootFS.DiffIDs...),
		Layers:         layers,
	}, nil
}

func (l *Layout) selectManifestDescriptor(descs []Descriptor, targetArch spec.Arch) (Descriptor, error) {
	if len(descs) == 0 {
		return Descriptor{}, errors.New("manifest list is empty")
	}
	// Filter out BuildKit attestation manifests ("unknown/unknown").
	var candidates []Descriptor
	for _, d := range descs {
		if d.Annotations != nil && d.Annotations["vnd.docker.reference.type"] == "attestation-manifest" {
			continue
		}
		if d.Platform != nil && d.Platform.OS == "unknown" {
			continue
		}
		candidates = append(candidates, d)
	}
	if len(candidates) == 0 {
		candidates = descs
	}

	if targetArch != "" {
		for _, d := range candidates {
			if d.Platform != nil && d.Platform.OS == "linux" && spec.Arch(d.Platform.Architecture) == targetArch {
				return d, nil
			}
		}
	}
	if len(candidates) == 1 {
		return candidates[0], nil
	}
	// If multiple platforms exist and caller did not specify targetArch, prefer amd64 then arm64.
	for _, pref := range []spec.Arch{spec.ArchAMD64, spec.ArchARM64} {
		for _, d := range candidates {
			if d.Platform != nil && d.Platform.OS == "linux" && spec.Arch(d.Platform.Architecture) == pref {
				return d, nil
			}
		}
	}
	return Descriptor{}, fmt.Errorf("no matching linux manifest found for target arch %q among %d entries", targetArch, len(candidates))
}

func isIndexMediaType(mt string) bool {
	return mt == MediaTypeOCIImageIndex || mt == MediaTypeDockerManifestList
}

func looksLikeIndex(data []byte) bool {
	var probe struct {
		Manifests json.RawMessage `json:"manifests"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return false
	}
	return len(probe.Manifests) > 0 && string(probe.Manifests) != "null"
}

// SliceAfterParent validates that parent's DiffIDs are a strict prefix of img's
// DiffIDs and returns the trailing incremental layers plus parent DiffIDs.
// When parent is nil, all layers of img are returned.
func (img *Image) SliceAfterParent(parent *Image) ([]LayerDescriptor, []string, error) {
	if parent == nil {
		return append([]LayerDescriptor(nil), img.Layers...), nil, nil
	}
	if img.Arch != parent.Arch {
		return nil, nil, fmt.Errorf("parent arch %q != child arch %q", parent.Arch, img.Arch)
	}
	if len(parent.DiffIDs) == 0 {
		return nil, nil, errors.New("parent image has no diff_ids")
	}
	if len(parent.DiffIDs) > len(img.DiffIDs) {
		return nil, nil, fmt.Errorf("parent has more layers (%d) than child (%d)", len(parent.DiffIDs), len(img.DiffIDs))
	}
	for i, pd := range parent.DiffIDs {
		if img.DiffIDs[i] != pd {
			return nil, nil, fmt.Errorf("diff_id mismatch at layer %d: parent=%s child=%s", i, pd, img.DiffIDs[i])
		}
	}
	delta := append([]LayerDescriptor(nil), img.Layers[len(parent.DiffIDs):]...)
	return delta, append([]string(nil), parent.DiffIDs...), nil
}

// OpenLayerTar streams the decompressed tar content of layer directly from disk
// without extracting any files to the host filesystem.
func (img *Image) OpenLayerTar(layer LayerDescriptor) (io.ReadCloser, error) {
	blobPath, err := img.Layout.BlobPath(layer.Digest)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(blobPath)
	if err != nil {
		return nil, fmt.Errorf("open layer blob %s: %w", layer.Digest, err)
	}

	br := bufio.NewReaderSize(f, 64*1024)
	magic, peekErr := br.Peek(4)
	if peekErr != nil && !errors.Is(peekErr, io.EOF) {
		_ = f.Close()
		return nil, fmt.Errorf("peek layer blob %s: %w", layer.Digest, peekErr)
	}

	// Detect compression by magic bytes first, falling back to mediaType hints.
	switch {
	case len(magic) >= 2 && magic[0] == 0x1f && magic[1] == 0x8b:
		gz, err := gzip.NewReader(br)
		if err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("open gzip layer %s: %w", layer.Digest, err)
		}
		return &compositeReadCloser{
			Reader: gz,
			closers: []func() error{
				gz.Close,
				f.Close,
			},
		}, nil
	case len(magic) >= 4 && magic[0] == 0x28 && magic[1] == 0xb5 && magic[2] == 0x2f && magic[3] == 0xfd:
		// Zstd compressed layer: stream via external zstd -dc without temp files.
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("rewind zstd layer %s: %w", layer.Digest, err)
		}
		return openZstdStream(f, layer.Digest)
	default:
		if strings.HasSuffix(layer.MediaType, "+zstd") {
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				_ = f.Close()
				return nil, fmt.Errorf("rewind zstd layer %s: %w", layer.Digest, err)
			}
			return openZstdStream(f, layer.Digest)
		}
		return &compositeReadCloser{
			Reader:  br,
			closers: []func() error{f.Close},
		}, nil
	}
}

func openZstdStream(f *os.File, digest string) (io.ReadCloser, error) {
	cmd := exec.Command("zstd", "-dc", "--quiet")
	cmd.Stdin = f
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("zstd stdout pipe for %s: %w", digest, err)
	}
	if err := cmd.Start(); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("start zstd for %s: %w", digest, err)
	}
	return &zstdReadCloser{
		stdout: stdout,
		cmd:    cmd,
		file:   f,
		stderr: &stderr,
		digest: digest,
	}, nil
}

type zstdReadCloser struct {
	stdout io.ReadCloser
	cmd    *exec.Cmd
	file   *os.File
	stderr *bytes.Buffer
	digest string
	eof    bool
	closed bool
}

func (z *zstdReadCloser) Read(p []byte) (int, error) {
	n, err := z.stdout.Read(p)
	if errors.Is(err, io.EOF) {
		z.eof = true
	}
	return n, err
}

func (z *zstdReadCloser) Close() error {
	if z.closed {
		return nil
	}
	z.closed = true

	// tar.Reader stops at the two 512B EOF blocks while GNU/BuildKit tar archives
	// often have trailing zero padding; drain a bounded tail so zstd exits 0.
	if !z.eof {
		_, _ = io.Copy(io.Discard, io.LimitReader(z.stdout, 1<<20))
	}
	_ = z.stdout.Close()
	waitErr := z.cmd.Wait()
	fileErr := z.file.Close()
	if waitErr != nil {
		// If the caller intentionally closed before full stream EOF, closing stdout
		// can cause zstd to exit with SIGPIPE; treat that as clean cancellation.
		if !z.eof && isSigpipeExit(waitErr) {
			return fileErr
		}
		return fmt.Errorf("zstd decode %s: %w (%s)", z.digest, waitErr, strings.TrimSpace(z.stderr.String()))
	}
	return fileErr
}

func isSigpipeExit(err error) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok {
		return ws.Signaled() && ws.Signal() == syscall.SIGPIPE
	}
	return false
}

type compositeReadCloser struct {
	io.Reader
	closers []func() error
}

func (c *compositeReadCloser) Close() error {
	var errs []error
	for _, fn := range c.closers {
		if err := fn(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
