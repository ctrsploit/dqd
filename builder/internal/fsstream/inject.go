package fsstream

import (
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

// ApplyGuestDefaults performs declarative static configuration injection:
// removes container-only sentinels, writes clean /etc/fstab, hostname, hosts,
// serial console getty, basic DHCP networking, and root SSH authorized_keys.
func ApplyGuestDefaults(tree *Tree, layers []LayerOpener, cfg GuestInjectConfig) (GuestInitKind, string, error) {
	initKind, initPath := DetectGuestInit(tree)

	// Remove Docker container sentinels that block service startup inside a VM.
	tree.StripPath("/.dockerenv")
	tree.StripPath("/usr/sbin/policy-rc.d")

	// Write a minimal /etc/fstab so systemd/openrc never stalls waiting on stale
	// host block UUIDs; root and /lib/modules/<kver> are mounted by dqd-init.
	fstab := "# Managed by dqd-builder v2\n"
	if err := tree.PutFile("/etc/fstab", []byte(fstab), 0o644); err != nil {
		return "", "", err
	}

	hostname := strings.TrimSpace(cfg.Hostname)
	if hostname == "" {
		if _, hasHostname := tree.Nodes["etc/hostname"]; hasHostname {
			existing, err := tree.ReadFiles(layers, func(relPath string, _ *Node) bool {
				return relPath == "etc/hostname"
			})
			if err != nil {
				return "", "", fmt.Errorf("read existing /etc/hostname: %w", err)
			}
			hostname = strings.TrimSpace(string(existing["etc/hostname"]))
		}
	}
	if hostname == "" {
		hostname = "dqd-vm"
	}
	if err := tree.PutFile("/etc/hostname", []byte(hostname+"\n"), 0o644); err != nil {
		return "", "", err
	}
	hosts := fmt.Sprintf("127.0.0.1 localhost %s\n::1 localhost ip6-localhost ip6-loopback\n", hostname)
	if err := tree.PutFile("/etc/hosts", []byte(hosts), 0o644); err != nil {
		return "", "", err
	}

	if cfg.SSHAuthorizedKey != "" {
		if err := tree.PutDir("/root", 0o700); err != nil {
			return "", "", err
		}
		if err := tree.PutDir("/root/.ssh", 0o700); err != nil {
			return "", "", err
		}
		keyContent := strings.TrimSpace(cfg.SSHAuthorizedKey) + "\n"
		if err := tree.PutFile("/root/.ssh/authorized_keys", []byte(keyContent), 0o600); err != nil {
			return "", "", err
		}
		if err := configureSSHD(tree, layers); err != nil {
			return "", "", err
		}
	}

	console := cfg.Console
	if console == "" {
		console = "ttyS0"
	}

	switch initKind {
	case InitSystemd:
		if err := injectSystemdDefaults(tree, console); err != nil {
			return "", "", err
		}
	case InitOpenRC:
		if err := injectOpenRCDefaults(tree, console); err != nil {
			return "", "", err
		}
	}

	return initKind, initPath, nil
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

func injectSystemdDefaults(tree *Tree, console string) error {
	// Ensure serial console getty is enabled.
	serialUnit := "/lib/systemd/system/serial-getty@.service"
	if _, ok := tree.Nodes["usr/lib/systemd/system/serial-getty@.service"]; ok {
		serialUnit = "/usr/lib/systemd/system/serial-getty@.service"
	}
	wantSerial := fmt.Sprintf("/etc/systemd/system/getty.target.wants/serial-getty@%s.service", console)
	if err := tree.PutSymlink(wantSerial, serialUnit); err != nil {
		return err
	}

	// Configure DHCP on primary virtio NIC when systemd-networkd is present.
	if _, hasNetworkd := tree.Nodes["lib/systemd/system/systemd-networkd.service"]; hasNetworkd {
		if err := enableSystemdNetworkd(tree, "/lib/systemd/system/systemd-networkd.service"); err != nil {
			return err
		}
	} else if _, hasUsrNetworkd := tree.Nodes["usr/lib/systemd/system/systemd-networkd.service"]; hasUsrNetworkd {
		if err := enableSystemdNetworkd(tree, "/usr/lib/systemd/system/systemd-networkd.service"); err != nil {
			return err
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
				return err
			}
			break
		}
	}
	return nil
}

func enableSystemdNetworkd(tree *Tree, unitTarget string) error {
	const netConf = "[Match]\nName=eth0 en*\n\n[Network]\nDHCP=yes\n"
	if err := tree.PutFile("/etc/systemd/network/10-dqd-dhcp.network", []byte(netConf), 0o644); err != nil {
		return err
	}
	return tree.PutSymlink("/etc/systemd/system/multi-user.target.wants/systemd-networkd.service", unitTarget)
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
