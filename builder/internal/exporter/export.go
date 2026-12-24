package exporter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ctrsploit/dqd/builder/spec"
)

// ExportRequest configures a standalone BIOS/UEFI bootable whole-disk export
// from an existing M1.1-M1.2 v2 bundle directory.
type ExportRequest struct {
	BundleDir     string       // required: directory containing vm-manifest.json, kernel/, layers/
	OutPath       string       // required: output .qcow2 or .raw path
	OutFormat     string       // "qcow2" (default) or "raw"
	Firmware      FirmwareMode // "hybrid" (default on amd64), "bios", or "uefi" (default on arm64)
	InitramfsPath string       // optional explicit micro-initramfs.<arch>.cpio.gz path
	RWSizeMB      int64        // optional writable ext4 partition size in MiB (defaults to manifest rw_disk.size_mb)
	ExtraCmdline  string       // optional extra kernel command line args appended in grub.cfg
	GRUBTimeout   int          // GRUB menu timeout in seconds (default 0)
	Compress      bool         // enable qcow2 compression (qemu-img convert -c)
	TempDir       string       // optional scratch directory
	GRUBBIOSDir   string       // optional override for /usr/lib/grub/i386-pc
	GRUBUEFIDir   string       // optional override for /usr/lib/grub/<arch>-efi
}

// ExportResult summarizes the exported standalone bootable disk image.
type ExportResult struct {
	OutPath      string            `json:"out_path"`
	Format       string            `json:"format"`
	Firmware     FirmwareMode      `json:"firmware"`
	Arch         spec.Arch         `json:"arch"`
	Kernel       string            `json:"kernel"`
	SizeBytes    int64             `json:"size_bytes"`
	VirtualBytes uint64            `json:"virtual_bytes"`
	SHA256       string            `json:"sha256"`
	Partitions   []PlacedPartition `json:"partitions"`
}

