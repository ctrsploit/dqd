package spec

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

const (
	testSHA1 = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testSHA2 = "sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	testSHA3 = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testSHA4 = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	testSHA5 = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

func validLayeredManifest() *VMManifest {
	return &VMManifest{
		SchemaVersion: CurrentSchemaVersion,
		Arch:          ArchAMD64,
		StorageMode:   StorageModeLayeredOverlay,
		Kernel: KernelRef{
			Version:      "6.8.0-79-generic",
			Dir:          "kernel/6.8.0-79-generic",
			MetaSHA256:   testSHA1,
			CmdlineExtra: []string{"net.ifnames=0"},
		},
		Initramfs: &InitramfsRef{
			Path:   "initramfs/micro-initramfs.amd64.cpio.gz",
			SHA256: testSHA2,
		},
		RootfsLayers: []RootfsLayer{
			{
				ID:        "00-ubuntu-24.04",
				Serial:    LayerSerial(0),
				Path:      "layers/00-0123456789ab.erofs",
				Format:    FormatEROFS,
				SizeBytes: 285212672,
				SHA256:    testSHA3,
			},
			{
				ID:        "01-runc-v1.5.2",
				Serial:    LayerSerial(1),
				Path:      "layers/01-fedcba987654.erofs",
				Format:    FormatEROFS,
				SizeBytes: 14680064,
				SHA256:    testSHA4,
			},
		},
		RWDisk: RWDisk{
			Serial: RWDiskSerial,
			SizeMB: 10240,
			Format: FormatQCOW2,
		},
		DataMounts: []DataMount{
			{
				ID:         "docker",
				Mountpoint: "/var/lib/docker",
				Mode:       DataMountEmpty,
			},
			{
				ID:         "containerd",
				Mountpoint: "/var/lib/containerd",
				Mode:       DataMountSeeded,
				Serial:     DataSerial(0),
				BaseImage:  "data/data-containerd.base.qcow2",
				BaseFormat: FormatQCOW2,
				BaseSHA256: testSHA5,
			},
		},
		Guest: GuestSpec{
			Init:        "/sbin/init",
			Console:     "ttyS0",
			SSHPort:     22,
			ReadyProbes: []string{"tcp://127.0.0.1:22"},
		},
		Provenance: Provenance{
			SourceImageDigest: testSHA1,
			ParentDiffIDs:     []string{testSHA2},
			InjectedPaths:     []string{"/etc/fstab", "/etc/hostname"},
			StrippedPaths:     []string{"/boot", "/lib/modules/6.8.0-79-generic"},
		},
	}
}

func validSingleExt4Manifest() *VMManifest {
	return &VMManifest{
		SchemaVersion: CurrentSchemaVersion,
		Arch:          ArchARM64,
		StorageMode:   StorageModeSingleExt4,
		Kernel: KernelRef{
			Version:    "3.13.0-170-generic",
			Dir:        "kernel/3.13.0-170-generic",
			MetaSHA256: testSHA1,
		},
		RootfsLayers: []RootfsLayer{
			{
				ID:        "00-ubuntu-14.04",
				Path:      "layers/00-ubuntu1404.qcow2",
				Format:    FormatQCOW2,
				SizeBytes: 512000000,
				SHA256:    testSHA3,
			},
		},
		RWDisk: RWDisk{
			Serial:              RWDiskSerial,
			SizeMB:              10240,
			Format:              FormatQCOW2,
			Ext4DisableFeatures: []string{"metadata_csum", "orphan_file"},
		},
		Guest: GuestSpec{
			Init:    "/sbin/init",
			Console: "ttyAMA0",
			SSHPort: 22,
		},
		Provenance: Provenance{
			SourceImageDigest: testSHA1,
		},
	}
}

func TestManifestValidAndRoundTrip(t *testing.T) {
	cases := []struct {
		name string
		m    *VMManifest
	}{
		{"layered_overlay_amd64_with_initramfs", validLayeredManifest()},
		{"layered_overlay_without_initramfs", func() *VMManifest {
			m := validLayeredManifest()
			m.Initramfs = nil
			return m
		}()},
		{"single_ext4_arm64", validSingleExt4Manifest()},
		{"single_ext4_raw_base", func() *VMManifest {
			m := validSingleExt4Manifest()
			m.RootfsLayers[0].Format = FormatExt4
			m.RootfsLayers[0].Path = "layers/00-ubuntu1404.ext4"
			return m
		}()},
		{"layered_squashfs_seeded_ext4", func() *VMManifest {
			m := validLayeredManifest()
			m.RootfsLayers = m.RootfsLayers[:1]
			m.RootfsLayers[0].Format = FormatSquashFS
			m.DataMounts[1].BaseFormat = FormatExt4
			m.DataMounts[1].BaseImage = "data/data-containerd.base.ext4"
			return m
		}()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := MarshalManifest(tc.m)
			if err != nil {
				t.Fatalf("MarshalManifest failed: %v", err)
			}
			got, err := ParseManifest(raw)
			if err != nil {
				t.Fatalf("ParseManifest failed: %v", err)
			}
			if !reflect.DeepEqual(got, tc.m) {
				t.Fatalf("round-trip mismatch:\n got: %#v\nwant: %#v", got, tc.m)
			}
		})
	}
}

