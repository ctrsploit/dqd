package spec

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// KernelMeta is the v2.0 contract (kernel-meta.json) describing a standalone
// Kernel Bundle and the filesystem/virtio capabilities supported by that kernel.
type KernelMeta struct {
	SchemaVersion   string             `json:"schema_version"`
	Arch            Arch               `json:"arch"`
	Version         string             `json:"version"`
	KernelRelease   KernelRelease      `json:"kernel_release"`
	Artifacts       KernelArtifacts    `json:"artifacts"`
	Capabilities    KernelCapabilities `json:"capabilities"`
	CmdlineDefaults []string           `json:"cmdline_defaults,omitempty"`
	Debug           *KernelDebug       `json:"debug,omitempty"`
	Extensions      Extensions         `json:"extensions,omitempty"`
}

// KernelRelease holds structured major.minor.patch numbers for capability inference.
type KernelRelease struct {
	Major int `json:"major"`
	Minor int `json:"minor"`
	Patch int `json:"patch"`
}

// String formats KernelRelease as "<major>.<minor>.<patch>".
func (r KernelRelease) String() string {
	return fmt.Sprintf("%d.%d.%d", r.Major, r.Minor, r.Patch)
}

// AtLeast reports whether r is greater than or equal to major.minor.patch.
func (r KernelRelease) AtLeast(major, minor, patch int) bool {
	if r.Major != major {
		return r.Major > major
	}
	if r.Minor != minor {
		return r.Minor > minor
	}
	return r.Patch >= patch
}

// KernelArtifacts references files relative to the Kernel Bundle directory.
// BootModules (+ SHA256) and ModulesImg (+ SHA256 + ModulesFormat) are each
// optional as a group to support monolithic self-compiled kernels (CONFIG_MODULES=n).
type KernelArtifacts struct {
	Image             string     `json:"image"`
	ImageSHA256       string     `json:"image_sha256"`
	BootModules       string     `json:"boot_modules,omitempty"`
	BootModulesSHA256 string     `json:"boot_modules_sha256,omitempty"`
	ModulesImg        string     `json:"modules_img,omitempty"`
	ModulesImgSHA256  string     `json:"modules_img_sha256,omitempty"`
	ModulesFormat     DiskFormat `json:"modules_format,omitempty"`
}

// KernelCapabilities declares guest filesystem and virtio feature support.
type KernelCapabilities struct {
	FS     FSCapabilities     `json:"fs"`
	Virtio VirtioCapabilities `json:"virtio"`
}

// FSCapabilities drives automatic storage format and ext4 feature selection.
type FSCapabilities struct {
	EROFS               bool     `json:"erofs"`
	EROFSProfile        string   `json:"erofs_profile,omitempty"`
	SquashFS            bool     `json:"squashfs"`
	SquashFSComp        []string `json:"squashfs_comp,omitempty"`
	OverlayFS           bool     `json:"overlayfs"`
	Ext4                bool     `json:"ext4"`
	Ext4DisableFeatures []string `json:"ext4_disable_features,omitempty"`
}

// VirtioCapabilities declares guest virtio transport support.
type VirtioCapabilities struct {
	Blk    bool `json:"blk"`
	Serial bool `json:"serial"`
	Vsock  bool `json:"vsock"`
}

// KernelDebug describes optional kernel debugging assets inside the bundle.
type KernelDebug struct {
	Vmlinux       string `json:"vmlinux,omitempty"`
	VmlinuxSHA256 string `json:"vmlinux_sha256,omitempty"`
	Config        string `json:"config,omitempty"`
}

var validSquashFSComp = map[string]struct{}{
	"gzip": {},
	"lz4":  {},
	"lzo":  {},
	"xz":   {},
	"zstd": {},
}

// ParseKernelMeta unmarshals and validates a kernel-meta.json payload.
// Unknown fields are intentionally ignored to preserve v2.x forward compatibility.
func ParseKernelMeta(data []byte) (*KernelMeta, error) {
	var k KernelMeta
	if err := json.Unmarshal(data, &k); err != nil {
		return nil, fmt.Errorf("parse kernel-meta.json: %w", err)
	}
	if err := ValidateKernelMeta(&k); err != nil {
		return nil, err
	}
	return &k, nil
}

