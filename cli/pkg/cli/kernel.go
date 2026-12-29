package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/ctrsploit/dqd/cli/pkg/docker"
	"github.com/ctrsploit/dqd/cli/pkg/dqdpaths"
)

type kernelListEntry struct {
	Name       string `json:"name"`
	Version    string `json:"version"`
	Arch       string `json:"arch"`
	HasVmlinux bool   `json:"has_vmlinux"`
	Kind       string `json:"kind"`
	Path       string `json:"path"`
}

type kernelInspectOutput struct {
	Name string          `json:"name"`
	Path string          `json:"path"`
	Meta *kernelMetaView `json:"meta"`
}

// kernelCmd provides the `dqd kernel` management command tree for preparing,
// packaging, and managing v2 Kernel Bundles without cloning the repository.
func (a *App) kernelCmd() *cobra.Command {
	var builderImage string
	parent := &cobra.Command{
		Use:   "kernel",
		Short: "Manage v2 Kernel Bundles (import, extract, pack, pull, list, inspect, rm)",
	}
	parent.PersistentFlags().StringVar(&builderImage, "builder-image", "",
		"override dqd-builder container image (default $DQD_BUILDER_IMAGE or "+DefaultBuilderImage+")")

	parent.AddCommand(
		a.kernelImportCmd(&builderImage),
		a.kernelExtractCmd(&builderImage),
		a.kernelPackCmd(&builderImage),
		a.kernelPullCmd(),
		a.kernelListCmd(),
		a.kernelInspectCmd(),
		a.kernelRmCmd(),
	)
	return parent
}

func (a *App) kernelImportCmd(builderImage *string) *cobra.Command {
	var (
		kernelImage string
		modulesDir  string
		vmlinuxPath string
		configPath  string
		version     string
		arch        string
		format      string
		name        string
		outDir      string
		force       bool
	)
	cmd := &cobra.Command{
		Use:   "import",
		Short: "Import a locally compiled kernel image (and optional modules/vmlinux) into a Kernel Bundle",
		Long: fmt.Sprintf("Import a locally compiled Linux kernel (bzImage, vmlinuz, or arm64 Image) into a\n"+
			"standalone v2 Kernel Bundle inside an unprivileged offline dqd-builder container.\n"+
			"\n"+
			"When --out is omitted, the bundle is stored under $DQD_CACHE/kernels/<name>/\n"+
			"and can be referenced directly by short name:\n"+
			"\n"+
			"  %s kernel import --name my-6.8 --kernel-image ./arch/x86/boot/bzImage --vmlinux ./vmlinux\n"+
			"  %s up --kernel my-6.8 --cmdline nokaslr --gdb ubuntu/24.04",
			a.cliName(), a.cliName()),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(kernelImage) == "" {
				return fmt.Errorf("--kernel-image is required")
			}
			if strings.TrimSpace(name) != "" && strings.TrimSpace(outDir) != "" {
				return fmt.Errorf("cannot specify both --name and --out")
			}
			if name != "" && !snapshotNameRE.MatchString(name) {
				return fmt.Errorf("invalid --name %q (use [a-zA-Z0-9._-])", name)
			}

			absKernel, err := statHostPath("--kernel-image", kernelImage, false)
			if err != nil {
				return err
			}
			var absMod, absVm, absCfg string
			if modulesDir != "" {
				if absMod, err = statHostPath("--modules-dir", modulesDir, true); err != nil {
					return err
				}
			}
			if vmlinuxPath != "" {
				if absVm, err = statHostPath("--vmlinux", vmlinuxPath, false); err != nil {
					return err
				}
			}
			if configPath != "" {
				if absCfg, err = statHostPath("--config", configPath, false); err != nil {
					return err
				}
			}

			c := ctx()
			img, err := ensureBuilderImage(c, *builderImage, a.Stderr)
			if err != nil {
				return err
			}

			stageParent, finalOut, err := resolveKernelOutputParent(outDir)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(stageParent, 0o755); err != nil {
				return err
			}
			stageOut, err := os.MkdirTemp(stageParent, ".tmp-kimport-*")
			if err != nil {
				return err
			}
			defer func() { _ = os.RemoveAll(stageOut) }()
			workTmp, err := makeWorkTempDir("kimport-*")
			if err != nil {
				return err
			}
			defer func() { _ = os.RemoveAll(workTmp) }()

			mounts := []docker.BindMount{
				{HostPath: absKernel, ContainerPath: "/in/kernel-image", ReadOnly: true},
				{HostPath: stageOut, ContainerPath: "/out"},
				{HostPath: workTmp, ContainerPath: "/worktmp"},
			}
			bArgs := []string{
				"kernel-bundle",
				"--kernel-image", "/in/kernel-image",
				"--arch", arch,
				"--out", "/out",
				"--temp-dir", "/worktmp",
			}
			if absMod != "" {
				mounts = append(mounts, docker.BindMount{HostPath: absMod, ContainerPath: "/in/modules", ReadOnly: true})
				bArgs = append(bArgs, "--modules-dir", "/in/modules")
			}
			if absVm != "" {
				mounts = append(mounts, docker.BindMount{HostPath: absVm, ContainerPath: "/in/vmlinux", ReadOnly: true})
				bArgs = append(bArgs, "--vmlinux", "/in/vmlinux")
			}
			if absCfg != "" {
				mounts = append(mounts, docker.BindMount{HostPath: absCfg, ContainerPath: "/in/config", ReadOnly: true})
				bArgs = append(bArgs, "--config", "/in/config")
			}
			if version != "" {
				bArgs = append(bArgs, "--version", version)
			}
			if format != "" {
				bArgs = append(bArgs, "--format", format)
			}

			if err := docker.RunBuilder(c, docker.BuilderRunOpts{
				Image:   img,
				Offline: true,
				Mounts:  mounts,
				Args:    bArgs,
				Stdout:  a.Stderr,
				Stderr:  a.Stderr,
			}); err != nil {
				return err
			}

			return a.finalizeKernelBundle(stageOut, stageParent, finalOut, name, force)
		},
	}
	cmd.Flags().StringVar(&kernelImage, "kernel-image", "", "local compiled kernel image (bzImage, vmlinuz, or arm64 Image) [required]")
	cmd.Flags().StringVar(&modulesDir, "modules-dir", "", "optional local /lib/modules/<kver> directory")
	cmd.Flags().StringVar(&vmlinuxPath, "vmlinux", "", "optional uncompressed vmlinux ELF with debug symbols")
	cmd.Flags().StringVar(&configPath, "config", "", "optional kernel .config file")
	cmd.Flags().StringVar(&version, "version", "", "optional kernel version override (e.g. 6.8.0-custom)")
	cmd.Flags().StringVar(&arch, "arch", "amd64", "target architecture (amd64 or arm64)")
	cmd.Flags().StringVar(&format, "format", "", "preferred modules.img format (erofs or squashfs; default auto)")
	cmd.Flags().StringVar(&name, "name", "", "short name under $DQD_CACHE/kernels/<name> (defaults to detected kernel version)")
	cmd.Flags().StringVarP(&outDir, "out", "o", "", "explicit output directory instead of $DQD_CACHE/kernels/<name>")
	cmd.Flags().BoolVarP(&force, "force", "f", false, "overwrite existing kernel bundle at the destination")
	return cmd
}

