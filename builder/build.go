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
	SharedDataBundleDir string // optional v2 bundle dir whose seeded DataMounts are reused verbatim
	KernelBundleDir     string // optional standalone Kernel Bundle override (decouples OS Base from Kernel)
	Arch                spec.Arch
	OutDir              string
	TempDir             string
	LayerID             string
	StorageMode         spec.StorageMode // optional override ("layered_overlay" or "single_ext4"; default auto)
	PreferredFormat     spec.DiskFormat
	RWDiskSizeMB        int64
	RWDiskFormat        spec.DiskFormat
	SeededDataSizeMB    int64             // optional minimum virtual size (MiB) for newly built seeded ext4 disks
	Hostname            string
	SSHAuthorizedKey    string
	DataMounts          []spec.DataMount
	SeededDataSources   map[string]string // optional mountpoint -> host base image path for explicit shared seeded mounts
	DisableAutoDataMnt  bool
	SkipGuestInject     bool
	SkipKernelExtract   bool
	CrossLayerWhiteouts bool
	EnableAgent         bool
	AgentBinaryPath     string   // optional explicit path; defaults to /dqd/agent/dqd-agent.<arch>
	AgentReadyProbes    []string // optional ready probes; defaults to ["tcp://127.0.0.1:22"]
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
	readyProbes := req.AgentReadyProbes
	if len(readyProbes) == 0 {
		readyProbes = []string{"tcp://127.0.0.1:22"}
	}
	guestSpec := spec.GuestSpec{
		Init:        "/sbin/init",
		Console:     console,
		SSHPort:     22,
		ReadyProbes: readyProbes,
	}

	var agentBytes []byte
	if req.EnableAgent {
		agentPath := req.AgentBinaryPath
		if agentPath == "" {
			agentPath = filepath.Join("/dqd/agent", fmt.Sprintf("dqd-agent.%s", img.Arch))
		}
		var rerr error
		agentBytes, rerr = os.ReadFile(agentPath)
		if rerr != nil {
			return nil, fmt.Errorf("read dqd-agent binary %s: %w", agentPath, rerr)
		}
		guestSpec.Agent = &spec.GuestAgentSpec{
			Enabled:   true,
			Transport: spec.AgentTransportVirtioSerial,
			PortName:  spec.DefaultAgentPortName,
			TCPPort:   spec.DefaultAgentTCPPort,
		}
	}

	var buildWarnings []string
	if isIncremental {
		guestSpec = parentManifest.Guest
		if len(req.AgentReadyProbes) > 0 {
			guestSpec.ReadyProbes = req.AgentReadyProbes
		}
		if req.EnableAgent {
			guestSpec.Agent = &spec.GuestAgentSpec{
				Enabled:   true,
				Transport: spec.AgentTransportVirtioSerial,
				PortName:  spec.DefaultAgentPortName,
				TCPPort:   spec.DefaultAgentTCPPort,
			}
		}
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
				hosts := fmt.Sprintf("127.0.0.1 localhost\n127.0.1.1 %s\n::1 localhost ip6-localhost ip6-loopback\n", req.Hostname)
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
			if len(agentBytes) > 0 {
				initKind, _ := fsstream.DetectGuestInit(tree)
				if initKind == fsstream.InitGeneric {
					initKind = fsstream.InitSystemd
				}
				if err := fsstream.InjectGuestAgent(tree, initKind, agentBytes, spec.DefaultAgentPortName, guestSpec.ReadyProbes); err != nil {
					return nil, fmt.Errorf("inject dqd-agent on delta layer: %w", err)
				}
			}
		}
	} else if !req.SkipGuestInject {
		injRes, err := fsstream.ApplyGuestDefaults(tree, openers, fsstream.GuestInjectConfig{
			Hostname:         req.Hostname,
			Console:          console,
			SSHAuthorizedKey: req.SSHAuthorizedKey,
			AgentBinary:      agentBytes,
			AgentPortName:    spec.DefaultAgentPortName,
			AgentReadyProbes: guestSpec.ReadyProbes,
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

	// Step 3: Resolve and materialize runtime data mounts (inherited + shared +
	// auto-detected empty/seeded + explicit). Seeded directories are streamed into
	// independent read-only ext4/qcow2 base disks and stripped from the rootfs VFS
	// before Step 4 builds the rootfs block image.
	var dataMounts []spec.DataMount
	parentSeededByMP := make(map[string]spec.DataMount)
	promotedSeededByMP := make(map[string]bool)
	canBuildSeeded := disk.HasTool(spec.FormatQCOW2) || disk.HasTool(spec.FormatExt4)
	if isIncremental {
		for _, dm := range parentManifest.DataMounts {
			relMP := strings.TrimPrefix(dm.Mountpoint, "/")
			if dm.Mode == spec.DataMountSeeded {
				parentSeededByMP[dm.Mountpoint] = dm
				dataMounts = append(dataMounts, dm)
				continue
			}
			if dm.Mode == spec.DataMountEmpty && subtreeHasFiles(tree, relMP) {
				// Child delta populated files inside a directory that was empty in
				// parent (e.g. K8s pre-pulled containerd images or systemd-started
				// /var/lib/buildkit). Promote in-place to a seeded data disk when
				// userspace ext4 tooling is available so both built-in and custom
				// V2_DATA_MOUNTS are preserved; otherwise drop the empty mount so
				// pre-populated files are not shadowed at runtime.
				if canBuildSeeded {
					dm.Mode = spec.DataMountSeeded
					promotedSeededByMP[dm.Mountpoint] = true
					dataMounts = append(dataMounts, dm)
				}
				continue
			}
			dataMounts = append(dataMounts, dm)
		}
	}

	// Track verbatim external base image sources (from --shared-data-bundle or
	// explicit --data-mount id:mp:seeded=<path>) keyed by mountpoint.
	seededSrcByMP := make(map[string]seededSourceSpec)
	if req.SharedDataBundleDir != "" {
		absOut, err := filepath.Abs(req.OutDir)
		if err != nil {
			return nil, fmt.Errorf("resolve out dir: %w", err)
		}
		absShared, err := filepath.Abs(req.SharedDataBundleDir)
		if err != nil {
			return nil, fmt.Errorf("resolve shared-data-bundle dir: %w", err)
		}
		if absOut == absShared {
			return nil, errors.New("out dir must not equal shared-data-bundle dir")
		}
		sharedManifest, _, err := loadBundle(req.SharedDataBundleDir)
		if err != nil {
			return nil, fmt.Errorf("load shared-data-bundle: %w", err)
		}
		var sharedMounts []spec.DataMount
		for _, dm := range sharedManifest.DataMounts {
			if dm.Mode != spec.DataMountSeeded {
				continue
			}
			sharedMounts = append(sharedMounts, dm)
			seededSrcByMP[dm.Mountpoint] = seededSourceSpec{
				hostPath:   filepath.Join(req.SharedDataBundleDir, filepath.FromSlash(dm.BaseImage)),
				format:     dm.BaseFormat,
				wantSHA256: dm.BaseSHA256,
			}
		}
		dataMounts = mergeDataMounts(dataMounts, sharedMounts)
	}

	if storageMode != spec.StorageModeSingleExt4 && !req.DisableAutoDataMnt && !req.SkipGuestInject {
		// Auto-detect empty and non-empty (seeded) container runtime directories,
		// skipping any mountpoint already declared by inherited seeded parent mounts,
		// shared-data-bundle, or explicit flags (never downgrade seeded -> empty).
		explicitMPs := make(map[string]bool)
		for mp := range parentSeededByMP {
			explicitMPs[mp] = true
		}
		for mp := range promotedSeededByMP {
			explicitMPs[mp] = true
		}
		for mp := range seededSrcByMP {
			explicitMPs[mp] = true
		}
		for _, dm := range req.DataMounts {
			explicitMPs[dm.Mountpoint] = true
		}
		detected := detectRuntimeDataMounts(tree, explicitMPs)
		dataMounts = mergeDataMounts(dataMounts, detected)
	}
	dataMounts = mergeDataMounts(dataMounts, req.DataMounts)
	for mp, hostPath := range req.SeededDataSources {
		fmtHint := spec.FormatExt4
		if strings.HasSuffix(strings.ToLower(hostPath), ".qcow2") {
			fmtHint = spec.FormatQCOW2
		}
		seededSrcByMP[mp] = seededSourceSpec{
			hostPath: hostPath,
			format:   fmtHint,
		}
	}

	var ext4DisableForData []string
	if hasKernel {
		ext4DisableForData = kernelMeta.Capabilities.FS.Ext4DisableFeatures
	}
	dataMounts, err = materializeSeededDataMounts(ctx, seededMaterializeArgs{
		img:              img,
		tree:             tree,
		openers:          openers,
		isIncremental:    isIncremental,
		parentBundleDir:  req.ParentBundleDir,
		parentSeededByMP: parentSeededByMP,
		seededSrcByMP:    seededSrcByMP,
		outDir:           req.OutDir,
		tempDir:          tempDir,
		seededSizeMB:     req.SeededDataSizeMB,
		ext4DisableFeats: ext4DisableForData,
		dataMounts:       dataMounts,
	})
	if err != nil {
		return nil, err
	}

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

// detectRuntimeDataMounts detects container runtime directories that need
// non-overlay real ext4 mountpoints. Empty directories become empty mounts;
// pre-populated directories (e.g. K8s /var/lib/containerd and
// /var/lib/containerd-fuse-overlayfs) become seeded mounts when userspace ext4
// tooling is available (and are never shadowed by an empty mount otherwise).
func detectRuntimeDataMounts(tree *fsstream.Tree, skipMPs map[string]bool) []spec.DataMount {
	candidates := []struct {
		id         string
		mountpoint string
		markers    []string
		seededOnly bool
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
			id:         "containerd-fuse-overlayfs",
			mountpoint: "/var/lib/containerd-fuse-overlayfs",
			markers:    []string{"var/lib/containerd-fuse-overlayfs"},
			seededOnly: true,
		},
		{
			id:         "containers",
			mountpoint: "/var/lib/containers",
			markers:    []string{"usr/bin/podman", "usr/local/bin/podman", "var/lib/containers"},
		},
		{
			id:         "buildkit",
			mountpoint: "/var/lib/buildkit",
			markers:    []string{"usr/bin/buildkitd", "usr/local/bin/buildkitd", "var/lib/buildkit"},
		},
	}

	canBuildSeeded := disk.HasTool(spec.FormatQCOW2) || disk.HasTool(spec.FormatExt4)
	var out []spec.DataMount
	for _, c := range candidates {
		if skipMPs[c.mountpoint] {
			continue
		}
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
			if canBuildSeeded {
				out = append(out, spec.DataMount{
					ID:         c.id,
					Mountpoint: c.mountpoint,
					Mode:       spec.DataMountSeeded,
				})
			}
			continue
		}
		if c.seededOnly {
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

type seededSourceSpec struct {
	hostPath   string
	format     spec.DiskFormat
	wantSHA256 string
}

type seededMaterializeArgs struct {
	img              *oci.Image
	tree             *fsstream.Tree
	openers          []fsstream.LayerOpener
	isIncremental    bool
	parentBundleDir  string
	parentSeededByMP map[string]spec.DataMount
	seededSrcByMP    map[string]seededSourceSpec
	outDir           string
	tempDir          string
	seededSizeMB     int64
	ext4DisableFeats []string
	dataMounts       []spec.DataMount
}

func materializeSeededDataMounts(ctx context.Context, args seededMaterializeArgs) ([]spec.DataMount, error) {
	hasSeeded := false
	for _, dm := range args.dataMounts {
		if dm.Mode == spec.DataMountSeeded {
			hasSeeded = true
			break
		}
	}
	if !hasSeeded {
		return args.dataMounts, nil
	}

	dataDir := filepath.Join(args.outDir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir data dir: %w", err)
	}

	// Lazily merged full image tree only needed if an incremental child updates
	// a directory that was already seeded in its parent.
	var (
		fullTree    *fsstream.Tree
		fullOpeners []fsstream.LayerOpener
	)
	getFullTree := func() (*fsstream.Tree, []fsstream.LayerOpener, error) {
		if fullTree != nil {
			return fullTree, fullOpeners, nil
		}
		fullOpeners = make([]fsstream.LayerOpener, len(args.img.Layers))
		for i, ld := range args.img.Layers {
			desc := ld
			fullOpeners[i] = func() (io.ReadCloser, error) {
				return args.img.OpenLayerTar(desc)
			}
		}
		ft, err := fsstream.MergeLayers(fullOpeners, fsstream.MergeOptions{})
		if err != nil {
			return nil, nil, fmt.Errorf("merge full layers for seeded data update: %w", err)
		}
		fullTree = ft
		return fullTree, fullOpeners, nil
	}

	out := make([]spec.DataMount, len(args.dataMounts))
	copy(out, args.dataMounts)

	seededIdx := 0
	for i := range out {
		if out[i].Mode != spec.DataMountSeeded {
			continue
		}
		dm := &out[i]
		relMP := strings.TrimPrefix(dm.Mountpoint, "/")
		serial := spec.DataSerial(seededIdx)
		seededIdx++

		// Case 1: Explicit external or --shared-data-bundle base image reused verbatim.
		if src, ok := args.seededSrcByMP[dm.Mountpoint]; ok {
			_, sha, err := disk.FileDigest(src.hostPath)
			if err != nil {
				return nil, fmt.Errorf("hash shared seeded data %s (%s): %w", dm.ID, src.hostPath, err)
			}
			if src.wantSHA256 != "" && sha != src.wantSHA256 {
				return nil, fmt.Errorf("shared seeded data %s sha256 mismatch: got %s want %s", dm.ID, sha, src.wantSHA256)
			}
			ext := string(src.format)
			if ext == "" {
				ext = string(spec.FormatQCOW2)
				src.format = spec.FormatQCOW2
			}
			shaHex := strings.TrimPrefix(sha, "sha256:")
			filename := fmt.Sprintf("data-%s-%s.base.%s", dm.ID, shaHex[:12], ext)
			dstPath := filepath.Join(dataDir, filename)
			if err := copyFileVerbatim(src.hostPath, dstPath); err != nil {
				return nil, fmt.Errorf("copy shared seeded data %s: %w", dm.ID, err)
			}
			stripSeededSubtreeKeepMountpoint(args.tree, dm.Mountpoint)
			dm.Serial = serial
			dm.BaseImage = "data/" + filename
			dm.BaseFormat = src.format
			dm.BaseSHA256 = sha
			continue
		}

		// Case 2: Inherited verbatim from parent bundle when child delta didn't touch mountpoint.
		parentDM, inheritedFromParent := args.parentSeededByMP[dm.Mountpoint]
		if args.isIncremental && inheritedFromParent && !subtreeHasFiles(args.tree, relMP) {
			srcPath := filepath.Join(args.parentBundleDir, filepath.FromSlash(parentDM.BaseImage))
			dstPath := filepath.Join(args.outDir, filepath.FromSlash(parentDM.BaseImage))
			if err := copyFileVerbatim(srcPath, dstPath); err != nil {
				return nil, fmt.Errorf("copy inherited seeded data %s: %w", dm.ID, err)
			}
			dm.Serial = serial
			dm.BaseImage = parentDM.BaseImage
			dm.BaseFormat = parentDM.BaseFormat
			dm.BaseSHA256 = parentDM.BaseSHA256
			continue
		}

		// Case 3: Stream subtree into a fresh deterministic ext4/qcow2 base data disk.
		var dataFmt spec.DiskFormat
		switch {
		case disk.HasTool(spec.FormatQCOW2):
			dataFmt = spec.FormatQCOW2
		case disk.HasTool(spec.FormatExt4):
			dataFmt = spec.FormatExt4
		default:
			return nil, fmt.Errorf("seeded data mount %s (%s) requires mke2fs + dqd-tar2ext4 (and optional qemu-img)", dm.ID, dm.Mountpoint)
		}

		srcTree := args.tree
		srcOpeners := args.openers
		if args.isIncremental && inheritedFromParent {
			var err error
			srcTree, srcOpeners, err = getFullTree()
			if err != nil {
				return nil, err
			}
		}

		fileBytes, nodeCount := srcTree.EstimateSubtreeStats(relMP)
		estBytes := fileBytes + nodeCount*4096
		minMB := (estBytes*15/10)/(1024*1024) + 64
		if minMB < 64 {
			minMB = 64
		}
		targetMB := args.seededSizeMB
		if targetMB <= 0 {
			targetMB = (estBytes*15/10)/(1024*1024) + 2048
			if targetMB < 4096 {
				targetMB = 4096
			}
		}
		sizeMB := targetMB
		if minMB > sizeMB {
			sizeMB = minMB
		}
		inodes := nodeCount*2 + 65536
		if inodes < 262144 {
			inodes = 262144
		}
		if targetMB > 0 && targetMB < 512 && nodeCount < 4096 {
			// Keep small explicit-size disks (e.g. unit test fixtures) proportional so inode
			// tables do not consume the entire virtual disk.
			inodes = nodeCount*2 + 8192
		}

		ext := string(dataFmt)
		tmpDataPath := filepath.Join(dataDir, fmt.Sprintf(".tmp-data-%02d-%s.%s", seededIdx-1, dm.ID, ext))
		dataOpts := disk.Options{
			UUIDSeed:            "dqd-data:" + dm.ID,
			Ext4SizeMB:          sizeMB,
			Ext4Inodes:          inodes,
			Ext4Label:           truncateExt4Label("dqd-" + dm.ID),
			Ext4DisableFeatures: args.ext4DisableFeats,
		}
		res, err := disk.BuildFromTarStream(ctx, dataFmt, dataOpts, tmpDataPath, func(w io.Writer) error {
			return srcTree.WriteSubtreeTarWithOptions(srcOpeners, args.tempDir, relMP, fsstream.WriteTarOptions{
				EmitRootEntry: true,
			}, w)
		})
		if err != nil {
			return nil, fmt.Errorf("build seeded data disk %s (%s): %w", dm.ID, dm.Mountpoint, err)
		}

		shaHex := strings.TrimPrefix(res.SHA256, "sha256:")
		filename := fmt.Sprintf("data-%s-%s.base.%s", dm.ID, shaHex[:12], ext)
		finalPath := filepath.Join(dataDir, filename)
		if err := os.Rename(tmpDataPath, finalPath); err != nil {
			_ = os.Remove(tmpDataPath)
			return nil, fmt.Errorf("rename seeded data disk %s: %w", dm.ID, err)
		}

		stripSeededSubtreeKeepMountpoint(args.tree, dm.Mountpoint)
		dm.Serial = serial
		dm.BaseImage = "data/" + filename
		dm.BaseFormat = res.Format
		dm.BaseSHA256 = res.SHA256
	}
	return out, nil
}

func stripSeededSubtreeKeepMountpoint(tree *fsstream.Tree, mountpoint string) {
	relMP := strings.TrimPrefix(mountpoint, "/")
	mode := int64(0o755)
	var savedXattrs map[string]string
	if n, ok := tree.Nodes[relMP]; ok {
		if n.Mode != 0 {
			mode = n.Mode
		}
		if len(n.Xattrs) > 0 {
			savedXattrs = make(map[string]string, len(n.Xattrs))
			for k, v := range n.Xattrs {
				savedXattrs[k] = v
			}
		}
	}
	tree.StripPath(mountpoint)
	_ = tree.PutDir(mountpoint, mode)
	if len(savedXattrs) > 0 {
		if n, ok := tree.Nodes[relMP]; ok {
			n.Xattrs = savedXattrs
		}
	}
}

func truncateExt4Label(s string) string {
	if len(s) <= 16 {
		return s
	}
	return s[:16]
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