// MarshalKernelMeta validates k and encodes it as deterministic indented JSON.
func MarshalKernelMeta(k *KernelMeta) ([]byte, error) {
	if err := ValidateKernelMeta(k); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(k, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// ValidateKernelMeta checks all v2.0 invariants on k.
func ValidateKernelMeta(k *KernelMeta) error {
	if k == nil {
		return errors.New("kernel meta is nil")
	}

	var errs []error
	addErr := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}

	addErr(ValidateSchemaVersion(k.SchemaVersion))

	if !k.Arch.valid() {
		addErr(fmt.Errorf("arch must be one of [amd64, arm64], got %q", k.Arch))
	}
	if strings.TrimSpace(k.Version) == "" {
		addErr(errors.New("version is required"))
	} else if hasControlChars(k.Version) {
		addErr(fmt.Errorf("version must not contain control characters, got %q", k.Version))
	}
	if k.KernelRelease.Major < 2 || k.KernelRelease.Minor < 0 || k.KernelRelease.Patch < 0 {
		addErr(fmt.Errorf("kernel_release invalid: %s (major must be >= 2, minor/patch >= 0)",
			k.KernelRelease.String()))
	}

	// Required kernel image artifact
	addErr(validateRelPath("artifacts.image", k.Artifacts.Image))
	addErr(validateSHA256("artifacts.image_sha256", k.Artifacts.ImageSHA256))

	// Optional boot_modules pair
	hasBootMods := k.Artifacts.BootModules != ""
	hasBootModsSHA := k.Artifacts.BootModulesSHA256 != ""
	if hasBootMods != hasBootModsSHA {
		addErr(errors.New("artifacts.boot_modules and artifacts.boot_modules_sha256 must be set together"))
	} else if hasBootMods {
		addErr(validateRelPath("artifacts.boot_modules", k.Artifacts.BootModules))
		addErr(validateSHA256("artifacts.boot_modules_sha256", k.Artifacts.BootModulesSHA256))
	}

	// Optional modules_img trio
	hasModsImg := k.Artifacts.ModulesImg != ""
	hasModsImgSHA := k.Artifacts.ModulesImgSHA256 != ""
	hasModsFmt := k.Artifacts.ModulesFormat != ""
	if hasModsImg || hasModsImgSHA || hasModsFmt {
		if !hasModsImg || !hasModsImgSHA || !hasModsFmt {
			addErr(errors.New("artifacts.modules_img, artifacts.modules_img_sha256, and artifacts.modules_format must be set together"))
		} else {
			addErr(validateRelPath("artifacts.modules_img", k.Artifacts.ModulesImg))
			addErr(validateSHA256("artifacts.modules_img_sha256", k.Artifacts.ModulesImgSHA256))
			switch k.Artifacts.ModulesFormat {
			case FormatEROFS:
				if !k.Capabilities.FS.EROFS {
					addErr(errors.New("artifacts.modules_format is erofs but capabilities.fs.erofs is false"))
				}
			case FormatSquashFS:
				if !k.Capabilities.FS.SquashFS {
					addErr(errors.New("artifacts.modules_format is squashfs but capabilities.fs.squashfs is false"))
				}
			case FormatExt4:
				if !k.Capabilities.FS.Ext4 {
					addErr(errors.New("artifacts.modules_format is ext4 but capabilities.fs.ext4 is false"))
				}
			default:
				addErr(fmt.Errorf("artifacts.modules_format must be one of [erofs, squashfs, ext4], got %q", k.Artifacts.ModulesFormat))
			}
		}
	}

	// Filesystem capabilities
	fs := k.Capabilities.FS
	if !fs.EROFS && !fs.SquashFS && !fs.Ext4 {
		addErr(errors.New("capabilities.fs must enable at least one root filesystem (erofs, squashfs, or ext4)"))
	}
	if fs.EROFS {
		if strings.TrimSpace(fs.EROFSProfile) == "" {
			addErr(errors.New("capabilities.fs.erofs_profile is required when capabilities.fs.erofs is true"))
		} else if hasControlChars(fs.EROFSProfile) {
			addErr(fmt.Errorf("capabilities.fs.erofs_profile must not contain control characters, got %q", fs.EROFSProfile))
		}
	}
	if fs.SquashFS && len(fs.SquashFSComp) == 0 {
		addErr(errors.New("capabilities.fs.squashfs_comp must be non-empty when capabilities.fs.squashfs is true"))
	}
	for i, c := range fs.SquashFSComp {
		if _, ok := validSquashFSComp[c]; !ok {
			addErr(fmt.Errorf("capabilities.fs.squashfs_comp[%d] unsupported algorithm %q", i, c))
		}
	}
	addErr(validateExt4Features("capabilities.fs.ext4_disable_features", fs.Ext4DisableFeatures))

	// Virtio capabilities
	if !k.Capabilities.Virtio.Blk {
		addErr(errors.New("capabilities.virtio.blk must be true for dqd Direct Kernel Boot"))
	}

	// Default cmdline args
	addErr(validateCmdlineArgs("cmdline_defaults", k.CmdlineDefaults))

	// Optional debug assets
	if k.Debug != nil {
		hasVmlinux := k.Debug.Vmlinux != ""
		hasSHA := k.Debug.VmlinuxSHA256 != ""
		if hasVmlinux != hasSHA {
			addErr(errors.New("debug.vmlinux and debug.vmlinux_sha256 must be set together"))
		} else if hasVmlinux {
			addErr(validateRelPath("debug.vmlinux", k.Debug.Vmlinux))
			addErr(validateSHA256("debug.vmlinux_sha256", k.Debug.VmlinuxSHA256))
		}
		if k.Debug.Config != "" {
			addErr(validateRelPath("debug.config", k.Debug.Config))
		}
	}

	return errors.Join(errs...)
}
