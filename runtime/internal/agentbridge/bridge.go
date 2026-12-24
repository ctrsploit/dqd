package agentbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ctrsploit/dqd/runtime/internal/agentproto"
)

// Bridge multiplexes host-facing TCP connections (container :2222) over QEMU's
// single virtio-serial Unix domain socket (/tmp/dqd-agent.sock).
type Bridge struct {
	sockPath string
	listenOn string
	token    string

	ln     net.Listener
	cancel context.CancelFunc
	wg     sync.WaitGroup

	serialMu   sync.Mutex
	serialConn net.Conn
	guestSeen  bool

	readyMu     sync.RWMutex
	guestReady  bool
	guestProbes []string
	readyWaiter []chan struct{}

	streamsMu sync.Mutex
	streams   map[uint32]*streamSink
	nextID    uint32
}

type streamSink struct {
	conn    net.Conn
	writeMu sync.Mutex
	done    chan struct{}
	once    sync.Once
}

func (s *streamSink) closeDone() {
	s.once.Do(func() { close(s.done) })
}

// Start launches the TCP listener and begins connecting to QEMU's virtio-serial
// Unix socket in the background.
func Start(parent context.Context, unixSockPath, tcpListenAddr, token string) (*Bridge, error) {
	ln, err := net.Listen("tcp", tcpListenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen agent bridge %s: %w", tcpListenAddr, err)
	}
	ctx, cancel := context.WithCancel(parent)
	b := &Bridge{
		sockPath: unixSockPath,
		listenOn: ln.Addr().String(),
		token:    token,
		ln:       ln,
		cancel:   cancel,
		streams:  make(map[uint32]*streamSink),
	}

	b.wg.Add(2)
	go func() {
		defer b.wg.Done()
		b.serialLoop(ctx)
	}()
	go func() {
		defer b.wg.Done()
		b.acceptLoop(ctx)
	}()
	return b, nil
}

// Addr returns the bound TCP address (useful when listening on :0 in tests).
func (b *Bridge) Addr() string {
	return b.listenOn
}

// Close shuts down the listener and active connections.
func (b *Bridge) Close() {
	b.cancel()
	_ = b.ln.Close()
	b.serialMu.Lock()
	if b.serialConn != nil {
		_ = b.serialConn.Close()
	}
	b.serialMu.Unlock()
	b.wg.Wait()
}

func (b *Bridge) setGuestReady(ready bool, probes []string) {
	b.readyMu.Lock()
	b.guestReady = ready
	b.guestProbes = append([]string(nil), probes...)
	if ready && len(b.readyWaiter) > 0 {
		for _, ch := range b.readyWaiter {
			close(ch)
		}
		b.readyWaiter = nil
	}
	b.readyMu.Unlock()
}

func (b *Bridge) readyState() (bool, []string) {
	b.readyMu.RLock()
	defer b.readyMu.RUnlock()
	return b.guestReady, append([]string(nil), b.guestProbes...)
}

func (b *Bridge) waitReadyChan() (alreadyReady bool, probes []string, ch chan struct{}) {
	b.readyMu.Lock()
	defer b.readyMu.Unlock()
	if b.guestReady {
		return true, append([]string(nil), b.guestProbes...), nil
	}
	w := make(chan struct{})
	b.readyWaiter = append(b.readyWaiter, w)
	return false, nil, w
}

func (b *Bridge) cancelReadyWaiter(w chan struct{}) {
	b.readyMu.Lock()
	defer b.readyMu.Unlock()
	for i, cand := range b.readyWaiter {
		if cand == w {
			b.readyWaiter = append(b.readyWaiter[:i], b.readyWaiter[i+1:]...)
			return
		}
	}
}

func (b *Bridge) writeToSerial(f agentproto.Frame) error {
	b.serialMu.Lock()
	defer b.serialMu.Unlock()
	if b.serialConn == nil || !b.guestSeen {
		return errors.New("guest dqd-agent not connected")
	}
	return agentproto.WriteFrame(b.serialConn, f)
}

