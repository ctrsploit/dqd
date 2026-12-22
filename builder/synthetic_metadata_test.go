package builder

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/ctrsploit/dqd/builder/internal/disk"
	"github.com/ctrsploit/dqd/builder/internal/oci"
	"github.com/ctrsploit/dqd/builder/spec"
)

// TestSyntheticMetadataFixtureEndToEnd verifies M1.1-AC-2:
// device nodes (char + block), uid/gid, setuid/setgid, hardlinks (surviving +
// target-deleted promotion), OCI whiteouts (.wh.<file> and .wh..wh..opq),
// binary security.capability, and security.selinux PAX xattrs are preserved
// intact in the generated block image without root privileges.
func TestSyntheticMetadataFixtureEndToEnd(t *testing.T) {
	// v2 cap_net_raw+ep capability xattr (20-byte binary struct).
	capNetRaw := string([]byte{
		0x01, 0x00, 0x00, 0x02,
		0x00, 0x20, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00,
	})
	selinuxCtx := "system_u:object_r:bin_t:s0"

	makeLayer := func(entries []struct {
		hdr  tar.Header
		body []byte
	}) []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for _, e := range entries {
			h := e.hdr
			h.Format = tar.FormatPAX
			if h.Typeflag == tar.TypeReg {
				h.Size = int64(len(e.body))
			}
			if err := tw.WriteHeader(&h); err != nil {
				t.Fatalf("write tar header %q: %v", h.Name, err)
			}
			if len(e.body) > 0 {
				if _, err := tw.Write(e.body); err != nil {
					t.Fatalf("write tar body %q: %v", h.Name, err)
				}
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatalf("close tar: %v", err)
		}
		return buf.Bytes()
	}

	layer0 := makeLayer([]struct {
		hdr  tar.Header
		body []byte
	}{
		{hdr: tar.Header{Name: "bin/", Typeflag: tar.TypeDir, Mode: 0o755}},
		{
			hdr: tar.Header{
				Name:     "bin/cap-suid",
				Typeflag: tar.TypeReg,
				Mode:     0o4755,
				Uid:      1001,
				Gid:      2002,
				PAXRecords: map[string]string{
					"SCHILY.xattr.security.capability": capNetRaw,
					"SCHILY.xattr.security.selinux":    selinuxCtx,
				},
			},
			body: []byte("cap-suid-binary"),
		},
		{
			hdr: tar.Header{
				Name:     "bin/cap-suid-link",
				Typeflag: tar.TypeLink,
				Linkname: "bin/cap-suid",
			},
		},
		{
			hdr: tar.Header{
				Name:     "bin/sgid-bin",
				Typeflag: tar.TypeReg,
				Mode:     0o2755,
				Uid:      0,
				Gid:      42,
			},
			body: []byte("sgid-binary"),
		},
		{
			hdr: tar.Header{
				Name:     "dev/null",
				Typeflag: tar.TypeChar,
				Mode:     0o666,
				Devmajor: 1,
				Devminor: 3,
			},
		},
		{
			hdr: tar.Header{
				Name:     "dev/vda",
				Typeflag: tar.TypeBlock,
				Mode:     0o660,
				Devmajor: 253,
				Devminor: 0,
			},
		},
		{hdr: tar.Header{Name: "etc/opqdir/", Typeflag: tar.TypeDir, Mode: 0o755}},
		{hdr: tar.Header{Name: "etc/opqdir/old.txt", Typeflag: tar.TypeReg, Mode: 0o644}, body: []byte("old")},
		{hdr: tar.Header{Name: "tmp/hl-orig", Typeflag: tar.TypeReg, Mode: 0o644}, body: []byte("hardlink-payload")},
		{hdr: tar.Header{Name: "tmp/hl-keep", Typeflag: tar.TypeLink, Linkname: "tmp/hl-orig"}},
	})

	layer1 := makeLayer([]struct {
		hdr  tar.Header
		body []byte
	}{
		{hdr: tar.Header{Name: "tmp/.wh.hl-orig", Typeflag: tar.TypeReg, Mode: 0o644}},
		{hdr: tar.Header{Name: "etc/.wh.parent-deleted", Typeflag: tar.TypeReg, Mode: 0o644}},
		{hdr: tar.Header{Name: "etc/opqdir/new.txt", Typeflag: tar.TypeReg, Mode: 0o644}, body: []byte("new")},
		{hdr: tar.Header{Name: "etc/opqdir/.wh..wh..opq", Typeflag: tar.TypeReg, Mode: 0o644}},
	})

	ociDir := t.TempDir()
	writeMultiLayerOCILayout(t, ociDir, [][]byte{layer0, layer1})

	// Test EROFS when mkfs.erofs is available (standard inside builder container).
	if disk.HasTool(spec.FormatEROFS) {
		t.Run("erofs", func(t *testing.T) {
			outDir := t.TempDir()
			res, err := Build(context.Background(), BuildRequest{
				OCILayoutDir:        ociDir,
				OutDir:              outDir,
				PreferredFormat:     spec.FormatEROFS,
				SkipKernelExtract:   true,
				SkipGuestInject:     true,
				CrossLayerWhiteouts: true,
			})
			if err != nil {
				t.Fatalf("Build(erofs): %v", err)
			}
			verifyEROFSFixture(t, res.LayerPath, capNetRaw, selinuxCtx)
		})
	}

	// Test SquashFS when sqfstar is available.
	if disk.HasTool(spec.FormatSquashFS) {
		t.Run("squashfs", func(t *testing.T) {
			outDir := t.TempDir()
			res, err := Build(context.Background(), BuildRequest{
				OCILayoutDir:        ociDir,
				OutDir:              outDir,
				PreferredFormat:     spec.FormatSquashFS,
				SkipKernelExtract:   true,
				SkipGuestInject:     true,
				CrossLayerWhiteouts: true,
			})
			if err != nil {
				t.Fatalf("Build(squashfs): %v", err)
			}
			verifySquashFSFixture(t, res.LayerPath)
		})
	}
}

