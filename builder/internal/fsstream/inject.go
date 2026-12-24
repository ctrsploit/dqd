package fsstream

import (
	"archive/tar"
	"fmt"
	"strings"
)

// GuestInitKind identifies the init system discovered from rootfs files.
type GuestInitKind string

const (
	InitSystemd GuestInitKind = "systemd"
	InitOpenRC  GuestInitKind = "openrc"
	InitUpstart GuestInitKind = "upstart"
	InitGeneric GuestInitKind = "generic"
)

// GuestInjectConfig holds declarative static configuration applied to the rootfs.
type GuestInjectConfig struct {
	Hostname         string
	Console          string // e.g. "ttyS0" or "ttyAMA0"
	SSHAuthorizedKey string
	RootPasswordHash string // optional; if empty root SSH key auth is configured

	// Optional static dqd-agent injection (M6-AC-1).
	AgentBinary      []byte
	AgentPortName    string
	AgentReadyProbes []string
}

// DetectGuestInit inspects rootfs characteristic files without branching on
// distro names or version numbers.
func DetectGuestInit(tree *Tree) (kind GuestInitKind, initPath string) {
	has := func(rel string) bool {
		_, ok := tree.Nodes[rel]
		return ok
	}
	switch {
	case has("lib/systemd/systemd") || has("usr/lib/systemd/systemd"):
		if has("sbin/init") || has("usr/sbin/init") {
			return InitSystemd, "/sbin/init"
		}
		if has("lib/systemd/systemd") {
			return InitSystemd, "/lib/systemd/systemd"
		}
		return InitSystemd, "/usr/lib/systemd/systemd"
	case has("sbin/openrc") || has("sbin/openrc-init"):
		return InitOpenRC, "/sbin/init"
	case has("etc/init/tty1.conf"):
		return InitUpstart, "/sbin/init"
	default:
		return InitGeneric, "/sbin/init"
	}
}

// GuestInjectResult reports detected init metadata and non-fatal diagnostics
// emitted during static guest configuration injection.
type GuestInjectResult struct {
	InitKind GuestInitKind
	InitPath string
	Warnings []string
}

// StripEmptyResolvConf removes a 0-byte regular /etc/resolv.conf placeholder
// exported by container runtimes, while preserving non-empty user files and
// symlinks.
func StripEmptyResolvConf(tree *Tree) bool {
	n, ok := tree.Nodes["etc/resolv.conf"]
	if !ok {
		return false
	}
	if (n.Typeflag == tar.TypeReg || n.Typeflag == tar.TypeRegA) &&
		n.Group != nil && n.Group.Payload != nil && n.Group.Payload.Size == 0 {
		return tree.StripPath("/etc/resolv.conf")
	}
	return false
}

