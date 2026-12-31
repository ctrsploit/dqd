package kernel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ctrsploit/dqd/builder/internal/disk"
	"github.com/ctrsploit/dqd/builder/spec"
)

func buildSyntheticDeb(t *testing.T, outPath string, files map[string][]byte) {
	t.Helper()
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{
			Format:   tar.FormatPAX,
			Name:     name,
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(body)),
		}); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatalf("tar write %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write(tarBuf.Bytes())
	_ = gw.Close()
	dataTarGz := gzBuf.Bytes()

	var arBuf bytes.Buffer
	arBuf.WriteString("!<arch>\n")
	writeArMember := func(name string, payload []byte) {
		hdr := fmt.Sprintf("%-16s%-12d%-6d%-6d%-8o%-10d`\n", name, 0, 0, 0, 0o100644, len(payload))
		if len(hdr) != 60 {
			t.Fatalf("ar header len %d != 60", len(hdr))
		}
		arBuf.WriteString(hdr)
		arBuf.Write(payload)
		if len(payload)%2 == 1 {
			arBuf.WriteByte('\n')
		}
	}
	writeArMember("debian-binary", []byte("2.0\n"))
	writeArMember("data.tar.gz", dataTarGz)

	if err := os.WriteFile(outPath, arBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func buildSyntheticRPM(t *testing.T, outPath string, entries []CPIOEntry) {
	t.Helper()
	var rpmBuf bytes.Buffer
	// 96-byte RPM lead
	lead := make([]byte, 96)
	lead[0], lead[1], lead[2], lead[3] = 0xed, 0xab, 0xee, 0xdb
	lead[4] = 3
	rpmBuf.Write(lead)

	writeEmptyHeader := func(pad8 bool) {
		var hdr [16]byte
		hdr[0], hdr[1], hdr[2], hdr[3] = 0x8e, 0xad, 0xe8, 0x01
		// nindex=0, hsize=4 (tests 8-byte alignment padding for signature header)
		binary.BigEndian.PutUint32(hdr[8:12], 0)
		binary.BigEndian.PutUint32(hdr[12:16], 4)
		rpmBuf.Write(hdr[:])
		rpmBuf.Write([]byte{0, 0, 0, 0})
		if pad8 {
			rpmBuf.Write([]byte{0, 0, 0, 0})
		}
	}
	writeEmptyHeader(true)
	writeEmptyHeader(false)

	var cpioGz bytes.Buffer
	if err := WriteNewcCPIOGzip(&cpioGz, entries); err != nil {
		t.Fatalf("WriteNewcCPIOGzip: %v", err)
	}
	rpmBuf.Write(cpioGz.Bytes())
	if err := os.WriteFile(outPath, rpmBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestExtractFromDebPackagesMergesModulesExtraAndDebug(t *testing.T) {
	if !disk.HasTool(spec.FormatSquashFS) && !disk.HasTool(spec.FormatEROFS) {
		t.Skip("neither sqfstar nor mkfs.erofs installed")
	}

	tmp := t.TempDir()
	kver := "5.15.0-173-generic"

	var gzMod bytes.Buffer
	gw := gzip.NewWriter(&gzMod)
	_, _ = gw.Write([]byte("\x7fELF-FAKE-VIRTIO-BLK"))
	_ = gw.Close()

	// Mix pre-usrmerge (./lib/modules/...) and post-usrmerge (./usr/lib/modules/...) across packages.
	imgDeb := filepath.Join(tmp, "linux-image.deb")
	buildSyntheticDeb(t, imgDeb, map[string][]byte{
		"./boot/vmlinuz-" + kver: []byte("FAKE-5.15-VMLINUZ"),
		"./boot/config-" + kver:  []byte("CONFIG_EROFS_FS=m\nCONFIG_EROFS_FS_ZIP=y\nCONFIG_SQUASHFS=m\nCONFIG_SQUASHFS_LZ4=y\nCONFIG_OVERLAY_FS=y\nCONFIG_EXT4_FS=y\nCONFIG_VIRTIO_BLK=m\n"),
	})

	modDeb := filepath.Join(tmp, "linux-modules.deb")
	buildSyntheticDeb(t, modDeb, map[string][]byte{
		"./lib/modules/" + kver + "/modules.dep":                            []byte("kernel/drivers/block/virtio_blk.ko.gz:\nkernel/net/netfilter/nf_tables.ko.gz:\n"),
		"./lib/modules/" + kver + "/modules.builtin":                        []byte("kernel/fs/ext4/ext4.ko\nkernel/fs/overlayfs/overlay.ko\nkernel/fs/squashfs/squashfs.ko\n"),
		"./lib/modules/" + kver + "/kernel/drivers/block/virtio_blk.ko.gz":  gzMod.Bytes(),
	})

	extraDeb := filepath.Join(tmp, "linux-modules-extra.deb")
	buildSyntheticDeb(t, extraDeb, map[string][]byte{
		"./usr/lib/modules/" + kver + "/kernel/net/netfilter/nf_tables.ko.gz": gzMod.Bytes(),
	})

	dbgsymDdeb := filepath.Join(tmp, "linux-image-dbgsym.ddeb")
	buildSyntheticDeb(t, dbgsymDdeb, map[string][]byte{
		"./usr/lib/debug/boot/vmlinux-" + kver: []byte("\x7fELF-FAKE-VMLINUX-WITH-DWARF"),
	})

	outDir := filepath.Join(tmp, "bundle")
	res, err := ExtractFromPackages(context.Background(), PackageExtractRequest{
		DebPaths:     []string{imgDeb, modDeb, extraDeb, dbgsymDdeb},
		Arch:         spec.ArchAMD64,
		OutBundleDir: outDir,
		TempDir:      tmp,
	})
	if err != nil {
		t.Fatalf("ExtractFromPackages(deb): %v", err)
	}
	if res.Version != kver {
		t.Fatalf("got version %q, want %q", res.Version, kver)
	}
	if err := spec.ValidateKernelMeta(res.Meta); err != nil {
		t.Fatalf("ValidateKernelMeta: %v", err)
	}
	// Verify Linux 5.15 disables orphan_file on ext4.
	hasOrphanDisable := false
	for _, f := range res.Meta.Capabilities.FS.Ext4DisableFeatures {
		if f == "orphan_file" {
			hasOrphanDisable = true
		}
	}
	if !hasOrphanDisable {
		t.Fatalf("expected 5.15 kernel to disable ext4 orphan_file, got %v", res.Meta.Capabilities.FS.Ext4DisableFeatures)
	}
	// Verify debug vmlinux & config were extracted and hashed.
	if res.Meta.Debug == nil || res.Meta.Debug.Vmlinux != "debug/vmlinux" || res.Meta.Debug.Config != "debug/config" {
		t.Fatalf("expected debug/vmlinux and debug/config, got %+v", res.Meta.Debug)
	}
	if _, err := os.Stat(filepath.Join(outDir, "debug", "vmlinux")); err != nil {
		t.Fatalf("debug/vmlinux missing: %v", err)
	}
}

func TestExtractFromRPMPackages(t *testing.T) {
	if !disk.HasTool(spec.FormatSquashFS) && !disk.HasTool(spec.FormatEROFS) {
		t.Skip("neither sqfstar nor mkfs.erofs installed")
	}

	tmp := t.TempDir()
	kver := "6.8.0-107.el9.x86_64"
	rpmCore := filepath.Join(tmp, "kernel-core.rpm")
	buildSyntheticRPM(t, rpmCore, []CPIOEntry{
		{Name: "./lib/modules/" + kver + "/vmlinuz", Mode: cpioModeReg | 0o644, Body: []byte("FAKE-RPM-VMLINUZ")},
		{Name: "./lib/modules/" + kver + "/config", Mode: cpioModeReg | 0o644, Body: []byte("CONFIG_SQUASHFS=y\nCONFIG_SQUASHFS_ZLIB=y\nCONFIG_OVERLAY_FS=y\nCONFIG_EXT4_FS=y\n")},
		{Name: "./lib/modules/" + kver + "/modules.dep", Mode: cpioModeReg | 0o644, Body: []byte("kernel/drivers/block/virtio_blk.ko:\n")},
		{Name: "./lib/modules/" + kver + "/modules.builtin", Mode: cpioModeReg | 0o644, Body: []byte("kernel/fs/ext4/ext4.ko\n")},
		{Name: "./lib/modules/" + kver + "/kernel/drivers/block/virtio_blk.ko", Mode: cpioModeReg | 0o644, Body: []byte("\x7fELF-KO")},
	})

	outDir := filepath.Join(tmp, "rpm-bundle")
	res, err := ExtractFromPackages(context.Background(), PackageExtractRequest{
		RPMPaths:     []string{rpmCore},
		Arch:         spec.ArchAMD64,
		OutBundleDir: outDir,
		TempDir:      tmp,
	})
	if err != nil {
		t.Fatalf("ExtractFromPackages(rpm): %v", err)
	}
	if res.Version != kver {
		t.Fatalf("got version %q, want %q", res.Version, kver)
	}
	if err := spec.ValidateKernelMeta(res.Meta); err != nil {
		t.Fatalf("ValidateKernelMeta: %v", err)
	}
}

func TestImportLocalMonolithicAndModular(t *testing.T) {
	tmp := t.TempDir()

	// Build a minimal synthetic x86 bzImage header with version "6.12.1-dqd-custom".
	bz := make([]byte, 0x400)
	copy(bz[0x202:0x206], "HdrS")
	binary.LittleEndian.PutUint16(bz[0x20e:0x210], 0x100) // verOff = 0x300
	copy(bz[0x300:], "6.12.1-dqd-custom (builder@dqd) #1 SMP\x00")
	bzPath := filepath.Join(tmp, "bzImage")
	if err := os.WriteFile(bzPath, bz, 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(tmp, "kernel.config")
	if err := os.WriteFile(cfgPath, []byte("CONFIG_EROFS_FS=y\nCONFIG_EROFS_FS_ZIP=y\nCONFIG_SQUASHFS=y\nCONFIG_SQUASHFS_LZ4=y\nCONFIG_OVERLAY_FS=y\nCONFIG_EXT4_FS=y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	vmlinuxPath := filepath.Join(tmp, "vmlinux")
	if err := os.WriteFile(vmlinuxPath, []byte("\x7fELF-CUSTOM-VMLINUX"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Monolithic CONFIG_MODULES=n import (auto-detects version from bzImage header!).
	monoDir := filepath.Join(tmp, "mono-bundle")
	monoRes, err := ImportLocal(context.Background(), LocalImportRequest{
		KernelImagePath: bzPath,
		ConfigPath:      cfgPath,
		VmlinuxPath:     vmlinuxPath,
		Arch:            spec.ArchAMD64,
		OutBundleDir:    monoDir,
		TempDir:         tmp,
	})
	if err != nil {
		t.Fatalf("ImportLocal monolithic: %v", err)
	}
	if monoRes.Version != "6.12.1-dqd-custom" {
		t.Fatalf("got version %q, want 6.12.1-dqd-custom", monoRes.Version)
	}
	if monoRes.Meta.Artifacts.ModulesImg != "" || monoRes.Meta.Artifacts.BootModules != "" {
		t.Fatalf("monolithic kernel should omit modules artifacts, got %+v", monoRes.Meta.Artifacts)
	}
	if monoRes.Meta.Debug == nil || monoRes.Meta.Debug.Vmlinux != "debug/vmlinux" {
		t.Fatalf("expected debug/vmlinux on imported kernel, got %+v", monoRes.Meta.Debug)
	}

	// 2. Modular local import with --modules-dir.
	if !disk.HasTool(spec.FormatSquashFS) && !disk.HasTool(spec.FormatEROFS) {
		t.Skip("neither sqfstar nor mkfs.erofs installed")
	}
	modDir := filepath.Join(tmp, "6.12.1-dqd-mod")
	if err := os.MkdirAll(filepath.Join(modDir, "kernel", "drivers", "block"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(modDir, "modules.dep"), []byte("kernel/drivers/block/virtio_blk.ko:\n"), 0o644)
	_ = os.WriteFile(filepath.Join(modDir, "modules.builtin"), []byte("kernel/fs/ext4/ext4.ko\n"), 0o644)
	_ = os.WriteFile(filepath.Join(modDir, "kernel", "drivers", "block", "virtio_blk.ko"), []byte("\x7fELF-KO"), 0o644)

	modOut := filepath.Join(tmp, "mod-bundle")
	modRes, err := ImportLocal(context.Background(), LocalImportRequest{
		KernelImagePath: bzPath,
		ModulesDir:      modDir,
		ConfigPath:      cfgPath,
		Arch:            spec.ArchAMD64,
		OutBundleDir:    modOut,
		TempDir:         tmp,
	})
	if err != nil {
		t.Fatalf("ImportLocal modular: %v", err)
	}
	if modRes.Version != "6.12.1-dqd-mod" {
		t.Fatalf("got version %q, want 6.12.1-dqd-mod", modRes.Version)
	}
	if modRes.Meta.Artifacts.ModulesImg != "modules.img" || modRes.Meta.Artifacts.BootModules != "boot-modules.cpio.gz" {
		t.Fatalf("expected modules.img and boot-modules.cpio.gz, got %+v", modRes.Meta.Artifacts)
	}
}

func TestInferCapabilitiesLegacyKernels(t *testing.T) {
	t.Run("linux_3.2_disables_overlayfs_and_modern_ext4_features", func(t *testing.T) {
		rel, err := ParseKernelRelease("3.2.0-150-virtual")
		if err != nil {
			t.Fatal(err)
		}
		caps := inferCapabilities(rel, []byte("CONFIG_EXT4_FS=y\nCONFIG_OVERLAY_FS=m\nCONFIG_SQUASHFS=m\n"), map[string][]string{"overlay": nil, "squashfs": nil}, nil)
		if caps.FS.OverlayFS {
			t.Fatalf("expected overlayfs=false on Linux 3.2, got true")
		}
		if caps.FS.EROFS {
			t.Fatalf("expected erofs=false on Linux 3.2, got true")
		}
		wantDis := map[string]bool{"metadata_csum": true, "metadata_csum_seed": true, "orphan_file": true, "64bit": true}
		for _, f := range caps.FS.Ext4DisableFeatures {
			delete(wantDis, f)
		}
		if len(wantDis) != 0 {
			t.Fatalf("missing expected 3.2 ext4_disable_features %v (got %v)", wantDis, caps.FS.Ext4DisableFeatures)
		}
	})

	t.Run("linux_3.13_disables_overlayfs_and_modern_ext4_features", func(t *testing.T) {
		rel, err := ParseKernelRelease("3.13.0-170-generic")
		if err != nil {
			t.Fatal(err)
		}
		caps := inferCapabilities(rel, []byte("CONFIG_EXT4_FS=y\nCONFIG_OVERLAYFS_FS=m\n"), map[string][]string{"overlayfs": nil}, nil)
		if caps.FS.OverlayFS {
			t.Fatalf("expected overlayfs=false on Linux 3.13, got true")
		}
		if len(caps.FS.Ext4DisableFeatures) != 4 {
			t.Fatalf("3.13 ext4_disable_features = %v, want 4 disabled features", caps.FS.Ext4DisableFeatures)
		}
	})

	t.Run("linux_4.15_uses_squashfs_and_disables_orphan_file", func(t *testing.T) {
		rel, err := ParseKernelRelease("4.15.0-213-generic")
		if err != nil {
			t.Fatal(err)
		}
		caps := inferCapabilities(rel, []byte("CONFIG_EXT4_FS=y\nCONFIG_OVERLAY_FS=m\nCONFIG_SQUASHFS=y\nCONFIG_SQUASHFS_LZ4=y\n"), map[string][]string{"overlay": nil}, map[string]bool{"squashfs": true, "ext4": true})
		if !caps.FS.OverlayFS || !caps.FS.SquashFS || caps.FS.EROFS {
			t.Fatalf("unexpected 4.15 caps: %+v", caps.FS)
		}
		if len(caps.FS.Ext4DisableFeatures) != 1 || caps.FS.Ext4DisableFeatures[0] != "orphan_file" {
			t.Fatalf("4.15 ext4_disable_features = %v, want [orphan_file]", caps.FS.Ext4DisableFeatures)
		}
	})

	t.Run("linux_5.14_uncompressed_erofs_prefers_squashfs_when_available", func(t *testing.T) {
		rel, err := ParseKernelRelease("5.14.0-775.el9.x86_64")
		if err != nil {
			t.Fatal(err)
		}
		caps := inferCapabilities(rel, []byte("CONFIG_EXT4_FS=y\nCONFIG_OVERLAY_FS=m\nCONFIG_EROFS_FS=m\nCONFIG_SQUASHFS=m\nCONFIG_SQUASHFS_LZ4=y\n"), map[string][]string{"overlay": nil, "erofs": nil, "squashfs": nil}, nil)
		if !caps.FS.EROFS || caps.FS.EROFSProfile != spec.EROFSProfile54Uncompressed {
			t.Fatalf("expected 5.4-uncompressed EROFS when CONFIG_EROFS_FS_ZIP is unset, got %+v", caps.FS)
		}
		if disk.HasTool(spec.FormatSquashFS) {
			fmtChosen, err := SelectRootfsFormat(caps.FS, "")
			if err != nil {
				t.Fatal(err)
			}
			if fmtChosen != spec.FormatSquashFS {
				t.Fatalf("SelectRootfsFormat = %q, want squashfs when EROFS lacks ZIP", fmtChosen)
			}
		}
	})
}
