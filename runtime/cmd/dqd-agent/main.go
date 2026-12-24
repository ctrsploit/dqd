//go:build linux

package main

import (
	"archive/tar"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ctrsploit/dqd/builder/spec"
	"github.com/ctrsploit/dqd/runtime/internal/agentproto"
)

type agentConfig struct {
	PortName    string   `json:"port_name"`
	ReadyProbes []string `json:"ready_probes"`
}

type readyTracker struct {
	mu      sync.RWMutex
	ready   bool
	probes  []string
	startAt time.Time
	notify  chan struct{}
}

func newReadyTracker(probes []string) *readyTracker {
	if len(probes) == 0 {
		probes = []string{"tcp://127.0.0.1:22"}
	}
	return &readyTracker{
		probes:  probes,
		startAt: time.Now(),
		notify:  make(chan struct{}, 1),
	}
}

func (rt *readyTracker) snapshot() (bool, []string, int64) {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	cp := append([]string(nil), rt.probes...)
	return rt.ready, cp, time.Since(rt.startAt).Milliseconds()
}

func (rt *readyTracker) run(stop <-chan struct{}) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		ok := checkAllProbes(rt.probes)
		rt.mu.Lock()
		changed := ok != rt.ready
		rt.ready = ok
		rt.mu.Unlock()
		if changed {
			select {
			case rt.notify <- struct{}{}:
			default:
			}
		}
		if ok {
			// Slow down polling once ready to minimize guest CPU usage.
			ticker.Reset(1 * time.Second)
		}
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
	}
}

func checkAllProbes(probes []string) bool {
	for _, p := range probes {
		if !checkOneProbe(p) {
			return false
		}
	}
	return true
}

func checkOneProbe(probe string) bool {
	switch {
	case strings.HasPrefix(probe, "tcp://"):
		addr := strings.TrimPrefix(probe, "tcp://")
		conn, err := net.DialTimeout("tcp", addr, 250*time.Millisecond)
		if err != nil {
			return false
		}
		defer conn.Close()
		// For SSH ports, verify sshd actually emits its SSH-2.0 banner so
		// READY only fires once sshd is genuinely accepting logins.
		if strings.HasSuffix(addr, ":22") {
			_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
			var hdr [4]byte
			n, err := io.ReadFull(conn, hdr[:])
			return err == nil && n == 4 && string(hdr[:]) == "SSH-"
		}
		return true
	case strings.HasPrefix(probe, "unix://"):
		sockPath := strings.TrimPrefix(probe, "unix://")
		conn, err := net.DialTimeout("unix", sockPath, 250*time.Millisecond)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	default:
		return false
	}
}

type serialSession struct {
	rw       io.ReadWriter
	writeMu  sync.Mutex
	putMu    sync.Mutex
	putPipes map[uint32]*io.PipeWriter
	cancelMu sync.Mutex
	cancels  map[uint32]context.CancelFunc
	done     chan struct{}
	tracker  *readyTracker
}

func (s *serialSession) writeFrame(f agentproto.Frame) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return agentproto.WriteFrame(s.rw, f)
}

func (s *serialSession) writeJSON(streamID uint32, typ uint8, v any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return agentproto.WriteJSON(s.rw, streamID, typ, v)
}

func (s *serialSession) sendReadyEvent() error {
	ready, probes, upMS := s.tracker.snapshot()
	return s.writeJSON(0, agentproto.FrameReady, agentproto.ReadyEvent{
		Ready:    ready,
		Probes:   probes,
		UptimeMS: upMS,
	})
}

