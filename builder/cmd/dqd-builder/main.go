package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ctrsploit/dqd/builder"
	"github.com/ctrsploit/dqd/builder/internal/disk"
	"github.com/ctrsploit/dqd/builder/internal/exporter"
	"github.com/ctrsploit/dqd/builder/internal/fsstream"
	"github.com/ctrsploit/dqd/builder/internal/kernel"
	"github.com/ctrsploit/dqd/builder/internal/oci"
	"github.com/ctrsploit/dqd/builder/internal/profile"
	"github.com/ctrsploit/dqd/builder/spec"
	"io"
)

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	var err error
	switch os.Args[1] {
	case "build":
		err = runBuild(os.Args[2:])
	case "prebuild":
		err = runPrebuild(os.Args[2:])
	case "kernel-bundle":
		err = runKernelBundle(os.Args[2:])
	case "pack-kernel":
		err = runPackKernel(os.Args[2:])
	case "pack":
		err = runPack(os.Args[2:])
	case "export-disk":
		err = runExportDisk(os.Args[2:])
	case "pull":
		err = runPull(os.Args[2:])
	case "push":
		err = runPush(os.Args[2:])
	case "pack-initramfs":
		err = runPackInitramfs(os.Args[2:])
	case "validate":
		err = runValidate(os.Args[2:])
	case "-h", "--help", "help":
		usage()
		return
	default:
		fmt.Fprintf(os.Stderr, "dqd-builder: unknown subcommand %q\n", os.Args[1])
		usage()
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "dqd-builder: %v\n", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `Usage: dqd-builder <command> [flags]

Commands:
  build            Build a base or incremental logical layer v2 bundle from an OCI Image Layout
  prebuild         Render a declarative pre-build Dockerfile (FR-4.2) for preparing a v2-ready base image
  kernel-bundle    Build or import a standalone Kernel Bundle from .deb/.rpm packages, OCI layout, or local kernel
  pack-kernel      Package a standalone Kernel Bundle into a deterministic FROM-scratch OCI Image Layout
  pack             Assemble a deterministic multi-layer OCI Image Layout from runtime + v2 bundle
  export-disk      Export a v2 bundle into a standalone BIOS/UEFI bootable whole-disk qcow2 or raw image
  pull             Pull an image from a registry directly into an OCI Image Layout
  push             Push an OCI Image Layout directly to a registry (with cross-repo blob mount)
  pack-initramfs   Package a static dqd-init binary into micro-initramfs.<arch>.cpio.gz
  validate         Validate a vm-manifest.json or standalone kernel-meta.json (including file SHA256s)
`)
}

