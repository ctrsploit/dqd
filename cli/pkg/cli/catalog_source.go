package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ctrsploit/dqd/cli/pkg/catalog"
	"github.com/ctrsploit/dqd/cli/pkg/dqdpaths"
	"github.com/ctrsploit/dqd/cli/pkg/prefs"
	"github.com/ctrsploit/dqd/cli/pkg/remote"
)

const (
	defaultCatalogTTL  = 1 * time.Hour
	autoRefreshTimeout = 2500 * time.Millisecond
)

type catalogOrigin string

const (
	originLocal       catalogOrigin = "local"
	originRemote      catalogOrigin = "remote"
	originRemoteCache catalogOrigin = "remote-cache"
	originEmbedded    catalogOrigin = "embedded"
)

// remoteCatalogMeta is persisted alongside catalog-remote.json to support
// TTL expiration, HTTP ETag revalidation, and anti-regression checks when a
// binary is rebuilt or upgraded.
type remoteCatalogMeta struct {
	FetchedAt      time.Time `json:"fetched_at,omitempty"`
	CheckedAt      time.Time `json:"checked_at,omitempty"`
	ETag           string    `json:"etag,omitempty"`
	Base           string    `json:"base,omitempty"`
	Ref            string    `json:"ref,omitempty"`
	EmbeddedCommit string    `json:"embedded_commit,omitempty"`
	EmbeddedHash   string    `json:"embedded_hash,omitempty"`
}

type remoteFetchOutcome struct {
	Index    *catalog.Index
	Meta     *remoteCatalogMeta
	CacheErr error
}

type resolvedCatalog struct {
	Index      *catalog.Index
	Origin     catalogOrigin
	Meta       *remoteCatalogMeta
	ModTime    time.Time
	Refreshed  bool
	RefreshErr error
	StaleNote  string
}

// Overridable hooks for deterministic unit testing.
var (
	nowFunc        = time.Now
	exeModTimeFunc = currentExeModTime
)

func currentExeModTime() (time.Time, bool) {
	exe, err := os.Executable()
	if err != nil {
		return time.Time{}, false
	}
	fi, err := os.Stat(exe)
	if err != nil {
		return time.Time{}, false
	}
	return fi.ModTime(), true
}

func catalogTTL() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("DQD_CATALOG_TTL")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
			return d
		}
	}
	return defaultCatalogTTL
}

func (a *App) updatesDisabled() bool {
	return a != nil && (a.noUpdateFlag || a.Prefs.Update == prefs.UpdateOff)
}

func (a *App) embeddedCommit() string {
	if a != nil && a.Identity.Index != nil {
		return a.Identity.Index.Commit
	}
	return ""
}

func (a *App) embeddedHash() string {
	if a == nil {
		return ""
	}
	return embeddedFingerprint(a.Identity.Index)
}

