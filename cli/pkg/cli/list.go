package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ctrsploit/dqd/cli/pkg/catalog"
	"github.com/ctrsploit/dqd/cli/pkg/remote"
)

// listCmd lists environments. Default is a per-component summary
// (hundreds of entries as a full dump is too dense to scan); a prefix
// argument, filter flag (--v2, --search), or --all expands to the full
// grouped path list.
func (a *App) listCmd() *cobra.Command {
	var (
		useRemote bool
		all       bool
		onlyV2    bool
		search    string
		asJSON    bool
	)
	cmd := &cobra.Command{
		Use:               "list [prefix]",
		Aliases:           []string{"ls"},
		Short:             "List environments: component summary by default, full paths with a prefix or --all",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: a.envOrComponentCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			prefix := ""
			if len(args) == 1 {
				prefix = cleanEnvArg(args[0])
			}
			ix := a.Identity.Index
			if useRemote {
				var err error
				ix, err = remote.FetchIndex(a.Remote)
				if err != nil {
					return fmt.Errorf("--remote: %w", err)
				}
			}
			if ix == nil {
				return fmt.Errorf("no embedded snapshot in this build (run `make cli`)")
			}

			searchLower := strings.ToLower(strings.TrimSpace(search))
			filtered := filterEnvs(ix.Envs, prefix, onlyV2, searchLower)

			if asJSON {
				return writeJSON(a.Stdout, filtered)
			}
			if prefix == "" && !all && !onlyV2 && searchLower == "" {
				printSummary(a, ix)
				return nil
			}
			printFilteredEnvs(a, filtered)
			return nil
		},
	}
	cmd.Flags().BoolVar(&useRemote, "remote", false, "list from the remote repository catalog instead of the embedded snapshot")
	cmd.Flags().BoolVar(&all, "all", false, "print every environment instead of the component summary")
	cmd.Flags().BoolVar(&onlyV2, "v2", false, "show only Builder v2 environments")
	cmd.Flags().StringVar(&search, "search", "", "filter environments by case-insensitive substring (matches path or image)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output matching environments as JSON")
	return cmd
}

func filterEnvs(envs []catalog.Env, prefix string, onlyV2 bool, searchLower string) []catalog.Env {
	out := make([]catalog.Env, 0, len(envs))
	for _, e := range envs {
		if prefix != "" && e.Path != prefix && !hasDirPrefix(e.Path, prefix) {
			continue
		}
		if onlyV2 && e.EffectiveBuilderVersion() < 2 {
			continue
		}
		if searchLower != "" {
			if !strings.Contains(strings.ToLower(e.Path), searchLower) &&
				!strings.Contains(strings.ToLower(e.EnvImage), searchLower) &&
				!strings.Contains(strings.ToLower(e.Image), searchLower) {
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

// printSummary renders the per-component overview shown by default.
func printSummary(a *App, ix *catalog.Index) {
	counts := map[string]int{}
	var order []string
	for _, e := range ix.Envs {
		g := topSegment(e.Path)
		if _, ok := counts[g]; !ok {
			order = append(order, g)
		}
		counts[g]++
	}
	a.printf("%-24s %5s\n", "COMPONENT", "ENVS")
	for _, g := range order {
		a.printf("%-24s %5d\n", g, counts[g])
	}
	a.printf("\n%d environments in %d components\n", len(ix.Envs), len(order))
	a.printf("expand: %s list <component>   dump all: %s list --all   v2 only: %s list --v2\n",
		a.Identity.Name, a.Identity.Name, a.Identity.Name)
}

// printFilteredEnvs renders the grouped path list.
func printFilteredEnvs(a *App, envs []catalog.Env) {
	currentGroup := ""
	for _, e := range envs {
		group := topSegment(e.Path)
		if group != currentGroup {
			a.printf("\n[%s]\n", group)
			currentGroup = group
		}
		var tags []string
		if e.EffectiveBuilderVersion() >= 2 {
			tags = append(tags, "v2")
		}
		if !e.HasCompose {
			tags = append(tags, "build-only")
		}
		suffix := ""
		if len(tags) > 0 {
			suffix = " (" + strings.Join(tags, ", ") + ")"
		}
		a.printf("%s%s\n", e.Path, suffix)
	}
}

func topSegment(p string) string {
	for i := 0; i < len(p); i++ {
		if p[i] == '/' {
			return p[:i]
		}
	}
	return p
}

// hasDirPrefix reports whether p equals prefix or lies under it
// (the bash CLI's case "$env_dir" in "$prefix"|"$prefix"/* filter).
func hasDirPrefix(p, prefix string) bool {
	return len(p) > len(prefix)+1 && p[:len(prefix)] == prefix && p[len(prefix)] == '/'
}