func runBuild(args []string) error {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	var (
		ociLayout        string
		parentOCI        string
		parentBundle     string
		sharedDataBundle string
		kernelBundle     string
		outDir           string
		tempDir          string
		archStr          string
		layerID          string
		storageMode      string
		formatStr        string
		hostname         string
		sshPubKey        string
		sshPubFile       string
		rwSizeMB         int64
		seededDataSizeMB int64
		dataMounts       stringSliceFlag
		noAutoData       bool
		skipInject       bool
		skipKernel       bool
		crossLayerW      bool
		enableAgent      bool
		agentBin         string
		readyProbes      stringSliceFlag
	)
	fs.StringVar(&ociLayout, "oci-layout", "", "Path to input OCI Image Layout directory (required)")
	fs.StringVar(&parentOCI, "parent-oci-layout", "", "Optional parent OCI Image Layout for incremental logical layer")
	fs.StringVar(&parentBundle, "parent-bundle", "", "Optional parent v2 bundle dir (vm-manifest.json + layers + kernel)")
	fs.StringVar(&sharedDataBundle, "shared-data-bundle", "", "Optional v2 bundle dir whose seeded data disks are reused verbatim (e.g. K8s master -> worker)")
	fs.StringVar(&kernelBundle, "kernel-bundle", "", "Optional standalone Kernel Bundle directory override")
	fs.StringVar(&outDir, "out", "", "Output bundle directory (required)")
	fs.StringVar(&tempDir, "temp-dir", "", "Temporary spool directory (defaults to TMPDIR)")
	fs.StringVar(&archStr, "arch", "", "Target architecture (amd64 or arm64; defaults to image arch)")
	fs.StringVar(&layerID, "layer-id", "", "Logical layer identifier (default 00-base or NN-delta)")
	fs.StringVar(&storageMode, "storage-mode", "", "Storage mode override: layered_overlay or single_ext4 (default auto from kernel-meta)")
	fs.StringVar(&formatStr, "format", "", "Preferred block format (erofs, squashfs, ext4, or qcow2; default auto)")
	fs.StringVar(&hostname, "hostname", "", "Guest hostname (defaults to dqd-vm on base builds; inherited on delta)")
	fs.StringVar(&sshPubKey, "ssh-pubkey", "", "SSH public key string for /root/.ssh/authorized_keys")
	fs.StringVar(&sshPubFile, "ssh-pubkey-file", "", "Path to SSH public key file for /root/.ssh/authorized_keys")
	fs.Int64Var(&rwSizeMB, "rw-size-mb", 0, "Sparse writable disk size in MiB (default 10240 or inherited)")
	fs.Int64Var(&seededDataSizeMB, "seeded-data-size-mb", 0, "Minimum virtual size in MiB for newly built seeded ext4 data disks (default auto >= 4096)")
	fs.Var(&dataMounts, "data-mount", "Repeatable data mount spec '<id>:<mountpoint>[:empty|:seeded[=<base-image>]]'")
	fs.BoolVar(&noAutoData, "no-auto-data-mounts", false, "Disable automatic detection of empty /var/lib/{docker,containerd,containers} mounts")
	fs.BoolVar(&skipInject, "skip-inject", false, "Skip static guest config injection")
	fs.BoolVar(&skipKernel, "skip-kernel", false, "Skip Kernel Bundle extraction (builds rootfs block image only)")
	fs.BoolVar(&crossLayerW, "cross-layer-whiteouts", false, "Preserve OCI whiteouts as overlayfs 0/0 char devices and opaque xattrs")
	fs.BoolVar(&enableAgent, "enable-agent", false, "Inject optional zero-dependency static dqd-agent (virtio-serial)")
	fs.StringVar(&agentBin, "agent-bin", "", "Optional explicit path to static dqd-agent binary (defaults to /dqd/agent/dqd-agent.<arch>)")
	fs.Var(&readyProbes, "ready-probe", "Repeatable guest readiness probe for dqd-agent (default tcp://127.0.0.1:22)")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if sshPubFile != "" {
		b, err := os.ReadFile(sshPubFile)
		if err != nil {
			return fmt.Errorf("read ssh pubkey file: %w", err)
		}
		sshPubKey = strings.TrimSpace(string(b))
	}

	parsedDataMounts, seededSources, err := parseDataMountFlags(dataMounts)
	if err != nil {
		return err
	}

	out, err := builder.Build(context.Background(), builder.BuildRequest{
		OCILayoutDir:        ociLayout,
		ParentOCILayoutDir:  parentOCI,
		ParentBundleDir:     parentBundle,
		SharedDataBundleDir: sharedDataBundle,
		KernelBundleDir:     kernelBundle,
		Arch:                spec.Arch(archStr),
		OutDir:              outDir,
		TempDir:             tempDir,
		LayerID:             layerID,
		StorageMode:         spec.StorageMode(storageMode),
		PreferredFormat:     spec.DiskFormat(formatStr),
		RWDiskSizeMB:        rwSizeMB,
		SeededDataSizeMB:    seededDataSizeMB,
		Hostname:            hostname,
		SSHAuthorizedKey:    sshPubKey,
		DataMounts:          parsedDataMounts,
		SeededDataSources:   seededSources,
		DisableAutoDataMnt:  noAutoData,
		SkipGuestInject:     skipInject,
		SkipKernelExtract:   skipKernel,
		CrossLayerWhiteouts: crossLayerW,
		EnableAgent:         enableAgent,
		AgentBinaryPath:     agentBin,
		AgentReadyProbes:    readyProbes,
	})
	if err != nil {
		return err
	}

	for _, w := range out.Warnings {
		fmt.Fprintf(os.Stderr, "warn: %s\n", w)
	}
	fmt.Printf("layer=%s format=%s size=%d sha256=%s\n", out.LayerPath, out.LayerFormat, out.LayerBytes, out.LayerSHA256)
	if out.ManifestPath != "" {
		fmt.Printf("manifest=%s kernel=%s layers=%d data_mounts=%d\n",
			out.ManifestPath, out.KernelMeta.Version, len(out.Manifest.RootfsLayers), len(out.Manifest.DataMounts))
	}
	return nil
}