// embeddedFingerprint hashes the embedded catalog's commit and env entries so
// anti-regression detects dirty-worktree rebuilds on the same HEAD commit as
// well as git-less builds.
func embeddedFingerprint(ix *catalog.Index) string {
	if ix == nil || (ix.Commit == "" && len(ix.Envs) == 0) {
		return ""
	}
	h := sha256.New()
	fmt.Fprintf(h, "commit:%s\n", ix.Commit)
	for _, e := range ix.Envs {
		fmt.Fprintf(h, "%s\x00%s\x00%t\n", e.Path, e.ComposeHash, e.HasCompose)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func normalizeBase(base string) string {
	return strings.TrimRight(strings.TrimSpace(base), "/")
}

func loadRemoteCatalogCache() (*catalog.Index, *remoteCatalogMeta, time.Time, bool) {
	catPath, err := dqdpaths.RemoteCatalogPath()
	if err != nil {
		return nil, nil, time.Time{}, false
	}
	fi, err := os.Stat(catPath)
	if err != nil {
		return nil, nil, time.Time{}, false
	}
	data, err := os.ReadFile(catPath)
	if err != nil {
		return nil, nil, time.Time{}, false
	}
	ix, err := catalog.ParseIndex(data)
	if err != nil || ix == nil || len(ix.Envs) == 0 {
		return nil, nil, time.Time{}, false
	}
	var meta *remoteCatalogMeta
	if metaPath, err := dqdpaths.RemoteCatalogMetaPath(); err == nil {
		if raw, err := os.ReadFile(metaPath); err == nil {
			var parsed remoteCatalogMeta
			if json.Unmarshal(raw, &parsed) == nil {
				meta = &parsed
			}
		}
	}
	return ix, meta, fi.ModTime(), true
}

func remoteMetaMatchesSource(meta *remoteCatalogMeta, cfg remote.Config) bool {
	if meta == nil {
		return false
	}
	if cfg.Base != "" && meta.Base != "" && normalizeBase(meta.Base) != normalizeBase(cfg.Base) {
		return false
	}
	if cfg.Ref != "" && meta.Ref != "" && meta.Ref != cfg.Ref {
		return false
	}
	return true
}

// validateRemoteCache reports whether the cached catalog-remote.json is safe
// to use offline (usable) and still within TTL (fresh) for the current binary
// and remote configuration.
func validateRemoteCache(meta *remoteCatalogMeta, modTime time.Time, embeddedCommit, embeddedHash string, cfg remote.Config) (usable bool, fresh bool) {
	if meta != nil {
		if !remoteMetaMatchesSource(meta, cfg) {
			return false, false
		}
		// If the binary's embedded snapshot changed (new commit, dirty-worktree
		// rebuild, or git-less rebuild), do not let an older cache regress it.
		if embeddedHash != "" && meta.EmbeddedHash != "" {
			if meta.EmbeddedHash != embeddedHash {
				return false, false
			}
		} else if embeddedCommit != "" && meta.EmbeddedCommit != "" {
			if meta.EmbeddedCommit != embeddedCommit {
				return false, false
			}
		} else if exeTime, ok := exeModTimeFunc(); ok && !modTime.IsZero() && modTime.Before(exeTime) {
			return false, false
		}
		ttl := catalogTTL()
		checked := meta.CheckedAt
		if checked.IsZero() {
			checked = meta.FetchedAt
		}
		fresh = ttl > 0 && !checked.IsZero() && nowFunc().Sub(checked) < ttl
		return true, fresh
	}

	// Legacy catalog-remote.json (no sidecar meta): accept it only if it is
	// at least as new as the running binary, and mark it stale so the next
	// online run refreshes it and writes metadata.
	if exeTime, ok := exeModTimeFunc(); ok && !modTime.IsZero() && modTime.Before(exeTime) {
		return false, false
	}
	return true, false
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func writeRemoteCatalogMeta(meta *remoteCatalogMeta) error {
	metaPath, err := dqdpaths.RemoteCatalogMetaPath()
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeFileAtomic(metaPath, raw, 0o644)
}

func saveRemoteCatalogCache(ix *catalog.Index, etag string, cfg remote.Config, embeddedCommit, embeddedHash string) (*remoteCatalogMeta, error) {
	catPath, err := dqdpaths.RemoteCatalogPath()
	if err != nil {
		return nil, err
	}
	data, err := catalog.MarshalIndex(ix)
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(catPath, data, 0o644); err != nil {
		return nil, err
	}
	now := nowFunc().UTC()
	meta := &remoteCatalogMeta{
		FetchedAt:      now,
		CheckedAt:      now,
		ETag:           etag,
		Base:           normalizeBase(cfg.Base),
		Ref:            cfg.Ref,
		EmbeddedCommit: embeddedCommit,
		EmbeddedHash:   embeddedHash,
	}
	if err := writeRemoteCatalogMeta(meta); err != nil {
		return meta, fmt.Errorf("write catalog cache metadata: %w", err)
	}
	return meta, nil
}

func touchRemoteCatalogMeta(existing *remoteCatalogMeta, fallbackModTime time.Time, etag string, cfg remote.Config, embeddedCommit, embeddedHash string) (*remoteCatalogMeta, error) {
	now := nowFunc().UTC()
	fetched := now
	if existing != nil && !existing.FetchedAt.IsZero() {
		fetched = existing.FetchedAt
	} else if !fallbackModTime.IsZero() {
		fetched = fallbackModTime.UTC()
	}
	meta := &remoteCatalogMeta{
		FetchedAt:      fetched,
		CheckedAt:      now,
		ETag:           etag,
		Base:           normalizeBase(cfg.Base),
		Ref:            cfg.Ref,
		EmbeddedCommit: embeddedCommit,
		EmbeddedHash:   embeddedHash,
	}
	if err := writeRemoteCatalogMeta(meta); err != nil {
		return meta, fmt.Errorf("write catalog cache metadata: %w", err)
	}
	return meta, nil
}

// fetchAndCacheRemoteCatalog fetches the remote catalog (optionally using the
// cached ETag when allowNotModified is true) and updates the local cache.
// Network/parse errors are returned as err; local cache persistence failures
// are returned in outcome.CacheErr so callers can choose whether to fail hard
// (`dqd update`) or degrade gracefully (`dqd list`).
func (a *App) fetchAndCacheRemoteCatalog(cfg remote.Config, allowNotModified bool) (*remoteFetchOutcome, error) {
	if strings.TrimSpace(cfg.Base) == "" {
		return nil, fmt.Errorf("no remote repository configured")
	}
	cachedIx, cachedMeta, modTime, hasCache := loadRemoteCatalogCache()
	etag := ""
	if allowNotModified && hasCache && remoteMetaMatchesSource(cachedMeta, cfg) {
		etag = cachedMeta.ETag
	}
	res, err := remote.FetchIndexConditional(cfg, etag)
	if err != nil {
		return nil, err
	}
	if res.NotModified {
		if hasCache {
			meta, cacheErr := touchRemoteCatalogMeta(cachedMeta, modTime, res.ETag, cfg, a.embeddedCommit(), a.embeddedHash())
			return &remoteFetchOutcome{Index: cachedIx, Meta: meta, CacheErr: cacheErr}, nil
		}
		// Unexpected 304 without a readable local cache: retry unconditionally.
		res, err = remote.FetchIndexConditional(cfg, "")
		if err != nil {
			return nil, err
		}
	}
	if res.Index == nil {
		return nil, fmt.Errorf("fetch remote catalog: empty response")
	}
	meta, cacheErr := saveRemoteCatalogCache(res.Index, res.ETag, cfg, a.embeddedCommit(), a.embeddedHash())
	return &remoteFetchOutcome{Index: res.Index, Meta: meta, CacheErr: cacheErr}, nil
}

// localRepoCatalog loads ./catalog.json when the current working directory is
// a matching repository checkout (developer mode, consistent with resolve
// Channel 1). It verifies both on-disk env presence and overlap with the
// binary's embedded catalog so distinct CLIs (e.g. dqd vs dqd-pro) never
// misread each other's checkouts.
func localRepoCatalog(embedded *catalog.Index) *catalog.Index {
	data, err := os.ReadFile("catalog.json")
	if err != nil {
		return nil
	}
	ix, err := catalog.ParseIndex(data)
	if err != nil || ix == nil || len(ix.Envs) == 0 {
		return nil
	}
	hasLocalEnv := false
	localPaths := make(map[string]struct{}, len(ix.Envs))
	for _, e := range ix.Envs {
		localPaths[e.Path] = struct{}{}
		if !hasLocalEnv {
			if fi, serr := os.Stat(filepath.Join(filepath.FromSlash(e.Path), ".env")); serr == nil && !fi.IsDir() {
				hasLocalEnv = true
			}
		}
	}
	if !hasLocalEnv {
		return nil
	}
	if embedded != nil && len(embedded.Envs) > 0 {
		matches := 0
		for _, e := range embedded.Envs {
			if _, ok := localPaths[e.Path]; ok {
				matches++
			}
		}
		if matches*2 < len(embedded.Envs) {
			return nil
		}
	}
	return ix
}

// cachedRemoteIndex returns the cached remote catalog when valid for this
// binary and remote configuration, or nil otherwise (no network access).
func (a *App) cachedRemoteIndex() *catalog.Index {
	if a == nil || a.Prefs.Update == prefs.UpdateEmbedded {
		return nil
	}
	ix, meta, modTime, ok := loadRemoteCatalogCache()
	if !ok {
		return nil
	}
	if usable, _ := validateRemoteCache(meta, modTime, a.embeddedCommit(), a.embeddedHash(), a.Remote); !usable {
		return nil
	}
	return ix
}

// offlineIndex returns the freshest locally available catalog without touching
// the network: local checkout ./catalog.json -> valid remote cache -> embedded.
func (a *App) offlineIndex() (*catalog.Index, catalogOrigin, *remoteCatalogMeta) {
	if localIx := localRepoCatalog(a.Identity.Index); localIx != nil {
		return localIx, originLocal, nil
	}
	if a.Prefs.Update != prefs.UpdateEmbedded {
		if ix, meta, modTime, ok := loadRemoteCatalogCache(); ok {
			if usable, _ := validateRemoteCache(meta, modTime, a.embeddedCommit(), a.embeddedHash(), a.Remote); usable {
				return ix, originRemoteCache, meta
			}
		}
	}
	return a.Identity.Index, originEmbedded, nil
}

// psIndex merges locally known catalogs (local checkout -> valid remote cache
// -> embedded snapshot, deduplicated by path) so `dqd ps` discovers running
// containers even when run from a stale local checkout after starting a
// remote-fetched environment.
func (a *App) psIndex() *catalog.Index {
	var sources []*catalog.Index
	if localIx := localRepoCatalog(a.Identity.Index); localIx != nil {
		sources = append(sources, localIx)
	}
	if remoteIx := a.cachedRemoteIndex(); remoteIx != nil {
		sources = append(sources, remoteIx)
	}
	if a.Identity.Index != nil {
		sources = append(sources, a.Identity.Index)
	}
	if len(sources) == 0 {
		return nil
	}
	if len(sources) == 1 {
		return sources[0]
	}
	seen := make(map[string]struct{}, len(sources[0].Envs))
	merged := &catalog.Index{Envs: make([]catalog.Env, 0, len(sources[0].Envs))}
	for _, src := range sources {
		for _, e := range src.Envs {
			if _, ok := seen[e.Path]; ok {
				continue
			}
			seen[e.Path] = struct{}{}
			merged.Envs = append(merged.Envs, e)
		}
	}
	return merged
}

// resolveCatalog selects the catalog for `dqd list`, optionally performing a
// fast TTL-gated ETag refresh when online and permitted by update preferences.
func (a *App) resolveCatalog(forceRemote bool) (*resolvedCatalog, error) {
	name := a.cliName()
	if forceRemote {
		if a.noUpdateFlag {
			return nil, fmt.Errorf("cannot combine --remote with --no-update")
		}
		out, err := a.fetchAndCacheRemoteCatalog(a.Remote, true)
		if err != nil {
			return nil, fmt.Errorf("--remote: %w", err)
		}
		note := ""
		if out.CacheErr != nil {
			note = fmt.Sprintf("%s: warning: fetched remote catalog but failed to update local cache (%v)\n", name, out.CacheErr)
		}
		return &resolvedCatalog{
			Index:     out.Index,
			Origin:    originRemote,
			Meta:      out.Meta,
			Refreshed: true,
			StaleNote: note,
		}, nil
	}

	if localIx := localRepoCatalog(a.Identity.Index); localIx != nil {
		note := ""
		if a.Remote.Base != "" {
			note = fmt.Sprintf("%s: note: listing from local ./catalog.json (%d envs); use `%s list --remote` for upstream\n",
				name, len(localIx.Envs), name)
		}
		return &resolvedCatalog{
			Index:     localIx,
			Origin:    originLocal,
			StaleNote: note,
		}, nil
	}

	cachedIx, meta, modTime, hasCache := loadRemoteCatalogCache()
	usable, fresh := false, false
	if hasCache {
		usable, fresh = validateRemoteCache(meta, modTime, a.embeddedCommit(), a.embeddedHash(), a.Remote)
	}

	allowAuto := strings.TrimSpace(a.Remote.Base) != "" &&
		!a.updatesDisabled() &&
		a.Prefs.Update != prefs.UpdateEmbedded

	var refreshErr error
	if allowAuto {
		if usable && fresh {
			return &resolvedCatalog{
				Index:   cachedIx,
				Origin:  originRemoteCache,
				Meta:    meta,
				ModTime: modTime,
			}, nil
		}
		out, err := a.fetchAndCacheRemoteCatalog(a.Remote.WithTimeout(autoRefreshTimeout), true)
		if err == nil {
			note := ""
			if out.CacheErr != nil {
				note = fmt.Sprintf("%s: warning: fetched remote catalog but failed to update local cache (%v)\n", name, out.CacheErr)
			}
			return &resolvedCatalog{
				Index:     out.Index,
				Origin:    originRemote,
				Meta:      out.Meta,
				Refreshed: true,
				StaleNote: note,
			}, nil
		}
		refreshErr = err
	}

	// Offline / skipped-refresh fallback: prefer valid remote cache over
	// embedded unless the user explicitly pinned `update = "embedded"`.
	var (
		chosen *catalog.Index
		origin catalogOrigin
	)
	if hasCache && usable && a.Prefs.Update != prefs.UpdateEmbedded {
		chosen = cachedIx
		origin = originRemoteCache
	} else if a.Identity.Index != nil {
		chosen = a.Identity.Index
		origin = originEmbedded
	} else {
		return nil, fmt.Errorf("no embedded snapshot in this build (run `make cli`)")
	}

	res := &resolvedCatalog{
		Index:      chosen,
		Origin:     origin,
		Meta:       meta,
		ModTime:    modTime,
		RefreshErr: refreshErr,
	}

	if strings.TrimSpace(a.Remote.Base) != "" {
		res.StaleNote = a.formatStaleNote(res)
	}
	return res, nil
}

func (a *App) formatStaleNote(res *resolvedCatalog) string {
	name := a.cliName()
	switch res.Origin {
	case originRemoteCache:
		stamp := cacheDateLabel(res.Meta, res.ModTime)
		if res.RefreshErr != nil {
			return fmt.Sprintf("%s: note: remote catalog refresh failed; showing cached catalog (%s, %d envs) — run `%s update` or `%s list --remote` when online\n",
				name, stamp, len(res.Index.Envs), name, name)
		}
		if a.updatesDisabled() {
			return fmt.Sprintf("%s: note: remote check skipped; showing cached catalog (%s, %d envs) — use `%s list --remote` or `%s update` for latest\n",
				name, stamp, len(res.Index.Envs), name, name)
		}
	case originEmbedded:
		commit := shortCommit(res.Index.Commit)
		if res.RefreshErr != nil {
			return fmt.Sprintf("%s: note: remote catalog unreachable; showing embedded snapshot (commit %s, %d envs) — may omit newer environments\n",
				name, commit, len(res.Index.Envs))
		}
		if a.updatesDisabled() || a.Prefs.Update == prefs.UpdateEmbedded {
			return fmt.Sprintf("%s: note: remote check skipped; showing embedded snapshot (commit %s, %d envs) — may omit newer environments; use `%s list --remote` or `%s update`\n",
				name, commit, len(res.Index.Envs), name, name)
		}
	}
	return ""
}

func cacheDateLabel(meta *remoteCatalogMeta, modTime time.Time) string {
	var t time.Time
	if meta != nil && !meta.CheckedAt.IsZero() {
		t = meta.CheckedAt
	} else if meta != nil && !meta.FetchedAt.IsZero() {
		t = meta.FetchedAt
	} else if !modTime.IsZero() {
		t = modTime
	}
	if t.IsZero() {
		return "cached"
	}
	return t.Local().Format("2006-01-02 15:04")
}

func remoteIndexLabel(ix *catalog.Index) string {
	if ix == nil {
		return "unknown"
	}
	if ix.Commit != "" {
		return shortCommit(ix.Commit)
	}
	return fmt.Sprintf("%d envs", len(ix.Envs))
}
