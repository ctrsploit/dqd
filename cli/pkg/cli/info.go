package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ctrsploit/dqd/cli/pkg/docker"
	"github.com/ctrsploit/dqd/cli/pkg/dqdpaths"
)

type envInfoJSON struct {
	Env            string        `json:"env"`
	Source         string        `json:"source"`
	Image          string        `json:"image,omitempty"`
	SSHAlias       string        `json:"ssh_alias,omitempty"`
	Version        string        `json:"version,omitempty"`
	BuilderVersion int           `json:"builder_version"`
	Project        string        `json:"project"`
	DQDImage       string        `json:"dqd_image,omitempty"`
	SSHPort        string        `json:"ssh_port,omitempty"`
	LiveSSHPort    string        `json:"live_ssh_port,omitempty"`
	LiveAgentPort  string        `json:"live_agent_port,omitempty"`
	LiveGDBPort    string        `json:"live_gdb_port,omitempty"`
	Services       []string      `json:"services,omitempty"`
	Cluster        string        `json:"cluster,omitempty"`
	Members        []string      `json:"members,omitempty"`
	HasCompose     bool          `json:"has_compose"`
	HasKVM         bool          `json:"has_kvm"`
	State          string        `json:"state"`
	Container      string        `json:"container,omitempty"`
	Status         string        `json:"status,omitempty"`
	Runtime        *runtimeState `json:"runtime,omitempty"`
	Snapshots      []string      `json:"snapshots,omitempty"`
}

// infoCmd shows an environment's catalog entry, live status (running or
// stopped, including cluster members), active v2 runtime overrides, and
// saved snapshots.
func (a *App) infoCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:               "info <env>",
		Short:             "Show image, project, ports, v2 overrides and live status of an environment",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.envCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := a.Resolver.Resolve(cleanEnvArg(args[0]))
			if err != nil {
				return err
			}
			e := res.Env
			envName := displayEnvName(args[0], e)

			image := e.Image
			if image == "" && e.EnvImage != "" && e.EnvVersion != "" {
				image = fmt.Sprintf("%s/%s:%s", a.Identity.RegistryFallback, e.EnvImage, e.EnvVersion)
			}

			out := envInfoJSON{
				Env:            envName,
				Source:         string(res.Source),
				Image:          e.EnvImage,
				Version:        e.EnvVersion,
				BuilderVersion: e.EffectiveBuilderVersion(),
				Project:        e.Project,
				DQDImage:       image,
				SSHPort:        e.SSHPort,
				Services:       e.Services,
				Cluster:        a.resolveClusterParent(e),
				Members:        e.Includes,
				HasCompose:     e.HasCompose,
				HasKVM:         e.HasKVM,
				State:          "not running",
			}
			if e.EnvImage != "" {
				out.SSHAlias = "dqd-" + e.EnvImage
			}

			// Inspect active v2 runtime overrides & saved snapshots.
			stateProject := e.Project
			if out.Cluster != "" {
				if cres, cerr := a.Resolver.Resolve(out.Cluster); cerr == nil && cres.Env != nil {
					stateProject = cres.Env.Project
				}
			}
			if stateDir, serr := dqdpaths.StateDir(stateProject); serr == nil {
				if st, lerr := loadRuntimeState(stateDir); lerr == nil {
					if st.KernelDir != "" || st.KernelRef != "" || st.Cmdline != "" || st.GDB {
						out.Runtime = st
					}
				}
				if snaps, lerr := listDiskSnapshots(stateDir); lerr == nil && len(snaps) > 0 {
					out.Snapshots = snaps
				}
			}

			// Query running AND stopped containers so stopped envs are clearly reported.
			c := ctx()
			if allCtrs, err := docker.PS(c, true); err == nil {
				byProject := groupByProject(allCtrs)
				if pick, _ := a.pickContainer(byProject, e); pick != nil {
					out.Container = pick.Name
					out.Status = pick.Status
					if pick.State == "running" {
						out.State = "running"
						if port, err := docker.HostPort(c, pick.Name, "22"); err == nil {
							out.LiveSSHPort = port
						}
						if port, err := docker.HostPort(c, pick.Name, "2222"); err == nil {
							out.LiveAgentPort = port
						}
						if port, err := docker.HostPort(c, pick.Name, "1234"); err == nil {
							out.LiveGDBPort = port
						}
					} else {
						out.State = "stopped"
					}
				}
			}

			if asJSON {
				return writeJSON(a.Stdout, out)
			}

			a.printf("env: %s\n", out.Env)
			a.printf("source: %s\n", out.Source)
			a.printf("image: %s\n", dash(out.Image))
			if out.SSHAlias != "" {
				a.printf("ssh alias: %s\n", out.SSHAlias)
			}
			a.printf("version: %s\n", dash(out.Version))
			a.printf("builder: v%d\n", out.BuilderVersion)
			a.printf("project: %s\n", out.Project)
			a.printf("%s image: %s\n", a.Identity.Name, dash(out.DQDImage))
			a.printf("ssh port: %s\n", dash(out.SSHPort))
			if len(out.Services) > 1 {
				a.printf("services: %v\n", out.Services)
			}
			if out.Cluster != "" {
				a.printf("cluster: %s\n", out.Cluster)
			}
			if len(out.Members) > 0 {
				a.printf("members: %s\n", strings.Join(out.Members, ", "))
			}
			a.printf("kvm overlay: %v\n", out.HasKVM)
			if out.Runtime != nil {
				if out.Runtime.KernelRef != "" {
					a.printf("kernel override: %s (%s)\n", out.Runtime.KernelRef, out.Runtime.KernelDir)
				} else if out.Runtime.KernelDir != "" {
					a.printf("kernel override: %s\n", out.Runtime.KernelDir)
				}
				if out.Runtime.Cmdline != "" {
					a.printf("cmdline override: %s\n", out.Runtime.Cmdline)
				}
				if out.Runtime.GDB {
					a.printf("gdb stub: enabled\n")
				}
			}
			if len(out.Snapshots) > 0 {
				a.printf("snapshots: %s\n", strings.Join(out.Snapshots, ", "))
			}

			switch out.State {
			case "running":
				details := []string{}
				if out.LiveSSHPort != "" {
					details = append(details, "ssh 127.0.0.1:"+out.LiveSSHPort)
				}
				if out.LiveAgentPort != "" {
					details = append(details, "agent 127.0.0.1:"+out.LiveAgentPort)
				}
				if out.LiveGDBPort != "" {
					details = append(details, "gdb 127.0.0.1:"+out.LiveGDBPort)
				}
				if len(details) > 0 {
					a.printf("status: running, %s (%s)\n", out.Status, strings.Join(details, ", "))
				} else {
					a.printf("status: running, %s\n", out.Status)
				}
			case "stopped":
				resumeTarget := out.Env
				if out.Cluster != "" {
					resumeTarget = out.Cluster
				}
				a.printf("status: stopped, %s (resume: %s start %s)\n", out.Status, a.Identity.Name, resumeTarget)
			default:
				a.printf("status: not running\n")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output environment info as JSON")
	return cmd
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
