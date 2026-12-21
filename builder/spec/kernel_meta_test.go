package spec

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func validModernKernelMeta() *KernelMeta {
	return &KernelMeta{
		SchemaVersion: CurrentSchemaVersion,
		Arch:          ArchAMD64,
		Version:       "6.8.0-79-generic",
		KernelRelease: KernelRelease{Major: 6, Minor: 8, Patch: 0},
		Artifacts: KernelArtifacts{
			Image:             "vmlinuz",
			ImageSHA256:       testSHA1,
			BootModules:       "boot-modules.cpio.gz",
			BootModulesSHA256: testSHA2,
			ModulesImg:        "modules.img",
			ModulesImgSHA256:  testSHA3,
			ModulesFormat:     FormatEROFS,
		},
		Capabilities: KernelCapabilities{
			FS: FSCapabilities{
				EROFS:        true,
				EROFSProfile: EROFSProfile54LZ4HC,
				SquashFS:     true,
				SquashFSComp: []string{"gzip", "lz4"},
				OverlayFS:    true,
				Ext4:         true,
			},
			Virtio: VirtioCapabilities{
				Blk:    true,
				Serial: true,
				Vsock:  true,
			},
		},
		CmdlineDefaults: []string{"net.ifnames=0"},
		Debug: &KernelDebug{
			Vmlinux:       "debug/vmlinux",
			VmlinuxSHA256: testSHA4,
			Config:        "debug/config",
		},
	}
}

func validLegacy32KernelMeta() *KernelMeta {
	return &KernelMeta{
		SchemaVersion: CurrentSchemaVersion,
		Arch:          ArchAMD64,
		Version:       "3.2.0-126-virtual",
		KernelRelease: KernelRelease{Major: 3, Minor: 2, Patch: 0},
		Artifacts: KernelArtifacts{
			Image:             "vmlinuz",
			ImageSHA256:       testSHA1,
			BootModules:       "boot-modules.cpio.gz",
			BootModulesSHA256: testSHA2,
			ModulesImg:        "modules.img",
			ModulesImgSHA256:  testSHA3,
			ModulesFormat:     FormatExt4,
		},
		Capabilities: KernelCapabilities{
			FS: FSCapabilities{
				EROFS:               false,
				SquashFS:            false,
				OverlayFS:           false,
				Ext4:                true,
				Ext4DisableFeatures: []string{"has_journal", "metadata_csum", "orphan_file", "64bit"},
			},
			Virtio: VirtioCapabilities{
				Blk:    true,
				Serial: true,
				Vsock:  false,
			},
		},
	}
}

func validMonolithicKernelMeta() *KernelMeta {
	return &KernelMeta{
		SchemaVersion: CurrentSchemaVersion,
		Arch:          ArchAMD64,
		Version:       "6.12.0-custom-kasan",
		KernelRelease: KernelRelease{Major: 6, Minor: 12, Patch: 0},
		Artifacts: KernelArtifacts{
			Image:       "bzImage",
			ImageSHA256: testSHA1,
		},
		Capabilities: KernelCapabilities{
			FS: FSCapabilities{
				EROFS:        true,
				EROFSProfile: EROFSProfile54LZ4,
				OverlayFS:    true,
				Ext4:         true,
			},
			Virtio: VirtioCapabilities{
				Blk:    true,
				Serial: true,
				Vsock:  false,
			},
		},
		CmdlineDefaults: []string{"nokaslr"},
		Debug: &KernelDebug{
			Vmlinux:       "debug/vmlinux",
			VmlinuxSHA256: testSHA4,
			Config:        "debug/.config",
		},
	}
}

