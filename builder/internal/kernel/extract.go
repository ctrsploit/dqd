package kernel

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/ctrsploit/dqd/builder/internal/disk"
	"github.com/ctrsploit/dqd/builder/internal/fsstream"
	"github.com/ctrsploit/dqd/builder/spec"
)

// EarlyBootSeedModules are kernel modules required before switch_root to mount
// virtio-blk layers, overlayfs, ext4, erofs, squashfs, and virtio serial.
var EarlyBootSeedModules = []string{
	"virtio",
	"virtio_ring",
	"virtio_pci",
	"virtio_pci_modern_dev",
	"virtio_pci_legacy_dev",
	"virtio_mmio",
	"virtio_blk",
	"virtio_scsi",
	"virtio_console",
	"virtio_net",
	"scsi_mod",
	"sd_mod",
	"libata",
	"ata_piix",
	"libahci",
	"ahci",
	"ext4",
	"jbd2",
	"mbcache",
	"crc16",
	"crc32c",
	"crc32c_generic",
	"crc32c_intel",
	"libcrc32c",
	"erofs",
	"squashfs",
	"overlay",
	"lz4_decompress",
	"lz4hc_decompress",
	"zstd_decompress",
	"xxhash",
	"zlib_inflate",
}

// ExtractResult describes a Kernel Bundle built from an OCI rootfs tree.
type ExtractResult struct {
	Version    string
	BundleDir  string
	Meta       *spec.KernelMeta
	MetaSHA256 string
	StripPaths []string
}

var releaseRegex = regexp.MustCompile(`^([0-9]+)\.([0-9]+)(?:\.([0-9]+))?`)

// ParseKernelRelease extracts major.minor.patch from a kernel version string
// such as "6.8.0-79-generic", "5.14.0-570.el9.x86_64", or "6.12.13-0-virt".
func ParseKernelRelease(version string) (spec.KernelRelease, error) {
	m := releaseRegex.FindStringSubmatch(strings.TrimSpace(version))
	if m == nil {
		return spec.KernelRelease{}, fmt.Errorf("cannot parse kernel release from %q", version)
	}
	maj, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	pat := 0
	if m[3] != "" {
		pat, _ = strconv.Atoi(m[3])
	}
	return spec.KernelRelease{Major: maj, Minor: min, Patch: pat}, nil
}

// ExtractOptions configures standalone or tree-based Kernel Bundle extraction.
type ExtractOptions struct {
	PreferredFormat      spec.DiskFormat
	VersionOverride      string // optional explicit kernel version override
	VmlinuxPath          string // optional host path to vmlinux debug ELF
	ConfigPath           string // optional host path to kernel .config
	IncludeDebugFromTree bool   // auto-extract debug/vmlinux if present in VFS tree (e.g. dbgsym .ddeb)
}

// ExtractFromTree extracts a standalone Kernel Bundle (vmlinuz, boot-modules.cpio.gz,
// modules.img, kernel-meta.json) from a merged VFS tree without chroot or root.
func ExtractFromTree(
	ctx context.Context,
	tree *fsstream.Tree,
	layers []fsstream.LayerOpener,
	arch spec.Arch,
	outBundleDir string,
	tempDir string,
	preferredFmt spec.DiskFormat,
) (*ExtractResult, error) {
	return ExtractFromTreeWithOptions(ctx, tree, layers, arch, outBundleDir, tempDir, ExtractOptions{
		PreferredFormat: preferredFmt,
	})
}

