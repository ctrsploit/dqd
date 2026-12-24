package exporter

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"strings"
	"unicode/utf16"
)

const (
	SectorSize       = 512
	AlignSectors     = 2048 // 1 MiB alignment
	GPTEntryCount    = 128
	GPTEntrySize     = 128
	GPTHeaderSize    = 92
	GPTTableSectors  = (GPTEntryCount * GPTEntrySize) / SectorSize // 32 sectors
	FirstUsableLBA   = 2 + GPTTableSectors                         // LBA 34
	BIOSBootLBA      = AlignSectors                                // LBA 2048 (1 MiB)
	BIOSBootSectors  = AlignSectors                                // 1 MiB BIOS Boot Partition
	MBRBootstrapSize = 440
)

// Standard GPT Partition Type GUIDs (UEFI Specification 2.10).
const (
	TypeGUIDBIOSBoot = "21686148-6449-6E6F-744E-656564454649" // EF02 ("Hah!IdontNeedEFI")
	TypeGUIDESP      = "C12A7328-F81F-11D2-BA4B-00A0C93EC93B" // EF00 EFI System Partition
	TypeGUIDLinuxFS  = "0FC63DAF-8483-4772-8E79-3D69D8477DE4" // 8300 Linux filesystem
)

// PartitionInput describes one partition to be placed into a GPT disk image.
type PartitionInput struct {
	Name       string // GPT UTF-16LE partition name (PARTNAME, max 36 chars)
	TypeGUID   string // canonical UUID string
	DataPath   string // optional file whose contents populate the partition (sparse copy)
	DataBytes  []byte // optional in-memory contents (mutually exclusive with DataPath)
	MinSectors uint64 // optional minimum sector count (aligned up to 1 MiB)
}

// PlacedPartition records the exact LBA range assigned to a partition.
type PlacedPartition struct {
	Number     int    `json:"number"`
	Name       string `json:"name"`
	TypeGUID   string `json:"type_guid"`
	StartLBA   uint64 `json:"start_lba"`
	EndLBA     uint64 `json:"end_lba"`
	SizeBytes  uint64 `json:"size_bytes"`
}

// GPTDiskResult summarizes a written GPT disk image.
type GPTDiskResult struct {
	TotalSectors uint64
	TotalBytes   uint64
	Partitions   []PlacedPartition
}

// parseMixedEndianGUID converts a canonical RFC 4122 UUID string into UEFI
// GPT's mixed-endian 16-byte representation (first 3 groups LE, last 2 BE).
func parseMixedEndianGUID(s string) ([16]byte, error) {
	var out [16]byte
	parts := strings.Split(strings.TrimSpace(s), "-")
	if len(parts) != 5 {
		return out, fmt.Errorf("invalid GUID %q", s)
	}
	wantLens := [5]int{8, 4, 4, 4, 12}
	var raw [5][]byte
	for i, p := range parts {
		if len(p) != wantLens[i] {
			return out, fmt.Errorf("invalid GUID %q segment %d", s, i)
		}
		b, err := hex.DecodeString(p)
		if err != nil {
			return out, fmt.Errorf("invalid GUID %q: %w", s, err)
		}
		raw[i] = b
	}
	// Group 0 (4 bytes LE)
	out[0], out[1], out[2], out[3] = raw[0][3], raw[0][2], raw[0][1], raw[0][0]
	// Group 1 (2 bytes LE)
	out[4], out[5] = raw[1][1], raw[1][0]
	// Group 2 (2 bytes LE)
	out[6], out[7] = raw[2][1], raw[2][0]
	// Groups 3 & 4 (8 bytes BE)
	copy(out[8:10], raw[3])
	copy(out[10:16], raw[4])
	return out, nil
}

// deterministicGUID derives a reproducible v4-shaped GUID from seed text.
func deterministicGUID(seed string) [16]byte {
	sum := sha256.Sum256([]byte("dqd-gpt-guid:" + seed))
	var g [16]byte
	copy(g[:], sum[:16])
	// Set RFC 4122 version 4 and variant bits (in mixed-endian layout).
	g[7] = (g[7] & 0x0f) | 0x40
	g[8] = (g[8] & 0x3f) | 0x80
	return g
}

