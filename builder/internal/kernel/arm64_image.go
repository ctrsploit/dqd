package kernel

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
)

const arm64ImageMagic = "ARM\x64"

// isUncompressedARM64Image checks the Linux ARM64 Image header magic ("ARM\x64"
// at byte offset 56, per Documentation/arch/arm64/booting.rst).
func isUncompressedARM64Image(data []byte) bool {
	return len(data) >= 64 && string(data[56:60]) == arm64ImageMagic
}

// normalizeARM64KernelImage ensures an ARM64 kernel image is an uncompressed
// Linux ARM64 Image suitable for QEMU Direct Kernel Boot (-M virt -kernel Image).
//
// Distro ARM64 kernels (Ubuntu/Debian/EL/Fedora) commonly ship /boot/vmlinuz-*
// as raw gzip-compressed Image.gz, Linux EFI zboot (MZ + "zimg" wrapping
// gzip/zstd/xz/lz4), or raw xz/zstd streams. Already-uncompressed ARM64 Images
// (including EFI-stubbed Images that begin with "MZ" and carry "ARM\x64" at
// offset 56) are returned untouched.
func normalizeARM64KernelImage(ctx context.Context, raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return nil, errors.New("arm64 kernel image is empty")
	}

	cur := raw
	unwrapped := false
	for pass := 0; pass < 2; pass++ {
		// Always check uncompressed ARM64 Image magic first: EFI-stubbed Images
		// start with "MZ" at offset 0 while still being uncompressed!
		if isUncompressedARM64Image(cur) {
			return cur, nil
		}

		// Linux EFI zboot header (drivers/firmware/efi/libstub/zboot-header.S):
		//   0x00: "MZ"
		//   0x04: "zimg"
		//   0x08: uint32 LE payload_offset
		//   0x0c: uint32 LE payload_size
		//   0x18..0x38: NUL-terminated ASCII comp_type ("gzip", "zstd", "xzkern", "lz4", ...)
		if len(cur) >= 56 && cur[0] == 'M' && cur[1] == 'Z' && string(cur[4:8]) == "zimg" {
			payloadOff := binary.LittleEndian.Uint32(cur[8:12])
			payloadSize := binary.LittleEndian.Uint32(cur[12:16])
			if payloadSize == 0 || uint64(payloadOff)+uint64(payloadSize) > uint64(len(cur)) {
				return nil, fmt.Errorf("invalid EFI zboot payload bounds: offset=%d size=%d total=%d",
					payloadOff, payloadSize, len(cur))
			}
			compType := strings.TrimRight(string(cur[24:56]), "\x00")
			payload := cur[payloadOff : payloadOff+payloadSize]
			out, err := decompressARM64Payload(ctx, compType, payload)
			if err != nil {
				return nil, fmt.Errorf("decompress EFI zboot (%s): %w", compType, err)
			}
			cur = out
			unwrapped = true
			continue
		}

		// Raw gzipped Image.gz (classic Ubuntu/Debian arm64 /boot/vmlinuz-*).
		if len(cur) >= 2 && cur[0] == 0x1f && cur[1] == 0x8b {
			out, err := decompressGzipSingleStream(cur)
			if err != nil {
				return nil, fmt.Errorf("decompress gzipped arm64 Image: %w", err)
			}
			cur = out
			unwrapped = true
			continue
		}

		// Raw xz-compressed Image.xz.
		if len(cur) >= 6 && bytes.Equal(cur[:6], []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}) {
			out, err := runDecompressorWithSizeTrailerFallback(ctx, "xz", []string{"-dc"}, cur)
			if err != nil {
				return nil, fmt.Errorf("decompress xz arm64 Image: %w", err)
			}
			cur = out
			unwrapped = true
			continue
		}

		// Raw zstd-compressed Image.zst.
		if len(cur) >= 4 && bytes.Equal(cur[:4], []byte{0x28, 0xb5, 0x2f, 0xfd}) {
			out, err := runDecompressorWithSizeTrailerFallback(ctx, "zstd", []string{"-dc", "--quiet"}, cur)
			if err != nil {
				return nil, fmt.Errorf("decompress zstd arm64 Image: %w", err)
			}
			cur = out
			unwrapped = true
			continue
		}

		break
	}

	if unwrapped && !isUncompressedARM64Image(cur) {
		return nil, fmt.Errorf("decompressed arm64 kernel image (%d bytes) missing ARM64 Image magic at offset 56", len(cur))
	}
	return cur, nil
}

