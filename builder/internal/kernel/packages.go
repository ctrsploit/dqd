package kernel

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ctrsploit/dqd/builder/internal/disk"
	"github.com/ctrsploit/dqd/builder/internal/fsstream"
	"github.com/ctrsploit/dqd/builder/spec"
)

// PackageExtractRequest configures offline pure-userspace Kernel Bundle
// extraction from one or more .deb/.ddeb or .rpm packages (automatically
// merging linux-image, linux-modules, linux-modules-extra, and optional dbgsym).
type PackageExtractRequest struct {
	DebPaths        []string
	RPMPaths        []string
	Arch            spec.Arch
	OutBundleDir    string
	TempDir         string
	PreferredFormat spec.DiskFormat
	VersionOverride string
	VmlinuxPath     string
	ConfigPath      string
}

// LocalImportRequest configures importing a locally compiled kernel image and
// optional /lib/modules/<kver> directory into a standalone Kernel Bundle.
type LocalImportRequest struct {
	KernelImagePath string // required: vmlinuz, bzImage, or arm64 Image
	ModulesDir      string // optional: /lib/modules/<kver> directory (empty for CONFIG_MODULES=n)
	ConfigPath      string // optional: kernel .config
	VmlinuxPath     string // optional: uncompressed vmlinux ELF with debug symbols
	Version         string // optional: inferred from ModulesDir basename or bzImage header
	Arch            spec.Arch
	OutBundleDir    string
	TempDir         string
	PreferredFormat spec.DiskFormat
}

// ExtractFromPackages builds a standalone Kernel Bundle offline from .deb/.ddeb
// and/or .rpm package files without root, dpkg, rpm, or chroot.
func ExtractFromPackages(ctx context.Context, req PackageExtractRequest) (*ExtractResult, error) {
	if len(req.DebPaths) == 0 && len(req.RPMPaths) == 0 {
		return nil, errors.New("at least one .deb or .rpm package is required")
	}
	if req.OutBundleDir == "" {
		return nil, errors.New("output bundle dir is required")
	}
	arch := req.Arch
	if arch == "" {
		arch = spec.ArchAMD64
	}

	var openers []fsstream.LayerOpener
	for _, p := range req.DebPaths {
		debPath := p
		if _, err := os.Stat(debPath); err != nil {
			return nil, fmt.Errorf("stat deb %s: %w", debPath, err)
		}
		openers = append(openers, func() (io.ReadCloser, error) {
			return openDebNormalizedTar(ctx, debPath)
		})
	}
	for _, p := range req.RPMPaths {
		rpmPath := p
		if _, err := os.Stat(rpmPath); err != nil {
			return nil, fmt.Errorf("stat rpm %s: %w", rpmPath, err)
		}
		openers = append(openers, func() (io.ReadCloser, error) {
			return openRPMNormalizedTar(ctx, rpmPath)
		})
	}

	tree, err := fsstream.MergeLayers(openers, fsstream.MergeOptions{})
	if err != nil {
		return nil, fmt.Errorf("merge kernel packages: %w", err)
	}
	return ExtractFromTreeWithOptions(ctx, tree, openers, arch, req.OutBundleDir, req.TempDir, ExtractOptions{
		PreferredFormat:      req.PreferredFormat,
		VersionOverride:      req.VersionOverride,
		VmlinuxPath:          req.VmlinuxPath,
		ConfigPath:           req.ConfigPath,
		IncludeDebugFromTree: true,
	})
}

