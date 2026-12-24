package qemu

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ctrsploit/dqd/builder/spec"
)

// LaunchConfig captures runtime inputs and environment overrides for QEMU Direct Kernel Boot.
type LaunchConfig struct {
	ManifestPath string
	WorkDir      string // runtime scratch directory for concatenated initrd and rw disk
	InitramfsDir string // fallback directory for micro-initramfs.<arch>.cpio.gz when manifest omits initramfs
	KernelDirOvr string // optional DQD_KERNEL_DIR external Kernel Bundle override
	AppendCmd    string // optional DQD_APPEND_CMDLINE extra kernel args
	ResetRW      bool   // DQD_RESET=1 forces recreation of writable disk
	EnableGDB    bool   // DQD_GDB=1 enables -gdb tcp:0.0.0.0:1234
	GDBWait      bool   // DQD_GDB_WAIT=1 adds -S
	VerifyHashes bool   // verify SHA256 digests of kernel/layers before boot

	// Hardware & networking overrides (parity with dqd/v0.4.0/start.sh).
	SMP             string
	Memory          string
	SSHHostPort     string // default "22" inside container
	QemuNet         string
	QemuDHCPStart   string
	QemuHostFwd     string
	QemuMacAddr0    string
	QemuDualNet     bool
	QemuSocketList  string
	QemuSocketConn  string
	QemuMacAddr1    string
	QemuSocketIP    string
	DisableKVM      bool
	DisableAgent    bool   // DQD_NO_AGENT=1 disables virtio-serial agent bridge
	AgentToken      string // optional DQD_AGENT_TOKEN handshake secret
	ExtraQEMUArgs   []string
}

// PreparedLaunch holds the resolved QEMU binary path, full argument vector,
// and optional dqd-agent bridge settings.
type PreparedLaunch struct {
	Binary       string
	Args         []string
	AgentEnabled bool
	AgentSocket  string
	AgentTCPPort int
}

// Prepare loads and validates vm-manifest.json and kernel-meta.json, prepares
// the concatenated initrd and sparse writable disk, and builds the QEMU command.
func Prepare(cfg LaunchConfig) (*PreparedLaunch, error) {
	if cfg.ManifestPath == "" {
		return nil, fmt.Errorf("manifest path is required")
	}
	if cfg.WorkDir == "" {
		cfg.WorkDir = "/tmp/dqd-run"
	}
	if err := os.MkdirAll(cfg.WorkDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir workdir: %w", err)
	}

	manifestBytes, err := os.ReadFile(cfg.ManifestPath)
	if err != nil {
		return nil, fmt.Errorf("read manifest: %w", err)
	}
	m, err := spec.ParseManifest(manifestBytes)
	if err != nil {
		return nil, err
	}

	baseDir := filepath.Dir(cfg.ManifestPath)
	kernelDir := filepath.Join(baseDir, filepath.FromSlash(m.Kernel.Dir))
	kernelOverridden := false
	if cfg.KernelDirOvr != "" {
		kernelDir = cfg.KernelDirOvr
		kernelOverridden = true
	}

	metaPath := filepath.Join(kernelDir, "kernel-meta.json")
	metaBytes, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, fmt.Errorf("read kernel-meta.json: %w", err)
	}
	k, err := spec.ParseKernelMeta(metaBytes)
	if err != nil {
		return nil, err
	}
	if err := spec.ValidateCompatibility(m, k); err != nil {
		return nil, fmt.Errorf("kernel/manifest incompatible: %w", err)
	}

	// Verify artifact digests when enabled.
	if cfg.VerifyHashes {
		if !kernelOverridden {
			if err := verifyFileSHA256("kernel-meta.json", metaPath, m.Kernel.MetaSHA256); err != nil {
				return nil, err
			}
		}
		if err := verifyFileSHA256("kernel image", filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.Image)), k.Artifacts.ImageSHA256); err != nil {
			return nil, err
		}
		if k.Artifacts.BootModules != "" {
			if err := verifyFileSHA256("boot_modules", filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.BootModules)), k.Artifacts.BootModulesSHA256); err != nil {
				return nil, err
			}
		}
		if k.Artifacts.ModulesImg != "" {
			if err := verifyFileSHA256("modules_img", filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.ModulesImg)), k.Artifacts.ModulesImgSHA256); err != nil {
				return nil, err
			}
		}
		for _, l := range m.RootfsLayers {
			if err := verifyFileSHA256("layer "+l.ID, filepath.Join(baseDir, filepath.FromSlash(l.Path)), l.SHA256); err != nil {
				return nil, err
			}
		}
	}

	// Resolve micro-initramfs path and concatenate with boot-modules.cpio.gz.
	initramfsPath, err := resolveInitramfsPath(m, baseDir, cfg.InitramfsDir, cfg.VerifyHashes)
	if err != nil {
		return nil, err
	}
	bootModulesPath := ""
	if k.Artifacts.BootModules != "" {
		bootModulesPath = filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.BootModules))
	}
	initrdPath := filepath.Join(cfg.WorkDir, "initrd.img")
	if err := concatInitrd(initrdPath, initramfsPath, bootModulesPath); err != nil {
		return nil, err
	}

	// Prepare writable disk (dqd-root-rw).
	rwDiskPath, rwQemuFmt, err := prepareRWDisk(m, k, baseDir, cfg.WorkDir, cfg.ResetRW)
	if err != nil {
		return nil, err
	}

	// Prepare seeded data disk overlays (if any).
	seededDisks := make(map[string]string)
	for _, dm := range m.DataMounts {
		if dm.Mode != spec.DataMountSeeded {
			continue
		}
		baseImg := filepath.Join(baseDir, filepath.FromSlash(dm.BaseImage))
		if cfg.VerifyHashes {
			if err := verifyFileSHA256("data "+dm.ID, baseImg, dm.BaseSHA256); err != nil {
				return nil, err
			}
		}
		ovPath := filepath.Join(cfg.WorkDir, dm.Serial+".qcow2")
		if cfg.ResetRW {
			_ = os.Remove(ovPath)
		}
		if _, err := os.Stat(ovPath); os.IsNotExist(err) {
			backingFmt := "qcow2"
			if dm.BaseFormat == spec.FormatExt4 {
				backingFmt = "raw"
			}
			if err := createQCOW2Overlay(baseImg, backingFmt, ovPath); err != nil {
				return nil, fmt.Errorf("create seeded data overlay %s: %w", dm.Serial, err)
			}
		}
		seededDisks[dm.Serial] = ovPath
	}

	binName, args, agentEnabled, agentSocket, agentTCPPort, err := buildQEMUArgs(m, k, baseDir, kernelDir, initrdPath, rwDiskPath, rwQemuFmt, seededDisks, cfg)
	if err != nil {
		return nil, err
	}
	return &PreparedLaunch{
		Binary:       binName,
		Args:         args,
		AgentEnabled: agentEnabled,
		AgentSocket:  agentSocket,
		AgentTCPPort: agentTCPPort,
	}, nil
}

