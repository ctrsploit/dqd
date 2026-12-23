package disk

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ctrsploit/dqd/builder/spec"
)

// Options tunes block image compression and compatibility profiles.
type Options struct {
	// EROFSProfile selects the Linux 5.4 baseline EROFS compression profile.
	// Defaults to spec.EROFSProfile54LZ4HC ("5.4-lz4hc").
	EROFSProfile string

	// SquashFSComp selects the SquashFS compressor ("lz4", "gzip", "xz", "zstd").
	// Defaults to "lz4".
	SquashFSComp string

	// UUIDSeed derives a deterministic non-null RFC 4122 filesystem UUID for
	// reproducible EROFS/ext4 images while keeping distinct layers uniquely
	// identified for overlayfs xino.
	UUIDSeed string

	// Ext4SizeMB sets the virtual filesystem size (in MiB) for ext4/qcow2 builds.
	// Defaults to 2048 MiB when <= 0.
	Ext4SizeMB int64

	// Ext4Inodes sets the explicit inode count for ext4 builds (auto when <= 0).
	Ext4Inodes int64

	// Ext4DisableFeatures disables ext4 features unsupported by older kernels
	// (e.g. metadata_csum, metadata_csum_seed, orphan_file, 64bit).
	Ext4DisableFeatures []string

	// Ext4Label sets the ext4 volume label (defaults to "dqd-root").
	Ext4Label string
}

// BuildResult summarizes a generated read-only block image on disk.
type BuildResult struct {
	Path      string
	Format    spec.DiskFormat
	SizeBytes int64
	SHA256    string
}

// HasTool reports whether the underlying userspace tool for format is in PATH.
func HasTool(format spec.DiskFormat) bool {
	switch format {
	case spec.FormatEROFS:
		_, err := exec.LookPath("mkfs.erofs")
		return err == nil
	case spec.FormatSquashFS:
		_, err := exec.LookPath("sqfstar")
		return err == nil
	case spec.FormatExt4:
		_, err1 := exec.LookPath("mke2fs")
		_, err2 := exec.LookPath("dqd-tar2ext4")
		return err1 == nil && err2 == nil
	case spec.FormatQCOW2:
		_, err1 := exec.LookPath("mke2fs")
		_, err2 := exec.LookPath("dqd-tar2ext4")
		_, err3 := exec.LookPath("qemu-img")
		return err1 == nil && err2 == nil && err3 == nil
	default:
		return false
	}
}

// BuildFromTarStream builds a compact read-only block image directly from a
// PAX tar stream produced by writeTar without unpacking files to any host
// directory and without requiring root privileges.
func BuildFromTarStream(
	ctx context.Context,
	format spec.DiskFormat,
	opts Options,
	outPath string,
	writeTar func(w io.Writer) error,
) (*BuildResult, error) {
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return nil, fmt.Errorf("mkdir output dir: %w", err)
	}
	// Remove any stale output file so mkfs.erofs/sqfstar starts cleanly.
	_ = os.Remove(outPath)

	var cmd *exec.Cmd
	switch format {
	case spec.FormatEROFS:
		// Lock to Linux 5.4 baseline features: 4 KiB blocks, lz4/lz4hc (or
		// uncompressed when kernel lacks CONFIG_EROFS_FS_ZIP), deterministic
		// timestamp 0, full PAX xattrs, no 5.16+/6.x extensions.
		seed := opts.UUIDSeed
		if seed == "" {
			seed = "dqd-erofs:" + filepath.Base(outPath)
		}
		erofsArgs := []string{
			"--tar=f",
			"-b", "4096",
			"-T", "0",
			"--all-time",
			"-U", deterministicUUID(seed),
		}
		switch opts.EROFSProfile {
		case spec.EROFSProfile54Uncompressed:
			// Omit -z flag for kernels built without CONFIG_EROFS_FS_ZIP (e.g. EL9 5.14).
		case spec.EROFSProfile54LZ4:
			erofsArgs = append(erofsArgs, "-zlz4")
		default:
			erofsArgs = append(erofsArgs, "-zlz4hc,9")
		}
		erofsArgs = append(erofsArgs, outPath)
		cmd = exec.CommandContext(ctx, "mkfs.erofs", erofsArgs...)
	case spec.FormatSquashFS:
		comp := opts.SquashFSComp
		if comp == "" {
			comp = "lz4"
		}
		cmd = exec.CommandContext(ctx, "sqfstar",
			"-comp", comp,
			"-b", "131072",
			"-xattrs",
			"-mkfs-time", "0",
			"-root-time", "0",
			"-force",
			"-quiet",
			"-no-progress",
			outPath,
		)
	case spec.FormatExt4, spec.FormatQCOW2:
		return buildExt4FromTarStream(ctx, format, opts, outPath, writeTar)
	default:
		return nil, fmt.Errorf("unsupported streaming block format %q", format)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("create stdin pipe for %s: %w", cmd.Path, err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Stdout = io.Discard

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", cmd.Path, err)
	}

	writeErrCh := make(chan error, 1)
	go func() {
		werr := writeTar(stdin)
		cerr := stdin.Close()
		writeErrCh <- errors.Join(werr, cerr)
	}()

	writeErr := <-writeErrCh
	waitErr := cmd.Wait()
	if waitErr != nil || writeErr != nil {
		_ = os.Remove(outPath)
		return nil, fmt.Errorf("build %s image (%s): %w (stderr: %s)",
			format, outPath, errors.Join(waitErr, writeErr), strings.TrimSpace(stderr.String()))
	}

	size, digest, err := FileDigest(outPath)
	if err != nil {
		return nil, err
	}
	return &BuildResult{
		Path:      outPath,
		Format:    format,
		SizeBytes: size,
		SHA256:    digest,
	}, nil
}