func (s *serialSession) serve() error {
	// Announce agent presence & current readiness immediately on stream 0.
	if err := s.sendReadyEvent(); err != nil {
		return err
	}

	s.done = make(chan struct{})
	defer func() {
		close(s.done)
		s.cancelAllStreams()
	}()

	// Push readiness transitions immediately on stream 0, plus a 1s keepalive
	// so late-connecting bridges learn readiness right away.
	go func() {
		hb := time.NewTicker(1 * time.Second)
		defer hb.Stop()
		for {
			select {
			case <-s.done:
				return
			case <-s.tracker.notify:
				_ = s.sendReadyEvent()
			case <-hb.C:
				_ = s.sendReadyEvent()
			}
		}
	}()

	for {
		f, err := agentproto.ReadFrame(s.rw)
		if err != nil {
			s.closeAllPutPipes(err)
			return err
		}
		switch f.Type {
		case agentproto.FrameReq:
			var req agentproto.Request
			if jerr := json.Unmarshal(f.Payload, &req); jerr != nil {
				_ = s.writeJSON(f.StreamID, agentproto.FrameResp, agentproto.Response{
					OK:    false,
					Error: "invalid request json: " + jerr.Error(),
				})
				continue
			}
			s.dispatchReq(f.StreamID, req)
		case agentproto.FrameData:
			s.putMu.Lock()
			pw := s.putPipes[f.StreamID]
			s.putMu.Unlock()
			if pw != nil {
				if len(f.Payload) == 0 {
					_ = pw.Close()
					s.removePutPipe(f.StreamID)
				} else if _, werr := pw.Write(f.Payload); werr != nil {
					_ = pw.CloseWithError(werr)
					s.removePutPipe(f.StreamID)
				}
			}
		case agentproto.FrameClose:
			s.cancelStream(f.StreamID)
			s.putMu.Lock()
			pw := s.putPipes[f.StreamID]
			delete(s.putPipes, f.StreamID)
			s.putMu.Unlock()
			if pw != nil {
				_ = pw.CloseWithError(errors.New("stream closed by host"))
			}
		}
	}
}

func (s *serialSession) registerStream(streamID uint32) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancelMu.Lock()
	if s.cancels == nil {
		s.cancels = make(map[uint32]context.CancelFunc)
	}
	s.cancels[streamID] = cancel
	s.cancelMu.Unlock()
	return ctx, func() {
		cancel()
		s.cancelMu.Lock()
		delete(s.cancels, streamID)
		s.cancelMu.Unlock()
	}
}

func (s *serialSession) cancelStream(streamID uint32) {
	s.cancelMu.Lock()
	cancel := s.cancels[streamID]
	delete(s.cancels, streamID)
	s.cancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *serialSession) cancelAllStreams() {
	s.cancelMu.Lock()
	all := s.cancels
	s.cancels = make(map[uint32]context.CancelFunc)
	s.cancelMu.Unlock()
	for _, cancel := range all {
		cancel()
	}
}

func (s *serialSession) removePutPipe(streamID uint32) {
	s.putMu.Lock()
	delete(s.putPipes, streamID)
	s.putMu.Unlock()
}

func (s *serialSession) closeAllPutPipes(err error) {
	s.putMu.Lock()
	defer s.putMu.Unlock()
	for id, pw := range s.putPipes {
		_ = pw.CloseWithError(err)
		delete(s.putPipes, id)
	}
}

func (s *serialSession) dispatchReq(streamID uint32, req agentproto.Request) {
	switch req.Op {
	case "ping":
		ready, probes, _ := s.tracker.snapshot()
		go func() {
			_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{
				OK:     true,
				Ready:  ready,
				Probes: probes,
			})
		}()
	case "ready":
		ctx, cleanup := s.registerStream(streamID)
		go func() {
			defer cleanup()
			t := time.NewTicker(100 * time.Millisecond)
			defer t.Stop()
			for {
				ready, probes, _ := s.tracker.snapshot()
				if ready {
					_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{
						OK:     true,
						Ready:  true,
						Probes: probes,
					})
					return
				}
				select {
				case <-s.done:
					return
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		}()
	case "exec":
		ctx, cleanup := s.registerStream(streamID)
		go func() {
			defer cleanup()
			s.handleExec(ctx, streamID, req)
		}()
	case "put":
		pr, pw := io.Pipe()
		s.putMu.Lock()
		s.putPipes[streamID] = pw
		s.putMu.Unlock()
		go s.handlePut(streamID, req, pr)
	case "get":
		go s.handleGet(streamID, req)
	default:
		go func() {
			_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{
				OK:    false,
				Error: fmt.Sprintf("unsupported op %q", req.Op),
			})
		}()
	}
}

