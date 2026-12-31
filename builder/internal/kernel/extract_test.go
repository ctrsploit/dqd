package kernel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ctrsploit/dqd/builder/internal/disk"
	"github.com/ctrsploit/dqd/builder/internal/fsstream"
	"github.com/ctrsploit/dqd/builder/spec"
)

func TestComputeBootModuleClosureTopologicalOrder(t *testing.T) {
	deps := parseModulesDep([]byte(`
kernel/drivers/virtio/virtio.ko.zst:
kernel/drivers/virtio/virtio_ring.ko.zst: kernel/drivers/virtio/virtio.ko.zst
kernel/drivers/virtio/virtio_pci.ko.zst: kernel/drivers/virtio/virtio_ring.ko.zst kernel/drivers/virtio/virtio.ko.zst
kernel/drivers/block/virtio_blk.ko.zst: kernel/drivers/virtio/virtio_ring.ko.zst kernel/drivers/virtio/virtio.ko.zst
kernel/fs/erofs/erofs.ko.zst: kernel/lib/lz4/lz4_decompress.ko.zst
kernel/lib/lz4/lz4_decompress.ko.zst:
kernel/fs/ext4/ext4.ko.zst:
`))
	builtins := parseModulesBuiltin([]byte("kernel/fs/ext4/ext4.ko\n"))

	order := ComputeBootModuleClosure(deps, builtins, EarlyBootSeedModules)
	indexOf := func(substr string) int {
		for i, s := range order {
			if strings.Contains(s, substr) {
				return i
			}
		}
		return -1
	}

	if indexOf("ext4") != -1 {
		t.Fatalf("builtin module ext4 should be excluded from boot closure, got %v", order)
	}
	if indexOf("virtio.ko") == -1 || indexOf("virtio_ring") == -1 || indexOf("virtio_blk") == -1 {
		t.Fatalf("missing virtio chain in %v", order)
	}
	if indexOf("virtio.ko") > indexOf("virtio_ring") || indexOf("virtio_ring") > indexOf("virtio_blk") {
		t.Fatalf("wrong dependency order: %v", order)
	}
	if indexOf("lz4_decompress") == -1 || indexOf("erofs") == -1 || indexOf("lz4_decompress") > indexOf("erofs") {
		t.Fatalf("erofs must come after lz4_decompress: %v", order)
	}
}

