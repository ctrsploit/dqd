package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/ctrsploit/dqd/cli/pkg/compose"
	"github.com/ctrsploit/dqd/cli/pkg/docker"
	"github.com/ctrsploit/dqd/cli/pkg/dqdpaths"
)

type v2UpOverrides struct {
	Service   string
	Services  []string // when len > 1, each service gets an isolated <StateDir>/<service> volume
	StateDir  string
	KernelDir string
	Cmdline   string
	EnableGDB bool
	GDBWait   bool
}

type runtimeState struct {
	KernelDir string `json:"kernel_dir,omitempty"`
	KernelRef string `json:"kernel_ref,omitempty"`
	Cmdline   string `json:"cmdline,omitempty"`
	GDB       bool   `json:"gdb,omitempty"`
	Service   string `json:"service,omitempty"`
}

// isLocalKernelSpec returns true when raw should be treated as a local host
// directory path rather than an OCI image reference: explicit path prefixes
// (/, ./, ../, ~/) or an existing directory on disk.
func isLocalKernelSpec(raw string) bool {
	if raw == "." || raw == ".." || raw == "~" ||
		strings.HasPrefix(raw, "/") ||
		strings.HasPrefix(raw, "./") ||
		strings.HasPrefix(raw, "../") ||
		strings.HasPrefix(raw, "~/") {
		return true
	}
	if fi, err := os.Stat(raw); err == nil && fi.IsDir() {
		return true
	}
	return false
}

// resolveKernelSpec extends resolveKernelSource with catalog short-name lookup
// (e.g. "ubuntu-24.04/6.8.0-142" or "kernel/ubuntu-24.04/6.8.0-142") so users
// can reference official kernel/ assets without typing full OCI image refs.
func (a *App) resolveKernelSpec(c context.Context, raw string, progressOut io.Writer) (hostDir string, imageRef string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", nil
	}
	if !isLocalKernelSpec(trimmed) && !strings.Contains(trimmed, ":") {
		// Check local $DQD_CACHE/kernels/<trimmed> first before catalog lookup.
		foundLocalCache := false
		if snapshotNameRE.MatchString(trimmed) {
			if cacheRoot, cerr := dqdpaths.KernelCacheDir(); cerr == nil {
				if _, serr := os.Stat(filepath.Join(cacheRoot, trimmed, "kernel-meta.json")); serr == nil {
					foundLocalCache = true
				}
			}
		}
		if !foundLocalCache {
			if cat, cerr := a.resolveCatalog(false); cerr == nil && cat != nil && cat.Index != nil {
				if ka := cat.Index.Kernel(trimmed); ka != nil && ka.Image != "" {
					trimmed = ka.Image
				}
			}
		}
	}
	return resolveKernelSource(c, trimmed, progressOut)
}

