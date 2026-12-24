package profile

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	pkgNameRE = regexp.MustCompile(`^[a-zA-Z0-9._+:=${}-]+$`)
	envKeyRE  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func hasControlOrNewline(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

//go:embed profiles/*.json
var builtinFS embed.FS

// Profile declaratively describes an optional pre-build extension layer
// (FR-4.2) that turns a bare upstream container base image (e.g. ubuntu:24.04,
// quay.io/centos/centos:stream9) into a v2-ready base image without embedding
// distro package installation into the core offline builder.
type Profile struct {
	Name           string            `json:"name"`
	Description    string            `json:"description,omitempty"`
	BaseImage      string            `json:"base_image"`
	PackageManager string            `json:"package_manager"` // "apt", "dnf", "apk"
	Packages       []string          `json:"packages"`
	Env            map[string]string `json:"env,omitempty"`
	PreCommands    []string          `json:"pre_commands,omitempty"`
	PostCommands   []string          `json:"post_commands,omitempty"`
	Hostname       string            `json:"hostname,omitempty"`
}

// RenderOptions overrides fields when rendering a declarative pre-build Dockerfile.
type RenderOptions struct {
	BaseImage     string
	Hostname      string
	SSHPassword   string
	SSHPubKey     string
	ExtraPackages []string
}

// ListBuiltins returns the sorted names of all embedded pre-build profiles.
func ListBuiltins() ([]string, error) {
	entries, err := builtinFS.ReadDir("profiles")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		names = append(names, strings.TrimSuffix(e.Name(), ".json"))
	}
	sort.Strings(names)
	return names, nil
}

// Load loads a profile either by built-in name (e.g. "ubuntu", "centos-stream9")
// or from an explicit JSON file path on disk.
func Load(nameOrPath string) (*Profile, error) {
	nameOrPath = strings.TrimSpace(nameOrPath)
	if nameOrPath == "" {
		return nil, errors.New("profile name or path is required")
	}

	var raw []byte
	var err error
	if fi, serr := os.Stat(nameOrPath); serr == nil && !fi.IsDir() {
		raw, err = os.ReadFile(nameOrPath)
		if err != nil {
			return nil, fmt.Errorf("read profile %s: %w", nameOrPath, err)
		}
	} else {
		raw, err = builtinFS.ReadFile(filepath.ToSlash(filepath.Join("profiles", nameOrPath+".json")))
		if err != nil {
			names, _ := ListBuiltins()
			return nil, fmt.Errorf("unknown profile %q (available built-ins: %s)", nameOrPath, strings.Join(names, ", "))
		}
	}

	var p Profile
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("parse profile %q: %w", nameOrPath, err)
	}
	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("invalid profile %q: %w", nameOrPath, err)
	}
	return &p, nil
}

// Validate enforces structural invariants on p.
func (p *Profile) Validate() error {
	if strings.TrimSpace(p.Name) == "" || hasControlOrNewline(p.Name) {
		return errors.New("name is required and must not contain control characters")
	}
	if strings.TrimSpace(p.BaseImage) == "" || hasControlOrNewline(p.BaseImage) {
		return errors.New("base_image is required and must not contain control characters")
	}
	switch p.PackageManager {
	case "apt", "dnf", "apk":
	default:
		return fmt.Errorf("unsupported package_manager %q (expected apt, dnf, or apk)", p.PackageManager)
	}
	if len(p.Packages) == 0 {
		return errors.New("packages must not be empty")
	}
	for _, pkg := range p.Packages {
		if !pkgNameRE.MatchString(pkg) {
			return fmt.Errorf("invalid package name %q", pkg)
		}
	}
	for k, v := range p.Env {
		if !envKeyRE.MatchString(k) || hasControlOrNewline(v) {
			return fmt.Errorf("invalid env entry %q=%q", k, v)
		}
	}
	return nil
}