// ImportLocal imports a self-compiled kernel image (and optional modules dir,
// .config, and vmlinux debug binary) into a standalone Kernel Bundle.
func ImportLocal(ctx context.Context, req LocalImportRequest) (*ExtractResult, error) {
	if req.KernelImagePath == "" {
		return nil, errors.New("kernel image path is required")
	}
	if req.OutBundleDir == "" {
		return nil, errors.New("output bundle dir is required")
	}
	if _, err := os.Stat(req.KernelImagePath); err != nil {
		return nil, fmt.Errorf("stat kernel image: %w", err)
	}
	arch := req.Arch
	if arch == "" {
		arch = spec.ArchAMD64
	}

	var arm64ImageBytes []byte
	if arch == spec.ArchARM64 {
		rawImg, err := os.ReadFile(req.KernelImagePath)
		if err != nil {
			return nil, fmt.Errorf("read arm64 kernel image: %w", err)
		}
		arm64ImageBytes, err = normalizeARM64KernelImage(ctx, rawImg)
		if err != nil {
			return nil, fmt.Errorf("normalize arm64 kernel image: %w", err)
		}
	}

	kver := strings.TrimSpace(req.Version)
	if kver == "" && req.ModulesDir != "" {
		base := filepath.Base(filepath.Clean(req.ModulesDir))
		if _, err := ParseKernelRelease(base); err == nil {
			kver = base
		}
	}
	if kver == "" {
		if arch == spec.ArchARM64 {
			if detected, err := detectARM64ImageVersion(arm64ImageBytes); err == nil && detected != "" {
				kver = detected
			}
		} else if detected, err := detectBzImageVersion(req.KernelImagePath); err == nil && detected != "" {
			kver = detected
		}
	}
	if kver == "" {
		return nil, errors.New("cannot infer kernel version; pass --version explicitly")
	}
	rel, err := ParseKernelRelease(kver)
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(req.OutBundleDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir kernel bundle dir: %w", err)
	}

	// Install kernel image (normalized uncompressed Image on arm64) and compute its SHA256.
	imgArtifactName := "vmlinuz"
	if arch == spec.ArchARM64 {
		imgArtifactName = "Image"
	}
	imgOutPath := filepath.Join(req.OutBundleDir, imgArtifactName)
	var imgSHA string
	if arch == spec.ArchARM64 {
		if err := os.WriteFile(imgOutPath, arm64ImageBytes, 0o644); err != nil {
			return nil, fmt.Errorf("write arm64 kernel image: %w", err)
		}
		_, imgSHA, err = disk.FileDigest(imgOutPath)
		if err != nil {
			return nil, fmt.Errorf("hash arm64 kernel image: %w", err)
		}
	} else {
		imgSHA, err = copyFileDigest(req.KernelImagePath, imgOutPath)
		if err != nil {
			return nil, fmt.Errorf("install kernel image: %w", err)
		}
	}

	var cfgData []byte
	if req.ConfigPath != "" {
		cfgData, err = os.ReadFile(req.ConfigPath)
		if err != nil {
			return nil, fmt.Errorf("read config %s: %w", req.ConfigPath, err)
		}
	}

	artifacts := spec.KernelArtifacts{
		Image:       imgArtifactName,
		ImageSHA256: imgSHA,
	}

	var (
		deps     map[string][]string
		builtins map[string]bool
	)

	if req.ModulesDir != "" {
		modDirAbs, err := filepath.Abs(req.ModulesDir)
		if err != nil {
			return nil, err
		}
		if fi, err := os.Stat(modDirAbs); err != nil || !fi.IsDir() {
			return nil, fmt.Errorf("modules dir %q is not a readable directory", req.ModulesDir)
		}
		modRoot := "usr/lib/modules/" + kver
		opener := func() (io.ReadCloser, error) {
			return openDirAsTar(modDirAbs, modRoot)
		}
		openers := []fsstream.LayerOpener{opener}
		tree, err := fsstream.MergeLayers(openers, fsstream.MergeOptions{})
		if err != nil {
			return nil, fmt.Errorf("index local modules dir: %w", err)
		}

		depRelPath := modRoot + "/modules.dep"
		builtinRelPath := modRoot + "/modules.builtin"
		metaFiles, err := tree.ReadFiles(openers, func(p string, _ *fsstream.Node) bool {
			return p == depRelPath || p == builtinRelPath
		})
		if err != nil {
			return nil, fmt.Errorf("read local modules metadata: %w", err)
		}
		depData := metaFiles[depRelPath]
		builtinData := metaFiles[builtinRelPath]
		if len(depData) == 0 {
			generated, genErr := generateModulesDep(ctx, tree, openers, modRoot, kver, req.TempDir)
			if genErr != nil {
				return nil, fmt.Errorf("modules.dep missing in %s and depmod failed: %w", req.ModulesDir, genErr)
			}
			depData = generated["modules.dep"]
			for relName, content := range generated {
				_ = tree.PutFileUntracked("/"+modRoot+"/"+relName, content, 0o644)
			}
		}

		deps = parseModulesDep(depData)
		builtins = parseModulesBuiltin(builtinData)
		caps := inferCapabilities(rel, cfgData, deps, builtins)
		modFmt, err := selectBlockFormat(caps.FS, req.PreferredFormat)
		if err != nil {
			return nil, fmt.Errorf("select modules.img format: %w", err)
		}

		bootModRels := ComputeBootModuleClosure(deps, builtins, EarlyBootSeedModules)
		bootModSet := make(map[string]struct{}, len(bootModRels))
		for _, r := range bootModRels {
			bootModSet[modRoot+"/"+r] = struct{}{}
		}
		bootModFiles, err := tree.ReadFiles(openers, func(p string, _ *fsstream.Node) bool {
			_, wanted := bootModSet[p]
			return wanted
		})
		if err != nil {
			return nil, fmt.Errorf("read local boot modules: %w", err)
		}

		bootCPIOPath := filepath.Join(req.OutBundleDir, "boot-modules.cpio.gz")
		if err := buildBootModulesCPIO(ctx, bootCPIOPath, modRoot, bootModRels, bootModFiles); err != nil {
			return nil, err
		}
		_, bootCPIOSHA, err := disk.FileDigest(bootCPIOPath)
		if err != nil {
			return nil, err
		}

		modsImgPath := filepath.Join(req.OutBundleDir, "modules.img")
		diskOpts := disk.Options{
			EROFSProfile: caps.FS.EROFSProfile,
			SquashFSComp: PickSquashFSComp(caps.FS.SquashFSComp),
			UUIDSeed:     "dqd-modules:" + kver,
		}
		modsRes, err := disk.BuildFromTarStream(ctx, modFmt, diskOpts, modsImgPath, func(w io.Writer) error {
			return tree.WriteSubtreeTar(openers, req.TempDir, modRoot, w)
		})
		if err != nil {
			return nil, fmt.Errorf("build modules.img: %w", err)
		}

		artifacts.BootModules = "boot-modules.cpio.gz"
		artifacts.BootModulesSHA256 = bootCPIOSHA
		artifacts.ModulesImg = "modules.img"
		artifacts.ModulesImgSHA256 = modsRes.SHA256
		artifacts.ModulesFormat = modFmt
	}

	caps := inferCapabilities(rel, cfgData, deps, builtins)

	var dbgMeta *spec.KernelDebug
	if req.VmlinuxPath != "" {
		vmlinuxSHA, err := copyFileToDebug(req.VmlinuxPath, filepath.Join(req.OutBundleDir, "debug", "vmlinux"))
		if err != nil {
			return nil, fmt.Errorf("install debug vmlinux: %w", err)
		}
		dbgMeta = &spec.KernelDebug{
			Vmlinux:       "debug/vmlinux",
			VmlinuxSHA256: vmlinuxSHA,
		}
	}
	if len(cfgData) > 0 {
		cfgOut := filepath.Join(req.OutBundleDir, "debug", "config")
		if err := os.MkdirAll(filepath.Dir(cfgOut), 0o755); err != nil {
			return nil, fmt.Errorf("mkdir debug dir: %w", err)
		}
		if err := os.WriteFile(cfgOut, cfgData, 0o644); err != nil {
			return nil, fmt.Errorf("write debug config: %w", err)
		}
		if dbgMeta == nil {
			dbgMeta = &spec.KernelDebug{}
		}
		dbgMeta.Config = "debug/config"
	}

	km := &spec.KernelMeta{
		SchemaVersion:   spec.CurrentSchemaVersion,
		Arch:            arch,
		Version:         kver,
		KernelRelease:   rel,
		Artifacts:       artifacts,
		Capabilities:    caps,
		CmdlineDefaults: []string{"net.ifnames=0"},
		Debug:           dbgMeta,
	}
	metaBytes, err := spec.MarshalKernelMeta(km)
	if err != nil {
		return nil, fmt.Errorf("marshal kernel-meta.json: %w", err)
	}
	metaPath := filepath.Join(req.OutBundleDir, "kernel-meta.json")
	if err := os.WriteFile(metaPath, metaBytes, 0o644); err != nil {
		return nil, fmt.Errorf("write kernel-meta.json: %w", err)
	}
	_, metaSHA, err := disk.FileDigest(metaPath)
	if err != nil {
		return nil, err
	}

	return &ExtractResult{
		Version:    kver,
		BundleDir:  req.OutBundleDir,
		Meta:       km,
		MetaSHA256: metaSHA,
	}, nil
}