// resolveKernelSource resolves `--kernel <path|image>` into an absolute host
// Kernel Bundle directory ready for read-only bind-mounting into dqd-launch.
// Local paths are validated zero-copy in place; OCI image refs (either a
// standalone FROM-scratch Kernel Bundle image or any v2 VM image) are pulled if
// absent and atomically cached under $DQD_CACHE/kernels/img-<id>/.
func resolveKernelSource(c context.Context, raw string, progressOut io.Writer) (hostDir string, imageRef string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", nil
	}

	if isLocalKernelSpec(raw) {
		p, herr := expandTilde(raw)
		if herr != nil {
			return "", "", fmt.Errorf("--kernel: %w", herr)
		}
		abs, aerr := filepath.Abs(p)
		if aerr != nil {
			return "", "", fmt.Errorf("resolve --kernel path %q: %w", raw, aerr)
		}
		if _, serr := os.Stat(filepath.Join(abs, "kernel-meta.json")); serr != nil {
			return "", "", fmt.Errorf("--kernel directory %q missing kernel-meta.json: %w", abs, serr)
		}
		return abs, "", nil
	}

	// Named/cached Kernel Bundle short name under $DQD_CACHE/kernels/<raw>/.
	if snapshotNameRE.MatchString(raw) {
		if cacheRoot, cerr := dqdpaths.KernelCacheDir(); cerr == nil {
			cand := filepath.Join(cacheRoot, raw)
			if _, serr := os.Stat(filepath.Join(cand, "kernel-meta.json")); serr == nil {
				return cand, "", nil
			}
		}
	}

	// OCI image ref path: check local daemon first, pull on miss.
	imgID, err := docker.ImageID(c, raw)
	if err != nil {
		if progressOut != nil {
			fmt.Fprintf(progressOut, "# pulling kernel image %s\n", raw)
		}
		if perr := docker.PullImage(c, raw, progressOut, progressOut); perr != nil {
			return "", "", fmt.Errorf("pull kernel image %q: %w", raw, perr)
		}
		imgID, err = docker.ImageID(c, raw)
		if err != nil {
			return "", "", fmt.Errorf("inspect pulled kernel image %q: %w", raw, err)
		}
	}

	cacheRoot, err := dqdpaths.KernelCacheDir()
	if err != nil {
		return "", "", fmt.Errorf("resolve kernel cache dir: %w", err)
	}
	hexID := strings.TrimPrefix(imgID, "sha256:")
	if len(hexID) > 16 {
		hexID = hexID[:16]
	}
	cacheDir := filepath.Join(cacheRoot, "img-"+hexID)
	if _, err := os.Stat(filepath.Join(cacheDir, "kernel-meta.json")); err == nil {
		return cacheDir, raw, nil
	}

	if err := os.MkdirAll(cacheRoot, 0o755); err != nil {
		return "", "", fmt.Errorf("mkdir kernel cache dir: %w", err)
	}
	ctrID, err := docker.CreateContainer(c, raw)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = docker.RemoveContainer(context.Background(), ctrID) }()

	// Support:
	//   1. Full v2 VM images (/dqd/vm-manifest.json -> /dqd/<kernel.dir>/)
	//   2. Standalone Kernel Bundle OCI images:
	//      - versioned layout: /dqd/kernel/<kver>/kernel-meta.json
	//      - legacy v0.2.0 flat layout: /dqd/kernel/kernel-meta.json
	var srcInCtr string
	isFullVMImage := false
	if mfBytes, merr := docker.ReadFile(c, ctrID, "/dqd/vm-manifest.json"); merr == nil {
		var mf manifestKernelRef
		if jerr := json.Unmarshal(mfBytes, &mf); jerr != nil || mf.Kernel.Dir == "" {
			return "", "", fmt.Errorf("kernel image %q has invalid /dqd/vm-manifest.json", raw)
		}
		srcInCtr = path.Join("/dqd", mf.Kernel.Dir) + "/."
		isFullVMImage = true
	} else {
		srcInCtr = "/dqd/kernel/."
	}

	tmpDir, err := os.MkdirTemp(cacheRoot, ".tmp-kernel-*")
	if err != nil {
		return "", "", fmt.Errorf("create temp kernel dir: %w", err)
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	if err := docker.CopyFrom(c, ctrID, srcInCtr, tmpDir); err != nil {
		if !isFullVMImage {
			return "", "", fmt.Errorf("image %q is not a v2 Kernel Bundle (missing /dqd/kernel/[<version>/]kernel-meta.json and /dqd/vm-manifest.json): %w", raw, err)
		}
		return "", "", fmt.Errorf("extract kernel bundle from %q: %w", raw, err)
	}
	extractedDir, err := findExtractedKernelBundleDir(tmpDir)
	if err != nil {
		return "", "", fmt.Errorf("extracted kernel image %q: %w", raw, err)
	}
	if err := os.Chmod(extractedDir, 0o755); err != nil {
		return "", "", err
	}
	if err := os.Rename(extractedDir, cacheDir); err != nil {
		// Handle concurrent extraction racing on the same immutable image ID.
		if _, serr := os.Stat(filepath.Join(cacheDir, "kernel-meta.json")); serr == nil {
			return cacheDir, raw, nil
		}
		return "", "", fmt.Errorf("commit kernel cache %s: %w", cacheDir, err)
	}
	if extractedDir == tmpDir {
		cleanupTmp = false
	}
	return cacheDir, raw, nil
}

