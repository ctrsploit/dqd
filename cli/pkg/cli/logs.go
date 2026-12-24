package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ctrsploit/dqd/cli/pkg/docker"
)

// logsCmd streams QEMU serial console and runtime logs from an environment's
// container (running or stopped, including multi-node cluster members).
func (a *App) logsCmd() *cobra.Command {
	var (
		follow  bool
		tail    string
		service string
	)
	cmd := &cobra.Command{
		Use:               "logs <env>",
		Short:             "Show QEMU serial console and runtime logs of an environment",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.envCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := a.Resolver.Resolve(cleanEnvArg(args[0]))
			if err != nil {
				return err
			}
			e := res.Env
			envName := displayEnvName(args[0], e)

			c := ctx()
			allCtrs, err := docker.PS(c, true)
			if err != nil {
				return err
			}
			byProject := groupByProject(allCtrs)

			var pick *docker.Container
			var clusterPath string
			if service != "" {
				pick = docker.PickNamedService(byProject[e.Project], service)
				if pick == nil {
					return fmt.Errorf("service %q not found for %s (project %q)", service, envName, e.Project)
				}
			} else {
				pick, clusterPath = a.pickContainer(byProject, e)
			}
			if pick == nil {
				startTarget := envName
				if clusterPath != "" {
					startTarget = clusterPath
				}
				return fmt.Errorf("%s has no container (project %q); start it with `%s up %s`",
					envName, e.Project, a.cliName(), startTarget)
			}
			if service == "" && len(e.Services) > 1 {
				var others []string
				for _, s := range e.Services {
					if s != pick.Service {
						others = append(others, s)
					}
				}
				if len(others) > 0 {
					a.eprintf("# showing logs for service %q (other services: %s; pass --service <name>)\n",
						pick.Service, strings.Join(others, ", "))
				}
			}
			return docker.Logs(c, pick.Name, follow, tail, a.Stdout, a.Stderr)
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "follow log output")
	cmd.Flags().StringVarP(&tail, "tail", "n", "", "number of lines to show from the end of the logs (e.g. 100 or all)")
	cmd.Flags().StringVar(&service, "service", "", "compose service name for multi-node environments (e.g. master, worker)")
	return cmd
}
