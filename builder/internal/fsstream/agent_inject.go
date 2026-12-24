package fsstream

import (
	"encoding/json"
	"fmt"
)

type guestAgentConfigFile struct {
	PortName    string   `json:"port_name"`
	ReadyProbes []string `json:"ready_probes"`
}

// InjectGuestAgent writes the static dqd-agent binary, its declarative JSON
// config, and an enabled service unit matching initKind into tree.
func InjectGuestAgent(tree *Tree, initKind GuestInitKind, agentBin []byte, portName string, readyProbes []string) error {
	if len(agentBin) == 0 {
		return nil
	}
	if portName == "" {
		portName = "org.ctrsploit.dqd.agent"
	}
	if len(readyProbes) == 0 {
		readyProbes = []string{"tcp://127.0.0.1:22"}
	}

	if err := tree.PutFile("/usr/local/bin/dqd-agent", agentBin, 0o755); err != nil {
		return err
	}
	cfgBytes, err := json.MarshalIndent(guestAgentConfigFile{
		PortName:    portName,
		ReadyProbes: readyProbes,
	}, "", "  ")
	if err != nil {
		return err
	}
	if err := tree.PutFile("/etc/dqd-agent.json", append(cfgBytes, '\n'), 0o644); err != nil {
		return err
	}

	switch initKind {
	case InitOpenRC:
		const openrcScript = `#!/sbin/openrc-run
description="dqd guest virtio-serial agent"
command="/usr/local/bin/dqd-agent"
command_args="--config /etc/dqd-agent.json"
command_background="yes"
pidfile="/run/dqd-agent.pid"

depend() {
	need localmount
}
`
		if err := tree.PutFile("/etc/init.d/dqd-agent", []byte(openrcScript), 0o755); err != nil {
			return err
		}
		return tree.PutSymlink("/etc/runlevels/default/dqd-agent", "/etc/init.d/dqd-agent")

	case InitUpstart:
		const upstartConf = `# Managed by dqd-builder v2
description "dqd guest virtio-serial agent"
start on local-filesystems
stop on runlevel [!2345]
respawn
exec /usr/local/bin/dqd-agent --config /etc/dqd-agent.json
`
		return tree.PutFile("/etc/init/dqd-agent.conf", []byte(upstartConf), 0o644)

	default:
		// systemd (and generic fallback): drop in unit and enable in multi-user.target.
		const unit = `# Managed by dqd-builder v2
[Unit]
Description=dqd guest virtio-serial agent
After=local-fs.target

[Service]
Type=simple
ExecStart=/usr/local/bin/dqd-agent --config /etc/dqd-agent.json
Restart=always
RestartSec=1

[Install]
WantedBy=multi-user.target
`
		if err := tree.PutFile("/etc/systemd/system/dqd-agent.service", []byte(unit), 0o644); err != nil {
			return err
		}
		if err := tree.PutSymlink("/etc/systemd/system/multi-user.target.wants/dqd-agent.service", "/etc/systemd/system/dqd-agent.service"); err != nil {
			return fmt.Errorf("enable dqd-agent.service: %w", err)
		}
		return nil
	}
}