func parseDataMountFlags(items []string) ([]spec.DataMount, map[string]string, error) {
	var out []spec.DataMount
	seededSources := make(map[string]string)
	for _, item := range items {
		id, rest, ok := strings.Cut(item, ":")
		if !ok || id == "" || rest == "" {
			return nil, nil, fmt.Errorf("invalid --data-mount %q (expected <id>:<mountpoint>[:empty|:seeded[=<base-image>]])", item)
		}
		mp := rest
		mode := spec.DataMountEmpty
		if mpPart, modePart, hasMode := strings.Cut(rest, ":"); hasMode {
			mp = mpPart
			switch {
			case modePart == "" || modePart == "empty":
				mode = spec.DataMountEmpty
			case modePart == "seeded":
				mode = spec.DataMountSeeded
			case strings.HasPrefix(modePart, "seeded="):
				mode = spec.DataMountSeeded
				src := strings.TrimPrefix(modePart, "seeded=")
				if src == "" {
					return nil, nil, fmt.Errorf("invalid --data-mount %q: seeded= requires a base image path", item)
				}
				seededSources[mp] = src
			default:
				return nil, nil, fmt.Errorf("invalid --data-mount %q: unknown mode %q (expected empty or seeded)", item, modePart)
			}
		}
		if mp == "" {
			return nil, nil, fmt.Errorf("invalid --data-mount %q: mountpoint is empty", item)
		}
		out = append(out, spec.DataMount{
			ID:         id,
			Mountpoint: mp,
			Mode:       mode,
		})
	}
	if len(seededSources) == 0 {
		seededSources = nil
	}
	return out, seededSources, nil
}

func runPack(args []string) error {
	fs := flag.NewFlagSet("pack", flag.ContinueOnError)
	var (
		runtimeOCI         string
		runtimeArch        string
		bundleDir          string
		outOCI             string
		splitKernelPayload bool
		dockerLoadRefs     stringSliceFlag
	)
	fs.StringVar(&runtimeOCI, "runtime-oci", "", "Path to dqd-runtime-v2 OCI Image Layout (required)")
	fs.StringVar(&runtimeArch, "runtime-arch", "", "Target container runtime architecture (amd64 or arm64; defaults to guest arch if present in runtime-oci, else runtime-oci arch)")
	fs.StringVar(&bundleDir, "bundle", "", "Path to v2 bundle directory (required)")
	fs.StringVar(&outOCI, "out-oci", "", "Output OCI Image Layout directory (required)")
	fs.BoolVar(&splitKernelPayload, "split-kernel-payload", false, "Split kernel-meta.json out of the kernel payload layer so kernel-payload:<kver> matches standalone pack-kernel Layer 0 digest")
	fs.Var(&dockerLoadRefs, "docker-load-ref", "Repeatable RepoTag to emit Docker-load compatible manifest.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	res, err := oci.Pack(oci.PackRequest{
		RuntimeOCIDir:      runtimeOCI,
		RuntimeArch:        spec.Arch(runtimeArch),
		BundleDir:          bundleDir,
		OutOCIDir:          outOCI,
		SplitKernelPayload: splitKernelPayload,
		DockerLoadRefs:     dockerLoadRefs,
	})
	if err != nil {
		return err
	}
	fmt.Printf("packed=%s manifest=%s arch=%s guest_arch=%s layers=%d\n", res.OutOCIDir, res.ManifestDigest, res.Arch, res.GuestArch, len(res.Layers))
	for _, l := range res.Layers {
		fmt.Printf("  %-24s size=%-10d digest=%s\n", l.Role, l.SizeBytes, l.Digest)
	}
	return nil
}

