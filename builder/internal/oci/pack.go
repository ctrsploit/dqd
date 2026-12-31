package oci

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ctrsploit/dqd/builder/spec"
)

// PackRequest configures deterministic OCI Image Layout assembly for a v2 bundle.
type PackRequest struct {
	RuntimeOCIDir      string    // OCI Image Layout of dqd-runtime-v2 (shared Layer 0..R-1)
	RuntimeArch        spec.Arch // optional container runtime arch (defaults to guest arch if present, else runtime-oci arch)
	BundleDir          string    // v2 bundle directory containing vm-manifest.json, layers/, kernel/, optional data/
	OutOCIDir          string    // output OCI Image Layout directory
	SplitKernelPayload bool      // emit kernel-payload:<kver> + kernel-meta:<kver> separately to match PackKernel Layer 0 digest
	DockerLoadRefs     []string  // optional RepoTags to emit a Docker-save manifest.json for `docker load`
}

// PackedLayerInfo records a single layer in the assembled OCI image.
type PackedLayerInfo struct {
	Role      string
	Digest    string
	DiffID    string
	SizeBytes int64
}

// PackResult summarizes the assembled OCI Image Layout.
type PackResult struct {
	OutOCIDir      string
	ManifestDigest string
	ConfigDigest   string
	Arch           spec.Arch // container runtime architecture (OCI platform arch)
	GuestArch      spec.Arch // guest VM architecture from vm-manifest.json
	Layers         []PackedLayerInfo
}

type layerFileSpec struct {
	ArchivePath string // relative path inside container (e.g. "dqd/layers/00-xxx.erofs")
	DiskPath    string
}

type fullImageConfig struct {
	Created      string               `json:"created,omitempty"`
	Architecture string               `json:"architecture"`
	OS           string               `json:"os"`
	Config       containerRuntimeConf `json:"config"`
	RootFS       struct {
		Type    string   `json:"type"`
		DiffIDs []string `json:"diff_ids"`
	} `json:"rootfs"`
}

type containerRuntimeConf struct {
	User         string              `json:"User,omitempty"`
	ExposedPorts map[string]struct{} `json:"ExposedPorts,omitempty"`
	Env          []string            `json:"Env,omitempty"`
	Entrypoint   []string            `json:"Entrypoint,omitempty"`
	Cmd          []string            `json:"Cmd,omitempty"`
	WorkingDir   string              `json:"WorkingDir,omitempty"`
	Labels       map[string]string   `json:"Labels,omitempty"`
}