// ApplyGuestDefaults performs declarative static configuration injection:
// removes container-only sentinels, writes clean /etc/fstab, hostname, hosts,
// serial console getty, basic DHCP networking, stub-free systemd-resolved
// configuration when installed, and root SSH authorized_keys.
func ApplyGuestDefaults(tree *Tree, layers []LayerOpener, cfg GuestInjectConfig) (*GuestInjectResult, error) {
	initKind, initPath := DetectGuestInit(tree)
	res := &GuestInjectResult{
		InitKind: initKind,
		InitPath: initPath,
	}

	// Remove Docker container sentinels that block service startup or shadow DNS inside a VM.
	tree.StripPath("/.dockerenv")
	tree.StripPath("/usr/sbin/policy-rc.d")
	StripEmptyResolvConf(tree)

	// Write a minimal /etc/fstab so systemd/openrc never stalls waiting on stale
	// host block UUIDs; root and /lib/modules/<kver> are mounted by dqd-init.
	fstab := "# Managed by dqd-builder v2\n"
	if err := tree.PutFile("/etc/fstab", []byte(fstab), 0o644); err != nil {
		return nil, err
	}

	hostname := strings.TrimSpace(cfg.Hostname)
	if hostname == "" {
		if _, hasHostname := tree.Nodes["etc/hostname"]; hasHostname {
			existing, err := tree.ReadFiles(layers, func(relPath string, _ *Node) bool {
				return relPath == "etc/hostname"
			})
			if err != nil {
				return nil, fmt.Errorf("read existing /etc/hostname: %w", err)
			}
			hostname = strings.TrimSpace(string(existing["etc/hostname"]))
		}
	}
	if hostname == "" {
		hostname = "dqd-vm"
	}
	if err := tree.PutFile("/etc/hostname", []byte(hostname+"\n"), 0o644); err != nil {
		return nil, err
	}
	hosts := fmt.Sprintf("127.0.0.1 localhost\n127.0.1.1 %s\n::1 localhost ip6-localhost ip6-loopback\n", hostname)
	if err := tree.PutFile("/etc/hosts", []byte(hosts), 0o644); err != nil {
		return nil, err
	}

	if cfg.SSHAuthorizedKey != "" {
		if err := tree.PutDir("/root", 0o700); err != nil {
			return nil, err
		}
		if err := tree.PutDir("/root/.ssh", 0o700); err != nil {
			return nil, err
		}
		keyContent := strings.TrimSpace(cfg.SSHAuthorizedKey) + "\n"
		if err := tree.PutFile("/root/.ssh/authorized_keys", []byte(keyContent), 0o600); err != nil {
			return nil, err
		}
		if err := configureSSHD(tree, layers); err != nil {
			return nil, err
		}
	}

	console := cfg.Console
	if console == "" {
		console = "ttyS0"
	}

	switch initKind {
	case InitSystemd:
		warnings, err := injectSystemdDefaults(tree, console)
		if err != nil {
			return nil, err
		}
		res.Warnings = append(res.Warnings, warnings...)
	case InitOpenRC:
		if err := injectOpenRCDefaults(tree, console); err != nil {
			return nil, err
		}
	case InitUpstart:
		if err := injectUpstartDefaults(tree, console); err != nil {
			return nil, err
		}
	}

	if len(cfg.AgentBinary) > 0 {
		if err := InjectGuestAgent(tree, initKind, cfg.AgentBinary, cfg.AgentPortName, cfg.AgentReadyProbes); err != nil {
			return nil, fmt.Errorf("inject dqd-agent: %w", err)
		}
	}

	return res, nil
}

func configureSSHD(tree *Tree, layers []LayerOpener) error {
	const dqdSSHDConf = "# Managed by dqd-builder v2\nPermitRootLogin yes\nPubkeyAuthentication yes\nPasswordAuthentication yes\nUseDNS no\n"
	if _, hasDropInDir := tree.Nodes["etc/ssh/sshd_config.d"]; hasDropInDir {
		return tree.PutFile("/etc/ssh/sshd_config.d/99-dqd.conf", []byte(dqdSSHDConf), 0o644)
	}
	// Fallback for distros without /etc/ssh/sshd_config.d (e.g. Alpine / older Ubuntu):
	// read existing /etc/ssh/sshd_config if present and append clean overrides.
	if _, hasConf := tree.Nodes["etc/ssh/sshd_config"]; hasConf {
		existing, err := tree.ReadFiles(layers, func(relPath string, _ *Node) bool {
			return relPath == "etc/ssh/sshd_config"
		})
		if err != nil {
			return fmt.Errorf("read existing sshd_config: %w", err)
		}
		var sb strings.Builder
		sb.Write(existing["etc/ssh/sshd_config"])
		if sb.Len() > 0 && !strings.HasSuffix(sb.String(), "\n") {
			sb.WriteByte('\n')
		}
		sb.WriteString(dqdSSHDConf)
		return tree.PutFile("/etc/ssh/sshd_config", []byte(sb.String()), 0o644)
	}
	return nil
}

