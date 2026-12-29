package remote

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestFetchIndexConditional(t *testing.T) {
	const body = `{"envs":[{"path":"ubuntu/24.04","has_compose":true,"project":"ubuntu-24-04"}]}`
	const wantETag = `"etag-v1"`

	var seenIfNoneMatch []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/main/catalog.json" {
			http.NotFound(w, r)
			return
		}
		inm := r.Header.Get("If-None-Match")
		seenIfNoneMatch = append(seenIfNoneMatch, inm)
		if inm == wantETag {
			w.Header().Set("ETag", wantETag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", wantETag)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	cfg := Config{Base: srv.URL, Ref: "main", Client: srv.Client()}

	// First fetch without ETag returns 200 and parses index.
	res1, err := FetchIndexConditional(cfg, "")
	if err != nil {
		t.Fatalf("first fetch failed: %v", err)
	}
	if res1.NotModified || res1.Index == nil || len(res1.Index.Envs) != 1 || res1.ETag != wantETag {
		t.Fatalf("unexpected first result: %+v", res1)
	}

	// Second fetch with matching ETag returns 304 Not Modified.
	res2, err := FetchIndexConditional(cfg, res1.ETag)
	if err != nil {
		t.Fatalf("conditional fetch failed: %v", err)
	}
	if !res2.NotModified || res2.Index != nil || res2.ETag != wantETag {
		t.Fatalf("unexpected 304 result: %+v", res2)
	}

	if len(seenIfNoneMatch) != 2 || seenIfNoneMatch[0] != "" || seenIfNoneMatch[1] != wantETag {
		t.Fatalf("seen If-None-Match headers = %v", seenIfNoneMatch)
	}
}

func TestWithTimeoutPreservesCustomClient(t *testing.T) {
	custom := &http.Client{Timeout: 42 * time.Second}
	cfgCustom := Config{Base: "https://example.invalid", Ref: "main", Client: custom}
	if got := cfgCustom.WithTimeout(2 * time.Second); got.Client != custom {
		t.Fatalf("WithTimeout replaced custom client")
	}

	cfgDefault := Config{Base: "https://example.invalid", Ref: "main"}
	got := cfgDefault.WithTimeout(2 * time.Second)
	if got.Client == nil || got.Client.Timeout != 2*time.Second {
		t.Fatalf("WithTimeout did not apply 2s timeout: %+v", got.Client)
	}
}
