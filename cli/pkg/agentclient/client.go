package agentclient

import (
	"archive/tar"
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// ErrUnavailable indicates the dqd-agent channel is not enabled or unreachable
// on this VM, signaling callers to silently fall back to SSH/SFTP.
var ErrUnavailable = errors.New("dqd-agent channel unavailable")

// ExitError reports a non-zero exit code returned by a command executed via dqd-agent.
type ExitError struct {
	Code int
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("remote command exited with status %d", e.Code)
}

// ExitCode returns the remote process exit code.
func (e *ExitError) ExitCode() int {
	return e.Code
}

// SilentExitCode marks this error for silent exit-code propagation in the CLI
// (distinguishing remote guest command exits from local exec.ExitError failures).
func (e *ExitError) SilentExitCode() int {
	return e.Code
}

const (
	frameReady  uint8 = 1
	frameReq    uint8 = 2
	frameData   uint8 = 3
	frameStderr uint8 = 4
	frameResp   uint8 = 5
	frameClose  uint8 = 6

	headerSize      = 9
	maxFramePayload = 1 << 20
	dataChunkSize   = 32 * 1024
)

type frame struct {
	streamID uint32
	typ      uint8
	payload  []byte
}

type request struct {
	Op        string `json:"op"`
	Token     string `json:"token,omitempty"`
	Cmd       string `json:"cmd,omitempty"`
	Path      string `json:"path,omitempty"`
	BaseName  string `json:"base_name,omitempty"`
	Mode      uint32 `json:"mode,omitempty"`
	Recursive bool   `json:"recursive,omitempty"`
}

type response struct {
	OK       bool     `json:"ok"`
	ExitCode int      `json:"exit_code,omitempty"`
	Error    string   `json:"error,omitempty"`
	Mode     uint32   `json:"mode,omitempty"`
	IsDir    bool     `json:"is_dir,omitempty"`
	Size     int64    `json:"size,omitempty"`
	Ready    bool     `json:"ready,omitempty"`
	Probes   []string `json:"probes,omitempty"`
}

// Config configures a host-to-container TCP connection to the dqd-launch agent bridge.
type Config struct {
	Host  string // defaults to "127.0.0.1"
	Port  string
	Token string
}

// Endpoint returns host:port.
func (c Config) Endpoint() string {
	h := c.Host
	if h == "" {
		h = "127.0.0.1"
	}
	return net.JoinHostPort(h, c.Port)
}

func writeFrame(w io.Writer, f frame) error {
	if len(f.payload) > maxFramePayload {
		return fmt.Errorf("agent frame payload too large (%d)", len(f.payload))
	}
	buf := make([]byte, headerSize+len(f.payload))
	binary.BigEndian.PutUint32(buf[0:4], f.streamID)
	buf[4] = f.typ
	binary.BigEndian.PutUint32(buf[5:9], uint32(len(f.payload)))
	copy(buf[headerSize:], f.payload)
	_, err := w.Write(buf)
	return err
}

func writeJSON(w io.Writer, typ uint8, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeFrame(w, frame{streamID: 1, typ: typ, payload: b})
}

func readFrame(r io.Reader) (frame, error) {
	var hdr [headerSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return frame{}, err
	}
	sid := binary.BigEndian.Uint32(hdr[0:4])
	typ := hdr[4]
	n := binary.BigEndian.Uint32(hdr[5:9])
	if n > maxFramePayload {
		return frame{}, fmt.Errorf("agent frame too large (%d)", n)
	}
	var payload []byte
	if n > 0 {
		payload = make([]byte, n)
		if _, err := io.ReadFull(r, payload); err != nil {
			return frame{}, err
		}
	}
	return frame{streamID: sid, typ: typ, payload: payload}, nil
}

func dialBridge(ctx context.Context, cfg Config) (net.Conn, error) {
	if cfg.Port == "" {
		return nil, ErrUnavailable
	}
	d := net.Dialer{Timeout: 500 * time.Millisecond}
	conn, err := d.DialContext(ctx, "tcp", cfg.Endpoint())
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return conn, nil
}

func isChannelUnavailableMsg(msg string) bool {
	return strings.Contains(msg, "not connected") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "bridge shutting down")
}