// discoverDebugVmlinux searches common dbgsym / debuginfo paths inside a VFS tree.
func discoverDebugVmlinux(tree *fsstream.Tree, kver string) string {
	candidates := []string{
		"usr/lib/debug/boot/vmlinux-" + kver,
		"usr/lib/debug/usr/lib/modules/" + kver + "/vmlinux",
		"usr/lib/debug/lib/modules/" + kver + "/vmlinux",
	}
	for _, c := range candidates {
		resolved := tree.ResolveSymlink(c)
		if n, ok := tree.Nodes[resolved]; ok && n.Group != nil && n.Group.Payload != nil && n.Group.Payload.Size > 0 {
			return resolved
		}
	}
	return ""
}

// streamTreeFileToDisk streams a single regular file directly from its source
// LayerOpener to dstPath while computing its SHA256 digest (avoiding buffering
// large 500MB+ DWARF vmlinux binaries in RAM).
func streamTreeFileToDisk(tree *fsstream.Tree, layers []fsstream.LayerOpener, relPath, dstPath string) (string, error) {
	n, ok := tree.Nodes[relPath]
	if !ok || n.Group == nil || n.Group.Payload == nil {
		return "", fmt.Errorf("file %q not found in tree", relPath)
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return "", err
	}
	p := n.Group.Payload
	if len(p.Inline) > 0 || p.Size == 0 {
		if err := os.WriteFile(dstPath, p.Inline, 0o644); err != nil {
			return "", err
		}
		_, sha, err := disk.FileDigest(dstPath)
		return sha, err
	}
	if p.SourceLayer < 0 || p.SourceLayer >= len(layers) {
		return "", fmt.Errorf("invalid source layer %d for %q", p.SourceLayer, relPath)
	}

	rc, err := layers[p.SourceLayer]()
	if err != nil {
		return "", err
	}
	defer rc.Close()

	tr := tar.NewReader(rc)
	for entryIdx := 0; ; entryIdx++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return "", fmt.Errorf("entry %d (%s) not found in layer %d", p.EntryIndex, relPath, p.SourceLayer)
		}
		if err != nil {
			return "", err
		}
		if hdr.Typeflag == tar.TypeXHeader || hdr.Typeflag == tar.TypeXGlobalHeader ||
			hdr.Typeflag == tar.TypeGNULongName || hdr.Typeflag == tar.TypeGNULongLink {
			continue
		}
		if entryIdx != p.EntryIndex {
			continue
		}

		out, err := os.Create(dstPath)
		if err != nil {
			return "", err
		}
		h := sha256.New()
		_, copyErr := io.Copy(io.MultiWriter(out, h), tr)
		closeErr := out.Close()
		if copyErr != nil || closeErr != nil {
			_ = os.Remove(dstPath)
			return "", errors.Join(copyErr, closeErr)
		}
		return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
	}
}