// ExtractFromTreeWithOptions extracts a standalone Kernel Bundle from a merged
// VFS tree with optional debug asset (vmlinux/.config) packaging.
func ExtractFromTreeWithOptions(
	ctx context.Context,
	tree *fsstream.Tree,
	layers []fsstream.LayerOpener,
	arch spec.Arch,
	outBundleDir string,
	tempDir string,
	opts ExtractOptions,
) (*ExtractResult, error) {
	kver, modRoot, err := discoverKernelModules(tree)
	if err != nil {
		return nil, err
	}
	if opts.VersionOverride != "" {
		kver = opts.VersionOverride
	}
	imgRelPath, err := discoverKernelImage(tree, kver, modRoot)
	if err != nil {
		return nil, err
	}
	rel, err := ParseKernelRelease(kver)
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(outBundleDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir kernel bundle dir: %w", err)
	}

	// Read kernel image, optional config, modules.dep, and modules.builtin in one pass.
	cfgRelPath := discoverKernelConfig(tree, kver, modRoot)
	depRelPath := modRoot + "/modules.dep"
	builtinRelPath := modRoot + "/modules.builtin"

	metaFiles, err := tree.ReadFiles(layers, func(p string, _ *fsstream.Node) bool {
		return p == imgRelPath || p == cfgRelPath || p == depRelPath || p == builtinRelPath
	})
	if err != nil {
		return nil, fmt.Errorf("read kernel metadata files: %w", err)
	}

	cfgData := metaFiles[cfgRelPath]
	if opts.ConfigPath != "" {
		b, err := os.ReadFile(opts.ConfigPath)
		if err != nil {
			return nil, fmt.Errorf("read config %s: %w", opts.ConfigPath, err)
		}
		cfgData = b
	}

	imgBytes, ok := metaFiles[imgRelPath]
	if !ok || len(imgBytes) == 0 {
		return nil, fmt.Errorf("kernel image %q is empty or missing", imgRelPath)
	}
	imgArtifactName := "vmlinuz"
	if arch == spec.ArchARM64 {
		imgArtifactName = "Image"
		imgBytes, err = normalizeARM64KernelImage(ctx, imgBytes)
		if err != nil {
			return nil, fmt.Errorf("normalize arm64 kernel image %q: %w", imgRelPath, err)
		}
	}
	imgOutPath := filepath.Join(outBundleDir, imgArtifactName)
	if err := os.WriteFile(imgOutPath, imgBytes, 0o644); err != nil {
		return nil, fmt.Errorf("write kernel image: %w", err)
	}
	_, imgSHA, err := disk.FileDigest(imgOutPath)
	if err != nil {
		return nil, err
	}

	depData := metaFiles[depRelPath]
	builtinData := metaFiles[builtinRelPath]
	if len(depData) == 0 {
		// Unprivileged userspace depmod fallback when OCI image or offline packages omitted modules.dep.
		generated, genErr := generateModulesDep(ctx, tree, layers, modRoot, kver, tempDir)
		if genErr != nil {
			return nil, fmt.Errorf("modules.dep missing and depmod failed: %w", genErr)
		}
		depData = generated["modules.dep"]
		for relName, content := range generated {
			_ = tree.PutFileUntracked("/"+modRoot+"/"+relName, content, 0o644)
		}
	}

	deps := parseModulesDep(depData)
	builtins := parseModulesBuiltin(builtinData)
	caps := inferCapabilities(rel, cfgData, deps, builtins)

	// Select modules.img format compatible with both kernel capabilities and host tools.
	modFmt, err := selectBlockFormat(caps.FS, opts.PreferredFormat)
	if err != nil {
		return nil, fmt.Errorf("select modules.img format: %w", err)
	}

	// Compute topological early-boot module closure and build boot-modules.cpio.gz.
	bootModRels := ComputeBootModuleClosure(deps, builtins, EarlyBootSeedModules)
	bootModSet := make(map[string]struct{}, len(bootModRels))
	for _, r := range bootModRels {
		bootModSet[modRoot+"/"+r] = struct{}{}
	}
	bootModFiles, err := tree.ReadFiles(layers, func(p string, _ *fsstream.Node) bool {
		_, wanted := bootModSet[p]
		return wanted
	})
	if err != nil {
		return nil, fmt.Errorf("read early-boot kernel modules: %w", err)
	}

	bootCPIOPath := filepath.Join(outBundleDir, "boot-modules.cpio.gz")
	if err := buildBootModulesCPIO(ctx, bootCPIOPath, modRoot, bootModRels, bootModFiles); err != nil {
		return nil, err
	}
	_, bootCPIOSHA, err := disk.FileDigest(bootCPIOPath)
	if err != nil {
		return nil, err
	}

	// Build modules.img directly from the merged VFS subtree.
	modsImgPath := filepath.Join(outBundleDir, "modules.img")
	diskOpts := disk.Options{
		EROFSProfile:        caps.FS.EROFSProfile,
		SquashFSComp:        PickSquashFSComp(caps.FS.SquashFSComp),
		UUIDSeed:            "dqd-modules:" + kver,
		Ext4DisableFeatures: caps.FS.Ext4DisableFeatures,
		Ext4Label:           "dqd-mods",
	}
	if modFmt == spec.FormatExt4 {
		modBytes, modNodes := tree.EstimateStats()
		sizeMB := (modBytes*15/10)/(1024*1024) + 64
		if sizeMB < 128 {
			sizeMB = 128
		}
		diskOpts.Ext4SizeMB = sizeMB
		diskOpts.Ext4Inodes = maxInt64(modNodes*2+4096, 16384)
	}
	modsRes, err := disk.BuildFromTarStream(ctx, modFmt, diskOpts, modsImgPath, func(w io.Writer) error {
		return tree.WriteSubtreeTarWithOptions(layers, tempDir, modRoot, fsstream.WriteTarOptions{
			EmitRootEntry: modFmt != spec.FormatSquashFS,
		}, w)
	})
	if err != nil {
		return nil, fmt.Errorf("build modules.img: %w", err)
	}

	// Optional debug assets (vmlinux + .config), streamed directly to disk so
	// large DWARF vmlinux binaries never bloat memory.
	var dbgMeta *spec.KernelDebug
	if opts.VmlinuxPath != "" {
		vmlinuxSHA, err := copyFileToDebug(opts.VmlinuxPath, filepath.Join(outBundleDir, "debug", "vmlinux"))
		if err != nil {
			return nil, fmt.Errorf("install debug vmlinux: %w", err)
		}
		dbgMeta = &spec.KernelDebug{
			Vmlinux:       "debug/vmlinux",
			VmlinuxSHA256: vmlinuxSHA,
		}
	} else if opts.IncludeDebugFromTree {
		if vmlinuxRel := discoverDebugVmlinux(tree, kver); vmlinuxRel != "" {
			vmlinuxSHA, err := streamTreeFileToDisk(tree, layers, vmlinuxRel, filepath.Join(outBundleDir, "debug", "vmlinux"))
			if err != nil {
				return nil, fmt.Errorf("extract debug vmlinux %s: %w", vmlinuxRel, err)
			}
			dbgMeta = &spec.KernelDebug{
				Vmlinux:       "debug/vmlinux",
				VmlinuxSHA256: vmlinuxSHA,
			}
		}
	}
	if len(cfgData) > 0 && (dbgMeta != nil || opts.ConfigPath != "" || opts.IncludeDebugFromTree) {
		cfgOut := filepath.Join(outBundleDir, "debug", "config")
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
		SchemaVersion: spec.CurrentSchemaVersion,
		Arch:          arch,
		Version:       kver,
		KernelRelease: rel,
		Artifacts: spec.KernelArtifacts{
			Image:             imgArtifactName,
			ImageSHA256:       imgSHA,
			BootModules:       "boot-modules.cpio.gz",
			BootModulesSHA256: bootCPIOSHA,
			ModulesImg:        "modules.img",
			ModulesImgSHA256:  modsRes.SHA256,
			ModulesFormat:     modFmt,
		},
		Capabilities:    caps,
		CmdlineDefaults: []string{"net.ifnames=0"},
		Debug:           dbgMeta,
	}

	metaBytes, err := spec.MarshalKernelMeta(km)
	if err != nil {
		return nil, fmt.Errorf("marshal kernel-meta.json: %w", err)
	}
	metaPath := filepath.Join(outBundleDir, "kernel-meta.json")
	if err := os.WriteFile(metaPath, metaBytes, 0o644); err != nil {
		return nil, fmt.Errorf("write kernel-meta.json: %w", err)
	}
	_, metaSHA, err := disk.FileDigest(metaPath)
	if err != nil {
		return nil, err
	}

	stripPaths := []string{"/boot", "/" + modRoot}
	return &ExtractResult{
		Version:    kver,
		BundleDir:  outBundleDir,
		Meta:       km,
		MetaSHA256: metaSHA,
		StripPaths: stripPaths,
	}, nil
}

