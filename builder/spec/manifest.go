package spec

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Arch identifies the target VM CPU architecture.
type Arch string

const (
	ArchAMD64 Arch = "amd64"
	ArchARM64 Arch = "arm64"
)

func (a Arch) valid() bool {
	return a == ArchAMD64 || a == ArchARM64
}

// StorageMode determines how the root filesystem is assembled by micro-initramfs.
type StorageMode string

const (
	StorageModeLayeredOverlay StorageMode = "layered_overlay"
	StorageModeSingleExt4     StorageMode = "single_ext4"
)

func (m StorageMode) valid() bool {
	return m == StorageModeLayeredOverlay || m == StorageModeSingleExt4
}

// DiskFormat identifies a block image format produced by the builder.
type DiskFormat string

const (
	FormatEROFS    DiskFormat = "erofs"
	FormatSquashFS DiskFormat = "squashfs"
	FormatExt4     DiskFormat = "ext4"
	FormatQCOW2    DiskFormat = "qcow2"
)

// DataMountMode selects empty vs pre-populated (seeded) runtime data disk behavior.
type DataMountMode string

const (
	DataMountEmpty  DataMountMode = "empty"
	DataMountSeeded DataMountMode = "seeded"
)

// Extensions holds optional, unvalidated extension objects for forward compatibility.
type Extensions map[string]json.RawMessage

// VMManifest is the Core v2.0 contract (vm-manifest.json) shared between
// builder, runtime launcher, micro-initramfs, and CLI.
//
// Artifact paths (kernel.dir, initramfs.path, rootfs_layers[].path,
// data_mounts[].base_image) are relative to the directory containing
// vm-manifest.json so that built bundles remain relocatable across host
// directories and container /dqd/ layouts.
//
// Forward compatibility applies to read-only consumers: unknown fields outside
// Extensions are accepted by ParseManifest but not preserved by MarshalManifest.
type VMManifest struct {
	SchemaVersion string        `json:"schema_version"`
	Arch          Arch          `json:"arch"`
	StorageMode   StorageMode   `json:"storage_mode"`
	Kernel        KernelRef     `json:"kernel"`
	Initramfs     *InitramfsRef `json:"initramfs,omitempty"`
	RootfsLayers  []RootfsLayer `json:"rootfs_layers"`
	RWDisk        RWDisk        `json:"rw_disk"`
	DataMounts    []DataMount   `json:"data_mounts,omitempty"`
	Guest         GuestSpec     `json:"guest"`
	Provenance    Provenance    `json:"provenance"`
	Extensions    Extensions    `json:"extensions,omitempty"`
}

// KernelRef points to the Kernel Bundle directory relative to vm-manifest.json.
type KernelRef struct {
	Version      string   `json:"version"`
	Dir          string   `json:"dir"`
	MetaSHA256   string   `json:"meta_sha256"`
	CmdlineExtra []string `json:"cmdline_extra,omitempty"`
}

// InitramfsRef optionally pins a specific micro-initramfs archive relative to
// vm-manifest.json. When omitted, dqd-launch uses the runtime image's built-in
// micro-initramfs for the target architecture.
type InitramfsRef struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// RootfsLayer describes one logical rootfs block image in bottom-to-top order.
type RootfsLayer struct {
	ID        string     `json:"id"`
	Serial    string     `json:"serial,omitempty"`
	Path      string     `json:"path"`
	Format    DiskFormat `json:"format"`
	SizeBytes int64      `json:"size_bytes"`
	SHA256    string     `json:"sha256"`
}

// RWDisk describes the sparse writable disk attached as dqd-root-rw.
type RWDisk struct {
	Serial              string     `json:"serial"`
	SizeMB              int64      `json:"size_mb"`
	Format              DiskFormat `json:"format"`
	Ext4DisableFeatures []string   `json:"ext4_disable_features,omitempty"`
}

