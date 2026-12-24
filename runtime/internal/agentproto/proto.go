package agentproto

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
)

const (
	FrameReady  uint8 = 1
	FrameReq    uint8 = 2
	FrameData   uint8 = 3
	FrameStderr uint8 = 4
	FrameResp   uint8 = 5
	FrameClose  uint8 = 6

	HeaderSize      = 9
	MaxFramePayload = 1 << 20 // 1 MiB
	DataChunkSize   = 32 * 1024
)

// Frame is the length-prefixed unit multiplexed over virtio-serial and the
// container TCP bridge. StreamID 0 carries control/readiness events; StreamID >= 1
// identifies individual RPC calls.
type Frame struct {
	StreamID uint32
	Type     uint8
	Payload  []byte
}

// ReadyEvent is emitted on StreamID 0 by dqd-agent when guest probes transition.
type ReadyEvent struct {
	Ready    bool     `json:"ready"`
	Probes   []string `json:"probes,omitempty"`
	UptimeMS int64    `json:"uptime_ms,omitempty"`
}

// Request is sent as a FrameReq payload from CLI -> bridge -> dqd-agent.
type Request struct {
	Op        string `json:"op"` // "ping", "ready", "exec", "put", "get"
	Token     string `json:"token,omitempty"`
	Cmd       string `json:"cmd,omitempty"`
	Path      string `json:"path,omitempty"`
	BaseName  string `json:"base_name,omitempty"`
	Mode      uint32 `json:"mode,omitempty"`
	Recursive bool   `json:"recursive,omitempty"`
}

// Response is the terminal FrameResp payload for an RPC stream.
type Response struct {
	OK       bool     `json:"ok"`
	ExitCode int      `json:"exit_code,omitempty"`
	Error    string   `json:"error,omitempty"`
	Mode     uint32   `json:"mode,omitempty"`
	IsDir    bool     `json:"is_dir,omitempty"`
	Size     int64    `json:"size,omitempty"`
	Ready    bool     `json:"ready,omitempty"`
	Probes   []string `json:"probes,omitempty"`
}

// WriteFrame encodes f into a single contiguous write to w.
func WriteFrame(w io.Writer, f Frame) error {
	if len(f.Payload) > MaxFramePayload {
		return fmt.Errorf("agent frame payload too large (%d > %d)", len(f.Payload), MaxFramePayload)
	}
	buf := make([]byte, HeaderSize+len(f.Payload))
	binary.BigEndian.PutUint32(buf[0:4], f.StreamID)
	buf[4] = f.Type
	binary.BigEndian.PutUint32(buf[5:9], uint32(len(f.Payload)))
	copy(buf[HeaderSize:], f.Payload)
	_, err := w.Write(buf)
	return err
}

// WriteJSON marshals v as JSON and writes it as a single frame.
func WriteJSON(w io.Writer, streamID uint32, typ uint8, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return WriteFrame(w, Frame{StreamID: streamID, Type: typ, Payload: b})
}

// ReadFrame decodes the next frame from r.
func ReadFrame(r io.Reader) (Frame, error) {
	var hdr [HeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return Frame{}, err
	}
	streamID := binary.BigEndian.Uint32(hdr[0:4])
	typ := hdr[4]
	length := binary.BigEndian.Uint32(hdr[5:9])
	if length > MaxFramePayload {
		return Frame{}, fmt.Errorf("agent frame length %d exceeds max %d", length, MaxFramePayload)
	}
	var payload []byte
	if length > 0 {
		payload = make([]byte, length)
		if _, err := io.ReadFull(r, payload); err != nil {
			return Frame{}, err
		}
	}
	return Frame{
		StreamID: streamID,
		Type:     typ,
		Payload:  payload,
	}, nil
}