func resolveInitramfsPath(m *spec.VMManifest, baseDir, fallbackDir string, verify bool) (string, error) {
	if m.Initramfs != nil {
		p := filepath.Join(baseDir, filepath.FromSlash(m.Initramfs.Path))
		if verify {
			if err := verifyFileSHA256("initramfs", p, m.Initramfs.SHA256); err != nil {
				return "", err
			}
		}
		return p, nil
	}
	name := fmt.Sprintf("micro-initramfs.%s.cpio.gz", m.Arch)
	candidates := []string{}
	if fallbackDir != "" {
		candidates = append(candidates, filepath.Join(fallbackDir, name))
	}
	candidates = append(candidates,
		filepath.Join(baseDir, "initramfs", name),
		filepath.Join("/dqd/initramfs", name),
	)
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", fmt.Errorf("micro-initramfs not found (searched %v)", candidates)
}

func concatInitrd(outPath, baseInitramfs, bootModules string) error {
	out, err := os.Create(outPath)
	if err != nil {
		return fmt.Errorf("create initrd %s: %w", outPath, err)
	}
	defer out.Close()

	copyFile := func(srcPath string) error {
		in, err := os.Open(srcPath)
		if err != nil {
			return fmt.Errorf("open %s: %w", srcPath, err)
		}
		defer in.Close()
		_, err = io.Copy(out, in)
		return err
	}

	if err := copyFile(baseInitramfs); err != nil {
		return err
	}
	if bootModules != "" {
		if err := copyFile(bootModules); err != nil {
			return err
		}
	}
	return out.Close()
}

