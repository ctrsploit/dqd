package builder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ctrsploit/dqd/builder/internal/disk"
	"github.com/ctrsploit/dqd/builder/internal/fsstream"
	"github.com/ctrsploit/dqd/builder/internal/kernel"
	"github.com/ctrsploit/dqd/builder/internal/oci"
	"github.com/ctrsploit/dqd/builder/spec"
)

// BuildRequest configures a rootless streaming build from an OCI Image Layout.
type BuildRequest struct {
	OCILayoutDir        string
	ParentOCILayoutDir  string
	Arch                spec.Arch
	OutDir              string
	TempDir             string
	LayerID             string
	PreferredFormat     spec.DiskFormat
	RWDiskSizeMB        int64
	RWDiskFormat        spec.DiskFormat
	Hostname            string
	SSHAuthorizedKey    string
	SkipGuestInject     bool
	SkipKernelExtract   bool
	CrossLayerWhiteouts bool
}

// BuildOutput reports the generated artifacts and validated manifest.
type BuildOutput struct {
	ManifestPath string
	Manifest     *spec.VMManifest
	KernelMeta   *spec.KernelMeta
	LayerPath    string
	LayerFormat  spec.DiskFormat
	LayerSHA256  string
	LayerBytes   int64
}

// Build executes an unprivileged streaming OCI-layout-to-v2-bundle build.
func Build(ctx context.Context, req BuildRequest) (*BuildOutput, error) {
	if req.OCILayoutDir == "" {
		return nil, errors.New("oci layout dir is required")
	}
	if req.OutDir == "" {
		return nil, errors.New("output dir is required")
	}
	if err := os.MkdirAll(req.OutDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir out dir: %w", err)
	}
	tempDir := req.TempDir
	if tempDir != "" {
		if err := os.MkdirAll(tempDir, 0o755); err != nil {
			return nil, fmt.Errorf("mkdir temp dir: %w", err)
		}
	}

	layout, err := oci.OpenLayout(req.OCILayoutDir)
	if err != nil {
		return nil, fmt.Errorf("open oci layout: %w", err)
	}
	img, err := layout.ResolveImage(req.Arch)
	if err != nil {
		return nil, fmt.Errorf("resolve oci image: %w", err)
	}

	var parentImg *oci.Image
	if req.ParentOCILayoutDir != "" {
		pLayout, err := oci.OpenLayout(req.ParentOCILayoutDir)
		if err != nil {
			return nil, fmt.Errorf("open parent oci layout: %w", err)
		}
		parentImg, err = pLayout.ResolveImage(img.Arch)
		if err != nil {
			return nil, fmt.Errorf("resolve parent oci image: %w", err)
		}
	}

	slicedLayers, parentDiffIDs, err := img.SliceAfterParent(parentImg)
	if err != nil {
		return nil, fmt.Errorf("slice oci layers: %w", err)
	}
	if len(slicedLayers) == 0 {
		return nil, errors.New("no layers to build after parent diff_ids slice")
	}

	openers := make([]fsstream.LayerOpener, len(slicedLayers))
	for i, ld := range slicedLayers {
		layerDesc := ld
		openers[i] = func() (io.ReadCloser, error) {
			return img.OpenLayerTar(layerDesc)
		}
	}

	crossLayerWh := req.CrossLayerWhiteouts || parentImg != nil
	tree, err := fsstream.MergeLayers(openers, fsstream.MergeOptions{
		CrossLayerWhiteouts: crossLayerWh,
	})
	if err != nil {
		return nil, fmt.Errorf("merge oci layers: %w", err)
	}

	// Step 1: Extract Kernel Bundle (unless explicitly skipped).
	var kRes *kernel.ExtractResult
	if !req.SkipKernelExtract {
		// Discover version into a temporary staging dir, then move to kernel/<kver>.
		tmpKernelDir, err := os.MkdirTemp(tempDir, "dqd-kernel-stage-*")
		if err != nil {
			return nil, fmt.Errorf("create kernel stage dir: %w", err)
		}
		defer os.RemoveAll(tmpKernelDir)

		kRes, err = kernel.ExtractFromTree(ctx, tree, openers, img.Arch, tmpKernelDir, tempDir, req.PreferredFormat)
		if err != nil {
			return nil, fmt.Errorf("extract kernel bundle: %w", err)
		}

		finalKernelDir := filepath.Join(req.OutDir, "kernel", kRes.Version)
		_ = os.RemoveAll(finalKernelDir)
		if err := os.MkdirAll(filepath.Dir(finalKernelDir), 0o755); err != nil {
			return nil, fmt.Errorf("mkdir kernel parent dir: %w", err)
		}
		if err := moveDir(tmpKernelDir, finalKernelDir); err != nil {
			return nil, fmt.Errorf("install kernel bundle: %w", err)
		}
		kRes.BundleDir = finalKernelDir

		for _, sp := range kRes.StripPaths {
			tree.StripPath(sp)
		}
	}

	// Step 2: Declarative guest configuration injection.
	console := "ttyS0"
	if img.Arch == spec.ArchARM64 {
		console = "ttyAMA0"
	}
	guestInit := "/sbin/init"
	if !req.SkipGuestInject {
		_, detectedInit, err := fsstream.ApplyGuestDefaults(tree, openers, fsstream.GuestInjectConfig{
			Hostname:         req.Hostname,
			Console:          console,
			SSHAuthorizedKey: req.SSHAuthorizedKey,
		})
		if err != nil {
			return nil, fmt.Errorf("inject guest defaults: %w", err)
		}
		guestInit = detectedInit
	}

	// Step 3: Stream merged VFS directly into read-only block image.
	var rootFmt spec.DiskFormat
	var diskOpts disk.Options
	if kRes != nil {
		rootFmt, err = kernel.SelectRootfsFormat(kRes.Meta.Capabilities.FS, req.PreferredFormat)
		if err != nil {
			return nil, fmt.Errorf("select rootfs format: %w", err)
		}
		diskOpts.EROFSProfile = kRes.Meta.Capabilities.FS.EROFSProfile
		diskOpts.SquashFSComp = kernel.PickSquashFSComp(kRes.Meta.Capabilities.FS.SquashFSComp)
	} else {
		rootFmt = req.PreferredFormat
		if rootFmt == "" {
			if disk.HasTool(spec.FormatEROFS) {
				rootFmt = spec.FormatEROFS
			} else if disk.HasTool(spec.FormatSquashFS) {
				rootFmt = spec.FormatSquashFS
			} else {
				return nil, errors.New("neither mkfs.erofs nor sqfstar found in PATH")
			}
		}
		diskOpts.EROFSProfile = spec.EROFSProfile54LZ4HC
		diskOpts.SquashFSComp = "lz4"
	}

	ext := string(rootFmt)
	if rootFmt == spec.FormatSquashFS {
		ext = "sqfs"
	}
	layersDir := filepath.Join(req.OutDir, "layers")
	if err := os.MkdirAll(layersDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir layers dir: %w", err)
	}
	tmpLayerPath := filepath.Join(layersDir, ".tmp-layer."+ext)
	diskRes, err := disk.BuildFromTarStream(ctx, rootFmt, diskOpts, tmpLayerPath, func(w io.Writer) error {
		return tree.WriteTar(openers, tempDir, w)
	})
	if err != nil {
		return nil, fmt.Errorf("build rootfs layer image: %w", err)
	}

	shaHex := strings.TrimPrefix(diskRes.SHA256, "sha256:")
	layerFilename := fmt.Sprintf("00-%s.%s", shaHex[:12], ext)
	finalLayerPath := filepath.Join(layersDir, layerFilename)
	if err := os.Rename(tmpLayerPath, finalLayerPath); err != nil {
		return nil, fmt.Errorf("rename layer image: %w", err)
	}

	out := &BuildOutput{
		LayerPath:   finalLayerPath,
		LayerFormat: diskRes.Format,
		LayerSHA256: diskRes.SHA256,
		LayerBytes:  diskRes.SizeBytes,
	}

	// Skip vm-manifest.json assembly when building kernel-less synthetic fixtures.
	if kRes == nil {
		return out, nil
	}

	layerID := req.LayerID
	if layerID == "" {
		layerID = "00-base"
	}
	rwSizeMB := req.RWDiskSizeMB
	if rwSizeMB <= 0 {
		rwSizeMB = 10240
	}
	rwFormat := req.RWDiskFormat
	if rwFormat == "" {
		rwFormat = spec.FormatQCOW2
	}

	manifest := &spec.VMManifest{
		SchemaVersion: spec.CurrentSchemaVersion,
		Arch:          img.Arch,
		StorageMode:   spec.StorageModeLayeredOverlay,
		Kernel: spec.KernelRef{
			Version:    kRes.Version,
			Dir:        "kernel/" + kRes.Version,
			MetaSHA256: kRes.MetaSHA256,
		},
		RootfsLayers: []spec.RootfsLayer{
			{
				ID:        layerID,
				Serial:    spec.LayerSerial(0),
				Path:      "layers/" + layerFilename,
				Format:    diskRes.Format,
				SizeBytes: diskRes.SizeBytes,
				SHA256:    diskRes.SHA256,
			},
		},
		RWDisk: spec.RWDisk{
			Serial:              spec.RWDiskSerial,
			SizeMB:              rwSizeMB,
			Format:              rwFormat,
			Ext4DisableFeatures: kRes.Meta.Capabilities.FS.Ext4DisableFeatures,
		},
		Guest: spec.GuestSpec{
			Init:        guestInit,
			Console:     console,
			SSHPort:     22,
			ReadyProbes: []string{"tcp://127.0.0.1:22"},
		},
		Provenance: spec.Provenance{
			SourceImageDigest: img.ManifestDigest,
			ParentDiffIDs:     parentDiffIDs,
			InjectedPaths:     tree.InjectedPaths,
			StrippedPaths:     tree.StrippedPaths,
		},
	}

	if err := spec.ValidateCompatibility(manifest, kRes.Meta); err != nil {
		return nil, fmt.Errorf("manifest/kernel compatibility check failed: %w", err)
	}

	manifestBytes, err := spec.MarshalManifest(manifest)
	if err != nil {
		return nil, fmt.Errorf("marshal vm-manifest.json: %w", err)
	}
	manifestPath := filepath.Join(req.OutDir, "vm-manifest.json")
	if err := os.WriteFile(manifestPath, manifestBytes, 0o644); err != nil {
		return nil, fmt.Errorf("write vm-manifest.json: %w", err)
	}

	out.ManifestPath = manifestPath
	out.Manifest = manifest
	out.KernelMeta = kRes.Meta
	return out, nil
}