// WaitReady blocks until the guest dqd-agent reports all declared ready_probes
// healthy. Returns ErrUnavailable (after a brief startup grace window so
// dqd-launch has time to bind :2222) when the container does not run the agent
// bridge, allowing callers to fall back to SSH seamlessly.
//
// If onAttached is non-nil, it is called at most once only after the bridge
// connection stays open past the immediate-EOF probe window (200ms), avoiding
// misleading "waiting for dqd-agent" logs on non-agent v2 containers.
func WaitReady(ctx context.Context, cfg Config, timeout time.Duration, onAttached func()) ([]string, error) {
	if cfg.Port == "" {
		return nil, ErrUnavailable
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Brief grace window when a container has just started and dqd-launch is
	// still formatting dqd-root-rw.qcow2 before opening the :2222 bridge.
	graceDeadline := time.Now().Add(800 * time.Millisecond)
	notified := false
	for {
		conn, err := dialBridge(waitCtx, cfg)
		if err != nil {
			if time.Now().Before(graceDeadline) && waitCtx.Err() == nil {
				time.Sleep(150 * time.Millisecond)
				continue
			}
			return nil, ErrUnavailable
		}

		// Close conn if waitCtx expires while blocked reading the READY reply.
		done := make(chan struct{})
		go func() {
			select {
			case <-waitCtx.Done():
				_ = conn.Close()
			case <-done:
			}
		}()

		err = writeJSON(conn, frameReq, request{Op: "ready", Token: cfg.Token})
		if err != nil {
			close(done)
			_ = conn.Close()
			if time.Now().Before(graceDeadline) && waitCtx.Err() == nil {
				time.Sleep(150 * time.Millisecond)
				continue
			}
			return nil, ErrUnavailable
		}

		// Notify caller only if bridge holds the connection open beyond 200ms
		// (docker-proxy closes unused published ports with immediate EOF in <5ms).
		var attachTimer *time.Timer
		if onAttached != nil && !notified {
			attachTimer = time.AfterFunc(200*time.Millisecond, func() {
				onAttached()
			})
		}

		br := bufio.NewReaderSize(conn, 8*1024)
		f, rerr := readFrame(br)
		if attachTimer != nil {
			if !attachTimer.Stop() {
				notified = true
			}
		}
		close(done)
		_ = conn.Close()

		if rerr != nil {
			if waitCtx.Err() != nil {
				return nil, fmt.Errorf("agent on %s not ready within %s", cfg.Endpoint(), timeout)
			}
			// Docker-proxy immediately returns EOF when nothing listens on :2222 inside the container.
			if time.Now().Before(graceDeadline) {
				time.Sleep(150 * time.Millisecond)
				continue
			}
			return nil, ErrUnavailable
		}
		if f.typ != frameResp {
			return nil, ErrUnavailable
		}
		var resp response
		if err := json.Unmarshal(f.payload, &resp); err != nil {
			return nil, ErrUnavailable
		}
		if resp.OK && resp.Ready {
			return resp.Probes, nil
		}
		return nil, ErrUnavailable
	}
}

// Exec runs cmd inside the guest via dqd-agent and streams stdout/stderr.
// Returns ErrUnavailable if the agent channel is disabled or not yet connected.
func Exec(ctx context.Context, cfg Config, cmd string, stdout, stderr io.Writer) error {
	conn, err := dialBridge(ctx, cfg)
	if err != nil {
		return err
	}
	defer conn.Close()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	if err := writeJSON(conn, frameReq, request{
		Op:    "exec",
		Token: cfg.Token,
		Cmd:   cmd,
	}); err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}

	br := bufio.NewReaderSize(conn, 64*1024)
	sawAnyFrame := false
	for {
		f, err := readFrame(br)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !sawAnyFrame {
				return fmt.Errorf("%w: %v", ErrUnavailable, err)
			}
			return fmt.Errorf("agent exec stream interrupted: %w", err)
		}
		sawAnyFrame = true
		switch f.typ {
		case frameData:
			if stdout != nil && len(f.payload) > 0 {
				if _, werr := stdout.Write(f.payload); werr != nil {
					return werr
				}
			}
		case frameStderr:
			if stderr != nil && len(f.payload) > 0 {
				if _, werr := stderr.Write(f.payload); werr != nil {
					return werr
				}
			}
		case frameResp:
			var resp response
			if err := json.Unmarshal(f.payload, &resp); err != nil {
				return fmt.Errorf("decode agent exec response: %w", err)
			}
			if !resp.OK && isChannelUnavailableMsg(resp.Error) {
				return fmt.Errorf("%w: %s", ErrUnavailable, resp.Error)
			}
			if resp.ExitCode != 0 {
				return &ExitError{Code: resp.ExitCode}
			}
			if !resp.OK {
				return errors.New(resp.Error)
			}
			return nil
		}
	}
}