// findExtractedKernelBundleDir locates the directory containing kernel-meta.json
// inside an extracted /dqd/kernel/. tree, supporting both the legacy flat layout
// (<root>/kernel-meta.json) and the versioned layout (<root>/<kver>/kernel-meta.json).
func findExtractedKernelBundleDir(root string) (string, error) {
	if fi, err := os.Stat(filepath.Join(root, "kernel-meta.json")); err == nil && !fi.IsDir() {
		return root, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", fmt.Errorf("read extracted kernel dir: %w", err)
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	sort.Strings(dirs)
	for _, d := range dirs {
		cand := filepath.Join(root, d)
		if fi, err := os.Stat(filepath.Join(cand, "kernel-meta.json")); err == nil && !fi.IsDir() {
			return cand, nil
		}
	}
	return "", fmt.Errorf("missing kernel-meta.json under %s", root)
}

var snapshotNameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

func primaryServiceName(services []string) string {
	for _, s := range services {
		if s == "vm" {
			return "vm"
		}
	}
	if len(services) > 0 && services[0] != "" {
		return services[0]
	}
	return "vm"
}

func writeV2ComposeOverride(outPath string, opts v2UpOverrides) error {
	primary := opts.Service
	if primary == "" {
		primary = primaryServiceName(opts.Services)
	}
	svcs := opts.Services
	if len(svcs) == 0 {
		svcs = []string{primary}
	}
	multiSvc := len(svcs) > 1

	servicesMap := make(map[string]any, len(svcs))
	for _, svcName := range svcs {
		svcStateDir := opts.StateDir
		if multiSvc {
			svcStateDir = filepath.Join(opts.StateDir, svcName)
			if err := os.MkdirAll(svcStateDir, 0o755); err != nil {
				return fmt.Errorf("mkdir service state dir %s: %w", svcStateDir, err)
			}
		}
		env := []string{
			"DQD_WORKDIR=/dqd-state",
		}
		vols := []string{
			svcStateDir + ":/dqd-state",
		}
		if opts.KernelDir != "" {
			vols = append(vols, opts.KernelDir+":/dqd-kernel-override:ro")
			env = append(env, "DQD_KERNEL_DIR=/dqd-kernel-override")
		}
		if opts.Cmdline != "" {
			env = append(env, "DQD_APPEND_CMDLINE="+opts.Cmdline)
		}

		ports := []string{"127.0.0.1::2222"}
		svcMap := map[string]any{
			"volumes":     vols,
			"environment": env,
			"ports":       ports,
		}
		if (opts.EnableGDB || opts.GDBWait) && (!multiSvc || svcName == primary) {
			env = append(env, "DQD_GDB=1")
			if opts.GDBWait {
				env = append(env, "DQD_GDB_WAIT=1")
			}
			svcMap["environment"] = env
			svcMap["ports"] = append(ports, "127.0.0.1::1234")
		}
		servicesMap[svcName] = svcMap
	}

	doc := map[string]any{
		"services": servicesMap,
	}
	data, err := yaml.Marshal(doc)
	if err != nil {
		return fmt.Errorf("marshal compose override: %w", err)
	}
	return os.WriteFile(outPath, data, 0o644)
}

func saveRuntimeState(stateDir string, st runtimeState) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(stateDir, "runtime-state.json"), append(b, '\n'), 0o644)
}