// PackMicroInitramfs packages a static dqd-init binary into a deterministic
// gzip-compressed SVR4 newc CPIO archive without root or external cpio tools.
func PackMicroInitramfs(initBinPath, outPath string) (string, error) {
	initBytes, err := os.ReadFile(initBinPath)
	if err != nil {
		return "", fmt.Errorf("read dqd-init binary: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return "", fmt.Errorf("mkdir initramfs dir: %w", err)
	}

	entries := []kernel.CPIOEntry{
		{Name: "dev", Mode: 0o040755},
		{Name: "newroot", Mode: 0o040755},
		{Name: "proc", Mode: 0o040755},
		{Name: "run", Mode: 0o040755},
		{Name: "sys", Mode: 0o040755},
		{Name: "init", Mode: 0o100755, Body: initBytes},
	}

	f, err := os.Create(outPath)
	if err != nil {
		return "", fmt.Errorf("create %s: %w", outPath, err)
	}
	err = kernel.WriteNewcCPIOGzip(f, entries)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(outPath)
		return "", errors.Join(err, closeErr)
	}

	_, digest, err := disk.FileDigest(outPath)
	if err != nil {
		return "", err
	}
	return digest, nil
}

// moveDir renames src to dst, falling back to copy+remove across filesystems.
func moveDir(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		s := filepath.Join(src, e.Name())
		d := filepath.Join(dst, e.Name())
		if e.IsDir() {
			if err := moveDir(s, d); err != nil {
				return err
			}
			continue
		}
		data, err := os.ReadFile(s)
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if err := os.WriteFile(d, data, info.Mode()); err != nil {
			return err
		}
	}
	return os.RemoveAll(src)
}
