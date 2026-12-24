package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ctrsploit/dqd/cli/pkg/compose"
	"github.com/ctrsploit/dqd/cli/pkg/docker"
	"github.com/ctrsploit/dqd/cli/pkg/dqdpaths"
	"github.com/ctrsploit/dqd/cli/pkg/resolve"
)

// upCmd runs an environment through its own compose files, adding the
// kvm overlay under the same tri-state semantics as bin/dqd:
// absent flag = auto (KVM device + overlay present), --kvm=true
// enforces both, --kvm=false forces plain emulation.
func (a *App) upCmd() *cobra.Command {
	var (
		kvm        string
		kernelSpec string
		cmdline    string
		gdb        bool
		gdbWait    bool
		reset      bool
	)
	cmd := &cobra.Command{
		Use:               "up <env>",
		Short:             "Start an environment (docker compose up -d)",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.envCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			if kvm != "" && kvm != "true" && kvm != "false" {
				return fmt.Errorf("use --kvm=true or --kvm=false")
			}
			res, err := a.Resolver.Resolve(args[0])
			if err != nil {
				return err
			}
			if !res.Env.HasCompose {
				return fmt.Errorf("missing compose file: %s/docker-compose.yml", args[0])
			}
			files, err := kvmFiles(kvm, res)
			if err != nil {
				return err
			}

			enableGDB := gdb || gdbWait
			hasV2Overrides := strings.TrimSpace(kernelSpec) != "" || strings.TrimSpace(cmdline) != "" || enableGDB || reset
			if res.Env.BuilderVersion == 2 || hasV2Overrides {
				var absKernelDir, kernelRef string
				if strings.TrimSpace(kernelSpec) != "" {
					absKernelDir, kernelRef, err = resolveKernelSource(ctx(), kernelSpec, a.Stderr)
					if err != nil {
						return err
					}
					if kernelRef != "" {
						a.eprintf("# kernel: %s (cached at %s)\n", kernelRef, absKernelDir)
					}
				}

				stateDir, err := dqdpaths.StateDir(res.Env.Project)
				if err != nil {
					return fmt.Errorf("resolve state dir: %w", err)
				}
				if err := os.MkdirAll(stateDir, 0o755); err != nil {
					return fmt.Errorf("mkdir state dir: %w", err)
				}
				if reset {
					c := ctx()
					if ctrs, cerr := findProjectContainers(c, res.Env.Project, true); cerr == nil {
						for _, ctr := range ctrs {
							if ctr.State == "running" {
								if serr := docker.StopContainer(c, ctr.Name); serr != nil {
									return fmt.Errorf("stop running container %s before reset: %w", ctr.Name, serr)
								}
							}
						}
					}
					if _, err := wipeStateDisks(stateDir); err != nil {
						return fmt.Errorf("reset writable disk: %w", err)
					}
				}

				svcName := primaryServiceName(res.Env.Services)
				overridePath := filepath.Join(stateDir, "override.yml")
				opts := v2UpOverrides{
					Service:   svcName,
					Services:  res.Env.Services,
					StateDir:  stateDir,
					KernelDir: absKernelDir,
					Cmdline:   strings.TrimSpace(cmdline),
					EnableGDB: enableGDB,
					GDBWait:   gdbWait,
				}
				if err := writeV2ComposeOverride(overridePath, opts); err != nil {
					return err
				}
				if err := saveRuntimeState(stateDir, runtimeState{
					KernelDir: absKernelDir,
					KernelRef: kernelRef,
					Cmdline:   opts.Cmdline,
					GDB:       enableGDB,
					Service:   svcName,
				}); err != nil {
					return err
				}
				files.ExtraFiles = append(files.ExtraFiles, overridePath)
			}

			a.eprintf("# source: %s (%s)\n", args[0], res.Source)
			if err := compose.Up(ctx(), files); err != nil {
				return err
			}
			a.printf("started %s (project %s)\n", args[0], res.Env.Project)
			if res.Env.SSHPort != "" {
				a.printf("connect: %s ssh %s  (port %s)\n", a.Identity.Name, args[0], res.Env.SSHPort)
			}
			if enableGDB {
				if byProj, err := docker.RunningByProject(ctx()); err == nil {
					if ctrs := byProj[res.Env.Project]; len(ctrs) > 0 {
						if ctr := docker.PickServiceContainer(ctrs); ctr != nil {
							if port, perr := docker.HostPort(ctx(), ctr.Name, "1234"); perr == nil {
								a.printf("gdb stub: 127.0.0.1:%s  (connect: %s gdb %s)\n", port, a.Identity.Name, args[0])
							}
						}
					}
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&kvm, "kvm", "", "true|false; default auto-detects /dev/kvm + kvm overlay")
	cmd.Flags().StringVar(&kernelSpec, "kernel", "", "external v2 Kernel Bundle (local host directory or OCI image ref; overrides guest kernel without rebuilding rootfs)")
	cmd.Flags().StringVar(&cmdline, "cmdline", "", "extra kernel command line parameters appended at boot (e.g. 'nokaslr')")
	cmd.Flags().BoolVar(&gdb, "gdb", false, "enable QEMU GDB stub on a non-conflicting ephemeral localhost port")
	cmd.Flags().BoolVar(&gdbWait, "gdb-wait", false, "implies --gdb and pauses guest CPU at boot (-S) until GDB attaches")
	cmd.Flags().BoolVar(&reset, "reset", false, "wipe writable disk before booting")
	_ = cmd.RegisterFlagCompletionFunc("kvm", kvmFlagCompletion)
	return cmd
}

// startCmd starts existing stopped containers of an environment verbatim
// without recreating them, preserving container-level overrides (--kernel,
// --cmdline, --gdb) and writable disk state saved across `dqd stop`.
func (a *App) startCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "start <env>",
		Short:             "Start a stopped environment without recreating containers",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.envCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := a.Resolver.Resolve(args[0])
			if err != nil {
				return err
			}
			if !res.Env.HasCompose {
				return fmt.Errorf("missing compose file: %s/docker-compose.yml", args[0])
			}
			c := ctx()
			ctrs, err := findProjectContainers(c, res.Env.Project, true)
			if err != nil {
				return err
			}
			if len(ctrs) == 0 {
				return fmt.Errorf("%s has no existing containers (project %q); create and start it with `%s up %s`",
					args[0], res.Env.Project, a.Identity.Name, args[0])
			}
			if err := compose.Start(c, compose.Files{Dir: res.Dir}); err != nil {
				return err
			}
			a.printf("started %s (project %s)\n", args[0], res.Env.Project)
			if res.Env.SSHPort != "" {
				a.printf("connect: %s ssh %s  (port %s)\n", a.Identity.Name, args[0], res.Env.SSHPort)
			}
			if stateDir, serr := dqdpaths.StateDir(res.Env.Project); serr == nil {
				if st, lerr := loadRuntimeState(stateDir); lerr == nil && st.GDB {
					if byProj, perr := docker.RunningByProject(c); perr == nil {
						if running := byProj[res.Env.Project]; len(running) > 0 {
							if ctr := docker.PickServiceContainer(running); ctr != nil {
								if port, herr := docker.HostPort(c, ctr.Name, "1234"); herr == nil {
									a.printf("gdb stub: 127.0.0.1:%s  (connect: %s gdb %s)\n", port, a.Identity.Name, args[0])
								}
							}
						}
					}
				}
			}
			return nil
		},
	}
}