func loadRuntimeState(stateDir string) (*runtimeState, error) {
	b, err := os.ReadFile(filepath.Join(stateDir, "runtime-state.json"))
	if err != nil {
		return nil, err
	}
	var st runtimeState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func isStateDiskFile(name string) bool {
	if strings.HasPrefix(name, "dqd-root-rw.") {
		return true
	}
	if strings.HasPrefix(name, "dqd-data-") && strings.HasSuffix(name, ".qcow2") {
		return true
	}
	return false
}

// wipeStateDisks deletes writable root and seeded data overlay disks in stateDir
// (and in per-service subdirectories for multi-node clusters, skipping snapshots/).
func wipeStateDisks(stateDir string) (int, error) {
	wipeDir := func(dir string) (int, error) {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		removed := 0
		for _, e := range entries {
			if e.IsDir() || !isStateDiskFile(e.Name()) {
				continue
			}
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return removed, err
			}
			removed++
		}
		return removed, nil
	}

	entries, err := os.ReadDir(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	total, err := wipeDir(stateDir)
	if err != nil {
		return total, err
	}
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "snapshots" {
			continue
		}
		n, err := wipeDir(filepath.Join(stateDir, e.Name()))
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func isEphemeralStateFile(name string) bool {
	if isStateDiskFile(name) {
		return true
	}
	switch name {
	case "initrd.img", "seed.img", "network-config", "override.yml", "runtime-state.json":
		return true
	}
	return false
}

// wipeActiveState destroys active writable disks and ephemeral runtime/compose
// artifacts created under stateDir (and per-service subdirs), while preserving
// explicitly saved snapshots under stateDir/snapshots/. Empty service subdirs
// and an empty stateDir are pruned afterward.
func wipeActiveState(stateDir string) (int, error) {
	cleanDir := func(dir string) (int, error) {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		if err != nil {
			return 0, err
		}
		removed := 0
		for _, e := range entries {
			if e.IsDir() || !isEphemeralStateFile(e.Name()) {
				continue
			}
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return removed, err
			}
			removed++
		}
		return removed, nil
	}

	entries, err := os.ReadDir(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	total, err := cleanDir(stateDir)
	if err != nil {
		return total, err
	}
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "snapshots" {
			continue
		}
		subDir := filepath.Join(stateDir, e.Name())
		n, err := cleanDir(subDir)
		total += n
		if err != nil {
			return total, err
		}
		_ = os.Remove(subDir) // prune if empty; ignores non-empty
	}
	_ = os.Remove(stateDir) // prune if empty (keeps dir when snapshots/ remains)
	return total, nil
}

func listStateDiskFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			if isStateDiskFile(e.Name()) {
				out = append(out, e.Name())
			}
			continue
		}
		if e.Name() == "snapshots" {
			continue
		}
		subEntries, serr := os.ReadDir(filepath.Join(dir, e.Name()))
		if serr != nil {
			continue
		}
		for _, se := range subEntries {
			if !se.IsDir() && isStateDiskFile(se.Name()) {
				out = append(out, filepath.Join(e.Name(), se.Name()))
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

func copyFileAtomic(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	info, err := in.Stat()
	if err != nil {
		return err
	}

	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}

	// Sparse-aware copy: skip all-zero 64 KiB chunks with Seek so raw sparse
	// ext4 writable disks stay compact and snapshot/restore finishes in ms.
	buf := make([]byte, 64*1024)
	var copyErr error
	for {
		n, rerr := in.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if isAllZero(chunk) {
				if _, serr := out.Seek(int64(n), io.SeekCurrent); serr != nil {
					copyErr = serr
					break
				}
			} else {
				if _, werr := out.Write(chunk); werr != nil {
					copyErr = werr
					break
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			copyErr = rerr
			break
		}
	}
	if copyErr == nil {
		copyErr = out.Truncate(info.Size())
	}
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(tmp)
		return errors.Join(copyErr, closeErr)
	}
	return os.Rename(tmp, dst)
}

func isAllZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

func findProjectContainers(c context.Context, project string, all bool) ([]docker.Container, error) {
	ctrs, err := docker.PS(c, all)
	if err != nil {
		return nil, err
	}
	var matches []docker.Container
	for _, ctr := range ctrs {
		if ctr.Project == project {
			matches = append(matches, ctr)
		}
	}
	return matches, nil
}

// snapshotCmd manages named snapshots of a v2 environment's writable disks.
func (a *App) snapshotCmd() *cobra.Command {
	parent := &cobra.Command{
		Use:   "snapshot",
		Short: "Save, restore, list, or remove v2 writable disk snapshots",
	}

	var (
		noStart   bool
		noRestart bool
	)
	saveCmd := &cobra.Command{
		Use:               "save <env> <name>",
		Short:             "Save a snapshot of the environment's writable disk",
		Args:              cobra.ExactArgs(2),
		ValidArgsFunction: a.envCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			envArg, snapName := cleanEnvArg(args[0]), args[1]
			if !snapshotNameRE.MatchString(snapName) {
				return fmt.Errorf("invalid snapshot name %q (use [a-zA-Z0-9._-])", snapName)
			}
			res, err := a.Resolver.Resolve(envArg)
			if err != nil {
				return err
			}
			envName := displayEnvName(envArg, res.Env)
			stateDir, err := dqdpaths.StateDir(res.Env.Project)
			if err != nil {
				return err
			}
			c := ctx()
			ctrs, err := findProjectContainers(c, res.Env.Project, true)
			if err != nil {
				return err
			}
			var stopped []docker.Container
			for _, ctr := range ctrs {
				if ctr.State == "running" {
					if err := docker.StopContainer(c, ctr.Name); err != nil {
						return err
					}
					stopped = append(stopped, ctr)
				}
			}

			t0 := time.Now()
			count, err := saveDiskSnapshot(stateDir, snapName)
			if err != nil {
				return err
			}
			a.printf("saved snapshot %q for %s in %s (%d disk(s))\n", snapName, envName, time.Since(t0).Round(time.Millisecond), count)

			if !noStart && !noRestart && len(stopped) > 0 {
				if len(res.Env.Services) > 1 {
					if err := compose.Start(c, compose.Files{Dir: res.Dir}); err != nil {
						return err
					}
				} else {
					for _, ctr := range stopped {
						if err := docker.StartContainer(c, ctr.Name); err != nil {
							return err
						}
					}
				}
				if st, lerr := loadRuntimeState(stateDir); lerr == nil && st.GDB {
					a.printGDBHint(envName, res.Env.Project)
				}
			}
			return nil
		},
	}
	saveCmd.Flags().BoolVar(&noStart, "no-start", false, "leave the container stopped after saving the snapshot")
	saveCmd.Flags().BoolVar(&noRestart, "no-restart", false, "deprecated alias for --no-start")
	_ = saveCmd.Flags().MarkHidden("no-restart")

	var restoreNoStart bool
	restoreCmd := &cobra.Command{
		Use:               "restore <env> <name>",
		Short:             "Restore a saved writable disk snapshot",
		Args:              cobra.ExactArgs(2),
		ValidArgsFunction: a.snapshotArgsCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			envArg, snapName := cleanEnvArg(args[0]), args[1]
			if !snapshotNameRE.MatchString(snapName) {
				return fmt.Errorf("invalid snapshot name %q", snapName)
			}
			res, err := a.Resolver.Resolve(envArg)
			if err != nil {
				return err
			}
			envName := displayEnvName(envArg, res.Env)
			stateDir, err := dqdpaths.StateDir(res.Env.Project)
			if err != nil {
				return err
			}
			c := ctx()
			ctrs, err := findProjectContainers(c, res.Env.Project, true)
			if err != nil {
				return err
			}
			for _, ctr := range ctrs {
				if ctr.State == "running" {
					if err := docker.StopContainer(c, ctr.Name); err != nil {
						return err
					}
				}
			}

			t0 := time.Now()
			count, err := restoreDiskSnapshot(stateDir, snapName)
			if err != nil {
				return err
			}
			a.printf("restored snapshot %q for %s in %s (%d disk(s))\n", snapName, envName, time.Since(t0).Round(time.Millisecond), count)

			if !restoreNoStart && len(ctrs) > 0 {
				if len(res.Env.Services) > 1 {
					if err := compose.Start(c, compose.Files{Dir: res.Dir}); err != nil {
						return err
					}
					a.printf("restarted %s (project %s)\n", envName, res.Env.Project)
				} else {
					for _, ctr := range ctrs {
						if err := docker.StartContainer(c, ctr.Name); err != nil {
							return err
						}
						a.printf("restarted %s (%s)\n", envName, ctr.Name)
					}
				}
				if st, lerr := loadRuntimeState(stateDir); lerr == nil && st.GDB {
					a.printGDBHint(envName, res.Env.Project)
				}
			}
			return nil
		},
	}
	restoreCmd.Flags().BoolVar(&restoreNoStart, "no-start", false, "leave the container stopped after restoring the snapshot")

	var listJSON bool
	listCmd := &cobra.Command{
		Use:               "list <env>",
		Aliases:           []string{"ls"},
		Short:             "List saved snapshots for an environment",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.envCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := a.Resolver.Resolve(cleanEnvArg(args[0]))
			if err != nil {
				return err
			}
			stateDir, err := dqdpaths.StateDir(res.Env.Project)
			if err != nil {
				return err
			}
			snaps, err := listDiskSnapshots(stateDir)
			if err != nil {
				return err
			}
			if listJSON {
				if snaps == nil {
					snaps = []string{}
				}
				return writeJSON(a.Stdout, snaps)
			}
			for _, s := range snaps {
				a.printf("%s\n", s)
			}
			return nil
		},
	}
	listCmd.Flags().BoolVar(&listJSON, "json", false, "output snapshot names as JSON")

	rmCmd := &cobra.Command{
		Use:               "rm <env> <name>",
		Aliases:           []string{"remove"},
		Short:             "Delete a saved snapshot",
		Args:              cobra.ExactArgs(2),
		ValidArgsFunction: a.snapshotArgsCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			envArg, snapName := cleanEnvArg(args[0]), args[1]
			if !snapshotNameRE.MatchString(snapName) {
				return fmt.Errorf("invalid snapshot name %q", snapName)
			}
			res, err := a.Resolver.Resolve(envArg)
			if err != nil {
				return err
			}
			envName := displayEnvName(envArg, res.Env)
			stateDir, err := dqdpaths.StateDir(res.Env.Project)
			if err != nil {
				return err
			}
			snapDir := filepath.Join(stateDir, "snapshots", snapName)
			if _, err := os.Stat(snapDir); errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("snapshot %q not found for %s", snapName, envName)
			}
			if err := os.RemoveAll(snapDir); err != nil {
				return err
			}
			a.printf("removed snapshot %q for %s\n", snapName, envName)
			return nil
		},
	}

	parent.AddCommand(saveCmd, restoreCmd, listCmd, rmCmd)
	return parent
}