// SelectRootfsFormat picks the best rootfs read-only format supported by both
// kernel capabilities and available userspace build tools.
func SelectRootfsFormat(fs spec.FSCapabilities, preferred spec.DiskFormat) (spec.DiskFormat, error) {
	return selectBlockFormat(fs, preferred)
}

func selectBlockFormat(fs spec.FSCapabilities, preferred spec.DiskFormat) (spec.DiskFormat, error) {
	if preferred != "" {
		switch preferred {
		case spec.FormatEROFS:
			if !fs.EROFS {
				return "", errors.New("preferred format erofs is not supported by kernel")
			}
			if !disk.HasTool(spec.FormatEROFS) {
				return "", errors.New("preferred format erofs requested but mkfs.erofs not found in PATH")
			}
			return spec.FormatEROFS, nil
		case spec.FormatSquashFS:
			if !fs.SquashFS {
				return "", errors.New("preferred format squashfs is not supported by kernel")
			}
			if !disk.HasTool(spec.FormatSquashFS) {
				return "", errors.New("preferred format squashfs requested but sqfstar not found in PATH")
			}
			return spec.FormatSquashFS, nil
		default:
			return "", fmt.Errorf("unsupported preferred format %q", preferred)
		}
	}

	if fs.EROFS && fs.EROFSProfile != spec.EROFSProfile54Uncompressed && disk.HasTool(spec.FormatEROFS) {
		return spec.FormatEROFS, nil
	}
	if fs.SquashFS && disk.HasTool(spec.FormatSquashFS) {
		return spec.FormatSquashFS, nil
	}
	if fs.EROFS && disk.HasTool(spec.FormatEROFS) {
		return spec.FormatEROFS, nil
	}
	if fs.Ext4 && disk.HasTool(spec.FormatExt4) {
		return spec.FormatExt4, nil
	}
	return "", errors.New("no compatible userspace block image builder available (need mkfs.erofs, sqfstar, or mke2fs+dqd-tar2ext4 matching kernel capabilities)")
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// PickSquashFSComp selects the preferred SquashFS compressor from the kernel's
// advertised list, keeping modules.img and rootfs layers consistent.
func PickSquashFSComp(comps []string) string {
	for _, pref := range []string{"lz4", "gzip", "xz", "zstd"} {
		for _, c := range comps {
			if c == pref {
				return c
			}
		}
	}
	if len(comps) > 0 {
		return comps[0]
	}
	return "gzip"
}

func discoverKernelModules(tree *fsstream.Tree) (kver, modRoot string, err error) {
	// Search both usr/lib/modules/<kver> (merged-usr Debian/Ubuntu/EL) and lib/modules/<kver> (Alpine).
	candidates := make(map[string]string) // kver -> modRoot
	for _, base := range []string{"usr/lib/modules/", "lib/modules/"} {
		for p, n := range tree.Nodes {
			if !strings.HasPrefix(p, base) {
				continue
			}
			rest := strings.TrimPrefix(p, base)
			ver, _, hasSlash := strings.Cut(rest, "/")
			if ver == "" {
				continue
			}
			if !hasSlash && n.Typeflag != tar.TypeDir {
				continue
			}
			// Require actual kernel module artifacts (modules.dep, modules.builtin, or .ko*).
			if hasSlash && (strings.HasPrefix(rest, ver+"/modules.") || strings.Contains(rest, ".ko")) {
				if _, exists := candidates[ver]; !exists {
					candidates[ver] = base + ver
				}
			}
		}
	}
	if len(candidates) == 0 {
		return "", "", errors.New("no kernel modules directory found under /usr/lib/modules or /lib/modules")
	}
	versions := make([]string, 0, len(candidates))
	for v := range candidates {
		versions = append(versions, v)
	}
	sort.Slice(versions, func(i, j int) bool {
		return compareKernelVersions(versions[i], versions[j]) < 0
	})
	// Pick highest kernel version deterministically (numeric-aware).
	chosen := versions[len(versions)-1]
	return chosen, candidates[chosen], nil
}

func compareKernelVersions(a, b string) int {
	ra, ea := ParseKernelRelease(a)
	rb, eb := ParseKernelRelease(b)
	if ea == nil && eb == nil {
		if ra.Major != rb.Major {
			return ra.Major - rb.Major
		}
		if ra.Minor != rb.Minor {
			return ra.Minor - rb.Minor
		}
		if ra.Patch != rb.Patch {
			return ra.Patch - rb.Patch
		}
	}
	// Natural numeric comparison for distro suffixes (e.g. -9-generic < -155-generic).
	return compareNatural(a, b)
}

func compareNatural(a, b string) int {
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		da := a[i] >= '0' && a[i] <= '9'
		db := b[j] >= '0' && b[j] <= '9'
		if da && db {
			iEnd := i
			for iEnd < len(a) && a[iEnd] >= '0' && a[iEnd] <= '9' {
				iEnd++
			}
			jEnd := j
			for jEnd < len(b) && b[jEnd] >= '0' && b[jEnd] <= '9' {
				jEnd++
			}
			va, _ := strconv.Atoi(a[i:iEnd])
			vb, _ := strconv.Atoi(b[j:jEnd])
			if va != vb {
				return va - vb
			}
			i, j = iEnd, jEnd
			continue
		}
		if a[i] != b[j] {
			return int(a[i]) - int(b[j])
		}
		i++
		j++
	}
	return len(a) - len(b)
}