func copyFileToDebug(srcPath, dstPath string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return "", err
	}
	return copyFileDigest(srcPath, dstPath)
}

func copyFileDigest(srcPath, dstPath string) (string, error) {
	in, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer in.Close()

	out, err := os.Create(dstPath)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(out, h), in)
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(dstPath)
		return "", errors.Join(copyErr, closeErr)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// detectBzImageVersion reads the x86 Linux bzImage boot header kernel version
// string (Documentation/arch/x86/boot.rst: setup header 0x20e -> version offset).
func detectBzImageVersion(imgPath string) (string, error) {
	f, err := os.Open(imgPath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	var hdr [1024]byte
	n, err := io.ReadFull(f, hdr[:])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", err
	}
	if n < 0x210 || string(hdr[0x202:0x206]) != "HdrS" {
		return "", errors.New("not an x86 bzImage header")
	}
	verOff := int64(binary.LittleEndian.Uint16(hdr[0x20e:0x210])) + 0x200
	if _, err := f.Seek(verOff, io.SeekStart); err != nil {
		return "", err
	}
	var verBuf [256]byte
	vn, _ := f.Read(verBuf[:])
	s := string(verBuf[:vn])
	if idx := strings.IndexByte(s, 0); idx >= 0 {
		s = s[:idx]
	}
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return "", errors.New("empty bzImage version string")
	}
	if _, err := ParseKernelRelease(fields[0]); err != nil {
		return "", err
	}
	return fields[0], nil
}