func runPackKernel(args []string) error {
	fs := flag.NewFlagSet("pack-kernel", flag.ContinueOnError)
	var (
		kernelDir      string
		outOCI         string
		includeDebug   bool
		dockerLoadRefs stringSliceFlag
	)
	fs.StringVar(&kernelDir, "kernel-dir", "", "Path to standalone Kernel Bundle directory (required)")
	fs.StringVar(&outOCI, "out-oci", "", "Output OCI Image Layout directory (required)")
	fs.BoolVar(&includeDebug, "include-debug", false, "Include debug/vmlinux and debug/config as a separate OCI layer")
	fs.Var(&dockerLoadRefs, "docker-load-ref", "Repeatable RepoTag to emit Docker-load compatible manifest.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	res, err := oci.PackKernel(oci.PackKernelRequest{
		KernelBundleDir: kernelDir,
		OutOCIDir:       outOCI,
		IncludeDebug:    includeDebug,
		DockerLoadRefs:  dockerLoadRefs,
	})
	if err != nil {
		return err
	}
	fmt.Printf("packed_kernel=%s manifest=%s arch=%s layers=%d\n", res.OutOCIDir, res.ManifestDigest, res.Arch, len(res.Layers))
	for _, l := range res.Layers {
		fmt.Printf("  %-28s size=%-10d digest=%s\n", l.Role, l.SizeBytes, l.Digest)
	}
	return nil
}

func runPull(args []string) error {
	fs := flag.NewFlagSet("pull", flag.ContinueOnError)
	var (
		ref       string
		outOCI    string
		archStr   string
		plainHTTP bool
	)
	fs.StringVar(&ref, "ref", "", "Source image reference e.g. ghcr.io/ctrsploit/dqd:ctr_v2.0.0 (required)")
	fs.StringVar(&outOCI, "out-oci", "", "Output OCI Image Layout directory (required)")
	fs.StringVar(&archStr, "arch", "", "Target architecture (optional)")
	fs.BoolVar(&plainHTTP, "plain-http", false, "Use plain HTTP instead of HTTPS")
	if err := fs.Parse(args); err != nil {
		return err
	}
	res, err := oci.Pull(context.Background(), oci.PullRequest{
		Reference: ref,
		OutOCIDir: outOCI,
		Arch:      spec.Arch(archStr),
		PlainHTTP: plainHTTP,
	})
	if err != nil {
		return err
	}
	fmt.Printf("pulled=%s out=%s manifest=%s arch=%s layers=%d downloaded_bytes=%d\n",
		res.Reference, res.OutOCIDir, res.ManifestDigest, res.Arch, res.Layers, res.Downloaded)
	return nil
}

func runPush(args []string) error {
	fs := flag.NewFlagSet("push", flag.ContinueOnError)
	var (
		ociLayout string
		ref       string
		archStr   string
		mountFrom stringSliceFlag
		plainHTTP bool
	)
	fs.StringVar(&ociLayout, "oci-layout", "", "Path to OCI Image Layout directory to push (required)")
	fs.StringVar(&ref, "ref", "", "Destination image reference e.g. ghcr.io/ns/repo:tag (required)")
	fs.StringVar(&archStr, "arch", "", "Target architecture (optional)")
	fs.Var(&mountFrom, "mount-from", "Repeatable source repo on same registry for cross-repo blob mount")
	fs.BoolVar(&plainHTTP, "plain-http", false, "Use plain HTTP instead of HTTPS")
	if err := fs.Parse(args); err != nil {
		return err
	}

	res, err := oci.Push(context.Background(), oci.PushRequest{
		OCILayoutDir: ociLayout,
		Reference:    ref,
		Arch:         spec.Arch(archStr),
		MountFrom:    mountFrom,
		PlainHTTP:    plainHTTP,
	})
	if err != nil {
		return err
	}
	fmt.Printf("pushed=%s manifest=%s uploaded_bytes=%d\n", res.Reference, res.ManifestDigest, res.TotalUploaded)
	for _, b := range res.Blobs {
		if b.MountedFrom != "" {
			fmt.Printf("  %-8s size=%-10d %s (from %s)\n", b.Action, b.SizeBytes, b.Digest, b.MountedFrom)
		} else {
			fmt.Printf("  %-8s size=%-10d %s\n", b.Action, b.SizeBytes, b.Digest)
		}
	}
	return nil
}