func saveDiskSnapshot(stateDir, snapName string) (int, error) {
	disks, err := listStateDiskFiles(stateDir)
	if err != nil {
		return 0, fmt.Errorf("read state dir %s: %w", stateDir, err)
	}
	if len(disks) == 0 {
		return 0, fmt.Errorf("no writable disk files found in %s (boot the environment with `up` first)", stateDir)
	}
	snapDir := filepath.Join(stateDir, "snapshots", snapName)
	if err := os.RemoveAll(snapDir); err != nil {
		return 0, err
	}
	if err := os.MkdirAll(snapDir, 0o755); err != nil {
		return 0, err
	}
	for _, name := range disks {
		dst := filepath.Join(snapDir, name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return 0, fmt.Errorf("mkdir snapshot dir for %s: %w", name, err)
		}
		if err := copyFileAtomic(filepath.Join(stateDir, name), dst); err != nil {
			return 0, fmt.Errorf("copy %s: %w", name, err)
		}
	}
	return len(disks), nil
}

func restoreDiskSnapshot(stateDir, snapName string) (int, error) {
	snapDir := filepath.Join(stateDir, "snapshots", snapName)
	disks, err := listStateDiskFiles(snapDir)
	if err != nil {
		return 0, fmt.Errorf("snapshot %q not found: %w", snapName, err)
	}
	if len(disks) == 0 {
		return 0, fmt.Errorf("snapshot %q contains no disk files", snapName)
	}
	if _, err := wipeStateDisks(stateDir); err != nil {
		return 0, err
	}
	for _, name := range disks {
		dst := filepath.Join(stateDir, name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return 0, fmt.Errorf("mkdir restore dir for %s: %w", name, err)
		}
		if err := copyFileAtomic(filepath.Join(snapDir, name), dst); err != nil {
			return 0, fmt.Errorf("restore %s: %w", name, err)
		}
	}
	return len(disks), nil
}

