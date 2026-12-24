package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ctrsploit/dqd/cli/pkg/docker"
	"github.com/ctrsploit/dqd/cli/pkg/dqdpaths"
)

const (
	// DefaultBuilderImage is the unprivileged rootless dqd-builder OCI image
	// published by CI from dqd/v2-builder/. Override via DQD_BUILDER_IMAGE or
	// --builder-image.
	DefaultBuilderImage = "ghcr.io/ctrsploit/dqd-builder:ctr_v2.1.0"

	// DefaultV2RuntimeImage is the multi-arch v2 QEMU runtime OCI image used by
	// `dqd builder vm`. Override via DQD_V2_RUNTIME_IMAGE or --runtime-image.
	DefaultV2RuntimeImage = "ghcr.io/ctrsploit/dqd:ctr_v2.0.4"
)

var cacheKeySanitizeRE = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

func resolveBuilderImageRef(override string) string {
	if s := strings.TrimSpace(override); s != "" {
		return s
	}
	if s := strings.TrimSpace(os.Getenv("DQD_BUILDER_IMAGE")); s != "" {
		return s
	}
	return DefaultBuilderImage
}

func resolveRuntimeImageRef(override string) string {
	if s := strings.TrimSpace(override); s != "" {
		return s
	}
	if s := strings.TrimSpace(os.Getenv("DQD_V2_RUNTIME_IMAGE")); s != "" {
		return s
	}
	return DefaultV2RuntimeImage
}

// ensureBuilderImage verifies the builder image is present in the local Docker
// daemon, pulling it automatically if absent.
func ensureBuilderImage(c context.Context, override string, progressOut io.Writer) (string, error) {
	ref := resolveBuilderImageRef(override)
	if _, err := docker.ImageID(c, ref); err == nil {
		return ref, nil
	}
	if progressOut != nil {
		fmt.Fprintf(progressOut, "# pulling builder image %s\n", ref)
	}
	if err := docker.PullImage(c, ref, progressOut, progressOut); err != nil {
		return "", fmt.Errorf("pull builder image %q (override with --builder-image or DQD_BUILDER_IMAGE): %w", ref, err)
	}
	return ref, nil
}

func isOCILayoutDir(p string) bool {
	if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
		return false
	}
	if _, err := os.Stat(filepath.Join(p, "oci-layout")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(p, "index.json")); err != nil {
		return false
	}
	return true
}

// makeWorkTempDir creates a temporary scratch directory under $DQD_CACHE/.tmp.
func makeWorkTempDir(prefix string) (string, error) {
	root, err := dqdpaths.WorkTmpDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", err
	}
	return os.MkdirTemp(root, prefix)
}

func isExplicitLocalPath(raw string) bool {
	return raw == "." || raw == ".." || raw == "~" ||
		strings.HasPrefix(raw, "/") ||
		strings.HasPrefix(raw, "./") ||
		strings.HasPrefix(raw, "../") ||
		strings.HasPrefix(raw, "~/")
}

func expandTilde(raw string) (string, error) {
	if raw == "~" || strings.HasPrefix(raw, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("expand home dir for %q: %w", raw, err)
		}
		if raw == "~" {
			return home, nil
		}
		return filepath.Join(home, raw[2:]), nil
	}
	return raw, nil
}

