package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ctrsploit/dqd/cli/pkg/catalog"
	"github.com/ctrsploit/dqd/cli/pkg/dqdpaths"
	"github.com/ctrsploit/dqd/cli/pkg/prefs"
	"github.com/ctrsploit/dqd/cli/pkg/remote"
	"github.com/ctrsploit/dqd/cli/pkg/resolve"
)

func remoteExtendedIndex() *catalog.Index {
	base := sampleTestIndex()
	envs := append([]catalog.Env(nil), base.Envs...)
	envs = append(envs,
		catalog.Env{
			Path:           "vul/cve-2026-52910",
			HasCompose:     true,
			EnvImage:       "cve-2026-52910",
			EnvVersion:     "v0.1.0",
			Project:        "cve-2026-52910",
			SSHPort:        "52910",
			BuilderVersion: 2,
		},
		catalog.Env{
			Path:           "vul/cve-2026-52910-fix",
			HasCompose:     true,
			EnvImage:       "cve-2026-52910-fix",
			EnvVersion:     "v0.1.0",
			Project:        "cve-2026-52910-fix",
			SSHPort:        "52911",
			BuilderVersion: 2,
		},
	)
	return &catalog.Index{Envs: envs}
}

func newRemoteCatalogServer(t *testing.T, ix *catalog.Index, etag string) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	data, err := catalog.MarshalIndex(ix)
	if err != nil {
		t.Fatal(err)
	}
	var hits, notModHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/main/catalog.json" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		if etag != "" && r.Header.Get("If-None-Match") == etag {
			notModHits.Add(1)
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if etag != "" {
			w.Header().Set("ETag", etag)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits, &notModHits
}

func newRemoteTestApp(t *testing.T, srv *httptest.Server) (*App, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	app, stdout, stderr := newTestApp(t, "dqd")
	app.Prefs = prefs.Prefs{Update: prefs.UpdatePrompt}
	if srv != nil {
		app.Remote = remote.Config{Base: srv.URL, Ref: "main", Client: srv.Client()}
	} else {
		app.Remote = remote.Config{Base: "http://127.0.0.1:1", Ref: "main", Client: &http.Client{Timeout: 100 * time.Millisecond}}
	}
	return app, stdout, stderr
}