func runPackInitramfs(args []string) error {
	fs := flag.NewFlagSet("pack-initramfs", flag.ContinueOnError)
	var initBin, outPath string
	fs.StringVar(&initBin, "init-bin", "", "Path to static dqd-init binary (required)")
	fs.StringVar(&outPath, "out", "", "Output micro-initramfs.<arch>.cpio.gz path (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if initBin == "" || outPath == "" {
		return fmt.Errorf("--init-bin and --out are required")
	}
	digest, err := builder.PackMicroInitramfs(initBin, outPath)
	if err != nil {
		return err
	}
	fmt.Printf("initramfs=%s sha256=%s\n", outPath, digest)
	return nil
}

func runValidate(args []string) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	var manifestPath, kernelMetaPath string
	var verifyHashes bool
	fs.StringVar(&manifestPath, "manifest", "", "Path to vm-manifest.json")
	fs.StringVar(&kernelMetaPath, "kernel-meta", "", "Path to standalone kernel-meta.json")
	fs.BoolVar(&verifyHashes, "verify-hashes", true, "Verify on-disk artifact SHA256 digests")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if (manifestPath == "") == (kernelMetaPath == "") {
		return fmt.Errorf("specify exactly one of --manifest or --kernel-meta")
	}

	checkFileHash := func(label, p, want string) error {
		_, got, err := disk.FileDigest(p)
		if err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
		if got != want {
			return fmt.Errorf("%s sha256 mismatch: got %s want %s", label, got, want)
		}
		return nil
	}

	verifyKernelArtifacts := func(kernelDir string, k *spec.KernelMeta) error {
		if err := checkFileHash("kernel image", filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.Image)), k.Artifacts.ImageSHA256); err != nil {
			return err
		}
		if k.Artifacts.BootModules != "" {
			if err := checkFileHash("boot_modules", filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.BootModules)), k.Artifacts.BootModulesSHA256); err != nil {
				return err
			}
		}
		if k.Artifacts.ModulesImg != "" {
			if err := checkFileHash("modules_img", filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.ModulesImg)), k.Artifacts.ModulesImgSHA256); err != nil {
				return err
			}
		}
		if k.Debug != nil {
			if k.Debug.Vmlinux != "" {
				if err := checkFileHash("debug.vmlinux", filepath.Join(kernelDir, filepath.FromSlash(k.Debug.Vmlinux)), k.Debug.VmlinuxSHA256); err != nil {
					return err
				}
			}
			if k.Debug.Config != "" {
				if _, err := os.Stat(filepath.Join(kernelDir, filepath.FromSlash(k.Debug.Config))); err != nil {
					return fmt.Errorf("debug.config: %w", err)
				}
			}
		}
		return nil
	}

	if kernelMetaPath != "" {
		metaBytes, err := os.ReadFile(kernelMetaPath)
		if err != nil {
			return fmt.Errorf("read kernel-meta.json: %w", err)
		}
		k, err := spec.ParseKernelMeta(metaBytes)
		if err != nil {
			return err
		}
		kernelDir := filepath.Dir(kernelMetaPath)
		if verifyHashes {
			if err := verifyKernelArtifacts(kernelDir, k); err != nil {
				return err
			}
		}
		hasDebug := k.Debug != nil && k.Debug.Vmlinux != ""
		fmt.Printf("ok: %s (arch=%s kernel=%s debug=%v)\n",
			kernelMetaPath, k.Arch, k.Version, hasDebug)
		return nil
	}

	manifestBytes, err := os.ReadFile(manifestPath)
	if err != nil {
		return fmt.Errorf("read manifest: %w", err)
	}
	m, err := spec.ParseManifest(manifestBytes)
	if err != nil {
		return err
	}

	baseDir := filepath.Dir(manifestPath)
	kernelDir := filepath.Join(baseDir, filepath.FromSlash(m.Kernel.Dir))
	metaPath := filepath.Join(kernelDir, "kernel-meta.json")
	metaBytes, err := os.ReadFile(metaPath)
	if err != nil {
		return fmt.Errorf("read kernel-meta.json: %w", err)
	}
	k, err := spec.ParseKernelMeta(metaBytes)
	if err != nil {
		return err
	}
	if err := spec.ValidateCompatibility(m, k); err != nil {
		return err
	}

	if verifyHashes {
		if err := checkFileHash("kernel-meta.json", metaPath, m.Kernel.MetaSHA256); err != nil {
			return err
		}
		if err := verifyKernelArtifacts(kernelDir, k); err != nil {
			return err
		}
		for _, l := range m.RootfsLayers {
			if err := checkFileHash("layer "+l.ID, filepath.Join(baseDir, filepath.FromSlash(l.Path)), l.SHA256); err != nil {
				return err
			}
		}
		if m.Initramfs != nil {
			if err := checkFileHash("initramfs", filepath.Join(baseDir, filepath.FromSlash(m.Initramfs.Path)), m.Initramfs.SHA256); err != nil {
				return err
			}
		}
	}

	fmt.Printf("ok: %s (arch=%s storage=%s kernel=%s layers=%d data_mounts=%d)\n",
		manifestPath, m.Arch, m.StorageMode, k.Version, len(m.RootfsLayers), len(m.DataMounts))
	return nil
}

