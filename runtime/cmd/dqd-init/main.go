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
	mode   spec.StorageMode
	layers []diskSpec
	rw     diskSpec
	mods   *diskSpec
	data   []dataMountSpec
	init   string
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

	// 4. Mount writable disk (dqd-root-rw).
	rwDev := devMap[cfg.rw.serial]
	if err := os.MkdirAll("/run/dqd/rw", 0o755); err != nil {
		return err
	}
	if err := syscall.Mount(rwDev, "/run/dqd/rw", cfg.rw.fstype, 0, ""); err != nil {
		return fmt.Errorf("mount %s (%s) on /run/dqd/rw: %w", rwDev, cfg.rw.serial, err)
	}

	// 5. Assemble /newroot.
	if err := os.MkdirAll("/newroot", 0o755); err != nil {
		return err
	}
	var layerMountPoints []string
	switch cfg.mode {
	case spec.StorageModeLayeredOverlay:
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
		opts := fmt.Sprintf("lowerdir=%s,upperdir=/run/dqd/rw/upper,workdir=/run/dqd/rw/work", strings.Join(rev, ":"))
		if err := syscall.Mount("overlay", "/newroot", "overlay", 0, opts); err != nil {
			return fmt.Errorf("mount overlay /newroot (%s): %w", opts, err)
		}

	case spec.StorageModeSingleExt4:
		if err := syscall.Mount("/run/dqd/rw", "/newroot", "", syscall.MS_BIND, ""); err != nil {
			return fmt.Errorf("bind-mount single_ext4 root: %w", err)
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
			src := filepath.Join("/run/dqd/rw/data", dm.id)
			if err := os.MkdirAll(src, 0o755); err != nil {
				return fmt.Errorf("mkdir rw data dir %s: %w", src, err)
			}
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
	cfg := &bootConfig{
		mode: spec.StorageModeLayeredOverlay,
		rw:   diskSpec{serial: spec.RWDiskSerial, fstype: "ext4"},
		init: "/sbin/init",
	}
	for _, tok := range strings.Fields(string(raw)) {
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
	if errno != 0 {
		return errno
	}
	return nil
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
			return nil, fmt.Errorf("timed out waiting for virtio-blk serials %v (found: %v)", missingList, found)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func scanVirtioSerials() map[string]string {
	found := make(map[string]string)
	entries, err := os.ReadDir("/sys/block")
	if err != nil {
		return found
	}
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
		ensureBlockDevNode(name, devPath)
		found[serial] = devPath
	}
	return found
}

func ensureBlockDevNode(sysName, devPath string) {
	if _, err := os.Stat(devPath); err == nil {
		return
	}
	raw, err := os.ReadFile(filepath.Join("/sys/block", sysName, "dev"))
	if err != nil {
		return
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
