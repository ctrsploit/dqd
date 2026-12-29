package cli

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/term"

	"github.com/ctrsploit/dqd/cli/pkg/catalog"
	"github.com/ctrsploit/dqd/cli/pkg/dqdpaths"
	"github.com/ctrsploit/dqd/cli/pkg/prefs"
	"github.com/ctrsploit/dqd/cli/pkg/remote"
)

// updateDecider implements resolve.RemoteDecider: it fetches the
// remote catalog (once per run, best effort), compares per-env
// compose hashes and — when they differ — either asks the user
// (TTY only) or applies the persisted policy.
type updateDecider struct {
	app         *App
	remoteIndex *catalog.Index
	fetched     bool
}

// Decide is called before the embedded snapshot is used.
func (d *updateDecider) Decide(e *catalog.Env) (string, *catalog.Env) {
	rix := d.index()
	if rix == nil {
		return "", nil
	}
	re := rix.Env(e.Path)
	if re == nil || re.ComposeHash == e.ComposeHash {
		return "", nil
	}

	switch d.app.Prefs.Update {
	case prefs.UpdateRemote:
		return d.fetch(re)
	case prefs.UpdateEmbedded:
		d.noticeStale(rix, e.Path)
		return "", nil
	}

	// prompt policy: never block non-interactive runs
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		d.noticeStale(rix, e.Path)
		return "", nil
	}
	var embeddedCommit string
	if ix := d.app.Identity.Index; ix != nil {
		embeddedCommit = ix.Commit
	}
	d.app.printf("remote config differs for %s (embedded %s, remote %s)\n",
		e.Path, shortCommit(embeddedCommit), remoteIndexLabel(rix))
	d.app.printf("[r] use remote this time  [e] keep embedded  [R] always remote  [E] always embedded: ")
	answer := readAnswer(d.app.Stdin)
	d.app.printf("\n")
	switch answer {
	case "r":
		return d.fetch(re)
	case "R":
		d.savePolicy(prefs.UpdateRemote)
		return d.fetch(re)
	case "E":
		d.savePolicy(prefs.UpdateEmbedded)
		return "", nil
	default: // "e" or anything unrecognized: safest is embedded
		return "", nil
	}
}

// MissingEnv is called when nothing local/cached/embedded matches.
func (d *updateDecider) MissingEnv(p string) (string, *catalog.Env) {
	if d.app.updatesDisabled() || d.app.Prefs.Update == prefs.UpdateEmbedded {
		return "", nil
	}
	rix := d.index()
	if rix == nil {
		return "", nil
	}
	re := rix.Env(p)
	if re == nil {
		return "", nil
	}
	d.app.eprintf("%s: %s is not in the embedded snapshot; fetching from remote\n", d.app.Identity.Name, p)
	return d.fetch(re)
}

// index lazily fetches the remote catalog once (revalidating with ETag and
// updating the local catalog cache); nil on any failure (offline, policy off)
// so the embedded snapshot remains the fallback.
func (d *updateDecider) index() *catalog.Index {
	if d.fetched {
		return d.remoteIndex
	}
	d.fetched = true
	if d.app.updatesDisabled() {
		return nil
	}
	out, err := d.app.fetchAndCacheRemoteCatalog(d.app.Remote, true)
	if err != nil {
		return nil
	}
	d.remoteIndex = out.Index
	return out.Index
}

// fetch downloads the env's files into the remote cache and returns
// the directory plus the remote index entry ("" on failure, with a
// notice).
func (d *updateDecider) fetch(re *catalog.Env) (string, *catalog.Env) {
	root, err := dqdpaths.RemoteCacheDir()
	if err != nil {
		return "", nil
	}
	if err := remote.FetchEnv(d.app.Remote, re, root); err != nil {
		d.app.eprintf("%s: fetching remote config for %s failed (%v); using embedded\n", d.app.Identity.Name, re.Path, err)
		return "", nil
	}
	return filepath.Join(root, filepath.FromSlash(re.Path)), re
}

func (d *updateDecider) noticeStale(rix *catalog.Index, path string) {
	d.app.eprintf("%s: remote config for %s differs from this binary's snapshot (remote %s); run `%s update` to switch\n",
		d.app.Identity.Name, path, remoteIndexLabel(rix), d.app.Identity.Name)
}

func (d *updateDecider) savePolicy(p string) {
	d.app.Prefs.Update = p
	if err := d.app.Prefs.Save(); err != nil {
		d.app.eprintf("%s: saving preference failed: %v\n", d.app.Identity.Name, err)
	}
}

// readAnswer reads a one-line answer from the terminal.
func readAnswer(stdin *os.File) string {
	var buf [8]byte
	n, err := stdin.Read(buf[:])
	if err != nil || n == 0 {
		return ""
	}
	return strings.TrimSpace(string(buf[:n]))
}

func shortCommit(c string) string {
	if len(c) > 8 {
		return c[:8]
	}
	if c == "" {
		return "unknown"
	}
	return c
}
