package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// SaveToOCILayout exports a local Docker image into an OCI Image Layout
// directory at dstDir using only `docker save` and Go stdlib (no skopeo or
// external tar required). Docker 25+ emits a native OCI Image Layout directly;
// older Docker legacy `manifest.json` saves are automatically converted into a
// valid OCI Image Layout.
func SaveToOCILayout(ctx context.Context, ref, dstDir string) error {
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", dstDir, err)
	}
	cmd := exec.CommandContext(ctx, "docker", "save", ref)
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("docker save pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start docker save %s: %w", ref, err)
	}

	extractErr := extractTarSafe(stdout, dstDir)
	_, _ = io.Copy(io.Discard, stdout)
	waitErr := cmd.Wait()
	if waitErr != nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg != "" {
			return fmt.Errorf("docker save %s: %w: %s", ref, waitErr, msg)
		}
		return fmt.Errorf("docker save %s: %w", ref, waitErr)
	}
	if extractErr != nil {
		return fmt.Errorf("extract docker save %s: %w", ref, extractErr)
	}

	if hasOCILayout(dstDir) {
		return nil
	}
	return convertLegacyDockerSaveToOCI(dstDir)
}

// LoadFromOCILayout loads an OCI Image Layout directory (containing
// Docker-compatible manifest.json emitted by `dqd-builder pack --docker-load-ref`
// or `pack-kernel --docker-load-ref`) into the local Docker daemon via `docker load`.
func LoadFromOCILayout(ctx context.Context, ociDir string, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, "docker", "load")
	pr, pw := io.Pipe()
	cmd.Stdin = pr
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return fmt.Errorf("start docker load: %w", err)
	}

	tarErrCh := make(chan error, 1)
	go func() {
		err := streamDirAsTar(ociDir, pw)
		_ = pw.CloseWithError(err)
		tarErrCh <- err
	}()

	waitErr := cmd.Wait()
	_ = pr.Close()
	tarErr := <-tarErrCh
	if waitErr != nil {
		return fmt.Errorf("docker load: %w", waitErr)
	}
	if tarErr != nil {
		return fmt.Errorf("stream oci layout to docker load: %w", tarErr)
	}
	return nil
}

func hasOCILayout(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, "oci-layout")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "index.json")); err != nil {
		return false
	}
	return true
}

func isGzipFile(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [2]byte
	n, err := f.Read(hdr[:])
	return err == nil && n == 2 && hdr[0] == 0x1f && hdr[1] == 0x8b
}

func safeJoin(root, name string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(strings.TrimPrefix(name, "/")))
	if clean == "." || clean == "" {
		return root, nil
	}
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("unsafe tar path %q", name)
	}
	return filepath.Join(root, clean), nil
}

func extractTarSafe(r io.Reader, dstDir string) error {
	tr := tar.NewReader(r)
	type deferredLink struct {
		target string
		link   string
	}
	var hardlinks []deferredLink

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		dst, err := safeJoin(dstDir, hdr.Name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(f, tr)
			closeErr := f.Close()
			if copyErr != nil || closeErr != nil {
				return errors.Join(copyErr, closeErr)
			}
		case tar.TypeLink:
			target, err := safeJoin(dstDir, hdr.Linkname)
			if err != nil {
				return err
			}
			hardlinks = append(hardlinks, deferredLink{target: target, link: dst})
		case tar.TypeSymlink:
			if filepath.IsAbs(hdr.Linkname) {
				return fmt.Errorf("unsafe absolute symlink %q -> %q", hdr.Name, hdr.Linkname)
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(dst), filepath.FromSlash(hdr.Linkname)))
			rel, rerr := filepath.Rel(dstDir, resolved)
			if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("unsafe escaping symlink %q -> %q", hdr.Name, hdr.Linkname)
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			_ = os.Remove(dst)
			if err := os.Symlink(hdr.Linkname, dst); err != nil {
				return err
			}
		}
	}

	for _, hl := range hardlinks {
		if err := os.MkdirAll(filepath.Dir(hl.link), 0o755); err != nil {
			return err
		}
		_ = os.Remove(hl.link)
		if err := os.Link(hl.target, hl.link); err != nil {
			return fmt.Errorf("hardlink %s -> %s: %w", hl.link, hl.target, err)
		}
	}
	return nil
}