type erofsInodeInfo struct {
	mode   uint16
	uid    uint32
	gid    uint32
	nlink  uint32
	rdev   uint32
	xattrs map[string]string
}

var nidRegex = regexp.MustCompile(`NID:\s*([0-9]+)`)

func readEROFSInode(t *testing.T, img []byte, nid uint64) erofsInodeInfo {
	t.Helper()
	if len(img) < 1024+128 {
		t.Fatalf("erofs image too small (%d bytes)", len(img))
	}
	magic := binary.LittleEndian.Uint32(img[1024 : 1024+4])
	if magic != 0xE0F5E1E2 {
		t.Fatalf("invalid erofs magic 0x%x", magic)
	}
	blkSz := uint64(1) << img[1024+12]
	metaBlkAddr := uint64(binary.LittleEndian.Uint32(img[1024+40 : 1024+44]))
	off := metaBlkAddr*blkSz + nid*32

	iFormat := binary.LittleEndian.Uint16(img[off : off+2])
	xattrICount := binary.LittleEndian.Uint16(img[off+2 : off+4])
	iMode := binary.LittleEndian.Uint16(img[off+4 : off+6])

	var info erofsInodeInfo
	info.mode = iMode
	info.xattrs = make(map[string]string)

	var inodeSize uint64
	if iFormat&1 == 0 {
		// Compact 32-byte inode
		inodeSize = 32
		info.nlink = uint32(binary.LittleEndian.Uint16(img[off+6 : off+8]))
		info.rdev = binary.LittleEndian.Uint32(img[off+16 : off+20])
		info.uid = uint32(binary.LittleEndian.Uint16(img[off+24 : off+26]))
		info.gid = uint32(binary.LittleEndian.Uint16(img[off+26 : off+28]))
	} else {
		// Extended 64-byte inode
		inodeSize = 64
		info.rdev = binary.LittleEndian.Uint32(img[off+16 : off+20])
		info.uid = binary.LittleEndian.Uint32(img[off+28 : off+32])
		info.gid = binary.LittleEndian.Uint32(img[off+32 : off+36])
		info.nlink = binary.LittleEndian.Uint32(img[off+36 : off+40])
	}

	if xattrICount > 0 {
		xOff := off + inodeSize
		xEnd := xOff + 12 + uint64(xattrICount-1)*4
		sharedCount := uint64(img[xOff+4])
		cur := xOff + 12 + sharedCount*4
		prefixMap := map[byte]string{
			1: "user.",
			2: "system.posix_acl_access",
			3: "system.posix_acl_default",
			4: "trusted.",
			6: "security.",
		}
		for cur+4 <= xEnd {
			nameLen := uint64(img[cur])
			nameIdx := img[cur+1]
			valLen := uint64(binary.LittleEndian.Uint16(img[cur+2 : cur+4]))
			if nameLen == 0 && valLen == 0 && nameIdx == 0 {
				break
			}
			nameStart := cur + 4
			valStart := nameStart + nameLen
			if valStart+valLen > xEnd {
				break
			}
			fullName := prefixMap[nameIdx] + string(img[nameStart:valStart])
			info.xattrs[fullName] = string(img[valStart : valStart+valLen])
			entrySize := 4 + nameLen + valLen
			if rem := entrySize % 4; rem != 0 {
				entrySize += 4 - rem
			}
			cur += entrySize
		}
	}
	return info
}

