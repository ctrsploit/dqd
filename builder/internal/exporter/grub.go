package exporter

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ctrsploit/dqd/builder/spec"
)

// FirmwareMode selects which bootloader firmware targets are installed on the
// exported GPT disk image.
type FirmwareMode string

const (
	FirmwareHybrid FirmwareMode = "hybrid" // BIOS + UEFI on the same GPT disk (amd64 default)
	FirmwareBIOS   FirmwareMode = "bios"   // Legacy BIOS (i386-pc GRUB on GPT BIOS Boot Partition)
	FirmwareUEFI   FirmwareMode = "uefi"   // UEFI (x86_64-efi or arm64-efi GRUB on FAT32 ESP)
)

const (
	defaultGRUBBIOSDir      = "/usr/lib/grub/i386-pc"
	defaultGRUBUEFIAMD64Dir = "/usr/lib/grub/x86_64-efi"
	defaultGRUBUEFIARM64Dir = "/usr/lib/grub/arm64-efi"
)

func resolveFirmwareMode(arch spec.Arch, requested FirmwareMode) (FirmwareMode, error) {
	if requested == "" {
		if arch == spec.ArchARM64 {
			return FirmwareUEFI, nil
		}
		return FirmwareHybrid, nil
	}
	switch requested {
	case FirmwareHybrid, FirmwareBIOS:
		if arch != spec.ArchAMD64 {
			return "", fmt.Errorf("firmware mode %q is only supported on amd64 (use --firmware uefi for %s)", requested, arch)
		}
		return requested, nil
	case FirmwareUEFI:
		return requested, nil
	default:
		return "", fmt.Errorf("unsupported firmware mode %q (expected hybrid, bios, or uefi)", requested)
	}
}

func (f FirmwareMode) wantsBIOS() bool {
	return f == FirmwareHybrid || f == FirmwareBIOS
}

func (f FirmwareMode) wantsUEFI() bool {
	return f == FirmwareHybrid || f == FirmwareUEFI
}

// deriveFATVolumeID returns a deterministic 8-hex-char FAT32 volume serial ID
// (for mkfs.fat -i) and its GRUB `search --fs-uuid` hyphenated form (XXXX-XXXX).
func deriveFATVolumeID(seed string) (mkfsHex string, grubUUID string) {
	sum := sha256.Sum256([]byte("dqd-esp-fat32:" + seed))
	// Avoid all-zero serial ID which some FAT implementations treat as unset.
	if sum[0] == 0 && sum[1] == 0 && sum[2] == 0 && sum[3] == 0 {
		sum[0] = 0xD0
	}
	h := strings.ToUpper(hex.EncodeToString(sum[:4]))
	return h, h[:4] + "-" + h[4:]
}

func renderEarlyGRUBConfig(espGRUBUUID string) string {
	return fmt.Sprintf("search --no-floppy --fs-uuid --set=root %s\nset prefix=($root)/boot/grub\nconfigfile $prefix/grub.cfg\n", espGRUBUUID)
}

