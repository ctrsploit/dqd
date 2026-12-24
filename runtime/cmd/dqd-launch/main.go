//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"

	"github.com/ctrsploit/dqd/runtime/internal/agentbridge"
	"github.com/ctrsploit/dqd/runtime/internal/qemu"
)

const (
	defaultManifestPath = "/dqd/vm-manifest.json"
	legacyStartScript   = "/start.sh"
)

func main() {
	manifestPath := os.Getenv("DQD_MANIFEST")
	explicitManifest := manifestPath != ""
	extraArgs := os.Args[1:]

	// Support optional --manifest <path> prefix for host/local testing while
	// keeping transparent arg forwarding to /start.sh or QEMU.
	if len(extraArgs) >= 2 && extraArgs[0] == "--manifest" {
		manifestPath = extraArgs[1]
		explicitManifest = true
		extraArgs = extraArgs[2:]
	} else if len(extraArgs) >= 1 && strings.HasPrefix(extraArgs[0], "--manifest=") {
		manifestPath = strings.TrimPrefix(extraArgs[0], "--manifest=")
		explicitManifest = true
		extraArgs = extraArgs[1:]
	}

	if !explicitManifest {
		manifestPath = defaultManifestPath
	}

	// Dual-track v1 compatibility: if /dqd/vm-manifest.json does not exist and
	// caller did not explicitly request a manifest, exec legacy /start.sh directly.
	if _, err := os.Stat(manifestPath); os.IsNotExist(err) && !explicitManifest {
		fallback := os.Getenv("DQD_LEGACY_START")
		if fallback == "" {
			fallback = legacyStartScript
		}
		argv := append([]string{fallback}, extraArgs...)
		if err := syscall.Exec(fallback, argv, os.Environ()); err != nil {
			fmt.Fprintf(os.Stderr, "dqd-launch: exec legacy %s: %v\n", fallback, err)
			os.Exit(1)
		}
		return
	}

	cfg := qemu.LaunchConfig{
		ManifestPath:   manifestPath,
		WorkDir:        envOr("DQD_WORKDIR", "/tmp/dqd-run"),
		InitramfsDir:   os.Getenv("DQD_INITRAMFS_DIR"),
		KernelDirOvr:   os.Getenv("DQD_KERNEL_DIR"),
		AppendCmd:      os.Getenv("DQD_APPEND_CMDLINE"),
		ResetRW:        os.Getenv("DQD_RESET") == "1",
		EnableGDB:      os.Getenv("DQD_GDB") == "1",
		GDBWait:        os.Getenv("DQD_GDB_WAIT") == "1",
		VerifyHashes:   os.Getenv("DQD_SKIP_VERIFY") != "1",
		SMP:            os.Getenv("QEMU_SMP"),
		Memory:         os.Getenv("QEMU_MEM"),
		SSHHostPort:    envOr("QEMU_SSH_HOST_PORT", "22"),
		QemuNet:        os.Getenv("QEMU_NET"),
		QemuDHCPStart:  os.Getenv("QEMU_DHCPSTART"),
		QemuHostFwd:    os.Getenv("QEMU_HOSTFWD"),
		QemuMacAddr0:   os.Getenv("QEMU_MAC_ADDR_0"),
		QemuDualNet:    os.Getenv("QEMU_DUAL_NET") != "",
		QemuSocketList: os.Getenv("QEMU_SOCKET_LISTEN"),
		QemuSocketConn: os.Getenv("QEMU_SOCKET_CONNECT"),
		QemuMacAddr1:   os.Getenv("QEMU_MAC_ADDR_1"),
		QemuSocketIP:   os.Getenv("QEMU_SOCKET_IP"),
		DisableKVM:     os.Getenv("DQD_NO_KVM") == "1",
		DisableAgent:   os.Getenv("DQD_NO_AGENT") == "1",
		AgentToken:     os.Getenv("DQD_AGENT_TOKEN"),
		ExtraQEMUArgs:  extraArgs,
	}

	prep, err := qemu.Prepare(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dqd-launch: %v\n", err)
		os.Exit(1)
	}

	binPath, err := exec.LookPath(prep.Binary)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dqd-launch: %s not found in PATH: %v\n", prep.Binary, err)
		os.Exit(1)
	}

	if os.Getenv("DQD_DRY_RUN") == "1" {
		fmt.Println(prep.FormatCommandLine())
		return
	}

	// Fast path when dqd-agent is disabled: exec QEMU directly (zero supervisor overhead).
	if !prep.AgentEnabled {
		argv := append([]string{binPath}, prep.Args...)
		if err := syscall.Exec(binPath, argv, os.Environ()); err != nil {
			fmt.Fprintf(os.Stderr, "dqd-launch: exec %s: %v\n", binPath, err)
			os.Exit(1)
		}
		return
	}

	// Supervised mode: run virtio-serial <-> TCP agent bridge alongside QEMU child.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bridge, err := agentbridge.Start(ctx, prep.AgentSocket, fmt.Sprintf(":%d", prep.AgentTCPPort), cfg.AgentToken)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dqd-launch: warn: agent bridge disabled: %v\n", err)
	} else {
		defer bridge.Close()
	}

	cmd := exec.Command(binPath, prep.Args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "dqd-launch: start %s: %v\n", binPath, err)
		os.Exit(1)
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		for sig := range sigCh {
			if cmd.Process != nil {
				_ = cmd.Process.Signal(sig)
			}
		}
	}()

	waitErr := cmd.Wait()
	signal.Stop(sigCh)
	close(sigCh)
	cancel()

	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			os.Exit(ee.ExitCode())
		}
		fmt.Fprintf(os.Stderr, "dqd-launch: %s failed: %v\n", binPath, waitErr)
		os.Exit(1)
	}
}

func envOr(k, fallback string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return fallback
}