func runKernelBundle(args []string) error {
	fs := flag.NewFlagSet("kernel-bundle", flag.ContinueOnError)
	var (
		debPaths     stringSliceFlag
		rpmPaths     stringSliceFlag
		fromDir      string
		fromOCI      string
		kernelImage  string
		modulesDir   string
		vmlinuxPath  string
		configPath   string
		version      string
		archStr      string
		formatStr    string
		outDir       string
		tempDir      string
		includeDebug bool
	)
	fs.Var(&debPaths, "from-deb", "Repeatable .deb/.ddeb kernel package path (image, modules, modules-extra, dbgsym)")
	fs.Var(&rpmPaths, "from-rpm", "Repeatable .rpm kernel package path (kernel-core, kernel-modules, kernel-modules-extra, debuginfo)")
	fs.StringVar(&fromDir, "from-dir", "", "Directory containing .deb/.ddeb or .rpm kernel packages")
	fs.StringVar(&fromOCI, "from-oci", "", "Extract standalone Kernel Bundle from an OCI Image Layout directory")
	fs.StringVar(&kernelImage, "kernel-image", "", "Local compiled kernel image (vmlinuz, bzImage, or arm64 Image)")
	fs.StringVar(&modulesDir, "modules-dir", "", "Optional local /lib/modules/<kver> directory (omit for CONFIG_MODULES=n)")
	fs.StringVar(&vmlinuxPath, "vmlinux", "", "Optional uncompressed vmlinux ELF with debug symbols")
	fs.StringVar(&configPath, "config", "", "Optional kernel .config file")
	fs.StringVar(&version, "version", "", "Optional kernel version string override (e.g. 6.8.0-79-generic)")
	fs.StringVar(&archStr, "arch", string(spec.ArchAMD64), "Target architecture (amd64 or arm64)")
	fs.StringVar(&formatStr, "format", "", "Preferred modules.img format (erofs or squashfs; default auto)")
	fs.StringVar(&outDir, "out", "", "Output Kernel Bundle directory (required)")
	fs.StringVar(&tempDir, "temp-dir", "", "Temporary spool directory (defaults to TMPDIR)")
	fs.BoolVar(&includeDebug, "include-debug", true, "Auto-extract debug vmlinux/config when present in input packages or OCI layout")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if outDir == "" {
		return fmt.Errorf("--out is required")
	}

	if fromDir != "" {
		entries, err := os.ReadDir(fromDir)
		if err != nil {
			return fmt.Errorf("read --from-dir %s: %w", fromDir, err)
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			full := filepath.Join(fromDir, e.Name())
			switch {
			case strings.HasSuffix(e.Name(), ".deb"), strings.HasSuffix(e.Name(), ".ddeb"):
				debPaths = append(debPaths, full)
			case strings.HasSuffix(e.Name(), ".rpm"):
				rpmPaths = append(rpmPaths, full)
			}
		}
	}

	modes := 0
	if len(debPaths) > 0 || len(rpmPaths) > 0 {
		modes++
	}
	if fromOCI != "" {
		modes++
	}
	if kernelImage != "" {
		modes++
	}
	if modes != 1 {
		return fmt.Errorf("specify exactly one input source: (--from-deb/--from-rpm/--from-dir), --from-oci, or --kernel-image")
	}

	arch := spec.Arch(archStr)
	ctx := context.Background()
	var (
		res *kernel.ExtractResult
		err error
	)

	switch {
	case len(debPaths) > 0 || len(rpmPaths) > 0:
		res, err = kernel.ExtractFromPackages(ctx, kernel.PackageExtractRequest{
			DebPaths:        debPaths,
			RPMPaths:        rpmPaths,
			Arch:            arch,
			OutBundleDir:    outDir,
			TempDir:         tempDir,
			PreferredFormat: spec.DiskFormat(formatStr),
			VersionOverride: version,
			VmlinuxPath:     vmlinuxPath,
			ConfigPath:      configPath,
		})
	case fromOCI != "":
		layout, lerr := oci.OpenLayout(fromOCI)
		if lerr != nil {
			return fmt.Errorf("open oci layout: %w", lerr)
		}
		img, ierr := layout.ResolveImage(arch)
		if ierr != nil {
			return fmt.Errorf("resolve oci image: %w", ierr)
		}
		openers := make([]fsstream.LayerOpener, len(img.Layers))
		for i, ld := range img.Layers {
			desc := ld
			openers[i] = func() (io.ReadCloser, error) {
				return img.OpenLayerTar(desc)
			}
		}
		tree, merr := fsstream.MergeLayers(openers, fsstream.MergeOptions{})
		if merr != nil {
			return fmt.Errorf("merge oci layers: %w", merr)
		}
		res, err = kernel.ExtractFromTreeWithOptions(ctx, tree, openers, img.Arch, outDir, tempDir, kernel.ExtractOptions{
			PreferredFormat:      spec.DiskFormat(formatStr),
			VersionOverride:      version,
			VmlinuxPath:          vmlinuxPath,
			ConfigPath:           configPath,
			IncludeDebugFromTree: includeDebug,
		})
	default:
		res, err = kernel.ImportLocal(ctx, kernel.LocalImportRequest{
			KernelImagePath: kernelImage,
			ModulesDir:      modulesDir,
			ConfigPath:      configPath,
			VmlinuxPath:     vmlinuxPath,
			Version:         version,
			Arch:            arch,
			OutBundleDir:    outDir,
			TempDir:         tempDir,
			PreferredFormat: spec.DiskFormat(formatStr),
		})
	}
	if err != nil {
		return err
	}

	debugVmlinux := "none"
	if res.Meta.Debug != nil && res.Meta.Debug.Vmlinux != "" {
		debugVmlinux = res.Meta.Debug.Vmlinux
	}
	fmt.Printf("kernel_dir=%s version=%s arch=%s modules_format=%s debug_vmlinux=%s meta_sha256=%s\n",
		res.BundleDir, res.Version, res.Meta.Arch, res.Meta.Artifacts.ModulesFormat, debugVmlinux, res.MetaSHA256)
	return nil
}

