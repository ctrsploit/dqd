package spec

import (
	"strings"
	"testing"
)

func TestValidateCompatibilitySuccess(t *testing.T) {
	t.Run("same_kernel_layered_erofs", func(t *testing.T) {
		if err := ValidateCompatibility(validLayeredManifest(), validModernKernelMeta()); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("hot_swap_different_kernel_version_compatible", func(t *testing.T) {
		m := validLayeredManifest()
		k := validMonolithicKernelMeta() // 6.12.0-custom-kasan != 6.8.0-79-generic
		if err := ValidateCompatibility(m, k); err != nil {
			t.Fatalf("expected hot-swapped compatible kernel to pass, got: %v", err)
		}
	})

	t.Run("legacy_3.2_single_ext4", func(t *testing.T) {
		m := validSingleExt4Manifest()
		m.Arch = ArchAMD64
		if err := ValidateCompatibility(m, validLegacy32KernelMeta()); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

func TestValidateCompatibilityErrors(t *testing.T) {
	cases := []struct {
		name    string
		setup   func() (*VMManifest, *KernelMeta)
		wantErr string
	}{
		{
			name: "arch_mismatch",
			setup: func() (*VMManifest, *KernelMeta) {
				m := validLayeredManifest()
				k := validModernKernelMeta()
				k.Arch = ArchARM64
				return m, k
			},
			wantErr: "architecture mismatch",
		},
		{
			name: "layered_erofs_on_legacy_3.2_kernel",
			setup: func() (*VMManifest, *KernelMeta) {
				return validLayeredManifest(), validLegacy32KernelMeta()
			},
			wantErr: "overlayfs=true",
		},
		{
			name: "erofs_layer_on_squashfs_only_kernel",
			setup: func() (*VMManifest, *KernelMeta) {
				m := validLayeredManifest()
				k := validModernKernelMeta()
				k.Capabilities.FS.EROFS = false
				k.Capabilities.FS.EROFSProfile = ""
				k.Artifacts.ModulesFormat = FormatSquashFS
				return m, k
			},
			wantErr: "capabilities.fs.erofs is false",
		},
		{
			name: "squashfs_layer_on_erofs_only_kernel",
			setup: func() (*VMManifest, *KernelMeta) {
				m := validLayeredManifest()
				m.RootfsLayers[0].Format = FormatSquashFS
				return m, validMonolithicKernelMeta()
			},
			wantErr: "capabilities.fs.squashfs is false",
		},
		{
			name: "single_ext4_on_kernel_without_ext4",
			setup: func() (*VMManifest, *KernelMeta) {
				m := validSingleExt4Manifest()
				m.Arch = ArchAMD64
				k := validMonolithicKernelMeta()
				k.Capabilities.FS.Ext4 = false
				return m, k
			},
			wantErr: "capabilities.fs.ext4=true",
		},
		{
			name: "layered_on_kernel_without_ext4_for_rw_disk",
			setup: func() (*VMManifest, *KernelMeta) {
				m := validLayeredManifest()
				k := validMonolithicKernelMeta()
				k.Capabilities.FS.Ext4 = false
				return m, k
			},
			wantErr: "capabilities.fs.ext4=true",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, k := tc.setup()
			err := ValidateCompatibility(m, k)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}