// Pack assembles a deterministic multi-layer OCI Image Layout from a shared
// dqd-runtime OCI layout and a built v2 bundle:
//
//   - Layer 0..R-1: dqd-runtime layers copied verbatim (identical digests across envs)
//   - Layer R: OS Base layer 00 (/dqd/layers/00-...)
//   - Layer R+1: decoupled Kernel Bundle (/dqd/kernel/<kver>/{image,boot-modules,modules.img,kernel-meta.json},
//     or when SplitKernelPayload is true: kernel-payload:<kver> without kernel-meta.json,
//     optional kernel-debug:<kver>, and tiny kernel-meta:<kver> matching PackKernel digests)
//   - Optional Kernel Debug layer: /dqd/kernel/<kver>/debug/...
//   - Optional Data layer(s): one per seeded DataMount (/dqd/data/...) — packed
//     before node-specific incremental rootfs layers so sibling cluster nodes
//     (e.g. K8s master & worker) share a contiguous Docker chainID prefix across
//     runtime + OS Base + Kernel + seeded data disks.
//   - Incremental Rootfs layers 01..N-1: one deterministic OCI layer per delta (/dqd/layers/...)
//   - Optional pinned Initramfs layer: /dqd/initramfs/...
//   - Manifest layer (< 4KB): /dqd/vm-manifest.json
func Pack(req PackRequest) (*PackResult, error) {
	if req.RuntimeOCIDir == "" || req.BundleDir == "" || req.OutOCIDir == "" {
		return nil, errors.New("runtime-oci, bundle, and out-oci are required")
	}

	manifestPath := filepath.Join(req.BundleDir, "vm-manifest.json")
	mBytes, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("read vm-manifest.json: %w", err)
	}
	m, err := spec.ParseManifest(mBytes)
	if err != nil {
		return nil, err
	}

	kernelDir := filepath.Join(req.BundleDir, filepath.FromSlash(m.Kernel.Dir))
	kMetaPath := filepath.Join(kernelDir, "kernel-meta.json")
	kBytes, err := os.ReadFile(kMetaPath)
	if err != nil {
		return nil, fmt.Errorf("read kernel-meta.json: %w", err)
	}
	k, err := spec.ParseKernelMeta(kBytes)
	if err != nil {
		return nil, err
	}
	if err := spec.ValidateCompatibility(m, k); err != nil {
		return nil, fmt.Errorf("manifest/kernel incompatible: %w", err)
	}

	rtLayout, err := OpenLayout(req.RuntimeOCIDir)
	if err != nil {
		return nil, fmt.Errorf("open runtime oci layout: %w", err)
	}
	var rtImg *Image
	if req.RuntimeArch != "" {
		rtImg, err = rtLayout.ResolveImage(req.RuntimeArch)
		if err != nil {
			return nil, fmt.Errorf("resolve runtime image (%s): %w", req.RuntimeArch, err)
		}
	} else {
		rtImg, err = rtLayout.ResolveImage(m.Arch)
		if err != nil {
			// Allow cross-arch container packing (e.g. arm64 guest bundle packed
			// onto an amd64 multi-arch dqd/v2 runtime hosting qemu-system-aarch64).
			rtImg, err = rtLayout.ResolveImage("")
			if err != nil {
				return nil, fmt.Errorf("resolve runtime image (guest=%s): %w", m.Arch, err)
			}
		}
	}
	rtCfgBytes, err := rtLayout.ReadBlob(rtImg.ConfigDigest)
	if err != nil {
		return nil, fmt.Errorf("read runtime image config: %w", err)
	}
	var rtCfg fullImageConfig
	if err := json.Unmarshal(rtCfgBytes, &rtCfg); err != nil {
		return nil, fmt.Errorf("parse runtime image config: %w", err)
	}

	blobDir := filepath.Join(req.OutOCIDir, "blobs", "sha256")
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir out blobs dir: %w", err)
	}

	var (
		layerDescs []Descriptor
		diffIDs    []string
		packedInfo []PackedLayerInfo
	)

	// 1. Copy already-compressed runtime layers verbatim (keeping exact GHCR digests);
	//    deterministically gzip uncompressed tar layers (e.g. from `docker save`).
	for i, rl := range rtImg.Layers {
		srcBlob, err := rtLayout.BlobPath(rl.Digest)
		if err != nil {
			return nil, err
		}
		var desc Descriptor
		if isUncompressedTarLayer(rl.MediaType, srcBlob) {
			desc, err = compressBlobDeterministic(srcBlob, blobDir)
			if err != nil {
				return nil, fmt.Errorf("compress runtime layer %d (%s): %w", i, rl.Digest, err)
			}
		} else {
			dstHex := strings.TrimPrefix(rl.Digest, "sha256:")
			dstBlob := filepath.Join(blobDir, dstHex)
			if err := copyBlobVerbatim(srcBlob, dstBlob); err != nil {
				return nil, fmt.Errorf("copy runtime layer %d (%s): %w", i, rl.Digest, err)
			}
			mt := rl.MediaType
			if mt == "" {
				mt = MediaTypeOCILayerTarGzip
			}
			desc = Descriptor{
				MediaType: mt,
				Digest:    rl.Digest,
				Size:      rl.Size,
			}
		}
		layerDescs = append(layerDescs, desc)
		diffIDs = append(diffIDs, rl.DiffID)
		packedInfo = append(packedInfo, PackedLayerInfo{
			Role:      fmt.Sprintf("runtime[%d]", i),
			Digest:    desc.Digest,
			DiffID:    rl.DiffID,
			SizeBytes: desc.Size,
		})
	}

	addDeterministicLayer := func(role string, files []layerFileSpec) error {
		desc, diffID, err := writeDeterministicLayer(blobDir, files)
		if err != nil {
			return fmt.Errorf("pack %s layer: %w", role, err)
		}
		layerDescs = append(layerDescs, desc)
		diffIDs = append(diffIDs, diffID)
		packedInfo = append(packedInfo, PackedLayerInfo{
			Role:      role,
			Digest:    desc.Digest,
			DiffID:    diffID,
			SizeBytes: desc.Size,
		})
		return nil
	}

	// 2. Pack Layer 00 (OS Base) first so even swapped-kernel children share it.
	if len(m.RootfsLayers) > 0 {
		rl := m.RootfsLayers[0]
		diskPath := filepath.Join(req.BundleDir, filepath.FromSlash(rl.Path))
		archivePath := path.Join("dqd", rl.Path)
		if err := addDeterministicLayer("rootfs:"+rl.ID, []layerFileSpec{
			{ArchivePath: archivePath, DiskPath: diskPath},
		}); err != nil {
			return nil, err
		}
	}

	// 3. Pack standalone Kernel Bundle layer right after OS Base:
	//    - Same-kernel children (runc, docker, k8s) reuse runtime + OS Base + Kernel (chainID hit).
	//    - Swapped-kernel children still reuse runtime + OS Base with zero old kernel carried.
	//    - When SplitKernelPayload is true (e.g. V2_KERNEL_ENV / V2_KERNEL_BUNDLE builds),
	//      emit kernel-payload:<kver> with the exact same file set and archive paths as
	//      PackKernel Layer 0 (without kernel-meta.json), followed by optional kernel-debug
	//      and a tiny kernel-meta:<kver> layer, so the kernel payload layer has 100% identical
	//      SHA256 digest to standalone kernel/* OCI images and mounts with zero upload bytes.
	//    - When SplitKernelPayload is false (default), preserve the combined kernel:<kver>
	//      layer layout unchanged for 100% digest compatibility with existing parent VM images.
	kernelPayloadFiles := []layerFileSpec{
		{ArchivePath: path.Join("dqd", m.Kernel.Dir, k.Artifacts.Image), DiskPath: filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.Image))},
	}
	if k.Artifacts.BootModules != "" {
		kernelPayloadFiles = append(kernelPayloadFiles, layerFileSpec{
			ArchivePath: path.Join("dqd", m.Kernel.Dir, k.Artifacts.BootModules),
			DiskPath:    filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.BootModules)),
		})
	}
	if k.Artifacts.ModulesImg != "" {
		kernelPayloadFiles = append(kernelPayloadFiles, layerFileSpec{
			ArchivePath: path.Join("dqd", m.Kernel.Dir, k.Artifacts.ModulesImg),
			DiskPath:    filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.ModulesImg)),
		})
	}
	if req.SplitKernelPayload {
		if err := addDeterministicLayer("kernel-payload:"+k.Version, kernelPayloadFiles); err != nil {
			return nil, err
		}
	} else {
		kernelFiles := append([]layerFileSpec{
			{ArchivePath: path.Join("dqd", m.Kernel.Dir, "kernel-meta.json"), DiskPath: kMetaPath},
		}, kernelPayloadFiles...)
		if err := addDeterministicLayer("kernel:"+k.Version, kernelFiles); err != nil {
			return nil, err
		}
	}

	// 3b. Pack optional Kernel Debug layer separately so non-debug pulls stay lean.
	if k.Debug != nil {
		var dbgFiles []layerFileSpec
		if k.Debug.Vmlinux != "" {
			dbgFiles = append(dbgFiles, layerFileSpec{
				ArchivePath: path.Join("dqd", m.Kernel.Dir, k.Debug.Vmlinux),
				DiskPath:    filepath.Join(kernelDir, filepath.FromSlash(k.Debug.Vmlinux)),
			})
		}
		if k.Debug.Config != "" {
			dbgFiles = append(dbgFiles, layerFileSpec{
				ArchivePath: path.Join("dqd", m.Kernel.Dir, k.Debug.Config),
				DiskPath:    filepath.Join(kernelDir, filepath.FromSlash(k.Debug.Config)),
			})
		}
		if len(dbgFiles) > 0 {
			if err := addDeterministicLayer("kernel-debug:"+k.Version, dbgFiles); err != nil {
				return nil, err
			}
		}
	}

	// 3c. When SplitKernelPayload is true, emit kernel-meta.json in its own tiny
	//     layer matching PackKernel's kernel-meta:<kver> layer digest.
	if req.SplitKernelPayload {
		if err := addDeterministicLayer("kernel-meta:"+k.Version, []layerFileSpec{
			{ArchivePath: path.Join("dqd", m.Kernel.Dir, "kernel-meta.json"), DiskPath: kMetaPath},
		}); err != nil {
			return nil, err
		}
	}

	// 4. Pack seeded data disk layers (if any) before node-specific incremental
	//    rootfs layers so sibling cluster nodes (e.g. K8s master/worker) keep an
	//    identical chainID prefix through runtime + 00-base + kernel + data.
	for _, dm := range m.DataMounts {
		if dm.Mode != spec.DataMountSeeded {
			continue
		}
		diskPath := filepath.Join(req.BundleDir, filepath.FromSlash(dm.BaseImage))
		archivePath := path.Join("dqd", dm.BaseImage)
		if err := addDeterministicLayer("data:"+dm.ID, []layerFileSpec{
			{ArchivePath: archivePath, DiskPath: diskPath},
		}); err != nil {
			return nil, err
		}
	}

	// 5. Pack remaining incremental logical rootfs layers (01-runtime, 02-delta, ...).
	for _, rl := range m.RootfsLayers[1:] {
		diskPath := filepath.Join(req.BundleDir, filepath.FromSlash(rl.Path))
		archivePath := path.Join("dqd", rl.Path)
		if err := addDeterministicLayer("rootfs:"+rl.ID, []layerFileSpec{
			{ArchivePath: archivePath, DiskPath: diskPath},
		}); err != nil {
			return nil, err
		}
	}

	// 6. Pack optional pinned initramfs if explicitly set on manifest.
	if m.Initramfs != nil {
		if err := addDeterministicLayer("initramfs", []layerFileSpec{
			{
				ArchivePath: path.Join("dqd", m.Initramfs.Path),
				DiskPath:    filepath.Join(req.BundleDir, filepath.FromSlash(m.Initramfs.Path)),
			},
		}); err != nil {
			return nil, err
		}
	}

	// 7. Pack tiny manifest layer (< 4KB).
	if err := addDeterministicLayer("manifest", []layerFileSpec{
		{ArchivePath: "dqd/vm-manifest.json", DiskPath: manifestPath},
	}); err != nil {
		return nil, err
	}

	// Build deterministic OCI image config inheriting runtime settings.
	// Container OCI Architecture tracks the host runtime binary arch (rtImg.Arch),
	// while vm-manifest.json preserves the guest VM arch (m.Arch).
	cfg := fullImageConfig{
		Created:      "1970-01-01T00:00:00Z",
		Architecture: string(rtImg.Arch),
		OS:           "linux",
		Config:       rtCfg.Config,
	}
	if len(cfg.Config.Entrypoint) == 0 {
		cfg.Config.Entrypoint = []string{"/usr/local/bin/dqd-launch"}
	}
	if cfg.Config.ExposedPorts == nil {
		cfg.Config.ExposedPorts = make(map[string]struct{})
	}
	cfg.Config.ExposedPorts[fmt.Sprintf("%d/tcp", m.Guest.SSHPort)] = struct{}{}
	cfg.RootFS.Type = "layers"
	cfg.RootFS.DiffIDs = diffIDs

	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("marshal oci config: %w", err)
	}
	cfgDigest, cfgSize, err := writeJSONBlob(blobDir, cfgBytes)
	if err != nil {
		return nil, err
	}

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
		return nil, fmt.Errorf("marshal oci manifest: %w", err)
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
				MediaType: MediaTypeOCIImageManifest,
				Digest:    mfDigest,
				Size:      mfSize,
				Platform: &Platform{
					OS:           "linux",
					Architecture: string(rtImg.Arch),
				},
				Annotations: map[string]string{
					"org.opencontainers.image.ref.name": "latest",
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

	// Optional Docker-load compatibility manifest.json (ignored by OCI Layout readers
	// and dqd-builder push, allowing `tar -C <out-oci> -cf - . | docker load` with zero skopeo).
	if len(req.DockerLoadRefs) > 0 {
		type dockerManifestEntry struct {
			Config   string   `json:"Config"`
			RepoTags []string `json:"RepoTags"`
			Layers   []string `json:"Layers"`
		}
		layerPaths := make([]string, len(layerDescs))
		for i, ld := range layerDescs {
			layerPaths[i] = "blobs/sha256/" + strings.TrimPrefix(ld.Digest, "sha256:")
		}
		dmBytes, err := json.Marshal([]dockerManifestEntry{{
			Config:   "blobs/sha256/" + strings.TrimPrefix(cfgDigest, "sha256:"),
			RepoTags: req.DockerLoadRefs,
			Layers:   layerPaths,
		}})
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(req.OutOCIDir, "manifest.json"), append(dmBytes, '\n'), 0o644); err != nil {
			return nil, err
		}
	}

	return &PackResult{
		OutOCIDir:      req.OutOCIDir,
		ManifestDigest: mfDigest,
		ConfigDigest:   cfgDigest,
		Arch:           rtImg.Arch,
		GuestArch:      m.Arch,
		Layers:         packedInfo,
	}, nil
}