type frameWriter struct {
	w io.Writer
}

func (fw *frameWriter) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		n := len(p)
		if n > dataChunkSize {
			n = dataChunkSize
		}
		if err := writeFrame(fw.w, frame{streamID: 1, typ: frameData, payload: p[:n]}); err != nil {
			return total, err
		}
		total += n
		p = p[n:]
	}
	return total, nil
}

// Upload copies a local file or directory (when recursive is true) to the guest
// via dqd-agent. Returns ErrUnavailable if the agent channel is unreachable.
func Upload(ctx context.Context, cfg Config, localPath, remotePath string, recursive bool) error {
	info, err := os.Stat(localPath)
	if err != nil {
		return err
	}
	if info.IsDir() && !recursive {
		return fmt.Errorf("%s is a directory (pass -r to copy recursively)", localPath)
	}

	// Quick ping first so we detect unavailable/non-agent containers BEFORE
	// streaming large files into a closed docker-proxy socket.
	if err := pingConnected(ctx, cfg); err != nil {
		return err
	}

	conn, err := dialBridge(ctx, cfg)
	if err != nil {
		return err
	}
	defer conn.Close()

	if err := writeJSON(conn, frameReq, request{
		Op:        "put",
		Token:     cfg.Token,
		Path:      remotePath,
		BaseName:  filepath.Base(localPath),
		Mode:      uint32(info.Mode().Perm()),
		Recursive: info.IsDir(),
	}); err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}

	fw := &frameWriter{w: conn}
	if !info.IsDir() {
		f, err := os.Open(localPath)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(fw, f)
		_ = f.Close()
		if copyErr != nil {
			return copyErr
		}
	} else {
		if err := streamDirAsTar(localPath, fw); err != nil {
			return err
		}
	}
	// Send zero-length FrameData to mark end of upload payload.
	if err := writeFrame(conn, frame{streamID: 1, typ: frameData}); err != nil {
		return err
	}

	br := bufio.NewReaderSize(conn, 8*1024)
	f, err := readFrame(br)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	var resp response
	if err := json.Unmarshal(f.payload, &resp); err != nil {
		return fmt.Errorf("decode agent upload response: %w", err)
	}
	if !resp.OK {
		if isChannelUnavailableMsg(resp.Error) {
			return fmt.Errorf("%w: %s", ErrUnavailable, resp.Error)
		}
		return errors.New(resp.Error)
	}
	return nil
}