func TestExtractFromTreeEndToEnd(t *testing.T) {
	if !disk.HasTool(spec.FormatSquashFS) && !disk.HasTool(spec.FormatEROFS) {
		t.Skip("neither sqfstar nor mkfs.erofs installed")
	}

	// Build a gzipped fake .ko module to exercise decompression into boot-modules.cpio.gz.
	var gzMod bytes.Buffer
	gw := gzip.NewWriter(&gzMod)
	_, _ = gw.Write([]byte("\x7fELF-FAKE-VIRTIO-BLK-KO"))
	_ = gw.Close()

	var zstMod []byte
	if _, err := exec.LookPath("zstd"); err == nil {
		cmd := exec.Command("zstd", "-q")
		cmd.Stdin = bytes.NewReader([]byte("\x7fELF-FAKE-OVERLAY-KO"))
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			t.Fatalf("zstd compress fixture: %v", err)
		}
		zstMod = out.Bytes()
	}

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

	kver := "6.8.0-79-generic"
	addReg("boot/vmlinuz-"+kver, []byte("FAKE-VMLINUZ-IMAGE"))
	addReg("boot/config-"+kver, []byte("CONFIG_EROFS_FS=m\nCONFIG_EROFS_FS_ZIP=y\nCONFIG_SQUASHFS=y\nCONFIG_SQUASHFS_LZ4=y\nCONFIG_SQUASHFS_ZLIB=y\nCONFIG_OVERLAY_FS=m\nCONFIG_EXT4_FS=y\nCONFIG_VIRTIO_BLK=m\nCONFIG_VIRTIO_CONSOLE=y\n"))

	modDep := "kernel/drivers/block/virtio_blk.ko.gz:\nkernel/fs/erofs/erofs.ko.gz:\n"
	addReg("usr/lib/modules/"+kver+"/kernel/drivers/block/virtio_blk.ko.gz", gzMod.Bytes())
	addReg("usr/lib/modules/"+kver+"/kernel/fs/erofs/erofs.ko.gz", gzMod.Bytes())
	if len(zstMod) > 0 {
		modDep += "kernel/fs/overlayfs/overlay.ko.zst:\n"
		addReg("usr/lib/modules/"+kver+"/kernel/fs/overlayfs/overlay.ko.zst", zstMod)
	} else {
		modDep += "kernel/fs/overlayfs/overlay.ko.gz:\n"
		addReg("usr/lib/modules/"+kver+"/kernel/fs/overlayfs/overlay.ko.gz", gzMod.Bytes())
	}
	addReg("usr/lib/modules/"+kver+"/modules.dep", []byte(modDep))
	addReg("usr/lib/modules/"+kver+"/modules.builtin", []byte("kernel/fs/ext4/ext4.ko\nkernel/fs/squashfs/squashfs.ko\n"))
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
	res, err := ExtractFromTree(context.Background(), tree, openers, spec.ArchAMD64, bundleDir, t.TempDir(), "")
	if err != nil {
		t.Fatalf("ExtractFromTree: %v", err)
	}
	if res.Version != kver {
		t.Fatalf("got version %q, want %q", res.Version, kver)
	}
	if err := spec.ValidateKernelMeta(res.Meta); err != nil {
		t.Fatalf("produced invalid kernel-meta.json: %v", err)
	}
	if !res.Meta.Capabilities.FS.OverlayFS || !res.Meta.Capabilities.FS.Ext4 || !res.Meta.Capabilities.Virtio.Serial {
		t.Fatalf("unexpected capabilities: %+v", res.Meta.Capabilities)
	}
	if res.Meta.Capabilities.FS.EROFSProfile != spec.EROFSProfile54LZ4HC {
		t.Fatalf("expected %s, got %q", spec.EROFSProfile54LZ4HC, res.Meta.Capabilities.FS.EROFSProfile)
	}
}

func TestInferCapabilitiesEROFSWithoutZip(t *testing.T) {
	// Matches EL9 / CentOS Stream 9 (5.14) where CONFIG_EROFS_FS=m but CONFIG_EROFS_FS_ZIP is unset.
	cfg := []byte("CONFIG_EROFS_FS=m\n# CONFIG_EROFS_FS_ZIP is not set\nCONFIG_SQUASHFS=m\nCONFIG_SQUASHFS_ZLIB=y\nCONFIG_OVERLAY_FS=m\nCONFIG_EXT4_FS=y\n")
	caps := inferCapabilities(spec.KernelRelease{Major: 5, Minor: 14, Patch: 0}, cfg, nil, nil)
	if !caps.FS.EROFS || caps.FS.EROFSProfile != spec.EROFSProfile54Uncompressed {
		t.Fatalf("expected erofs uncompressed profile, got erofs=%v profile=%q", caps.FS.EROFS, caps.FS.EROFSProfile)
	}
	if !caps.FS.SquashFS || len(caps.FS.SquashFSComp) != 1 || caps.FS.SquashFSComp[0] != "gzip" {
		t.Fatalf("expected squashfs [gzip], got %+v", caps.FS.SquashFSComp)
	}
}