func (a *App) kernelExtractCmd(builderImage *string) *cobra.Command {
	var (
		fromDebs    []string
		fromRPMs    []string
		fromDir     string
		fromOCI     string
		fromImage   string
		vmlinuxPath string
		configPath  string
		version     string
		arch        string
		format      string
		noDebug     bool
		name        string
		outDir      string
		force       bool
	)
	cmd := &cobra.Command{
		Use:   "extract",
		Short: "Extract a standalone Kernel Bundle from .deb/.rpm packages, OCI layout, or container image",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(name) != "" && strings.TrimSpace(outDir) != "" {
				return fmt.Errorf("cannot specify both --name and --out")
			}
			if name != "" && !snapshotNameRE.MatchString(name) {
				return fmt.Errorf("invalid --name %q (use [a-zA-Z0-9._-])", name)
			}
			modes := 0
			if len(fromDebs) > 0 || len(fromRPMs) > 0 || fromDir != "" {
				modes++
			}
			if fromOCI != "" {
				modes++
			}
			if fromImage != "" {
				modes++
			}
			if modes != 1 {
				return fmt.Errorf("specify exactly one source: (--from-deb/--from-rpm/--from-dir), --from-oci, or --from-image")
			}

			// Validate all host input paths before touching Docker.
			absDebs := make([]string, 0, len(fromDebs))
			for _, p := range fromDebs {
				abs, err := statHostPath("--from-deb", p, false)
				if err != nil {
					return err
				}
				absDebs = append(absDebs, abs)
			}
			absRPMs := make([]string, 0, len(fromRPMs))
			for _, p := range fromRPMs {
				abs, err := statHostPath("--from-rpm", p, false)
				if err != nil {
					return err
				}
				absRPMs = append(absRPMs, abs)
			}
			var absFromDir, absFromOCI, absVm, absCfg string
			var err error
			if fromDir != "" {
				if absFromDir, err = statHostPath("--from-dir", fromDir, true); err != nil {
					return err
				}
			}
			if fromOCI != "" {
				if absFromOCI, err = statHostPath("--from-oci", fromOCI, true); err != nil {
					return err
				}
			}
			if vmlinuxPath != "" {
				if absVm, err = statHostPath("--vmlinux", vmlinuxPath, false); err != nil {
					return err
				}
			}
			if configPath != "" {
				if absCfg, err = statHostPath("--config", configPath, false); err != nil {
					return err
				}
			}

			c := ctx()
			img, err := ensureBuilderImage(c, *builderImage, a.Stderr)
			if err != nil {
				return err
			}

			stageParent, finalOut, err := resolveKernelOutputParent(outDir)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(stageParent, 0o755); err != nil {
				return err
			}
			stageOut, err := os.MkdirTemp(stageParent, ".tmp-kextract-*")
			if err != nil {
				return err
			}
			defer func() { _ = os.RemoveAll(stageOut) }()
			workTmp, err := makeWorkTempDir("kextract-*")
			if err != nil {
				return err
			}
			defer func() { _ = os.RemoveAll(workTmp) }()

			mounts := []docker.BindMount{
				{HostPath: stageOut, ContainerPath: "/out"},
				{HostPath: workTmp, ContainerPath: "/worktmp"},
			}
			bArgs := []string{
				"kernel-bundle",
				"--arch", arch,
				"--out", "/out",
				"--temp-dir", "/worktmp",
			}
			if noDebug {
				bArgs = append(bArgs, "--include-debug=false")
			}

			switch {
			case len(absDebs) > 0 || len(absRPMs) > 0 || absFromDir != "":
				for i, abs := range absDebs {
					ctrPath := fmt.Sprintf("/in/deb-%d-%s", i, filepath.Base(abs))
					mounts = append(mounts, docker.BindMount{HostPath: abs, ContainerPath: ctrPath, ReadOnly: true})
					bArgs = append(bArgs, "--from-deb", ctrPath)
				}
				for i, abs := range absRPMs {
					ctrPath := fmt.Sprintf("/in/rpm-%d-%s", i, filepath.Base(abs))
					mounts = append(mounts, docker.BindMount{HostPath: abs, ContainerPath: ctrPath, ReadOnly: true})
					bArgs = append(bArgs, "--from-rpm", ctrPath)
				}
				if absFromDir != "" {
					mounts = append(mounts, docker.BindMount{HostPath: absFromDir, ContainerPath: "/in/pkgdir", ReadOnly: true})
					bArgs = append(bArgs, "--from-dir", "/in/pkgdir")
				}
			case absFromOCI != "":
				mounts = append(mounts, docker.BindMount{HostPath: absFromOCI, ContainerPath: "/in/oci", ReadOnly: true})
				bArgs = append(bArgs, "--from-oci", "/in/oci")
			default:
				ociDir, err := prepareOCIInput(c, img, fromImage, arch, workTmp, a.Stderr)
				if err != nil {
					return err
				}
				mounts = append(mounts, docker.BindMount{HostPath: ociDir, ContainerPath: "/in/oci", ReadOnly: true})
				bArgs = append(bArgs, "--from-oci", "/in/oci")
			}

			if absVm != "" {
				mounts = append(mounts, docker.BindMount{HostPath: absVm, ContainerPath: "/in/vmlinux", ReadOnly: true})
				bArgs = append(bArgs, "--vmlinux", "/in/vmlinux")
			}
			if absCfg != "" {
				mounts = append(mounts, docker.BindMount{HostPath: absCfg, ContainerPath: "/in/config", ReadOnly: true})
				bArgs = append(bArgs, "--config", "/in/config")
			}
			if version != "" {
				bArgs = append(bArgs, "--version", version)
			}
			if format != "" {
				bArgs = append(bArgs, "--format", format)
			}

			if err := docker.RunBuilder(c, docker.BuilderRunOpts{
				Image:   img,
				Offline: true,
				Mounts:  mounts,
				Args:    bArgs,
				Stdout:  a.Stderr,
				Stderr:  a.Stderr,
			}); err != nil {
				return err
			}

			return a.finalizeKernelBundle(stageOut, stageParent, finalOut, name, force)
		},
	}
	cmd.Flags().StringArrayVar(&fromDebs, "from-deb", nil, "repeatable .deb/.ddeb kernel package path")
	cmd.Flags().StringArrayVar(&fromRPMs, "from-rpm", nil, "repeatable .rpm kernel package path")
	cmd.Flags().StringVar(&fromDir, "from-dir", "", "directory containing .deb/.ddeb or .rpm kernel packages")
	cmd.Flags().StringVar(&fromOCI, "from-oci", "", "OCI Image Layout directory containing a kernel")
	cmd.Flags().StringVar(&fromImage, "from-image", "", "local or remote container image reference containing a kernel")
	cmd.Flags().StringVar(&vmlinuxPath, "vmlinux", "", "optional uncompressed vmlinux ELF override")
	cmd.Flags().StringVar(&configPath, "config", "", "optional kernel .config file override")
	cmd.Flags().StringVar(&version, "version", "", "optional kernel version override")
	cmd.Flags().StringVar(&arch, "arch", "amd64", "target architecture (amd64 or arm64)")
	cmd.Flags().StringVar(&format, "format", "", "preferred modules.img format (erofs or squashfs; default auto)")
	cmd.Flags().BoolVar(&noDebug, "no-debug", false, "skip extracting debug vmlinux/config even when present")
	cmd.Flags().StringVar(&name, "name", "", "short name under $DQD_CACHE/kernels/<name> (defaults to detected kernel version)")
	cmd.Flags().StringVarP(&outDir, "out", "o", "", "explicit output directory instead of $DQD_CACHE/kernels/<name>")
	cmd.Flags().BoolVarP(&force, "force", "f", false, "overwrite existing kernel bundle at the destination")
	return cmd
}

