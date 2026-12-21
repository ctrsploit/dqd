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
	"github.com/ctrsploit/dqd/builder/spec"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	var err error
	switch os.Args[1] {
	case "build":
		err = runBuild(os.Args[2:])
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
  build            Build a v2 bundle (rootfs layer, Kernel Bundle, vm-manifest.json) from an OCI Image Layout
  pack-initramfs   Package a static dqd-init binary into micro-initramfs.<arch>.cpio.gz
  validate         Validate a vm-manifest.json and its referenced kernel-meta.json (including file SHA256s)
`)
}

func runBuild(args []string) error {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	var (
		ociLayout   string
		parentOCI   string
		outDir      string
		tempDir     string
		archStr     string
		layerID     string
		formatStr   string
		hostname    string
		sshPubKey   string
		sshPubFile  string
		rwSizeMB    int64
		skipInject  bool
		skipKernel  bool
		crossLayerW bool
	)
	fs.StringVar(&ociLayout, "oci-layout", "", "Path to input OCI Image Layout directory (required)")
	fs.StringVar(&parentOCI, "parent-oci-layout", "", "Optional parent OCI Image Layout for incremental logical layer")
	fs.StringVar(&outDir, "out", "", "Output bundle directory (required)")
	fs.StringVar(&tempDir, "temp-dir", "", "Temporary spool directory (defaults to TMPDIR)")
	fs.StringVar(&archStr, "arch", "", "Target architecture (amd64 or arm64; defaults to image arch)")
	fs.StringVar(&layerID, "layer-id", "00-base", "Logical layer identifier")
	fs.StringVar(&formatStr, "format", "", "Preferred read-only block format (erofs or squashfs; default auto)")
	fs.StringVar(&hostname, "hostname", "dqd-vm", "Guest hostname")
	fs.StringVar(&sshPubKey, "ssh-pubkey", "", "SSH public key string for /root/.ssh/authorized_keys")
	fs.StringVar(&sshPubFile, "ssh-pubkey-file", "", "Path to SSH public key file for /root/.ssh/authorized_keys")
	fs.Int64Var(&rwSizeMB, "rw-size-mb", 10240, "Sparse writable disk size in MiB")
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

	out, err := builder.Build(context.Background(), builder.BuildRequest{
		OCILayoutDir:        ociLayout,
		ParentOCILayoutDir:  parentOCI,
		Arch:                spec.Arch(archStr),
		OutDir:              outDir,
		TempDir:             tempDir,
		LayerID:             layerID,
		PreferredFormat:     spec.DiskFormat(formatStr),
		RWDiskSizeMB:        rwSizeMB,
		Hostname:            hostname,
		SSHAuthorizedKey:    sshPubKey,
		SkipGuestInject:     skipInject,
		SkipKernelExtract:   skipKernel,
		CrossLayerWhiteouts: crossLayerW,
	})
	if err != nil {
		return err
	}

	fmt.Printf("layer=%s format=%s size=%d sha256=%s\n", out.LayerPath, out.LayerFormat, out.LayerBytes, out.LayerSHA256)
	if out.ManifestPath != "" {
		fmt.Printf("manifest=%s kernel=%s\n", out.ManifestPath, out.KernelMeta.Version)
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

	fmt.Printf("ok: %s (arch=%s storage=%s kernel=%s layers=%d)\n",
		manifestPath, m.Arch, m.StorageMode, k.Version, len(m.RootfsLayers))
	return nil
}