// Export converts a v2 bundle (Rootfs layers + Kernel Bundle + micro-initramfs)
// into a self-contained BIOS/UEFI bootable whole-disk qcow2 or raw image in
// 100% pure userspace (no losetup, kpartx, mount, chroot, or libguestfs).
func Export(ctx context.Context, req ExportRequest) (*ExportResult, error) {
	if strings.TrimSpace(req.BundleDir) == "" {
		return nil, errors.New("BundleDir is required")
	}
	if strings.TrimSpace(req.OutPath) == "" {
		return nil, errors.New("OutPath is required")
	}
	outFmt := strings.ToLower(strings.TrimSpace(req.OutFormat))
	if outFmt == "" {
		outFmt = "qcow2"
	}
	if outFmt != "qcow2" && outFmt != "raw" {
		return nil, fmt.Errorf("unsupported OutFormat %q (expected qcow2 or raw)", outFmt)
	}
	if req.RWSizeMB < 0 {
		return nil, fmt.Errorf("RWSizeMB must be >= 0 (got %d)", req.RWSizeMB)
	}
	if req.GRUBTimeout < 0 {
		return nil, fmt.Errorf("GRUBTimeout must be >= 0 (got %d)", req.GRUBTimeout)
	}

	manifestPath := filepath.Join(req.BundleDir, "vm-manifest.json")
	mBytes, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("read vm-manifest.json: %w", err)
	}
	m, err := spec.ParseManifest(mBytes)
	if err != nil {
		return nil, fmt.Errorf("parse vm-manifest.json: %w", err)
	}

	kernelDir := filepath.Join(req.BundleDir, filepath.FromSlash(m.Kernel.Dir))
	metaBytes, err := os.ReadFile(filepath.Join(kernelDir, "kernel-meta.json"))
	if err != nil {
		return nil, fmt.Errorf("read kernel-meta.json: %w", err)
	}
	k, err := spec.ParseKernelMeta(metaBytes)
	if err != nil {
		return nil, fmt.Errorf("parse kernel-meta.json: %w", err)
	}
	if err := spec.ValidateCompatibility(m, k); err != nil {
		return nil, err
	}

	fw, err := resolveFirmwareMode(m.Arch, req.Firmware)
	if err != nil {
		return nil, err
	}

	initramfsBase, err := resolveInitramfs(m, req.BundleDir, req.InitramfsPath)
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(filepath.Dir(req.OutPath), 0o755); err != nil {
		return nil, fmt.Errorf("mkdir output parent: %w", err)
	}
	workDir, err := os.MkdirTemp(req.TempDir, "dqd-export-disk-*")
	if err != nil {
		return nil, fmt.Errorf("create work dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	// 1. Concatenate micro-initramfs + optional boot-modules.cpio.gz -> initrd.img.
	initrdPath := filepath.Join(workDir, "initrd.img")
	bootModsPath := ""
	if k.Artifacts.BootModules != "" {
		bootModsPath = filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.BootModules))
	}
	if err := concatFiles(initrdPath, initramfsBase, bootModsPath); err != nil {
		return nil, fmt.Errorf("build initrd.img: %w", err)
	}

	// 2. Render GRUB configs & build BIOS/UEFI bootloaders + FAT32 ESP.
	seed := m.Kernel.MetaSHA256 + ":" + k.Version + ":" + string(m.Arch) + ":" + string(fw)
	fatHexID, grubUUID := deriveFATVolumeID(seed)

	earlyCfgPath := filepath.Join(workDir, "early.cfg")
	if err := os.WriteFile(earlyCfgPath, []byte(renderEarlyGRUBConfig(grubUUID)), 0o644); err != nil {
		return nil, err
	}

	cmdline := buildExportCmdline(m, k, req.ExtraCmdline)
	if err := validateExportCmdline(cmdline); err != nil {
		return nil, err
	}
	grubCfgPath := filepath.Join(workDir, "grub.cfg")
	if err := os.WriteFile(grubCfgPath, []byte(renderGRUBConfig(m.Arch, k.Version, cmdline, req.GRUBTimeout)), 0o644); err != nil {
		return nil, err
	}

	var mbrBoot, biosCore []byte
	if fw.wantsBIOS() {
		mbrBoot, biosCore, err = buildBIOSBootImages(ctx, req.GRUBBIOSDir, workDir, earlyCfgPath, BIOSBootLBA)
		if err != nil {
			return nil, err
		}
	}

	var efiPath, efiBootName string
	if fw.wantsUEFI() {
		efiPath, efiBootName, err = buildUEFIBootBinary(ctx, m.Arch, req.GRUBUEFIDir, workDir, earlyCfgPath)
		if err != nil {
			return nil, err
		}
	}

	vmlinuzPath := filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.Image))
	espPath := filepath.Join(workDir, "esp.img")
	if err := buildFAT32ESP(ctx, espPath, fatHexID, efiPath, efiBootName, grubCfgPath, vmlinuzPath, initrdPath); err != nil {
		return nil, err
	}

	// 3. Assemble GPT partition list using exact dqd-* PARTNAME labels so dqd-init
	// discovers layers, modules, writable ext4, and seeded data mounts across any controller.
	var parts []PartitionInput
	if fw.wantsBIOS() {
		parts = append(parts, PartitionInput{
			Name:       "dqd-bios",
			TypeGUID:   TypeGUIDBIOSBoot,
			DataBytes:  biosCore,
			MinSectors: BIOSBootSectors,
		})
	}
	parts = append(parts, PartitionInput{
		Name:     "dqd-esp",
		TypeGUID: TypeGUIDESP,
		DataPath: espPath,
	})

	switch m.StorageMode {
	case spec.StorageModeLayeredOverlay:
		for _, l := range m.RootfsLayers {
			layerPath := filepath.Join(req.BundleDir, filepath.FromSlash(l.Path))
			parts = append(parts, PartitionInput{
				Name:     l.Serial,
				TypeGUID: TypeGUIDLinuxFS,
				DataPath: layerPath,
			})
		}
		if k.Artifacts.ModulesImg != "" {
			modsPath := filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.ModulesImg))
			parts = append(parts, PartitionInput{
				Name:     spec.ModulesDiskSerial,
				TypeGUID: TypeGUIDLinuxFS,
				DataPath: modsPath,
			})
		}

		rwSizeMB := req.RWSizeMB
		if rwSizeMB <= 0 {
			rwSizeMB = m.RWDisk.SizeMB
		}
		if rwSizeMB <= 0 {
			rwSizeMB = 10240
		}
		rwRawPath := filepath.Join(workDir, "dqd-root-rw.ext4")
		if err := createSparseExt4(ctx, rwRawPath, rwSizeMB, "dqd-rw", mergeDisableFeatures(m.RWDisk.Ext4DisableFeatures, k.Capabilities.FS.Ext4DisableFeatures)); err != nil {
			return nil, fmt.Errorf("create writable ext4 partition: %w", err)
		}
		parts = append(parts, PartitionInput{
			Name:     m.RWDisk.Serial,
			TypeGUID: TypeGUIDLinuxFS,
			DataPath: rwRawPath,
		})

	case spec.StorageModeSingleExt4:
		if req.RWSizeMB > 0 {
			return nil, fmt.Errorf("--rw-size-mb (%d) is only supported for layered_overlay bundles (single_ext4 uses the built rootfs image size)", req.RWSizeMB)
		}
		if len(m.RootfsLayers) != 1 {
			return nil, fmt.Errorf("single_ext4 requires 1 rootfs layer, got %d", len(m.RootfsLayers))
		}
		layer := m.RootfsLayers[0]
		layerPath := filepath.Join(req.BundleDir, filepath.FromSlash(layer.Path))
		rootRawPath := layerPath
		if layer.Format == spec.FormatQCOW2 {
			rootRawPath = filepath.Join(workDir, "dqd-root-rw.raw")
			if out, err := exec.CommandContext(ctx, "qemu-img", "convert", "-f", "qcow2", "-O", "raw", layerPath, rootRawPath).CombinedOutput(); err != nil {
				return nil, fmt.Errorf("convert single_ext4 qcow2 to raw: %w (%s)", err, strings.TrimSpace(string(out)))
			}
		}
		if k.Artifacts.ModulesImg != "" {
			modsPath := filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.ModulesImg))
			parts = append(parts, PartitionInput{
				Name:     spec.ModulesDiskSerial,
				TypeGUID: TypeGUIDLinuxFS,
				DataPath: modsPath,
			})
		}
		parts = append(parts, PartitionInput{
			Name:     m.RWDisk.Serial,
			TypeGUID: TypeGUIDLinuxFS,
			DataPath: rootRawPath,
		})
	default:
		return nil, fmt.Errorf("unsupported storage_mode %q", m.StorageMode)
	}

	// Seeded runtime data partitions (e.g. K8s /var/lib/containerd).
	for _, dm := range m.DataMounts {
		if dm.Mode != spec.DataMountSeeded {
			continue
		}
		srcPath := filepath.Join(req.BundleDir, filepath.FromSlash(dm.BaseImage))
		rawData := srcPath
		if dm.BaseFormat == spec.FormatQCOW2 {
			rawData = filepath.Join(workDir, dm.Serial+".raw")
			if out, err := exec.CommandContext(ctx, "qemu-img", "convert", "-f", "qcow2", "-O", "raw", srcPath, rawData).CombinedOutput(); err != nil {
				return nil, fmt.Errorf("convert seeded data %s to raw: %w (%s)", dm.ID, err, strings.TrimSpace(string(out)))
			}
		}
		parts = append(parts, PartitionInput{
			Name:     dm.Serial,
			TypeGUID: TypeGUIDLinuxFS,
			DataPath: rawData,
		})
	}

	// 4. Assemble sparse raw GPT disk image and self-verify GPT headers/CRCs.
	rawDiskPath := filepath.Join(workDir, "whole-disk.raw")
	gptRes, err := WriteGPTDisk(rawDiskPath, seed, mbrBoot, parts)
	if err != nil {
		return nil, err
	}
	if err := VerifyGPTDisk(rawDiskPath); err != nil {
		return nil, fmt.Errorf("verify generated GPT disk: %w", err)
	}

	// 5. Convert/commit final output atomically.
	tmpOut := req.OutPath + ".tmp"
	_ = os.Remove(tmpOut)
	defer func() { _ = os.Remove(tmpOut) }()

	if outFmt == "qcow2" {
		convArgs := []string{"convert", "-f", "raw", "-O", "qcow2"}
		if req.Compress {
			convArgs = append(convArgs, "-c")
		}
		convArgs = append(convArgs, rawDiskPath, tmpOut)
		if out, err := exec.CommandContext(ctx, "qemu-img", convArgs...).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("qemu-img convert: %w (%s)", err, strings.TrimSpace(string(out)))
		}
	} else {
		if err := os.Rename(rawDiskPath, tmpOut); err != nil {
			// Cross-filesystem fallback: sparse copy.
			dst, cerr := os.OpenFile(tmpOut, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
			if cerr != nil {
				return nil, cerr
			}
			if terr := dst.Truncate(int64(gptRes.TotalBytes)); terr != nil {
				_ = dst.Close()
				return nil, terr
			}
			cperr := copyFileSparseAt(dst, 0, rawDiskPath)
			clerr := dst.Close()
			if cperr != nil || clerr != nil {
				return nil, errors.Join(cperr, clerr)
			}
		}
	}

	if err := os.Rename(tmpOut, req.OutPath); err != nil {
		return nil, fmt.Errorf("commit exported disk %s: %w", req.OutPath, err)
	}

	sizeBytes, digest, err := fileSizeAndSHA256(req.OutPath)
	if err != nil {
		return nil, err
	}

	return &ExportResult{
		OutPath:      req.OutPath,
		Format:       outFmt,
		Firmware:     fw,
		Arch:         m.Arch,
		Kernel:       k.Version,
		SizeBytes:    sizeBytes,
		VirtualBytes: gptRes.TotalBytes,
		SHA256:       digest,
		Partitions:   gptRes.Partitions,
	}, nil
}