// RenderDockerfile renders a standalone, auditable Dockerfile that builds a
// v2-ready base OCI image from a bare upstream container image.
func RenderDockerfile(p *Profile, opts RenderOptions) (string, error) {
	if err := p.Validate(); err != nil {
		return "", err
	}

	baseImg := strings.TrimSpace(opts.BaseImage)
	if baseImg == "" {
		baseImg = p.BaseImage
	}
	hostname := strings.TrimSpace(opts.Hostname)
	if hostname == "" {
		hostname = p.Hostname
	}
	if hostname == "" {
		hostname = "dqd-" + p.Name
	}
	sshPassword := opts.SSHPassword
	if sshPassword == "" {
		sshPassword = "root"
	}
	for label, val := range map[string]string{
		"base_image":   baseImg,
		"hostname":     hostname,
		"ssh_password": sshPassword,
		"ssh_pubkey":   strings.TrimSpace(opts.SSHPubKey),
	} {
		if hasControlOrNewline(val) {
			return "", fmt.Errorf("%s must not contain newlines or control characters", label)
		}
	}

	pkgs := append([]string(nil), p.Packages...)
	for _, ep := range opts.ExtraPackages {
		ep = strings.TrimSpace(ep)
		if ep == "" {
			continue
		}
		if !pkgNameRE.MatchString(ep) {
			return "", fmt.Errorf("invalid extra package name %q", ep)
		}
		pkgs = append(pkgs, ep)
	}

	var sb strings.Builder
	sb.WriteString("# Generated by dqd-builder prebuild (declarative FR-4.2 profile: " + p.Name + ")\n")
	sb.WriteString("# Build this base image with `docker build`, then feed its OCI layout into\n")
	sb.WriteString("# `dqd-builder build` (--network=none, unprivileged, zero package-manager calls).\n")
	sb.WriteString("ARG BASE_IMAGE=" + baseImg + "\n")
	sb.WriteString("ARG HOSTNAME=" + hostname + "\n")
	sb.WriteString("ARG SSH_PASSWORD=" + sshPassword + "\n")
	if strings.TrimSpace(opts.SSHPubKey) != "" {
		sb.WriteString(fmt.Sprintf("ARG SSH_PUB_KEY=%q\n", strings.TrimSpace(opts.SSHPubKey)))
	} else {
		sb.WriteString("ARG SSH_PUB_KEY=\n")
	}
	sb.WriteString("\nFROM ${BASE_IMAGE}\n")
	sb.WriteString("ARG TARGETARCH=amd64\n")
	sb.WriteString("ARG HOSTNAME\n")
	sb.WriteString("ARG SSH_PASSWORD\n")
	sb.WriteString("ARG SSH_PUB_KEY\n")

	if len(p.Env) > 0 {
		keys := make([]string, 0, len(p.Env))
		for k := range p.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			sb.WriteString(fmt.Sprintf("ENV %s=%s\n", k, p.Env[k]))
		}
	}

	var steps []string
	steps = append(steps, p.PreCommands...)

	pkgList := strings.Join(pkgs, " ")
	switch p.PackageManager {
	case "apt":
		steps = append(steps,
			"apt-get update",
			"DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "+pkgList,
			"rm -rf /var/lib/apt/lists/*",
		)
	case "dnf":
		steps = append(steps,
			"dnf install -y --setopt=install_weak_deps=False "+pkgList,
			"dnf clean all",
			"rm -rf /var/cache/dnf",
		)
	case "apk":
		steps = append(steps,
			"apk add --no-cache "+pkgList,
		)
	}

	steps = append(steps, p.PostCommands...)

	// Common declarative guest baseline: root password, optional SSH pubkey, hostname.
	steps = append(steps,
		"if command -v chpasswd >/dev/null 2>&1; then echo \"root:${SSH_PASSWORD}\" | chpasswd; fi",
		"mkdir -p /root/.ssh && chmod 700 /root/.ssh",
		"if [ -n \"${SSH_PUB_KEY}\" ]; then echo \"${SSH_PUB_KEY}\" > /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys; fi",
		"echo \"${HOSTNAME}\" > /etc/hostname",
	)

	sb.WriteString("\nRUN " + strings.Join(steps, " && \\\n    ") + "\n")
	return sb.String(), nil
}
