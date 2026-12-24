package exporter

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ctrsploit/dqd/builder/spec"
)

func TestParseMixedEndianGUIDBIOSBootEasterEgg(t *testing.T) {
	got, err := parseMixedEndianGUID(TypeGUIDBIOSBoot)
	if err != nil {
		t.Fatalf("parseMixedEndianGUID: %v", err)
	}
	if string(got[:]) != "Hah!IdontNeedEFI" {
		t.Fatalf("BIOS Boot TypeGUID mixed-endian = %q, want Hah!IdontNeedEFI", string(got[:]))
	}
}

func TestWriteAndVerifyGPTDisk(t *testing.T) {
	dir := t.TempDir()
	layerPath := filepath.Join(dir, "layer0.erofs")
	layerData := bytes.Repeat([]byte("EROFS-TEST-BLOCK"), 256)
	if err := os.WriteFile(layerPath, layerData, 0o644); err != nil {
		t.Fatal(err)
	}

	// Simulate sparse 4 MiB rw file with non-zero bytes at offset 0 and offset 2 MiB.
	rwPath := filepath.Join(dir, "rw.ext4")
	rwF, err := os.Create(rwPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := rwF.Truncate(4 * 1024 * 1024); err != nil {
		t.Fatal(err)
	}
	if _, err := rwF.WriteAt([]byte("EXT4-SUPER"), 1024); err != nil {
		t.Fatal(err)
	}
	if _, err := rwF.WriteAt([]byte("EXT4-TAIL"), 2*1024*1024); err != nil {
		t.Fatal(err)
	}
	_ = rwF.Close()

	mbrBoot := make([]byte, MBRBootstrapSize)
	copy(mbrBoot[0:4], []byte{0xEB, 0x63, 0x90, 0x90})
	binary.LittleEndian.PutUint64(mbrBoot[92:100], BIOSBootLBA)

	outDisk := filepath.Join(dir, "disk.raw")
	res, err := WriteGPTDisk(outDisk, "test-seed", mbrBoot, []PartitionInput{
		{Name: "dqd-bios", TypeGUID: TypeGUIDBIOSBoot, DataBytes: []byte("CORE-IMG"), MinSectors: BIOSBootSectors},
		{Name: "dqd-esp", TypeGUID: TypeGUIDESP, DataBytes: []byte("FAT32-ESP"), MinSectors: 2048},
		{Name: "dqd-layer-00", TypeGUID: TypeGUIDLinuxFS, DataPath: layerPath},
		{Name: "dqd-root-rw", TypeGUID: TypeGUIDLinuxFS, DataPath: rwPath},
	})
	if err != nil {
		t.Fatalf("WriteGPTDisk: %v", err)
	}
	if err := VerifyGPTDisk(outDisk); err != nil {
		t.Fatalf("VerifyGPTDisk: %v", err)
	}
	if len(res.Partitions) != 4 {
		t.Fatalf("got %d partitions, want 4", len(res.Partitions))
	}
	if res.Partitions[0].StartLBA != BIOSBootLBA {
		t.Fatalf("partition 0 StartLBA = %d, want %d", res.Partitions[0].StartLBA, BIOSBootLBA)
	}

	// Verify MBR bootstrap preserved and partition payloads readable at exact LBAs.
	f, err := os.Open(outDisk)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var mbrRead [MBRBootstrapSize]byte
	if _, err := f.ReadAt(mbrRead[:], 0); err != nil {
		t.Fatal(err)
	}
	if gotLBA := binary.LittleEndian.Uint64(mbrRead[92:100]); gotLBA != BIOSBootLBA {
		t.Fatalf("MBR patched LBA = %d, want %d", gotLBA, BIOSBootLBA)
	}

	gotLayer := make([]byte, len(layerData))
	if _, err := f.ReadAt(gotLayer, int64(res.Partitions[2].StartLBA*SectorSize)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotLayer, layerData) {
		t.Fatalf("layer partition data mismatch")
	}

	gotRW := make([]byte, 9)
	if _, err := f.ReadAt(gotRW, int64(res.Partitions[3].StartLBA*SectorSize)+2*1024*1024); err != nil {
		t.Fatal(err)
	}
	if string(gotRW) != "EXT4-TAIL" {
		t.Fatalf("sparse rw tail = %q, want EXT4-TAIL", string(gotRW))
	}
}

func TestPatchGRUBBootAndCoreImg(t *testing.T) {
	boot := make([]byte, SectorSize)
	binary.LittleEndian.PutUint16(boot[90:92], 0x8000)
	binary.LittleEndian.PutUint64(boot[92:100], 1)
	boot[510], boot[511] = 0x55, 0xAA

	mbr, err := patchGRUBBootImg(boot, 2048)
	if err != nil {
		t.Fatalf("patchGRUBBootImg: %v", err)
	}
	if len(mbr) != MBRBootstrapSize {
		t.Fatalf("len(mbr) = %d, want %d", len(mbr), MBRBootstrapSize)
	}
	if got := binary.LittleEndian.Uint64(mbr[92:100]); got != 2048 {
		t.Fatalf("patched boot.img sector = %d, want 2048", got)
	}

	core := make([]byte, 512*10+123) // unaligned -> padded to 11 sectors
	binary.LittleEndian.PutUint64(core[500:508], 2)
	binary.LittleEndian.PutUint16(core[510:512], 0x0820)
	patchedCore, err := patchGRUBCoreImg(core, 2048)
	if err != nil {
		t.Fatalf("patchGRUBCoreImg: %v", err)
	}
	if len(patchedCore) != 11*SectorSize {
		t.Fatalf("padded core len = %d, want %d", len(patchedCore), 11*SectorSize)
	}
	if gotStart := binary.LittleEndian.Uint64(patchedCore[500:508]); gotStart != 2049 {
		t.Fatalf("core blocklist start = %d, want 2049", gotStart)
	}
	if gotCount := binary.LittleEndian.Uint16(patchedCore[508:510]); gotCount != 10 {
		t.Fatalf("core blocklist count = %d, want 10", gotCount)
	}
}

func TestBuildExportCmdline(t *testing.T) {
	m := &spec.VMManifest{
		StorageMode: spec.StorageModeLayeredOverlay,
		Guest:       spec.GuestSpec{Init: "/sbin/init", Console: "ttyS0,115200n8"},
		RWDisk:      spec.RWDisk{Serial: spec.RWDiskSerial},
		RootfsLayers: []spec.RootfsLayer{
			{ID: "00-base", Serial: "dqd-layer-00", Format: spec.FormatEROFS},
			{ID: "01-runc", Serial: "dqd-layer-01", Format: spec.FormatEROFS},
		},
		DataMounts: []spec.DataMount{
			{ID: "docker", Mode: spec.DataMountEmpty, Mountpoint: "/var/lib/docker"},
		},
	}
	k := &spec.KernelMeta{
		Version: "6.8.0-163-generic",
		Artifacts: spec.KernelArtifacts{
			ModulesImg:    "modules.erofs",
			ModulesFormat: spec.FormatEROFS,
		},
		CmdlineDefaults: []string{"quiet"},
	}
	got := buildExportCmdline(m, k, "nokaslr")
	for _, want := range []string{
		"console=ttyS0,115200n8",
		"dqd.mode=layered_overlay",
		"dqd.init=/sbin/init",
		"dqd.rw=dqd-root-rw:ext4",
		"dqd.layers=dqd-layer-00:erofs,dqd-layer-01:erofs",
		"dqd.mods=dqd-mods:erofs",
		"dqd.data=docker:empty:/var/lib/docker",
		"quiet",
		"nokaslr",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("cmdline missing %q: %s", want, got)
		}
	}
	if err := validateExportCmdline(got); err != nil {
		t.Fatalf("validateExportCmdline(valid) failed: %v", err)
	}
}

