//go:build linux

package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/ctrsploit/dqd/builder/spec"
)

type diskSpec struct {
	serial string
	fstype string
}

type dataMountSpec struct {
	id         string
	mode       spec.DataMountMode
	serial     string
	mountpoint string
}

type bootConfig struct {
	mode        spec.StorageMode
	layers      []diskSpec
	rw          diskSpec
	mods        *diskSpec
	data        []dataMountSpec
	init        string
	rootSELinux string
}

func main() {
	if err := run(); err != nil {
		logf("FATAL: %v", err)
		// Sleep briefly so QEMU serial console flushes diagnostics before kernel panic.
		time.Sleep(2 * time.Second)
		os.Exit(1)
	}
}

func logf(format string, args ...any) {
	msg := fmt.Sprintf("[dqd-init] "+format+"\n", args...)
	_, _ = os.Stderr.WriteString(msg)
}

func run() error {
	// 1. Mount core virtual filesystems.
	mustMount("proc", "/proc", "proc", 0, "")
	mustMount("sysfs", "/sys", "sysfs", 0, "")
	if err := mountOrIgnore("devtmpfs", "/dev", "devtmpfs", 0, ""); err != nil {
		mustMount("tmpfs", "/dev", "tmpfs", 0, "mode=0755")
	}
	mustMount("tmpfs", "/run", "tmpfs", 0, "mode=0755")

	cfg, err := parseProcCmdline()
	if err != nil {
		return fmt.Errorf("parse /proc/cmdline: %w", err)
	}

	// 2. Load early-boot kernel modules from concatenated boot-modules.cpio.
	loadBootModules("/dqd-boot/modules.order")

	// 3. Discover required virtio-blk devices strictly by serial=dqd-*.
	required := requiredSerials(cfg)
	devMap, err := waitForDiskSerials(required, 15*time.Second)
	if err != nil {
		return err
	}

	// 4 & 5. Mount writable disk (dqd-root-rw) and assemble /newroot.
	rwDev := devMap[cfg.rw.serial]
	if err := os.MkdirAll("/newroot", 0o755); err != nil {
		return err
	}
	var layerMountPoints []string
	switch cfg.mode {
	case spec.StorageModeLayeredOverlay:
		if err := os.MkdirAll("/run/dqd/rw", 0o755); err != nil {
			return err
		}
		if err := syscall.Mount(rwDev, "/run/dqd/rw", cfg.rw.fstype, 0, ""); err != nil {
			return fmt.Errorf("mount %s (%s) on /run/dqd/rw: %w", rwDev, cfg.rw.serial, err)
		}
		for i, l := range cfg.layers {
			dev := devMap[l.serial]
			mp := fmt.Sprintf("/run/dqd/layers/%02d", i)
			if err := os.MkdirAll(mp, 0o755); err != nil {
				return err
			}
			if err := syscall.Mount(dev, mp, l.fstype, syscall.MS_RDONLY, ""); err != nil {
				return fmt.Errorf("mount layer %s (%s, %s) on %s: %w", l.serial, dev, l.fstype, mp, err)
			}
			layerMountPoints = append(layerMountPoints, mp)
		}
		if err := os.MkdirAll("/run/dqd/rw/upper", 0o755); err != nil {
			return err
		}
		if err := os.MkdirAll("/run/dqd/rw/work", 0o755); err != nil {
			return err
		}
		// overlayfs lowerdir is top-to-bottom, whereas cfg.layers is bottom-to-top.
		rev := make([]string, len(layerMountPoints))
		for i := range layerMountPoints {
			rev[i] = layerMountPoints[len(layerMountPoints)-1-i]
		}
		// Ensure root upperdir carries root's security.selinux before mounting overlay.
		if !copySELinuxXattr(rev[0], "/run/dqd/rw/upper") && !copySELinuxXattr(layerMountPoints[0], "/run/dqd/rw/upper") && cfg.rootSELinux != "" {
			setSELinuxXattr("/run/dqd/rw/upper", cfg.rootSELinux)
		}

		opts := fmt.Sprintf("lowerdir=%s,upperdir=/run/dqd/rw/upper,workdir=/run/dqd/rw/work", strings.Join(rev, ":"))
		if err := syscall.Mount("overlay", "/newroot", "overlay", 0, opts); err != nil {
			return fmt.Errorf("mount overlay /newroot (%s): %w", opts, err)
		}

	case spec.StorageModeSingleExt4:
		// Mount writable single_ext4 root directly onto /newroot (never via /run)
		// so moving /run -> /newroot/run cannot create a mountpoint cycle.
		if err := syscall.Mount(rwDev, "/newroot", cfg.rw.fstype, 0, ""); err != nil {
			return fmt.Errorf("mount single_ext4 %s (%s) on /newroot: %w", rwDev, cfg.rw.serial, err)
		}

	default:
		return fmt.Errorf("unsupported dqd.mode %q", cfg.mode)
	}

	// 6. Mount modules.img and overlay-merge into /newroot/lib/modules/<kver>.
	if cfg.mods != nil {
		if err := mountKernelModules(cfg, devMap[cfg.mods.serial], layerMountPoints); err != nil {
			return err
		}
	}

	// 7. Mount non-overlay ext4 runtime data mounts (empty and seeded).
	for _, dm := range cfg.data {
		dst := resolveInsideRoot("/newroot", dm.mountpoint)
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return fmt.Errorf("mkdir data mountpoint %s: %w", dst, err)
		}
		switch dm.mode {
		case spec.DataMountEmpty:
			// In single_ext4 mode, /newroot is already a real writable ext4
			// filesystem so empty runtime directories need no extra bind-mount.
			if cfg.mode == spec.StorageModeSingleExt4 {
				continue
			}
			src := filepath.Join("/run/dqd/rw/data", dm.id)
			if err := os.MkdirAll(src, 0o755); err != nil {
				return fmt.Errorf("mkdir rw data dir %s: %w", src, err)
			}
			copySELinuxXattr(dst, src)
			if err := syscall.Mount(src, dst, "", syscall.MS_BIND, ""); err != nil {
				return fmt.Errorf("bind-mount empty data %s -> %s: %w", src, dst, err)
			}
		case spec.DataMountSeeded:
			dev := devMap[dm.serial]
			if err := syscall.Mount(dev, dst, "ext4", 0, ""); err != nil {
				return fmt.Errorf("mount seeded data %s (%s) -> %s: %w", dm.serial, dev, dst, err)
			}
		}
	}

	// 8. Move virtual mounts into /newroot (preserving /run/dqd across systemd/openrc).
	for _, m := range []string{"/run", "/dev", "/proc", "/sys"} {
		target := filepath.Join("/newroot", m)
		if err := os.MkdirAll(target, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", target, err)
		}
		if err := syscall.Mount(m, target, "", syscall.MS_MOVE, ""); err != nil {
			return fmt.Errorf("move mount %s -> %s: %w", m, target, err)
		}
	}

	// 8.5. Restore security.selinux xattrs onto any overlayfs upperdir directories
	// copied up by dqd-init before SELinux policy load (Linux ovl_copy_up drops
	// security.selinux before SELinux initializes, which would leave /usr etc.
	// as unlabeled_t in Enforcing mode).
	if cfg.mode == spec.StorageModeLayeredOverlay {
		movedLayers := make([]string, len(layerMountPoints))
		for i, mp := range layerMountPoints {
			movedLayers[i] = filepath.Join("/newroot", mp)
		}
		restoreUpperSELinuxXattrs(movedLayers, "/newroot/run/dqd/rw/upper", cfg.rootSELinux)
	}

	// 9. switch_root into /newroot and exec guest init.
	return switchRoot("/newroot", cfg.init)
}