func injectSystemdDefaults(tree *Tree, console string) ([]string, error) {
	var warnings []string

	// Ensure serial console getty is enabled.
	serialUnit := "/lib/systemd/system/serial-getty@.service"
	if _, ok := tree.Nodes["usr/lib/systemd/system/serial-getty@.service"]; ok {
		serialUnit = "/usr/lib/systemd/system/serial-getty@.service"
	}
	wantSerial := fmt.Sprintf("/etc/systemd/system/getty.target.wants/serial-getty@%s.service", console)
	if err := tree.PutSymlink(wantSerial, serialUnit); err != nil {
		return nil, err
	}

	// Configure DHCP on primary virtio NIC when systemd-networkd is present.
	hasNetworkd := false
	if _, ok := tree.Nodes["lib/systemd/system/systemd-networkd.service"]; ok {
		hasNetworkd = true
		if err := enableSystemdNetworkd(tree, "/lib/systemd/system/systemd-networkd.service"); err != nil {
			return nil, err
		}
	} else if _, ok := tree.Nodes["usr/lib/systemd/system/systemd-networkd.service"]; ok {
		hasNetworkd = true
		if err := enableSystemdNetworkd(tree, "/usr/lib/systemd/system/systemd-networkd.service"); err != nil {
			return nil, err
		}
	}

	// Configure stub-free systemd-resolved when installed so DHCP DNS flows to
	// /etc/resolv.conf without exposing 127.0.0.53 (avoids container 8.8.8.8
	// fallback and K8s CoreDNS loop issues).
	resolvedUnit := ""
	if _, ok := tree.Nodes["usr/lib/systemd/system/systemd-resolved.service"]; ok {
		resolvedUnit = "/usr/lib/systemd/system/systemd-resolved.service"
	} else if _, ok := tree.Nodes["lib/systemd/system/systemd-resolved.service"]; ok {
		resolvedUnit = "/lib/systemd/system/systemd-resolved.service"
	}
	if resolvedUnit != "" {
		if err := enableSystemdResolved(tree, resolvedUnit); err != nil {
			return nil, err
		}
	} else if hasNetworkd && !hasAlternativeDNSManager(tree) {
		if _, hasResolv := tree.Nodes["etc/resolv.conf"]; !hasResolv {
			warnings = append(warnings, "systemd-networkd enabled without systemd-resolved or non-empty /etc/resolv.conf; guest DNS will not populate automatically (install systemd-resolved or provide a static /etc/resolv.conf)")
		}
	}

	// Ensure NetworkManager is enabled if present and systemd-networkd is not used.
	if !hasNetworkd {
		for _, nm := range []string{
			"usr/lib/systemd/system/NetworkManager.service",
			"lib/systemd/system/NetworkManager.service",
		} {
			if _, ok := tree.Nodes[nm]; ok {
				if err := tree.PutSymlink("/etc/systemd/system/multi-user.target.wants/NetworkManager.service", "/"+nm); err != nil {
					return nil, err
				}
				break
			}
		}
	}

	// Ensure sshd/ssh service is enabled if installed.
	for _, cand := range []struct {
		rel    string
		target string
		want   string
	}{
		{"usr/lib/systemd/system/sshd.service", "/usr/lib/systemd/system/sshd.service", "/etc/systemd/system/multi-user.target.wants/sshd.service"},
		{"lib/systemd/system/sshd.service", "/lib/systemd/system/sshd.service", "/etc/systemd/system/multi-user.target.wants/sshd.service"},
		{"usr/lib/systemd/system/ssh.service", "/usr/lib/systemd/system/ssh.service", "/etc/systemd/system/multi-user.target.wants/ssh.service"},
		{"lib/systemd/system/ssh.service", "/lib/systemd/system/ssh.service", "/etc/systemd/system/multi-user.target.wants/ssh.service"},
	} {
		if _, ok := tree.Nodes[cand.rel]; ok {
			if err := tree.PutSymlink(cand.want, cand.target); err != nil {
				return nil, err
			}
			break
		}
	}

	// Ensure containerd.service is enabled when installed and not masked (e.g.
	// images that drop containerd.service under /usr/local/lib/systemd/system
	// without running systemctl enable).
	if mask, masked := tree.Nodes["etc/systemd/system/containerd.service"]; !masked || mask.Linkname != "/dev/null" {
		for _, rel := range []string{
			"usr/local/lib/systemd/system/containerd.service",
			"usr/lib/systemd/system/containerd.service",
			"lib/systemd/system/containerd.service",
		} {
			if _, ok := tree.Nodes[rel]; ok {
				if err := tree.PutSymlink("/etc/systemd/system/multi-user.target.wants/containerd.service", "/"+rel); err != nil {
					return nil, err
				}
				break
			}
		}
	}
	return warnings, nil
}

