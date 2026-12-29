// Package cli wires the environment engine commands together. The
// engine is brand-agnostic: the assembling binary supplies an Identity
// (name, remote default, state dirs, registry fallback and the embedded
// config snapshot) so downstream CLIs can reuse the command tree.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/ctrsploit/dqd/cli/pkg/catalog"
	"github.com/ctrsploit/dqd/cli/pkg/dqdpaths"
	"github.com/ctrsploit/dqd/cli/pkg/prefs"
	"github.com/ctrsploit/dqd/cli/pkg/remote"
	"github.com/ctrsploit/dqd/cli/pkg/resolve"
)

// Cobra command group IDs mirroring Docker CLI's three-tier structure.
const (
	groupCommon   = "common"
	groupManage   = "management"
	groupCommands = "commands"
)

// version is injected at build time (main sets it via SetVersion,
// sourced from -ldflags "-X main.version=...").
var version = "dev"

// SetVersion sets the CLI version string (called from main).
func SetVersion(v string) { version = v }

// Identity brands one build of the engine. The dqd binary fills it with
// dqd's defaults; downstream CLIs (e.g. a private dqd-pro) supply their
// own name, remote source, state directories and embedded snapshot.
type Identity struct {
	Name             string         // binary name in help/error prefixes, e.g. "dqd"
	Short            string         // cobra Short description
	Long             string         // cobra Long description
	RawBaseDefault   string         // DQD_RAW_BASE fallback (remote source)
	StateDirName     string         // ~/.cache and ~/.config subdirectory
	RegistryFallback string         // image prefix used when compose is absent
	Index            *catalog.Index // embedded catalog snapshot (content)
	Tree             *catalog.Tree  // embedded config snapshot (content)
}

// App carries the shared state of one CLI invocation.
type App struct {
	Identity     Identity
	Stdout       io.Writer
	Stderr       io.Writer
	Stdin        *os.File
	Resolver     *resolve.Resolver
	Remote       remote.Config
	Prefs        prefs.Prefs
	Tree         *catalog.Tree
	noUpdateFlag bool
}

// NewApp assembles the app from the identity's embedded snapshot,
// environment variables and persisted preferences.
func NewApp(id Identity) (*App, error) {
	dqdpaths.StateDirName = id.StateDirName
	app := &App{
		Identity: id,
		Stdout:   os.Stdout,
		Stderr:   os.Stderr,
		Stdin:    os.Stdin,
		Remote:   remote.ConfigFromEnv(id.RawBaseDefault),
		Prefs:    prefs.Load(),
		Tree:     id.Tree,
	}
	resolver, err := resolve.New(resolve.Options{
		CLIName:     id.Name,
		Index:       id.Index,
		Tree:        app.Tree,
		RemoteIndex: app.cachedRemoteIndex(),
		Remote:      &updateDecider{app: app},
	})
	if err != nil {
		return nil, err
	}
	app.Resolver = resolver
	return app, nil
}

// ctx returns a context canceled on SIGINT/SIGTERM.
func ctx() context.Context {
	c, _ := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	return c
}

func (a *App) printf(format string, args ...any) {
	fmt.Fprintf(a.Stdout, format, args...)
}

func (a *App) eprintf(format string, args ...any) {
	fmt.Fprintf(a.Stderr, format, args...)
}

// NewRootCmd constructs the grouped Cobra command tree for app.
func NewRootCmd(app *App) *cobra.Command {
	noUpdate := false
	root := &cobra.Command{
		Use:           app.Identity.Name,
		Short:         app.Identity.Short,
		Long:          app.Identity.Long,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(app.Stdout)
	root.SetErr(app.Stderr)
	root.PersistentFlags().BoolVar(&noUpdate, "no-update", false,
		"never contact the remote repository this run")

	// Flags are only parsed during Execute; apply --no-update from a
	// PersistentPreRun hook without clobbering persisted user preferences
	// (such as `update = "embedded"`).
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		app.noUpdateFlag = noUpdate
		return nil
	}

	// Preserve intentional command order within each group rather than
	// Cobra's alphabetical sorting so `dqd --help` reads like a quickstart.
	cobra.EnableCommandSorting = false
	root.AddGroup(
		&cobra.Group{ID: groupCommon, Title: "Common Commands:"},
		&cobra.Group{ID: groupManage, Title: "Management Commands:"},
		&cobra.Group{ID: groupCommands, Title: "Commands:"},
	)
	root.SetCompletionCommandGroupID(groupCommands)
	root.SetHelpCommandGroupID(groupCommands)

	addGrouped := func(groupID string, cmds ...*cobra.Command) {
		for _, sub := range cmds {
			sub.GroupID = groupID
			root.AddCommand(sub)
		}
	}

	addGrouped(groupCommon,
		app.listCmd(),
		app.upCmd(),
		app.readyCmd(),
		app.sshCmd(),
		app.scpCmd(),
		app.psCmd(),
		app.downCmd(),
	)
	addGrouped(groupManage,
		app.snapshotCmd(),
		app.kernelCmd(),
		app.builderCmd(),
	)
	addGrouped(groupCommands,
		app.infoCmd(),
		app.startCmd(),
		app.stopCmd(),
		app.logsCmd(),
		app.gdbCmd(),
		app.updateCmd(),
		app.versionCmd(),
	)

	return root
}

// Execute runs the CLI; it returns the process exit code.
func Execute(id Identity) int {
	app, err := NewApp(id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", id.Name, err)
		return 1
	}
	root := NewRootCmd(app)
	if err := root.Execute(); err != nil {
		var ec interface{ SilentExitCode() int }
		if errors.As(err, &ec) {
			return ec.SilentExitCode()
		}
		fmt.Fprintf(os.Stderr, "%s: %v\n", id.Name, err)
		return 1
	}
	return 0
}