// convertLegacyDockerSaveToOCI converts a pre-Docker-25 `docker save` tree
// (manifest.json + config + layer.tar files) into a minimal valid OCI Image
// Layout directory readable by `dqd-builder`.
func convertLegacyDockerSaveToOCI(dir string) error {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return fmt.Errorf("saved image has neither oci-layout nor manifest.json: %w", err)
	}
	var entries []struct {
		Config string   `json:"Config"`
		Layers []string `json:"Layers"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil || len(entries) == 0 {
		return fmt.Errorf("invalid docker save manifest.json")
	}
	entry := entries[0]
	blobsDir := filepath.Join(dir, "blobs", "sha256")
	if err := os.MkdirAll(blobsDir, 0o755); err != nil {
		return err
	}

	ingestFile := func(relPath string) (digest string, size int64, err error) {
		full, err := safeJoin(dir, relPath)
		if err != nil {
			return "", 0, err
		}
		f, err := os.Open(full)
		if err != nil {
			return "", 0, err
		}
		defer f.Close()
		h := sha256.New()
		n, err := io.Copy(h, f)
		if err != nil {
			return "", 0, err
		}
		hexSum := hex.EncodeToString(h.Sum(nil))
		dst := filepath.Join(blobsDir, hexSum)
		if _, serr := os.Stat(dst); errors.Is(serr, os.ErrNotExist) {
			if lerr := os.Link(full, dst); lerr != nil {
				if _, serr2 := f.Seek(0, io.SeekStart); serr2 != nil {
					return "", 0, serr2
				}
				out, cerr := os.Create(dst)
				if cerr != nil {
					return "", 0, cerr
				}
				_, cperr := io.Copy(out, f)
				clerr := out.Close()
				if cperr != nil || clerr != nil {
					return "", 0, errors.Join(cperr, clerr)
				}
			}
		}
		return "sha256:" + hexSum, n, nil
	}

	cfgDigest, cfgSize, err := ingestFile(entry.Config)
	if err != nil {
		return fmt.Errorf("ingest legacy config: %w", err)
	}
	var cfgMeta struct {
		Architecture string `json:"architecture"`
		OS           string `json:"os"`
	}
	if cfgBytes, rerr := os.ReadFile(filepath.Join(blobsDir, strings.TrimPrefix(cfgDigest, "sha256:"))); rerr == nil {
		_ = json.Unmarshal(cfgBytes, &cfgMeta)
	}
	if cfgMeta.OS == "" {
		cfgMeta.OS = "linux"
	}
	if cfgMeta.Architecture == "" {
		cfgMeta.Architecture = "amd64"
	}

	type desc struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
		Size      int64  `json:"size"`
		Platform  *struct {
			Architecture string `json:"architecture"`
			OS           string `json:"os"`
		} `json:"platform,omitempty"`
	}

	layers := make([]desc, 0, len(entry.Layers))
	for _, lp := range entry.Layers {
		ld, ls, err := ingestFile(lp)
		if err != nil {
			return fmt.Errorf("ingest legacy layer %s: %w", lp, err)
		}
		mt := "application/vnd.oci.image.layer.v1.tar"
		if isGzipFile(filepath.Join(blobsDir, strings.TrimPrefix(ld, "sha256:"))) {
			mt = "application/vnd.oci.image.layer.v1.tar+gzip"
		}
		layers = append(layers, desc{
			MediaType: mt,
			Digest:    ld,
			Size:      ls,
		})
	}

	manifest := struct {
		SchemaVersion int    `json:"schemaVersion"`
		MediaType     string `json:"mediaType"`
		Config        desc   `json:"config"`
		Layers        []desc `json:"layers"`
	}{
		SchemaVersion: 2,
		MediaType:     "application/vnd.oci.image.manifest.v1+json",
		Config: desc{
			MediaType: "application/vnd.oci.image.config.v1+json",
			Digest:    cfgDigest,
			Size:      cfgSize,
		},
		Layers: layers,
	}
	mBytes, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	mSum := sha256.Sum256(mBytes)
	mHex := hex.EncodeToString(mSum[:])
	if err := os.WriteFile(filepath.Join(blobsDir, mHex), mBytes, 0o644); err != nil {
		return err
	}

	idx := struct {
		SchemaVersion int    `json:"schemaVersion"`
		MediaType     string `json:"mediaType"`
		Manifests     []desc `json:"manifests"`
	}{
		SchemaVersion: 2,
		MediaType:     "application/vnd.oci.image.index.v1+json",
		Manifests: []desc{{
			MediaType: "application/vnd.oci.image.manifest.v1+json",
			Digest:    "sha256:" + mHex,
			Size:      int64(len(mBytes)),
			Platform: &struct {
				Architecture string `json:"architecture"`
				OS           string `json:"os"`
			}{
				Architecture: cfgMeta.Architecture,
				OS:           cfgMeta.OS,
			},
		}},
	}
	idxBytes, err := json.Marshal(idx)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), idxBytes, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o644)
}

func streamDirAsTar(root string, w io.Writer) error {
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		linkTarget := ""
		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, err = os.Readlink(p)
			if err != nil {
				return err
			}
		}
		hdr, err := tar.FileInfoHeader(info, linkTarget)
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if d.IsDir() && !strings.HasSuffix(hdr.Name, "/") {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(tw, f)
		closeErr := f.Close()
		return errors.Join(copyErr, closeErr)
	})
	closeErr := tw.Close()
	return errors.Join(err, closeErr)
}