func TestListAutoRefreshTTLAndETag(t *testing.T) {
	fixedNow := time.Date(2026, 12, 28, 21, 0, 0, 0, time.UTC)
	origNow := nowFunc
	nowFunc = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowFunc = origNow })

	srv, hits, notModHits := newRemoteCatalogServer(t, remoteExtendedIndex(), `"etag-554"`)
	app, stdout, stderr := newRemoteTestApp(t, srv)

	// 1. First `dqd list vul` misses cache, fetches remote (200), writes cache, and shows new envs.
	root := NewRootCmd(app)
	root.SetArgs([]string{"list", "vul"})
	if err := root.Execute(); err != nil {
		t.Fatalf("list vul failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "vul/cve-2026-52910 (v2)") {
		t.Fatalf("expected newly fetched env in output:\n%s", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected clean stderr on fresh remote list, got: %s", stderr.String())
	}
	if hits.Load() != 1 || notModHits.Load() != 0 {
		t.Fatalf("hits=%d notMod=%d, want 1/0", hits.Load(), notModHits.Load())
	}

	// 2. Within TTL (10 minutes later): zero network calls, still serves cached catalog cleanly.
	fixedNow = fixedNow.Add(10 * time.Minute)
	stdout.Reset()
	stderr.Reset()
	root2 := NewRootCmd(app)
	root2.SetArgs([]string{"list", "vul"})
	if err := root2.Execute(); err != nil {
		t.Fatalf("cached list vul failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "vul/cve-2026-52910 (v2)") {
		t.Fatalf("cached list vul missing env:\n%s", stdout.String())
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 0 extra network calls within TTL, got total hits=%d", hits.Load())
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected clean stderr within TTL, got: %s", stderr.String())
	}

	// 3. After TTL expires (2 hours later): sends If-None-Match -> 304 Not Modified and touches CheckedAt.
	fixedNow = fixedNow.Add(2 * time.Hour)
	stdout.Reset()
	stderr.Reset()
	root3 := NewRootCmd(app)
	root3.SetArgs([]string{"list", "vul"})
	if err := root3.Execute(); err != nil {
		t.Fatalf("expired-TTL list vul failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "vul/cve-2026-52910 (v2)") {
		t.Fatalf("304 revalidated list vul missing env:\n%s", stdout.String())
	}
	if hits.Load() != 2 || notModHits.Load() != 1 {
		t.Fatalf("hits=%d notMod=%d, want 2/1", hits.Load(), notModHits.Load())
	}

	// 4. `dqd version` must display CheckedAt (the 304 revalidation time), not stale FetchedAt.
	stdout.Reset()
	rootVer := NewRootCmd(app)
	rootVer.SetArgs([]string{"version"})
	if err := rootVer.Execute(); err != nil {
		t.Fatalf("version after 304 failed: %v", err)
	}
	wantStamp := fixedNow.Local().Format("2006-01-02 15:04")
	if !strings.Contains(stdout.String(), wantStamp) {
		t.Fatalf("version output did not show CheckedAt %q:\n%s", wantStamp, stdout.String())
	}
}

func TestUpdatePersistsCacheUsedByListCompletionVersionAndNoUpdate(t *testing.T) {
	srv, hits, _ := newRemoteCatalogServer(t, remoteExtendedIndex(), `"etag-u1"`)
	app, stdout, stderr := newRemoteTestApp(t, srv)

	// Run `dqd update`.
	root := NewRootCmd(app)
	root.SetArgs([]string{"update"})
	if err := root.Execute(); err != nil {
		t.Fatalf("update failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "updated local catalog cache") {
		t.Fatalf("update output missing cache confirmation:\n%s", stdout.String())
	}
	if strings.Contains(stdout.String(), "remote unknown") {
		t.Fatalf("update output should not say 'remote unknown':\n%s", stdout.String())
	}
	if hits.Load() != 1 {
		t.Fatalf("hits=%d, want 1", hits.Load())
	}

	// Now run `dqd list vul --no-update`: MUST still see vul/cve-2026-52910 from catalog-remote.json
	// without contacting remote, AND emit a clear stderr notice.
	stdout.Reset()
	stderr.Reset()
	rootList := NewRootCmd(app)
	rootList.SetArgs([]string{"list", "vul", "--no-update"})
	if err := rootList.Execute(); err != nil {
		t.Fatalf("list vul --no-update failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "vul/cve-2026-52910 (v2)") {
		t.Fatalf("list vul --no-update did not consume cached catalog-remote.json:\n%s", stdout.String())
	}
	if hits.Load() != 1 {
		t.Fatalf("--no-update should not touch network, hits=%d", hits.Load())
	}
	if !strings.Contains(stderr.String(), "remote check skipped") {
		t.Fatalf("expected stderr note on --no-update, got: %q", stderr.String())
	}

	// Completion must also include cached remote env.
	cands, _ := app.envCompletion(nil, nil, "vul/cve-2026-529")
	if len(cands) != 2 {
		t.Fatalf("envCompletion = %v, want 2 cve-2026-52910 envs", cands)
	}

	// `dqd version` must display remote cache summary.
	stdout.Reset()
	rootVer := NewRootCmd(app)
	rootVer.SetArgs([]string{"version"})
	if err := rootVer.Execute(); err != nil {
		t.Fatalf("version failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "remote cache:") {
		t.Fatalf("version output missing remote cache line:\n%s", stdout.String())
	}
}

func TestListFlagsConflictAndOfflineFallback(t *testing.T) {
	app, stdout, stderr := newRemoteTestApp(t, nil)

	// --remote + --no-update must fail explicitly.
	rootBad := NewRootCmd(app)
	rootBad.SetArgs([]string{"list", "vul", "--remote", "--no-update"})
	if err := rootBad.Execute(); err == nil || !strings.Contains(err.Error(), "cannot combine --remote with --no-update") {
		t.Fatalf("expected --remote + --no-update conflict error, got: %v", err)
	}

	// update + --no-update must fail explicitly.
	rootUpdBad := NewRootCmd(app)
	rootUpdBad.SetArgs([]string{"update", "--no-update"})
	if err := rootUpdBad.Execute(); err == nil || !strings.Contains(err.Error(), "cannot combine update with --no-update") {
		t.Fatalf("expected update + --no-update conflict error, got: %v", err)
	}

	// Offline `dqd list vul` (no cache) falls back cleanly to embedded snapshot with stderr notice.
	// Note: deliberately do NOT reset app.Prefs.Update here — verifies previous --no-update
	// runs did not mutate app.Prefs.Update.
	root := NewRootCmd(app)
	root.SetArgs([]string{"list", "vul"})
	if err := root.Execute(); err != nil {
		t.Fatalf("offline list vul failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "vul/cve-2026-23111/kernel-6.8.0-79") {
		t.Fatalf("offline fallback missing embedded env:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "remote catalog unreachable") || !strings.Contains(stderr.String(), "abcdef12") {
		t.Fatalf("expected unreachable embedded notice on stderr, got: %q", stderr.String())
	}
}

func TestAntiRegressionWhenBinaryUpgraded(t *testing.T) {
	srv, hits, notModHits := newRemoteCatalogServer(t, remoteExtendedIndex(), `"etag-v2"`)
	app, stdout, stderr := newRemoteTestApp(t, srv)

	// Populate cache under old embedded commit "abcdef1234567890".
	if _, err := app.fetchAndCacheRemoteCatalog(app.Remote, false); err != nil {
		t.Fatalf("seed cache: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits=%d, want 1", hits.Load())
	}

	// Simulate upgrading the binary to a newer embedded commit with a newer env.
	upgraded := sampleTestIndex()
	upgraded.Commit = "99999999deadbeef"
	upgraded.Envs = append(upgraded.Envs, catalog.Env{
		Path:           "vul/cve-2026-99999",
		HasCompose:     true,
		Project:        "cve-2026-99999",
		BuilderVersion: 2,
	})
	app.Identity.Index = upgraded

	// Offline (--no-update): old cache from previous binary commit must NOT hide new embedded env!
	rootOff := NewRootCmd(app)
	rootOff.SetArgs([]string{"list", "vul", "--no-update"})
	if err := rootOff.Execute(); err != nil {
		t.Fatalf("upgraded --no-update failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "vul/cve-2026-99999") {
		t.Fatalf("old cache regressed upgraded binary offline:\n%s", stdout.String())
	}
	if strings.Contains(stdout.String(), "vul/cve-2026-52910") {
		t.Fatalf("stale cache from previous binary commit should not be used offline:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "99999999") {
		t.Fatalf("expected upgraded commit in stderr note, got: %q", stderr.String())
	}

	// Online: mismatched EmbeddedHash/EmbeddedCommit bypasses TTL and immediately revalidates with ETag (304).
	stdout.Reset()
	stderr.Reset()
	rootOn := NewRootCmd(app)
	rootOn.SetArgs([]string{"list", "vul"})
	if err := rootOn.Execute(); err != nil {
		t.Fatalf("upgraded online list failed: %v", err)
	}
	if hits.Load() != 2 || notModHits.Load() != 1 {
		t.Fatalf("expected immediate ETag revalidation after binary upgrade, hits=%d notMod=%d", hits.Load(), notModHits.Load())
	}
	// Verify meta was updated with the new EmbeddedCommit and EmbeddedHash.
	metaPath, _ := dqdpaths.RemoteCatalogMetaPath()
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	var meta remoteCatalogMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.EmbeddedCommit != "99999999deadbeef" || meta.EmbeddedHash != app.embeddedHash() {
		t.Fatalf("meta = %+v, want commit=99999999deadbeef hash=%s", meta, app.embeddedHash())
	}
}

func TestAntiRegressionDirtyRebuildSameCommit(t *testing.T) {
	srv, hits, _ := newRemoteCatalogServer(t, remoteExtendedIndex(), `"etag-dirty"`)
	app, stdout, _ := newRemoteTestApp(t, srv)

	// Seed cache on commit "abcdef1234567890".
	if _, err := app.fetchAndCacheRemoteCatalog(app.Remote, false); err != nil {
		t.Fatalf("seed cache: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits=%d, want 1", hits.Load())
	}

	// Rebuild on the EXACT SAME git HEAD commit ("abcdef1234567890"), but with
	// an extra uncommitted local env baked into the binary.
	dirty := sampleTestIndex()
	dirty.Envs = append(dirty.Envs, catalog.Env{
		Path:           "vul/cve-2026-dirty",
		HasCompose:     true,
		Project:        "cve-2026-dirty",
		BuilderVersion: 2,
	})
	app.Identity.Index = dirty

	// Offline (--no-update): EmbeddedHash changed, so older cache must NOT hide vul/cve-2026-dirty.
	rootOff := NewRootCmd(app)
	rootOff.SetArgs([]string{"list", "vul", "--no-update"})
	if err := rootOff.Execute(); err != nil {
		t.Fatalf("dirty rebuild --no-update failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "vul/cve-2026-dirty") {
		t.Fatalf("stale cache regressed dirty rebuild on same commit:\n%s", stdout.String())
	}
}

func TestLegacyCacheWithoutMetaMtimeCheck(t *testing.T) {
	origExe := exeModTimeFunc
	t.Cleanup(func() { exeModTimeFunc = origExe })

	binTime := time.Date(2026, 12, 25, 14, 26, 0, 0, time.UTC)
	exeModTimeFunc = func() (time.Time, bool) { return binTime, true }

	app, stdout, _ := newRemoteTestApp(t, nil)
	catPath, err := dqdpaths.RemoteCatalogPath()
	if err != nil {
		t.Fatal(err)
	}
	data, err := catalog.MarshalIndex(remoteExtendedIndex())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(catPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catPath, data, 0o644); err != nil {
		t.Fatal(err)
	}

	// Case 1: legacy cache newer than binary (Dec 25 17:28 > Dec 25 14:26) -> usable!
	newer := binTime.Add(3 * time.Hour)
	if err := os.Chtimes(catPath, newer, newer); err != nil {
		t.Fatal(err)
	}
	root1 := NewRootCmd(app)
	root1.SetArgs([]string{"list", "vul", "--no-update"})
	if err := root1.Execute(); err != nil {
		t.Fatalf("list with newer legacy cache failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "vul/cve-2026-52910 (v2)") {
		t.Fatalf("expected newer legacy cache to be used:\n%s", stdout.String())
	}

	// Case 2: legacy cache older than binary (Dec 25 10:00 < Dec 25 14:26) -> ignored (anti-regression).
	older := binTime.Add(-4 * time.Hour)
	if err := os.Chtimes(catPath, older, older); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	root2 := NewRootCmd(app)
	root2.SetArgs([]string{"list", "vul", "--no-update"})
	if err := root2.Execute(); err != nil {
		t.Fatalf("list with older legacy cache failed: %v", err)
	}
	if strings.Contains(stdout.String(), "vul/cve-2026-52910") {
		t.Fatalf("older legacy cache should not override newer binary:\n%s", stdout.String())
	}
}

func TestLocalRepoCatalogDetectionAndBrandIsolation(t *testing.T) {
	repo := t.TempDir()
	// Create matching checkout catalog.json + one on-disk .env file.
	localIx := remoteExtendedIndex()
	data, err := catalog.MarshalIndex(localIx)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "catalog.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "ubuntu", "24.04"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "ubuntu", "24.04", ".env"), []byte("VERSION=v0.5.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	// Matching CLI (dqd) uses local ./catalog.json.
	app, stdout, stderr := newRemoteTestApp(t, nil)
	root := NewRootCmd(app)
	root.SetArgs([]string{"list", "vul", "--no-update"})
	if err := root.Execute(); err != nil {
		t.Fatalf("local repo list failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "vul/cve-2026-52910 (v2)") {
		t.Fatalf("expected local ./catalog.json env:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "local ./catalog.json") {
		t.Fatalf("expected local catalog note on stderr, got: %q", stderr.String())
	}

	// Disjoint downstream CLI (e.g. dqd-pro) must NOT read public dqd's ./catalog.json.
	proApp, proOut, _ := newRemoteTestApp(t, nil)
	proApp.Identity.Name = "dqd-pro"
	proApp.Identity.Index = &catalog.Index{
		Commit: "pro12345",
		Envs: []catalog.Env{
			{Path: "vul-pro/private-001", HasCompose: true, Project: "private-001"},
			{Path: "vul-pro/private-002", HasCompose: true, Project: "private-002"},
		},
	}
	proRoot := NewRootCmd(proApp)
	proRoot.SetArgs([]string{"list", "--all", "--no-update"})
	if err := proRoot.Execute(); err != nil {
		t.Fatalf("dqd-pro list failed: %v", err)
	}
	if strings.Contains(proOut.String(), "vul/cve-2026-52910") || !strings.Contains(proOut.String(), "vul-pro/private-001") {
		t.Fatalf("dqd-pro cross-contaminated by dqd ./catalog.json:\n%s", proOut.String())
	}
}

func TestUpdateEmbeddedPolicyPinsEmbedded(t *testing.T) {
	srv, hits, _ := newRemoteCatalogServer(t, remoteExtendedIndex(), `"etag-e1"`)
	app, stdout, stderr := newRemoteTestApp(t, srv)

	// Seed a valid remote cache first.
	if _, err := app.fetchAndCacheRemoteCatalog(app.Remote, false); err != nil {
		t.Fatal(err)
	}
	// Pin policy to embedded.
	app.Prefs.Update = prefs.UpdateEmbedded

	// Both plain `list vul` AND `list vul --no-update` must remain pinned to embedded!
	for _, argv := range [][]string{
		{"list", "vul"},
		{"list", "vul", "--no-update"},
	} {
		stdout.Reset()
		stderr.Reset()
		root := NewRootCmd(app)
		root.SetArgs(argv)
		if err := root.Execute(); err != nil {
			t.Fatalf("%v with UpdateEmbedded failed: %v", argv, err)
		}
		if strings.Contains(stdout.String(), "vul/cve-2026-52910") {
			t.Fatalf("%v with UpdateEmbedded should pin embedded snapshot:\n%s", argv, stdout.String())
		}
		if !strings.Contains(stderr.String(), "embedded snapshot") {
			t.Fatalf("%v expected embedded snapshot notice on stderr, got: %q", argv, stderr.String())
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("UpdateEmbedded should not fetch remote during list, hits=%d", hits.Load())
	}
}

func TestUnwritableCacheFailsUpdateButDegradesList(t *testing.T) {
	srv, _, _ := newRemoteCatalogServer(t, remoteExtendedIndex(), `"etag-ro"`)
	app, stdout, stderr := newRemoteTestApp(t, srv)

	// Point DQD_CACHE at a regular file so MkdirAll/CreateTemp fails reliably
	// regardless of whether tests run as root or a regular user.
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DQD_CACHE", blocker)

	// `dqd update` MUST fail instead of falsely claiming cache was updated.
	rootUpd := NewRootCmd(app)
	rootUpd.SetArgs([]string{"update"})
	err := rootUpd.Execute()
	if err == nil || !strings.Contains(err.Error(), "save local catalog cache") {
		t.Fatalf("expected update to fail on unwritable cache, got: %v", err)
	}
	if strings.Contains(stdout.String(), "updated local catalog cache") {
		t.Fatalf("update falsely reported success:\n%s", stdout.String())
	}

	// `dqd list vul` MUST still return the freshly fetched remote list and warn on stderr.
	stdout.Reset()
	stderr.Reset()
	rootList := NewRootCmd(app)
	rootList.SetArgs([]string{"list", "vul"})
	if err := rootList.Execute(); err != nil {
		t.Fatalf("list vul should degrade gracefully when cache is unwritable: %v", err)
	}
	if !strings.Contains(stdout.String(), "vul/cve-2026-52910 (v2)") {
		t.Fatalf("list vul missing remote env:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "failed to update local cache") {
		t.Fatalf("expected cache write warning on stderr, got: %q", stderr.String())
	}
}

func TestPSIndexMergesStaleCheckoutAndRemoteCache(t *testing.T) {
	srv, _, _ := newRemoteCatalogServer(t, remoteExtendedIndex(), `"etag-ps"`)
	app, _, _ := newRemoteTestApp(t, srv)

	// Populate valid remote cache containing vul/cve-2026-52910.
	if _, err := app.fetchAndCacheRemoteCatalog(app.Remote, false); err != nil {
		t.Fatal(err)
	}

	// Create a stale local checkout missing vul/cve-2026-52910, plus a local-only WIP env.
	repo := t.TempDir()
	staleLocal := sampleTestIndex()
	staleLocal.Envs = append(staleLocal.Envs, catalog.Env{
		Path:       "vul/local-wip",
		HasCompose: true,
		Project:    "local-wip",
	})
	data, err := catalog.MarshalIndex(staleLocal)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "catalog.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "ubuntu", "24.04"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "ubuntu", "24.04", ".env"), []byte("VERSION=v0.5.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	merged := app.psIndex()
	if merged == nil {
		t.Fatal("psIndex() returned nil")
	}
	if merged.Env("vul/local-wip") == nil {
		t.Fatalf("psIndex() missing local checkout env vul/local-wip")
	}
	if merged.Env("vul/cve-2026-52910") == nil {
		t.Fatalf("psIndex() missing remote-cached env vul/cve-2026-52910 while inside stale checkout")
	}
	// Verify deduplication: ubuntu/24.04 appears once.
	count := 0
	for _, e := range merged.Envs {
		if e.Path == "ubuntu/24.04" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("ubuntu/24.04 appeared %d times in psIndex(), want 1", count)
	}
}

func TestUpdateDeciderPersistsRemoteCatalogCache(t *testing.T) {
	srv, _, _ := newRemoteCatalogServer(t, remoteExtendedIndex(), `"etag-decider"`)
	app, _, _ := newRemoteTestApp(t, srv)
	dec := &updateDecider{app: app}

	ix := dec.index()
	if ix == nil || ix.Env("vul/cve-2026-52910") == nil {
		t.Fatalf("decider.index() did not fetch remote catalog")
	}
	// Cache must now be persisted on disk and readable by offlineIndex.
	cached, origin, _ := app.offlineIndex()
	if origin != originRemoteCache || cached == nil || cached.Env("vul/cve-2026-52910") == nil {
		t.Fatalf("decider.index() did not persist remote catalog cache (origin=%s)", origin)
	}

	// Confirm Resolver constructed with cachedRemoteIndex sees it.
	r, err := resolve.New(resolve.Options{Index: app.Identity.Index, RemoteIndex: app.cachedRemoteIndex()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Resolve("vul/cve-2026-52910"); err == nil || !strings.Contains(err.Error(), "cached remote catalog") {
		t.Fatalf("expected resolver to know cached remote env, got: %v", err)
	}
}
