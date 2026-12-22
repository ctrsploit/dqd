package oci

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ctrsploit/dqd/builder/spec"
)

// PushRequest configures an OCI Distribution v1.1 push directly from an OCI Image Layout.
type PushRequest struct {
	OCILayoutDir string
	Reference    string // e.g. "ghcr.io/ctrsploit/runc-v1.5.2:v2" or "127.0.0.1:5000/test/runc:v2"
	Arch         spec.Arch
	MountFrom    []string // optional source repos on same registry for cross-repo blob mount
	Username     string
	Password     string
	PlainHTTP    bool
	HTTPClient   *http.Client
}

// BlobPushStatus reports how an individual blob was pushed.
type BlobPushStatus struct {
	Digest        string
	SizeBytes     int64
	Action        string // "exists", "mounted", "uploaded"
	MountedFrom   string
	UploadedBytes int64
}

// PushResult summarizes a completed OCI registry push.
type PushResult struct {
	Reference      string
	ManifestDigest string
	Blobs          []BlobPushStatus
	TotalUploaded  int64
}

// ParsedRef holds registry host, repository path, and tag.
type ParsedRef struct {
	Registry   string
	Repository string
	Tag        string
}

// ParseReference splits "<registry>/<repository>[:<tag>]" into components.
func ParseReference(ref string) (ParsedRef, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ParsedRef{}, errors.New("image reference is required")
	}
	slashIdx := strings.IndexByte(ref, '/')
	if slashIdx <= 0 {
		return ParsedRef{}, fmt.Errorf("reference %q must include registry host (e.g. ghcr.io/ns/repo:tag)", ref)
	}
	registry := ref[:slashIdx]
	rest := ref[slashIdx+1:]
	if rest == "" {
		return ParsedRef{}, fmt.Errorf("reference %q missing repository name", ref)
	}
	repo := rest
	tag := "latest"
	if colon := strings.LastIndexByte(rest, ':'); colon > 0 {
		repo = rest[:colon]
		tag = rest[colon+1:]
	}
	if repo == "" || tag == "" {
		return ParsedRef{}, fmt.Errorf("invalid image reference %q", ref)
	}
	return ParsedRef{Registry: registry, Repository: repo, Tag: tag}, nil
}

// Push uploads an OCI Image Layout directly to an OCI Distribution v1.1 registry
// (including GHCR and local registry:2) using pure Go net/http with Bearer auth,
// existence checks, and cross-repo blob mounting (?mount=<digest>&from=<repo>).
func Push(ctx context.Context, req PushRequest) (*PushResult, error) {
	parsed, err := ParseReference(req.Reference)
	if err != nil {
		return nil, err
	}
	layout, err := OpenLayout(req.OCILayoutDir)
	if err != nil {
		return nil, fmt.Errorf("open oci layout: %w", err)
	}
	img, err := layout.ResolveImage(req.Arch)
	if err != nil {
		return nil, fmt.Errorf("resolve oci image: %w", err)
	}
	mfBytes, err := layout.ReadBlob(img.ManifestDigest)
	if err != nil {
		return nil, fmt.Errorf("read manifest blob: %w", err)
	}
	var mf Manifest
	if err := json.Unmarshal(mfBytes, &mf); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}

	scheme := "https"
	if req.PlainHTTP || isLocalRegistry(parsed.Registry) {
		scheme = "http"
	}
	user, pass := resolveCredentials(parsed.Registry, req.Username, req.Password)

	httpClient := req.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Minute}
	}
	c := &registryClient{
		baseURL:    scheme + "://" + parsed.Registry,
		registry:   parsed.Registry,
		repo:       parsed.Repository,
		mountFrom:  req.MountFrom,
		username:   user,
		password:   pass,
		httpClient: httpClient,
	}

	// Collect unique blobs: layers first, then config.
	type blobItem struct {
		digest string
		size   int64
	}
	seen := make(map[string]struct{})
	var blobs []blobItem
	for _, ld := range mf.Layers {
		if _, ok := seen[ld.Digest]; ok {
			continue
		}
		seen[ld.Digest] = struct{}{}
		blobs = append(blobs, blobItem{digest: ld.Digest, size: ld.Size})
	}
	if _, ok := seen[mf.Config.Digest]; !ok {
		blobs = append(blobs, blobItem{digest: mf.Config.Digest, size: mf.Config.Size})
	}

	res := &PushResult{
		Reference:      req.Reference,
		ManifestDigest: img.ManifestDigest,
	}

	for _, b := range blobs {
		blobPath, err := layout.BlobPath(b.digest)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(blobPath)
		if err != nil {
			return nil, fmt.Errorf("stat blob %s: %w", b.digest, err)
		}
		size := info.Size()

		st, err := c.pushBlob(ctx, b.digest, blobPath, size)
		if err != nil {
			return nil, fmt.Errorf("push blob %s: %w", b.digest, err)
		}
		res.Blobs = append(res.Blobs, st)
		res.TotalUploaded += st.UploadedBytes
	}

	mt := mf.MediaType
	if mt == "" {
		mt = MediaTypeOCIImageManifest
	}
	if err := c.putManifest(ctx, parsed.Tag, mt, mfBytes); err != nil {
		return nil, fmt.Errorf("put manifest %s: %w", req.Reference, err)
	}
	return res, nil
}