// DataMount describes a non-overlay real ext4 mountpoint (e.g. /var/lib/docker).
type DataMount struct {
	ID         string        `json:"id"`
	Mountpoint string        `json:"mountpoint"`
	Mode       DataMountMode `json:"mode"`
	Serial     string        `json:"serial,omitempty"`
	BaseImage  string        `json:"base_image,omitempty"`
	BaseFormat DiskFormat    `json:"base_format,omitempty"`
	BaseSHA256 string        `json:"base_sha256,omitempty"`
}

// GuestAgentTransport identifies the host<->guest communication transport for dqd-agent.
type GuestAgentTransport string

const (
	AgentTransportVirtioSerial GuestAgentTransport = "virtio-serial"
	DefaultAgentPortName                           = "org.ctrsploit.dqd.agent"
	DefaultAgentTCPPort                            = 2222
)

// GuestAgentSpec configures the optional zero-dependency static dqd-agent.
type GuestAgentSpec struct {
	Enabled   bool                `json:"enabled"`
	Transport GuestAgentTransport `json:"transport,omitempty"`
	PortName  string              `json:"port_name,omitempty"`
	TCPPort   int                 `json:"tcp_port,omitempty"`
}

// GuestSpec describes how the guest OS boots and signals readiness.
type GuestSpec struct {
	Init        string          `json:"init"`
	Console     string          `json:"console"`
	SSHPort     int             `json:"ssh_port"`
	ReadyProbes []string        `json:"ready_probes,omitempty"`
	Agent       *GuestAgentSpec `json:"agent,omitempty"`
}

// Provenance records build inputs and explicit build-time filesystem mutations.
type Provenance struct {
	SourceImageDigest string   `json:"source_image_digest"`
	ParentDiffIDs     []string `json:"parent_diff_ids,omitempty"`
	InjectedPaths     []string `json:"injected_paths,omitempty"`
	StrippedPaths     []string `json:"stripped_paths,omitempty"`
}