func mountKernelModules(cfg *bootConfig, modsDev string, layerMountPoints []string) error {
	kver, err := kernelRelease()
	if err != nil {
		return err
	}
	if err := os.MkdirAll("/run/dqd/modules-ro", 0o755); err != nil {
		return err
	}
	if err := syscall.Mount(modsDev, "/run/dqd/modules-ro", cfg.mods.fstype, syscall.MS_RDONLY, ""); err != nil {
		return fmt.Errorf("mount modules.img (%s, %s): %w", modsDev, cfg.mods.fstype, err)
	}

	targetModDir := resolveInsideRoot("/newroot", filepath.Join("/lib/modules", kver))
	if err := os.MkdirAll(targetModDir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", targetModDir, err)
	}

	if cfg.mode == spec.StorageModeLayeredOverlay {
		// Reference raw RO layer mountpoints directly (never /newroot/...) to avoid
		// nested overlayfs lowerdir restrictions, checking both /usr/lib/modules and
		// /lib/modules so merged-usr delta layers without a /lib symlink are found.
		lowers := collectLayerModuleDirs(layerMountPoints, kver)
		lowers = append(lowers, "/run/dqd/modules-ro")

		upper := filepath.Join("/run/dqd/rw/modules-upper", kver)
		work := filepath.Join("/run/dqd/rw/modules-work", kver)
		if err := os.MkdirAll(upper, 0o755); err != nil {
			return err
		}
		if err := os.MkdirAll(work, 0o755); err != nil {
			return err
		}
		copySELinuxXattr("/run/dqd/modules-ro", upper)
		opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s", strings.Join(lowers, ":"), upper, work)
		if err := syscall.Mount("overlay", targetModDir, "overlay", 0, opts); err != nil {
			return fmt.Errorf("mount overlay %s (%s): %w", targetModDir, opts, err)
		}
		return nil
	}

	// Single ext4 fallback: bind-mount modules-ro directly if overlayfs is not used.
	if err := syscall.Mount("/run/dqd/modules-ro", targetModDir, "", syscall.MS_BIND, ""); err != nil {
		return fmt.Errorf("bind-mount modules-ro -> %s: %w", targetModDir, err)
	}
	return nil
}