func TestManifestForwardCompatibility(t *testing.T) {
	base, err := MarshalManifest(validLayeredManifest())
	if err != nil {
		t.Fatalf("MarshalManifest: %v", err)
	}

	var obj map[string]any
	if err := json.Unmarshal(base, &obj); err != nil {
		t.Fatalf("unmarshal map: %v", err)
	}
	// Future minor version + unknown top-level and nested fields + extensions slot.
	obj["schema_version"] = "2.7"
	obj["future_top_level_agent"] = map[string]any{
		"transport": "virtio-serial",
		"port":      2222,
	}
	obj["guest"].(map[string]any)["future_selinux_mode"] = "enforcing"
	obj["extensions"] = map[string]any{
		"ctrsploit.debug": map[string]any{"gdb_port": 1234},
	}

	raw, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("marshal forward-compat json: %v", err)
	}

	m, err := ParseManifest(raw)
	if err != nil {
		t.Fatalf("expected v2.7 manifest with unknown fields to pass, got error: %v", err)
	}
	if m.SchemaVersion != "2.7" {
		t.Fatalf("got schema_version %q, want 2.7", m.SchemaVersion)
	}
	if _, ok := m.Extensions["ctrsploit.debug"]; !ok {
		t.Fatalf("expected extensions[ctrsploit.debug] to be preserved")
	}
}