// normalizePackageTarPath unifies pre-usrmerge (/lib/modules/...) and
// post-usrmerge (/usr/lib/modules/...) package paths so linux-modules and
// linux-modules-extra always merge into one directory tree even without a base
// rootfs symlink.
func normalizePackageTarPath(raw string) string {
	clean, ok := fsstream.NormalizePath(raw)
	if !ok || clean == "" {
		return ""
	}
	if clean == "lib/modules" || strings.HasPrefix(clean, "lib/modules/") {
		return "usr/" + clean
	}
	return clean
}

// openDebNormalizedTar parses a .deb/.ddeb GNU ar archive in pure Go, locates
// data.tar.{gz,xz,zst,bz2,}, decompresses it, and streams a normalized tar.
func openDebNormalizedTar(ctx context.Context, debPath string) (io.ReadCloser, error) {
	f, err := os.Open(debPath)
	if err != nil {
		return nil, err
	}
	magic := make([]byte, 8)
	if _, err := io.ReadFull(f, magic); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("read deb magic %s: %w", debPath, err)
	}
	if string(magic) != "!<arch>\n" {
		_ = f.Close()
		return nil, fmt.Errorf("%s is not a valid ar/.deb archive", debPath)
	}

	var memberName string
	var memberSize int64
	var found bool
	hdrBuf := make([]byte, 60)
	for {
		_, err := io.ReadFull(f, hdrBuf)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("read ar header in %s: %w", debPath, err)
		}
		if hdrBuf[58] != '`' || hdrBuf[59] != '\n' {
			_ = f.Close()
			return nil, fmt.Errorf("corrupt ar header trailer in %s", debPath)
		}
		name := strings.TrimSpace(string(hdrBuf[0:16]))
		name = strings.TrimSuffix(name, "/")
		sizeStr := strings.TrimSpace(string(hdrBuf[48:58]))
		size, err := strconv.ParseInt(sizeStr, 10, 64)
		if err != nil || size < 0 {
			_ = f.Close()
			return nil, fmt.Errorf("invalid ar member size %q in %s", sizeStr, debPath)
		}
		if strings.HasPrefix(name, "data.tar") {
			memberName = name
			memberSize = size
			found = true
			break
		}
		skip := size
		if skip%2 == 1 {
			skip++
		}
		if _, err := f.Seek(skip, io.SeekCurrent); err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("seek past ar member %s: %w", name, err)
		}
	}
	if !found {
		_ = f.Close()
		return nil, fmt.Errorf("no data.tar* member found in %s", debPath)
	}

	limited := io.LimitReader(f, memberSize)
	decompRC, err := openCompressedStream(ctx, memberName, limited, f)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("decompress %s in %s: %w", memberName, debPath, err)
	}
	return wrapNormalizedTarStream(decompRC), nil
}

// openRPMNormalizedTar parses an RPM v3/v4 package in pure Go, decompresses its
// CPIO payload, and converts SVR4 newc CPIO entries into a normalized PAX tar stream.
func openRPMNormalizedTar(ctx context.Context, rpmPath string) (io.ReadCloser, error) {
	f, err := os.Open(rpmPath)
	if err != nil {
		return nil, err
	}
	// RPM Lead: 96 bytes starting with magic 0xedabeedb.
	lead := make([]byte, 96)
	if _, err := io.ReadFull(f, lead); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("read rpm lead %s: %w", rpmPath, err)
	}
	if lead[0] != 0xed || lead[1] != 0xab || lead[2] != 0xee || lead[3] != 0xdb {
		_ = f.Close()
		return nil, fmt.Errorf("%s is not a valid RPM package", rpmPath)
	}
	// Signature header (padded to 8-byte boundary) followed by main header.
	if err := skipRPMHeader(f, true); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("skip rpm signature header in %s: %w", rpmPath, err)
	}
	if err := skipRPMHeader(f, false); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("skip rpm main header in %s: %w", rpmPath, err)
	}

	br := bufio.NewReader(f)
	peek, err := br.Peek(6)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("peek rpm payload magic in %s: %w", rpmPath, err)
	}
	extHint := detectCompressionHint(peek)
	cpioRC, err := openCompressedStream(ctx, extHint, br, f)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("decompress rpm payload %s: %w", rpmPath, err)
	}
	return cpioNewcToNormalizedTar(cpioRC), nil
}

