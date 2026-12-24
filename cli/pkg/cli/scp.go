package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ctrsploit/dqd/cli/pkg/agentclient"
	"github.com/ctrsploit/dqd/cli/pkg/catalog"
	"github.com/ctrsploit/dqd/cli/pkg/docker"
	"github.com/ctrsploit/dqd/cli/pkg/sshclient"
)

// splitRemote splits a scp-style <env>:<path> token. ok is true when
// token carries an environment spec (contains a ':'), matching scp's
// host:path convention — the environment id is everything before the
// first ':' and the remote path is everything after it. A token without
// a ':' is a local path.
func splitRemote(token string) (env, remotePath string, ok bool) {
	i := strings.IndexByte(token, ':')
	if i < 0 {
		return "", "", false
	}
	return token[:i], token[i+1:], true
}

// scpCmd copies files between the host and a running environment over
// the same native SSH connection `ssh` uses (SFTP subsystem). The
// interface mirrors scp: exactly one of <src> <dst> is written as
// <env>:<path>.
func (a *App) scpCmd() *cobra.Command {
	var recursive bool
	cmd := &cobra.Command{
		Use:   "scp <src> <dst>",
		Short: "Copy files to/from a running environment (remote side written as <env>:<path>)",
		Long: "Copy files between the host and a running environment over the same\n" +
			"native SSH connection `ssh` uses. Mark the environment side as\n" +
			"<env>:<path> — exactly one of <src> <dst> is remote, matching scp:\n" +
			"\n" +
			"  dqd scp ./file.txt ubuntu/24.04:/root/file.txt      (upload)\n" +
			"  dqd scp ubuntu/24.04:/root/file.txt ./file.txt      (download)\n" +
			"  dqd scp -r ./dir ubuntu/24.04:/root/dir             (directories)\n" +
			"\n" +
			"A relative remote path (no slash, e.g. ubuntu/24.04:file) resolves\n" +
			"against the login user's home directory on the VM. An empty remote\n" +
			"path (ubuntu/24.04:) is the home directory. Modes are preserved.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			srcEnv, srcPath, srcRemote := splitRemote(args[0])
			dstEnv, dstPath, dstRemote := splitRemote(args[1])
			if srcRemote == dstRemote {
				return fmt.Errorf("exactly one of <src> <dst> must be remote, written as <env>:<path> (e.g. %s scp ./file ubuntu/24.04:/root/file)", a.Identity.Name)
			}

			var envArg, remotePath, localPath string
			var upload bool
			if dstRemote {
				envArg, remotePath, localPath, upload = dstEnv, dstPath, args[0], true
			} else {
				envArg, remotePath, localPath, upload = srcEnv, srcPath, args[1], false
			}
			if remotePath == "" {
				remotePath = "." // <env>: with no path → home directory
			}

			res, err := a.Resolver.Resolve(envArg)
			if err != nil {
				return err
			}
			e := res.Env

			// Prefer dqd-agent virtio-serial file transfer when available; fall back
			// silently to SFTP over SSH when agent is disabled or unsupported.
			if os.Getenv("DQD_NO_AGENT") != "1" {
				if agentPort := a.liveAgentPort(e); agentPort != "" {
					acfg := agentclient.Config{
						Port:  agentPort,
						Token: os.Getenv("DQD_AGENT_TOKEN"),
					}
					var aerr error
					if upload {
						aerr = agentclient.Upload(ctx(), acfg, localPath, remotePath, recursive)
					} else {
						aerr = agentclient.Download(ctx(), acfg, remotePath, localPath, recursive)
					}
					if aerr == nil {
						return nil
					}
					if !errors.Is(aerr, agentclient.ErrUnavailable) {
						return aerr
					}
				}
			}

			port, err := a.liveSSHPort(envArg, e)
			if err != nil {
				return err
			}
			cfg := sshclient.Config{
				Port:     port,
				User:     e.SSHUser,
				Password: e.SSHPassword,
				KeyPEM:   a.KeyPEM(),
			}
			client, err := sshclient.Dial(cfg)
			if err != nil {
				return fmt.Errorf("%w (user %s, port %s; try `%s ready %s` if the VM is still booting)",
					err, e.SSHUser, port, a.Identity.Name, envArg)
			}
			defer client.Close()

			sftpClient, err := sshclient.SFTP(client)
			if err != nil {
				return fmt.Errorf("sftp subsystem unavailable on %s: %w", envArg, err)
			}
			defer sftpClient.Close()

			if upload {
				return sshclient.Upload(sftpClient, localPath, remotePath, recursive)
			}
			return sshclient.Download(sftpClient, remotePath, localPath, recursive)
		},
	}
	cmd.Flags().BoolVarP(&recursive, "recursive", "r", false, "copy directories recursively")
	return cmd
}

// pickRunningContainer locates the running container for an environment. For
// cluster member environments (e.g. .../cluster/master or .../cluster/worker)
// started via the parent cluster compose project, it falls back to matching
// the member's service inside the parent cluster project (handling both
// embedded index metadata and local repo checkouts where catalog.Inspect does
// not populate e.Cluster).
func (a *App) pickRunningContainer(byProject map[string][]docker.Container, e *catalog.Env) (*docker.Container, string) {
	if pick := docker.PickServiceContainer(byProject[e.Project]); pick != nil {
		return pick, ""
	}
	clusterPath := e.Cluster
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

// liveSSHPort finds the published SSH port of a running environment,
// with the same "not running" guidance the ssh command prints.
func (a *App) liveSSHPort(envArg string, e *catalog.Env) (string, error) {
	byProject, err := docker.RunningByProject(ctx())
	if err != nil {
		return "", err
	}
	pick, clusterPath := a.pickRunningContainer(byProject, e)
	if pick == nil {
		startTarget := envArg
		if clusterPath != "" {
			startTarget = clusterPath
		}
		return "", fmt.Errorf("%s is not running (project %q); start it with `%s up %s`",
			envArg, e.Project, a.Identity.Name, startTarget)
	}
	return docker.HostPort(ctx(), pick.Name, "22")
}

// liveAgentPort returns the published host port mapped to container 2222/tcp
// for dqd-agent, or "" when the container is not running or does not publish it.
func (a *App) liveAgentPort(e *catalog.Env) string {
	byProject, err := docker.RunningByProject(ctx())
	if err != nil {
		return ""
	}
	pick, _ := a.pickRunningContainer(byProject, e)
	if pick == nil {
		return ""
	}
	port, err := docker.HostPort(ctx(), pick.Name, "2222")
	if err != nil {
		return ""
	}
	return port
}
