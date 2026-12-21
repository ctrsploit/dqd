package spec

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
)

const (
	// CurrentSchemaVersion is the current Core v2.0 contract version.
	CurrentSchemaVersion = "2.0"

	// SupportedMajorVersion is the only major schema version accepted by this package.
	SupportedMajorVersion = 2

	// Canonical virtio-blk serial identifiers shared by builder, dqd-launch, and dqd-init.
	// All identifiers stay well within Linux VIRTIO_BLK_ID_BYTES (20 bytes).
	RWDiskSerial      = "dqd-root-rw"
	ModulesDiskSerial = "dqd-mods"
	ConfigDiskSerial  = "dqd-cfg"
	LayerSerialPrefix = "dqd-layer-"
	DataSerialPrefix  = "dqd-data-"

	// MaxRootfsLayers is the upper bound imposed by two-digit dqd-layer-NN serials (00..99).
	MaxRootfsLayers = 100

	// Well-known EROFS baseline profiles for capabilities.fs.erofs_profile.
	// Validation accepts any non-empty profile string for v2.x forward compatibility.
	EROFSProfile54LZ4HC        = "5.4-lz4hc"
	EROFSProfile54LZ4          = "5.4-lz4"
	EROFSProfile54Uncompressed = "5.4-uncompressed"
)

var (
	sha256Pattern      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	layerSerialPattern = regexp.MustCompile(`^dqd-layer-[0-9]{2}$`)
	dataSerialPattern  = regexp.MustCompile(`^dqd-data-[0-9]{2}$`)
	idPattern          = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	consolePattern     = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	ext4FeaturePattern = regexp.MustCompile(`^[a-zA-Z0-9_]+$`)
)

// LayerSerial returns the canonical virtio-blk serial for the i-th rootfs layer (00..99).
func LayerSerial(index int) string {
	return fmt.Sprintf("%s%02d", LayerSerialPrefix, index)
}

// DataSerial returns the canonical virtio-blk serial for the i-th seeded data mount (00..99).
func DataSerial(index int) string {
	return fmt.Sprintf("%s%02d", DataSerialPrefix, index)
}

// ParseSchemaVersion parses a canonical "<major>.<minor>" schema version string.
// Leading zeros (such as "02.0" or "2.01") are rejected.
func ParseSchemaVersion(v string) (major, minor int, err error) {
	parts := strings.Split(v, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return 0, 0, fmt.Errorf("invalid schema_version %q: expected <major>.<minor>", v)
	}
	for _, p := range parts {
		if len(p) > 1 && p[0] == '0' {
			return 0, 0, fmt.Errorf("invalid schema_version %q: leading zeros are not allowed", v)
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return 0, 0, fmt.Errorf("invalid schema_version %q: non-numeric component", v)
			}
		}
	}
	major, err = strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid schema_version %q: %w", v, err)
	}
	minor, err = strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid schema_version %q: %w", v, err)
	}
	return major, minor, nil
}

// ValidateSchemaVersion verifies that v is a valid "<major>.<minor>" string
// whose major version matches SupportedMajorVersion. Any minor >= 0 is accepted
// to preserve forward compatibility across v2.x releases.
func ValidateSchemaVersion(v string) error {
	if v == "" {
		return fmt.Errorf("schema_version is required")
	}
	major, _, err := ParseSchemaVersion(v)
	if err != nil {
		return err
	}
	if major != SupportedMajorVersion {
		return fmt.Errorf("unsupported schema_version %q: major version %d != %d", v, major, SupportedMajorVersion)
	}
	return nil
}

func validateSHA256(field, value string) error {
	if value == "" {
		return fmt.Errorf("%s is required", field)
	}
	if !sha256Pattern.MatchString(value) {
		return fmt.Errorf("%s must match sha256:<64 hex chars>, got %q", field, value)
	}
	return nil
}

func validateIdentifier(field, value string) error {
	if value == "" {
		return fmt.Errorf("%s is required", field)
	}
	if !idPattern.MatchString(value) {
		return fmt.Errorf("%s must match ^[a-zA-Z0-9][a-zA-Z0-9._-]*$, got %q", field, value)
	}
	return nil
}

func hasControlChars(s string) bool {
	return strings.ContainsAny(s, "\x00\r\n")
}

func validateAbsPath(field, value string) error {
	if value == "" {
		return fmt.Errorf("%s is required", field)
	}
	if hasControlChars(value) {
		return fmt.Errorf("%s must not contain control characters, got %q", field, value)
	}
	if !strings.HasPrefix(value, "/") {
		return fmt.Errorf("%s must be an absolute path, got %q", field, value)
	}
	if path.Clean(value) != value {
		return fmt.Errorf("%s must be a clean canonical absolute path, got %q", field, value)
	}
	return nil
}

func validateRelPath(field, value string) error {
	if value == "" {
		return fmt.Errorf("%s is required", field)
	}
	if hasControlChars(value) {
		return fmt.Errorf("%s must not contain control characters, got %q", field, value)
	}
	if strings.HasPrefix(value, "/") {
		return fmt.Errorf("%s must be a relative path, got %q", field, value)
	}
	clean := path.Clean(value)
	if clean != value || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("%s must be a clean relative path without traversal, got %q", field, value)
	}
	return nil
}

func validateCmdlineArgs(field string, args []string) error {
	for i, arg := range args {
		if strings.TrimSpace(arg) == "" {
			return fmt.Errorf("%s[%d] must not be empty", field, i)
		}
		if hasControlChars(arg) {
			return fmt.Errorf("%s[%d] must not contain control characters, got %q", field, i, arg)
		}
	}
	return nil
}

func validateExt4Features(field string, features []string) error {
	for i, f := range features {
		if !ext4FeaturePattern.MatchString(f) {
			return fmt.Errorf("%s[%d] must match ^[a-zA-Z0-9_]+$, got %q", field, i, f)
		}
	}
	return nil
}