// ParseManifest unmarshals and validates a vm-manifest.json payload.
// Unknown fields are intentionally ignored to preserve v2.x forward compatibility.
func ParseManifest(data []byte) (*VMManifest, error) {
	var m VMManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse vm-manifest.json: %w", err)
	}
	if err := ValidateManifest(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

// MarshalManifest validates m and encodes it as deterministic indented JSON.
func MarshalManifest(m *VMManifest) ([]byte, error) {
	if err := ValidateManifest(m); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// ValidateManifest checks all Core v2.0 invariants on m.
func ValidateManifest(m *VMManifest) error {
	if m == nil {
		return errors.New("manifest is nil")
	}

	var errs []error
	addErr := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}

	addErr(ValidateSchemaVersion(m.SchemaVersion))

	if !m.Arch.valid() {
		addErr(fmt.Errorf("arch must be one of [amd64, arm64], got %q", m.Arch))
	}
	if !m.StorageMode.valid() {
		addErr(fmt.Errorf("storage_mode must be one of [layered_overlay, single_ext4], got %q", m.StorageMode))
	}

	// Kernel reference
	if strings.TrimSpace(m.Kernel.Version) == "" {
		addErr(errors.New("kernel.version is required"))
	} else if hasControlChars(m.Kernel.Version) {
		addErr(fmt.Errorf("kernel.version must not contain control characters, got %q", m.Kernel.Version))
	}
	addErr(validateRelPath("kernel.dir", m.Kernel.Dir))
	addErr(validateSHA256("kernel.meta_sha256", m.Kernel.MetaSHA256))
	addErr(validateCmdlineArgs("kernel.cmdline_extra", m.Kernel.CmdlineExtra))

	// Optional initramfs pin
	if m.Initramfs != nil {
		addErr(validateRelPath("initramfs.path", m.Initramfs.Path))
		addErr(validateSHA256("initramfs.sha256", m.Initramfs.SHA256))
	}

	// Rootfs layers
	switch m.StorageMode {
	case StorageModeLayeredOverlay:
		if len(m.RootfsLayers) == 0 {
			addErr(errors.New("rootfs_layers must contain at least 1 entry when storage_mode is layered_overlay"))
		} else if len(m.RootfsLayers) > MaxRootfsLayers {
			addErr(fmt.Errorf("rootfs_layers supports at most %d entries, got %d", MaxRootfsLayers, len(m.RootfsLayers)))
		}
		seenID := make(map[string]struct{}, len(m.RootfsLayers))
		for i, l := range m.RootfsLayers {
			prefix := fmt.Sprintf("rootfs_layers[%d]", i)
			if err := validateIdentifier(prefix+".id", l.ID); err != nil {
				addErr(err)
			} else if _, dup := seenID[l.ID]; dup {
				addErr(fmt.Errorf("%s.id %q is duplicated", prefix, l.ID))
			} else {
				seenID[l.ID] = struct{}{}
			}
			wantSerial := LayerSerial(i)
			if !layerSerialPattern.MatchString(l.Serial) || l.Serial != wantSerial {
				addErr(fmt.Errorf("%s.serial must be %q (matching bottom-to-top layer order), got %q", prefix, wantSerial, l.Serial))
			}
			addErr(validateRelPath(prefix+".path", l.Path))
			if l.Format != FormatEROFS && l.Format != FormatSquashFS {
				addErr(fmt.Errorf("%s.format must be erofs or squashfs for layered_overlay, got %q", prefix, l.Format))
			}
			if l.SizeBytes <= 0 {
				addErr(fmt.Errorf("%s.size_bytes must be > 0, got %d", prefix, l.SizeBytes))
			}
			addErr(validateSHA256(prefix+".sha256", l.SHA256))
		}
	case StorageModeSingleExt4:
		if len(m.RootfsLayers) != 1 {
			addErr(fmt.Errorf("rootfs_layers must contain exactly 1 entry when storage_mode is single_ext4, got %d", len(m.RootfsLayers)))
		} else {
			l := m.RootfsLayers[0]
			addErr(validateIdentifier("rootfs_layers[0].id", l.ID))
			if l.Serial != "" {
				addErr(fmt.Errorf("rootfs_layers[0].serial must be empty for single_ext4 (attached disk uses rw_disk.serial %q), got %q", RWDiskSerial, l.Serial))
			}
			addErr(validateRelPath("rootfs_layers[0].path", l.Path))
			if l.Format != FormatExt4 && l.Format != FormatQCOW2 {
				addErr(fmt.Errorf("rootfs_layers[0].format must be ext4 or qcow2 for single_ext4, got %q", l.Format))
			}
			if l.SizeBytes <= 0 {
				addErr(fmt.Errorf("rootfs_layers[0].size_bytes must be > 0, got %d", l.SizeBytes))
			}
			addErr(validateSHA256("rootfs_layers[0].sha256", l.SHA256))
		}
	}

	// Writable disk
	if m.RWDisk.Serial != RWDiskSerial {
		addErr(fmt.Errorf("rw_disk.serial must be %q, got %q", RWDiskSerial, m.RWDisk.Serial))
	}
	if m.RWDisk.SizeMB <= 0 {
		addErr(fmt.Errorf("rw_disk.size_mb must be > 0, got %d", m.RWDisk.SizeMB))
	}
	if m.RWDisk.Format != FormatQCOW2 && m.RWDisk.Format != FormatExt4 {
		addErr(fmt.Errorf("rw_disk.format must be qcow2 or ext4, got %q", m.RWDisk.Format))
	}
	addErr(validateExt4Features("rw_disk.ext4_disable_features", m.RWDisk.Ext4DisableFeatures))

	// Data mounts
	seenDataID := make(map[string]struct{}, len(m.DataMounts))
	seenMount := make(map[string]struct{}, len(m.DataMounts))
	seenDataSerial := make(map[string]struct{}, len(m.DataMounts))
	for i, dm := range m.DataMounts {
		prefix := fmt.Sprintf("data_mounts[%d]", i)
		if err := validateIdentifier(prefix+".id", dm.ID); err != nil {
			addErr(err)
		} else if _, dup := seenDataID[dm.ID]; dup {
			addErr(fmt.Errorf("%s.id %q is duplicated", prefix, dm.ID))
		} else {
			seenDataID[dm.ID] = struct{}{}
		}
		if err := validateAbsPath(prefix+".mountpoint", dm.Mountpoint); err != nil {
			addErr(err)
		} else if dm.Mountpoint == "/" {
			addErr(fmt.Errorf("%s.mountpoint must not be /", prefix))
		} else if _, dup := seenMount[dm.Mountpoint]; dup {
			addErr(fmt.Errorf("%s.mountpoint %q is duplicated", prefix, dm.Mountpoint))
		} else {
			seenMount[dm.Mountpoint] = struct{}{}
		}

		switch dm.Mode {
		case DataMountEmpty:
			if dm.Serial != "" || dm.BaseImage != "" || dm.BaseFormat != "" || dm.BaseSHA256 != "" {
				addErr(fmt.Errorf("%s with mode empty must not set serial, base_image, base_format, or base_sha256", prefix))
			}
		case DataMountSeeded:
			if !dataSerialPattern.MatchString(dm.Serial) {
				addErr(fmt.Errorf("%s.serial must match ^dqd-data-[0-9]{2}$, got %q", prefix, dm.Serial))
			} else if _, dup := seenDataSerial[dm.Serial]; dup {
				addErr(fmt.Errorf("%s.serial %q is duplicated", prefix, dm.Serial))
			} else {
				seenDataSerial[dm.Serial] = struct{}{}
			}
			addErr(validateRelPath(prefix+".base_image", dm.BaseImage))
			if dm.BaseFormat != FormatQCOW2 && dm.BaseFormat != FormatExt4 {
				addErr(fmt.Errorf("%s.base_format must be qcow2 or ext4 for seeded mode, got %q", prefix, dm.BaseFormat))
			}
			addErr(validateSHA256(prefix+".base_sha256", dm.BaseSHA256))
		default:
			addErr(fmt.Errorf("%s.mode must be empty or seeded, got %q", prefix, dm.Mode))
		}
	}

	// Guest spec
	addErr(validateAbsPath("guest.init", m.Guest.Init))
	if m.Guest.Console == "" {
		addErr(errors.New("guest.console is required"))
	} else if !consolePattern.MatchString(m.Guest.Console) {
		addErr(fmt.Errorf("guest.console contains invalid characters: %q", m.Guest.Console))
	}
	if m.Guest.SSHPort < 1 || m.Guest.SSHPort > 65535 {
		addErr(fmt.Errorf("guest.ssh_port must be in 1..65535, got %d", m.Guest.SSHPort))
	}
	addErr(validateCmdlineArgs("guest.ready_probes", m.Guest.ReadyProbes))
	if m.Guest.Agent != nil && m.Guest.Agent.Enabled {
		if m.Guest.Agent.Transport != "" && m.Guest.Agent.Transport != AgentTransportVirtioSerial {
			addErr(fmt.Errorf("guest.agent.transport must be %q, got %q", AgentTransportVirtioSerial, m.Guest.Agent.Transport))
		}
		if m.Guest.Agent.PortName != "" {
			addErr(validateIdentifier("guest.agent.port_name", m.Guest.Agent.PortName))
		}
		if m.Guest.Agent.TCPPort != 0 && (m.Guest.Agent.TCPPort < 1 || m.Guest.Agent.TCPPort > 65535) {
			addErr(fmt.Errorf("guest.agent.tcp_port must be in 1..65535, got %d", m.Guest.Agent.TCPPort))
		}
	}

	// Provenance
	addErr(validateSHA256("provenance.source_image_digest", m.Provenance.SourceImageDigest))
	for i, d := range m.Provenance.ParentDiffIDs {
		addErr(validateSHA256(fmt.Sprintf("provenance.parent_diff_ids[%d]", i), d))
	}
	for i, p := range m.Provenance.InjectedPaths {
		addErr(validateAbsPath(fmt.Sprintf("provenance.injected_paths[%d]", i), p))
	}
	for i, p := range m.Provenance.StrippedPaths {
		addErr(validateAbsPath(fmt.Sprintf("provenance.stripped_paths[%d]", i), p))
	}

	return errors.Join(errs...)
}