// Download copies a remote file or directory (when recursive is true) from the
// guest via dqd-agent. Returns ErrUnavailable if the agent channel is unreachable.
func Download(ctx context.Context, cfg Config, remotePath, localPath string, recursive bool) error {
	if err := pingConnected(ctx, cfg); err != nil {
		return err
	}

	conn, err := dialBridge(ctx, cfg)
	if err != nil {
		return err
	}
	defer conn.Close()

	if err := writeJSON(conn, frameReq, request{
		Op:        "get",
		Token:     cfg.Token,
		Path:      remotePath,
		Recursive: recursive,
	}); err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}

	br := bufio.NewReaderSize(conn, 64*1024)
	tmpFile, err := os.CreateTemp("", "dqd-agent-get-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	var resp response
	gotResp := false
	for {
		f, rerr := readFrame(br)
		if rerr != nil {
			return fmt.Errorf("%w: %v", ErrUnavailable, rerr)
		}
		switch f.typ {
		case frameData:
			if len(f.payload) > 0 {
				if _, werr := tmpFile.Write(f.payload); werr != nil {
					return werr
				}
			}
		case frameResp:
			if err := json.Unmarshal(f.payload, &resp); err != nil {
				return fmt.Errorf("decode agent download response: %w", err)
			}
			gotResp = true
		}
		if gotResp {
			break
		}
	}

	if !resp.OK {
		if isChannelUnavailableMsg(resp.Error) {
			return fmt.Errorf("%w: %s", ErrUnavailable, resp.Error)
		}
		return errors.New(resp.Error)
	}

	if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
		return err
	}

	if resp.IsDir {
		return extractTarToDir(tmpFile, localPath)
	}

	dst := localPath
	if fi, serr := os.Stat(dst); serr == nil && fi.IsDir() {
		dst = filepath.Join(dst, path.Base(remotePath))
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(resp.Mode)
	if mode == 0 {
		mode = 0o644
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, tmpFile)
	chmodErr := out.Chmod(mode)
	closeErr := out.Close()
	return errors.Join(copyErr, chmodErr, closeErr)
}

func pingConnected(ctx context.Context, cfg Config) error {
	pCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	conn, err := dialBridge(pCtx, cfg)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(1500 * time.Millisecond))

	if err := writeJSON(conn, frameReq, request{Op: "ping", Token: cfg.Token}); err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	f, err := readFrame(bufio.NewReaderSize(conn, 4096))
	if err != nil || f.typ != frameResp {
		return ErrUnavailable
	}
	var resp response
	if err := json.Unmarshal(f.payload, &resp); err != nil || !resp.OK {
		return ErrUnavailable
	}
	return nil
}

func streamDirAsTar(srcDir string, w io.Writer) error {
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		arcName := filepath.ToSlash(rel)
		switch {
		case fi.IsDir():
			return tw.WriteHeader(&tar.Header{
				Format:   tar.FormatPAX,
				Name:     arcName + "/",
				Typeflag: tar.TypeDir,
				Mode:     int64(fi.Mode().Perm()),
			})
		case fi.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return tw.WriteHeader(&tar.Header{
				Format:   tar.FormatPAX,
				Name:     arcName,
				Typeflag: tar.TypeSymlink,
				Linkname: link,
				Mode:     0o777,
			})
		case fi.Mode().IsRegular():
			if err := tw.WriteHeader(&tar.Header{
				Format:   tar.FormatPAX,
				Name:     arcName,
				Typeflag: tar.TypeReg,
				Mode:     int64(fi.Mode().Perm()),
				Size:     fi.Size(),
			}); err != nil {
				return err
			}
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			_, cerr := io.Copy(tw, f)
			_ = f.Close()
			return cerr
		default:
			return nil
		}
	})
	return errors.Join(err, tw.Close())
}

func extractTarToDir(r io.Reader, dstRoot string) error {
	if err := os.MkdirAll(dstRoot, 0o755); err != nil {
		return err
	}
	cleanRoot := filepath.Clean(dstRoot)
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		rel := path.Clean("/" + hdr.Name)
		rel = strings.TrimPrefix(rel, "/")
		if rel == "" {
			continue
		}
		target := filepath.Join(cleanRoot, filepath.FromSlash(rel))
		if target != cleanRoot && !strings.HasPrefix(target, cleanRoot+string(filepath.Separator)) {
			return fmt.Errorf("unsafe tar path %q", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			mode := os.FileMode(hdr.Mode & 0o7777)
			if mode == 0 {
				mode = 0o755
			}
			if err := os.MkdirAll(target, mode); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode & 0o7777)
			if mode == 0 {
				mode = 0o644
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			_, cerr := io.Copy(f, tr)
			cherr := f.Chmod(mode)
			clerr := f.Close()
			if err := errors.Join(cerr, cherr, clerr); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Symlink(hdr.Linkname, target); err != nil {
				return err
			}
		}
	}
}

// Keep bytes import used only when needed; silence unused import check cleanly.

