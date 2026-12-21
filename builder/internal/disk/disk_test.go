package disk

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ctrsploit/dqd/builder/internal/fsstream"
	"github.com/ctrsploit/dqd/builder/spec"
)

func TestBuildSquashFSFromTarStreamPreservesMetadata(t *testing.T) {
	if !HasTool(spec.FormatSquashFS) {
		t.Skip("sqfstar not installed")
	}

	var layerBuf bytes.Buffer
	tw := tar.NewWriter(&layerBuf)
	mustWrite := func(h *tar.Header, body []byte) {
		h.Format = tar.FormatPAX
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatalf("write header %q: %v", h.Name, err)
		}
		if len(body) > 0 {
			if _, err := tw.Write(body); err != nil {
				t.Fatalf("write body %q: %v", h.Name, err)
			}
		}
	}
	mustWrite(&tar.Header{Name: "bin/", Typeflag: tar.TypeDir, Mode: 0o755}, nil)
	mustWrite(&tar.Header{
		Name:     "bin/hello",
		Typeflag: tar.TypeReg,
		Mode:     0o4755,
		Uid:      1234,
		Gid:      5678,
		PAXRecords: map[string]string{
			"SCHILY.xattr.security.selinux": "system_u:object_r:bin_t:s0",
		},
	}, []byte("hello-dqd\n"))
	mustWrite(&tar.Header{
		Name:     "dev/null",
		Typeflag: tar.TypeChar,
		Mode:     0o666,
		Devmajor: 1,
		Devminor: 3,
	}, nil)
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}

	rawLayer := layerBuf.Bytes()
	openers := []fsstream.LayerOpener{
		func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(rawLayer)), nil
		},
	}
	tree, err := fsstream.MergeLayers(openers, fsstream.MergeOptions{})
	if err != nil {
		t.Fatalf("MergeLayers: %v", err)
	}

	outImg := filepath.Join(t.TempDir(), "test.sqfs")
	res, err := BuildFromTarStream(context.Background(), spec.FormatSquashFS, Options{SquashFSComp: "lz4"}, outImg, func(w io.Writer) error {
		return tree.WriteTar(openers, t.TempDir(), w)
	})
	if err != nil {
		t.Fatalf("BuildFromTarStream: %v", err)
	}
	if res.SizeBytes <= 0 || !strings.HasPrefix(res.SHA256, "sha256:") {
		t.Fatalf("unexpected build result: %+v", res)
	}

	// Rebuilding identical input must produce bit-for-bit identical output.
	outImg2 := filepath.Join(t.TempDir(), "test2.sqfs")
	res2, err := BuildFromTarStream(context.Background(), spec.FormatSquashFS, Options{SquashFSComp: "lz4"}, outImg2, func(w io.Writer) error {
		return tree.WriteTar(openers, t.TempDir(), w)
	})
	if err != nil {
		t.Fatalf("BuildFromTarStream (2nd pass): %v", err)
	}
	if res.SHA256 != res2.SHA256 {
		t.Fatalf("squashfs output not reproducible: %s vs %s", res.SHA256, res2.SHA256)
	}

	// Verify image contents & metadata via unsquashfs -lln (pure userspace, non-root).
	if _, err := exec.LookPath("unsquashfs"); err == nil {
		out, err := exec.Command("unsquashfs", "-lln", outImg).CombinedOutput()
		if err != nil {
			t.Fatalf("unsquashfs -lln failed: %v (%s)", err, string(out))
		}
		listing := string(out)
		if !strings.Contains(listing, "1234/5678") || !strings.Contains(listing, "bin/hello") {
			t.Fatalf("expected uid/gid 1234/5678 for bin/hello in listing:\n%s", listing)
		}
		if !strings.Contains(listing, "rwsr-xr-x") {
			t.Fatalf("expected setuid mode rwsr-xr-x in listing:\n%s", listing)
		}
		if !strings.Contains(listing, "1,  3") && !strings.Contains(listing, "1, 3") {
			t.Fatalf("expected char device 1,3 in listing:\n%s", listing)
		}
	}
}

func TestDeterministicUUID(t *testing.T) {
	u1 := deterministicUUID("dqd-rootfs:00-ubuntu-24.04")
	u2 := deterministicUUID("dqd-rootfs:00-ubuntu-24.04")
	u3 := deterministicUUID("dqd-rootfs:01-runc-v1.5.2")
	if u1 != u2 {
		t.Fatalf("same seed produced different UUIDs: %s vs %s", u1, u2)
	}
	if u1 == u3 {
		t.Fatalf("different seeds produced colliding UUID: %s", u1)
	}
	if u1 == "00000000-0000-0000-0000-000000000000" || len(u1) != 36 {
		t.Fatalf("unexpected UUID format: %s", u1)
	}
}
