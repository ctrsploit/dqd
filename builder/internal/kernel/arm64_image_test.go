package kernel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/ctrsploit/dqd/builder/internal/disk"
	"github.com/ctrsploit/dqd/builder/internal/fsstream"
	"github.com/ctrsploit/dqd/builder/spec"
)

func makeFakeARM64Image(efiStub bool, banner string) []byte {
	buf := make([]byte, 256+len(banner)+16)
	if efiStub {
		buf[0] = 'M'
		buf[1] = 'Z'
	}
	copy(buf[56:60], arm64ImageMagic)
	// Place a decoy format string before the actual banner to ensure scanner skips it.
	copy(buf[80:], "Linux version %s (%s)\x00")
	copy(buf[128:], banner)
	return buf
}

func makeFakeEFIZboot(compType string, payload []byte) []byte {
	const headerSize = 64
	out := make([]byte, headerSize+len(payload))
	out[0] = 'M'
	out[1] = 'Z'
	copy(out[4:8], "zimg")
	binary.LittleEndian.PutUint32(out[8:12], headerSize)
	binary.LittleEndian.PutUint32(out[12:16], uint32(len(payload)))
	copy(out[24:56], compType)
	copy(out[headerSize:], payload)
	return out
}

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(data); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func TestNormalizeARM64KernelImage(t *testing.T) {
	ctx := context.Background()
	rawImg := makeFakeARM64Image(true, "Linux version 6.8.0-163-generic (buildd@arm64) #166-Ubuntu SMP\n")

	// 1. Already uncompressed EFI-stubbed ARM64 Image ("MZ" + "ARM\x64" at 56) passes through untouched.
	got, err := normalizeARM64KernelImage(ctx, rawImg)
	if err != nil {
		t.Fatalf("uncompressed EFI-stubbed Image: %v", err)
	}
	if !bytes.Equal(got, rawImg) {
		t.Fatalf("uncompressed EFI-stubbed Image was modified")
	}

	// 2. Raw gzipped Image.gz (classic Ubuntu/Debian /boot/vmlinuz-*-generic).
	gzImg := gzipBytes(t, rawImg)
	got, err = normalizeARM64KernelImage(ctx, gzImg)
	if err != nil {
		t.Fatalf("gzipped Image.gz: %v", err)
	}
	if !bytes.Equal(got, rawImg) {
		t.Fatalf("gzipped Image.gz decompressed mismatch")
	}

	// 3. Linux EFI zboot wrapping gzip + 4-byte LE uncompressed size trailer.
	gzWithTrailer := append(append([]byte(nil), gzImg...), 0x00, 0x10, 0x00, 0x00)
	zbootGzip := makeFakeEFIZboot("gzip", gzWithTrailer)
	got, err = normalizeARM64KernelImage(ctx, zbootGzip)
	if err != nil {
		t.Fatalf("EFI zboot (gzip): %v", err)
	}
	if !bytes.Equal(got, rawImg) {
		t.Fatalf("EFI zboot (gzip) decompressed mismatch")
	}

	// 4. Linux EFI zboot wrapping zstd + 4-byte LE uncompressed size trailer (when zstd available).
	if _, err := exec.LookPath("zstd"); err == nil {
		cmd := exec.Command("zstd", "-q")
		cmd.Stdin = bytes.NewReader(rawImg)
		var zstBuf bytes.Buffer
		cmd.Stdout = &zstBuf
		if err := cmd.Run(); err != nil {
			t.Fatalf("zstd compress: %v", err)
		}
		zstWithTrailer := append(zstBuf.Bytes(), 0x00, 0x10, 0x00, 0x00)
		zbootZstd := makeFakeEFIZboot("zstd", zstWithTrailer)
		got, err = normalizeARM64KernelImage(ctx, zbootZstd)
		if err != nil {
			t.Fatalf("EFI zboot (zstd): %v", err)
		}
		if !bytes.Equal(got, rawImg) {
			t.Fatalf("EFI zboot (zstd) decompressed mismatch")
		}
	}

	// 5. Compressed non-ARM64 payload must be rejected cleanly.
	badGz := gzipBytes(t, []byte("NOT-AN-ARM64-IMAGE-PAYLOAD-WITH-ENOUGH-BYTES-TO-BE-MORE-THAN-SIXTY-FOUR-BYTES"))
	if _, err := normalizeARM64KernelImage(ctx, badGz); err == nil {
		t.Fatalf("expected error for gzipped non-ARM64 payload")
	}
}

