package cli

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ctrsploit/dqd/cli/pkg/dqdpaths"
)

// envCompletion completes <env> arguments from the embedded catalog
// (offline, instant). Wired into every command that takes an
// environment path; later positional arguments disable file completion too.
func (a *App) envCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) != 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ix, _, _ := a.offlineIndex()
	if ix == nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	prefix := strings.TrimPrefix(toComplete, "./")
	var candidates []string
	for _, e := range ix.Envs {
		if strings.HasPrefix(e.Path, prefix) {
			candidates = append(candidates, e.Path)
		}
	}
	return candidates, cobra.ShellCompDirectiveNoFileComp
}

// envOrComponentCompletion completes top-level component names (e.g. "ubuntu",
// "docker") as well as full environment paths for prefix-based commands
// (`list`, `ps`).
func (a *App) envOrComponentCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) != 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ix, _, _ := a.offlineIndex()
	if ix == nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	prefix := strings.TrimPrefix(toComplete, "./")
	seen := make(map[string]bool)
	var candidates []string
	if !strings.Contains(prefix, "/") {
		for _, e := range ix.Envs {
			g := topSegment(e.Path)
			if !seen[g] && strings.HasPrefix(g, prefix) {
				seen[g] = true
				candidates = append(candidates, g)
			}
		}
	}
	for _, e := range ix.Envs {
		if strings.HasPrefix(e.Path, prefix) && !seen[e.Path] {
			seen[e.Path] = true
			candidates = append(candidates, e.Path)
		}
	}
	return candidates, cobra.ShellCompDirectiveNoFileComp
}

// snapshotArgsCompletion completes <env> for arg 0 and existing snapshot names
// for arg 1 on `snapshot restore` and `snapshot rm`.
func (a *App) snapshotArgsCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) == 0 {
		return a.envCompletion(cmd, args, toComplete)
	}
	if len(args) != 1 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	envArg := cleanEnvArg(args[0])
	project := ""
	if ix, _, _ := a.offlineIndex(); ix != nil {
		if e := ix.Env(envArg); e != nil {
			project = e.Project
		}
	}
	if project == "" && a.Resolver != nil {
		if fi, serr := os.Stat(envArg); serr == nil && fi.IsDir() {
			if res, err := a.Resolver.Resolve(envArg); err == nil && res.Env != nil {
				project = res.Env.Project
			}
		}
	}
	if project == "" {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	stateDir, err := dqdpaths.StateDir(project)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	snaps, err := listDiskSnapshots(stateDir)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []string
	for _, s := range snaps {
		if strings.HasPrefix(s, toComplete) {
			out = append(out, s)
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// cachedKernelNames returns sorted names of Kernel Bundles present under
// $DQD_CACHE/kernels (each containing kernel-meta.json).
func cachedKernelNames() []string {
	root, err := dqdpaths.KernelCacheDir()
	if err != nil {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if _, serr := os.Stat(filepath.Join(root, e.Name(), "kernel-meta.json")); serr == nil {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names
}

// kernelFlagCompletion completes cached/named Kernel Bundle short names while
// still permitting local directory path completion.
func (a *App) kernelFlagCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	var out []string
	for _, n := range cachedKernelNames() {
		if strings.HasPrefix(n, toComplete) {
			out = append(out, n)
		}
	}
	return out, cobra.ShellCompDirectiveDefault
}

// kernelNameCompletion completes cached/named Kernel Bundle names for
// `dqd kernel inspect|rm|pack`.
func (a *App) kernelNameCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) != 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []string
	for _, n := range cachedKernelNames() {
		if strings.HasPrefix(n, toComplete) {
			out = append(out, n)
		}
	}
	return out, cobra.ShellCompDirectiveDefault
}

// scpCompletion completes `<env>:` targets alongside local file paths.
func (a *App) scpCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) >= 2 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	if strings.Contains(toComplete, ":") {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	// If the first argument was already remote (<env>:<path>), complete local files only.
	if len(args) == 1 && strings.Contains(args[0], ":") {
		return nil, cobra.ShellCompDirectiveDefault
	}
	ix, _, _ := a.offlineIndex()
	if ix == nil {
		return nil, cobra.ShellCompDirectiveDefault
	}
	var candidates []string
	for _, e := range ix.Envs {
		if !e.HasCompose {
			continue
		}
		if strings.HasPrefix(e.Path, toComplete) {
			candidates = append(candidates, e.Path+":")
		}
	}
	return candidates, cobra.ShellCompDirectiveNoSpace | cobra.ShellCompDirectiveDefault
}

// kvmFlagCompletion completes the --kvm flag values.
func kvmFlagCompletion(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	return []string{"true", "false"}, cobra.ShellCompDirectiveNoFileComp
}
