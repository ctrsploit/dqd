package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ctrsploit/dqd/cli/pkg/docker"
)

func defaultRuntimeArch() string {
	switch runtime.GOARCH {
	case "amd64", "arm64":
		return runtime.GOARCH
	default:
		return "amd64"
	}
}

// builderCmd provides the `dqd builder` management command tree for high-level
// v2 image authoring (declarative prebuild Dockerfiles, single-command VM image
// builds, and bundle validation) while keeping low-level builder primitives
// hidden inside the unprivileged dqd-builder container.
func (a *App) builderCmd() *cobra.Command {
	var builderImage string
	parent := &cobra.Command{
		Use:   "builder",
		Short: "Build and export v2 VM images and base Dockerfiles (prebuild, vm, export, validate)",
	}
	parent.PersistentFlags().StringVar(&builderImage, "builder-image", "",
		"override dqd-builder container image (default $DQD_BUILDER_IMAGE or "+DefaultBuilderImage+")")

	parent.AddCommand(
		a.builderPrebuildCmd(&builderImage),
		a.builderVMCmd(&builderImage),
		a.builderExportCmd(&builderImage),
		a.builderValidateCmd(&builderImage),
	)
	return parent
}

func (a *App) builderPrebuildCmd(builderImage *string) *cobra.Command {
	var (
		listOnly    bool
		profRef     string
		baseImage   string
		hostname    string
		sshPassword string
		sshPubKey   string
		sshPubFile  string
		extraPkgs   []string
		outPath     string
	)
	cmd := &cobra.Command{
		Use:   "prebuild",
		Short: "Render a declarative pre-build Dockerfile to prepare a v2-ready base image",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c := ctx()
			img, err := ensureBuilderImage(c, *builderImage, a.Stderr)
			if err != nil {
				return err
			}
			var mounts []docker.BindMount
			bArgs := []string{"prebuild"}

			if listOnly {
				bArgs = append(bArgs, "--list")
				return docker.RunBuilder(c, docker.BuilderRunOpts{
					Image:   img,
					Offline: true,
					Args:    bArgs,
					Stdout:  a.Stdout,
					Stderr:  a.Stderr,
				})
			}
			if strings.TrimSpace(profRef) == "" {
				return fmt.Errorf("--profile is required (run `%s builder prebuild --list` to see built-in profiles)", a.Identity.Name)
			}
			if fi, err := os.Stat(profRef); err == nil && !fi.IsDir() {
				absProf, err := filepath.Abs(profRef)
				if err != nil {
					return err
				}
				mounts = append(mounts, docker.BindMount{HostPath: absProf, ContainerPath: "/in/profile.json", ReadOnly: true})
				bArgs = append(bArgs, "--profile", "/in/profile.json")
			} else {
				bArgs = append(bArgs, "--profile", profRef)
			}
			if baseImage != "" {
				bArgs = append(bArgs, "--base-image", baseImage)
			}
			if hostname != "" {
				bArgs = append(bArgs, "--hostname", hostname)
			}
			if sshPassword != "" {
				bArgs = append(bArgs, "--ssh-password", sshPassword)
			}
			if sshPubFile != "" {
				b, err := os.ReadFile(sshPubFile)
				if err != nil {
					return fmt.Errorf("read --ssh-pubkey-file: %w", err)
				}
				sshPubKey = strings.TrimSpace(string(b))
			}
			if sshPubKey != "" {
				bArgs = append(bArgs, "--ssh-pubkey", sshPubKey)
			}
			for _, pkg := range extraPkgs {
				bArgs = append(bArgs, "--extra-pkg", pkg)
			}

			var outBuf strings.Builder
			stdout := a.Stdout
			if strings.TrimSpace(outPath) != "" {
				stdout = &outBuf
			}
			if err := docker.RunBuilder(c, docker.BuilderRunOpts{
				Image:   img,
				Offline: true,
				Mounts:  mounts,
				Args:    bArgs,
				Stdout:  stdout,
				Stderr:  a.Stderr,
			}); err != nil {
				return err
			}
			if strings.TrimSpace(outPath) != "" {
				absOut, err := filepath.Abs(outPath)
				if err != nil {
					return err
				}
				if err := os.MkdirAll(filepath.Dir(absOut), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(absOut, []byte(outBuf.String()), 0o644); err != nil {
					return err
				}
				a.printf("wrote declarative prebuild Dockerfile: %s\n", absOut)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&listOnly, "list", false, "list all built-in declarative pre-build profiles")
	cmd.Flags().StringVar(&profRef, "profile", "", "built-in profile (ubuntu, debian, centos-stream9, fedora, alpine) or JSON file path")
	cmd.Flags().StringVar(&baseImage, "base-image", "", "override upstream base image (e.g. ubuntu:24.04)")
	cmd.Flags().StringVar(&hostname, "hostname", "", "override guest hostname")
	cmd.Flags().StringVar(&sshPassword, "ssh-password", "root", "root SSH password baked into the base image")
	cmd.Flags().StringVar(&sshPubKey, "ssh-pubkey", "", "optional SSH public key string")
	cmd.Flags().StringVar(&sshPubFile, "ssh-pubkey-file", "", "optional path to SSH public key file")
	cmd.Flags().StringArrayVar(&extraPkgs, "extra-pkg", nil, "repeatable extra distro package to install")
	cmd.Flags().StringVarP(&outPath, "out", "o", "", "write rendered Dockerfile to file (defaults to stdout)")
	return cmd
}

func (a *App) builderVMCmd(builderImage *string) *cobra.Command {
	var (
		fromRef      string
		tag          string
		arch         string
		runtimeArch  string
		runtimeImage string
		hostname     string
		sshPubKey    string
		sshPubFile   string
		enableAgent  bool
		readyProbes  []string
		kernelSpec   string
		rwSizeMB     int64
		storageMode  string
		format       string
		outOCI       string
	)
	cmd := &cobra.Command{
		Use:   "vm",
		Short: "Convert a container image (or OCI layout) into a bootable v2 VM image",
		Long: fmt.Sprintf("Convert a v2-ready container image (local Docker tag, remote registry ref, or\n"+
			"OCI Image Layout directory) into a bootable Builder v2 VM image without cloning\n"+
			"the repository. Core conversion and packing run strictly offline (--network=none)\n"+
			"inside the unprivileged dqd-builder container.\n"+
			"\n"+
			"  %s builder vm --from my-ubuntu:base --tag my-ubuntu:vm --enable-agent",
			a.cliName()),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(fromRef) == "" {
				return fmt.Errorf("--from <image|oci-dir> is required")
			}
			if strings.TrimSpace(tag) == "" && strings.TrimSpace(outOCI) == "" {
				return fmt.Errorf("specify at least one of --tag <repo:tag> or --out-oci <dir>")
			}
			if len(readyProbes) > 0 && !enableAgent {
				return fmt.Errorf("--ready-probe requires --enable-agent")
			}
			if rwSizeMB < 0 {
				return fmt.Errorf("--rw-size-mb must be >= 0 (got %d)", rwSizeMB)
			}
			c := ctx()
			img, err := ensureBuilderImage(c, *builderImage, a.Stderr)
			if err != nil {
				return err
			}

			workTmp, err := makeWorkTempDir("build-vm-*")
			if err != nil {
				return err
			}
			defer func() { _ = os.RemoveAll(workTmp) }()

			srcOCI, err := prepareOCIInput(c, img, fromRef, arch, workTmp, a.Stderr)
			if err != nil {
				return err
			}

			rtRef := resolveRuntimeImageRef(runtimeImage)
			rtArch := runtimeArch
			if rtArch == "" {
				rtArch = defaultRuntimeArch()
			}
			rtOCI, err := ensureRuntimeOCI(c, img, rtRef, rtArch, a.Stderr)
			if err != nil {
				return err
			}

			var kernelDir string
			if strings.TrimSpace(kernelSpec) != "" {
				kernelDir, _, err = resolveKernelSource(c, kernelSpec, a.Stderr)
				if err != nil {
					return err
				}
			}

			if sshPubFile != "" {
				b, err := os.ReadFile(sshPubFile)
				if err != nil {
					return fmt.Errorf("read --ssh-pubkey-file: %w", err)
				}
				sshPubKey = strings.TrimSpace(string(b))
			} else if sshPubKey == "" {
				sshPubKey = a.PublicKeyAuthorized()
			}

			bundleDir := filepath.Join(workTmp, "bundle")
			buildTmp := filepath.Join(workTmp, "tmp")
			if err := os.MkdirAll(bundleDir, 0o755); err != nil {
				return err
			}
			if err := os.MkdirAll(buildTmp, 0o755); err != nil {
				return err
			}

			buildMounts := []docker.BindMount{
				{HostPath: srcOCI, ContainerPath: "/in/oci", ReadOnly: true},
				{HostPath: bundleDir, ContainerPath: "/out"},
				{HostPath: buildTmp, ContainerPath: "/worktmp"},
			}
			buildArgs := []string{
				"build",
				"--oci-layout", "/in/oci",
				"--out", "/out",
				"--temp-dir", "/worktmp",
				"--arch", arch,
			}
			if kernelDir != "" {
				buildMounts = append(buildMounts, docker.BindMount{HostPath: kernelDir, ContainerPath: "/in/kernel", ReadOnly: true})
				buildArgs = append(buildArgs, "--kernel-bundle", "/in/kernel")
			}
			if hostname != "" {
				buildArgs = append(buildArgs, "--hostname", hostname)
			}
			if sshPubKey != "" {
				buildArgs = append(buildArgs, "--ssh-pubkey", sshPubKey)
			}
			if rwSizeMB > 0 {
				buildArgs = append(buildArgs, "--rw-size-mb", strconv.FormatInt(rwSizeMB, 10))
			}
			if storageMode != "" {
				buildArgs = append(buildArgs, "--storage-mode", storageMode)
			}
			if format != "" {
				buildArgs = append(buildArgs, "--format", format)
			}
			if enableAgent {
				buildArgs = append(buildArgs, "--enable-agent")
				for _, p := range readyProbes {
					buildArgs = append(buildArgs, "--ready-probe", p)
				}
			}

			a.eprintf("# building v2 VM bundle offline (--network=none, arch=%s)\n", arch)
			if err := docker.RunBuilder(c, docker.BuilderRunOpts{
				Image:   img,
				Offline: true,
				Mounts:  buildMounts,
				Args:    buildArgs,
				Stdout:  a.Stderr,
				Stderr:  a.Stderr,
			}); err != nil {
				return err
			}

			var packedOCI string
			if strings.TrimSpace(outOCI) != "" {
				absOut, err := filepath.Abs(outOCI)
				if err != nil {
					return err
				}
				if err := os.MkdirAll(absOut, 0o755); err != nil {
					return err
				}
				packedOCI = absOut
			} else {
				packedOCI = filepath.Join(workTmp, "packed-oci")
				if err := os.MkdirAll(packedOCI, 0o755); err != nil {
					return err
				}
			}

			packArgs := []string{
				"pack",
				"--runtime-oci", "/in/runtime",
				"--runtime-arch", rtArch,
				"--bundle", "/in/bundle",
				"--out-oci", "/out",
			}
			if kernelDir != "" {
				packArgs = append(packArgs, "--split-kernel-payload")
			}
			if strings.TrimSpace(tag) != "" {
				packArgs = append(packArgs, "--docker-load-ref", tag)
			}
			a.eprintf("# packing deterministic multi-layer OCI image onto %s\n", rtRef)
			if err := docker.RunBuilder(c, docker.BuilderRunOpts{
				Image:   img,
				Offline: true,
				Mounts: []docker.BindMount{
					{HostPath: rtOCI, ContainerPath: "/in/runtime", ReadOnly: true},
					{HostPath: bundleDir, ContainerPath: "/in/bundle", ReadOnly: true},
					{HostPath: packedOCI, ContainerPath: "/out"},
				},
				Args:   packArgs,
				Stdout: a.Stderr,
				Stderr: a.Stderr,
			}); err != nil {
				return err
			}

			if strings.TrimSpace(tag) != "" {
				if err := docker.LoadFromOCILayout(c, packedOCI, a.Stderr, a.Stderr); err != nil {
					return err
				}
				a.printf("built v2 VM image: %s (arch=%s, runtime=%s)\n", tag, arch, rtRef)
			}
			if strings.TrimSpace(outOCI) != "" {
				a.printf("oci layout: %s\n", packedOCI)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&fromRef, "from", "", "source v2-ready container image (Docker tag, registry ref, or OCI layout dir) [required]")
	cmd.Flags().StringVarP(&tag, "tag", "t", "", "output Docker image tag to load into the local Docker daemon")
	cmd.Flags().StringVar(&arch, "arch", "amd64", "target guest architecture (amd64 or arm64)")
	cmd.Flags().StringVar(&runtimeArch, "runtime-arch", defaultRuntimeArch(), "container runtime architecture (amd64 or arm64; defaults to host arch)")
	cmd.Flags().StringVar(&runtimeImage, "runtime-image", "", "override v2 runtime image (default $DQD_V2_RUNTIME_IMAGE or "+DefaultV2RuntimeImage+")")
	cmd.Flags().StringVar(&hostname, "hostname", "", "override guest hostname")
	cmd.Flags().StringVar(&sshPubKey, "ssh-pubkey", "", "SSH public key string (defaults to embedded dqd key)")
	cmd.Flags().StringVar(&sshPubFile, "ssh-pubkey-file", "", "path to SSH public key file")
	cmd.Flags().BoolVar(&enableAgent, "enable-agent", false, "inject optional static dqd-agent (virtio-serial)")
	cmd.Flags().StringArrayVar(&readyProbes, "ready-probe", nil, "repeatable guest readiness probe for dqd-agent (requires --enable-agent)")
	cmd.Flags().StringVar(&kernelSpec, "kernel", "", "optional standalone Kernel Bundle override (cached name, dir, or OCI image ref)")
	cmd.Flags().Int64Var(&rwSizeMB, "rw-size-mb", 0, "sparse writable disk size in MiB (default 10240)")
	cmd.Flags().StringVar(&storageMode, "storage-mode", "", "storage mode override (layered_overlay or single_ext4)")
	cmd.Flags().StringVar(&format, "format", "", "preferred rootfs block format (erofs, squashfs, ext4, or qcow2)")
	cmd.Flags().StringVar(&outOCI, "out-oci", "", "optional host directory to keep the generated OCI Image Layout")
	_ = cmd.RegisterFlagCompletionFunc("kernel", a.kernelFlagCompletion)
	return cmd
}

func (a *App) builderValidateCmd(builderImage *string) *cobra.Command {
	var verifyHashes bool
	cmd := &cobra.Command{
		Use:   "validate <bundle-dir|vm-manifest.json>",
		Short: "Validate a v2 bundle's vm-manifest.json, kernel-meta.json, and artifact SHA256 digests",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			absPath, err := filepath.Abs(args[0])
			if err != nil {
				return err
			}
			fi, err := os.Stat(absPath)
			if err != nil {
				return err
			}
			var bundleDir, manifestRel string
			if fi.IsDir() {
				bundleDir = absPath
				manifestRel = "vm-manifest.json"
			} else {
				bundleDir = filepath.Dir(absPath)
				manifestRel = filepath.Base(absPath)
			}

			c := ctx()
			img, err := ensureBuilderImage(c, *builderImage, a.Stderr)
			if err != nil {
				return err
			}
			bArgs := []string{
				"validate",
				"--manifest", "/in/" + manifestRel,
				fmt.Sprintf("--verify-hashes=%t", verifyHashes),
			}
			return docker.RunBuilder(c, docker.BuilderRunOpts{
				Image:   img,
				Offline: true,
				Mounts:  []docker.BindMount{{HostPath: bundleDir, ContainerPath: "/in", ReadOnly: true}},
				Args:    bArgs,
				Stdout:  a.Stdout,
				Stderr:  a.Stderr,
			})
		},
	}
	cmd.Flags().BoolVar(&verifyHashes, "verify-hashes", true, "verify on-disk artifact SHA256 digests")
	return cmd
}

func (a *App) builderExportCmd(builderImage *string) *cobra.Command {
	var (
		fromRef     string
		outPath     string
		firmware    string
		format      string
		rwSizeMB    int64
		cmdline     string
		grubTimeout int
		noCompress  bool
	)
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export a v2 VM image or bundle to a standalone BIOS/UEFI bootable qcow2 or raw disk",
		Long: fmt.Sprintf("Export an existing Builder v2 bundle directory or v2 VM image (e.g.\n"+
			"ghcr.io/ctrsploit/ubuntu-24.04:v0.5.1) into a standalone GPT whole-disk image\n"+
			"bootable by legacy BIOS (GRUB i386-pc) and/or UEFI (OVMF / BOOTX64.EFI) with\n"+
			"QEMU -drive alone (no -kernel/-initrd required). Runs unprivileged and offline\n"+
			"(--network=none) inside the dqd-builder container.\n"+
			"\n"+
			"  %s builder export --from ghcr.io/ctrsploit/ubuntu-24.04:v0.5.1 -o ubuntu-24.04.qcow2",
			a.cliName()),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(fromRef) == "" {
				return fmt.Errorf("--from <v2-vm-image|bundle-dir> is required")
			}
			if strings.TrimSpace(outPath) == "" {
				return fmt.Errorf("-o/--out <path> is required")
			}
			if rwSizeMB < 0 {
				return fmt.Errorf("--rw-size-mb must be >= 0 (got %d)", rwSizeMB)
			}
			if grubTimeout < 0 {
				return fmt.Errorf("--grub-timeout must be >= 0 (got %d)", grubTimeout)
			}
			format = strings.ToLower(strings.TrimSpace(format))
			if format == "" {
				format = "qcow2"
			}
			if format != "qcow2" && format != "raw" {
				return fmt.Errorf("unsupported --format %q (expected qcow2 or raw)", format)
			}
			firmware = strings.ToLower(strings.TrimSpace(firmware))
			if firmware != "" && firmware != "hybrid" && firmware != "bios" && firmware != "uefi" {
				return fmt.Errorf("unsupported --firmware %q (expected hybrid, bios, or uefi)", firmware)
			}

			expandedOut, err := expandTilde(outPath)
			if err != nil {
				return err
			}
			absOut, err := filepath.Abs(expandedOut)
			if err != nil {
				return err
			}
			if fi, serr := os.Stat(absOut); serr == nil && fi.IsDir() {
				return fmt.Errorf("--out %q is a directory; pass a file path such as vm.qcow2", outPath)
			}

			c := ctx()
			img, err := ensureBuilderImage(c, *builderImage, a.Stderr)
			if err != nil {
				return err
			}

			workTmp, err := makeWorkTempDir("export-disk-*")
			if err != nil {
				return err
			}
			defer func() { _ = os.RemoveAll(workTmp) }()

			// Resolve --from: either a local bundle directory containing vm-manifest.json
			// or a v2 VM container image (local daemon or pulled from registry).
			var bundleDir string
			expandedFrom, err := expandTilde(strings.TrimSpace(fromRef))
			if err != nil {
				return err
			}
			if fi, serr := os.Stat(expandedFrom); serr == nil && fi.IsDir() {
				absFrom, err := filepath.Abs(expandedFrom)
				if err != nil {
					return err
				}
				if _, merr := os.Stat(filepath.Join(absFrom, "vm-manifest.json")); merr != nil {
					return fmt.Errorf("bundle directory %q missing vm-manifest.json", fromRef)
				}
				bundleDir = absFrom
			} else if isExplicitLocalPath(strings.TrimSpace(fromRef)) {
				return fmt.Errorf("local bundle directory %q not found", fromRef)
			} else {
				// Docker/OCI v2 VM image reference: pull if missing, extract /dqd bundle.
				if _, idErr := docker.ImageID(c, fromRef); idErr != nil {
					a.eprintf("# pulling v2 VM image %s\n", fromRef)
					if perr := docker.PullImage(c, fromRef, a.Stderr, a.Stderr); perr != nil {
						return fmt.Errorf("pull %q: %w", fromRef, perr)
					}
				}
				ctrID, cerr := docker.CreateContainer(c, fromRef)
				if cerr != nil {
					return cerr
				}
				defer func() { _ = docker.RemoveContainer(context.Background(), ctrID) }()

				if _, rerr := docker.ReadFile(c, ctrID, "/dqd/vm-manifest.json"); rerr != nil {
					return fmt.Errorf("image %q is not a Builder v2 VM image (missing /dqd/vm-manifest.json)", fromRef)
				}
				bundleDir = filepath.Join(workTmp, "bundle")
				if err := os.MkdirAll(bundleDir, 0o755); err != nil {
					return err
				}
				a.eprintf("# extracting v2 bundle from %s\n", fromRef)
				if err := docker.CopyFrom(c, ctrID, "/dqd/.", bundleDir); err != nil {
					return fmt.Errorf("extract /dqd from %q: %w", fromRef, err)
				}
			}

			outDir := filepath.Dir(absOut)
			if err := os.MkdirAll(outDir, 0o755); err != nil {
				return err
			}
			spoolDir := filepath.Join(workTmp, "tmp")
			if err := os.MkdirAll(spoolDir, 0o755); err != nil {
				return err
			}

			outBase := filepath.Base(absOut)
			bArgs := []string{
				"export-disk",
				"--bundle", "/in/bundle",
				"--out", "/out/" + outBase,
				"--format", format,
				"--temp-dir", "/worktmp",
				fmt.Sprintf("--grub-timeout=%d", grubTimeout),
				fmt.Sprintf("--compress=%t", !noCompress),
			}
			if firmware != "" {
				bArgs = append(bArgs, "--firmware", firmware)
			}
			if rwSizeMB > 0 {
				bArgs = append(bArgs, "--rw-size-mb", strconv.FormatInt(rwSizeMB, 10))
			}
			if strings.TrimSpace(cmdline) != "" {
				bArgs = append(bArgs, "--cmdline", strings.TrimSpace(cmdline))
			}

			a.eprintf("# exporting standalone bootable %s disk offline (--network=none)\n", format)
			if err := docker.RunBuilder(c, docker.BuilderRunOpts{
				Image:   img,
				Offline: true,
				Mounts: []docker.BindMount{
					{HostPath: bundleDir, ContainerPath: "/in/bundle", ReadOnly: true},
					{HostPath: outDir, ContainerPath: "/out"},
					{HostPath: spoolDir, ContainerPath: "/worktmp"},
				},
				Args:   bArgs,
				Stdout: a.Stderr,
				Stderr: a.Stderr,
			}); err != nil {
				return err
			}
			a.printf("exported bootable disk: %s\n", absOut)
			return nil
		},
	}
	cmd.Flags().StringVar(&fromRef, "from", "", "source v2 VM image ref or local v2 bundle directory [required]")
	cmd.Flags().StringVarP(&outPath, "out", "o", "", "output standalone bootable disk file path (e.g. vm.qcow2) [required]")
	cmd.Flags().StringVar(&firmware, "firmware", "", "boot firmware target: hybrid (default on amd64), bios, or uefi (default on arm64)")
	cmd.Flags().StringVar(&format, "format", "qcow2", "output disk format (qcow2 or raw)")
	cmd.Flags().Int64Var(&rwSizeMB, "rw-size-mb", 0, "writable ext4 partition size in MiB (defaults to manifest rw_disk.size_mb)")
	cmd.Flags().StringVar(&cmdline, "cmdline", "", "extra kernel command line parameters written to grub.cfg")
	cmd.Flags().IntVar(&grubTimeout, "grub-timeout", 0, "GRUB menu timeout in seconds")
	cmd.Flags().BoolVar(&noCompress, "no-compress", false, "disable qcow2 compression for faster export")
	_ = cmd.RegisterFlagCompletionFunc("firmware", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return []string{"hybrid", "bios", "uefi"}, cobra.ShellCompDirectiveNoFileComp
	})
	_ = cmd.RegisterFlagCompletionFunc("format", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return []string{"qcow2", "raw"}, cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}