func alignUp(v, align uint64) uint64 {
	if align == 0 || v%align == 0 {
		return v
	}
	return ((v / align) + 1) * align
}

func encodeUTF16LEFixed36(name string) ([72]byte, error) {
	var out [72]byte
	u16 := utf16.Encode([]rune(name))
	if len(u16) > 36 {
		return out, fmt.Errorf("GPT partition name %q exceeds 36 UTF-16 code units", name)
	}
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(out[i*2:i*2+2], v)
	}
	return out, nil
}

// WriteGPTDisk builds a sparse GPT whole-disk raw image at outPath in pure
// userspace (zero losetup/mount/parted). When mbrBootCode is non-empty, its
// first 440 bytes are placed into the Protective MBR bootstrap region (LBA 0).
func WriteGPTDisk(outPath string, seed string, mbrBootCode []byte, parts []PartitionInput) (*GPTDiskResult, error) {
	if len(parts) == 0 {
		return nil, errors.New("at least one GPT partition is required")
	}
	if len(parts) > GPTEntryCount {
		return nil, fmt.Errorf("too many partitions (%d > %d)", len(parts), GPTEntryCount)
	}
	if len(mbrBootCode) > MBRBootstrapSize {
		return nil, fmt.Errorf("MBR boot code length %d exceeds %d bytes", len(mbrBootCode), MBRBootstrapSize)
	}

	// Determine partition sizes and 1 MiB-aligned LBA placement.
	placed := make([]PlacedPartition, 0, len(parts))
	curLBA := uint64(AlignSectors) // LBA 2048 (1 MiB)
	for i, p := range parts {
		if p.DataPath != "" && len(p.DataBytes) > 0 {
			return nil, fmt.Errorf("partition %q cannot set both DataPath and DataBytes", p.Name)
		}
		var dataSize uint64
		if p.DataPath != "" {
			fi, err := os.Stat(p.DataPath)
			if err != nil {
				return nil, fmt.Errorf("stat partition %q source %s: %w", p.Name, p.DataPath, err)
			}
			dataSize = uint64(fi.Size())
		} else {
			dataSize = uint64(len(p.DataBytes))
		}
		sectors := (dataSize + SectorSize - 1) / SectorSize
		if sectors < p.MinSectors {
			sectors = p.MinSectors
		}
		if sectors == 0 {
			sectors = AlignSectors
		}
		sectors = alignUp(sectors, AlignSectors)

		placed = append(placed, PlacedPartition{
			Number:    i + 1,
			Name:      p.Name,
			TypeGUID:  p.TypeGUID,
			StartLBA:  curLBA,
			EndLBA:    curLBA + sectors - 1,
			SizeBytes: sectors * SectorSize,
		})
		curLBA += sectors
	}

	// Reserve trailing 33 sectors (32 backup entries + 1 backup header), aligned to 1 MiB.
	totalSectors := alignUp(curLBA+GPTTableSectors+1, AlignSectors)
	lastUsableLBA := totalSectors - GPTTableSectors - 2
	backupEntriesLBA := totalSectors - GPTTableSectors - 1
	backupHeaderLBA := totalSectors - 1
	totalBytes := totalSectors * SectorSize

	f, err := os.OpenFile(outPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, fmt.Errorf("create GPT disk %s: %w", outPath, err)
	}
	defer f.Close()

	if err := f.Truncate(int64(totalBytes)); err != nil {
		return nil, fmt.Errorf("truncate GPT disk to %d bytes: %w", totalBytes, err)
	}

	// Build Protective MBR (LBA 0).
	var mbr [SectorSize]byte
	if len(mbrBootCode) > 0 {
		copy(mbr[:MBRBootstrapSize], mbrBootCode)
	}
	diskSig := sha256.Sum256([]byte("dqd-mbr-sig:" + seed))
	copy(mbr[440:444], diskSig[:4])
	// Entry 0: Protective MBR partition type 0xEE covering LBA 1..min(totalSectors-1, 0xFFFFFFFF).
	mbr[446] = 0x00 // non-bootable per UEFI spec (SeaBIOS boots MBR code regardless; OVMF requires 0x00)
	mbr[447], mbr[448], mbr[449] = 0x00, 0x02, 0x00
	mbr[450] = 0xEE
	mbr[451], mbr[452], mbr[453] = 0xFF, 0xFF, 0xFF
	binary.LittleEndian.PutUint32(mbr[454:458], 1)
	pmbrSectors := totalSectors - 1
	if pmbrSectors > 0xFFFFFFFF {
		pmbrSectors = 0xFFFFFFFF
	}
	binary.LittleEndian.PutUint32(mbr[458:462], uint32(pmbrSectors))
	mbr[510] = 0x55
	mbr[511] = 0xAA

	if _, err := f.WriteAt(mbr[:], 0); err != nil {
		return nil, fmt.Errorf("write Protective MBR: %w", err)
	}

	// Build GPT Partition Entry Array (128 * 128 = 16384 bytes).
	entriesBuf := make([]byte, GPTEntryCount*GPTEntrySize)
	for i, pp := range placed {
		typeGUID, err := parseMixedEndianGUID(pp.TypeGUID)
		if err != nil {
			return nil, fmt.Errorf("partition %q type GUID: %w", pp.Name, err)
		}
		uniqGUID := deterministicGUID(fmt.Sprintf("%s:part:%d:%s", seed, i+1, pp.Name))
		nameU16, err := encodeUTF16LEFixed36(pp.Name)
		if err != nil {
			return nil, err
		}
		off := i * GPTEntrySize
		copy(entriesBuf[off:off+16], typeGUID[:])
		copy(entriesBuf[off+16:off+32], uniqGUID[:])
		binary.LittleEndian.PutUint64(entriesBuf[off+32:off+40], pp.StartLBA)
		binary.LittleEndian.PutUint64(entriesBuf[off+40:off+48], pp.EndLBA)
		binary.LittleEndian.PutUint64(entriesBuf[off+48:off+56], 0)
		copy(entriesBuf[off+56:off+128], nameU16[:])
	}
	entriesCRC := crc32.ChecksumIEEE(entriesBuf)
	diskGUID := deterministicGUID("disk:" + seed)

	primaryHdr := buildGPTHeader(1, backupHeaderLBA, FirstUsableLBA, lastUsableLBA, 2, diskGUID, entriesCRC)
	backupHdr := buildGPTHeader(backupHeaderLBA, 1, FirstUsableLBA, lastUsableLBA, backupEntriesLBA, diskGUID, entriesCRC)

	// Write Primary Header (LBA 1) and Primary Entries (LBA 2..33).
	if _, err := f.WriteAt(primaryHdr[:], SectorSize); err != nil {
		return nil, fmt.Errorf("write primary GPT header: %w", err)
	}
	if _, err := f.WriteAt(entriesBuf, 2*SectorSize); err != nil {
		return nil, fmt.Errorf("write primary GPT entries: %w", err)
	}

	// Copy each partition payload sparsely into its LBA range.
	for i, p := range parts {
		offset := int64(placed[i].StartLBA * SectorSize)
		if p.DataPath != "" {
			if err := copyFileSparseAt(f, offset, p.DataPath); err != nil {
				return nil, fmt.Errorf("write partition %q from %s: %w", p.Name, p.DataPath, err)
			}
		} else if len(p.DataBytes) > 0 {
			if _, err := f.WriteAt(p.DataBytes, offset); err != nil {
				return nil, fmt.Errorf("write partition %q bytes: %w", p.Name, err)
			}
		}
	}

	// Write Backup Entries and Backup Header at end of disk.
	if _, err := f.WriteAt(entriesBuf, int64(backupEntriesLBA*SectorSize)); err != nil {
		return nil, fmt.Errorf("write backup GPT entries: %w", err)
	}
	if _, err := f.WriteAt(backupHdr[:], int64(backupHeaderLBA*SectorSize)); err != nil {
		return nil, fmt.Errorf("write backup GPT header: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, err
	}

	return &GPTDiskResult{
		TotalSectors: totalSectors,
		TotalBytes:   totalBytes,
		Partitions:   placed,
	}, nil
}

func buildGPTHeader(myLBA, altLBA, firstUsable, lastUsable, entriesLBA uint64, diskGUID [16]byte, entriesCRC uint32) [SectorSize]byte {
	var hdr [SectorSize]byte
	copy(hdr[0:8], "EFI PART")
	binary.LittleEndian.PutUint32(hdr[8:12], 0x00010000)
	binary.LittleEndian.PutUint32(hdr[12:16], GPTHeaderSize)
	// hdr[16:20] = CRC32 filled below
	binary.LittleEndian.PutUint64(hdr[24:32], myLBA)
	binary.LittleEndian.PutUint64(hdr[32:40], altLBA)
	binary.LittleEndian.PutUint64(hdr[40:48], firstUsable)
	binary.LittleEndian.PutUint64(hdr[48:56], lastUsable)
	copy(hdr[56:72], diskGUID[:])
	binary.LittleEndian.PutUint64(hdr[72:80], entriesLBA)
	binary.LittleEndian.PutUint32(hdr[80:84], GPTEntryCount)
	binary.LittleEndian.PutUint32(hdr[84:88], GPTEntrySize)
	binary.LittleEndian.PutUint32(hdr[88:92], entriesCRC)

	crc := crc32.ChecksumIEEE(hdr[:GPTHeaderSize])
	binary.LittleEndian.PutUint32(hdr[16:20], crc)
	return hdr
}

// copyFileSparseAt copies srcPath into dst starting at baseOffset, skipping
// all-zero 64 KiB blocks so sparse ext4 images stay compact on disk.
func copyFileSparseAt(dst *os.File, baseOffset int64, srcPath string) error {
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()

	buf := make([]byte, 64*1024)
	var pos int64
	for {
		n, rerr := in.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if !isAllZeroBytes(chunk) {
				if _, werr := dst.WriteAt(chunk, baseOffset+pos); werr != nil {
					return werr
				}
			}
			pos += int64(n)
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	return nil
}

func isAllZeroBytes(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

// VerifyGPTDisk validates the Protective MBR, primary & backup GPT headers,
// CRC32 checksums, and partition entry array of a raw GPT disk image.
func VerifyGPTDisk(diskPath string) error {
	f, err := os.Open(diskPath)
	if err != nil {
		return err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if fi.Size() < (FirstUsableLBA+GPTTableSectors+2)*SectorSize || fi.Size()%SectorSize != 0 {
		return fmt.Errorf("invalid GPT disk size %d", fi.Size())
	}
	totalSectors := uint64(fi.Size()) / SectorSize

	var mbr [SectorSize]byte
	if _, err := f.ReadAt(mbr[:], 0); err != nil {
		return err
	}
	if mbr[510] != 0x55 || mbr[511] != 0xAA || mbr[450] != 0xEE {
		return errors.New("invalid Protective MBR")
	}
	if mbr[446] != 0x00 {
		return fmt.Errorf("Protective MBR boot indicator = %#02x, want 0x00 (UEFI spec)", mbr[446])
	}

	backupHeaderLBA := totalSectors - 1
	backupEntriesLBA := totalSectors - GPTTableSectors - 1
	wantLastUsableLBA := totalSectors - GPTTableSectors - 2

	verifyHeader := func(lba uint64, wantMyLBA, wantAltLBA, wantEntriesLBA uint64) (uint32, error) {
		var hdr [SectorSize]byte
		if _, err := f.ReadAt(hdr[:], int64(lba*SectorSize)); err != nil {
			return 0, err
		}
		if !bytes.Equal(hdr[0:8], []byte("EFI PART")) {
			return 0, fmt.Errorf("LBA %d missing EFI PART signature", lba)
		}
		wantCRC := binary.LittleEndian.Uint32(hdr[16:20])
		var tmp [GPTHeaderSize]byte
		copy(tmp[:], hdr[:GPTHeaderSize])
		tmp[16], tmp[17], tmp[18], tmp[19] = 0, 0, 0, 0
		if gotCRC := crc32.ChecksumIEEE(tmp[:]); gotCRC != wantCRC {
			return 0, fmt.Errorf("LBA %d header CRC mismatch: got %#x want %#x", lba, gotCRC, wantCRC)
		}
		if my := binary.LittleEndian.Uint64(hdr[24:32]); my != wantMyLBA {
			return 0, fmt.Errorf("LBA %d MyLBA=%d want %d", lba, my, wantMyLBA)
		}
		if alt := binary.LittleEndian.Uint64(hdr[32:40]); alt != wantAltLBA {
			return 0, fmt.Errorf("LBA %d AlternateLBA=%d want %d", lba, alt, wantAltLBA)
		}
		if first := binary.LittleEndian.Uint64(hdr[40:48]); first != FirstUsableLBA {
			return 0, fmt.Errorf("LBA %d FirstUsableLBA=%d want %d", lba, first, FirstUsableLBA)
		}
		if last := binary.LittleEndian.Uint64(hdr[48:56]); last != wantLastUsableLBA {
			return 0, fmt.Errorf("LBA %d LastUsableLBA=%d want %d", lba, last, wantLastUsableLBA)
		}
		if ent := binary.LittleEndian.Uint64(hdr[72:80]); ent != wantEntriesLBA {
			return 0, fmt.Errorf("LBA %d PartitionEntryLBA=%d want %d", lba, ent, wantEntriesLBA)
		}
		return binary.LittleEndian.Uint32(hdr[88:92]), nil
	}

	primEntCRC, err := verifyHeader(1, 1, backupHeaderLBA, 2)
	if err != nil {
		return fmt.Errorf("primary GPT: %w", err)
	}
	backEntCRC, err := verifyHeader(backupHeaderLBA, backupHeaderLBA, 1, backupEntriesLBA)
	if err != nil {
		return fmt.Errorf("backup GPT: %w", err)
	}
	if primEntCRC != backEntCRC {
		return fmt.Errorf("primary/backup entries CRC mismatch (%#x vs %#x)", primEntCRC, backEntCRC)
	}

	primEntries := make([]byte, GPTEntryCount*GPTEntrySize)
	backEntries := make([]byte, GPTEntryCount*GPTEntrySize)
	if _, err := f.ReadAt(primEntries, 2*SectorSize); err != nil {
		return err
	}
	if _, err := f.ReadAt(backEntries, int64(backupEntriesLBA*SectorSize)); err != nil {
		return err
	}
	if !bytes.Equal(primEntries, backEntries) {
		return errors.New("primary and backup GPT partition entry arrays differ")
	}
	if got := crc32.ChecksumIEEE(primEntries); got != primEntCRC {
		return fmt.Errorf("partition entries CRC mismatch: got %#x want %#x", got, primEntCRC)
	}

	// Verify every non-empty partition entry stays within usable LBAs and does not overlap.
	type lbaRange struct {
		idx        int
		start, end uint64
	}
	var ranges []lbaRange
	for i := 0; i < GPTEntryCount; i++ {
		off := i * GPTEntrySize
		if isAllZeroBytes(primEntries[off : off+16]) {
			continue
		}
		start := binary.LittleEndian.Uint64(primEntries[off+32 : off+40])
		end := binary.LittleEndian.Uint64(primEntries[off+40 : off+48])
		if start < FirstUsableLBA || end > wantLastUsableLBA || start > end {
			return fmt.Errorf("partition %d LBA range %d..%d out of usable bounds %d..%d", i+1, start, end, FirstUsableLBA, wantLastUsableLBA)
		}
		for _, prev := range ranges {
			if start <= prev.end && end >= prev.start {
				return fmt.Errorf("partition %d (%d..%d) overlaps partition %d (%d..%d)", i+1, start, end, prev.idx, prev.start, prev.end)
			}
		}
		ranges = append(ranges, lbaRange{idx: i + 1, start: start, end: end})
	}
	return nil
}