func TestKernelMetaValidAndRoundTrip(t *testing.T) {
	cases := []struct {
		name string
		k    *KernelMeta
	}{
		{"modern_6.8_with_debug", validModernKernelMeta()},
		{"legacy_3.2_ext4_only", validLegacy32KernelMeta()},
		{"monolithic_no_modules", validMonolithicKernelMeta()},
		{"kernel_4.15_squashfs_arm64", func() *KernelMeta {
			k := validLegacy32KernelMeta()
			k.Arch = ArchARM64
			k.Version = "4.15.0-213-generic"
			k.KernelRelease = KernelRelease{Major: 4, Minor: 15, Patch: 0}
			k.Artifacts.Image = "Image"
			k.Artifacts.ModulesFormat = FormatSquashFS
			k.Capabilities.FS.SquashFS = true
			k.Capabilities.FS.SquashFSComp = []string{"gzip"}
			k.Capabilities.FS.OverlayFS = true
			return k
		}()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := MarshalKernelMeta(tc.k)
			if err != nil {
				t.Fatalf("MarshalKernelMeta failed: %v", err)
			}
			got, err := ParseKernelMeta(raw)
			if err != nil {
				t.Fatalf("ParseKernelMeta failed: %v", err)
			}
			if !reflect.DeepEqual(got, tc.k) {
				t.Fatalf("round-trip mismatch:\n got: %#v\nwant: %#v", got, tc.k)
			}
		})
	}
}

func TestKernelReleaseHelpers(t *testing.T) {
	r := KernelRelease{Major: 5, Minor: 15, Patch: 173}
	if r.String() != "5.15.173" {
		t.Fatalf("got %q, want 5.15.173", r.String())
	}
	if !r.AtLeast(5, 4, 0) || !r.AtLeast(5, 15, 173) || !r.AtLeast(4, 99, 0) {
		t.Fatalf("expected %s to satisfy lower/equal bounds", r)
	}
	if r.AtLeast(5, 15, 174) || r.AtLeast(5, 16, 0) || r.AtLeast(6, 0, 0) {
		t.Fatalf("expected %s not to satisfy higher bounds", r)
	}
}

