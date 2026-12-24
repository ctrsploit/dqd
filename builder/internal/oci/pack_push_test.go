package oci

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ctrsploit/dqd/builder/spec"
)

func createFakeBundle(t *testing.T, dir string, layers []struct{ id, name, data string }, kernelImg string) {
	t.Helper()
	writeHash := func(rel, body string) (string, int64) {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
		sum := sha256.Sum256([]byte(body))
		return "sha256:" + hex.EncodeToString(sum[:]), int64(len(body))
	}

	kver := "6.8.0-79-generic"
	vmlinuzSHA, _ := writeHash("kernel/"+kver+"/vmlinuz", kernelImg)
	bootSHA, _ := writeHash("kernel/"+kver+"/boot-modules.cpio.gz", "BOOT-MODS")
	modsSHA, _ := writeHash("kernel/"+kver+"/modules.img", "MODULES-IMG")

	km := &spec.KernelMeta{
		SchemaVersion: spec.CurrentSchemaVersion,
		Arch:          spec.ArchAMD64,
		Version:       kver,
		KernelRelease: spec.KernelRelease{Major: 6, Minor: 8, Patch: 0},
		Artifacts: spec.KernelArtifacts{
			Image:             "vmlinuz",
			ImageSHA256:       vmlinuzSHA,
			BootModules:       "boot-modules.cpio.gz",
			BootModulesSHA256: bootSHA,
			ModulesImg:        "modules.img",
			ModulesImgSHA256:  modsSHA,
			ModulesFormat:     spec.FormatEROFS,
		},
		Capabilities: spec.KernelCapabilities{
			FS: spec.FSCapabilities{
				EROFS:        true,
				EROFSProfile: spec.EROFSProfile54LZ4HC,
				OverlayFS:    true,
				Ext4:         true,
			},
			Virtio: spec.VirtioCapabilities{Blk: true, Serial: true},
		},
	}
	kmBytes, err := spec.MarshalKernelMeta(km)
	if err != nil {
		t.Fatalf("MarshalKernelMeta: %v", err)
	}
	metaSHA, _ := writeHash("kernel/"+kver+"/kernel-meta.json", string(kmBytes))

	var rootfsLayers []spec.RootfsLayer
	for i, l := range layers {
		rel := "layers/" + l.name
		sha, sz := writeHash(rel, l.data)
		rootfsLayers = append(rootfsLayers, spec.RootfsLayer{
			ID:        l.id,
			Serial:    spec.LayerSerial(i),
			Path:      rel,
			Format:    spec.FormatEROFS,
			SizeBytes: sz,
			SHA256:    sha,
		})
	}

	m := &spec.VMManifest{
		SchemaVersion: spec.CurrentSchemaVersion,
		Arch:          spec.ArchAMD64,
		StorageMode:   spec.StorageModeLayeredOverlay,
		Kernel: spec.KernelRef{
			Version:    kver,
			Dir:        "kernel/" + kver,
			MetaSHA256: metaSHA,
		},
		RootfsLayers: rootfsLayers,
		RWDisk: spec.RWDisk{
			Serial: spec.RWDiskSerial,
			SizeMB: 10240,
			Format: spec.FormatQCOW2,
		},
		Guest: spec.GuestSpec{
			Init:    "/sbin/init",
			Console: "ttyS0",
			SSHPort: 22,
		},
		Provenance: spec.Provenance{SourceImageDigest: metaSHA},
	}
	mBytes, err := spec.MarshalManifest(m)
	if err != nil {
		t.Fatalf("MarshalManifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vm-manifest.json"), mBytes, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
}

func TestPackDeterminismAndCrossEnvSharedDigests(t *testing.T) {
	rtDir := t.TempDir()
	WriteTestLayout(t, rtDir, spec.ArchAMD64, [][]byte{makeSingleFileTar(t, "usr/local/bin/dqd-launch", "LAUNCH")}, true)

	baseBundle := t.TempDir()
	createFakeBundle(t, baseBundle, []struct{ id, name, data string }{
		{"00-ubuntu-24.04", "00-base.erofs", "SHARED-UBUNTU-EROFS-BYTES"},
	}, "SHARED-VMLINUZ")

	runcBundle := t.TempDir()
	createFakeBundle(t, runcBundle, []struct{ id, name, data string }{
		{"00-ubuntu-24.04", "00-base.erofs", "SHARED-UBUNTU-EROFS-BYTES"},
		{"01-runc-v1.5.2", "01-runc.erofs", "RUNC-DELTA-BYTES"},
	}, "SHARED-VMLINUZ")

	baseOut1 := t.TempDir()
	resBase1, err := Pack(PackRequest{RuntimeOCIDir: rtDir, BundleDir: baseBundle, OutOCIDir: baseOut1})
	if err != nil {
		t.Fatalf("Pack base1: %v", err)
	}

	baseOut2 := t.TempDir()
	resBase2, err := Pack(PackRequest{RuntimeOCIDir: rtDir, BundleDir: baseBundle, OutOCIDir: baseOut2})
	if err != nil {
		t.Fatalf("Pack base2: %v", err)
	}
	if resBase1.ManifestDigest != resBase2.ManifestDigest {
		t.Fatalf("non-deterministic pack manifest digest: %s != %s", resBase1.ManifestDigest, resBase2.ManifestDigest)
	}

	runcOut := t.TempDir()
	resRunc, err := Pack(PackRequest{RuntimeOCIDir: rtDir, BundleDir: runcBundle, OutOCIDir: runcOut})
	if err != nil {
		t.Fatalf("Pack runc: %v", err)
	}

	roleDigest := func(layers []PackedLayerInfo, role string) string {
		for _, l := range layers {
			if l.Role == role {
				return l.Digest
			}
		}
		t.Fatalf("missing layer role %q", role)
		return ""
	}

	// Runtime, 00-base OS layer, and Kernel layer must have IDENTICAL OCI digests across both images.
	for _, role := range []string{"runtime[0]", "rootfs:00-ubuntu-24.04", "kernel:6.8.0-79-generic"} {
		dBase := roleDigest(resBase1.Layers, role)
		dRunc := roleDigest(resRunc.Layers, role)
		if dBase != dRunc {
			t.Fatalf("shared layer %q digest mismatch: base=%s runc=%s", role, dBase, dRunc)
		}
	}
}

func TestPushWithBearerAuthAndCrossRepoMount(t *testing.T) {
	rtDir := t.TempDir()
	WriteTestLayout(t, rtDir, spec.ArchAMD64, [][]byte{makeSingleFileTar(t, "usr/local/bin/dqd-launch", "LAUNCH")}, true)

	baseBundle := t.TempDir()
	createFakeBundle(t, baseBundle, []struct{ id, name, data string }{
		{"00-ubuntu-24.04", "00-base.erofs", "SHARED-UBUNTU-EROFS-BYTES"},
	}, "SHARED-VMLINUZ")
	baseOCI := t.TempDir()
	if _, err := Pack(PackRequest{RuntimeOCIDir: rtDir, BundleDir: baseBundle, OutOCIDir: baseOCI}); err != nil {
		t.Fatalf("Pack base: %v", err)
	}

	runcBundle := t.TempDir()
	createFakeBundle(t, runcBundle, []struct{ id, name, data string }{
		{"00-ubuntu-24.04", "00-base.erofs", "SHARED-UBUNTU-EROFS-BYTES"},
		{"01-runc-v1.5.2", "01-runc.erofs", "RUNC-DELTA-BYTES"},
	}, "SHARED-VMLINUZ")
	runcOCI := t.TempDir()
	if _, err := Pack(PackRequest{RuntimeOCIDir: rtDir, BundleDir: runcBundle, OutOCIDir: runcOCI}); err != nil {
		t.Fatalf("Pack runc: %v", err)
	}

	// Minimal in-memory OCI Distribution v1.1 registry with Bearer auth + ?mount=&from=.
	var mu sync.Mutex
	repoBlobs := make(map[string]map[string][]byte) // repo -> digest -> bytes
	manifests := make(map[string][]byte)
	var tokenScopes []string
	tokenExchanges := 0

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			mu.Lock()
			tokenExchanges++
			scopes := r.URL.Query()["scope"]
			tokenScopes = append(tokenScopes, scopes...)
			mu.Unlock()
			// Issue a token encoding granted scopes so POST/PUT can verify pull,push was granted.
			tok := "tok:" + strings.Join(scopes, "|")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token":"` + tok + `"}`))
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/v2/")
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer tok:") {
			// Mimic GHCR: HEAD challenge only advertises :pull scope.
			repoPart := strings.Split(rest, "/blobs/")[0]
			repoPart = strings.Split(repoPart, "/manifests/")[0]
			scope := "repository:" + repoPart + ":pull"
			if r.Method != http.MethodHead && r.Method != http.MethodGet {
				scope = "repository:" + repoPart + ":pull,push"
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="test-reg",scope="`+scope+`"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost || r.Method == http.MethodPut {
			if !strings.Contains(auth, ":pull,push") {
				w.WriteHeader(http.StatusForbidden)
				return
			}
		}

		// Paths: /v2/<repo>/blobs/<digest> | /v2/<repo>/blobs/uploads/... | /v2/<repo>/manifests/<tag>
		mu.Lock()
		defer mu.Unlock()

		switch {
		case strings.Contains(rest, "/blobs/uploads/"):
			repo, tail, _ := strings.Cut(rest, "/blobs/uploads/")
			if repoBlobs[repo] == nil {
				repoBlobs[repo] = make(map[string][]byte)
			}
			if r.Method == http.MethodPost {
				mountDigest := r.URL.Query().Get("mount")
				fromRepo := r.URL.Query().Get("from")
				if mountDigest != "" && fromRepo != "" {
					if data, ok := repoBlobs[fromRepo][mountDigest]; ok {
						repoBlobs[repo][mountDigest] = data
						w.WriteHeader(http.StatusCreated)
						return
					}
				}
				w.Header().Set("Location", "/v2/"+repo+"/blobs/uploads/session-1")
				w.WriteHeader(http.StatusAccepted)
				return
			}
			if r.Method == http.MethodPut && tail != "" {
				dgst := r.URL.Query().Get("digest")
				body, _ := io.ReadAll(r.Body)
				repoBlobs[repo][dgst] = body
				w.WriteHeader(http.StatusCreated)
				return
			}

		case strings.Contains(rest, "/blobs/"):
			repo, dgst, _ := strings.Cut(rest, "/blobs/")
			if _, ok := repoBlobs[repo][dgst]; ok {
				w.WriteHeader(http.StatusOK)
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return

		case strings.Contains(rest, "/manifests/"):
			if r.Method == http.MethodPut {
				body, _ := io.ReadAll(r.Body)
				manifests[rest] = body
				w.WriteHeader(http.StatusCreated)
				return
			}
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	registry := u.Host

	// Push base image.
	basePush, err := Push(context.Background(), PushRequest{
		OCILayoutDir: baseOCI,
		Reference:    registry + "/ns/ubuntu-24.04:v2",
		PlainHTTP:    true,
		HTTPClient:   srv.Client(),
	})
	if err != nil {
		t.Fatalf("Push base: %v", err)
	}
	if basePush.TotalUploaded == 0 {
		t.Fatal("expected non-zero uploaded bytes for initial base push")
	}

	// Push runc image mounting shared blobs from ns/ubuntu-24.04.
	runcPush, err := Push(context.Background(), PushRequest{
		OCILayoutDir: runcOCI,
		Reference:    registry + "/ns/runc-v1.5.2:v2",
		MountFrom:    []string{"ns/ubuntu-24.04"},
		PlainHTTP:    true,
		HTTPClient:   srv.Client(),
	})
	if err != nil {
		t.Fatalf("Push runc: %v", err)
	}

	mountedCount := 0
	for _, b := range runcPush.Blobs {
		if b.Action == "mounted" && b.MountedFrom == "ns/ubuntu-24.04" {
			mountedCount++
		}
	}
	// runtime[0] + 00-ubuntu-24.04 + kernel = 3 shared layers mounted with zero upload!
	if mountedCount != 3 {
		t.Fatalf("expected 3 cross-repo mounted blobs (runtime + base + kernel), got %d: %+v", mountedCount, runcPush.Blobs)
	}

	// Verify Bearer token request included pull scope on mountFrom repo and only exchanged once per push.
	foundPullScope := false
	foundPushScope := false
	for _, sc := range tokenScopes {
		if sc == "repository:ns/ubuntu-24.04:pull" {
			foundPullScope = true
		}
		if sc == "repository:ns/runc-v1.5.2:pull,push" {
			foundPushScope = true
		}
	}
	if !foundPullScope || !foundPushScope {
		t.Fatalf("expected pull,push on target and pull on mountFrom in token scopes, got %v", tokenScopes)
	}
	if tokenExchanges != 2 {
		t.Fatalf("expected exactly 1 token exchange per push (2 total), got %d (scopes=%v)", tokenExchanges, tokenScopes)
	}

	// Verify remote manifests share exact identical prefix layers [0]=runtime, [1]=00-base, [2]=kernel.
	var baseMF, runcMF Manifest
	_ = json.Unmarshal(manifests["ns/ubuntu-24.04/manifests/v2"], &baseMF)
	_ = json.Unmarshal(manifests["ns/runc-v1.5.2/manifests/v2"], &runcMF)
	if baseMF.Layers[0].Digest != runcMF.Layers[0].Digest ||
		baseMF.Layers[1].Digest != runcMF.Layers[1].Digest ||
		baseMF.Layers[2].Digest != runcMF.Layers[2].Digest {
		t.Fatalf("remote manifests do not share expected prefix layer digests:\nbase=%+v\nrunc=%+v", baseMF.Layers, runcMF.Layers)
	}
}

func TestPushDoesNotLeakAuthToExternalUploadHost(t *testing.T) {
	rtDir := t.TempDir()
	WriteTestLayout(t, rtDir, spec.ArchAMD64, [][]byte{makeSingleFileTar(t, "usr/local/bin/dqd-launch", "LAUNCH")}, true)
	bundle := t.TempDir()
	createFakeBundle(t, bundle, []struct{ id, name, data string }{
		{"00-base", "00-base.erofs", "DATA"},
	}, "VMLINUZ")
	outOCI := t.TempDir()
	if _, err := Pack(PackRequest{RuntimeOCIDir: rtDir, BundleDir: bundle, OutOCIDir: outOCI}); err != nil {
		t.Fatalf("Pack: %v", err)
	}

	var leakedAuth string
	storageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a := r.Header.Get("Authorization"); a != "" {
			leakedAuth = a
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusCreated)
	}))
	defer storageSrv.Close()

	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/blobs/uploads/"):
			w.Header().Set("Location", storageSrv.URL+"/presigned/upload?sig=ok")
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/manifests/"):
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer regSrv.Close()

	u, _ := url.Parse(regSrv.URL)
	if _, err := Push(context.Background(), PushRequest{
		OCILayoutDir: outOCI,
		Reference:    u.Host + "/ns/test:v2",
		Username:     "secret-user",
		Password:     "secret-pass",
		PlainHTTP:    true,
		HTTPClient:   regSrv.Client(),
	}); err != nil {
		t.Fatalf("Push: %v", err)
	}
	if leakedAuth != "" {
		t.Fatalf("registry Authorization header leaked to external storage host: %q", leakedAuth)
	}
}

func TestPullAndPackUncompressedRuntimeAndDockerLoadManifest(t *testing.T) {
	// Build an uncompressed runtime OCI layout (simulating `docker save`).
	uncompRT := t.TempDir()
	WriteTestLayout(t, uncompRT, spec.ArchAMD64, [][]byte{makeSingleFileTar(t, "usr/local/bin/dqd-launch", "LAUNCH")}, false)

	bundle := t.TempDir()
	createFakeBundle(t, bundle, []struct{ id, name, data string }{
		{"00-ubuntu-24.04", "00-base.erofs", "BASE-EROFS"},
	}, "VMLINUZ")

	packed1 := t.TempDir()
	res1, err := Pack(PackRequest{
		RuntimeOCIDir:  uncompRT,
		BundleDir:      bundle,
		OutOCIDir:      packed1,
		DockerLoadRefs: []string{"ghcr.io/ctrsploit/ubuntu-24.04:v0.5.0"},
	})
	if err != nil {
		t.Fatalf("Pack1: %v", err)
	}
	packed2 := t.TempDir()
	res2, err := Pack(PackRequest{
		RuntimeOCIDir:  uncompRT,
		BundleDir:      bundle,
		OutOCIDir:      packed2,
		DockerLoadRefs: []string{"ghcr.io/ctrsploit/ubuntu-24.04:v0.5.0"},
	})
	if err != nil {
		t.Fatalf("Pack2: %v", err)
	}
	if res1.ManifestDigest != res2.ManifestDigest {
		t.Fatalf("uncompressed runtime normalization not deterministic: %s != %s", res1.ManifestDigest, res2.ManifestDigest)
	}
	// Verify manifest.json was written with expected RepoTags.
	dmBytes, err := os.ReadFile(filepath.Join(packed1, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	if !strings.Contains(string(dmBytes), "ghcr.io/ctrsploit/ubuntu-24.04:v0.5.0") {
		t.Fatalf("manifest.json missing RepoTags: %s", string(dmBytes))
	}

	// Serve packed1 from an in-memory registry and verify Pull round-trip preserves exact digests.
	layout, err := OpenLayout(packed1)
	if err != nil {
		t.Fatalf("OpenLayout: %v", err)
	}
	img, err := layout.ResolveImage(spec.ArchAMD64)
	if err != nil {
		t.Fatalf("ResolveImage: %v", err)
	}
	mfBytes, _ := layout.ReadBlob(img.ManifestDigest)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/v2/ns/ubuntu/")
		switch {
		case strings.HasPrefix(rest, "manifests/"):
			w.Header().Set("Content-Type", MediaTypeOCIImageManifest)
			_, _ = w.Write(mfBytes)
		case strings.HasPrefix(rest, "blobs/"):
			dgst := strings.TrimPrefix(rest, "blobs/")
			p, err := layout.BlobPath(dgst)
			if err != nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			b, err := os.ReadFile(p)
			if err != nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(b)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	pulledDir := t.TempDir()
	pullRes, err := Pull(context.Background(), PullRequest{
		Reference:  u.Host + "/ns/ubuntu:v0.5.0",
		OutOCIDir:  pulledDir,
		Arch:       spec.ArchAMD64,
		PlainHTTP:  true,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if pullRes.ManifestDigest != res1.ManifestDigest {
		t.Fatalf("pulled manifest digest %s != pushed %s", pullRes.ManifestDigest, res1.ManifestDigest)
	}
	pulledLayout, err := OpenLayout(pulledDir)
	if err != nil {
		t.Fatalf("OpenLayout pulled: %v", err)
	}
	pulledImg, err := pulledLayout.ResolveImage(spec.ArchAMD64)
	if err != nil {
		t.Fatalf("ResolveImage pulled: %v", err)
	}
	if len(pulledImg.Layers) != len(img.Layers) {
		t.Fatalf("layer count mismatch: got %d want %d", len(pulledImg.Layers), len(img.Layers))
	}

	// Verify Pull follows OCI Image Index and rejects tampered platform manifest digest.
	idxObj := Index{
		SchemaVersion: 2,
		MediaType:     MediaTypeOCIImageIndex,
		Manifests: []Descriptor{{
			MediaType: MediaTypeOCIImageManifest,
			Digest:    res1.ManifestDigest,
			Size:      int64(len(mfBytes)),
			Platform:  &Platform{OS: "linux", Architecture: "amd64"},
		}},
	}
	idxBytes, _ := json.Marshal(idxObj)
	tamper := false
	idxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/v2/ns/ubuntu/")
		switch {
		case rest == "manifests/v0.5.0":
			w.Header().Set("Content-Type", MediaTypeOCIImageIndex)
			_, _ = w.Write(idxBytes)
		case rest == "manifests/"+res1.ManifestDigest:
			w.Header().Set("Content-Type", MediaTypeOCIImageManifest)
			if tamper {
				_, _ = w.Write(append(append([]byte(nil), mfBytes...), ' '))
				return
			}
			_, _ = w.Write(mfBytes)
		case strings.HasPrefix(rest, "blobs/"):
			dgst := strings.TrimPrefix(rest, "blobs/")
			p, err := layout.BlobPath(dgst)
			if err != nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			b, _ := os.ReadFile(p)
			_, _ = w.Write(b)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer idxSrv.Close()

	iu, _ := url.Parse(idxSrv.URL)
	if _, err := Pull(context.Background(), PullRequest{
		Reference:  iu.Host + "/ns/ubuntu:v0.5.0",
		OutOCIDir:  t.TempDir(),
		Arch:       spec.ArchAMD64,
		PlainHTTP:  true,
		HTTPClient: idxSrv.Client(),
	}); err != nil {
		t.Fatalf("Pull via index: %v", err)
	}
	tamper = true
	if _, err := Pull(context.Background(), PullRequest{
		Reference:  iu.Host + "/ns/ubuntu:v0.5.0",
		OutOCIDir:  t.TempDir(),
		Arch:       spec.ArchAMD64,
		PlainHTTP:  true,
		HTTPClient: idxSrv.Client(),
	}); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("expected platform manifest digest mismatch error, got %v", err)
	}
}

func TestPackSharedSeededDataPrefixBeforeNodeDelta(t *testing.T) {
	rtDir := t.TempDir()
	WriteTestLayout(t, rtDir, spec.ArchAMD64, [][]byte{makeSingleFileTar(t, "usr/local/bin/dqd-launch", "LAUNCH")}, true)

	addSeededData := func(bundleDir string) {
		t.Helper()
		mPath := filepath.Join(bundleDir, "vm-manifest.json")
		mb, err := os.ReadFile(mPath)
		if err != nil {
			t.Fatalf("read manifest: %v", err)
		}
		m, err := spec.ParseManifest(mb)
		if err != nil {
			t.Fatalf("parse manifest: %v", err)
		}
		writeData := func(id, mp, serial, body string) spec.DataMount {
			rel := "data/data-" + id + ".base.qcow2"
			full := filepath.Join(bundleDir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatalf("mkdir data: %v", err)
			}
			if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
				t.Fatalf("write data: %v", err)
			}
			sum := sha256.Sum256([]byte(body))
			return spec.DataMount{
				ID:         id,
				Mountpoint: mp,
				Mode:       spec.DataMountSeeded,
				Serial:     serial,
				BaseImage:  rel,
				BaseFormat: spec.FormatQCOW2,
				BaseSHA256: "sha256:" + hex.EncodeToString(sum[:]),
			}
		}
		m.DataMounts = []spec.DataMount{
			writeData("containerd", "/var/lib/containerd", "dqd-data-00", "SHARED-CONTAINERD-QCOW2"),
			writeData("fuse", "/var/lib/containerd-fuse-overlayfs", "dqd-data-01", "SHARED-FUSE-QCOW2"),
		}
		out, err := spec.MarshalManifest(m)
		if err != nil {
			t.Fatalf("marshal manifest: %v", err)
		}
		if err := os.WriteFile(mPath, out, 0o644); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
	}

	masterBundle := t.TempDir()
	createFakeBundle(t, masterBundle, []struct{ id, name, data string }{
		{"00-k8s-base", "00-base.erofs", "SHARED-K8S-BASE"},
		{"01-k8s-master", "01-master.erofs", "MASTER-ONLY-DELTA"},
	}, "SHARED-VMLINUZ")
	addSeededData(masterBundle)

	workerBundle := t.TempDir()
	createFakeBundle(t, workerBundle, []struct{ id, name, data string }{
		{"00-k8s-base", "00-base.erofs", "SHARED-K8S-BASE"},
		{"01-k8s-worker", "01-worker.erofs", "WORKER-ONLY-DELTA"},
	}, "SHARED-VMLINUZ")
	addSeededData(workerBundle)

	resMaster, err := Pack(PackRequest{RuntimeOCIDir: rtDir, BundleDir: masterBundle, OutOCIDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Pack master: %v", err)
	}
	resWorker, err := Pack(PackRequest{RuntimeOCIDir: rtDir, BundleDir: workerBundle, OutOCIDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Pack worker: %v", err)
	}

	// Expected contiguous shared prefix before node-specific 01-delta:
	// [0] runtime[0], [1] rootfs:00-k8s-base, [2] kernel:6.8.0-79-generic,
	// [3] data:containerd, [4] data:fuse.
	wantSharedRoles := []string{
		"runtime[0]",
		"rootfs:00-k8s-base",
		"kernel:6.8.0-79-generic",
		"data:containerd",
		"data:fuse",
	}
	if len(resMaster.Layers) != len(wantSharedRoles)+2 || len(resWorker.Layers) != len(wantSharedRoles)+2 {
		t.Fatalf("unexpected layer counts: master=%d worker=%d", len(resMaster.Layers), len(resWorker.Layers))
	}
	for i, wantRole := range wantSharedRoles {
		ml, wl := resMaster.Layers[i], resWorker.Layers[i]
		if ml.Role != wantRole || wl.Role != wantRole {
			t.Fatalf("layer %d role mismatch: master=%q worker=%q want=%q", i, ml.Role, wl.Role, wantRole)
		}
		if ml.Digest != wl.Digest || ml.DiffID != wl.DiffID {
			t.Fatalf("shared prefix layer %d (%s) mismatch: master=(%s,%s) worker=(%s,%s)",
				i, wantRole, ml.Digest, ml.DiffID, wl.Digest, wl.DiffID)
		}
	}
	if resMaster.Layers[5].Role != "rootfs:01-k8s-master" || resWorker.Layers[5].Role != "rootfs:01-k8s-worker" {
		t.Fatalf("expected node delta at index 5, got master=%q worker=%q", resMaster.Layers[5].Role, resWorker.Layers[5].Role)
	}
}

func TestPackCrossArchARM64GuestOnAMD64Runtime(t *testing.T) {
	rtAMD64 := t.TempDir()
	WriteTestLayout(t, rtAMD64, spec.ArchAMD64, [][]byte{makeSingleFileTar(t, "usr/local/bin/dqd-launch", "LAUNCH-AMD64")}, true)

	rtARM64 := t.TempDir()
	WriteTestLayout(t, rtARM64, spec.ArchARM64, [][]byte{makeSingleFileTar(t, "usr/local/bin/dqd-launch", "LAUNCH-ARM64")}, true)

	// Construct a valid arm64 guest bundle (Image + ttyAMA0).
	bundleDir := t.TempDir()
	writeHash := func(rel, body string) (string, int64) {
		full := filepath.Join(bundleDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
		sum := sha256.Sum256([]byte(body))
		return "sha256:" + hex.EncodeToString(sum[:]), int64(len(body))
	}
	kver := "6.8.0-163-generic"
	imgSHA, _ := writeHash("kernel/"+kver+"/Image", "UNCOMPRESSED-ARM64-IMAGE")
	bootSHA, _ := writeHash("kernel/"+kver+"/boot-modules.cpio.gz", "ARM64-BOOT-MODS")
	modsSHA, _ := writeHash("kernel/"+kver+"/modules.img", "ARM64-MODULES-IMG")
	layerSHA, layerSz := writeHash("layers/00-ubuntu.erofs", "ARM64-ROOTFS-EROFS")

	km := &spec.KernelMeta{
		SchemaVersion: spec.CurrentSchemaVersion,
		Arch:          spec.ArchARM64,
		Version:       kver,
		KernelRelease: spec.KernelRelease{Major: 6, Minor: 8, Patch: 0},
		Artifacts: spec.KernelArtifacts{
			Image:             "Image",
			ImageSHA256:       imgSHA,
			BootModules:       "boot-modules.cpio.gz",
			BootModulesSHA256: bootSHA,
			ModulesImg:        "modules.img",
			ModulesImgSHA256:  modsSHA,
			ModulesFormat:     spec.FormatEROFS,
		},
		Capabilities: spec.KernelCapabilities{
			FS:     spec.FSCapabilities{EROFS: true, EROFSProfile: spec.EROFSProfile54LZ4HC, OverlayFS: true, Ext4: true},
			Virtio: spec.VirtioCapabilities{Blk: true, Serial: true},
		},
	}
	kmBytes, err := spec.MarshalKernelMeta(km)
	if err != nil {
		t.Fatalf("MarshalKernelMeta: %v", err)
	}
	metaSHA, _ := writeHash("kernel/"+kver+"/kernel-meta.json", string(kmBytes))

	m := &spec.VMManifest{
		SchemaVersion: spec.CurrentSchemaVersion,
		Arch:          spec.ArchARM64,
		StorageMode:   spec.StorageModeLayeredOverlay,
		Kernel:        spec.KernelRef{Version: kver, Dir: "kernel/" + kver, MetaSHA256: metaSHA},
		RootfsLayers: []spec.RootfsLayer{{
			ID:        "00-ubuntu-24.04",
			Serial:    spec.LayerSerial(0),
			Path:      "layers/00-ubuntu.erofs",
			Format:    spec.FormatEROFS,
			SizeBytes: layerSz,
			SHA256:    layerSHA,
		}},
		RWDisk:     spec.RWDisk{Serial: spec.RWDiskSerial, SizeMB: 10240, Format: spec.FormatQCOW2},
		Guest:      spec.GuestSpec{Init: "/sbin/init", Console: "ttyAMA0", SSHPort: 22},
		Provenance: spec.Provenance{SourceImageDigest: metaSHA},
	}
	mBytes, err := spec.MarshalManifest(m)
	if err != nil {
		t.Fatalf("MarshalManifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "vm-manifest.json"), mBytes, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	// 1. Cross-arch pack: arm64 guest bundle on amd64 runtime (auto fallback when RuntimeArch is empty).
	outCross := t.TempDir()
	resCross, err := Pack(PackRequest{RuntimeOCIDir: rtAMD64, BundleDir: bundleDir, OutOCIDir: outCross})
	if err != nil {
		t.Fatalf("Pack cross-arch (auto): %v", err)
	}
	if resCross.Arch != spec.ArchAMD64 || resCross.GuestArch != spec.ArchARM64 {
		t.Fatalf("got arch=%s guest_arch=%s, want arch=amd64 guest_arch=arm64", resCross.Arch, resCross.GuestArch)
	}
	layoutCross, err := OpenLayout(outCross)
	if err != nil {
		t.Fatalf("OpenLayout cross: %v", err)
	}
	imgCross, err := layoutCross.ResolveImage(spec.ArchAMD64)
	if err != nil {
		t.Fatalf("ResolveImage(amd64) on cross-arch packed OCI: %v", err)
	}
	if imgCross.Arch != spec.ArchAMD64 {
		t.Fatalf("packed OCI arch=%s, want amd64", imgCross.Arch)
	}

	// 2. Native pack: same arm64 guest bundle on arm64 runtime.
	outNative := t.TempDir()
	resNative, err := Pack(PackRequest{
		RuntimeOCIDir: rtARM64,
		RuntimeArch:   spec.ArchARM64,
		BundleDir:     bundleDir,
		OutOCIDir:     outNative,
	})
	if err != nil {
		t.Fatalf("Pack native arm64: %v", err)
	}
	if resNative.Arch != spec.ArchARM64 || resNative.GuestArch != spec.ArchARM64 {
		t.Fatalf("got native arch=%s guest_arch=%s, want arm64/arm64", resNative.Arch, resNative.GuestArch)
	}

	// All guest layers (rootfs, kernel, manifest) must keep identical digests across amd64 & arm64 runtimes.
	for i := 1; i < len(resCross.Layers); i++ {
		if resCross.Layers[i].Digest != resNative.Layers[i].Digest {
			t.Fatalf("guest layer %s digest differs across runtimes: cross=%s native=%s",
				resCross.Layers[i].Role, resCross.Layers[i].Digest, resNative.Layers[i].Digest)
		}
	}
}
