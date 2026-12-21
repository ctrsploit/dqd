package spec

import (
	"errors"
	"fmt"
)

// ValidateCompatibility verifies that a VMManifest can be booted with a given
// KernelMeta. It is used both at build time and during runtime kernel hot-swap
// (DQD_KERNEL_DIR), so kernel.version is intentionally not required to match.
func ValidateCompatibility(m *VMManifest, k *KernelMeta) error {
	var errs []error
	if err := ValidateManifest(m); err != nil {
		errs = append(errs, fmt.Errorf("invalid manifest: %w", err))
	}
	if err := ValidateKernelMeta(k); err != nil {
		errs = append(errs, fmt.Errorf("invalid kernel meta: %w", err))
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	if m.Arch != k.Arch {
		errs = append(errs, fmt.Errorf("architecture mismatch: manifest requires %q but kernel is %q", m.Arch, k.Arch))
	}

	fs := k.Capabilities.FS
	switch m.StorageMode {
	case StorageModeLayeredOverlay:
		if !fs.OverlayFS {
			errs = append(errs, fmt.Errorf("storage_mode %q requires kernel capabilities.fs.overlayfs=true", m.StorageMode))
		}
		if !fs.Ext4 {
			errs = append(errs, fmt.Errorf("storage_mode %q requires kernel capabilities.fs.ext4=true for writable disk %q", m.StorageMode, m.RWDisk.Serial))
		}
		for i, l := range m.RootfsLayers {
			switch l.Format {
			case FormatEROFS:
				if !fs.EROFS {
					errs = append(errs, fmt.Errorf("rootfs_layers[%d] (%s) uses format erofs but kernel capabilities.fs.erofs is false", i, l.ID))
				}
			case FormatSquashFS:
				if !fs.SquashFS {
					errs = append(errs, fmt.Errorf("rootfs_layers[%d] (%s) uses format squashfs but kernel capabilities.fs.squashfs is false", i, l.ID))
				}
			}
		}
	case StorageModeSingleExt4:
		if !fs.Ext4 {
			errs = append(errs, fmt.Errorf("storage_mode %q requires kernel capabilities.fs.ext4=true", m.StorageMode))
		}
	}

	if len(m.DataMounts) > 0 && !fs.Ext4 {
		errs = append(errs, errors.New("data_mounts require kernel capabilities.fs.ext4=true"))
	}

	return errors.Join(errs...)
}