func skipRPMHeader(r io.ReadSeeker, pad8 bool) error {
	var hdr [16]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return err
	}
	if hdr[0] != 0x8e || hdr[1] != 0xad || hdr[2] != 0xe8 || hdr[3] != 0x01 {
		return fmt.Errorf("invalid rpm header magic %x", hdr[:4])
	}
	nindex := int64(binary.BigEndian.Uint32(hdr[8:12]))
	hsize := int64(binary.BigEndian.Uint32(hdr[12:16]))
	skip := nindex*16 + hsize
	if pad8 && skip%8 != 0 {
		skip += 8 - (skip % 8)
	}
	_, err := r.Seek(skip, io.SeekCurrent)
	return err
}

func detectCompressionHint(magic []byte) string {
	switch {
	case len(magic) >= 2 && magic[0] == 0x1f && magic[1] == 0x8b:
		return ".gz"
	case len(magic) >= 6 && bytes.Equal(magic[:6], []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}):
		return ".xz"
	case len(magic) >= 4 && bytes.Equal(magic[:4], []byte{0x28, 0xb5, 0x2f, 0xfd}):
		return ".zst"
	case len(magic) >= 3 && bytes.Equal(magic[:3], []byte{'B', 'Z', 'h'}):
		return ".bz2"
	default:
		return ""
	}
}

func openCompressedStream(ctx context.Context, nameHint string, src io.Reader, closer io.Closer) (io.ReadCloser, error) {
	switch {
	case strings.HasSuffix(nameHint, ".gz"):
		gr, err := gzip.NewReader(src)
		if err != nil {
			return nil, err
		}
		return &multiCloserReader{Reader: gr, closers: []io.Closer{gr, closer}}, nil
	case strings.HasSuffix(nameHint, ".bz2"):
		return &multiCloserReader{Reader: bzip2.NewReader(src), closers: []io.Closer{closer}}, nil
	case strings.HasSuffix(nameHint, ".xz"):
		return startStreamingDecompressor(ctx, "xz", []string{"-dc"}, src, closer)
	case strings.HasSuffix(nameHint, ".zst"):
		return startStreamingDecompressor(ctx, "zstd", []string{"-dc", "--quiet"}, src, closer)
	default:
		return &multiCloserReader{Reader: src, closers: []io.Closer{closer}}, nil
	}
}

func startStreamingDecompressor(ctx context.Context, bin string, args []string, src io.Reader, srcCloser io.Closer) (io.ReadCloser, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = src
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", bin, err)
	}
	return &cmdPipeReader{
		Reader: stdout,
		cmd:    cmd,
		stderr: &stderr,
		closer: srcCloser,
	}, nil
}

type multiCloserReader struct {
	io.Reader
	closers []io.Closer
}

func (m *multiCloserReader) Close() error {
	var err error
	for _, c := range m.closers {
		if c != nil {
			err = errors.Join(err, c.Close())
		}
	}
	return err
}

type cmdPipeReader struct {
	io.Reader
	cmd    *exec.Cmd
	stderr *bytes.Buffer
	closer io.Closer
	eof    bool
	closed bool
}

func (c *cmdPipeReader) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	if errors.Is(err, io.EOF) {
		c.eof = true
	}
	return n, err
}

func (c *cmdPipeReader) Close() error {
	if c.closed {
		return nil
	}
	c.closed = true
	if !c.eof {
		// Caller stopped reading early (e.g. extracted vmlinux from a multi-GB .ddeb).
		// Terminate the decompressor immediately rather than draining gigabytes.
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		_ = c.cmd.Wait()
		if c.closer != nil {
			return c.closer.Close()
		}
		return nil
	}
	waitErr := c.cmd.Wait()
	var closeErr error
	if c.closer != nil {
		closeErr = c.closer.Close()
	}
	if waitErr != nil {
		return fmt.Errorf("%s failed: %w (%s)", c.cmd.Path, waitErr, strings.TrimSpace(c.stderr.String()))
	}
	return closeErr
}