func (a *App) kernelPackCmd(builderImage *string) *cobra.Command {
	var (
		tags         []string
		outOCI       string
		includeDebug bool
	)
	cmd := &cobra.Command{
		Use:               "pack <name|dir>",
		Short:             "Package a Kernel Bundle into a FROM-scratch OCI image",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.kernelNameCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(tags) == 0 && strings.TrimSpace(outOCI) == "" {
				return fmt.Errorf("specify at least one of --tag <repo:tag> or --out-oci <dir>")
			}
			kDir, _, err := resolveLocalOrCachedKernel(args[0])
			if err != nil {
				return err
			}
			c := ctx()
			img, err := ensureBuilderImage(c, *builderImage, a.Stderr)
			if err != nil {
				return err
			}

			var ociDir string
			if strings.TrimSpace(outOCI) != "" {
				absOut, err := filepath.Abs(outOCI)
				if err != nil {
					return err
				}
				if err := os.MkdirAll(absOut, 0o755); err != nil {
					return err
				}
				ociDir = absOut
			} else {
				tmpDir, err := makeWorkTempDir("kpack-*")
				if err != nil {
					return err
				}
				defer func() { _ = os.RemoveAll(tmpDir) }()
				ociDir = tmpDir
			}

			bArgs := []string{"pack-kernel", "--kernel-dir", "/in/kernel", "--out-oci", "/out"}
			if includeDebug {
				bArgs = append(bArgs, "--include-debug")
			}
			for _, t := range tags {
				bArgs = append(bArgs, "--docker-load-ref", t)
			}
			if err := docker.RunBuilder(c, docker.BuilderRunOpts{
				Image:   img,
				Offline: true,
				Mounts: []docker.BindMount{
					{HostPath: kDir, ContainerPath: "/in/kernel", ReadOnly: true},
					{HostPath: ociDir, ContainerPath: "/out"},
				},
				Args:   bArgs,
				Stdout: a.Stderr,
				Stderr: a.Stderr,
			}); err != nil {
				return err
			}

			if len(tags) > 0 {
				if err := docker.LoadFromOCILayout(c, ociDir, a.Stderr, a.Stderr); err != nil {
					return err
				}
				for _, t := range tags {
					a.printf("loaded kernel image: %s\n", t)
				}
			}
			if strings.TrimSpace(outOCI) != "" {
				a.printf("oci layout: %s\n", ociDir)
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVarP(&tags, "tag", "t", nil, "repeatable Docker/OCI image tag to load into the local Docker daemon")
	cmd.Flags().StringVar(&outOCI, "out-oci", "", "optional host directory to keep the generated OCI Image Layout")
	cmd.Flags().BoolVar(&includeDebug, "include-debug", false, "include debug/vmlinux and debug/config as a separate OCI layer")
	return cmd
}

func (a *App) kernelPullCmd() *cobra.Command {
	var useRemote bool
	cmd := &cobra.Command{
		Use:   "pull <catalog-name|oci-ref>",
		Short: "Pull and cache a published v2 Kernel Bundle into $DQD_CACHE/kernels/",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			raw := strings.TrimSpace(args[0])
			ref := raw
			if !strings.Contains(raw, ":") {
				cat, err := a.resolveCatalog(useRemote)
				if err != nil {
					if useRemote {
						return err
					}
				} else if cat != nil && cat.Index != nil {
					if cat.StaleNote != "" {
						a.eprintf("%s", cat.StaleNote)
					}
					if ka := cat.Index.Kernel(raw); ka != nil && ka.Image != "" {
						ref = ka.Image
					}
				}
			}
			hostDir, imgRef, err := resolveKernelSource(ctx(), ref, a.Stderr)
			if err != nil {
				return err
			}
			if imgRef != "" {
				a.printf("kernel bundle cached: %s (%s)\n", hostDir, imgRef)
			} else {
				a.printf("kernel bundle ready: %s\n", hostDir)
			}
			a.printf("use: %s up --kernel %s <env>\n", a.cliName(), raw)
			return nil
		},
	}
	cmd.Flags().BoolVar(&useRemote, "remote", false, "force refreshing the catalog from the remote repository")
	return cmd
}

func (a *App) kernelListCmd() *cobra.Command {
	var (
		asJSON     bool
		useCatalog bool
		useRemote  bool
	)
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List cached local Kernel Bundles or cataloged official kernels (--catalog/--remote)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if useCatalog || useRemote {
				cat, err := a.resolveCatalog(useRemote)
				if err != nil {
					return err
				}
				if cat.StaleNote != "" {
					a.eprintf("%s", cat.StaleNote)
				}
				kernels := cat.Index.Kernels
				if asJSON {
					return writeJSON(a.Stdout, kernels)
				}
				if len(kernels) == 0 {
					a.printf("No official Kernel Bundles found in catalog.\n")
					return nil
				}
				tw := tabwriter.NewWriter(a.Stdout, 0, 4, 2, ' ', 0)
				fmt.Fprintln(tw, "NAME\tMODE\tIMAGE")
				for _, k := range kernels {
					mode := k.Mode
					if mode == "" {
						mode = "v2"
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\n", k.Name, mode, k.Image)
				}
				_ = tw.Flush()
				return nil
			}

			root, err := dqdpaths.KernelCacheDir()
			if err != nil {
				return err
			}
			entries := make([]kernelListEntry, 0)
			if dirEntries, rerr := os.ReadDir(root); rerr == nil {
				for _, de := range dirEntries {
					if !de.IsDir() || strings.HasPrefix(de.Name(), ".") {
						continue
					}
					full := filepath.Join(root, de.Name())
					km, merr := readKernelMetaFile(full)
					if merr != nil {
						continue
					}
					kind := "local"
					if strings.HasPrefix(de.Name(), "img-") {
						kind = "image-cache"
					}
					entries = append(entries, kernelListEntry{
						Name:       de.Name(),
						Version:    km.Version,
						Arch:       km.Arch,
						HasVmlinux: km.Debug != nil && km.Debug.Vmlinux != "",
						Kind:       kind,
						Path:       full,
					})
				}
			}
			sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
			if asJSON {
				return writeJSON(a.Stdout, entries)
			}
			if len(entries) == 0 {
				a.printf("No Kernel Bundles cached under %s.\n", root)
				a.printf("import: %s kernel import --kernel-image <bzImage>   catalog: %s kernel list --remote\n",
					a.Identity.Name, a.Identity.Name)
				return nil
			}
			tw := tabwriter.NewWriter(a.Stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tVERSION\tARCH\tDEBUG\tKIND")
			for _, e := range entries {
				dbg := "no"
				if e.HasVmlinux {
					dbg = "vmlinux"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", e.Name, e.Version, e.Arch, dbg, e.Kind)
			}
			_ = tw.Flush()
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	cmd.Flags().BoolVar(&useCatalog, "catalog", false, "list official Kernel Bundles from the catalog (local/cache/embedded)")
	cmd.Flags().BoolVar(&useRemote, "remote", false, "force fetching official Kernel Bundles from the remote catalog")
	return cmd
}

func (a *App) kernelInspectCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:               "inspect <name|dir>",
		Short:             "Show metadata and capabilities of a Kernel Bundle",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.kernelNameCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, name, err := resolveLocalOrCachedKernel(args[0])
			if err != nil {
				return err
			}
			km, err := readKernelMetaFile(dir)
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(a.Stdout, kernelInspectOutput{Name: name, Path: dir, Meta: km})
			}
			a.printf("name: %s\n", name)
			a.printf("path: %s\n", dir)
			a.printf("version: %s\n", km.Version)
			a.printf("arch: %s\n", km.Arch)
			if km.ImageFormat != "" {
				a.printf("image format: %s\n", km.ImageFormat)
			}
			a.printf("capabilities: overlayfs=%v erofs=%v", km.Capabilities.OverlayFS, km.Capabilities.Erofs)
			if km.Capabilities.ErofsProfile != "" {
				a.printf("(%s)", km.Capabilities.ErofsProfile)
			}
			a.printf(" squashfs=%v virtio-serial=%v\n", km.Capabilities.SquashFS, km.Capabilities.Virtio.Serial)
			if len(km.Capabilities.Ext4DisableFeatures) > 0 {
				a.printf("ext4 disabled features: %s\n", strings.Join(km.Capabilities.Ext4DisableFeatures, ", "))
			}
			a.printf("image: %s (%s)\n", km.Artifacts.Image, km.Artifacts.ImageSHA256)
			if km.Artifacts.BootModules != "" {
				a.printf("boot modules: %s\n", km.Artifacts.BootModules)
			}
			if km.Artifacts.ModulesImg != "" {
				a.printf("modules image: %s (%s)\n", km.Artifacts.ModulesImg, km.Artifacts.ModulesFormat)
			}
			if km.Debug != nil && km.Debug.Vmlinux != "" {
				a.printf("debug vmlinux: %s (%s)\n", filepath.Join(dir, filepath.FromSlash(km.Debug.Vmlinux)), km.Debug.VmlinuxSHA256)
			} else {
				a.printf("debug vmlinux: none\n")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	return cmd
}

func (a *App) kernelRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "rm <name>",
		Aliases:           []string{"remove"},
		Short:             "Remove a cached or imported Kernel Bundle",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.kernelNameCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if !snapshotNameRE.MatchString(name) {
				return fmt.Errorf("invalid kernel name %q (use [a-zA-Z0-9._-])", name)
			}
			root, err := dqdpaths.KernelCacheDir()
			if err != nil {
				return err
			}
			target := filepath.Join(root, name)
			if _, err := os.Stat(filepath.Join(target, "kernel-meta.json")); err != nil {
				return fmt.Errorf("kernel bundle %q not found under %s", name, root)
			}
			if err := os.RemoveAll(target); err != nil {
				return err
			}
			a.printf("removed kernel bundle %q\n", name)
			return nil
		},
	}
}