func TestDetectARM64ImageVersionAndImportLocal(t *testing.T) {
	ctx := context.Background()
	rawImg := makeFakeARM64Image(true, "Linux version 6.8.0-163-generic (buildd@bos03-arm64-071) #166-Ubuntu SMP\n")

	ver, err := detectARM64ImageVersion(rawImg)
	if err != nil {
		t.Fatalf("detectARM64ImageVersion: %v", err)
	}
	if ver != "6.8.0-163-generic" {
		t.Fatalf("got version %q, want 6.8.0-163-generic", ver)
	}

	// Import a gzipped ARM64 vmlinuz without --version or --modules-dir;
	// ImportLocal must auto-decompress to uncompressed Image and detect version.
	srcPath := filepath.Join(t.TempDir(), "vmlinuz-6.8.0-163-generic")
	if err := os.WriteFile(srcPath, gzipBytes(t, rawImg), 0o644); err != nil {
		t.Fatalf("write src image: %v", err)
	}
	outBundle := filepath.Join(t.TempDir(), "kernel-out")
	res, err := ImportLocal(ctx, LocalImportRequest{
		KernelImagePath: srcPath,
		Arch:            spec.ArchARM64,
		OutBundleDir:    outBundle,
		TempDir:         t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ImportLocal(arm64 gzip): %v", err)
	}
	if res.Version != "6.8.0-163-generic" {
		t.Fatalf("got bundle version %q, want 6.8.0-163-generic", res.Version)
	}
	if res.Meta.Artifacts.Image != "Image" {
		t.Fatalf("got artifact name %q, want Image", res.Meta.Artifacts.Image)
	}
	outImgBytes, err := os.ReadFile(filepath.Join(outBundle, "Image"))
	if err != nil {
		t.Fatalf("read output Image: %v", err)
	}
	if !bytes.Equal(outImgBytes, rawImg) {
		t.Fatalf("imported arm64 Image was not normalized to uncompressed Image")
	}
}

func TestExtractFromTreeARM64DecompressesImage(t *testing.T) {
	if !disk.HasTool(spec.FormatSquashFS) && !disk.HasTool(spec.FormatEROFS) {
		t.Skip("neither sqfstar nor mkfs.erofs installed")
	}

	kver := "6.8.0-163-generic"
	rawImg := makeFakeARM64Image(true, "Linux version "+kver+" (ubuntu@arm64)\n")
	gzImg := gzipBytes(t, rawImg)

	var layerBuf bytes.Buffer
	tw := tar.NewWriter(&layerBuf)
	addReg := func(name string, body []byte) {
		if err := tw.WriteHeader(&tar.Header{
			Format:   tar.FormatPAX,
			Name:     name,
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(body)),
		}); err != nil {
			t.Fatalf("header %s: %v", name, err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	addReg("boot/vmlinuz-"+kver, gzImg)
	addReg("boot/config-"+kver, []byte("CONFIG_EROFS_FS=m\nCONFIG_EROFS_FS_ZIP=y\nCONFIG_SQUASHFS=m\nCONFIG_SQUASHFS_LZ4=y\nCONFIG_SQUASHFS_ZLIB=y\nCONFIG_OVERLAY_FS=m\nCONFIG_EXT4_FS=y\nCONFIG_VIRTIO_BLK=y\n"))
	addReg("usr/lib/modules/"+kver+"/modules.dep", []byte("kernel/fs/erofs/erofs.ko:\n"))
	addReg("usr/lib/modules/"+kver+"/modules.builtin", []byte("kernel/fs/ext4/ext4.ko\nkernel/fs/squashfs/squashfs.ko\nkernel/drivers/block/virtio_blk.ko\n"))
	addReg("usr/lib/modules/"+kver+"/kernel/fs/erofs/erofs.ko", []byte("\x7fELF-FAKE-ARM64-EROFS-KO"))
	_ = tw.Close()

	rawLayer := layerBuf.Bytes()
	openers := []fsstream.LayerOpener{
		func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(rawLayer)), nil },
	}
	tree, err := fsstream.MergeLayers(openers, fsstream.MergeOptions{})
	if err != nil {
		t.Fatalf("MergeLayers: %v", err)
	}

	bundleDir := filepath.Join(t.TempDir(), "kernel", kver)
	res, err := ExtractFromTree(context.Background(), tree, openers, spec.ArchARM64, bundleDir, t.TempDir(), "")
	if err != nil {
		t.Fatalf("ExtractFromTree(arm64): %v", err)
	}
	if res.Meta.Arch != spec.ArchARM64 || res.Meta.Artifacts.Image != "Image" {
		t.Fatalf("unexpected arm64 meta: arch=%s image=%s", res.Meta.Arch, res.Meta.Artifacts.Image)
	}
	outImgBytes, err := os.ReadFile(filepath.Join(bundleDir, "Image"))
	if err != nil {
		t.Fatalf("read extracted Image: %v", err)
	}
	if !bytes.Equal(outImgBytes, rawImg) {
		t.Fatalf("extracted arm64 Image was not decompressed")
	}
}