func discoverKernelImage(tree *fsstream.Tree, kver, modRoot string) (string, error) {
	directCandidates := []string{
		"boot/vmlinuz-" + kver,
		modRoot + "/vmlinuz", // CentOS Stream 9 / Fedora kernel-core
		"boot/Image-" + kver,
		"boot/Image-" + kver + ".gz",
		"boot/vmlinux-" + kver,
		"boot/vmlinuz-virt", // Alpine linux-virt
		"boot/vmlinuz-lts",  // Alpine linux-lts
		"boot/vmlinuz",
		"boot/Image",
		"boot/Image.gz",
	}
	for _, c := range directCandidates {
		resolved := tree.ResolveSymlink(c)
		if n, ok := tree.Nodes[resolved]; ok && n.Group != nil && n.Group.Payload != nil && n.Group.Payload.Size > 0 {
			return resolved, nil
		}
	}
	// Fallback: any boot/vmlinuz* or boot/Image* regular file.
	var fallback []string
	for p, n := range tree.Nodes {
		if (strings.HasPrefix(p, "boot/vmlinuz") || strings.HasPrefix(p, "boot/Image")) && n.Group != nil && n.Group.Payload != nil && n.Group.Payload.Size > 0 {
			fallback = append(fallback, p)
		}
	}
	if len(fallback) > 0 {
		sort.Strings(fallback)
		return fallback[len(fallback)-1], nil
	}
	return "", fmt.Errorf("no kernel image found for %s under /boot or /%s", kver, modRoot)
}