func TestManifestValidationErrors(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(m *VMManifest)
		wantErr string
	}{
		{"missing_schema_version", func(m *VMManifest) { m.SchemaVersion = "" }, "schema_version is required"},
		{"major_version_v1", func(m *VMManifest) { m.SchemaVersion = "1.0" }, "unsupported schema_version"},
		{"major_version_v3", func(m *VMManifest) { m.SchemaVersion = "3.0" }, "unsupported schema_version"},
		{"malformed_version_no_minor", func(m *VMManifest) { m.SchemaVersion = "2" }, "invalid schema_version"},
		{"malformed_version_semver", func(m *VMManifest) { m.SchemaVersion = "2.0.1" }, "invalid schema_version"},
		{"malformed_version_prefix", func(m *VMManifest) { m.SchemaVersion = "v2.0" }, "invalid schema_version"},
		{"malformed_version_leading_zero_major", func(m *VMManifest) { m.SchemaVersion = "02.0" }, "leading zeros"},
		{"malformed_version_leading_zero_minor", func(m *VMManifest) { m.SchemaVersion = "2.01" }, "leading zeros"},
		{"invalid_arch", func(m *VMManifest) { m.Arch = "riscv64" }, "arch must be one of"},
		{"missing_arch", func(m *VMManifest) { m.Arch = "" }, "arch must be one of"},
		{"invalid_storage_mode", func(m *VMManifest) { m.StorageMode = "virtiofs" }, "storage_mode must be one of"},
		{"missing_kernel_version", func(m *VMManifest) { m.Kernel.Version = "" }, "kernel.version is required"},
		{"abs_kernel_dir", func(m *VMManifest) { m.Kernel.Dir = "/dqd/kernel" }, "kernel.dir must be a relative path"},
		{"traversal_kernel_dir", func(m *VMManifest) { m.Kernel.Dir = "../kernel" }, "clean relative path"},
		{"unclean_kernel_dir", func(m *VMManifest) { m.Kernel.Dir = "kernel//6.8" }, "clean relative path"},
		{"bad_kernel_meta_sha", func(m *VMManifest) { m.Kernel.MetaSHA256 = "md5:1234" }, "kernel.meta_sha256 must match"},
		{"empty_cmdline_arg", func(m *VMManifest) { m.Kernel.CmdlineExtra = []string{"  "} }, "kernel.cmdline_extra[0] must not be empty"},
		{"newline_cmdline_arg", func(m *VMManifest) { m.Kernel.CmdlineExtra = []string{"nokaslr\ninit=/bin/sh"} }, "control characters"},
		{"initramfs_missing_path", func(m *VMManifest) { m.Initramfs.Path = "" }, "initramfs.path is required"},
		{"initramfs_abs_path", func(m *VMManifest) { m.Initramfs.Path = "/dqd/initramfs/a.cpio.gz" }, "initramfs.path must be a relative path"},
		{"initramfs_missing_sha", func(m *VMManifest) { m.Initramfs.SHA256 = "" }, "initramfs.sha256 is required"},
		{"layered_empty_layers", func(m *VMManifest) { m.RootfsLayers = nil }, "at least 1 entry"},
		{"layered_missing_id", func(m *VMManifest) { m.RootfsLayers[0].ID = "" }, "rootfs_layers[0].id is required"},
		{"layered_bad_id_traversal", func(m *VMManifest) { m.RootfsLayers[0].ID = "../escape" }, "rootfs_layers[0].id must match"},
		{"layered_dup_id", func(m *VMManifest) { m.RootfsLayers[1].ID = m.RootfsLayers[0].ID }, "is duplicated"},
		{"layered_bad_serial", func(m *VMManifest) { m.RootfsLayers[0].Serial = "vda" }, "rootfs_layers[0].serial must be"},
		{"layered_out_of_order_serial", func(m *VMManifest) {
			m.RootfsLayers[0].Serial = LayerSerial(1)
			m.RootfsLayers[1].Serial = LayerSerial(0)
		}, "matching bottom-to-top layer order"},
		{"layered_abs_path", func(m *VMManifest) { m.RootfsLayers[0].Path = "/dqd/layers/00.erofs" }, "must be a relative path"},
		{"layered_invalid_format", func(m *VMManifest) { m.RootfsLayers[0].Format = FormatExt4 }, "must be erofs or squashfs"},
		{"layered_zero_size", func(m *VMManifest) { m.RootfsLayers[0].SizeBytes = 0 }, "size_bytes must be > 0"},
		{"layered_bad_sha", func(m *VMManifest) { m.RootfsLayers[0].SHA256 = "sha256:xyz" }, "rootfs_layers[0].sha256 must match"},
		{"single_ext4_two_layers", func(m *VMManifest) { m.StorageMode = StorageModeSingleExt4 }, "exactly 1 entry"},
		{"single_ext4_bad_format", func(m *VMManifest) {
			m.StorageMode = StorageModeSingleExt4
			m.RootfsLayers = m.RootfsLayers[:1]
			m.RootfsLayers[0].Serial = ""
			m.RootfsLayers[0].Format = FormatEROFS
		}, "must be ext4 or qcow2"},
		{"single_ext4_nonempty_serial", func(m *VMManifest) {
			m.StorageMode = StorageModeSingleExt4
			m.RootfsLayers = m.RootfsLayers[:1]
			m.RootfsLayers[0].Serial = RWDiskSerial
			m.RootfsLayers[0].Format = FormatQCOW2
		}, "must be empty for single_ext4"},
		{"rw_disk_bad_serial", func(m *VMManifest) { m.RWDisk.Serial = "rw0" }, "rw_disk.serial must be"},
		{"rw_disk_zero_size", func(m *VMManifest) { m.RWDisk.SizeMB = 0 }, "rw_disk.size_mb must be > 0"},
		{"rw_disk_bad_format", func(m *VMManifest) { m.RWDisk.Format = FormatEROFS }, "rw_disk.format must be"},
		{"rw_disk_bad_ext4_feature", func(m *VMManifest) { m.RWDisk.Ext4DisableFeatures = []string{"metadata_csum,bad"} }, "rw_disk.ext4_disable_features[0] must match"},
		{"data_mount_invalid_id", func(m *VMManifest) { m.DataMounts[0].ID = "../../etc" }, "data_mounts[0].id must match"},
		{"data_mount_invalid_mode", func(m *VMManifest) { m.DataMounts[0].Mode = "nfs" }, "data_mounts[0].mode must be"},
		{"data_mount_root_mountpoint", func(m *VMManifest) { m.DataMounts[0].Mountpoint = "/" }, "must not be /"},
		{"data_mount_unclean_mountpoint", func(m *VMManifest) { m.DataMounts[0].Mountpoint = "/var/lib/docker/" }, "clean canonical absolute path"},
		{"data_mount_traversal_mountpoint", func(m *VMManifest) { m.DataMounts[0].Mountpoint = "/var/../etc" }, "clean canonical absolute path"},
		{"data_mount_dup_mountpoint", func(m *VMManifest) { m.DataMounts[1].Mountpoint = m.DataMounts[0].Mountpoint }, "is duplicated"},
		{"data_mount_empty_with_base", func(m *VMManifest) { m.DataMounts[0].BaseImage = "data/a.qcow2" }, "must not set serial, base_image, base_format, or base_sha256"},
		{"data_mount_empty_with_format", func(m *VMManifest) { m.DataMounts[0].BaseFormat = FormatQCOW2 }, "must not set serial, base_image, base_format, or base_sha256"},
		{"data_mount_seeded_missing_serial", func(m *VMManifest) { m.DataMounts[1].Serial = "" }, "data_mounts[1].serial must match"},
		{"data_mount_seeded_missing_base", func(m *VMManifest) { m.DataMounts[1].BaseImage = "" }, "data_mounts[1].base_image is required"},
		{"data_mount_seeded_abs_base", func(m *VMManifest) { m.DataMounts[1].BaseImage = "/dqd/data/a.qcow2" }, "data_mounts[1].base_image must be a relative path"},
		{"data_mount_seeded_missing_format", func(m *VMManifest) { m.DataMounts[1].BaseFormat = "" }, "data_mounts[1].base_format must be qcow2 or ext4"},
		{"data_mount_seeded_bad_format", func(m *VMManifest) { m.DataMounts[1].BaseFormat = FormatEROFS }, "data_mounts[1].base_format must be qcow2 or ext4"},
		{"data_mount_seeded_missing_sha", func(m *VMManifest) { m.DataMounts[1].BaseSHA256 = "" }, "data_mounts[1].base_sha256 is required"},
		{"guest_missing_init", func(m *VMManifest) { m.Guest.Init = "" }, "guest.init is required"},
		{"guest_unclean_init", func(m *VMManifest) { m.Guest.Init = "/sbin/../sbin/init" }, "clean canonical absolute path"},
		{"guest_missing_console", func(m *VMManifest) { m.Guest.Console = "" }, "guest.console is required"},
		{"guest_bad_console", func(m *VMManifest) { m.Guest.Console = "ttyS0;rm" }, "invalid characters"},
		{"guest_ssh_port_zero", func(m *VMManifest) { m.Guest.SSHPort = 0 }, "guest.ssh_port must be in 1..65535"},
		{"guest_ssh_port_high", func(m *VMManifest) { m.Guest.SSHPort = 70000 }, "guest.ssh_port must be in 1..65535"},
		{"guest_bad_ready_probe", func(m *VMManifest) { m.Guest.ReadyProbes = []string{""} }, "guest.ready_probes[0] must not be empty"},
		{"provenance_missing_source", func(m *VMManifest) { m.Provenance.SourceImageDigest = "" }, "provenance.source_image_digest is required"},
		{"provenance_bad_parent_diff", func(m *VMManifest) { m.Provenance.ParentDiffIDs = []string{"bad"} }, "provenance.parent_diff_ids[0] must match"},
		{"provenance_rel_injected_path", func(m *VMManifest) { m.Provenance.InjectedPaths = []string{"etc/fstab"} }, "provenance.injected_paths[0] must be an absolute path"},
		{"provenance_unclean_stripped_path", func(m *VMManifest) { m.Provenance.StrippedPaths = []string{"/boot/"} }, "clean canonical absolute path"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := validLayeredManifest()
			tc.mutate(m)
			err := ValidateManifest(m)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestManifestNilAndMalformedJSON(t *testing.T) {
	if err := ValidateManifest(nil); err == nil {
		t.Fatal("expected error for nil manifest")
	}
	if _, err := ParseManifest([]byte("{bad json")); err == nil {
		t.Fatal("expected error for malformed JSON")
	}
}

func TestEmbeddedSchemasValidJSONAndPatterns(t *testing.T) {
	var checkPatterns func(t *testing.T, name string, v any)
	checkPatterns = func(t *testing.T, name string, v any) {
		switch node := v.(type) {
		case map[string]any:
			for k, val := range node {
				if k == "pattern" {
					pat, ok := val.(string)
					if !ok {
						t.Fatalf("%s: non-string pattern %#v", name, val)
					}
					if _, err := regexp.Compile(pat); err != nil {
						t.Fatalf("%s: invalid regex pattern %q: %v", name, pat, err)
					}
				} else {
					checkPatterns(t, name, val)
				}
			}
		case []any:
			for _, elem := range node {
				checkPatterns(t, name, elem)
			}
		}
	}

	for name, raw := range map[string][]byte{
		"vm-manifest": VMManifestSchemaJSON,
		"kernel-meta": KernelMetaSchemaJSON,
	} {
		if !json.Valid(raw) {
			t.Fatalf("%s embedded schema is not valid JSON", name)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s unmarshal failed: %v", name, err)
		}
		if doc["additionalProperties"] != true {
			t.Fatalf("%s schema must allow additionalProperties=true for v2.x forward compatibility", name)
		}
		checkPatterns(t, name, doc)
	}
}