// collectLayerModuleDirs scans RO layer mountpoints top-to-bottom for existing
// /usr/lib/modules/<kver> or /lib/modules/<kver> directories (e.g. third-party
// out-of-tree .ko modules and kernel build headers), deduplicating paths per layer.
func collectLayerModuleDirs(layerMountPoints []string, kver string) []string {
	var lowers []string
	seen := make(map[string]struct{})
	for i := len(layerMountPoints) - 1; i >= 0; i-- {
		mp := layerMountPoints[i]
		for _, base := range []string{"/usr/lib/modules", "/lib/modules"} {
			cand := resolveInsideRoot(mp, filepath.Join(base, kver))
			if _, dup := seen[cand]; dup {
				continue
			}
			if info, err := os.Stat(cand); err == nil && info.IsDir() {
				seen[cand] = struct{}{}
				lowers = append(lowers, cand)
			}
		}
	}
	return lowers
}

// resolveInsideRoot resolves absPath within rootDir while safely following
// top-level merged-usr symlinks (e.g. /lib -> usr/lib or /lib -> /usr/lib)
// and clamping all relative targets so resolution can never escape rootDir.
func resolveInsideRoot(rootDir, absPath string) string {
	rel := strings.TrimPrefix(path.Clean("/"+absPath), "/")
	if rel == "" {
		return rootDir
	}
	parts := strings.Split(rel, "/")
	curRel := ""
	for _, seg := range parts {
		nextRel := path.Clean("/" + curRel + "/" + seg)
		nextRel = strings.TrimPrefix(nextRel, "/")
		nextFull := filepath.Join(rootDir, filepath.FromSlash(nextRel))
		if info, err := os.Lstat(nextFull); err == nil && info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(nextFull)
			if err == nil {
				if strings.HasPrefix(target, "/") {
					curRel = strings.TrimPrefix(path.Clean(target), "/")
				} else {
					curRel = strings.TrimPrefix(path.Clean("/"+curRel+"/"+target), "/")
				}
				continue
			}
		}
		curRel = nextRel
	}
	if curRel == "" {
		return rootDir
	}
	return filepath.Join(rootDir, filepath.FromSlash(curRel))
}

func parseProcCmdline() (*bootConfig, error) {
	raw, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return nil, err
	}
	return parseCmdline(string(raw))
}