func decodeLinuxDev(rdev uint32) (major, minor uint32) {
	major = (rdev >> 8) & 0xfff
	minor = (rdev & 0xff) | ((rdev >> 12) & 0xfff00)
	return major, minor
}

func verifyEROFSFixture(t *testing.T, imgPath, capNetRaw, selinuxCtx string) {
	t.Helper()
	if _, err := exec.LookPath("dump.erofs"); err != nil {
		t.Skip("dump.erofs not installed")
	}
	imgBytes, err := os.ReadFile(imgPath)
	if err != nil {
		t.Fatalf("read erofs image: %v", err)
	}
	inodeFor := func(p string) (uint64, erofsInodeInfo) {
		out, err := exec.Command("dump.erofs", "--path="+p, imgPath).CombinedOutput()
		if err != nil {
			t.Fatalf("dump.erofs --path=%s failed: %v\n%s", p, err, string(out))
		}
		m := nidRegex.FindStringSubmatch(string(out))
		if m == nil {
			t.Fatalf("could not parse NID from dump.erofs output:\n%s", string(out))
		}
		nid, _ := strconv.ParseUint(m[1], 10, 64)
		return nid, readEROFSInode(t, imgBytes, nid)
	}

	// 1. setuid + uid/gid + hardlink nlink=2 + exact binary security.capability & security.selinux.
	suidNID, suid := inodeFor("/bin/cap-suid")
	if suid.uid != 1001 || suid.gid != 2002 {
		t.Fatalf("/bin/cap-suid uid/gid=%d/%d want 1001/2002", suid.uid, suid.gid)
	}
	if suid.mode&0o7777 != 0o4755 {
		t.Fatalf("/bin/cap-suid mode=%#o want 04755", suid.mode&0o7777)
	}
	if suid.nlink != 2 {
		t.Fatalf("/bin/cap-suid nlink=%d want 2", suid.nlink)
	}
	if suid.xattrs["security.capability"] != capNetRaw {
		t.Fatalf("security.capability mismatch: got %x want %x", suid.xattrs["security.capability"], capNetRaw)
	}
	if suid.xattrs["security.selinux"] != selinuxCtx {
		t.Fatalf("security.selinux mismatch: got %q want %q", suid.xattrs["security.selinux"], selinuxCtx)
	}

	// 2. Hardlink resolves to identical NID.
	linkNID, _ := inodeFor("/bin/cap-suid-link")
	if linkNID != suidNID {
		t.Fatalf("hardlink NID mismatch: %d != %d", linkNID, suidNID)
	}

	// 3. setgid + gid=42.
	_, sgid := inodeFor("/bin/sgid-bin")
	if sgid.mode&0o7777 != 0o2755 || sgid.gid != 42 {
		t.Fatalf("/bin/sgid-bin mode=%#o gid=%d want 02755 / 42", sgid.mode&0o7777, sgid.gid)
	}

	// 4. Char device 1:3 and Block device 253:0.
	_, devNull := inodeFor("/dev/null")
	if maj, min := decodeLinuxDev(devNull.rdev); devNull.mode&0o170000 != 0o020000 || maj != 1 || min != 3 {
		t.Fatalf("/dev/null mode=%#o dev=%d:%d want char 1:3", devNull.mode, maj, min)
	}
	_, devVda := inodeFor("/dev/vda")
	if maj, min := decodeLinuxDev(devVda.rdev); devVda.mode&0o170000 != 0o060000 || maj != 253 || min != 0 {
		t.Fatalf("/dev/vda mode=%#o dev=%d:%d want block 253:0", devVda.mode, maj, min)
	}

	// 5. Cross-layer OCI whiteout -> 0/0 char device.
	_, wh := inodeFor("/etc/parent-deleted")
	if maj, min := decodeLinuxDev(wh.rdev); wh.mode&0o170000 != 0o020000 || maj != 0 || min != 0 {
		t.Fatalf("/etc/parent-deleted mode=%#o dev=%d:%d want char 0:0", wh.mode, maj, min)
	}

	// 6. Opaque directory -> trusted.overlay.opaque=y, old.txt gone, new.txt kept.
	_, opq := inodeFor("/etc/opqdir")
	if opq.xattrs["trusted.overlay.opaque"] != "y" {
		t.Fatalf("/etc/opqdir xattrs=%v want trusted.overlay.opaque=y", opq.xattrs)
	}
	if out, err := exec.Command("dump.erofs", "--path=/etc/opqdir/old.txt", imgPath).CombinedOutput(); err == nil && !strings.Contains(string(out), "read inode failed") {
		t.Fatalf("expected /etc/opqdir/old.txt removed by .wh..wh..opq, got:\n%s", string(out))
	}
	_, _ = inodeFor("/etc/opqdir/new.txt")

	// 7. Verify fsck.erofs full image integrity (pure userspace, no mknod needed)
	// and verify promoted hardlink inode exists as a regular file with exact byte size.
	if out, err := exec.Command("fsck.erofs", imgPath).CombinedOutput(); err != nil {
		t.Fatalf("fsck.erofs integrity check failed: %v\n%s", err, string(out))
	}
	hlOut, err := exec.Command("dump.erofs", "--path=/tmp/hl-keep", imgPath).CombinedOutput()
	if err != nil || !strings.Contains(string(hlOut), "Size: 16") || !strings.Contains(string(hlOut), "regular file") {
		t.Fatalf("promoted hardlink /tmp/hl-keep check failed: err=%v out:\n%s", err, string(hlOut))
	}
}