// isSkippedDebugPayload returns true for bulky per-module debuginfo files inside
// distro .ddeb/-debuginfo packages (e.g. /usr/lib/debug/lib/modules/**/*.ko) that
// are not needed in a Kernel Bundle, while preserving vmlinux debug binaries.
func isSkippedDebugPayload(norm string, typeflag byte) bool {
	if !strings.HasPrefix(norm, "usr/lib/debug/") {
		return false
	}
	if typeflag == tar.TypeDir {
		return false
	}
	base := path.Base(norm)
	if base == "vmlinux" || strings.HasPrefix(base, "vmlinux-") {
		return false
	}
	return true
}

// wrapNormalizedTarStream rewrites tar member paths via normalizePackageTarPath
// (unifying lib/modules -> usr/lib/modules) in a streaming pipe.
func wrapNormalizedTarStream(src io.ReadCloser) io.ReadCloser {
	pr, pw := io.Pipe()
	go func() {
		defer src.Close()
		tr := tar.NewReader(src)
		tw := tar.NewWriter(pw)
		for {
			hdr, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			if hdr.Typeflag == tar.TypeXHeader || hdr.Typeflag == tar.TypeXGlobalHeader ||
				hdr.Typeflag == tar.TypeGNULongName || hdr.Typeflag == tar.TypeGNULongLink {
				continue
			}
			norm := normalizePackageTarPath(hdr.Name)
			if norm == "" || isSkippedDebugPayload(norm, hdr.Typeflag) {
				continue
			}
			outHdr := *hdr
			outHdr.Format = tar.FormatPAX
			outHdr.Name = norm
			if outHdr.Typeflag == tar.TypeDir && !strings.HasSuffix(outHdr.Name, "/") {
				outHdr.Name += "/"
			}
			if outHdr.Typeflag == tar.TypeLink {
				if normLink := normalizePackageTarPath(outHdr.Linkname); normLink != "" {
					outHdr.Linkname = normLink
				}
			}
			if err := tw.WriteHeader(&outHdr); err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			if outHdr.Typeflag == tar.TypeReg || outHdr.Typeflag == tar.TypeRegA {
				if _, err := io.Copy(tw, tr); err != nil {
					_ = pw.CloseWithError(err)
					return
				}
			}
		}
		if err := tw.Close(); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = pw.Close()
	}()
	return pr
}