func TestValidateExportCmdlineAndSanitize(t *testing.T) {
	for _, bad := range []string{
		"nokaslr; halt",
		"foo=\"bar\"",
		"init=/bin/sh\nhalt",
		"foo=$bar",
		"a|b",
		"a#comment",
	} {
		if err := validateExportCmdline(bad); err == nil {
			t.Fatalf("validateExportCmdline(%q) = nil, want error", bad)
		}
	}
	if got := sanitizeGRUBDoubleQuoted(`6.8.0-"bad"$x`); got != "6.8.0-_bad__x" {
		t.Fatalf("sanitizeGRUBDoubleQuoted = %q, want 6.8.0-_bad__x", got)
	}
}

func TestVerifyGPTDiskRejectsBootablePMBR(t *testing.T) {
	dir := t.TempDir()
	outDisk := filepath.Join(dir, "disk.raw")
	if _, err := WriteGPTDisk(outDisk, "pmbr-test", nil, []PartitionInput{
		{Name: "dqd-esp", TypeGUID: TypeGUIDESP, DataBytes: []byte("ESP"), MinSectors: 2048},
	}); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(outDisk, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{0x80}, 446); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	if err := VerifyGPTDisk(outDisk); err == nil {
		t.Fatalf("VerifyGPTDisk accepted bootable Protective MBR 0x80, want error")
	}
}