// prepareOCIInput turns a user-supplied source (existing OCI layout dir, local
// Docker image tag, or remote registry image ref) into a host OCI Image Layout
// directory ready for read-only bind mounting into offline dqd-builder.
func prepareOCIInput(c context.Context, builderImg, source, arch, workDir string, progressOut io.Writer) (string, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return "", fmt.Errorf("source image or OCI layout path is required")
	}
	expanded, err := expandTilde(source)
	if err != nil {
		return "", err
	}
	if isOCILayoutDir(expanded) {
		abs, err := filepath.Abs(expanded)
		if err != nil {
			return "", err
		}
		return abs, nil
	}
	if isExplicitLocalPath(source) {
		return "", fmt.Errorf("local path %q is not a valid OCI Image Layout directory (missing oci-layout or index.json)", source)
	}
	if fi, err := os.Stat(expanded); err == nil && fi.IsDir() {
		return "", fmt.Errorf("directory %q is not a valid OCI Image Layout (missing oci-layout or index.json)", source)
	}

	ociDir := filepath.Join(workDir, "src-oci")
	if _, err := docker.ImageID(c, source); err == nil {
		if progressOut != nil {
			fmt.Fprintf(progressOut, "# exporting local docker image %s to OCI layout\n", source)
		}
		if err := docker.SaveToOCILayout(c, source, ociDir); err != nil {
			return "", err
		}
		return ociDir, nil
	}

	if err := os.MkdirAll(ociDir, 0o755); err != nil {
		return "", err
	}
	if progressOut != nil {
		fmt.Fprintf(progressOut, "# pulling %s into OCI layout\n", source)
	}
	pullArgs := []string{"pull", "--ref", source, "--out-oci", "/out"}
	if arch != "" {
		pullArgs = append(pullArgs, "--arch", arch)
	}
	if err := docker.RunBuilder(c, docker.BuilderRunOpts{
		Image:   builderImg,
		Offline: false,
		Mounts:  []docker.BindMount{{HostPath: ociDir, ContainerPath: "/out"}},
		Args:    pullArgs,
		Stdout:  progressOut,
		Stderr:  progressOut,
	}); err != nil {
		return "", fmt.Errorf("pull %q: %w", source, err)
	}
	return ociDir, nil
}