func parseCmdline(raw string) (*bootConfig, error) {
	cfg := &bootConfig{
		mode: spec.StorageModeLayeredOverlay,
		rw:   diskSpec{serial: spec.RWDiskSerial, fstype: "ext4"},
		init: "/sbin/init",
	}
	for _, tok := range strings.Fields(raw) {
		k, v, ok := strings.Cut(tok, "=")
		if !ok {
			continue
		}
		switch k {
		case "dqd.mode":
			cfg.mode = spec.StorageMode(v)
		case "dqd.init":
			if v != "" {
				cfg.init = v
			}
		case "dqd.root_selinux":
			cfg.rootSELinux = v
		case "dqd.rw":
			ds, err := parseDiskSpec(v)
			if err != nil {
				return nil, fmt.Errorf("dqd.rw: %w", err)
			}
			cfg.rw = ds
		case "dqd.mods":
			if v != "" {
				ds, err := parseDiskSpec(v)
				if err != nil {
					return nil, fmt.Errorf("dqd.mods: %w", err)
				}
				cfg.mods = &ds
			}
		case "dqd.layers":
			if v != "" {
				for _, item := range strings.Split(v, ",") {
					ds, err := parseDiskSpec(item)
					if err != nil {
						return nil, fmt.Errorf("dqd.layers: %w", err)
					}
					cfg.layers = append(cfg.layers, ds)
				}
			}
		case "dqd.data":
			if v != "" {
				for _, item := range strings.Split(v, ",") {
					dm, err := parseDataMountSpec(item)
					if err != nil {
						return nil, fmt.Errorf("dqd.data: %w", err)
					}
					cfg.data = append(cfg.data, dm)
				}
			}
		}
	}
	if cfg.mode == spec.StorageModeLayeredOverlay && len(cfg.layers) == 0 {
		return nil, errors.New("dqd.layers is required for layered_overlay mode")
	}
	return cfg, nil
}

func parseDiskSpec(s string) (diskSpec, error) {
	serial, fstype, ok := strings.Cut(s, ":")
	if !ok || serial == "" || fstype == "" {
		return diskSpec{}, fmt.Errorf("invalid disk spec %q (expected <serial>:<fstype>)", s)
	}
	return diskSpec{serial: serial, fstype: fstype}, nil
}

func parseDataMountSpec(s string) (dataMountSpec, error) {
	parts := strings.SplitN(s, ":", 3)
	if len(parts) < 3 {
		return dataMountSpec{}, fmt.Errorf("invalid data mount spec %q", s)
	}
	mode := spec.DataMountMode(parts[1])
	switch mode {
	case spec.DataMountEmpty:
		return dataMountSpec{id: parts[0], mode: mode, mountpoint: parts[2]}, nil
	case spec.DataMountSeeded:
		serial, mp, ok := strings.Cut(parts[2], ":")
		if !ok || serial == "" || mp == "" {
			return dataMountSpec{}, fmt.Errorf("invalid seeded data mount spec %q", s)
		}
		return dataMountSpec{id: parts[0], mode: mode, serial: serial, mountpoint: mp}, nil
	default:
		return dataMountSpec{}, fmt.Errorf("unknown data mount mode %q", parts[1])
	}
}

func requiredSerials(cfg *bootConfig) []string {
	var out []string
	out = append(out, cfg.rw.serial)
	if cfg.mode == spec.StorageModeLayeredOverlay {
		for _, l := range cfg.layers {
			out = append(out, l.serial)
		}
	}
	if cfg.mods != nil {
		out = append(out, cfg.mods.serial)
	}
	for _, dm := range cfg.data {
		if dm.mode == spec.DataMountSeeded {
			out = append(out, dm.serial)
		}
	}
	return out
}

func loadBootModules(orderFile string) {
	f, err := os.Open(orderFile)
	if err != nil {
		return // monolithic kernel or all boot drivers built-in
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		modPath := strings.TrimSpace(sc.Text())
		if modPath == "" || strings.HasPrefix(modPath, "#") {
			continue
		}
		if err := finitModule(modPath); err != nil {
			if !errors.Is(err, syscall.EEXIST) && !errors.Is(err, syscall.ENODEV) {
				logf("warn: finit_module(%s): %v", modPath, err)
			}
		}
	}
}

