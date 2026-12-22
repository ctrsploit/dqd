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
	"github.com/ctrsploit/dqd/builder/internal/oci"
	"github.com/ctrsploit/dqd/builder/spec"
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
	case "pack":
		err = runPack(os.Args[2:])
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
  pack             Assemble a deterministic multi-layer OCI Image Layout from runtime + v2 bundle
  pull             Pull an image from a registry directly into an OCI Image Layout
  push             Push an OCI Image Layout directly to a registry (with cross-repo blob mount)
  pack-initramfs   Package a static dqd-init binary into micro-initramfs.<arch>.cpio.gz
  validate         Validate a vm-manifest.json and its referenced kernel-meta.json (including file SHA256s)
`)
}

func runBuild(args []string) error {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	var (
		ociLayout    string
		parentOCI    string
		parentBundle string
		kernelBundle string
		outDir       string
		tempDir      string
		archStr      string
		layerID      string
		formatStr    string
		hostname     string
		sshPubKey    string
		sshPubFile   string
		rwSizeMB     int64
		dataMounts   stringSliceFlag
		noAutoData   bool
		skipInject   bool
		skipKernel   bool
		crossLayerW  bool
	)
	fs.StringVar(&ociLayout, "oci-layout", "", "Path to input OCI Image Layout directory (required)")
	fs.StringVar(&parentOCI, "parent-oci-layout", "", "Optional parent OCI Image Layout for incremental logical layer")
	fs.StringVar(&parentBundle, "parent-bundle", "", "Optional parent v2 bundle dir (vm-manifest.json + layers + kernel)")
	fs.StringVar(&kernelBundle, "kernel-bundle", "", "Optional standalone Kernel Bundle directory override")
	fs.StringVar(&outDir, "out", "", "Output bundle directory (required)")
	fs.StringVar(&tempDir, "temp-dir", "", "Temporary spool directory (defaults to TMPDIR)")
	fs.StringVar(&archStr, "arch", "", "Target architecture (amd64 or arm64; defaults to image arch)")
	fs.StringVar(&layerID, "layer-id", "", "Logical layer identifier (default 00-base or NN-delta)")
	fs.StringVar(&formatStr, "format", "", "Preferred read-only block format (erofs or squashfs; default auto)")
	fs.StringVar(&hostname, "hostname", "", "Guest hostname (defaults to dqd-vm on base builds; inherited on delta)")
	fs.StringVar(&sshPubKey, "ssh-pubkey", "", "SSH public key string for /root/.ssh/authorized_keys")
	fs.StringVar(&sshPubFile, "ssh-pubkey-file", "", "Path to SSH public key file for /root/.ssh/authorized_keys")
	fs.Int64Var(&rwSizeMB, "rw-size-mb", 0, "Sparse writable disk size in MiB (default 10240 or inherited)")
	fs.Var(&dataMounts, "data-mount", "Repeatable empty data mount spec '<id>:<mountpoint>' (e.g. docker:/var/lib/docker)")
	fs.BoolVar(&noAutoData, "no-auto-data-mounts", false, "Disable automatic detection of empty /var/lib/{docker,containerd,containers} mounts")
	fs.BoolVar(&skipInject, "skip-inject", false, "Skip static guest config injection")
	fs.BoolVar(&skipKernel, "skip-kernel", false, "Skip Kernel Bundle extraction (builds rootfs block image only)")
	fs.BoolVar(&crossLayerW, "cross-layer-whiteouts", false, "Preserve OCI whiteouts as overlayfs 0/0 char devices and opaque xattrs")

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

	parsedDataMounts, err := parseDataMountFlags(dataMounts)
	if err != nil {
		return err
	}

	out, err := builder.Build(context.Background(), builder.BuildRequest{
		OCILayoutDir:        ociLayout,
		ParentOCILayoutDir:  parentOCI,
		ParentBundleDir:     parentBundle,
		KernelBundleDir:     kernelBundle,
		Arch:                spec.Arch(archStr),
		OutDir:              outDir,
		TempDir:             tempDir,
		LayerID:             layerID,
		PreferredFormat:     spec.DiskFormat(formatStr),
		RWDiskSizeMB:        rwSizeMB,
		Hostname:            hostname,
		SSHAuthorizedKey:    sshPubKey,
		DataMounts:          parsedDataMounts,
		DisableAutoDataMnt:  noAutoData,
		SkipGuestInject:     skipInject,
		SkipKernelExtract:   skipKernel,
		CrossLayerWhiteouts: crossLayerW,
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

func parseDataMountFlags(items []string) ([]spec.DataMount, error) {
	var out []spec.DataMount
	for _, item := range items {
		id, mp, ok := strings.Cut(item, ":")
		if !ok || id == "" || mp == "" {
			return nil, fmt.Errorf("invalid --data-mount %q (expected <id>:<mountpoint>)", item)
		}
		// Allow optional trailing ":empty".
		if before, found := strings.CutSuffix(mp, ":empty"); found {
			mp = before
		}
		out = append(out, spec.DataMount{
			ID:         id,
			Mountpoint: mp,
			Mode:       spec.DataMountEmpty,
		})
	}
	return out, nil
}

func runPack(args []string) error {
	fs := flag.NewFlagSet("pack", flag.ContinueOnError)
	var (
		runtimeOCI     string
		bundleDir      string
		outOCI         string
		dockerLoadRefs stringSliceFlag
	)
	fs.StringVar(&runtimeOCI, "runtime-oci", "", "Path to dqd-runtime-v2 OCI Image Layout (required)")
	fs.StringVar(&bundleDir, "bundle", "", "Path to v2 bundle directory (required)")
	fs.StringVar(&outOCI, "out-oci", "", "Output OCI Image Layout directory (required)")
	fs.Var(&dockerLoadRefs, "docker-load-ref", "Repeatable RepoTag to emit Docker-load compatible manifest.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	res, err := oci.Pack(oci.PackRequest{
		RuntimeOCIDir:  runtimeOCI,
		BundleDir:      bundleDir,
		OutOCIDir:      outOCI,
		DockerLoadRefs: dockerLoadRefs,
	})
	if err != nil {
		return err
	}
	fmt.Printf("packed=%s manifest=%s arch=%s layers=%d\n", res.OutOCIDir, res.ManifestDigest, res.Arch, len(res.Layers))
	for _, l := range res.Layers {
		fmt.Printf("  %-24s size=%-10d digest=%s\n", l.Role, l.SizeBytes, l.Digest)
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
	var manifestPath string
	var verifyHashes bool
	fs.StringVar(&manifestPath, "manifest", "", "Path to vm-manifest.json (required)")
	fs.BoolVar(&verifyHashes, "verify-hashes", true, "Verify on-disk artifact SHA256 digests")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if manifestPath == "" {
		return fmt.Errorf("--manifest is required")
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
		check := func(label, p, want string) error {
			_, got, err := disk.FileDigest(p)
			if err != nil {
				return fmt.Errorf("%s: %w", label, err)
			}
			if got != want {
				return fmt.Errorf("%s sha256 mismatch: got %s want %s", label, got, want)
			}
			return nil
		}
		if err := check("kernel-meta.json", metaPath, m.Kernel.MetaSHA256); err != nil {
			return err
		}
		if err := check("kernel image", filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.Image)), k.Artifacts.ImageSHA256); err != nil {
			return err
		}
		if k.Artifacts.BootModules != "" {
			if err := check("boot_modules", filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.BootModules)), k.Artifacts.BootModulesSHA256); err != nil {
				return err
			}
		}
		if k.Artifacts.ModulesImg != "" {
			if err := check("modules_img", filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.ModulesImg)), k.Artifacts.ModulesImgSHA256); err != nil {
				return err
			}
		}
		for _, l := range m.RootfsLayers {
			if err := check("layer "+l.ID, filepath.Join(baseDir, filepath.FromSlash(l.Path)), l.SHA256); err != nil {
				return err
			}
		}
		if m.Initramfs != nil {
			if err := check("initramfs", filepath.Join(baseDir, filepath.FromSlash(m.Initramfs.Path)), m.Initramfs.SHA256); err != nil {
				return err
			}
		}
	}

	fmt.Printf("ok: %s (arch=%s storage=%s kernel=%s layers=%d data_mounts=%d)\n",
		manifestPath, m.Arch, m.StorageMode, k.Version, len(m.RootfsLayers), len(m.DataMounts))
	return nil
}