// writeDeterministicLayer streams a deterministic PAX tar+gzip OCI layer blob
// directly to disk while computing both uncompressed diff_id and compressed
// blob digest in a single streaming pass (constant memory).
func writeDeterministicLayer(blobDir string, files []layerFileSpec) (Descriptor, string, error) {
	sorted := make([]layerFileSpec, len(files))
	copy(sorted, files)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].ArchivePath < sorted[j].ArchivePath
	})

	// Collect unique parent directories in deterministic lexicographical order.
	dirSet := make(map[string]struct{})
	for _, f := range sorted {
		cur := path.Dir(strings.TrimPrefix(f.ArchivePath, "/"))
		for cur != "." && cur != "" {
			dirSet[cur] = struct{}{}
			cur = path.Dir(cur)
		}
	}
	dirs := make([]string, 0, len(dirSet))
	for d := range dirSet {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)

	tmpFile, err := os.CreateTemp(blobDir, ".tmp-layer-*.tar.gz")
	if err != nil {
		return Descriptor{}, "", err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	blobHasher := sha256.New()
	countWriter := &byteCounter{w: io.MultiWriter(tmpFile, blobHasher)}
	gw, err := gzip.NewWriterLevel(countWriter, gzip.BestSpeed)
	if err != nil {
		return Descriptor{}, "", err
	}
	gw.Header = gzip.Header{}

	diffHasher := sha256.New()
	tw := tar.NewWriter(io.MultiWriter(gw, diffHasher))
	epoch := time.Unix(0, 0).UTC()

	for _, d := range dirs {
		if err := tw.WriteHeader(&tar.Header{
			Format:   tar.FormatPAX,
			Name:     d + "/",
			Typeflag: tar.TypeDir,
			Mode:     0o755,
			Uid:      0,
			Gid:      0,
			ModTime:  epoch,
		}); err != nil {
			return Descriptor{}, "", err
		}
	}

	for _, lf := range sorted {
		info, err := os.Stat(lf.DiskPath)
		if err != nil {
			return Descriptor{}, "", fmt.Errorf("stat %s: %w", lf.DiskPath, err)
		}
		if err := tw.WriteHeader(&tar.Header{
			Format:   tar.FormatPAX,
			Name:     strings.TrimPrefix(lf.ArchivePath, "/"),
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     info.Size(),
			Uid:      0,
			Gid:      0,
			ModTime:  epoch,
		}); err != nil {
			return Descriptor{}, "", err
		}
		in, err := os.Open(lf.DiskPath)
		if err != nil {
			return Descriptor{}, "", fmt.Errorf("open %s: %w", lf.DiskPath, err)
		}
		_, copyErr := io.Copy(tw, in)
		closeErr := in.Close()
		if copyErr != nil || closeErr != nil {
			return Descriptor{}, "", errors.Join(copyErr, closeErr)
		}
	}

	if err := tw.Close(); err != nil {
		return Descriptor{}, "", err
	}
	if err := gw.Close(); err != nil {
		return Descriptor{}, "", err
	}
	if err := tmpFile.Close(); err != nil {
		return Descriptor{}, "", err
	}

	blobHex := hex.EncodeToString(blobHasher.Sum(nil))
	diffID := "sha256:" + hex.EncodeToString(diffHasher.Sum(nil))
	dstPath := filepath.Join(blobDir, blobHex)
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return Descriptor{}, "", err
	}
	cleanup = false

	return Descriptor{
		MediaType: MediaTypeOCILayerTarGzip,
		Digest:    "sha256:" + blobHex,
		Size:      countWriter.n,
	}, diffID, nil
}

