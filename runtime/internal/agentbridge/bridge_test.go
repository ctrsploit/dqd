package agentbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/ctrsploit/dqd/runtime/internal/agentproto"
)

func TestBridgeReadyPushAndExecMultiplex(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "dqd-agent.sock")
	unixLn, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer unixLn.Close()

	// Simulated guest dqd-agent side over the Unix socket (acting as QEMU chardev).
	guestDone := make(chan struct{})
	go func() {
		defer close(guestDone)
		conn, err := unixLn.Accept()
		if err != nil {
			return
		}
		defer conn.Close()

		// Simulate guest booting for 150ms, then reporting READY on stream 0.
		_ = agentproto.WriteJSON(conn, 0, agentproto.FrameReady, agentproto.ReadyEvent{
			Ready:  false,
			Probes: []string{"tcp://127.0.0.1:22"},
		})
		time.Sleep(150 * time.Millisecond)
		_ = agentproto.WriteJSON(conn, 0, agentproto.FrameReady, agentproto.ReadyEvent{
			Ready:  true,
			Probes: []string{"tcp://127.0.0.1:22"},
		})

		br := bufio.NewReader(conn)
		for {
			f, err := agentproto.ReadFrame(br)
			if err != nil {
				return
			}
			if f.Type == agentproto.FrameReq {
				var req agentproto.Request
				_ = json.Unmarshal(f.Payload, &req)
				if req.Op == "exec" {
					_ = agentproto.WriteFrame(conn, agentproto.Frame{
						StreamID: f.StreamID,
						Type:     agentproto.FrameData,
						Payload:  []byte("echo:" + req.Cmd),
					})
					_ = agentproto.WriteJSON(conn, f.StreamID, agentproto.FrameResp, agentproto.Response{
						OK:       true,
						ExitCode: 0,
					})
				}
			}
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bridge, err := Start(ctx, sockPath, "127.0.0.1:0", "secret-tok")
	if err != nil {
		t.Fatalf("Start bridge: %v", err)
	}
	defer bridge.Close()

	// 1. Connect immediately for op="ready" before guest transitions to READY.
	start := time.Now()
	c1, err := net.DialTimeout("tcp", bridge.Addr(), time.Second)
	if err != nil {
		t.Fatalf("dial ready: %v", err)
	}
	defer c1.Close()
	if err := agentproto.WriteJSON(c1, 1, agentproto.FrameReq, agentproto.Request{
		Op:    "ready",
		Token: "secret-tok",
	}); err != nil {
		t.Fatalf("write ready req: %v", err)
	}
	respFrame, err := agentproto.ReadFrame(c1)
	if err != nil {
		t.Fatalf("read ready resp: %v", err)
	}
	var readyResp agentproto.Response
	if err := json.Unmarshal(respFrame.Payload, &readyResp); err != nil || !readyResp.OK || !readyResp.Ready {
		t.Fatalf("unexpected ready resp: %+v (err=%v)", readyResp, err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("ready wakeup took too long: %s", elapsed)
	}

	// 2. Run exec over the bridge.
	c2, err := net.DialTimeout("tcp", bridge.Addr(), time.Second)
	if err != nil {
		t.Fatalf("dial exec: %v", err)
	}
	defer c2.Close()
	if err := agentproto.WriteJSON(c2, 1, agentproto.FrameReq, agentproto.Request{
		Op:    "exec",
		Token: "secret-tok",
		Cmd:   "uname -a",
	}); err != nil {
		t.Fatalf("write exec req: %v", err)
	}
	dataF, err := agentproto.ReadFrame(c2)
	if err != nil || dataF.Type != agentproto.FrameData || string(dataF.Payload) != "echo:uname -a" {
		t.Fatalf("unexpected exec stdout frame: %+v err=%v", dataF, err)
	}
	doneF, err := agentproto.ReadFrame(c2)
	if err != nil || doneF.Type != agentproto.FrameResp {
		t.Fatalf("unexpected exec done frame: %+v err=%v", doneF, err)
	}

	// 3. Reject invalid token cleanly.
	c3, err := net.DialTimeout("tcp", bridge.Addr(), time.Second)
	if err != nil {
		t.Fatalf("dial bad token: %v", err)
	}
	defer c3.Close()
	_ = agentproto.WriteJSON(c3, 1, agentproto.FrameReq, agentproto.Request{Op: "ready", Token: "wrong"})
	badF, err := agentproto.ReadFrame(c3)
	if err != nil {
		t.Fatalf("read bad token resp: %v", err)
	}
	var badResp agentproto.Response
	_ = json.Unmarshal(badF.Payload, &badResp)
	if badResp.OK {
		t.Fatalf("expected unauthorized response, got OK")
	}
}