func prepareRWDisk(m *spec.VMManifest, k *spec.KernelMeta, baseDir, workDir string, reset bool) (diskPath, qemuFmt string, err error) {
	ext := "qcow2"
	qemuFmt = "qcow2"
	if m.RWDisk.Format == spec.FormatExt4 {
		ext = "ext4"
		qemuFmt = "raw"
	}
	diskPath = filepath.Join(workDir, m.RWDisk.Serial+"."+ext)
	if reset {
		_ = os.Remove(diskPath)
	}
	if _, err := os.Stat(diskPath); err == nil {
		return diskPath, qemuFmt, nil
	}

	// single_ext4 mode: create qcow2 backing overlay on top of rootfs_layers[0].
	if m.StorageMode == spec.StorageModeSingleExt4 {
		baseImg := filepath.Join(baseDir, filepath.FromSlash(m.RootfsLayers[0].Path))
		backingFmt := "qcow2"
		if m.RootfsLayers[0].Format == spec.FormatExt4 {
			backingFmt = "raw"
		}
		if err := createQCOW2Overlay(baseImg, backingFmt, diskPath); err != nil {
			return "", "", fmt.Errorf("create single_ext4 overlay: %w", err)
		}
		return diskPath, "qcow2", nil
	}

	// layered_overlay mode: create a fresh sparse ext4 image in pure userspace.
	rawPath := filepath.Join(workDir, m.RWDisk.Serial+".raw")
	if m.RWDisk.Format == spec.FormatExt4 {
		rawPath = diskPath
	}
	_ = os.Remove(rawPath)

	f, err := os.Create(rawPath)
	if err != nil {
		return "", "", fmt.Errorf("create sparse rw file: %w", err)
	}
	if err := f.Truncate(m.RWDisk.SizeMB * 1024 * 1024); err != nil {
		_ = f.Close()
		return "", "", fmt.Errorf("truncate rw disk: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", "", err
	}

	disableFeats := mergeUniqueStrings(m.RWDisk.Ext4DisableFeatures, k.Capabilities.FS.Ext4DisableFeatures)
	mkArgs := []string{"-t", "ext4", "-q", "-F", "-L", "dqd-rw"}
	if len(disableFeats) > 0 {
		var disabled []string
		for _, feat := range disableFeats {
			disabled = append(disabled, "^"+feat)
		}
		mkArgs = append(mkArgs, "-O", strings.Join(disabled, ","))
	}
	mkArgs = append(mkArgs, rawPath)

	if out, err := exec.Command("mke2fs", mkArgs...).CombinedOutput(); err != nil {
		_ = os.Remove(rawPath)
		return "", "", fmt.Errorf("mke2fs %v: %w (%s)", mkArgs, err, strings.TrimSpace(string(out)))
	}

	if m.RWDisk.Format == spec.FormatQCOW2 {
		if out, err := exec.Command("qemu-img", "convert", "-f", "raw", "-O", "qcow2", rawPath, diskPath).CombinedOutput(); err != nil {
			_ = os.Remove(rawPath)
			return "", "", fmt.Errorf("qemu-img convert rw disk: %w (%s)", err, strings.TrimSpace(string(out)))
		}
		_ = os.Remove(rawPath)
	}
	return diskPath, qemuFmt, nil
}

func createQCOW2Overlay(baseImg, backingFmt, outPath string) error {
	absBase, err := filepath.Abs(baseImg)
	if err != nil {
		return err
	}
	out, err := exec.Command("qemu-img", "create", "-f", "qcow2", "-b", absBase, "-F", backingFmt, outPath).CombinedOutput()
	if err != nil {
		return fmt.Errorf("qemu-img create overlay: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func buildQEMUArgs(
	m *spec.VMManifest,
	k *spec.KernelMeta,
	baseDir, kernelDir, initrdPath, rwDiskPath, rwQemuFmt string,
	seededDisks map[string]string,
	cfg LaunchConfig,
) (string, []string, bool, string, int, error) {
	binName := "qemu-system-x86_64"
	machine := "q35"
	if m.Arch == spec.ArchARM64 {
		binName = "qemu-system-aarch64"
		machine = "virt"
	}

	smp := cfg.SMP
	if smp == "" {
		smp = "2"
	}
	mem := cfg.Memory
	if mem == "" {
		mem = "2048M"
	}

	args := []string{
		"-M", machine,
		"-smp", smp,
		"-m", mem,
		"-nographic",
		"-kernel", filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.Image)),
		"-initrd", initrdPath,
		"-append", buildKernelCmdline(m, k, cfg.AppendCmd),
	}

	// Enable KVM only when target matches host arch and /dev/kvm is accessible;
	// cross-arch VMs automatically fall back to TCG. On arm64 TCG, enable
	// pauth-impdef=on so ARMv8.3+ Pointer Authentication avoids slow software
	// QARMA emulation, and attach virtio-rng-pci for fast guest entropy.
	if !cfg.DisableKVM && runtime.GOARCH == string(m.Arch) && kvmAvailable() {
		args = append(args, "-enable-kvm", "-cpu", "host")
	} else if m.Arch == spec.ArchARM64 {
		args = append(args, "-cpu", "max,pauth-impdef=on")
	} else {
		args = append(args, "-cpu", "max")
	}
	if m.Arch == spec.ArchARM64 {
		args = append(args, "-device", "virtio-rng-pci")
	}

	// Attach writable disk (dqd-root-rw).
	args = appendVirtioBlk(args, "rw", rwDiskPath, rwQemuFmt, m.RWDisk.Serial, false)

	// Attach read-only rootfs layers (layered_overlay mode).
	if m.StorageMode == spec.StorageModeLayeredOverlay {
		for i, l := range m.RootfsLayers {
			id := fmt.Sprintf("layer%02d", i)
			p := filepath.Join(baseDir, filepath.FromSlash(l.Path))
			args = appendVirtioBlk(args, id, p, "raw", l.Serial, true)
		}
	}

	// Attach read-only kernel modules image (if present).
	if k.Artifacts.ModulesImg != "" {
		p := filepath.Join(kernelDir, filepath.FromSlash(k.Artifacts.ModulesImg))
		args = appendVirtioBlk(args, "mods", p, "raw", spec.ModulesDiskSerial, true)
	}

	// Attach seeded data disks (if any).
	for i, dm := range m.DataMounts {
		if dm.Mode != spec.DataMountSeeded {
			continue
		}
		id := fmt.Sprintf("data%02d", i)
		args = appendVirtioBlk(args, id, seededDisks[dm.Serial], "qcow2", dm.Serial, false)
	}

	// Primary user NIC with SSH forwarding (parity with start.sh).
	args = append(args, "-nic", buildDefaultNetArg(m.Guest.SSHPort, cfg))

	// Optional secondary socket NIC for multi-node clusters.
	if cfg.QemuDualNet {
		args = append(args, "-nic", buildDualNetArg(cfg))
	}

	// Optional cloud-init seed.img (when QEMU_SOCKET_IP is set).
	if cfg.QemuSocketIP != "" {
		seedPath, err := buildSeedImg(cfg.WorkDir, cfg.QemuSocketIP)
		if err != nil {
			return "", nil, false, "", 0, err
		}
		args = append(args, "-drive", fmt.Sprintf("file=%s,if=virtio,format=raw", seedPath))
	}

	// Optional virtio-serial channel for dqd-agent (only attached when manifest
	// enables agent AND target kernel advertises virtio_console/serial support).
	var (
		agentEnabled bool
		agentSocket  string
		agentTCPPort int
	)
	if !cfg.DisableAgent && m.Guest.Agent != nil && m.Guest.Agent.Enabled && k.Capabilities.Virtio.Serial {
		portName := m.Guest.Agent.PortName
		if portName == "" {
			portName = spec.DefaultAgentPortName
		}
		agentTCPPort = m.Guest.Agent.TCPPort
		if agentTCPPort == 0 {
			agentTCPPort = spec.DefaultAgentTCPPort
		}
		agentSocket = filepath.Join(cfg.WorkDir, "dqd-agent.sock")
		_ = os.Remove(agentSocket)
		args = append(args,
			"-chardev", fmt.Sprintf("socket,path=%s,server=on,wait=off,id=dqd_agent", agentSocket),
			"-device", "virtio-serial-pci",
			"-device", fmt.Sprintf("virtserialport,chardev=dqd_agent,name=%s", portName),
		)
		agentEnabled = true
	}

	// Optional GDB stub exposed on 0.0.0.0:1234 for container port forwarding.
	if cfg.EnableGDB {
		args = append(args, "-gdb", "tcp:0.0.0.0:1234")
		if cfg.GDBWait {
			args = append(args, "-S")
		}
	}

	args = append(args, cfg.ExtraQEMUArgs...)
	return binName, args, agentEnabled, agentSocket, agentTCPPort, nil
}

func appendVirtioBlk(args []string, driveID, filePath, format, serial string, readOnly bool) []string {
	ro := "off"
	if readOnly {
		ro = "on"
	}
	driveOpt := fmt.Sprintf("file=%s,if=none,id=%s,format=%s,readonly=%s", filePath, driveID, format, ro)
	devOpt := fmt.Sprintf("virtio-blk-pci,drive=%s,serial=%s", driveID, serial)
	return append(args, "-drive", driveOpt, "-device", devOpt)
}

// buildKernelCmdline constructs the Linux -append command line consumed by dqd-init.
func buildKernelCmdline(m *spec.VMManifest, k *spec.KernelMeta, extraOverride string) string {
	var parts []string
	parts = append(parts, "console="+m.Guest.Console)
	parts = append(parts, "dqd.mode="+string(m.StorageMode))
	parts = append(parts, "dqd.init="+m.Guest.Init)
	parts = append(parts, fmt.Sprintf("dqd.rw=%s:ext4", m.RWDisk.Serial))

	if m.StorageMode == spec.StorageModeLayeredOverlay {
		var layerSpecs []string
		for _, l := range m.RootfsLayers {
			layerSpecs = append(layerSpecs, fmt.Sprintf("%s:%s", l.Serial, l.Format))
		}
		parts = append(parts, "dqd.layers="+strings.Join(layerSpecs, ","))
	}

	if k.Artifacts.ModulesImg != "" {
		parts = append(parts, fmt.Sprintf("dqd.mods=%s:%s", spec.ModulesDiskSerial, k.Artifacts.ModulesFormat))
	}

	if len(m.DataMounts) > 0 {
		var dataSpecs []string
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

func buildDefaultNetArg(guestSSHPort int, cfg LaunchConfig) string {
	hostPort := cfg.SSHHostPort
	if hostPort == "" {
		hostPort = "22"
	}
	opts := []string{"user"}
	if cfg.QemuNet != "" {
		opts = append(opts, "net="+cfg.QemuNet)
	}
	if cfg.QemuDHCPStart != "" {
		opts = append(opts, "dhcpstart="+cfg.QemuDHCPStart)
	}
	opts = append(opts, fmt.Sprintf("hostfwd=tcp::%s-:%d", hostPort, guestSSHPort))
	if cfg.QemuHostFwd != "" {
		opts = append(opts, cfg.QemuHostFwd)
	}
	if cfg.QemuMacAddr0 != "" {
		opts = append(opts, "mac="+cfg.QemuMacAddr0)
	}
	opts = append(opts, "model=virtio")
	return strings.Join(opts, ",")
}

func buildDualNetArg(cfg LaunchConfig) string {
	opts := []string{"socket"}
	if cfg.QemuSocketList != "" {
		opts = append(opts, "listen="+cfg.QemuSocketList)
	}
	if cfg.QemuSocketConn != "" {
		opts = append(opts, "connect="+cfg.QemuSocketConn)
	}
	if cfg.QemuMacAddr1 != "" {
		opts = append(opts, "mac="+cfg.QemuMacAddr1)
	}
	opts = append(opts, "model=virtio")
	return strings.Join(opts, ",")
}

func buildSeedImg(workDir, socketIP string) (string, error) {
	netCfgPath := filepath.Join(workDir, "network-config")
	seedPath := filepath.Join(workDir, "seed.img")
	content := fmt.Sprintf("network:\n  version: 2\n  ethernets:\n    eth1:\n      dhcp4: false\n      addresses:\n        - %s/24\n      optional: true\n", socketIP)
	if err := os.WriteFile(netCfgPath, []byte(content), 0o644); err != nil {
		return "", err
	}
	out, err := exec.Command("cloud-localds", "--network-config="+netCfgPath, seedPath, "/dev/null").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("cloud-localds failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return seedPath, nil
}

func kvmAvailable() bool {
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func verifyFileSHA256(label, path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("verify %s: %w", label, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("hash %s: %w", label, err)
	}
	got := "sha256:" + hex.EncodeToString(h.Sum(nil))
	if got != want {
		return fmt.Errorf("%s sha256 mismatch: got %s want %s", label, got, want)
	}
	return nil
}

func mergeUniqueStrings(a, b []string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	var out []string
	for _, list := range [][]string{a, b} {
		for _, s := range list {
			if _, ok := seen[s]; ok {
				continue
			}
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

// FormatCommandLine renders binary + args for logging/debugging.
func (p *PreparedLaunch) FormatCommandLine() string {
	var buf bytes.Buffer
	buf.WriteString(p.Binary)
	for _, a := range p.Args {
		buf.WriteByte(' ')
		if strings.ContainsAny(a, " \t") {
			buf.WriteByte('"')
			buf.WriteString(a)
			buf.WriteByte('"')
		} else {
			buf.WriteString(a)
		}
	}
	return buf.String()
}
