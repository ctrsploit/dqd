package agentclient

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

func TestFallbackOnClosedOrDockerProxyEOFPort(t *testing.T) {
	// Simulate Docker's docker-proxy accepting TCP on an unpublished container
	// service port and immediately closing with EOF.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	_, port, _ := net.SplitHostPort(ln.Addr().String())
	cfg := Config{Port: port}

	if err := Exec(context.Background(), cfg, "uname -a", nil, nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Exec on immediate-EOF port: got %v, want ErrUnavailable", err)
	}
	attached := false
	if _, err := WaitReady(context.Background(), cfg, 5*time.Second, func() { attached = true }); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("WaitReady on immediate-EOF port: got %v, want ErrUnavailable", err)
	}
	if attached {
		t.Fatalf("onAttached must not fire on immediate-EOF non-agent port")
	}
}