func decompressARM64Payload(ctx context.Context, compType string, payload []byte) ([]byte, error) {
	kind := strings.ToLower(strings.TrimSpace(compType))
	if kind == "" {
		switch {
		case len(payload) >= 2 && payload[0] == 0x1f && payload[1] == 0x8b:
			kind = "gzip"
		case len(payload) >= 6 && bytes.Equal(payload[:6], []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}):
			kind = "xz"
		case len(payload) >= 4 && bytes.Equal(payload[:4], []byte{0x28, 0xb5, 0x2f, 0xfd}):
			kind = "zstd"
		}
	}

	switch kind {
	case "gzip":
		return decompressGzipSingleStream(payload)
	case "zstd":
		return runDecompressorWithSizeTrailerFallback(ctx, "zstd", []string{"-dc", "--quiet"}, payload)
	case "xz", "xzkern":
		return runDecompressorWithSizeTrailerFallback(ctx, "xz", []string{"-dc"}, payload)
	case "lz4":
		return runDecompressorWithSizeTrailerFallback(ctx, "lz4", []string{"-dc"}, payload)
	default:
		return nil, fmt.Errorf("unsupported EFI zboot compression type %q", compType)
	}
}

// decompressGzipSingleStream reads the first gzip member only, ignoring any
// trailing 4-byte uncompressed size trailer appended by Linux EFI zboot.
func decompressGzipSingleStream(data []byte) ([]byte, error) {
	gr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer gr.Close()
	gr.Multistream(false)
	return io.ReadAll(gr)
}

// runDecompressorWithSizeTrailerFallback executes an external streaming
// decompressor; if it fails (commonly because Linux EFI zboot appends a 4-byte
// LE uncompressed size trailer after the compressed frame), retries once with
// the last 4 bytes stripped.
func runDecompressorWithSizeTrailerFallback(ctx context.Context, bin string, args []string, payload []byte) ([]byte, error) {
	out, err := runDecompressor(ctx, bin, args, payload)
	if err == nil {
		return out, nil
	}
	if len(payload) > 4 {
		if out2, err2 := runDecompressor(ctx, bin, args, payload[:len(payload)-4]); err2 == nil {
			return out2, nil
		}
	}
	return nil, err
}

// detectARM64ImageVersion scans an uncompressed ARM64 Linux Image for the
// embedded linux_banner ("Linux version <release> ...") string.
func detectARM64ImageVersion(imgBytes []byte) (string, error) {
	marker := []byte("Linux version ")
	offset := 0
	for offset < len(imgBytes) {
		idx := bytes.Index(imgBytes[offset:], marker)
		if idx < 0 {
			break
		}
		start := offset + idx + len(marker)
		end := start + 256
		if end > len(imgBytes) {
			end = len(imgBytes)
		}
		snippet := string(imgBytes[start:end])
		if nul := strings.IndexByte(snippet, 0); nul >= 0 {
			snippet = snippet[:nul]
		}
		if nl := strings.IndexByte(snippet, '\n'); nl >= 0 {
			snippet = snippet[:nl]
		}
		fields := strings.Fields(snippet)
		if len(fields) > 0 {
			if _, err := ParseKernelRelease(fields[0]); err == nil {
				return fields[0], nil
			}
		}
		offset = start
	}
	return "", errors.New("no Linux version banner found in arm64 Image")
}