func resolveInitramfs(m *spec.VMManifest, bundleDir, override string) (string, error) {
	if strings.TrimSpace(override) != "" {
		if _, err := os.Stat(override); err != nil {
			return "", fmt.Errorf("initramfs %s: %w", override, err)
		}
		return override, nil
	}
	name := fmt.Sprintf("micro-initramfs.%s.cpio.gz", m.Arch)
	candidates := []string{
		filepath.Join("/dqd/initramfs", name),
	}
	if m.Initramfs != nil && m.Initramfs.Path != "" {
		candidates = append(candidates, filepath.Join(bundleDir, filepath.FromSlash(m.Initramfs.Path)))
	}
	candidates = append(candidates, filepath.Join(bundleDir, "initramfs", name))
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", fmt.Errorf("micro-initramfs not found (searched %v)", candidates)
}

func concatFiles(outPath string, inputs ...string) error {
	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer out.Close()
	for _, src := range inputs {
		if src == "" {
			continue
		}
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		_, cperr := io.Copy(out, in)
		clerr := in.Close()
		if cperr != nil || clerr != nil {
			return errors.Join(cperr, clerr)
		}
	}
	return out.Close()
}

func createSparseExt4(ctx context.Context, outPath string, sizeMB int64, label string, disableFeats []string) error {
	f, err := os.OpenFile(outPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if err := f.Truncate(sizeMB * 1024 * 1024); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	args := []string{"-t", "ext4", "-q", "-F", "-L", label}
	if len(disableFeats) > 0 {
		disabled := make([]string, 0, len(disableFeats))
		for _, feat := range disableFeats {
			disabled = append(disabled, "^"+feat)
		}
		args = append(args, "-O", strings.Join(disabled, ","))
	}
	args = append(args, outPath)
	if out, err := exec.CommandContext(ctx, "mke2fs", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("mke2fs %v: %w (%s)", args, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func mergeDisableFeatures(a, b []string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	var out []string
	for _, list := range [][]string{a, b} {
		for _, item := range list {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			if _, ok := seen[item]; ok {
				continue
			}
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	return out
}

// buildExportCmdline constructs the Linux kernel cmdline written into grub.cfg,
// mirroring runtime/internal/qemu/launch.go so dqd-init mounts partitions identically.
func buildExportCmdline(m *spec.VMManifest, k *spec.KernelMeta, extraOverride string) string {
	var parts []string
	if m.Guest.Console != "" {
		parts = append(parts, "console="+m.Guest.Console)
	}
	parts = append(parts, "dqd.mode="+string(m.StorageMode))
	parts = append(parts, "dqd.init="+m.Guest.Init)
	parts = append(parts, fmt.Sprintf("dqd.rw=%s:ext4", m.RWDisk.Serial))

	if m.StorageMode == spec.StorageModeLayeredOverlay {
		layerSpecs := make([]string, 0, len(m.RootfsLayers))
		for _, l := range m.RootfsLayers {
			layerSpecs = append(layerSpecs, fmt.Sprintf("%s:%s", l.Serial, l.Format))
		}
		parts = append(parts, "dqd.layers="+strings.Join(layerSpecs, ","))
	}
	if k.Artifacts.ModulesImg != "" {
		parts = append(parts, fmt.Sprintf("dqd.mods=%s:%s", spec.ModulesDiskSerial, k.Artifacts.ModulesFormat))
	}
	if len(m.DataMounts) > 0 {
		dataSpecs := make([]string, 0, len(m.DataMounts))
		for _, dm := range m.DataMounts {
			if dm.Mode == spec.DataMountSeeded {
				dataSpecs = append(dataSpecs, fmt.Sprintf("%s:seeded:%s:%s", dm.ID, dm.Serial, dm.Mountpoint))
			} else {
				dataSpecs = append(dataSpecs, fmt.Sprintf("%s:empty:%s", dm.ID, dm.Mountpoint))
			}
		}
		parts = append(parts, "dqd.data="+strings.Join(dataSpecs, ","))
	}

	parts = append(parts, k.CmdlineDefaults...)
	parts = append(parts, m.Kernel.CmdlineExtra...)
	if strings.TrimSpace(extraOverride) != "" {
		parts = append(parts, strings.Fields(extraOverride)...)
	}
	return strings.Join(parts, " ")
}

func fileSizeAndSHA256(p string) (int64, string, error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return n, "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}