type registryClient struct {
	baseURL     string
	registry    string
	repo        string
	mountFrom   []string
	username    string
	password    string
	httpClient  *http.Client
	bearerToken string
	pullOnly    bool
}

func (c *registryClient) pushBlob(ctx context.Context, digest, blobPath string, size int64) (BlobPushStatus, error) {
	// 1. Check if blob already exists in target repository.
	exists, err := c.blobExists(ctx, digest)
	if err != nil {
		return BlobPushStatus{}, err
	}
	if exists {
		return BlobPushStatus{Digest: digest, SizeBytes: size, Action: "exists"}, nil
	}

	// 2. Attempt OCI cross-repo blob mount from each candidate source repo.
	var uploadLoc string
	for _, srcRepo := range c.mountFrom {
		srcRepo = strings.TrimPrefix(strings.TrimSpace(srcRepo), c.registry+"/")
		if srcRepo == "" || srcRepo == c.repo {
			continue
		}
		mounted, loc, err := c.tryMountBlob(ctx, digest, srcRepo)
		if err != nil {
			// Fall back to direct upload if registry rejects mount query.
			continue
		}
		if mounted {
			return BlobPushStatus{
				Digest:      digest,
				SizeBytes:   size,
				Action:      "mounted",
				MountedFrom: srcRepo,
			}, nil
		}
		if loc != "" {
			uploadLoc = loc
		}
	}

	// 3. Initiate upload session if mount did not already return a session Location.
	if uploadLoc == "" {
		loc, err := c.startUpload(ctx)
		if err != nil {
			return BlobPushStatus{}, err
		}
		uploadLoc = loc
	}

	// 4. Stream blob directly from disk with monolithic PUT.
	if err := c.uploadBlobToLocation(ctx, uploadLoc, digest, blobPath, size); err != nil {
		return BlobPushStatus{}, err
	}
	return BlobPushStatus{
		Digest:        digest,
		SizeBytes:     size,
		Action:        "uploaded",
		UploadedBytes: size,
	}, nil
}

func (c *registryClient) blobExists(ctx context.Context, digest string) (bool, error) {
	u := fmt.Sprintf("%s/v2/%s/blobs/%s", c.baseURL, c.repo, digest)
	resp, err := c.doAuth(ctx, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
	})
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	switch resp.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	default:
		return false, fmt.Errorf("HEAD %s: HTTP %d", u, resp.StatusCode)
	}
}

func (c *registryClient) tryMountBlob(ctx context.Context, digest, fromRepo string) (mounted bool, location string, err error) {
	q := url.Values{}
	q.Set("mount", digest)
	q.Set("from", fromRepo)
	u := fmt.Sprintf("%s/v2/%s/blobs/uploads/?%s", c.baseURL, c.repo, q.Encode())
	resp, err := c.doAuth(ctx, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	})
	if err != nil {
		return false, "", err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)

	switch resp.StatusCode {
	case http.StatusCreated:
		return true, "", nil
	case http.StatusAccepted:
		return false, resp.Header.Get("Location"), nil
	default:
		return false, "", fmt.Errorf("mount %s from %s: HTTP %d", digest, fromRepo, resp.StatusCode)
	}
}