// cpioNewcToNormalizedTar converts an SVR4 newc (070701 / 070702) CPIO stream
// from an RPM payload into a normalized PAX tar stream.
func cpioNewcToNormalizedTar(src io.ReadCloser) io.ReadCloser {
	pr, pw := io.Pipe()
	go func() {
		defer src.Close()
		br := bufio.NewReader(src)
		tw := tar.NewWriter(pw)
		hdrBuf := make([]byte, 110)

		for {
			if _, err := io.ReadFull(br, hdrBuf); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				_ = pw.CloseWithError(fmt.Errorf("read cpio header: %w", err))
				return
			}
			magic := string(hdrBuf[0:6])
			if magic != "070701" && magic != "070702" {
				_ = pw.CloseWithError(fmt.Errorf("unsupported cpio magic %q", magic))
				return
			}
			parseHex := func(start, end int) (uint64, error) {
				return strconv.ParseUint(string(hdrBuf[start:end]), 16, 64)
			}
			mode, err1 := parseHex(14, 22)
			uid, err2 := parseHex(22, 30)
			gid, err3 := parseHex(30, 38)
			filesize, err4 := parseHex(54, 62)
			namesize, err5 := parseHex(94, 102)
			if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
				_ = pw.CloseWithError(fmt.Errorf("parse cpio hex fields: %w", err))
				return
			}

			nameBuf := make([]byte, namesize)
			if _, err := io.ReadFull(br, nameBuf); err != nil {
				_ = pw.CloseWithError(fmt.Errorf("read cpio name: %w", err))
				return
			}
			name := strings.TrimRight(string(nameBuf), "\x00")
			// Pad header+name to 4-byte boundary.
			namePad := (4 - ((110 + namesize) % 4)) % 4
			if namePad > 0 {
				if _, err := io.CopyN(io.Discard, br, int64(namePad)); err != nil {
					_ = pw.CloseWithError(err)
					return
				}
			}

			if name == "TRAILER!!!" {
				break
			}

			dataPad := (4 - (filesize % 4)) % 4
			norm := normalizePackageTarPath(name)
			ftype := mode & 0o170000
			perm := int64(mode & 0o7777)

			switch {
			case norm == "" || (ftype != 0o040000 && isSkippedDebugPayload(norm, tar.TypeReg)):
				if _, err := io.CopyN(io.Discard, br, int64(filesize+dataPad)); err != nil {
					_ = pw.CloseWithError(err)
					return
				}
			case ftype == 0o040000: // directory
				if err := tw.WriteHeader(&tar.Header{
					Format:   tar.FormatPAX,
					Name:     norm + "/",
					Typeflag: tar.TypeDir,
					Mode:     perm,
					Uid:      int(uid),
					Gid:      int(gid),
				}); err != nil {
					_ = pw.CloseWithError(err)
					return
				}
				if _, err := io.CopyN(io.Discard, br, int64(filesize+dataPad)); err != nil {
					_ = pw.CloseWithError(err)
					return
				}
			case ftype == 0o120000: // symlink
				linkBytes := make([]byte, filesize)
				if _, err := io.ReadFull(br, linkBytes); err != nil {
					_ = pw.CloseWithError(err)
					return
				}
				if dataPad > 0 {
					if _, err := io.CopyN(io.Discard, br, int64(dataPad)); err != nil {
						_ = pw.CloseWithError(err)
						return
					}
				}
				if err := tw.WriteHeader(&tar.Header{
					Format:   tar.FormatPAX,
					Name:     norm,
					Typeflag: tar.TypeSymlink,
					Linkname: string(linkBytes),
					Mode:     0o777,
					Uid:      int(uid),
					Gid:      int(gid),
				}); err != nil {
					_ = pw.CloseWithError(err)
					return
				}
			case ftype == 0o100000: // regular file
				if err := tw.WriteHeader(&tar.Header{
					Format:   tar.FormatPAX,
					Name:     norm,
					Typeflag: tar.TypeReg,
					Mode:     perm,
					Uid:      int(uid),
					Gid:      int(gid),
					Size:     int64(filesize),
				}); err != nil {
					_ = pw.CloseWithError(err)
					return
				}
				if _, err := io.CopyN(tw, br, int64(filesize)); err != nil {
					_ = pw.CloseWithError(err)
					return
				}
				if dataPad > 0 {
					if _, err := io.CopyN(io.Discard, br, int64(dataPad)); err != nil {
						_ = pw.CloseWithError(err)
						return
					}
				}
			default:
				if _, err := io.CopyN(io.Discard, br, int64(filesize+dataPad)); err != nil {
					_ = pw.CloseWithError(err)
					return
				}
			}
		}

		if err := tw.Close(); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = pw.Close()
	}()
	return pr
}

// openDirAsTar streams a local host directory as a PAX tar prefixed by tarPrefix.
func openDirAsTar(srcDir, tarPrefix string) (io.ReadCloser, error) {
	pr, pw := io.Pipe()
	go func() {
		tw := tar.NewWriter(pw)
		err := filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(srcDir, p)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			tarName := tarPrefix
			if relSlash != "." {
				tarName = path.Join(tarPrefix, relSlash)
			}
			info, err := os.Lstat(p)
			if err != nil {
				return err
			}
			switch {
			case info.IsDir():
				return tw.WriteHeader(&tar.Header{
					Format:   tar.FormatPAX,
					Name:     tarName + "/",
					Typeflag: tar.TypeDir,
					Mode:     int64(info.Mode().Perm()),
				})
			case info.Mode()&os.ModeSymlink != 0:
				target, err := os.Readlink(p)
				if err != nil {
					return err
				}
				return tw.WriteHeader(&tar.Header{
					Format:   tar.FormatPAX,
					Name:     tarName,
					Typeflag: tar.TypeSymlink,
					Linkname: target,
					Mode:     0o777,
				})
			case info.Mode().IsRegular():
				if err := tw.WriteHeader(&tar.Header{
					Format:   tar.FormatPAX,
					Name:     tarName,
					Typeflag: tar.TypeReg,
					Mode:     int64(info.Mode().Perm()),
					Size:     info.Size(),
				}); err != nil {
					return err
				}
				f, err := os.Open(p)
				if err != nil {
					return err
				}
				_, copyErr := io.Copy(tw, f)
				closeErr := f.Close()
				return errors.Join(copyErr, closeErr)
			default:
				return nil
			}
		})
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if err := tw.Close(); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = pw.Close()
	}()
	return pr, nil
}