type frameChunkWriter struct {
	s        *serialSession
	streamID uint32
	typ      uint8
}

func (w *frameChunkWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		n := len(p)
		if n > agentproto.DataChunkSize {
			n = agentproto.DataChunkSize
		}
		chunk := make([]byte, n)
		copy(chunk, p[:n])
		if err := w.s.writeFrame(agentproto.Frame{
			StreamID: w.streamID,
			Type:     w.typ,
			Payload:  chunk,
		}); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

func (s *serialSession) handleExec(ctx context.Context, streamID uint32, req agentproto.Request) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", req.Cmd)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 500 * time.Millisecond
	cmd.Dir = "/root"
	cmd.Env = []string{
		"HOME=/root",
		"USER=root",
		"LOGNAME=root",
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"TERM=xterm",
	}
	cmd.Stdout = &frameChunkWriter{s: s, streamID: streamID, typ: agentproto.FrameData}
	cmd.Stderr = &frameChunkWriter{s: s, streamID: streamID, typ: agentproto.FrameStderr}

	err := cmd.Run()
	exitCode := 0
	errMsg := ""
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = 127
			errMsg = err.Error()
		}
	}
	_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{
		OK:       exitCode == 0 && errMsg == "",
		ExitCode: exitCode,
		Error:    errMsg,
	})
}

func resolveGuestPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "." {
		return "/root"
	}
	if strings.HasPrefix(raw, "/") {
		return filepath.Clean(raw)
	}
	return filepath.Clean(filepath.Join("/root", raw))
}

func (s *serialSession) handlePut(streamID uint32, req agentproto.Request, data io.ReadCloser) {
	defer data.Close()
	defer s.removePutPipe(streamID)

	dst := resolveGuestPath(req.Path)
	if req.Recursive {
		if err := extractTarToDir(data, dst); err != nil {
			_, _ = io.Copy(io.Discard, data)
			_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{OK: false, Error: err.Error()})
			return
		}
		_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{OK: true})
		return
	}

	if fi, err := os.Stat(dst); err == nil && fi.IsDir() && req.BaseName != "" {
		dst = filepath.Join(dst, filepath.Base(req.BaseName))
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		_, _ = io.Copy(io.Discard, data)
		_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{OK: false, Error: err.Error()})
		return
	}
	mode := os.FileMode(req.Mode)
	if mode == 0 {
		mode = 0o644
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		_, _ = io.Copy(io.Discard, data)
		_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{OK: false, Error: err.Error()})
		return
	}
	n, copyErr := io.Copy(f, data)
	chmodErr := f.Chmod(mode)
	closeErr := f.Close()
	if err := errors.Join(copyErr, chmodErr, closeErr); err != nil {
		_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{OK: false, Error: err.Error()})
		return
	}
	_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{OK: true, Size: n, Mode: uint32(mode)})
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
			_, copyErr := io.Copy(f, tr)
			chmodErr := f.Chmod(mode)
			closeErr := f.Close()
			if err := errors.Join(copyErr, chmodErr, closeErr); err != nil {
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

func (s *serialSession) handleGet(streamID uint32, req agentproto.Request) {
	src := resolveGuestPath(req.Path)
	info, err := os.Stat(src)
	if err != nil {
		_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{OK: false, Error: err.Error()})
		return
	}
	w := &frameChunkWriter{s: s, streamID: streamID, typ: agentproto.FrameData}
	if !info.IsDir() {
		f, err := os.Open(src)
		if err != nil {
			_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{OK: false, Error: err.Error()})
			return
		}
		n, copyErr := io.Copy(w, f)
		_ = f.Close()
		if copyErr != nil {
			_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{OK: false, Error: copyErr.Error()})
			return
		}
		_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{
			OK:    true,
			IsDir: false,
			Mode:  uint32(info.Mode().Perm()),
			Size:  n,
		})
		return
	}
	if !req.Recursive {
		_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{
			OK:    false,
			Error: fmt.Sprintf("remote path %q is a directory (pass -r)", req.Path),
		})
		return
	}

	tw := tar.NewWriter(w)
	walkErr := filepath.WalkDir(src, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		rel, err := filepath.Rel(src, p)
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
	closeErr := tw.Close()
	if err := errors.Join(walkErr, closeErr); err != nil {
		_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{OK: false, Error: err.Error()})
		return
	}
	_ = s.writeJSON(streamID, agentproto.FrameResp, agentproto.Response{OK: true, IsDir: true})
}