func TestInferCapabilitiesSplitModuleKernel(t *testing.T) {
	// Matches Ubuntu 20.04 linux-image-virtual (5.4.0-216-generic): shared config
	// sets CONFIG_EROFS_FS=m + CONFIG_EROFS_FS_ZIP=y, but erofs.ko lives in
	// uninstalled linux-modules-extra and is absent from modules.dep/modules.builtin.
	cfg := []byte(strings.Join([]string{
		"CONFIG_EROFS_FS=m",
		"CONFIG_EROFS_FS_ZIP=y",
		"CONFIG_SQUASHFS=y",
		"CONFIG_SQUASHFS_LZ4=y",
		"CONFIG_SQUASHFS_ZLIB=y",
		"CONFIG_OVERLAY_FS=m",
		"CONFIG_EXT4_FS=y",
		"CONFIG_VIRTIO_CONSOLE=y",
		"CONFIG_VIRTIO_VSOCKETS=m",
	}, "\n") + "\n")
	rel := spec.KernelRelease{Major: 5, Minor: 4, Patch: 0}

	t.Run("missing_erofs_module_falls_back_to_squashfs", func(t *testing.T) {
		deps := parseModulesDep([]byte("kernel/fs/overlayfs/overlay.ko:\nkernel/drivers/block/virtio_blk.ko:\n"))
		builtins := parseModulesBuiltin([]byte("kernel/fs/squashfs/squashfs.ko\nkernel/fs/ext4/ext4.ko\n"))

		caps := inferCapabilities(rel, cfg, deps, builtins)
		if caps.FS.EROFS || caps.FS.EROFSProfile != "" {
			t.Fatalf("expected erofs=false when erofs.ko is absent from modules.dep/builtin, got erofs=%v profile=%q",
				caps.FS.EROFS, caps.FS.EROFSProfile)
		}
		if !caps.FS.SquashFS || !caps.FS.OverlayFS || !caps.FS.Ext4 {
			t.Fatalf("expected squashfs/overlayfs/ext4 enabled, got %+v", caps.FS)
		}
		if !caps.Virtio.Serial || caps.Virtio.Vsock {
			t.Fatalf("expected virtio serial=true vsock=false (module absent), got %+v", caps.Virtio)
		}
		if disk.HasTool(spec.FormatSquashFS) {
			fmtChosen, err := SelectRootfsFormat(caps.FS, "")
			if err != nil {
				t.Fatalf("SelectRootfsFormat: %v", err)
			}
			if fmtChosen != spec.FormatSquashFS {
				t.Fatalf("SelectRootfsFormat = %q, want %q", fmtChosen, spec.FormatSquashFS)
			}
		}
	})

	t.Run("present_erofs_module_enables_erofs", func(t *testing.T) {
		deps := parseModulesDep([]byte("kernel/fs/erofs/erofs.ko.zst:\nkernel/fs/overlayfs/overlay.ko.zst:\n"))
		builtins := parseModulesBuiltin([]byte("kernel/fs/squashfs/squashfs.ko\nkernel/fs/ext4/ext4.ko\n"))

		caps := inferCapabilities(rel, cfg, deps, builtins)
		if !caps.FS.EROFS || caps.FS.EROFSProfile != spec.EROFSProfile54LZ4HC {
			t.Fatalf("expected erofs=true with %s when erofs.ko is in deps, got erofs=%v profile=%q",
				spec.EROFSProfile54LZ4HC, caps.FS.EROFS, caps.FS.EROFSProfile)
		}
	})

	t.Run("missing_overlay_module_disables_overlayfs", func(t *testing.T) {
		deps := parseModulesDep([]byte("kernel/drivers/block/virtio_blk.ko:\n"))
		builtins := parseModulesBuiltin([]byte("kernel/fs/squashfs/squashfs.ko\nkernel/fs/ext4/ext4.ko\n"))

		caps := inferCapabilities(rel, cfg, deps, builtins)
		if caps.FS.OverlayFS {
			t.Fatalf("expected overlayfs=false when CONFIG_OVERLAY_FS=m and overlay.ko is absent, got %+v", caps.FS)
		}
	})
}

func TestCompareKernelVersionsNumericAndPickComp(t *testing.T) {
	if compareKernelVersions("6.8.0-9-generic", "6.8.0-155-generic") >= 0 {
		t.Fatal("expected 6.8.0-9-generic < 6.8.0-155-generic")
	}
	if compareKernelVersions("5.14.0-775.el9.x86_64", "6.8.0-79-generic") >= 0 {
		t.Fatal("expected 5.14.0 < 6.8.0")
	}
	if got := PickSquashFSComp([]string{"gzip", "lz4"}); got != "lz4" {
		t.Fatalf("PickSquashFSComp([gzip,lz4]) = %q, want lz4", got)
	}
	if got := PickSquashFSComp([]string{"gzip", "zstd"}); got != "gzip" {
		t.Fatalf("PickSquashFSComp([gzip,zstd]) = %q, want gzip", got)
	}
}