type byteCounter struct {
	w io.Writer
	n int64
}

func (c *byteCounter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func writeJSONBlob(blobDir string, data []byte) (string, int64, error) {
	sum := sha256.Sum256(data)
	hexDigest := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(blobDir, hexDigest), data, 0o644); err != nil {
		return "", 0, err
	}
	return "sha256:" + hexDigest, int64(len(data)), nil
}

func copyBlobVerbatim(src, dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}

// PackKernelRequest configures deterministic FROM-scratch OCI Image Layout
// assembly for a standalone Kernel Bundle directory.
type PackKernelRequest struct {
	KernelBundleDir string   // directory containing kernel-meta.json and kernel artifacts
	OutOCIDir       string   // output OCI Image Layout directory
	IncludeDebug    bool     // include debug/vmlinux & debug/config in a separate Layer 1
	DockerLoadRefs  []string // optional RepoTags to emit a Docker-save manifest.json for `docker load`
}

// PackKernel assembles a deterministic FROM-scratch OCI Image Layout for a
// standalone Kernel Bundle:
//
//   - Layer 0 (kernel-payload): /dqd/kernel/<kver>/{image,boot-modules,modules.img}
//     (identical digest between standard, -dbg, and VM images packed with SplitKernelPayload)
//   - Optional Layer 1 (kernel-debug, when IncludeDebug is true): /dqd/kernel/<kver>/debug/{vmlinux,config}
//   - Top Layer (kernel-meta, < 2KB): /dqd/kernel/<kver>/kernel-meta.json
//     (sanitized without debug refs when IncludeDebug is false)
func PackKernel(req PackKernelRequest) (*PackResult, error) {
	if req.KernelBundleDir == "" || req.OutOCIDir == "" {
		return nil, errors.New("kernel-dir and out-oci are required")
	}

	kMetaPath := filepath.Join(req.KernelBundleDir, "kernel-meta.json")
	kBytes, err := os.ReadFile(kMetaPath)
	if err != nil {
		return nil, fmt.Errorf("read kernel-meta.json: %w", err)
	}
	k, err := spec.ParseKernelMeta(kBytes)
	if err != nil {
		return nil, err
	}

	blobDir := filepath.Join(req.OutOCIDir, "blobs", "sha256")
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir out blobs dir: %w", err)
	}

	var (
		layerDescs []Descriptor
		diffIDs    []string
		packedInfo []PackedLayerInfo
	)
	addDeterministicLayer := func(role string, files []layerFileSpec) error {
		desc, diffID, err := writeDeterministicLayer(blobDir, files)
		if err != nil {
			return fmt.Errorf("pack %s layer: %w", role, err)
		}
		layerDescs = append(layerDescs, desc)
		diffIDs = append(diffIDs, diffID)
		packedInfo = append(packedInfo, PackedLayerInfo{
			Role:      role,
			Digest:    desc.Digest,
			DiffID:    diffID,
			SizeBytes: desc.Size,
		})
		return nil
	}

	kernelPrefix := path.Join("dqd", "kernel", k.Version)

	// Layer 0: kernel runtime payload (identical between standard, -dbg, and
	// VM images packed with SplitKernelPayload: true).
	payloadFiles := []layerFileSpec{
		{
			ArchivePath: path.Join(kernelPrefix, k.Artifacts.Image),
			DiskPath:    filepath.Join(req.KernelBundleDir, filepath.FromSlash(k.Artifacts.Image)),
		},
	}
	if k.Artifacts.BootModules != "" {
		payloadFiles = append(payloadFiles, layerFileSpec{
			ArchivePath: path.Join(kernelPrefix, k.Artifacts.BootModules),
			DiskPath:    filepath.Join(req.KernelBundleDir, filepath.FromSlash(k.Artifacts.BootModules)),
		})
	}
	if k.Artifacts.ModulesImg != "" {
		payloadFiles = append(payloadFiles, layerFileSpec{
			ArchivePath: path.Join(kernelPrefix, k.Artifacts.ModulesImg),
			DiskPath:    filepath.Join(req.KernelBundleDir, filepath.FromSlash(k.Artifacts.ModulesImg)),
		})
	}
	if err := addDeterministicLayer("kernel-payload:"+k.Version, payloadFiles); err != nil {
		return nil, err
	}

	// Optional Layer 1: debug assets (vmlinux, .config) kept separate from standard pulls.
	metaCopy := *k
	if req.IncludeDebug && k.Debug != nil {
		var dbgFiles []layerFileSpec
		if k.Debug.Vmlinux != "" {
			dbgFiles = append(dbgFiles, layerFileSpec{
				ArchivePath: path.Join(kernelPrefix, k.Debug.Vmlinux),
				DiskPath:    filepath.Join(req.KernelBundleDir, filepath.FromSlash(k.Debug.Vmlinux)),
			})
		}
		if k.Debug.Config != "" {
			dbgFiles = append(dbgFiles, layerFileSpec{
				ArchivePath: path.Join(kernelPrefix, k.Debug.Config),
				DiskPath:    filepath.Join(req.KernelBundleDir, filepath.FromSlash(k.Debug.Config)),
			})
		}
		if len(dbgFiles) > 0 {
			if err := addDeterministicLayer("kernel-debug:"+k.Version, dbgFiles); err != nil {
				return nil, err
			}
		}
	} else {
		metaCopy.Debug = nil
	}

	// Top tiny layer: kernel-meta.json matching the packaged artifact set.
	metaBytes, err := spec.MarshalKernelMeta(&metaCopy)
	if err != nil {
		return nil, fmt.Errorf("marshal kernel-meta.json: %w", err)
	}
	tmpMeta, err := os.CreateTemp(blobDir, ".tmp-kernel-meta-*.json")
	if err != nil {
		return nil, err
	}
	tmpMetaPath := tmpMeta.Name()
	defer os.Remove(tmpMetaPath)
	if _, err := tmpMeta.Write(metaBytes); err != nil {
		_ = tmpMeta.Close()
		return nil, err
	}
	if err := tmpMeta.Close(); err != nil {
		return nil, err
	}
	if err := addDeterministicLayer("kernel-meta:"+k.Version, []layerFileSpec{
		{ArchivePath: path.Join(kernelPrefix, "kernel-meta.json"), DiskPath: tmpMetaPath},
	}); err != nil {
		return nil, err
	}

	cfg := fullImageConfig{
		Created:      "1970-01-01T00:00:00Z",
		Architecture: string(k.Arch),
		OS:           "linux",
		Config: containerRuntimeConf{
			Cmd: []string{"/dqd-kernel"},
			Labels: map[string]string{
				"org.ctrsploit.dqd.artifact":       "kernel-bundle",
				"org.ctrsploit.dqd.kernel.version": k.Version,
				"org.ctrsploit.dqd.kernel.arch":    string(k.Arch),
			},
		},
	}
	cfg.RootFS.Type = "layers"
	cfg.RootFS.DiffIDs = diffIDs

	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("marshal kernel oci config: %w", err)
	}
	cfgDigest, cfgSize, err := writeJSONBlob(blobDir, cfgBytes)
	if err != nil {
		return nil, err
	}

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
		return nil, fmt.Errorf("marshal kernel oci manifest: %w", err)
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
				MediaType: MediaTypeOCIImageManifest,
				Digest:    mfDigest,
				Size:      mfSize,
				Platform: &Platform{
					OS:           "linux",
					Architecture: string(k.Arch),
				},
				Annotations: map[string]string{
					"org.opencontainers.image.ref.name": "latest",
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

	if len(req.DockerLoadRefs) > 0 {
		type dockerManifestEntry struct {
			Config   string   `json:"Config"`
			RepoTags []string `json:"RepoTags"`
			Layers   []string `json:"Layers"`
		}
		layerPaths := make([]string, len(layerDescs))
		for i, ld := range layerDescs {
			layerPaths[i] = "blobs/sha256/" + strings.TrimPrefix(ld.Digest, "sha256:")
		}
		dmBytes, err := json.Marshal([]dockerManifestEntry{{
			Config:   "blobs/sha256/" + strings.TrimPrefix(cfgDigest, "sha256:"),
			RepoTags: req.DockerLoadRefs,
			Layers:   layerPaths,
		}})
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(req.OutOCIDir, "manifest.json"), append(dmBytes, '\n'), 0o644); err != nil {
			return nil, err
		}
	}

	return &PackResult{
		OutOCIDir:      req.OutOCIDir,
		ManifestDigest: mfDigest,
		ConfigDigest:   cfgDigest,
		Arch:           k.Arch,
		GuestArch:      k.Arch,
		Layers:         packedInfo,
	}, nil
}