func resolveKernelOutputParent(outDir string) (stageParent, explicitOut string, err error) {
	if strings.TrimSpace(outDir) != "" {
		abs, err := filepath.Abs(outDir)
		if err != nil {
			return "", "", err
		}
		return filepath.Dir(abs), abs, nil
	}
	root, err := dqdpaths.KernelCacheDir()
	if err != nil {
		return "", "", err
	}
	return root, "", nil
}

func (a *App) finalizeKernelBundle(stageOut, stageParent, explicitOut, name string, force bool) error {
	km, err := readKernelMetaFile(stageOut)
	if err != nil {
		return fmt.Errorf("read generated kernel-meta.json: %w", err)
	}
	var dst, useArg string
	if explicitOut != "" {
		dst = explicitOut
		useArg = dst
	} else {
		bundleName := name
		if bundleName == "" {
			bundleName = cacheKeySanitizeRE.ReplaceAllString(km.Version, "-")
			bundleName = strings.Trim(bundleName, ".-_")
			if bundleName == "" || !snapshotNameRE.MatchString(bundleName) {
				bundleName = "kernel"
			}
		}
		dst = filepath.Join(stageParent, bundleName)
		useArg = bundleName
	}

	if err := commitDirAtomic(stageOut, dst, force); err != nil {
		return err
	}
	dbg := "no"
	if km.Debug != nil && km.Debug.Vmlinux != "" {
		dbg = "yes"
	}
	a.printf("kernel bundle ready: %s (version=%s, arch=%s, vmlinux=%s)\n", dst, km.Version, km.Arch, dbg)
	a.printf("use: %s up --kernel %s --gdb <env>\n", a.cliName(), useArg)
	return nil
}