func listDiskSnapshots(stateDir string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(stateDir, "snapshots"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// gdbCmd attaches host gdb to a running v2 environment's QEMU GDB stub,
// resolving vmlinux automatically from --kernel-dir or cached container debug layer.
func (a *App) gdbCmd() *cobra.Command {
	var (
		vmlinuxPath string
		printCmd    bool
	)
	cmd := &cobra.Command{
		Use:               "gdb <env>",
		Short:             "Attach host gdb to a v2 VM's QEMU GDB stub",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.envCompletion,
		RunE: func(cmd *cobra.Command, args []string) error {
			envArg := cleanEnvArg(args[0])
			res, err := a.Resolver.Resolve(envArg)
			if err != nil {
				return err
			}
			envName := displayEnvName(envArg, res.Env)
			c := ctx()
			byProject, err := docker.RunningByProject(c)
			if err != nil {
				return err
			}
			ctr, clusterPath := a.pickContainer(byProject, res.Env)
			if ctr == nil {
				startTarget := envName
				if clusterPath != "" {
					startTarget = clusterPath
				}
				return fmt.Errorf("%s is not running (start with `%s up --gdb %s`)", envName, a.Identity.Name, startTarget)
			}
			port, err := docker.HostPort(c, ctr.Name, "1234")
			if err != nil {
				startTarget := envName
				if clusterPath != "" {
					startTarget = clusterPath
				}
				return fmt.Errorf("%s has no published GDB port 1234 (start with `%s up --gdb %s`)", envName, a.Identity.Name, startTarget)
			}

			resolvedVmlinux := vmlinuxPath
			if resolvedVmlinux == "" {
				stateProject := res.Env.Project
				if clusterPath != "" {
					if cres, cerr := a.Resolver.Resolve(clusterPath); cerr == nil && cres.Env != nil {
						stateProject = cres.Env.Project
					}
				}
				stateDir, _ := dqdpaths.StateDir(stateProject)
				resolvedVmlinux, err = resolveHostVmlinux(c, ctr.Name, stateDir)
				if err != nil {
					a.eprintf("# warning: could not resolve vmlinux automatically: %v\n", err)
				}
			}

			gdbArgs := []string{"-ex", fmt.Sprintf("target remote 127.0.0.1:%s", port)}
			if resolvedVmlinux != "" {
				gdbArgs = append(gdbArgs, resolvedVmlinux)
			}
			if printCmd {
				if resolvedVmlinux != "" {
					a.printf("gdb -ex \"target remote 127.0.0.1:%s\" %s\n", port, resolvedVmlinux)
				} else {
					a.printf("gdb -ex \"target remote 127.0.0.1:%s\"\n", port)
				}
				return nil
			}

			gdbBin, err := exec.LookPath("gdb")
			if err != nil {
				return fmt.Errorf("gdb not found in PATH: %w", err)
			}
			gcmd := exec.CommandContext(c, gdbBin, gdbArgs...)
			gcmd.Stdin = a.Stdin
			gcmd.Stdout = a.Stdout
			gcmd.Stderr = a.Stderr
			return gcmd.Run()
		},
	}
	cmd.Flags().StringVar(&vmlinuxPath, "vmlinux", "", "explicit host path to vmlinux debug binary")
	cmd.Flags().BoolVar(&printCmd, "print-cmd", false, "print the gdb command and resolved vmlinux path without launching gdb")
	return cmd
}

type manifestKernelRef struct {
	Kernel struct {
		Dir string `json:"dir"`
	} `json:"kernel"`
}

type kernelDebugMeta struct {
	Version string `json:"version"`
	Debug   *struct {
		Vmlinux       string `json:"vmlinux"`
		VmlinuxSHA256 string `json:"vmlinux_sha256"`
	} `json:"debug"`
}

// resolveHostVmlinux locates vmlinux on the host: first from a mounted
// --kernel-dir recorded in runtime-state.json, then by extracting and caching
// the container's /dqd/<kernel.dir>/<debug.vmlinux> into $DQD_CACHE/kernels/.
func resolveHostVmlinux(c context.Context, container, stateDir string) (string, error) {
	if stateDir != "" {
		if st, err := loadRuntimeState(stateDir); err == nil && st.KernelDir != "" {
			cand := filepath.Join(st.KernelDir, "debug", "vmlinux")
			if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
				return cand, nil
			}
			return "", fmt.Errorf("override kernel %s has no debug/vmlinux asset", st.KernelDir)
		}
	}

	mBytes, err := docker.ReadFile(c, container, "/dqd/vm-manifest.json")
	if err != nil {
		return "", err
	}
	var mf manifestKernelRef
	if err := json.Unmarshal(mBytes, &mf); err != nil {
		return "", err
	}
	if mf.Kernel.Dir == "" {
		return "", errors.New("manifest missing kernel.dir")
	}

	kMetaPath := path.Join("/dqd", mf.Kernel.Dir, "kernel-meta.json")
	kBytes, err := docker.ReadFile(c, container, kMetaPath)
	if err != nil {
		return "", err
	}
	var km kernelDebugMeta
	if err := json.Unmarshal(kBytes, &km); err != nil {
		return "", err
	}
	if km.Debug == nil || km.Debug.Vmlinux == "" {
		return "", fmt.Errorf("kernel %s has no debug.vmlinux asset", km.Version)
	}

	shaHex := strings.TrimPrefix(km.Debug.VmlinuxSHA256, "sha256:")
	shortSHA := shaHex
	if len(shortSHA) > 12 {
		shortSHA = shortSHA[:12]
	}
	cacheRoot, err := dqdpaths.KernelCacheDir()
	if err != nil {
		return "", err
	}
	dstDir := filepath.Join(cacheRoot, km.Version+"-"+shortSHA)
	dstPath := filepath.Join(dstDir, "vmlinux")
	if km.Debug.VmlinuxSHA256 != "" && fileSHA256Matches(dstPath, km.Debug.VmlinuxSHA256) {
		return dstPath, nil
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return "", err
	}
	ctrVmlinux := path.Join("/dqd", mf.Kernel.Dir, km.Debug.Vmlinux)
	if err := docker.CopyFrom(c, container, ctrVmlinux, dstPath); err != nil {
		return "", err
	}
	return dstPath, nil
}

func fileSHA256Matches(p, want string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	return "sha256:"+hex.EncodeToString(h.Sum(nil)) == want
}