func enableSystemdNetworkd(tree *Tree, unitTarget string) error {
	// Number at 90- so cloud-init/netplan configs (10-netplan-*.network) always win,
	// and explicitly exclude eth1 (which has altname enp0s3 matching en*) so dual-NIC
	// cluster interfaces are never hijacked by primary-NIC DHCP.
	const netConf = "[Match]\nName=eth0 en* !eth1\n\n[Network]\nDHCP=yes\n"
	if err := tree.PutFile("/etc/systemd/network/90-dqd-dhcp.network", []byte(netConf), 0o644); err != nil {
		return err
	}
	return tree.PutSymlink("/etc/systemd/system/multi-user.target.wants/systemd-networkd.service", unitTarget)
}

func enableSystemdResolved(tree *Tree, unitTarget string) error {
	if err := tree.PutSymlink("/etc/systemd/system/sysinit.target.wants/systemd-resolved.service", unitTarget); err != nil {
		return err
	}
	if err := tree.PutSymlink("/etc/systemd/system/dbus-org.freedesktop.resolve1.service", unitTarget); err != nil {
		return err
	}

	// Disable local 127.0.0.53 stub listener, LLMNR, and mDNS unless image already
	// provides this drop-in.
	if _, exists := tree.Nodes["etc/systemd/resolved.conf.d/10-dqd.conf"]; !exists {
		const resolvedDropIn = "# Managed by dqd-builder v2\n[Resolve]\nDNSStubListener=no\nLLMNR=no\nMulticastDNS=no\n"
		if err := tree.PutFile("/etc/systemd/resolved.conf.d/10-dqd.conf", []byte(resolvedDropIn), 0o644); err != nil {
			return err
		}
	}

	const upstreamResolvTarget = "../run/systemd/resolve/resolv.conf"
	resolvNode, hasResolv := tree.Nodes["etc/resolv.conf"]
	isStubSymlink := hasResolv && resolvNode.Typeflag == tar.TypeSymlink &&
		(resolvNode.Linkname == "../run/systemd/resolve/stub-resolv.conf" ||
			resolvNode.Linkname == "/run/systemd/resolve/stub-resolv.conf")

	if !hasResolv || isStubSymlink {
		if err := tree.PutSymlink("/etc/resolv.conf", upstreamResolvTarget); err != nil {
			return err
		}
		if _, exists := tree.Nodes["etc/tmpfiles.d/systemd-resolve.conf"]; !exists {
			const tmpfilesConf = "# Managed by dqd-builder v2\nL! /etc/resolv.conf - - - - ../run/systemd/resolve/resolv.conf\n"
			if err := tree.PutFile("/etc/tmpfiles.d/systemd-resolve.conf", []byte(tmpfilesConf), 0o644); err != nil {
				return err
			}
		}
	} else if _, exists := tree.Nodes["etc/tmpfiles.d/systemd-resolve.conf"]; !exists {
		// Preserve user-provided custom /etc/resolv.conf against /usr/lib/tmpfiles.d/systemd-resolve.conf.
		const preserveConf = "# Managed by dqd-builder v2: preserve custom /etc/resolv.conf\n"
		if err := tree.PutFile("/etc/tmpfiles.d/systemd-resolve.conf", []byte(preserveConf), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func hasAlternativeDNSManager(tree *Tree) bool {
	for _, rel := range []string{
		"usr/lib/systemd/system/NetworkManager.service",
		"lib/systemd/system/NetworkManager.service",
		"usr/lib/systemd/system/dhcpcd.service",
		"lib/systemd/system/dhcpcd.service",
		"etc/network/interfaces",
	} {
		if _, ok := tree.Nodes[rel]; ok {
			return true
		}
	}
	return false
}

func injectOpenRCDefaults(tree *Tree, console string) error {
	inittab := fmt.Sprintf(
		"# Managed by dqd-builder v2\n"+
			"::sysinit:/sbin/openrc sysinit\n"+
			"::sysinit:/sbin/openrc boot\n"+
			"::wait:/sbin/openrc default\n"+
			"%s::respawn:/sbin/getty -L %s 115200 vt100\n"+
			"::ctrlaltdel:/sbin/reboot\n"+
			"::shutdown:/sbin/openrc shutdown\n",
		console, console,
	)
	if err := tree.PutFile("/etc/inittab", []byte(inittab), 0o644); err != nil {
		return err
	}

	ifaces := "auto lo\niface lo inet loopback\n\nauto eth0\niface eth0 inet dhcp\n"
	if err := tree.PutFile("/etc/network/interfaces", []byte(ifaces), 0o644); err != nil {
		return err
	}

	// Enable core OpenRC services when their init.d scripts exist.
	runlevelLinks := []struct {
		script   string
		runlevel string
	}{
		{"devfs", "sysinit"},
		{"dmesg", "sysinit"},
		{"mdev", "sysinit"},
		{"hwdrivers", "sysinit"},
		{"modules", "boot"},
		{"hostname", "boot"},
		{"bootmisc", "boot"},
		{"networking", "boot"},
		{"sshd", "default"},
	}
	for _, svc := range runlevelLinks {
		if _, ok := tree.Nodes["etc/init.d/"+svc.script]; ok {
			link := fmt.Sprintf("/etc/runlevels/%s/%s", svc.runlevel, svc.script)
			if err := tree.PutSymlink(link, "/etc/init.d/"+svc.script); err != nil {
				return err
			}
		}
	}
	return nil
}

// injectUpstartDefaults configures Upstart-based guest rootfses purely from
// characteristic files (no distro/version hardcoding): restores dpkg-diverted
// /sbin/initctl.distrib, installs a serial console getty job, configures DHCP
// on eth0 via /etc/network/interfaces, and removes container sshd disable flags.
func injectUpstartDefaults(tree *Tree, console string) error {
	// Container base images divert /sbin/initctl -> /sbin/initctl.distrib and
	// replace /sbin/initctl with a no-op stub; restore the real binary for VM boot.
	if _, hasDistrib := tree.Nodes["sbin/initctl.distrib"]; hasDistrib {
		tree.RestoreFileFrom("/sbin/initctl", "/sbin/initctl.distrib")
	}

	ttyConf := fmt.Sprintf(
		"# Managed by dqd-builder v2\n"+
			"start on stopped rc or RUNLEVEL=[2345]\n"+
			"stop on runlevel [!2345]\n\n"+
			"respawn\n"+
			"exec /sbin/getty -L 115200 %s vt102\n",
		console,
	)
	if err := tree.PutFile(fmt.Sprintf("/etc/init/%s.conf", console), []byte(ttyConf), 0o644); err != nil {
		return err
	}

	ifaces := "# Managed by dqd-builder v2\nauto lo\niface lo inet loopback\n\nauto eth0\nallow-hotplug eth0\niface eth0 inet dhcp\n"
	if err := tree.PutFile("/etc/network/interfaces", []byte(ifaces), 0o644); err != nil {
		return err
	}

	// Ensure Upstart ssh job is not suppressed by container masks.
	tree.StripPath("/etc/ssh/sshd_not_to_be_run")
	tree.StripPath("/etc/init/ssh.override")
	return nil
}