func isUncompressedTarLayer(mediaType, blobPath string) bool {
	if mediaType == MediaTypeOCILayerTar || strings.HasSuffix(mediaType, ".tar") {
		return true
	}
	f, err := os.Open(blobPath)
	if err != nil {
		return false
	}
	defer f.Close()
	var magic [4]byte
	n, _ := io.ReadFull(f, magic[:])
	// Already gzip (1f 8b) or zstd (28 b5 2f fd).
	if n >= 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		return false
	}
	if n >= 4 && magic[0] == 0x28 && magic[1] == 0xb5 && magic[2] == 0x2f && magic[3] == 0xfd {
		return false
	}
	return mediaType == ""
}

func compressBlobDeterministic(srcPath, blobDir string) (Descriptor, error) {
	in, err := os.Open(srcPath)
	if err != nil {
		return Descriptor{}, err
	}
	defer in.Close()

	tmpFile, err := os.CreateTemp(blobDir, ".tmp-rt-gz-*")
	if err != nil {
		return Descriptor{}, err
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
	cw := &byteCounter{w: io.MultiWriter(tmpFile, h)}
	gw, err := gzip.NewWriterLevel(cw, gzip.BestSpeed)
	if err != nil {
		return Descriptor{}, err
	}
	gw.Header = gzip.Header{}

	if _, err := io.Copy(gw, in); err != nil {
		_ = gw.Close()
		return Descriptor{}, err
	}
	if err := gw.Close(); err != nil {
		return Descriptor{}, err
	}
	if err := tmpFile.Close(); err != nil {
		return Descriptor{}, err
	}

	hexDigest := hex.EncodeToString(h.Sum(nil))
	dstPath := filepath.Join(blobDir, hexDigest)
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return Descriptor{}, err
	}
	cleanup = false

	return Descriptor{
		MediaType: MediaTypeOCILayerTarGzip,
		Digest:    "sha256:" + hexDigest,
		Size:      cw.n,
	}, nil
}