func TestKernelMetaForwardCompatibility(t *testing.T) {
	base, err := MarshalKernelMeta(validModernKernelMeta())
	if err != nil {
		t.Fatalf("MarshalKernelMeta: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(base, &obj); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	obj["schema_version"] = "2.3"
	obj["future_btf_path"] = "debug/vmlinux.btf"
	obj["capabilities"].(map[string]any)["fs"].(map[string]any)["btrfs"] = true
	obj["extensions"] = map[string]any{
		"source_deb": "linux-image-6.8.0-79-generic",
	}

	raw, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	k, err := ParseKernelMeta(raw)
	if err != nil {
		t.Fatalf("expected v2.3 kernel-meta with unknown fields to pass, got: %v", err)
	}
	if k.SchemaVersion != "2.3" {
		t.Fatalf("got schema_version %q, want 2.3", k.SchemaVersion)
	}
	if _, ok := k.Extensions["source_deb"]; !ok {
		t.Fatalf("expected extensions[source_deb] to be preserved")
	}
}

func TestKernelMetaValidationErrors(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(k *KernelMeta)
		wantErr string
	}{
		{"missing_schema_version", func(k *KernelMeta) { k.SchemaVersion = "" }, "schema_version is required"},
		{"major_version_v1", func(k *KernelMeta) { k.SchemaVersion = "1.2" }, "unsupported schema_version"},
		{"major_version_v3", func(k *KernelMeta) { k.SchemaVersion = "3.0" }, "unsupported schema_version"},
		{"leading_zero_version", func(k *KernelMeta) { k.SchemaVersion = "2.00" }, "leading zeros"},
		{"invalid_arch", func(k *KernelMeta) { k.Arch = "s390x" }, "arch must be one of"},
		{"missing_version", func(k *KernelMeta) { k.Version = "" }, "version is required"},
		{"bad_kernel_release_major", func(k *KernelMeta) { k.KernelRelease.Major = 1 }, "kernel_release invalid"},
		{"bad_kernel_release_negative", func(k *KernelMeta) { k.KernelRelease.Minor = -1 }, "kernel_release invalid"},
		{"abs_artifact_image", func(k *KernelMeta) { k.Artifacts.Image = "/boot/vmlinuz" }, "must be a relative path"},
		{"traversal_artifact_boot_modules", func(k *KernelMeta) { k.Artifacts.BootModules = "../evil.cpio" }, "clean relative path"},
		{"dot_artifact_image", func(k *KernelMeta) { k.Artifacts.Image = "." }, "clean relative path"},
		{"boot_modules_without_sha", func(k *KernelMeta) { k.Artifacts.BootModulesSHA256 = "" }, "boot_modules and artifacts.boot_modules_sha256 must be set together"},
		{"boot_modules_sha_without_path", func(k *KernelMeta) { k.Artifacts.BootModules = "" }, "boot_modules and artifacts.boot_modules_sha256 must be set together"},
		{"modules_img_without_sha", func(k *KernelMeta) { k.Artifacts.ModulesImgSHA256 = "" }, "modules_img, artifacts.modules_img_sha256, and artifacts.modules_format must be set together"},
		{"modules_img_without_format", func(k *KernelMeta) { k.Artifacts.ModulesFormat = "" }, "modules_img, artifacts.modules_img_sha256, and artifacts.modules_format must be set together"},
		{"invalid_modules_format", func(k *KernelMeta) { k.Artifacts.ModulesFormat = FormatQCOW2 }, "artifacts.modules_format must be one of"},
		{"modules_format_erofs_capability_false", func(k *KernelMeta) {
			k.Capabilities.FS.EROFS = false
			k.Capabilities.FS.EROFSProfile = ""
			k.Artifacts.ModulesFormat = FormatEROFS
		}, "artifacts.modules_format is erofs but capabilities.fs.erofs is false"},
		{"modules_format_squashfs_capability_false", func(k *KernelMeta) {
			k.Capabilities.FS.SquashFS = false
			k.Capabilities.FS.SquashFSComp = nil
			k.Artifacts.ModulesFormat = FormatSquashFS
		}, "artifacts.modules_format is squashfs but capabilities.fs.squashfs is false"},
		{"modules_format_ext4_capability_false", func(k *KernelMeta) {
			k.Capabilities.FS.Ext4 = false
			k.Artifacts.ModulesFormat = FormatExt4
		}, "artifacts.modules_format is ext4 but capabilities.fs.ext4 is false"},
		{"no_root_fs_capable", func(k *KernelMeta) {
			k.Artifacts.ModulesImg = ""
			k.Artifacts.ModulesImgSHA256 = ""
			k.Artifacts.ModulesFormat = ""
			k.Capabilities.FS.EROFS = false
			k.Capabilities.FS.SquashFS = false
			k.Capabilities.FS.Ext4 = false
		}, "at least one root filesystem"},
		{"erofs_missing_profile", func(k *KernelMeta) { k.Capabilities.FS.EROFSProfile = "" }, "erofs_profile is required"},
		{"squashfs_missing_comp", func(k *KernelMeta) { k.Capabilities.FS.SquashFSComp = nil }, "squashfs_comp must be non-empty"},
		{"squashfs_invalid_comp", func(k *KernelMeta) { k.Capabilities.FS.SquashFSComp = []string{"brotli"} }, "unsupported algorithm"},
		{"invalid_ext4_feature", func(k *KernelMeta) { k.Capabilities.FS.Ext4DisableFeatures = []string{"bad feature"} }, "ext4_disable_features[0] must match"},
		{"virtio_blk_false", func(k *KernelMeta) { k.Capabilities.Virtio.Blk = false }, "capabilities.virtio.blk must be true"},
		{"cmdline_newline", func(k *KernelMeta) { k.CmdlineDefaults = []string{"quiet\n"} }, "cmdline_defaults[0] must not contain control characters"},
		{"debug_vmlinux_without_sha", func(k *KernelMeta) { k.Debug.VmlinuxSHA256 = "" }, "must be set together"},
		{"debug_sha_without_vmlinux", func(k *KernelMeta) { k.Debug.Vmlinux = "" }, "must be set together"},
		{"debug_abs_config", func(k *KernelMeta) { k.Debug.Config = "/etc/config" }, "debug.config must be a relative path"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			k := validModernKernelMeta()
			tc.mutate(k)
			err := ValidateKernelMeta(k)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestKernelMetaNilAndMalformedJSON(t *testing.T) {
	if err := ValidateKernelMeta(nil); err == nil {
		t.Fatal("expected error for nil kernel meta")
	}
	if _, err := ParseKernelMeta([]byte("not json")); err == nil {
		t.Fatal("expected error for malformed JSON")
	}
}