func runPrebuild(args []string) error {
	fs := flag.NewFlagSet("prebuild", flag.ContinueOnError)
	var (
		listOnly    bool
		profRef     string
		baseImage   string
		hostname    string
		sshPassword string
		sshPubKey   string
		sshPubFile  string
		outPath     string
		extraPkgs   stringSliceFlag
	)
	fs.BoolVar(&listOnly, "list", false, "List all built-in declarative pre-build profiles")
	fs.StringVar(&profRef, "profile", "", "Built-in profile name (ubuntu, debian, centos-stream9, fedora, alpine) or JSON file path")
	fs.StringVar(&baseImage, "base-image", "", "Override upstream base image (e.g. ubuntu:24.04, quay.io/centos/centos:stream9)")
	fs.StringVar(&hostname, "hostname", "", "Override guest hostname")
	fs.StringVar(&sshPassword, "ssh-password", "root", "Root SSH password baked into pre-built base image")
	fs.StringVar(&sshPubKey, "ssh-pubkey", "", "Optional SSH public key string")
	fs.StringVar(&sshPubFile, "ssh-pubkey-file", "", "Optional path to SSH public key file")
	fs.Var(&extraPkgs, "extra-pkg", "Repeatable extra distro package to install")
	fs.StringVar(&outPath, "out-dockerfile", "", "Write rendered Dockerfile to path (defaults to stdout)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if listOnly {
		names, err := profile.ListBuiltins()
		if err != nil {
			return err
		}
		for _, name := range names {
			p, perr := profile.Load(name)
			if perr != nil {
				continue
			}
			fmt.Printf("%-16s base=%-30s pm=%-4s %s\n", p.Name, p.BaseImage, p.PackageManager, p.Description)
		}
		return nil
	}

	if sshPubFile != "" {
		b, err := os.ReadFile(sshPubFile)
		if err != nil {
			return fmt.Errorf("read ssh pubkey file: %w", err)
		}
		sshPubKey = strings.TrimSpace(string(b))
	}

	p, err := profile.Load(profRef)
	if err != nil {
		return err
	}
	rendered, err := profile.RenderDockerfile(p, profile.RenderOptions{
		BaseImage:     baseImage,
		Hostname:      hostname,
		SSHPassword:   sshPassword,
		SSHPubKey:     sshPubKey,
		ExtraPackages: extraPkgs,
	})
	if err != nil {
		return err
	}
	if outPath == "" {
		_, err = io.WriteString(os.Stdout, rendered)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", filepath.Dir(outPath), err)
	}
	if err := os.WriteFile(outPath, []byte(rendered), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", outPath, err)
	}
	fmt.Printf("profile=%s base_image=%s dockerfile=%s\n", p.Name, p.BaseImage, outPath)
	return nil
}