func (c *registryClient) startUpload(ctx context.Context) (string, error) {
	u := fmt.Sprintf("%s/v2/%s/blobs/uploads/", c.baseURL, c.repo)
	resp, err := c.doAuth(ctx, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusAccepted {
		return "", fmt.Errorf("POST %s: HTTP %d (%s)", u, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	loc := resp.Header.Get("Location")
	if loc == "" {
		return "", errors.New("registry did not return upload Location header")
	}
	return loc, nil
}

func (c *registryClient) uploadBlobToLocation(ctx context.Context, location, digest, blobPath string, size int64) error {
	putURL, err := resolveUploadURL(c.baseURL, location, digest)
	if err != nil {
		return err
	}
	resp, err := c.doAuth(ctx, func() (*http.Request, error) {
		f, err := os.Open(blobPath)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, putURL, f)
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		req.ContentLength = size
		req.Header.Set("Content-Type", "application/octet-stream")
		req.GetBody = func() (io.ReadCloser, error) {
			return os.Open(blobPath)
		}
		return req, nil
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("PUT blob %s: HTTP %d (%s)", digest, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (c *registryClient) putManifest(ctx context.Context, tag, mediaType string, data []byte) error {
	u := fmt.Sprintf("%s/v2/%s/manifests/%s", c.baseURL, c.repo, tag)
	resp, err := c.doAuth(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		req.ContentLength = int64(len(data))
		req.Header.Set("Content-Type", mediaType)
		return req, nil
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("PUT manifest %s: HTTP %d (%s)", u, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

func (c *registryClient) doAuth(ctx context.Context, makeReq func() (*http.Request, error)) (*http.Response, error) {
	req, err := makeReq()
	if err != nil {
		return nil, err
	}
	c.attachAuth(req)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}

	wwwAuth := resp.Header.Get("WWW-Authenticate")
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	if err := c.exchangeToken(ctx, wwwAuth); err != nil {
		return nil, err
	}

	retryReq, err := makeReq()
	if err != nil {
		return nil, err
	}
	c.attachAuth(retryReq)
	return c.httpClient.Do(retryReq)
}

func (c *registryClient) attachAuth(req *http.Request) {
	if !strings.EqualFold(req.URL.Host, c.registry) {
		return
	}
	if c.bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearerToken)
	} else if c.username != "" || c.password != "" {
		req.SetBasicAuth(c.username, c.password)
	}
}

func (c *registryClient) exchangeToken(ctx context.Context, wwwAuth string) error {
	if !strings.HasPrefix(wwwAuth, "Bearer ") {
		return fmt.Errorf("unauthorized (WWW-Authenticate: %q)", wwwAuth)
	}
	params := parseAuthParams(strings.TrimPrefix(wwwAuth, "Bearer "))
	realm := params["realm"]
	if realm == "" {
		return fmt.Errorf("bearer challenge missing realm: %q", wwwAuth)
	}

	u, err := url.Parse(realm)
	if err != nil {
		return err
	}
	q := u.Query()
	if svc := params["service"]; svc != "" {
		q.Set("service", svc)
	}
	// Always request push/pull scope on target repo plus pull scope on mountFrom
	// source repositories in a single exchange (even when triggered by an initial
	// HEAD challenge that only advertised :pull), splitting whitespace-delimited
	// scopes cleanly without duplicates.
	seenScope := make(map[string]struct{})
	addScope := func(sc string) {
		if sc == "" {
			return
		}
		if _, ok := seenScope[sc]; ok {
			return
		}
		seenScope[sc] = struct{}{}
		q.Add("scope", sc)
	}
	targetPullOnly := fmt.Sprintf("repository:%s:pull", c.repo)
	if c.pullOnly {
		addScope(targetPullOnly)
	} else {
		addScope(fmt.Sprintf("repository:%s:pull,push", c.repo))
	}
	for _, sc := range strings.Fields(params["scope"]) {
		if !c.pullOnly && sc == targetPullOnly {
			continue
		}
		addScope(sc)
	}
	for _, src := range c.mountFrom {
		src = strings.TrimPrefix(strings.TrimSpace(src), c.registry+"/")
		if src != "" && src != c.repo {
			addScope(fmt.Sprintf("repository:%s:pull", src))
		}
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	if c.username != "" || c.password != "" {
		req.SetBasicAuth(c.username, c.password)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("fetch bearer token: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("bearer token endpoint returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var tokResp struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &tokResp); err != nil {
		return fmt.Errorf("parse token response: %w", err)
	}
	tok := tokResp.Token
	if tok == "" {
		tok = tokResp.AccessToken
	}
	if tok == "" {
		return errors.New("bearer token response contained empty token")
	}
	c.bearerToken = tok
	return nil
}

func parseAuthParams(s string) map[string]string {
	out := make(map[string]string)
	for len(s) > 0 {
		s = strings.TrimLeft(s, " ,")
		eq := strings.IndexByte(s, '=')
		if eq <= 0 {
			break
		}
		key := strings.TrimSpace(s[:eq])
		s = s[eq+1:]
		var val string
		if strings.HasPrefix(s, `"`) {
			s = s[1:]
			end := strings.IndexByte(s, '"')
			if end < 0 {
				val = s
				s = ""
			} else {
				val = s[:end]
				s = s[end+1:]
			}
		} else {
			comma := strings.IndexByte(s, ',')
			if comma < 0 {
				val = strings.TrimSpace(s)
				s = ""
			} else {
				val = strings.TrimSpace(s[:comma])
				s = s[comma+1:]
			}
		}
		out[strings.ToLower(key)] = val
	}
	return out
}

func resolveUploadURL(baseURL, location, digest string) (string, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	loc, err := url.Parse(location)
	if err != nil {
		return "", err
	}
	full := base.ResolveReference(loc)
	q := full.Query()
	q.Set("digest", digest)
	full.RawQuery = q.Encode()
	return full.String(), nil
}

func isLocalRegistry(registry string) bool {
	host := registry
	if idx := strings.LastIndexByte(registry, ':'); idx > 0 && !strings.Contains(registry[idx:], "]") {
		host = registry[:idx]
	}
	return host == "localhost" || host == "127.0.0.1" || host == "[::1]"
}

func resolveCredentials(registry, user, pass string) (string, string) {
	if user != "" || pass != "" {
		return user, pass
	}
	if u, p := os.Getenv("DQD_REGISTRY_USER"), os.Getenv("DQD_REGISTRY_TOKEN"); u != "" || p != "" {
		return u, p
	}
	if registry == "ghcr.io" {
		if tok := os.Getenv("GHCR_TOKEN"); tok != "" {
			u := os.Getenv("GITHUB_ACTOR")
			if u == "" {
				u = "token"
			}
			return u, tok
		}
		if tok := os.Getenv("GITHUB_TOKEN"); tok != "" {
			u := os.Getenv("GITHUB_ACTOR")
			if u == "" {
				u = "token"
			}
			return u, tok
		}
	}
	return readDockerConfigCredentials(registry)
}

func readDockerConfigCredentials(registry string) (string, string) {
	cfgDir := os.Getenv("DOCKER_CONFIG")
	if cfgDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", ""
		}
		cfgDir = filepath.Join(home, ".docker")
	}
	data, err := os.ReadFile(filepath.Join(cfgDir, "config.json"))
	if err != nil {
		return "", ""
	}
	var cfg struct {
		Auths       map[string]struct{ Auth string `json:"auth"` } `json:"auths"`
		CredsStore  string                                         `json:"credsStore"`
		CredHelpers map[string]string                              `json:"credHelpers"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return "", ""
	}

	keys := []string{registry, "https://" + registry, "https://" + registry + "/v1/"}
	for _, k := range keys {
		if entry, ok := cfg.Auths[k]; ok && entry.Auth != "" {
			if decoded, err := base64.StdEncoding.DecodeString(entry.Auth); err == nil {
				if u, p, ok := strings.Cut(string(decoded), ":"); ok {
					return u, p
				}
			}
		}
	}

	helper := cfg.CredHelpers[registry]
	if helper == "" {
		helper = cfg.CredsStore
	}
	if helper != "" {
		cmd := exec.Command("docker-credential-"+helper, "get")
		cmd.Stdin = strings.NewReader(registry)
		if out, err := cmd.Output(); err == nil {
			var cred struct {
				Username string `json:"Username"`
				Secret   string `json:"Secret"`
			}
			if err := json.Unmarshal(out, &cred); err == nil {
				return cred.Username, cred.Secret
			}
		}
	}
	return "", ""
}