// FileDigest returns the byte size and "sha256:<hex>" digest of path.
func FileDigest(p string) (int64, string, error) {
	f, err := os.Open(p)
	if err != nil {
		return 0, "", fmt.Errorf("open %s: %w", p, err)
	}
	defer f.Close()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", fmt.Errorf("hash %s: %w", p, err)
	}
	return n, "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func deterministicUUID(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	// RFC 4122 version 5 / variant 10xx non-null UUID.
	sum[6] = (sum[6] & 0x0f) | 0x50
	sum[8] = (sum[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

func buildExt4FromTarStream(
	ctx context.Context,
	format spec.DiskFormat,
	opts Options,
	outPath string,
	writeTar func(w io.Writer) error,
) (*BuildResult, error) {
	sizeMB := opts.Ext4SizeMB
	if sizeMB <= 0 {
		sizeMB = 2048
	}
	label := opts.Ext4Label
	if label == "" {
		label = "dqd-root"
	}
	seed := opts.UUIDSeed
	if seed == "" {
		seed = "dqd-ext4:" + filepath.Base(outPath)
	}

	rawPath := outPath
	if format == spec.FormatQCOW2 {
		rawPath = outPath + ".raw"
	}
	_ = os.Remove(rawPath)
	cleanupRaw := true
	defer func() {
		if cleanupRaw {
			_ = os.Remove(rawPath)
		}
	}()

	// Create sparse raw file (occupies zero blocks until populated).
	f, err := os.Create(rawPath)
	if err != nil {
		return nil, fmt.Errorf("create sparse ext4 file: %w", err)
	}
	if err := f.Truncate(sizeMB * 1024 * 1024); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("truncate ext4 file: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, err
	}

	fsUUID := deterministicUUID(seed)
	mkArgs := []string{
		"-t", "ext4",
		"-q", "-F",
		"-I", "256",
		"-L", label,
		"-U", fsUUID,
		"-E", "root_owner=0:0,hash_seed=" + fsUUID,
	}
	if opts.Ext4Inodes > 0 {
		mkArgs = append(mkArgs, "-N", fmt.Sprintf("%d", opts.Ext4Inodes))
	}
	if len(opts.Ext4DisableFeatures) > 0 {
		disabled := make([]string, 0, len(opts.Ext4DisableFeatures))
		for _, feat := range opts.Ext4DisableFeatures {
			disabled = append(disabled, "^"+feat)
		}
		mkArgs = append(mkArgs, "-O", strings.Join(disabled, ","))
	}
	mkArgs = append(mkArgs, rawPath)

	// e2fsprogs treats E2FSPROGS_FAKE_TIME=0 as disabled (falls back to time(NULL)),
	// so use 1 (1970-01-01T00:00:01Z) for reproducible ext4 superblock timestamps.
	detEnv := append(os.Environ(), "E2FSPROGS_FAKE_TIME=1")
	mkCmd := exec.CommandContext(ctx, "mke2fs", mkArgs...)
	mkCmd.Env = detEnv
	if out, err := mkCmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("mke2fs %v: %w (%s)", mkArgs, err, strings.TrimSpace(string(out)))
	}

	// Stream PAX tar directly into ext4 via pure-userspace libext2fs populator.
	popCmd := exec.CommandContext(ctx, "dqd-tar2ext4", rawPath)
	popCmd.Env = detEnv
	stdin, err := popCmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("create stdin pipe for dqd-tar2ext4: %w", err)
	}
	var stderr bytes.Buffer
	popCmd.Stderr = &stderr
	popCmd.Stdout = io.Discard
	if err := popCmd.Start(); err != nil {
		return nil, fmt.Errorf("start dqd-tar2ext4: %w", err)
	}

	writeErrCh := make(chan error, 1)
	go func() {
		werr := writeTar(stdin)
		cerr := stdin.Close()
		writeErrCh <- errors.Join(werr, cerr)
	}()

	writeErr := <-writeErrCh
	waitErr := popCmd.Wait()
	if waitErr != nil || writeErr != nil {
		return nil, fmt.Errorf("populate ext4 image (%s): %w (stderr: %s)",
			rawPath, errors.Join(waitErr, writeErr), strings.TrimSpace(stderr.String()))
	}

	if format == spec.FormatQCOW2 {
		qCmd := exec.CommandContext(ctx, "qemu-img", "convert", "-f", "raw", "-O", "qcow2", rawPath, outPath)
		if out, err := qCmd.CombinedOutput(); err != nil {
			_ = os.Remove(outPath)
			return nil, fmt.Errorf("qemu-img convert %s -> %s: %w (%s)", rawPath, outPath, err, strings.TrimSpace(string(out)))
		}
	} else {
		cleanupRaw = false
	}

	size, digest, err := FileDigest(outPath)
	if err != nil {
		_ = os.Remove(outPath)
		return nil, err
	}
	return &BuildResult{
		Path:      outPath,
		Format:    format,
		SizeBytes: size,
		SHA256:    digest,
	}, nil
}