// stopCmd stops an environment's containers without removing them or deleting
// writable disk state, so it can be resumed later via `dqd start` and remains
// visible in `dqd ps -a`.
func (a *App) stopCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "stop <env>",
		Short:             "Stop an environment while preserving containers and disk state",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.envCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := a.Resolver.Resolve(args[0])
			if err != nil {
				return err
			}
			if !res.Env.HasCompose {
				return fmt.Errorf("missing compose file: %s/docker-compose.yml", args[0])
			}
			if err := compose.Stop(ctx(), compose.Files{Dir: res.Dir}); err != nil {
				return err
			}
			a.printf("stopped %s (project %s)\n", args[0], res.Env.Project)
			a.printf("resume: %s start %s  (destroy: %s down %s)\n", a.Identity.Name, args[0], a.Identity.Name, args[0])
			return nil
		},
	}
}

// downCmd stops and removes an environment, and destroys its active writable
// disk state (matching v1 `docker compose down` destroy semantics while
// preserving explicitly saved named snapshots under snapshots/).
func (a *App) downCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "down <env>",
		Short:             "Stop, remove an environment, and destroy its active writable disk state",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.envCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := a.Resolver.Resolve(args[0])
			if err != nil {
				return err
			}
			if !res.Env.HasCompose {
				return fmt.Errorf("missing compose file: %s/docker-compose.yml", args[0])
			}
			// parity with bin/dqd: down uses the base compose file only
			if err := compose.Down(ctx(), compose.Files{Dir: res.Dir}); err != nil {
				return err
			}
			if stateDir, serr := dqdpaths.StateDir(res.Env.Project); serr == nil {
				if _, werr := wipeActiveState(stateDir); werr != nil {
					return fmt.Errorf("clean active state for %s: %w", args[0], werr)
				}
			}
			return nil
		},
	}
}

// kvmFiles computes the compose file set with the kvm overlay flag.
func kvmFiles(kvm string, res *resolve.Result) (compose.Files, error) {
	hasOverlay := compose.HasKVMOverlay(res.Dir)
	hasKvmDev := deviceExists("/dev/kvm")

	files := compose.Files{Dir: res.Dir}
	switch kvm {
	case "true":
		if !hasKvmDev {
			return files, fmt.Errorf("--kvm requested but /dev/kvm does not exist")
		}
		if !hasOverlay {
			return files, fmt.Errorf("missing kvm compose file: <env>/docker-compose.kvm.yml")
		}
		files.KVM = true
	case "false":
		// forced off
	default: // auto
		files.KVM = hasKvmDev && hasOverlay
	}
	return files, nil
}

func deviceExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