func finitModule(modPath string) error {
	f, err := os.Open(modPath)
	if err != nil {
		return err
	}
	defer f.Close()

	var empty byte
	_, _, errno := syscall.Syscall(sysFinitModule, f.Fd(), uintptr(unsafe.Pointer(&empty)), 0)
	if errno == 0 {
		return nil
	}
	// Linux < 3.8 (e.g. Ubuntu 12.04 kernel 3.2) lacks finit_module(2); fall
	// back to classic init_module(2) using the in-memory module image.
	if errno == syscall.ENOSYS {
		data, rerr := os.ReadFile(modPath)
		if rerr != nil {
			return rerr
		}
		if len(data) == 0 {
			return fmt.Errorf("empty module %s", modPath)
		}
		_, _, errno2 := syscall.Syscall(sysInitModule, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), uintptr(unsafe.Pointer(&empty)))
		if errno2 != 0 {
			return errno2
		}
		return nil
	}
	return errno
}

// copySELinuxXattr copies security.selinux from srcPath to dstPath if present.
// Returns true when an xattr was found and copied.
func copySELinuxXattr(srcPath, dstPath string) bool {
	var buf [512]byte
	n, err := syscall.Getxattr(srcPath, "security.selinux", buf[:])
	if err != nil || n <= 0 {
		return false
	}
	return syscall.Setxattr(dstPath, "security.selinux", buf[:n], 0) == nil
}

func setSELinuxXattr(dstPath, ctx string) {
	if ctx == "" {
		return
	}
	val := append([]byte(strings.TrimRight(ctx, "\x00")), 0)
	_ = syscall.Setxattr(dstPath, "security.selinux", val, 0)
}

func hasSELinuxXattr(p string) bool {
	n, err := syscall.Getxattr(p, "security.selinux", nil)
	return err == nil && n > 0
}

// restoreUpperSELinuxXattrs walks upperRoot (the handful of directories created
// or copied up by dqd-init during early boot) and restores security.selinux from
// the highest matching read-only layer (or rootSELinux fallback for /).
func restoreUpperSELinuxXattrs(layerMountPoints []string, upperRoot, rootSELinux string) {
	_ = filepath.Walk(upperRoot, func(p string, info os.FileInfo, walkErr error) error {
		if walkErr != nil || !info.IsDir() {
			return nil
		}
		if hasSELinuxXattr(p) {
			return nil
		}
		rel, err := filepath.Rel(upperRoot, p)
		if err != nil {
			return nil
		}
		if rel == "." {
			for i := len(layerMountPoints) - 1; i >= 0; i-- {
				if copySELinuxXattr(layerMountPoints[i], p) {
					return nil
				}
			}
			if rootSELinux != "" {
				setSELinuxXattr(p, rootSELinux)
			}
			return nil
		}
		for i := len(layerMountPoints) - 1; i >= 0; i-- {
			cand := filepath.Join(layerMountPoints[i], rel)
			if copySELinuxXattr(cand, p) {
				return nil
			}
		}
		// Fallback for newly created mountpoints (e.g. /usr/lib/modules/<kver>):
		// inherit security.selinux from parent directory if available.
		parent := filepath.Dir(p)
		if parent != p {
			copySELinuxXattr(parent, p)
		}
		return nil
	})
}