func runExportDisk(args []string) error {
	fs := flag.NewFlagSet("export-disk", flag.ContinueOnError)
	var (
		bundleDir     string
		outPath       string
		outFormat     string
		firmwareStr   string
		initramfsPath string
		rwSizeMB      int64
		extraCmdline  string
		grubTimeout   int
		compress      bool
		tempDir       string
	)
	fs.StringVar(&bundleDir, "bundle", "", "Path to v2 bundle directory (vm-manifest.json + kernel/ + layers/) (required)")
	fs.StringVar(&outPath, "out", "", "Output standalone bootable disk image path (required)")
	fs.StringVar(&outFormat, "format", "qcow2", "Output disk format (qcow2 or raw)")
	fs.StringVar(&firmwareStr, "firmware", "", "Boot firmware target: hybrid (default on amd64), bios, or uefi (default on arm64)")
	fs.StringVar(&initramfsPath, "initramfs", "", "Optional explicit path to micro-initramfs.<arch>.cpio.gz")
	fs.Int64Var(&rwSizeMB, "rw-size-mb", 0, "Writable ext4 partition size in MiB (defaults to manifest rw_disk.size_mb)")
	fs.StringVar(&extraCmdline, "cmdline", "", "Optional extra kernel command line parameters written to grub.cfg")
	fs.IntVar(&grubTimeout, "grub-timeout", 0, "GRUB menu timeout in seconds (default 0)")
	fs.BoolVar(&compress, "compress", true, "Compress output qcow2 image (qemu-img convert -c)")
	fs.StringVar(&tempDir, "temp-dir", "", "Temporary spool directory (defaults to TMPDIR)")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	res, err := exporter.Export(context.Background(), exporter.ExportRequest{
		BundleDir:     bundleDir,
		OutPath:       outPath,
		OutFormat:     outFormat,
		Firmware:      exporter.FirmwareMode(firmwareStr),
		InitramfsPath: initramfsPath,
		RWSizeMB:      rwSizeMB,
		ExtraCmdline:  extraCmdline,
		GRUBTimeout:   grubTimeout,
		Compress:      compress,
		TempDir:       tempDir,
	})
	if err != nil {
		return err
	}
	fmt.Printf("exported=%s format=%s firmware=%s arch=%s kernel=%s size=%d virtual_bytes=%d partitions=%d sha256=%s\n",
		res.OutPath, res.Format, res.Firmware, res.Arch, res.Kernel, res.SizeBytes, res.VirtualBytes, len(res.Partitions), res.SHA256)
	for _, p := range res.Partitions {
		fmt.Printf("  part[%d] %-16s lba=%d..%d size=%d\n", p.Number, p.Name, p.StartLBA, p.EndLBA, p.SizeBytes)
	}
	return nil
}
