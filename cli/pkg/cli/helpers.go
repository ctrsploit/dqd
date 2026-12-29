package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/ctrsploit/dqd/cli/pkg/catalog"
	"github.com/ctrsploit/dqd/cli/pkg/docker"
	"github.com/ctrsploit/dqd/cli/pkg/resolve"
)

// cleanEnvArg strips trailing slashes from an environment path or prefix
// argument while preserving a literal "/" input.
func cleanEnvArg(arg string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(arg), "/")
	if trimmed == "" && strings.Contains(arg, "/") {
		return "/"
	}
	return trimmed
}

func (a *App) cliName() string {
	if a != nil && a.Identity.Name != "" {
		return a.Identity.Name
	}
	return "dqd"
}

// displayEnvName returns the canonical environment path for user-facing output.
func displayEnvName(rawArg string, e *catalog.Env) string {
	if e != nil && e.Path != "" && e.Path != "." {
		return e.Path
	}
	return cleanEnvArg(rawArg)
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func groupByProject(containers []docker.Container) map[string][]docker.Container {
	m := make(map[string][]docker.Container)
	for _, c := range containers {
		if c.Project != "" {
			m[c.Project] = append(m[c.Project], c)
		}
	}
	return m
}

// pickContainer locates a container for an environment from any project map
// (running-only or all containers including stopped). For cluster members
// started via the parent cluster project, it falls back to matching the
// member's service inside the parent cluster project.
func (a *App) pickContainer(byProject map[string][]docker.Container, e *catalog.Env) (*docker.Container, string) {
	if pick := docker.PickServiceContainer(byProject[e.Project]); pick != nil {
		return pick, ""
	}
	clusterPath := a.resolveClusterParent(e)
	if clusterPath != "" && a.Resolver != nil {
		if clusterRes, err := a.Resolver.Resolve(clusterPath); err == nil && clusterRes.Env != nil {
			svc := ""
			if len(e.Services) > 0 {
				svc = e.Services[0]
			}
			if pick := docker.PickNamedService(byProject[clusterRes.Env.Project], svc); pick != nil {
				return pick, clusterPath
			}
		}
	}
	return nil, clusterPath
}

// resolveClusterParent returns the parent cluster path for a member environment
// (e.g. .../cluster for .../cluster/master), checking both embedded catalog
// metadata and local repo parent compose includes.
func (a *App) resolveClusterParent(e *catalog.Env) string {
	if e == nil {
		return ""
	}
	clusterPath := e.Cluster
	if clusterPath == "" {
		if ix, _, _ := a.offlineIndex(); ix != nil {
			if indexed := ix.Env(e.Path); indexed != nil {
				clusterPath = indexed.Cluster
			}
		}
	}
	if clusterPath == "" && a.Resolver != nil {
		if ix := a.Resolver.Index(); ix != nil {
			if indexed := ix.Env(e.Path); indexed != nil {
				clusterPath = indexed.Cluster
			}
		}
	}
	if clusterPath == "" && e.Path != "" && a.Resolver != nil {
		parent := filepath.ToSlash(filepath.Dir(e.Path))
		if parent != "." && parent != "/" && parent != e.Path {
			if parentRes, err := a.Resolver.Resolve(parent); err == nil && parentRes.Env != nil {
				for _, inc := range parentRes.Env.Includes {
					if inc == e.Path {
						clusterPath = parent
						break
					}
				}
			}
		}
	}
	return clusterPath
}

func (a *App) requireComposeEnv(res *resolve.Result, op string) error {
	if res.Env.HasCompose {
		return nil
	}
	envName := displayEnvName("", res.Env)
	return fmt.Errorf("%s has no docker-compose.yml (build-only environment; cannot run `%s %s %s`)",
		envName, a.Identity.Name, op, envName)
}
