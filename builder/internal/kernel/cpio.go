package kernel

import (
	"compress/gzip"
	"fmt"
	"io"
	"sort"
	"strings"
)

const (
	cpioMagicNewc = "070701"
	cpioModeDir   = 0o040000
	cpioModeReg   = 0o100000
	cpioModeLink  = 0o120000
)

// CPIOEntry describes a single entry written to a Linux initramfs newc archive.
type CPIOEntry struct {
	Name string // relative path without leading slash
	Mode uint32 // includes file type bits (cpioModeDir / cpioModeReg / cpioModeLink)
	Body []byte
}

// WriteNewcCPIO writes deterministic SVR4 newc ("070701") CPIO entries with
// mtime=0, uid=0, gid=0 and a TRAILER!!! terminator.
func WriteNewcCPIO(w io.Writer, entries []CPIOEntry) error {
	sorted := make([]CPIOEntry, len(entries))
	copy(sorted, entries)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Name < sorted[j].Name
	})

	var ino uint32 = 1
	for _, e := range sorted {
		name := strings.TrimPrefix(e.Name, "/")
		if name == "" {
			continue
		}
		nlink := uint32(1)
		if e.Mode&0o170000 == cpioModeDir {
			nlink = 2
		}
		if err := writeNewcRecord(w, ino, e.Mode, nlink, name, e.Body); err != nil {
			return err
		}
		ino++
	}
	return writeNewcRecord(w, 0, 0, 1, "TRAILER!!!", nil)
}

// WriteNewcCPIOGzip writes a deterministic gzip-compressed newc CPIO archive.
func WriteNewcCPIOGzip(w io.Writer, entries []CPIOEntry) error {
	gw, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		return err
	}
	// Clear gzip header timestamp/name for deterministic archives.
	gw.Header = gzip.Header{}
	if err := WriteNewcCPIO(gw, entries); err != nil {
		_ = gw.Close()
		return err
	}
	return gw.Close()
}

func writeNewcRecord(w io.Writer, ino, mode, nlink uint32, name string, body []byte) error {
	nameBytes := append([]byte(name), 0)
	hdr := fmt.Sprintf(
		"%s%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x",
		cpioMagicNewc,
		ino,
		mode,
		0, // uid
		0, // gid
		nlink,
		0, // mtime (deterministic)
		uint32(len(body)),
		0, // devmajor
		0, // devminor
		0, // rdevmajor
		0, // rdevminor
		uint32(len(nameBytes)),
		0, // check
	)
	if _, err := io.WriteString(w, hdr); err != nil {
		return err
	}
	if _, err := w.Write(nameBytes); err != nil {
		return err
	}
	if err := writePad4(w, len(hdr)+len(nameBytes)); err != nil {
		return err
	}
	if len(body) > 0 {
		if _, err := w.Write(body); err != nil {
			return err
		}
		if err := writePad4(w, len(body)); err != nil {
			return err
		}
	}
	return nil
}

func writePad4(w io.Writer, n int) error {
	rem := n % 4
	if rem == 0 {
		return nil
	}
	var zeros [4]byte
	_, err := w.Write(zeros[:4-rem])
	return err
}