func sanitizeGRUBDoubleQuoted(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if r == '"' || r == '\\' || r == '$' || r == '`' {
			sb.WriteByte('_')
			continue
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

func validateExportCmdline(cmdline string) error {
	for _, r := range cmdline {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("cmdline contains invalid control character %q", r)
		}
		switch r {
		case ';', '"', '\'', '`', '$', '|', '&', '\\', '#', '{', '}', '<', '>':
			return fmt.Errorf("cmdline contains unsupported GRUB shell character %q", r)
		}
	}
	return nil
}

func renderGRUBConfig(arch spec.Arch, kernelVersion, cmdline string, timeoutSec int) string {
	if timeoutSec < 0 {
		timeoutSec = 0
	}
	var sb strings.Builder
	if arch == spec.ArchAMD64 {
		sb.WriteString("serial --unit=0 --speed=115200\n")
		sb.WriteString("terminal_input serial console\n")
		sb.WriteString("terminal_output serial console\n")
	} else {
		sb.WriteString("terminal_input console\n")
		sb.WriteString("terminal_output console\n")
	}
	fmt.Fprintf(&sb, "set timeout=%d\n", timeoutSec)
	sb.WriteString("set default=0\n\n")
	fmt.Fprintf(&sb, "menuentry \"dqd Linux (%s)\" {\n", sanitizeGRUBDoubleQuoted(kernelVersion))
	fmt.Fprintf(&sb, "    linux /boot/vmlinuz %s\n", cmdline)
	sb.WriteString("    initrd /boot/initrd.img\n")
	sb.WriteString("}\n")
	return sb.String()
}

// patchGRUBBootImg patches GRUB2's i386-pc boot.img (512 bytes) to jump to
// coreStartLBA and returns the 440-byte MBR bootstrap slice.
// Offsets verified against GRUB2 i386-pc boot.S / boot.h:
//   - offset 90..91 (0x5a): GRUB_BOOT_MACHINE_KERNEL_ADDR (0x8000)
//   - offset 92..99 (0x5c): GRUB_BOOT_MACHINE_KERNEL_SECTOR (uint64 LE)
func patchGRUBBootImg(bootImg []byte, coreStartLBA uint64) ([]byte, error) {
	if len(bootImg) != SectorSize {
		return nil, fmt.Errorf("unexpected GRUB boot.img size %d (want %d)", len(bootImg), SectorSize)
	}
	if bootImg[510] != 0x55 || bootImg[511] != 0xAA {
		return nil, errors.New("GRUB boot.img missing 0x55AA signature")
	}
	if addr := binary.LittleEndian.Uint16(bootImg[90:92]); addr != 0x8000 {
		return nil, fmt.Errorf("unexpected GRUB boot.img kernel load addr %#04x (want 0x8000)", addr)
	}
	patched := make([]byte, MBRBootstrapSize)
	copy(patched, bootImg[:MBRBootstrapSize])
	binary.LittleEndian.PutUint64(patched[92:100], coreStartLBA)
	return patched, nil
}

// patchGRUBCoreImg patches the embedded diskboot.img blocklist at the end of
// sector 0 of GRUB2's i386-pc core.img so sector 0 loads the contiguous tail
// of core.img from coreStartLBA+1.
// Offsets verified against GRUB2 i386-pc diskboot.S:
//   - offset 488..499: zero blocklist terminator
//   - offset 500..507: start LBA (uint64 LE) = coreStartLBA + 1
//   - offset 508..509: sector count (uint16 LE) = totalCoreSectors - 1
//   - offset 510..511: load segment (uint16 LE) = 0x0820
func patchGRUBCoreImg(coreImg []byte, coreStartLBA uint64) ([]byte, error) {
	if len(coreImg) < 2*SectorSize {
		return nil, fmt.Errorf("GRUB core.img too small (%d bytes)", len(coreImg))
	}
	paddedLen := int(alignUp(uint64(len(coreImg)), SectorSize))
	out := make([]byte, paddedLen)
	copy(out, coreImg)

	if seg := binary.LittleEndian.Uint16(out[510:512]); seg != 0x0820 {
		return nil, fmt.Errorf("unexpected GRUB core.img diskboot segment %#04x (want 0x0820)", seg)
	}
	if !isAllZeroBytes(out[488:500]) {
		return nil, errors.New("unexpected non-zero blocklist terminator in GRUB core.img")
	}
	totalSectors := uint64(paddedLen / SectorSize)
	if totalSectors > BIOSBootSectors {
		return nil, fmt.Errorf("GRUB core.img (%d sectors) exceeds %d-sector BIOS Boot Partition", totalSectors, BIOSBootSectors)
	}
	remSectors := totalSectors - 1
	if remSectors > 0xFFFF {
		return nil, fmt.Errorf("GRUB core.img sector count %d overflows uint16", remSectors)
	}

	binary.LittleEndian.PutUint64(out[500:508], coreStartLBA+1)
	binary.LittleEndian.PutUint16(out[508:510], uint16(remSectors))
	return out, nil
}

func buildBIOSBootImages(ctx context.Context, grubBIOSDir, workDir, earlyCfgPath string, coreStartLBA uint64) (mbrBoot []byte, coreImg []byte, err error) {
	if grubBIOSDir == "" {
		grubBIOSDir = defaultGRUBBIOSDir
	}
	bootImgPath := filepath.Join(grubBIOSDir, "boot.img")
	bootRaw, err := os.ReadFile(bootImgPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read GRUB BIOS boot.img (%s): %w", bootImgPath, err)
	}
	mbrBoot, err = patchGRUBBootImg(bootRaw, coreStartLBA)
	if err != nil {
		return nil, nil, err
	}

	corePath := filepath.Join(workDir, "grub-bios-core.img")
	args := []string{
		"-O", "i386-pc",
		"-d", grubBIOSDir,
		"-p", "/boot/grub",
		"-c", earlyCfgPath,
		"-o", corePath,
		"biosdisk", "part_gpt", "fat", "search", "search_fs_uuid",
		"normal", "configfile", "linux", "serial", "terminal",
	}
	if out, err := exec.CommandContext(ctx, "grub-mkimage", args...).CombinedOutput(); err != nil {
		return nil, nil, fmt.Errorf("grub-mkimage (i386-pc): %w (%s)", err, strings.TrimSpace(string(out)))
	}
	coreRaw, err := os.ReadFile(corePath)
	if err != nil {
		return nil, nil, fmt.Errorf("read generated core.img: %w", err)
	}
	coreImg, err = patchGRUBCoreImg(coreRaw, coreStartLBA)
	if err != nil {
		return nil, nil, err
	}
	return mbrBoot, coreImg, nil
}

func buildUEFIBootBinary(ctx context.Context, arch spec.Arch, grubUEFIDir, workDir, earlyCfgPath string) (efiPath string, efiBootName string, err error) {
	var target string
	var mods []string
	switch arch {
	case spec.ArchAMD64:
		if grubUEFIDir == "" {
			grubUEFIDir = defaultGRUBUEFIAMD64Dir
		}
		target = "x86_64-efi"
		efiBootName = "BOOTX64.EFI"
		mods = []string{
			"part_gpt", "fat", "search", "search_fs_uuid",
			"normal", "configfile", "linux", "serial", "terminal",
			"efi_gop", "efi_uga",
		}
	case spec.ArchARM64:
		if grubUEFIDir == "" {
			grubUEFIDir = defaultGRUBUEFIARM64Dir
		}
		target = "arm64-efi"
		efiBootName = "BOOTAA64.EFI"
		mods = []string{
			"part_gpt", "fat", "search", "search_fs_uuid",
			"normal", "configfile", "linux", "serial", "terminal",
			"efi_gop",
		}
	default:
		return "", "", fmt.Errorf("unsupported UEFI arch %q", arch)
	}

	if _, err := os.Stat(grubUEFIDir); err != nil {
		return "", "", fmt.Errorf("GRUB UEFI module dir %s not found (exporting %s UEFI images requires GRUB %s modules or an %s dqd-builder image): %w", grubUEFIDir, arch, target, arch, err)
	}
	efiPath = filepath.Join(workDir, efiBootName)
	args := []string{
		"-O", target,
		"-d", grubUEFIDir,
		"-p", "/boot/grub",
		"-c", earlyCfgPath,
		"-o", efiPath,
	}
	args = append(args, mods...)
	if out, err := exec.CommandContext(ctx, "grub-mkimage", args...).CombinedOutput(); err != nil {
		return "", "", fmt.Errorf("grub-mkimage (%s): %w (%s)", target, err, strings.TrimSpace(string(out)))
	}
	return efiPath, efiBootName, nil
}

// buildFAT32ESP creates a FAT32 EFI System Partition image in pure userspace
// using mkfs.fat and mtools (zero mount, zero root).
func buildFAT32ESP(
	ctx context.Context,
	espPath string,
	volumeHexID string,
	efiPath string,
	efiBootName string,
	grubCfgPath string,
	vmlinuzPath string,
	initrdPath string,
) error {
	var payloadBytes int64
	for _, p := range []string{efiPath, grubCfgPath, vmlinuzPath, initrdPath} {
		if p == "" {
			continue
		}
		fi, err := os.Stat(p)
		if err != nil {
			return fmt.Errorf("stat ESP input %s: %w", p, err)
		}
		payloadBytes += fi.Size()
	}
	// FAT32 requires >= 33 MiB minimum cluster count; use >= 64 MiB with 16 MiB headroom.
	espBytes := alignUp(uint64(payloadBytes)+16*1024*1024, 1024*1024)
	if espBytes < 64*1024*1024 {
		espBytes = 64 * 1024 * 1024
	}

	f, err := os.OpenFile(espPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("create ESP file %s: %w", espPath, err)
	}
	if err := f.Truncate(int64(espBytes)); err != nil {
		_ = f.Close()
		return fmt.Errorf("truncate ESP file: %w", err)
	}
	if err := f.Close(); err != nil {
		return err
	}

	mkArgs := []string{"-F", "32", "-i", volumeHexID, "-n", "DQD_ESP", espPath}
	if out, err := exec.CommandContext(ctx, "mkfs.fat", mkArgs...).CombinedOutput(); err != nil {
		return fmt.Errorf("mkfs.fat: %w (%s)", err, strings.TrimSpace(string(out)))
	}

	runMtools := func(bin string, args ...string) error {
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = append(os.Environ(), "MTOOLS_SKIP_CHECK=1")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		cmd.Stdout = &stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s %v: %w (%s)", bin, args, err, strings.TrimSpace(stderr.String()))
		}
		return nil
	}

	if err := runMtools("mmd", "-i", espPath, "::/boot", "::/boot/grub"); err != nil {
		return err
	}
	if efiPath != "" {
		if err := runMtools("mmd", "-i", espPath, "::/EFI", "::/EFI/BOOT"); err != nil {
			return err
		}
		if err := runMtools("mcopy", "-i", espPath, efiPath, "::/EFI/BOOT/"+efiBootName); err != nil {
			return err
		}
	}
	if err := runMtools("mcopy", "-i", espPath, grubCfgPath, "::/boot/grub/grub.cfg"); err != nil {
		return err
	}
	if err := runMtools("mcopy", "-i", espPath, vmlinuzPath, "::/boot/vmlinuz"); err != nil {
		return err
	}
	if err := runMtools("mcopy", "-i", espPath, initrdPath, "::/boot/initrd.img"); err != nil {
		return err
	}
	return nil
}