// ensureRuntimeOCI ensures a v2 runtime image (e.g. ghcr.io/ctrsploit/dqd:ctr_v2.0.4)
// is cached locally as an OCI Image Layout under $DQD_CACHE/runtime/, preserving
// exact remote compressed layer digests for GHCR cross-repo reuse.
func ensureRuntimeOCI(c context.Context, builderImg, runtimeRef, arch string, progressOut io.Writer) (string, error) {
	if expanded, err := expandTilde(runtimeRef); err == nil && isOCILayoutDir(expanded) {
		return filepath.Abs(expanded)
	}
	if arch == "" {
		arch = "amd64"
	}

	// Local-only image tag (no registry slash) -> export directly into a temp cache entry keyed by image ID.
	if !strings.Contains(runtimeRef, "/") {
		imgID, err := docker.ImageID(c, runtimeRef)
		if err != nil {
			return "", fmt.Errorf("local runtime image %q not found: %w", runtimeRef, err)
		}
		cacheRoot, err := dqdpaths.RuntimeCacheDir()
		if err != nil {
			return "", err
		}
		hexID := strings.TrimPrefix(imgID, "sha256:")
		if len(hexID) > 16 {
			hexID = hexID[:16]
		}
		cacheDir := filepath.Join(cacheRoot, "local-"+hexID)
		if isOCILayoutDir(cacheDir) {
			return cacheDir, nil
		}
		if err := os.MkdirAll(cacheRoot, 0o755); err != nil {
			return "", err
		}
		tmpDir, err := os.MkdirTemp(cacheRoot, ".tmp-rt-*")
		if err != nil {
			return "", err
		}
		cleanup := true
		defer func() {
			if cleanup {
				_ = os.RemoveAll(tmpDir)
			}
		}()
		if err := docker.SaveToOCILayout(c, runtimeRef, tmpDir); err != nil {
			return "", err
		}
		_ = os.Chmod(tmpDir, 0o755)
		if err := os.Rename(tmpDir, cacheDir); err != nil {
			if isOCILayoutDir(cacheDir) {
				return cacheDir, nil
			}
			return "", err
		}
		cleanup = false
		return cacheDir, nil
	}

	cacheRoot, err := dqdpaths.RuntimeCacheDir()
	if err != nil {
		return "", err
	}
	key := cacheKeySanitizeRE.ReplaceAllString(runtimeRef+"-"+arch, "_")
	cacheDir := filepath.Join(cacheRoot, key)
	if isOCILayoutDir(cacheDir) {
		return cacheDir, nil
	}
	if err := os.MkdirAll(cacheRoot, 0o755); err != nil {
		return "", err
	}
	tmpDir, err := os.MkdirTemp(cacheRoot, ".tmp-rt-*")
	if err != nil {
		return "", err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	if progressOut != nil {
		fmt.Fprintf(progressOut, "# caching runtime %s (%s)\n", runtimeRef, arch)
	}
	pullErr := docker.RunBuilder(c, docker.BuilderRunOpts{
		Image:   builderImg,
		Offline: false,
		Mounts:  []docker.BindMount{{HostPath: tmpDir, ContainerPath: "/out"}},
		Args:    []string{"pull", "--ref", runtimeRef, "--arch", arch, "--out-oci", "/out"},
		Stdout:  progressOut,
		Stderr:  progressOut,
	})
	if pullErr != nil {
		// Fall back to local Docker daemon export if the user preloaded the runtime image offline.
		if _, idErr := docker.ImageID(c, runtimeRef); idErr == nil {
			_ = os.RemoveAll(tmpDir)
			if err := docker.SaveToOCILayout(c, runtimeRef, tmpDir); err != nil {
				return "", fmt.Errorf("pull runtime %q failed (%v) and local export failed: %w", runtimeRef, pullErr, err)
			}
		} else {
			return "", fmt.Errorf("pull runtime %q: %w", runtimeRef, pullErr)
		}
	}
	_ = os.Chmod(tmpDir, 0o755)
	if err := os.Rename(tmpDir, cacheDir); err != nil {
		if isOCILayoutDir(cacheDir) {
			return cacheDir, nil
		}
		return "", err
	}
	cleanup = false
	return cacheDir, nil
}

// statHostPath validates that raw exists on the host (as a directory when
// wantDir is true, or as a non-directory file when false) and returns its
// absolute path. Calling this before bind-mounting prevents Docker from ever
// auto-creating missing host paths.
func statHostPath(flagName, raw string, wantDir bool) (string, error) {
	expanded, err := expandTilde(raw)
	if err != nil {
		return "", fmt.Errorf("%s: %w", flagName, err)
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", fmt.Errorf("resolve %s %q: %w", flagName, raw, err)
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("%s %q: %w", flagName, raw, err)
	}
	if wantDir && !fi.IsDir() {
		return "", fmt.Errorf("%s %q must be a directory", flagName, raw)
	}
	if !wantDir && fi.IsDir() {
		return "", fmt.Errorf("%s %q must be a file, not a directory", flagName, raw)
	}
	return abs, nil
}

// commitDirAtomic moves staging directory srcTmp into dstDir atomically,
// refusing unsafe destinations (/, $HOME, current working directory, or the
// staging parent itself) even when force is set.
func commitDirAtomic(srcTmp, dstDir string, force bool) error {
	cleanDst := filepath.Clean(dstDir)
	if cleanDst == "/" || cleanDst == filepath.Dir(cleanDst) {
		return fmt.Errorf("refusing to overwrite root directory %q", cleanDst)
	}
	if home, err := os.UserHomeDir(); err == nil && cleanDst == filepath.Clean(home) {
		return fmt.Errorf("refusing to overwrite home directory %q", cleanDst)
	}
	if cwd, err := os.Getwd(); err == nil && cleanDst == filepath.Clean(cwd) {
		return fmt.Errorf("refusing to overwrite current working directory %q", cleanDst)
	}
	if srcTmp != "" && cleanDst == filepath.Clean(filepath.Dir(srcTmp)) {
		return fmt.Errorf("refusing to overwrite staging parent directory %q", cleanDst)
	}

	if _, err := os.Stat(cleanDst); err == nil {
		if !force {
			return fmt.Errorf("%q already exists (pass --force to overwrite)", cleanDst)
		}
		if err := os.RemoveAll(cleanDst); err != nil {
			return fmt.Errorf("remove existing %s: %w", cleanDst, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_ = os.Chmod(srcTmp, 0o755)
	if err := os.Rename(srcTmp, cleanDst); err != nil {
		return fmt.Errorf("commit %s: %w", cleanDst, err)
	}
	return nil
}

// kernelMetaView is a lightweight pure-Go projection of kernel-meta.json so
// `dqd kernel list/inspect` work without importing builder/spec into cli/go.mod.
type kernelMetaView struct {
	SchemaVersion string `json:"schema_version"`
	Version       string `json:"version"`
	Arch          string `json:"arch"`
	ImageFormat   string `json:"image_format,omitempty"`
	Capabilities  struct {
		OverlayFS           bool     `json:"overlayfs"`
		Erofs               bool     `json:"erofs"`
		ErofsProfile        string   `json:"erofs_profile,omitempty"`
		SquashFS            bool     `json:"squashfs"`
		Ext4DisableFeatures []string `json:"ext4_disable_features,omitempty"`
		Virtio              struct {
			Blk    bool `json:"blk"`
			Net    bool `json:"net"`
			Serial bool `json:"serial"`
			Vsock  bool `json:"vsock"`
		} `json:"virtio"`
	} `json:"capabilities"`
	Artifacts struct {
		Image             string `json:"image"`
		ImageSHA256       string `json:"image_sha256"`
		BootModules       string `json:"boot_modules,omitempty"`
		BootModulesSHA256 string `json:"boot_modules_sha256,omitempty"`
		ModulesImg        string `json:"modules_img,omitempty"`
		ModulesImgSHA256  string `json:"modules_img_sha256,omitempty"`
		ModulesFormat     string `json:"modules_format,omitempty"`
	} `json:"artifacts"`
	Debug *struct {
		Vmlinux       string `json:"vmlinux,omitempty"`
		VmlinuxSHA256 string `json:"vmlinux_sha256,omitempty"`
		Config        string `json:"config,omitempty"`
		ConfigSHA256  string `json:"config_sha256,omitempty"`
	} `json:"debug,omitempty"`
}

func readKernelMetaFile(dir string) (*kernelMetaView, error) {
	b, err := os.ReadFile(filepath.Join(dir, "kernel-meta.json"))
	if err != nil {
		return nil, err
	}
	var km kernelMetaView
	if err := json.Unmarshal(b, &km); err != nil {
		return nil, fmt.Errorf("parse %s/kernel-meta.json: %w", dir, err)
	}
	return &km, nil
}

// resolveLocalOrCachedKernel resolves either a cached short name under
// $DQD_CACHE/kernels/<spec>/ or an existing local directory path containing
// kernel-meta.json.
func resolveLocalOrCachedKernel(spec string) (dir string, name string, err error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "", "", fmt.Errorf("kernel name or directory path is required")
	}
	if isLocalKernelSpec(spec) {
		p, err := expandTilde(spec)
		if err != nil {
			return "", "", err
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", "", err
		}
		if _, err := os.Stat(filepath.Join(abs, "kernel-meta.json")); err != nil {
			return "", "", fmt.Errorf("kernel directory %q missing kernel-meta.json: %w", abs, err)
		}
		return abs, filepath.Base(abs), nil
	}
	if snapshotNameRE.MatchString(spec) {
		root, err := dqdpaths.KernelCacheDir()
		if err != nil {
			return "", "", err
		}
		cand := filepath.Join(root, spec)
		if _, err := os.Stat(filepath.Join(cand, "kernel-meta.json")); err == nil {
			return cand, spec, nil
		}
		return "", "", fmt.Errorf("kernel bundle %q not found in %s (run `kernel list` to see available bundles)", spec, root)
	}
	return "", "", fmt.Errorf("invalid kernel bundle %q (pass a cached name or local directory path)", spec)
}