func verifySquashFSFixture(t *testing.T, imgPath string) {
	t.Helper()
	if _, err := exec.LookPath("unsquashfs"); err != nil {
		t.Skip("unsquashfs not installed")
	}
	out, err := exec.Command("unsquashfs", "-lln", imgPath).CombinedOutput()
	if err != nil {
		t.Fatalf("unsquashfs -lln failed: %v\n%s", err, string(out))
	}
	listing := string(out)
	for _, want := range []string{
		"-rwsr-xr-x 1001/2002",
		"bin/cap-suid",
		"bin/cap-suid-link",
		"-rwxr-sr-x 0/42",
		"bin/sgid-bin",
		"crw-rw-rw- 0/0",
		"dev/null",
		"brw-rw---- 0/0",
		"dev/vda",
		"c--------- 0/0",
		"etc/parent-deleted",
		"etc/opqdir/new.txt",
		"tmp/hl-keep",
	} {
		if !strings.Contains(listing, want) {
			t.Fatalf("unsquashfs listing missing %q:\n%s", want, listing)
		}
	}
	if strings.Contains(listing, "etc/opqdir/old.txt") {
		t.Fatalf("old.txt should have been removed by .wh..wh..opq:\n%s", listing)
	}

	// Verify promoted hardlink content via unsquashfs -cat.
	catOut, err := exec.Command("unsquashfs", "-cat", imgPath, "tmp/hl-keep").CombinedOutput()
	if err != nil || string(catOut) != "hardlink-payload" {
		t.Fatalf("unsquashfs -cat tmp/hl-keep: err=%v out=%q", err, string(catOut))
	}

	// Verify both xattr sets (cap-suid security.* + opqdir trusted.overlay.opaque)
	// are stored in the SquashFS xattr table.
	sbOut, err := exec.Command("unsquashfs", "-s", imgPath).CombinedOutput()
	if err != nil {
		t.Fatalf("unsquashfs -s failed: %v", err)
	}
	if !strings.Contains(string(sbOut), "Number of xattr ids 2") {
		t.Fatalf("expected 2 xattr ids stored in squashfs superblock:\n%s", string(sbOut))
	}
}

