package cli

import (
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/ctrsploit/dqd/cli/pkg/docker"
)

type psEntryJSON struct {
	Env        string             `json:"env"`
	Project    string             `json:"project"`
	Containers []psContainerJSON  `json:"containers"`
}

type psContainerJSON struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Image   string `json:"image"`
	State   string `json:"state"`
	Status  string `json:"status"`
	Ports   string `json:"ports"`
	Service string `json:"service,omitempty"`
}

// psCmd shows running environments (or all with -a). Unlike bin/dqd — which
// spawned one `docker compose ps` per environment — it queries the daemon
// once and joins containers to the catalog by compose project label.
func (a *App) psCmd() *cobra.Command {
	var (
		all    bool
		asJSON bool
	)
	cmd := &cobra.Command{
		Use:               "ps [prefix]",
		Short:             "Show running environments (use -a to include stopped)",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: a.envOrComponentCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			prefix := ""
			if len(args) == 1 {
				prefix = cleanEnvArg(args[0])
			}
			containers, err := docker.PS(ctx(), all)
			if err != nil {
				return err
			}
			ix := a.Identity.Index
			if ix == nil {
				return fmt.Errorf("no embedded snapshot in this build (run `make cli`)")
			}

			anyMatched := false
			shown := map[string]bool{}
			entries := make([]psEntryJSON, 0)
			for _, e := range ix.Envs {
				if prefix != "" && e.Path != prefix && !hasDirPrefix(e.Path, prefix) {
					continue
				}
				anyMatched = true
				if shown[e.Project] {
					continue
				}
				envContainers := containersForProject(containers, e.Project)
				if len(envContainers) == 0 {
					continue
				}
				shown[e.Project] = true
				entries = append(entries, toPSEntry(e.Path, e.Project, envContainers))
			}

			// Also allow querying a local/custom environment directory not in the embedded catalog.
			if !anyMatched && prefix != "" && a.Resolver != nil {
				if res, rerr := a.Resolver.Resolve(prefix); rerr == nil && res.Env != nil {
					anyMatched = true
					envContainers := containersForProject(containers, res.Env.Project)
					if len(envContainers) > 0 {
						entries = append(entries, toPSEntry(displayEnvName(prefix, res.Env), res.Env.Project, envContainers))
					}
				}
			}

			if !anyMatched {
				return fmt.Errorf("no matching environments for prefix %q", prefix)
			}
			if asJSON {
				return writeJSON(a.Stdout, entries)
			}
			if len(entries) == 0 {
				if all {
					a.printf("No %s environments.\n", a.Identity.Name)
				} else {
					a.printf("No running %s environments.\n", a.Identity.Name)
				}
				return nil
			}
			for _, entry := range entries {
				a.printEnvSection(entry.Env, entry.Containers)
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&all, "all", "a", false, "include stopped containers")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	return cmd
}

func toPSEntry(envPath, project string, ctrs []docker.Container) psEntryJSON {
	out := psEntryJSON{
		Env:        envPath,
		Project:    project,
		Containers: make([]psContainerJSON, 0, len(ctrs)),
	}
	for _, c := range ctrs {
		out.Containers = append(out.Containers, psContainerJSON{
			ID:      c.ID,
			Name:    c.Name,
			Image:   c.Image,
			State:   c.State,
			Status:  c.Status,
			Ports:   c.Ports,
			Service: c.Service,
		})
	}
	return out
}

func containersForProject(containers []docker.Container, project string) []docker.Container {
	var out []docker.Container
	for _, c := range containers {
		if c.Project == project {
			out = append(out, c)
		}
	}
	return out
}

func (a *App) printEnvSection(path string, containers []psContainerJSON) {
	a.printf("\n[%s]\n", path)
	var w io.Writer = a.Stdout
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	for _, c := range containers {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", c.Name, c.Image, c.Status, c.Ports)
	}
	_ = tw.Flush()
}