func waitForDiskSerials(required []string, timeout time.Duration) (map[string]string, error) {
	deadline := time.Now().Add(timeout)
	for {
		found := scanVirtioSerials()
		missing := false
		for _, req := range required {
			if _, ok := found[req]; !ok {
				missing = true
				break
			}
		}
		if !missing {
			return found, nil
		}
		if time.Now().After(deadline) {
			var missingList []string
			for _, req := range required {
				if _, ok := found[req]; !ok {
					missingList = append(missingList, req)
				}
			}
			return nil, fmt.Errorf("timed out waiting for dqd block devices %v (found: %v)", missingList, found)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func scanVirtioSerials() map[string]string {
	found := make(map[string]string)

	// 1. Direct Kernel Boot: match virtio-blk whole disks via /sys/block/vd*/serial.
	if entries, err := os.ReadDir("/sys/block"); err == nil {
		for _, e := range entries {
			name := e.Name()
			if !strings.HasPrefix(name, "vd") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join("/sys/block", name, "serial"))
			if err != nil {
				continue
			}
			serial := strings.TrimSpace(strings.TrimRight(string(raw), "\x00"))
			if !strings.HasPrefix(serial, "dqd-") {
				continue
			}
			devPath := filepath.Join("/dev", name)
			ensureClassBlockDevNode(name, devPath)
			found[serial] = devPath
		}
	}

	// 2. Whole-disk BIOS/UEFI GPT export: match partitions across any disk controller
	// (virtio-blk, IDE/SATA/AHCI, SCSI, NVMe) via /sys/class/block/<part>/uevent PARTNAME=dqd-*.
	if entries, err := os.ReadDir("/sys/class/block"); err == nil {
		for _, e := range entries {
			name := e.Name()
			raw, err := os.ReadFile(filepath.Join("/sys/class/block", name, "uevent"))
			if err != nil {
				continue
			}
			partName := parseUeventField(string(raw), "PARTNAME")
			if !strings.HasPrefix(partName, "dqd-") {
				continue
			}
			if _, exists := found[partName]; exists {
				continue
			}
			devName := parseUeventField(string(raw), "DEVNAME")
			if devName == "" {
				devName = name
			}
			devPath := filepath.Join("/dev", devName)
			ensureClassBlockDevNode(name, devPath)
			found[partName] = devPath
		}
	}

	return found
}

func parseUeventField(content, key string) string {
	prefix := key + "="
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return ""
}

func ensureClassBlockDevNode(sysName, devPath string) {
	if _, err := os.Stat(devPath); err == nil {
		return
	}
	raw, err := os.ReadFile(filepath.Join("/sys/class/block", sysName, "dev"))
	if err != nil {
		raw, err = os.ReadFile(filepath.Join("/sys/block", sysName, "dev"))
		if err != nil {
			return
		}
	}
	majStr, minStr, ok := strings.Cut(strings.TrimSpace(string(raw)), ":")
	if !ok {
		return
	}
	maj, err1 := strconv.Atoi(majStr)
	min, err2 := strconv.Atoi(minStr)
	if err1 != nil || err2 != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(devPath), 0o755); err != nil {
		return
	}
	dev := int((maj << 8) | (min & 0xff) | ((min & 0xfff00) << 12))
	_ = syscall.Mknod(devPath, syscall.S_IFBLK|0o600, dev)
}

func kernelRelease() (string, error) {
	var uts syscall.Utsname
	if err := syscall.Uname(&uts); err != nil {
		return "", fmt.Errorf("uname: %w", err)
	}
	var buf bytes.Buffer
	for _, c := range uts.Release {
		if c == 0 {
			break
		}
		buf.WriteByte(byte(c))
	}
	return buf.String(), nil
}

func mustMount(source, target, fstype string, flags uintptr, data string) {
	if err := mountOrIgnore(source, target, fstype, flags, data); err != nil {
		logf("warn: mount %s -> %s: %v", source, target, err)
	}
}

func mountOrIgnore(source, target, fstype string, flags uintptr, data string) error {
	_ = os.MkdirAll(target, 0o755)
	err := syscall.Mount(source, target, fstype, flags, data)
	if errors.Is(err, syscall.EBUSY) {
		return nil
	}
	return err
}

func switchRoot(newroot, targetInit string) error {
	var rootStat syscall.Stat_t
	if err := syscall.Lstat("/", &rootStat); err == nil {
		cleanInitramfs("/", rootStat.Dev, newroot)
	}
	if err := syscall.Chdir(newroot); err != nil {
		return fmt.Errorf("chdir %s: %w", newroot, err)
	}
	if err := syscall.Mount(".", "/", "", syscall.MS_MOVE, ""); err != nil {
		return fmt.Errorf("MS_MOVE %s -> /: %w", newroot, err)
	}
	if err := syscall.Chroot("."); err != nil {
		return fmt.Errorf("chroot: %w", err)
	}
	if err := syscall.Chdir("/"); err != nil {
		return fmt.Errorf("chdir /: %w", err)
	}
	env := []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"TERM=linux",
	}
	return syscall.Exec(targetInit, []string{targetInit}, env)
}

func cleanInitramfs(dir string, rootDev uint64, skipPath string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if p == skipPath {
			continue
		}
		var st syscall.Stat_t
		if err := syscall.Lstat(p, &st); err != nil || st.Dev != rootDev {
			continue
		}
		if e.IsDir() {
			cleanInitramfs(p, rootDev, skipPath)
		}
		_ = os.Remove(p)
	}
}