func discoverKernelConfig(tree *fsstream.Tree, kver, modRoot string) string {
	for _, c := range []string{
		"boot/config-" + kver,
		modRoot + "/config",
		"boot/config-virt",
		"boot/config-lts",
	} {
		resolved := tree.ResolveSymlink(c)
		if n, ok := tree.Nodes[resolved]; ok && n.Group != nil {
			return resolved
		}
	}
	return ""
}

func normalizeModName(name string) string {
	name = path.Base(name)
	for _, suf := range []string{".ko.zst", ".ko.xz", ".ko.gz", ".ko"} {
		if strings.HasSuffix(name, suf) {
			name = strings.TrimSuffix(name, suf)
			break
		}
	}
	return strings.ReplaceAll(name, "-", "_")
}

func parseModulesDep(data []byte) map[string][]string {
	deps := make(map[string][]string)
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		target, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		target = strings.TrimSpace(target)
		deps[target] = strings.Fields(rest)
	}
	return deps
}

func parseModulesBuiltin(data []byte) map[string]bool {
	builtins := make(map[string]bool)
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		builtins[normalizeModName(line)] = true
	}
	return builtins
}

// ComputeBootModuleClosure resolves the topological dependency closure of seed
// module names from modules.dep, returning relative paths inside /lib/modules/<kver>
// ordered dependencies-first.
func ComputeBootModuleClosure(deps map[string][]string, builtins map[string]bool, seeds []string) []string {
	byName := make(map[string]string, len(deps))
	keys := make([]string, 0, len(deps))
	for k := range deps {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, relPath := range keys {
		norm := normalizeModName(relPath)
		if _, exists := byName[norm]; !exists {
			byName[norm] = relPath
		}
	}

	visited := make(map[string]bool)
	var order []string
	var visit func(relPath string)
	visit = func(relPath string) {
		if visited[relPath] {
			return
		}
		visited[relPath] = true
		for _, dep := range deps[relPath] {
			if builtins[normalizeModName(dep)] {
				continue
			}
			visit(dep)
		}
		order = append(order, relPath)
	}

	for _, seed := range seeds {
		norm := normalizeModName(seed)
		if builtins[norm] {
			continue
		}
		if relPath, ok := byName[norm]; ok {
			visit(relPath)
		}
	}
	return order
}

func inferCapabilities(rel spec.KernelRelease, cfgData []byte, deps map[string][]string, builtins map[string]bool) spec.KernelCapabilities {
	cfg := parseKernelConfig(cfgData)
	hasModMetadata := len(deps) > 0 || len(builtins) > 0
	hasMod := func(name string) bool {
		norm := normalizeModName(name)
		if builtins[norm] {
			return true
		}
		for relPath := range deps {
			if normalizeModName(relPath) == norm {
				return true
			}
		}
		return false
	}
	cfgEnabled := func(key string) bool {
		v := cfg[key]
		return v == "y" || v == "m"
	}
	// featureEnabled accepts built-in (=y) unconditionally and modular (=m)
	// only when the corresponding .ko is present in modules.dep or
	// modules.builtin. This prevents split-module kernels (such as Ubuntu's
	// linux-image-virtual where CONFIG_EROFS_FS=m is enabled in the shared
	// config but erofs.ko lives in uninstalled linux-modules-extra) from
	// falsely advertising unavailable filesystems. When neither modules.dep
	// nor modules.builtin is provided, =m still falls back to config-only.
	featureEnabled := func(cfgKey, modName string) bool {
		if hasMod(modName) {
			return true
		}
		switch cfg[cfgKey] {
		case "y":
			return true
		case "m":
			return !hasModMetadata
		default:
			return false
		}
	}

	erofs := featureEnabled("CONFIG_EROFS_FS", "erofs")
	squashfs := featureEnabled("CONFIG_SQUASHFS", "squashfs")
	// Mainline overlayfs with workdir= support was merged in Linux 3.18; older
	// kernels (e.g. 3.2/3.13) lack compatible overlayfs and auto-select single_ext4.
	overlayfs := rel.AtLeast(3, 18, 0) && featureEnabled("CONFIG_OVERLAY_FS", "overlay")
	ext4 := featureEnabled("CONFIG_EXT4_FS", "ext4")

	// Fallback heuristic when kernel config and modules.builtin are both unavailable.
	if !erofs && !squashfs && !ext4 {
		ext4 = true
		if rel.AtLeast(3, 18, 0) {
			overlayfs = true
		}
	}

	erofsProfile := ""
	if erofs {
		if len(cfg) > 0 && !cfgEnabled("CONFIG_EROFS_FS_ZIP") {
			erofsProfile = spec.EROFSProfile54Uncompressed
		} else {
			erofsProfile = spec.EROFSProfile54LZ4HC
		}
	}

	var squashComps []string
	if squashfs {
		if len(cfg) > 0 {
			for _, pair := range []struct{ key, name string }{
				{"CONFIG_SQUASHFS_LZ4", "lz4"},
				{"CONFIG_SQUASHFS_ZLIB", "gzip"},
				{"CONFIG_SQUASHFS_LZO", "lzo"},
				{"CONFIG_SQUASHFS_XZ", "xz"},
				{"CONFIG_SQUASHFS_ZSTD", "zstd"},
			} {
				if cfgEnabled(pair.key) {
					squashComps = append(squashComps, pair.name)
				}
			}
		}
		if len(squashComps) == 0 {
			// Safe baseline present in modern distro kernels.
			squashComps = []string{"gzip"}
			if rel.AtLeast(4, 15, 0) {
				squashComps = append(squashComps, "lz4")
			}
		}
	}

	var ext4Disable []string
	switch {
	case !rel.AtLeast(3, 18, 0):
		// Linux < 3.18 lacks metadata_csum, metadata_csum_seed, orphan_file, and
		// older 3.x e2fs compatibility is safest without 64bit (keep has_journal).
		ext4Disable = []string{"metadata_csum", "metadata_csum_seed", "orphan_file", "64bit"}
	case !rel.AtLeast(4, 4, 0):
		// Linux 3.18..4.3 lacks metadata_csum_seed (4.4+) and orphan_file (5.16+).
		ext4Disable = []string{"metadata_csum_seed", "orphan_file"}
	case !rel.AtLeast(5, 16, 0):
		// Linux 4.4..5.15 lacks ext4 orphan_file enabled by modern e2fsprogs 1.47+.
		ext4Disable = []string{"orphan_file"}
	}

	virtioSerial := featureEnabled("CONFIG_VIRTIO_CONSOLE", "virtio_console")
	virtioVsock := featureEnabled("CONFIG_VIRTIO_VSOCKETS", "vmw_vsock_virtio_transport")

	return spec.KernelCapabilities{
		FS: spec.FSCapabilities{
			EROFS:               erofs,
			EROFSProfile:        erofsProfile,
			SquashFS:            squashfs,
			SquashFSComp:        squashComps,
			OverlayFS:           overlayfs,
			Ext4:                ext4,
			Ext4DisableFeatures: ext4Disable,
		},
		Virtio: spec.VirtioCapabilities{
			Blk:    true,
			Serial: virtioSerial,
			Vsock:  virtioVsock,
		},
	}
}

func parseKernelConfig(data []byte) map[string]string {
	cfg := make(map[string]string)
	if len(data) == 0 {
		return cfg
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok {
			cfg[k] = v
		}
	}
	return cfg
}

func buildBootModulesCPIO(ctx context.Context, outPath, modRoot string, bootModRels []string, modFiles map[string][]byte) error {
	entries := []CPIOEntry{
		{Name: "dqd-boot", Mode: cpioModeDir | 0o755},
		{Name: "dqd-boot/modules", Mode: cpioModeDir | 0o755},
	}

	var orderLines []string
	for _, relPath := range bootModRels {
		raw, ok := modFiles[modRoot+"/"+relPath]
		if !ok {
			return fmt.Errorf("missing boot module payload for %s", relPath)
		}
		elfBytes, err := decompressKernelModule(ctx, relPath, raw)
		if err != nil {
			return fmt.Errorf("decompress %s: %w", relPath, err)
		}
		koName := normalizeModName(relPath) + ".ko"
		cpioPath := "dqd-boot/modules/" + koName
		entries = append(entries, CPIOEntry{
			Name: cpioPath,
			Mode: cpioModeReg | 0o644,
			Body: elfBytes,
		})
		orderLines = append(orderLines, "/"+cpioPath)
	}

	orderContent := strings.Join(orderLines, "\n")
	if len(orderLines) > 0 {
		orderContent += "\n"
	}
	entries = append(entries, CPIOEntry{
		Name: "dqd-boot/modules.order",
		Mode: cpioModeReg | 0o644,
		Body: []byte(orderContent),
	})

	f, err := os.Create(outPath)
	if err != nil {
		return fmt.Errorf("create %s: %w", outPath, err)
	}
	err = WriteNewcCPIOGzip(f, entries)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(outPath)
		return errors.Join(err, closeErr)
	}
	return nil
}

