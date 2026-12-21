package oci

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ctrsploit/dqd/builder/spec"
)

// PullRequest configures a pure-Go OCI Distribution v1.1 pull into an OCI Image Layout.
type PullRequest struct {
	Reference  string // e.g. "ghcr.io/ctrsploit/dqd:ctr_v2.0.0"
	OutOCIDir  string
	Arch       spec.Arch
	Username   string
	Password   string
	PlainHTTP  bool
	HTTPClient *http.Client
}

// PullResult summarizes a pulled OCI Image Layout.
type PullResult struct {
	Reference      string
	OutOCIDir      string
	ManifestDigest string
	Arch           spec.Arch
	Layers         int
	Downloaded     int64
}

const manifestAcceptHeader = MediaTypeOCIImageIndex + ", " +
	MediaTypeDockerManifestList + ", " +
	MediaTypeOCIImageManifest + ", " +
	MediaTypeDockerManifestV2

// Pull downloads an image from an OCI Distribution v1.1 registry directly into
// an OCI Image Layout directory while preserving exact remote compressed layer
// digests (enabling zero-upload cross-repo mounting in subsequent Pack+Push).
func Pull(ctx context.Context, req PullRequest) (*PullResult, error) {
	if req.OutOCIDir == "" {
		return nil, errors.New("out-oci dir is required")
	}
	parsed, err := ParseReference(req.Reference)
	if err != nil {
		return nil, err
	}

	scheme := "https"
	if req.PlainHTTP || isLocalRegistry(parsed.Registry) {
		scheme = "http"
	}
	user, pass := resolveCredentials(parsed.Registry, req.Username, req.Password)

	httpClient := req.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Minute}
	}
	c := &registryClient{
		baseURL:    scheme + "://" + parsed.Registry,
		registry:   parsed.Registry,
		repo:       parsed.Repository,
		username:   user,
		password:   pass,
		httpClient: httpClient,
		pullOnly:   true,
	}

	mfBytes, mfMediaType, err := c.getManifest(ctx, parsed.Tag)
	if err != nil {
		return nil, fmt.Errorf("fetch manifest %s: %w", req.Reference, err)
	}

	// Follow OCI Image Index / Docker Manifest List to target platform manifest.
	if isIndexMediaType(mfMediaType) || looksLikeIndex(mfBytes) {
		var idx Index
		if err := json.Unmarshal(mfBytes, &idx); err != nil {
			return nil, fmt.Errorf("parse remote index: %w", err)
		}
		tmpLayout := &Layout{Index: idx}
		desc, err := tmpLayout.selectManifestDescriptor(idx.Manifests, req.Arch)
		if err != nil {
			return nil, fmt.Errorf("select platform manifest (%s): %w", req.Arch, err)
		}
		mfBytes, mfMediaType, err = c.getManifest(ctx, desc.Digest)
		if err != nil {
			return nil, fmt.Errorf("fetch platform manifest %s: %w", desc.Digest, err)
		}
		sum := sha256.Sum256(mfBytes)
		gotDigest := "sha256:" + hex.EncodeToString(sum[:])
		if gotDigest != desc.Digest {
			return nil, fmt.Errorf("platform manifest digest mismatch: got %s want %s", gotDigest, desc.Digest)
		}
	}

	var mf Manifest
	if err := json.Unmarshal(mfBytes, &mf); err != nil {
		return nil, fmt.Errorf("parse remote manifest: %w", err)
	}
	if mf.Config.Digest == "" {
		return nil, errors.New("remote manifest missing config digest")
	}
	if mfMediaType == "" {
		mfMediaType = mf.MediaType
	}
	if mfMediaType == "" {
		mfMediaType = MediaTypeOCIImageManifest
	}

	blobDir := filepath.Join(req.OutOCIDir, "blobs", "sha256")
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir blobs dir: %w", err)
	}

	var downloaded int64
	n, err := c.downloadBlob(ctx, blobDir, mf.Config.Digest)
	if err != nil {
		return nil, fmt.Errorf("pull config %s: %w", mf.Config.Digest, err)
	}
	downloaded += n

	cfgHex := strings.TrimPrefix(mf.Config.Digest, "sha256:")
	cfgBytes, err := os.ReadFile(filepath.Join(blobDir, cfgHex))
	if err != nil {
		return nil, fmt.Errorf("read pulled config: %w", err)
	}
	var cfg ImageConfig
	if err := json.Unmarshal(cfgBytes, &cfg); err != nil {
		return nil, fmt.Errorf("parse pulled config: %w", err)
	}
	arch := spec.Arch(cfg.Architecture)
	if req.Arch != "" && arch != "" && arch != req.Arch {
		return nil, fmt.Errorf("pulled image arch %q != requested %q", arch, req.Arch)
	}

	for _, ld := range mf.Layers {
		dn, err := c.downloadBlob(ctx, blobDir, ld.Digest)
		if err != nil {
			return nil, fmt.Errorf("pull layer %s: %w", ld.Digest, err)
		}
		downloaded += dn
	}

	mfDigest, mfSize, err := writeJSONBlob(blobDir, mfBytes)
	if err != nil {
		return nil, err
	}

	idx := Index{
		SchemaVersion: 2,
		MediaType:     MediaTypeOCIImageIndex,
		Manifests: []Descriptor{
			{
				MediaType: mfMediaType,
				Digest:    mfDigest,
				Size:      mfSize,
				Platform: &Platform{
					OS:           "linux",
					Architecture: string(arch),
				},
				Annotations: map[string]string{
					"org.opencontainers.image.ref.name": parsed.Tag,
				},
			},
		},
	}
	idxBytes, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(req.OutOCIDir, "index.json"), append(idxBytes, '\n'), 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(req.OutOCIDir, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`+"\n"), 0o644); err != nil {
		return nil, err
	}

	return &PullResult{
		Reference:      req.Reference,
		OutOCIDir:      req.OutOCIDir,
		ManifestDigest: mfDigest,
		Arch:           arch,
		Layers:         len(mf.Layers),
		Downloaded:     downloaded,
	}, nil
}

func (c *registryClient) getManifest(ctx context.Context, ref string) ([]byte, string, error) {
	u := fmt.Sprintf("%s/v2/%s/manifests/%s", c.baseURL, c.repo, ref)
	resp, err := c.doAuth(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", manifestAcceptHeader)
		return req, nil
	})
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("GET %s: HTTP %d (%s)", u, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	ct := resp.Header.Get("Content-Type")
	if semi := strings.IndexByte(ct, ';'); semi >= 0 {
		ct = strings.TrimSpace(ct[:semi])
	}
	return body, ct, nil
}

func (c *registryClient) downloadBlob(ctx context.Context, blobDir, digest string) (int64, error) {
	alg, hexDigest, ok := strings.Cut(digest, ":")
	if !ok || alg != "sha256" || len(hexDigest) != 64 {
		return 0, fmt.Errorf("unsupported digest %q", digest)
	}
	dstPath := filepath.Join(blobDir, hexDigest)
	if info, err := os.Stat(dstPath); err == nil && info.Mode().IsRegular() {
		// Verify existing blob on disk before reusing.
		if f, err := os.Open(dstPath); err == nil {
			h := sha256.New()
			_, copyErr := io.Copy(h, f)
			_ = f.Close()
			if copyErr == nil && "sha256:"+hex.EncodeToString(h.Sum(nil)) == digest {
				return 0, nil
			}
		}
	}

	u := fmt.Sprintf("%s/v2/%s/blobs/%s", c.baseURL, c.repo, digest)
	resp, err := c.doAuth(ctx, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	})
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return 0, fmt.Errorf("GET %s: HTTP %d (%s)", u, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	tmpFile, err := os.CreateTemp(blobDir, ".tmp-pull-*")
	if err != nil {
		return 0, err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmpFile, h), resp.Body)
	if err != nil {
		return 0, err
	}
	if err := tmpFile.Close(); err != nil {
		return 0, err
	}
	got := "sha256:" + hex.EncodeToString(h.Sum(nil))
	if got != digest {
		return 0, fmt.Errorf("pulled blob %s digest mismatch: got %s", digest, got)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return 0, err
	}
	cleanup = false
	return n, nil
}