func findVirtioPortDevice(portName string) (string, error) {
	symlinkPath := filepath.Join("/dev/virtio-ports", portName)
	if _, err := os.Stat(symlinkPath); err == nil {
		return symlinkPath, nil
	}
	entries, err := os.ReadDir("/sys/class/virtio-ports")
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		nameBytes, rerr := os.ReadFile(filepath.Join("/sys/class/virtio-ports", e.Name(), "name"))
		if rerr != nil {
			continue
		}
		if strings.TrimSpace(string(nameBytes)) == portName {
			devPath := filepath.Join("/dev", e.Name())
			if _, serr := os.Stat(devPath); serr == nil {
				return devPath, nil
			}
		}
	}
	return "", fmt.Errorf("virtio-serial port %q not found", portName)
}

func loadConfig(cfgPath string) agentConfig {
	cfg := agentConfig{
		PortName:    spec.DefaultAgentPortName,
		ReadyProbes: []string{"tcp://127.0.0.1:22"},
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return cfg
	}
	_ = json.Unmarshal(data, &cfg)
	if cfg.PortName == "" {
		cfg.PortName = spec.DefaultAgentPortName
	}
	if len(cfg.ReadyProbes) == 0 {
		cfg.ReadyProbes = []string{"tcp://127.0.0.1:22"}
	}
	return cfg
}

func main() {
	var cfgPath string
	var devOverride string
	flag.StringVar(&cfgPath, "config", "/etc/dqd-agent.json", "Path to dqd-agent JSON config")
	flag.StringVar(&devOverride, "device", "", "Optional explicit character device or Unix socket path (for testing)")
	flag.Parse()

	cfg := loadConfig(cfgPath)
	tracker := newReadyTracker(cfg.ReadyProbes)
	stop := make(chan struct{})
	defer close(stop)
	go tracker.run(stop)

	for {
		var rw io.ReadWriteCloser
		var err error
		if devOverride != "" {
			if strings.HasPrefix(devOverride, "unix://") {
				rw, err = net.Dial("unix", strings.TrimPrefix(devOverride, "unix://"))
			} else {
				rw, err = os.OpenFile(devOverride, os.O_RDWR, 0)
			}
		} else {
			var devPath string
			devPath, err = findVirtioPortDevice(cfg.PortName)
			if err == nil {
				rw, err = os.OpenFile(devPath, os.O_RDWR, 0)
			}
		}
		if err != nil {
			time.Sleep(200 * time.Millisecond)
			continue
		}

		// Buffer reads cleanly while writing frames directly to the char device.
		brw := struct {
			io.Reader
			io.Writer
		}{
			Reader: bufio.NewReaderSize(rw, 64*1024),
			Writer: rw,
		}
		sess := &serialSession{
			rw:       brw,
			putPipes: make(map[uint32]*io.PipeWriter),
			tracker:  tracker,
		}
		err = sess.serve()
		_ = rw.Close()
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, syscall.EPIPE) && !errors.Is(err, syscall.ENXIO) {
			fmt.Fprintf(os.Stderr, "[dqd-agent] session closed: %v\n", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
