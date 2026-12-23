package builder

import (
	"archive/tar"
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
	ParentBundleDir     string // parent v2 bundle dir (vm-manifest.json + layers + kernel) for logical layering
	KernelBundleDir     string // optional standalone Kernel Bundle override (decouples OS Base from Kernel)
	Arch                spec.Arch
	OutDir              string
	TempDir             string
	LayerID             string
	StorageMode         spec.StorageMode // optional override ("layered_overlay" or "single_ext4"; default auto)
	PreferredFormat     spec.DiskFormat
	RWDiskSizeMB        int64
	RWDiskFormat        spec.DiskFormat
	Hostname            string
	SSHAuthorizedKey    string
	DataMounts          []spec.DataMount
	DisableAutoDataMnt  bool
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
	Warnings     []string
}

// Build executes an unprivileged streaming OCI-layout-to-v2-bundle build.
// When ParentOCILayoutDir and ParentBundleDir are provided, Build slices only
// the trailing OCI layers (verified by strict diff_ids prefix match), produces
// an independent read-only delta block image, and inherits parent layers and
// Kernel Bundle verbatim so shared layers keep identical SHA256 digests.
func Build(ctx context.Context, req BuildRequest) (*BuildOutput, error) {
	if req.OCILayoutDir == "" {
		return nil, errors.New("oci layout dir is required")
	}
	if req.OutDir == "" {
		return nil, errors.New("output dir is required")
	}
	if (req.ParentOCILayoutDir != "") != (req.ParentBundleDir != "") && !req.SkipKernelExtract {
		return nil, errors.New("parent-oci-layout and parent-bundle must be set together for incremental builds")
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

	var (
		parentImg      *oci.Image
		parentManifest *spec.VMManifest
		parentKernel   *spec.KernelMeta
		isIncremental  = req.ParentBundleDir != ""
	)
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
	if isIncremental {
		absOut, err := filepath.Abs(req.OutDir)
		if err != nil {
			return nil, fmt.Errorf("resolve out dir: %w", err)
		}
		absParent, err := filepath.Abs(req.ParentBundleDir)
		if err != nil {
			return nil, fmt.Errorf("resolve parent bundle dir: %w", err)
		}
		if absOut == absParent {
			return nil, errors.New("out dir must not equal parent-bundle dir")
		}
		pm, pk, err := loadBundle(req.ParentBundleDir)
		if err != nil {
			return nil, fmt.Errorf("load parent bundle: %w", err)
		}
		if pm.Arch != img.Arch {
			return nil, fmt.Errorf("parent bundle arch %q != image arch %q", pm.Arch, img.Arch)
		}
		if pm.StorageMode != spec.StorageModeLayeredOverlay {
			return nil, fmt.Errorf("incremental builds require parent storage_mode %q, got %q", spec.StorageModeLayeredOverlay, pm.StorageMode)
		}
		parentManifest = pm
		parentKernel = pk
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

	// Step 0.5: Prepare offline SELinux pre-labeler before kernel module extraction
	// when /.autorelabel is present on a full rootfs so both /lib/modules/<kver>
	// (modules.img) and rootfs files receive security.selinux xattrs without
	// triggering boot-time /.autorelabel full-disk copy-up.
	var selinuxPre *fsstream.SELinuxPrelabeler
	if !isIncremental && !req.SkipGuestInject {
		selinuxPre, err = fsstream.PrepareSELinuxPrelabel(tree, openers)
		if err != nil {
			return nil, fmt.Errorf("prepare SELinux pre-labeling: %w", err)
		}
		if selinuxPre.Result.Prelabelled {
			selinuxPre.Apply(tree)
		}
	}

	// Step 1: Resolve Kernel Bundle (override > inherit from parent > extract from tree).
	var (
		kernelMeta   *spec.KernelMeta
		kernelRef    spec.KernelRef
		hasKernel    bool
		kernelSrcDir string
	)
	switch {
	case req.KernelBundleDir != "":
		km, metaSHA, err := loadKernelBundle(req.KernelBundleDir)
		if err != nil {
			return nil, fmt.Errorf("load external kernel bundle: %w", err)
		}
		if km.Arch != img.Arch {
			return nil, fmt.Errorf("external kernel arch %q != image arch %q", km.Arch, img.Arch)
		}
		kernelMeta = km
		kernelSrcDir = req.KernelBundleDir
		kernelRef = spec.KernelRef{
			Version:    km.Version,
			Dir:        "kernel/" + km.Version,
			MetaSHA256: metaSHA,
		}
		hasKernel = true
		if err := installKernelBundle(kernelSrcDir, filepath.Join(req.OutDir, "kernel", km.Version)); err != nil {
			return nil, fmt.Errorf("install external kernel bundle: %w", err)
		}

	case isIncremental:
		kernelMeta = parentKernel
		kernelRef = parentManifest.Kernel
		hasKernel = true
		srcKDir := filepath.Join(req.ParentBundleDir, filepath.FromSlash(parentManifest.Kernel.Dir))
		dstKDir := filepath.Join(req.OutDir, filepath.FromSlash(parentManifest.Kernel.Dir))
		if err := installKernelBundle(srcKDir, dstKDir); err != nil {
			return nil, fmt.Errorf("inherit parent kernel bundle: %w", err)
		}

	case !req.SkipKernelExtract:
		tmpKernelDir, err := os.MkdirTemp(tempDir, "dqd-kernel-stage-*")
		if err != nil {
			return nil, fmt.Errorf("create kernel stage dir: %w", err)
		}
		defer os.RemoveAll(tmpKernelDir)

		kRes, err := kernel.ExtractFromTree(ctx, tree, openers, img.Arch, tmpKernelDir, tempDir, req.PreferredFormat)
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
		for _, sp := range kRes.StripPaths {
			tree.StripPath(sp)
		}
		kernelMeta = kRes.Meta
		kernelRef = spec.KernelRef{
			Version:    kRes.Version,
			Dir:        "kernel/" + kRes.Version,
			MetaSHA256: kRes.MetaSHA256,
		}
		hasKernel = true
	}

	// Step 2: Declarative guest configuration injection.
	console := "ttyS0"
	if img.Arch == spec.ArchARM64 {
		console = "ttyAMA0"
	}
	guestSpec := spec.GuestSpec{
		Init:        "/sbin/init",
		Console:     console,
		SSHPort:     22,
		ReadyProbes: []string{"tcp://127.0.0.1:22"},
	}

	var buildWarnings []string
	if isIncremental {
		guestSpec = parentManifest.Guest
		if !req.SkipGuestInject {
			// On delta layers, inherit parent guest config and apply only explicit
			// delta overrides (plus strip container sentinels if re-introduced).
			tree.StripPath("/.dockerenv")
			tree.StripPath("/usr/sbin/policy-rc.d")
			fsstream.StripEmptyResolvConf(tree)
			if req.Hostname != "" {
				if err := tree.PutFile("/etc/hostname", []byte(req.Hostname+"\n"), 0o644); err != nil {
					return nil, err
				}
				hosts := fmt.Sprintf("127.0.0.1 localhost %s\n::1 localhost ip6-localhost ip6-loopback\n", req.Hostname)
				if err := tree.PutFile("/etc/hosts", []byte(hosts), 0o644); err != nil {
					return nil, err
				}
			}
			if req.SSHAuthorizedKey != "" {
				if err := tree.PutDir("/root", 0o700); err != nil {
					return nil, err
				}
				if err := tree.PutDir("/root/.ssh", 0o700); err != nil {
					return nil, err
				}
				if err := tree.PutFile("/root/.ssh/authorized_keys", []byte(strings.TrimSpace(req.SSHAuthorizedKey)+"\n"), 0o600); err != nil {
					return nil, err
				}
			}
		}
	} else if !req.SkipGuestInject {
		injRes, err := fsstream.ApplyGuestDefaults(tree, openers, fsstream.GuestInjectConfig{
			Hostname:         req.Hostname,
			Console:          console,
			SSHAuthorizedKey: req.SSHAuthorizedKey,
		})
		if err != nil {
			return nil, fmt.Errorf("inject guest defaults: %w", err)
		}
		guestSpec.Init = injRes.InitPath
		buildWarnings = append(buildWarnings, injRes.Warnings...)
		// Re-run SELinux pre-labeler on newly injected static config files
		// (/etc/fstab, /etc/hostname, /root/.ssh/authorized_keys, systemd units).
		if selinuxPre != nil && selinuxPre.Result.Prelabelled {
			selinuxPre.Apply(tree)
		}
	}

	// Step 2.5: Resolve storage_mode automatically from kernel-meta.json
	// capabilities and SELinux pre-labeling status (never hardcoding distros).
	storageMode := req.StorageMode
	if storageMode == "" {
		if hasKernel && (!kernelMeta.Capabilities.FS.OverlayFS || (!kernelMeta.Capabilities.FS.EROFS && !kernelMeta.Capabilities.FS.SquashFS)) {
			storageMode = spec.StorageModeSingleExt4
		} else if selinuxPre != nil && selinuxPre.Result.HasAutorelabel && !selinuxPre.Result.Prelabelled {
			storageMode = spec.StorageModeSingleExt4
		} else {
			storageMode = spec.StorageModeLayeredOverlay
		}
	}
	if storageMode == spec.StorageModeSingleExt4 && isIncremental {
		return nil, errors.New("storage_mode single_ext4 cannot be combined with incremental parent-bundle builds")
	}

	// Step 3: Resolve runtime data mounts (inherited + auto-detected empty + explicit).
	// In single_ext4 mode, "/" is already a real writable ext4 filesystem so
	// empty container runtime directories do not need separate bind-mounts.
	var dataMounts []spec.DataMount
	if isIncremental {
		for _, dm := range parentManifest.DataMounts {
			if dm.Mode == spec.DataMountEmpty && subtreeHasFiles(tree, strings.TrimPrefix(dm.Mountpoint, "/")) {
				// Child delta populated files inside a directory that was empty in
				// parent (e.g. K8s seeded /var/lib/containerd); do not shadow them.
				continue
			}
			dataMounts = append(dataMounts, dm)
		}
	}
	if storageMode != spec.StorageModeSingleExt4 && !req.DisableAutoDataMnt && !req.SkipGuestInject {
		dataMounts = mergeDataMounts(dataMounts, detectEmptyRuntimeDataMounts(tree))
	}
	dataMounts = mergeDataMounts(dataMounts, req.DataMounts)

	// Step 4: Stream merged VFS directly into block image.
	var rootFmt spec.DiskFormat
	var diskOpts disk.Options
	var singleExt4SizeMB int64
	if storageMode == spec.StorageModeSingleExt4 {
		switch req.PreferredFormat {
		case spec.FormatExt4, spec.FormatQCOW2:
			rootFmt = req.PreferredFormat
		case "":
			if disk.HasTool(spec.FormatQCOW2) {
				rootFmt = spec.FormatQCOW2
			} else if disk.HasTool(spec.FormatExt4) {
				rootFmt = spec.FormatExt4
			} else {
				return nil, errors.New("single_ext4 requires mke2fs + dqd-tar2ext4 (and optional qemu-img for qcow2)")
			}
		default:
			return nil, fmt.Errorf("storage_mode single_ext4 requires format ext4 or qcow2, got %q", req.PreferredFormat)
		}
		fileBytes, nodeCount := tree.EstimateStats()
		minMB := (fileBytes*14/10)/(1024*1024) + 64
		if minMB < 64 {
			minMB = 64
		}
		targetMB := req.RWDiskSizeMB
		if targetMB <= 0 {
			targetMB = 10240
		}
		singleExt4SizeMB = targetMB
		if minMB > singleExt4SizeMB {
			singleExt4SizeMB = minMB
		}
		inodes := nodeCount*2 + 16384
		if inodes < 65536 {
			inodes = 65536
		}
		diskOpts.Ext4SizeMB = singleExt4SizeMB
		diskOpts.Ext4Inodes = inodes
		diskOpts.Ext4Label = "dqd-root"
		if hasKernel {
			diskOpts.Ext4DisableFeatures = kernelMeta.Capabilities.FS.Ext4DisableFeatures
		}
	} else if hasKernel {
		rootFmt, err = kernel.SelectRootfsFormat(kernelMeta.Capabilities.FS, req.PreferredFormat)
		if err != nil {
			return nil, fmt.Errorf("select rootfs format: %w", err)
		}
		diskOpts.EROFSProfile = kernelMeta.Capabilities.FS.EROFSProfile
		diskOpts.SquashFSComp = kernel.PickSquashFSComp(kernelMeta.Capabilities.FS.SquashFSComp)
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

	// Copy inherited parent layers verbatim into OutDir/layers/ before writing new layer.
	var allLayers []spec.RootfsLayer
	if isIncremental {
		for _, pl := range parentManifest.RootfsLayers {
			src := filepath.Join(req.ParentBundleDir, filepath.FromSlash(pl.Path))
			dst := filepath.Join(req.OutDir, filepath.FromSlash(pl.Path))
			if err := copyFileVerbatim(src, dst); err != nil {
				return nil, fmt.Errorf("copy parent layer %s: %w", pl.ID, err)
			}
			allLayers = append(allLayers, pl)
		}
	}

	layerIdx := len(allLayers)
	layerID := req.LayerID
	if layerID == "" {
		if layerIdx == 0 {
			layerID = "00-base"
		} else {
			layerID = fmt.Sprintf("%02d-delta", layerIdx)
		}
	}
	diskOpts.UUIDSeed = "dqd-rootfs:" + layerID

	tmpLayerPath := filepath.Join(layersDir, fmt.Sprintf(".tmp-layer-%02d.%s", layerIdx, ext))
	emitRoot := rootFmt != spec.FormatSquashFS
	diskRes, err := disk.BuildFromTarStream(ctx, rootFmt, diskOpts, tmpLayerPath, func(w io.Writer) error {
		return tree.WriteTarWithOptions(openers, tempDir, fsstream.WriteTarOptions{
			EmitRootEntry: emitRoot,
		}, w)
	})
	if err != nil {
		return nil, fmt.Errorf("build rootfs layer image: %w", err)
	}

	shaHex := strings.TrimPrefix(diskRes.SHA256, "sha256:")
	layerFilename := fmt.Sprintf("%02d-%s.%s", layerIdx, shaHex[:12], ext)
	finalLayerPath := filepath.Join(layersDir, layerFilename)
	if err := os.Rename(tmpLayerPath, finalLayerPath); err != nil {
		return nil, fmt.Errorf("rename layer image: %w", err)
	}

	out := &BuildOutput{
		LayerPath:   finalLayerPath,
		LayerFormat: diskRes.Format,
		LayerSHA256: diskRes.SHA256,
		LayerBytes:  diskRes.SizeBytes,
		Warnings:    buildWarnings,
	}

	// Skip vm-manifest.json assembly when building kernel-less synthetic fixtures.
	if !hasKernel {
		return out, nil
	}

	layerSerial := spec.LayerSerial(layerIdx)
	if storageMode == spec.StorageModeSingleExt4 {
		layerSerial = ""
	}
	allLayers = append(allLayers, spec.RootfsLayer{
		ID:        layerID,
		Serial:    layerSerial,
		Path:      "layers/" + layerFilename,
		Format:    diskRes.Format,
		SizeBytes: diskRes.SizeBytes,
		SHA256:    diskRes.SHA256,
	})

	rwDisk := spec.RWDisk{
		Serial:              spec.RWDiskSerial,
		SizeMB:              10240,
		Format:              spec.FormatQCOW2,
		Ext4DisableFeatures: kernelMeta.Capabilities.FS.Ext4DisableFeatures,
	}
	if isIncremental {
		rwDisk = parentManifest.RWDisk
		// Always refresh ext4 disable features from the active kernel bundle
		// (important when swapping to an older kernel via --kernel-bundle).
		rwDisk.Ext4DisableFeatures = kernelMeta.Capabilities.FS.Ext4DisableFeatures
	}
	if req.RWDiskSizeMB > 0 {
		rwDisk.SizeMB = req.RWDiskSizeMB
	}
	if storageMode == spec.StorageModeSingleExt4 && singleExt4SizeMB > 0 {
		rwDisk.SizeMB = singleExt4SizeMB
	}
	if req.RWDiskFormat != "" {
		rwDisk.Format = req.RWDiskFormat
	}

	if selinuxPre != nil && selinuxPre.Result.Prelabelled && storageMode == spec.StorageModeLayeredOverlay {
		if rootNode := tree.Nodes[""]; rootNode != nil && rootNode.Xattrs != nil {
			if rootCtx := strings.TrimRight(rootNode.Xattrs["security.selinux"], "\x00"); rootCtx != "" {
				kernelRef.CmdlineExtra = append(kernelRef.CmdlineExtra, "dqd.root_selinux="+rootCtx)
			}
		}
	}

	manifest := &spec.VMManifest{
		SchemaVersion: spec.CurrentSchemaVersion,
		Arch:          img.Arch,
		StorageMode:   storageMode,
		Kernel:        kernelRef,
		RootfsLayers:  allLayers,
		RWDisk:        rwDisk,
		DataMounts:    dataMounts,
		Guest:         guestSpec,
		Provenance: spec.Provenance{
			SourceImageDigest: img.ManifestDigest,
			ParentDiffIDs:     parentDiffIDs,
			InjectedPaths:     tree.InjectedPaths,
			StrippedPaths:     tree.StrippedPaths,
		},
	}

	if err := spec.ValidateCompatibility(manifest, kernelMeta); err != nil {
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
	out.KernelMeta = kernelMeta
	return out, nil
}

// detectEmptyRuntimeDataMounts detects container runtime directories that need
// non-overlay real ext4 mountpoints when they are empty (never shadowing
// pre-populated seeded directories such as K8s pre-pulled containerd images).
func detectEmptyRuntimeDataMounts(tree *fsstream.Tree) []spec.DataMount {
	candidates := []struct {
		id         string
		mountpoint string
		markers    []string
	}{
		{
			id:         "docker",
			mountpoint: "/var/lib/docker",
			markers:    []string{"usr/bin/dockerd", "usr/local/bin/dockerd", "var/lib/docker"},
		},
		{
			id:         "containerd",
			mountpoint: "/var/lib/containerd",
			markers:    []string{"usr/bin/containerd", "usr/local/bin/containerd", "var/lib/containerd"},
		},
		{
			id:         "containers",
			mountpoint: "/var/lib/containers",
			markers:    []string{"usr/bin/podman", "usr/local/bin/podman", "var/lib/containers"},
		},
	}

	var out []spec.DataMount
	for _, c := range candidates {
		present := false
		for _, m := range c.markers {
			if _, ok := tree.Nodes[m]; ok {
				present = true
				break
			}
		}
		if !present {
			continue
		}
		relMP := strings.TrimPrefix(c.mountpoint, "/")
		if subtreeHasFiles(tree, relMP) {
			// Non-empty data directory (e.g. seeded K8s containerd) must NOT be shadowed by an empty mount.
			continue
		}
		out = append(out, spec.DataMount{
			ID:         c.id,
			Mountpoint: c.mountpoint,
			Mode:       spec.DataMountEmpty,
		})
	}
	return out
}

func subtreeHasFiles(tree *fsstream.Tree, relDir string) bool {
	prefix := relDir + "/"
	for p, n := range tree.Nodes {
		if strings.HasPrefix(p, prefix) && n.Typeflag != tar.TypeDir {
			return true
		}
	}
	return false
}

func mergeDataMounts(base, extra []spec.DataMount) []spec.DataMount {
	if len(extra) == 0 {
		return base
	}
	out := append([]spec.DataMount(nil), base...)
	for _, dm := range extra {
		replaced := false
		filtered := out[:0]
		for _, cur := range out {
			if cur.Mountpoint == dm.Mountpoint || cur.ID == dm.ID {
				if !replaced {
					filtered = append(filtered, dm)
					replaced = true
				}
				continue
			}
			filtered = append(filtered, cur)
		}
		out = filtered
		if !replaced {
			out = append(out, dm)
		}
	}
	return out
}

func loadBundle(bundleDir string) (*spec.VMManifest, *spec.KernelMeta, error) {
	mBytes, err := os.ReadFile(filepath.Join(bundleDir, "vm-manifest.json"))
	if err != nil {
		return nil, nil, fmt.Errorf("read parent vm-manifest.json: %w", err)
	}
	m, err := spec.ParseManifest(mBytes)
	if err != nil {
		return nil, nil, err
	}
	kDir := filepath.Join(bundleDir, filepath.FromSlash(m.Kernel.Dir))
	k, _, err := loadKernelBundle(kDir)
	if err != nil {
		return nil, nil, err
	}
	if err := spec.ValidateCompatibility(m, k); err != nil {
		return nil, nil, err
	}
	return m, k, nil
}

func loadKernelBundle(kDir string) (*spec.KernelMeta, string, error) {
	metaPath := filepath.Join(kDir, "kernel-meta.json")
	metaBytes, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, "", fmt.Errorf("read kernel-meta.json: %w", err)
	}
	k, err := spec.ParseKernelMeta(metaBytes)
	if err != nil {
		return nil, "", err
	}
	_, metaSHA, err := disk.FileDigest(metaPath)
	if err != nil {
		return nil, "", err
	}
	return k, metaSHA, nil
}

func installKernelBundle(srcDir, dstDir string) error {
	absSrc, err := filepath.Abs(srcDir)
	if err != nil {
		return err
	}
	absDst, err := filepath.Abs(dstDir)
	if err != nil {
		return err
	}
	if absSrc == absDst {
		return nil
	}
	_ = os.RemoveAll(dstDir)
	return copyDirVerbatim(srcDir, dstDir)
}

func copyDirVerbatim(src, dst string) error {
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
			if err := copyDirVerbatim(s, d); err != nil {
				return err
			}
			continue
		}
		if err := copyFileVerbatim(s, d); err != nil {
			return err
		}
	}
	return nil
}

func copyFileVerbatim(src, dst string) error {
	absSrc, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	absDst, err := filepath.Abs(dst)
	if err != nil {
		return err
	}
	if absSrc == absDst {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	_ = os.Remove(dst)
	// Try fast zero-copy hardlink first (same filesystem); fall back to streaming copy.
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
	if err := copyDirVerbatim(src, dst); err != nil {
		return err
	}
	return os.RemoveAll(src)
}