func decompressKernelModule(ctx context.Context, relPath string, data []byte) ([]byte, error) {
	switch {
	case strings.HasSuffix(relPath, ".ko"):
		return data, nil
	case strings.HasSuffix(relPath, ".ko.gz"):
		gr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		defer gr.Close()
		return io.ReadAll(gr)
	case strings.HasSuffix(relPath, ".ko.zst"):
		return runDecompressor(ctx, "zstd", []string{"-dc", "--quiet"}, data)
	case strings.HasSuffix(relPath, ".ko.xz"):
		return runDecompressor(ctx, "xz", []string{"-dc"}, data)
	default:
		return nil, fmt.Errorf("unsupported kernel module compression for %q", relPath)
	}
}

func runDecompressor(ctx context.Context, bin string, args []string, input []byte) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = bytes.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s failed: %w (%s)", bin, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func generateModulesDep(ctx context.Context, tree *fsstream.Tree, layers []fsstream.LayerOpener, modRoot, kver, tempDir string) (map[string][]byte, error) {
	stage, err := os.MkdirTemp(tempDir, "dqd-depmod-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stage)

	targetModDir := filepath.Join(stage, "lib", "modules", kver)
	if err := os.MkdirAll(targetModDir, 0o755); err != nil {
		return nil, err
	}

	files, err := tree.ReadFiles(layers, func(p string, _ *fsstream.Node) bool {
		return strings.HasPrefix(p, modRoot+"/")
	})
	if err != nil {
		return nil, err
	}
	for p, body := range files {
		rel := strings.TrimPrefix(p, modRoot+"/")
		dst := filepath.Join(targetModDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(dst, body, 0o644); err != nil {
			return nil, err
		}
	}

	cmd := exec.CommandContext(ctx, "depmod", "-b", stage, kver)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("depmod -b %s %s: %w (%s)", stage, kver, err, strings.TrimSpace(string(out)))
	}

	generated := make(map[string][]byte)
	for _, name := range []string{
		"modules.dep", "modules.dep.bin",
		"modules.alias", "modules.alias.bin",
		"modules.symbols", "modules.symbols.bin",
		"modules.builtin.bin", "modules.builtin.alias.bin",
		"modules.softdep", "modules.devname",
	} {
		data, err := os.ReadFile(filepath.Join(targetModDir, name))
		if err == nil {
			generated[name] = data
		}
	}
	if len(generated["modules.dep"]) == 0 {
		return nil, errors.New("depmod produced empty modules.dep")
	}
	return generated, nil
}