func writeMultiLayerOCILayout(t *testing.T, dir string, rawTars [][]byte) {
	t.Helper()
	blobDir := filepath.Join(dir, "blobs", "sha256")
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		t.Fatalf("mkdir blobs: %v", err)
	}
	writeBlob := func(b []byte) (string, int64) {
		sum := sha256.Sum256(b)
		h := hex.EncodeToString(sum[:])
		if err := os.WriteFile(filepath.Join(blobDir, h), b, 0o644); err != nil {
			t.Fatalf("write blob: %v", err)
		}
		return "sha256:" + h, int64(len(b))
	}

	var diffIDs []string
	var layerDescs []oci.Descriptor
	for _, rawTar := range rawTars {
		diffSum := sha256.Sum256(rawTar)
		diffIDs = append(diffIDs, "sha256:"+hex.EncodeToString(diffSum[:]))
		var gz bytes.Buffer
		gw := gzip.NewWriter(&gz)
		_, _ = gw.Write(rawTar)
		_ = gw.Close()
		d, sz := writeBlob(gz.Bytes())
		layerDescs = append(layerDescs, oci.Descriptor{
			MediaType: oci.MediaTypeOCILayerTarGzip,
			Digest:    d,
			Size:      sz,
		})
	}

	cfg := oci.ImageConfig{Architecture: "amd64", OS: "linux"}
	cfg.RootFS.Type = "layers"
	cfg.RootFS.DiffIDs = diffIDs
	cfgBytes, _ := json.Marshal(cfg)
	cfgDigest, cfgSize := writeBlob(cfgBytes)

	mf := oci.Manifest{
		SchemaVersion: 2,
		MediaType:     oci.MediaTypeOCIImageManifest,
		Config:        oci.Descriptor{MediaType: oci.MediaTypeOCIImageConfig, Digest: cfgDigest, Size: cfgSize},
		Layers:        layerDescs,
	}
	mfBytes, _ := json.Marshal(mf)
	mfDigest, mfSize := writeBlob(mfBytes)

	idx := oci.Index{
		SchemaVersion: 2,
		MediaType:     oci.MediaTypeOCIImageIndex,
		Manifests: []oci.Descriptor{{
			MediaType: oci.MediaTypeOCIImageManifest,
			Digest:    mfDigest,
			Size:      mfSize,
			Platform:  &oci.Platform{OS: "linux", Architecture: "amd64"},
		}},
	}
	idxBytes, _ := json.Marshal(idx)
	_ = os.WriteFile(filepath.Join(dir, "index.json"), idxBytes, 0o644)
	_ = os.WriteFile(filepath.Join(dir, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o644)
}