func (b *Bridge) serialLoop(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		conn, err := (&net.Dialer{Timeout: 500 * time.Millisecond}).DialContext(ctx, "unix", b.sockPath)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}

		b.serialMu.Lock()
		b.serialConn = conn
		b.guestSeen = false
		b.serialMu.Unlock()

		br := bufio.NewReaderSize(conn, 64*1024)
		for {
			f, rerr := agentproto.ReadFrame(br)
			if rerr != nil {
				break
			}
			b.serialMu.Lock()
			b.guestSeen = true
			b.serialMu.Unlock()

			if f.StreamID == 0 {
				if f.Type == agentproto.FrameReady {
					var ev agentproto.ReadyEvent
					if json.Unmarshal(f.Payload, &ev) == nil {
						b.setGuestReady(ev.Ready, ev.Probes)
					}
				}
				continue
			}

			b.streamsMu.Lock()
			sink := b.streams[f.StreamID]
			if f.Type == agentproto.FrameResp || f.Type == agentproto.FrameClose {
				delete(b.streams, f.StreamID)
			}
			b.streamsMu.Unlock()

			if sink != nil {
				sink.writeMu.Lock()
				_ = agentproto.WriteFrame(sink.conn, agentproto.Frame{
					StreamID: 1,
					Type:     f.Type,
					Payload:  f.Payload,
				})
				sink.writeMu.Unlock()
				if f.Type == agentproto.FrameResp || f.Type == agentproto.FrameClose {
					sink.closeDone()
				}
			}
		}

		_ = conn.Close()
		b.serialMu.Lock()
		if b.serialConn == conn {
			b.serialConn = nil
			b.guestSeen = false
		}
		b.serialMu.Unlock()
		b.setGuestReady(false, nil)
		b.failAllStreams("virtio-serial connection reset")

		select {
		case <-ctx.Done():
			return
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (b *Bridge) failAllStreams(msg string) {
	b.streamsMu.Lock()
	pending := b.streams
	b.streams = make(map[uint32]*streamSink)
	b.streamsMu.Unlock()
	for _, sink := range pending {
		sink.writeMu.Lock()
		_ = agentproto.WriteJSON(sink.conn, 1, agentproto.FrameResp, agentproto.Response{
			OK:    false,
			Error: msg,
		})
		sink.writeMu.Unlock()
		sink.closeDone()
	}
}

func (b *Bridge) acceptLoop(ctx context.Context) {
	for {
		conn, err := b.ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		b.wg.Add(1)
		go func(c net.Conn) {
			defer b.wg.Done()
			b.handleClient(ctx, c)
		}(conn)
	}
}

func (b *Bridge) handleClient(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	br := bufio.NewReaderSize(conn, 64*1024)

	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	first, err := agentproto.ReadFrame(br)
	if err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	if first.Type != agentproto.FrameReq {
		_ = agentproto.WriteJSON(conn, 1, agentproto.FrameResp, agentproto.Response{
			OK:    false,
			Error: "expected initial FrameReq",
		})
		return
	}
	var req agentproto.Request
	if err := json.Unmarshal(first.Payload, &req); err != nil {
		_ = agentproto.WriteJSON(conn, 1, agentproto.FrameResp, agentproto.Response{
			OK:    false,
			Error: "invalid request json: " + err.Error(),
		})
		return
	}
	if b.token != "" && req.Token != b.token {
		_ = agentproto.WriteJSON(conn, 1, agentproto.FrameResp, agentproto.Response{
			OK:    false,
			Error: "unauthorized agent token",
		})
		return
	}

	// Serve op="ready" directly from the StreamID 0 push tracker so `dqd ready`
	// can attach immediately after container start before guest dqd-agent opens
	// /dev/virtio-ports and wakes up within milliseconds of READY arriving.
	if req.Op == "ready" {
		if ready, probes, ch := b.waitReadyChan(); ready {
			_ = agentproto.WriteJSON(conn, 1, agentproto.FrameResp, agentproto.Response{
				OK:     true,
				Ready:  true,
				Probes: probes,
			})
			return
		} else {
			clientClosed := make(chan struct{})
			go func() {
				_, _ = agentproto.ReadFrame(br)
				close(clientClosed)
			}()
			select {
			case <-ch:
				_, probes := b.readyState()
				_ = agentproto.WriteJSON(conn, 1, agentproto.FrameResp, agentproto.Response{
					OK:     true,
					Ready:  true,
					Probes: probes,
				})
			case <-clientClosed:
				b.cancelReadyWaiter(ch)
			case <-ctx.Done():
				b.cancelReadyWaiter(ch)
				_ = agentproto.WriteJSON(conn, 1, agentproto.FrameResp, agentproto.Response{
					OK:    false,
					Error: "bridge shutting down",
				})
			}
			return
		}
	}

	streamID := atomic.AddUint32(&b.nextID, 1)
	if streamID == 0 {
		streamID = atomic.AddUint32(&b.nextID, 1)
	}
	sink := &streamSink{
		conn: conn,
		done: make(chan struct{}),
	}
	b.streamsMu.Lock()
	b.streams[streamID] = sink
	b.streamsMu.Unlock()
	defer func() {
		b.streamsMu.Lock()
		delete(b.streams, streamID)
		b.streamsMu.Unlock()
	}()

	if err := b.writeToSerial(agentproto.Frame{
		StreamID: streamID,
		Type:     agentproto.FrameReq,
		Payload:  first.Payload,
	}); err != nil {
		_ = agentproto.WriteJSON(conn, 1, agentproto.FrameResp, agentproto.Response{
			OK:    false,
			Error: err.Error(),
		})
		return
	}

	// Forward subsequent streaming frames (e.g. put data chunks / close) until
	// the guest sends FrameResp or client disconnects. For non-put operations,
	// watch client disconnect and send FrameClose so guest cancels orphaned execs.
	if req.Op == "put" {
		go func() {
			for {
				f, rerr := agentproto.ReadFrame(br)
				if rerr != nil {
					_ = b.writeToSerial(agentproto.Frame{StreamID: streamID, Type: agentproto.FrameClose})
					return
				}
				if werr := b.writeToSerial(agentproto.Frame{
					StreamID: streamID,
					Type:     f.Type,
					Payload:  f.Payload,
				}); werr != nil {
					return
				}
				if f.Type == agentproto.FrameData && len(f.Payload) == 0 {
					return
				}
			}
		}()
	} else {
		go func() {
			_, _ = agentproto.ReadFrame(br)
			select {
			case <-sink.done:
			default:
				_ = b.writeToSerial(agentproto.Frame{StreamID: streamID, Type: agentproto.FrameClose})
			}
		}()
	}

	select {
	case <-sink.done:
	case <-ctx.Done():
	}
}
