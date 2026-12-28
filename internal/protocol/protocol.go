package protocol

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
)

const (
	ProtoVersion  = 1
	MaxFrameBytes = 16 * 1024 * 1024 // 16 MiB cap per control frame
)

// Message types on the control/input TLS 1.3 channel.
const (
	MsgHello          uint8 = 0x01
	MsgPairRequest    uint8 = 0x02
	MsgPairChallenge  uint8 = 0x03
	MsgPairVerify     uint8 = 0x04
	MsgPairResult     uint8 = 0x05
	MsgEnterScreen    uint8 = 0x10
	MsgLeaveScreen    uint8 = 0x11
	MsgMouseMoveRel   uint8 = 0x12
	MsgMouseMoveAbs   uint8 = 0x13
	MsgMouseButton    uint8 = 0x14
	MsgMouseWheel     uint8 = 0x15
	MsgKeyEvent       uint8 = 0x16
	MsgReclaimControl uint8 = 0x17
	MsgMouseSync      uint8 = 0x18 // idempotent cumulative (epoch, cumX, cumY) sync before clicks
	MsgClipboardMeta  uint8 = 0x20
	MsgTransferOffer  uint8 = 0x30
	MsgTransferCancel uint8 = 0x31
	MsgTransferAck    uint8 = 0x32
	MsgEdgeDragFX     uint8 = 0x33
	MsgTopologySync   uint8 = 0x40
	MsgPing           uint8 = 0x50
	MsgPong           uint8 = 0x51
)

// Mouse button constants.
const (
	MouseLeft   uint8 = 1
	MouseRight  uint8 = 2
	MouseMiddle uint8 = 3
	MouseX1     uint8 = 4
	MouseX2     uint8 = 5
)

// Modifier bitmask constants for key events.
const (
	ModShift uint16 = 1 << 0
	ModCtrl  uint16 = 1 << 1
	ModAlt   uint16 = 1 << 2
	ModMeta  uint16 = 1 << 3 // Command on macOS, Win key on Windows
)

// Frame is a decoded wire message.
type Frame struct {
	Type    uint8
	Payload []byte
}

// WriteFrame writes a length-prefixed binary frame.
func WriteFrame(w io.Writer, msgType uint8, payload []byte) error {
	if len(payload) > MaxFrameBytes {
		return fmt.Errorf("frame too large: %d", len(payload))
	}
	var hdr [5]byte
	hdr[0] = msgType
	binary.BigEndian.PutUint32(hdr[1:5], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

// ReadFrame reads a length-prefixed binary frame.
func ReadFrame(r io.Reader) (Frame, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return Frame{}, err
	}
	n := binary.BigEndian.Uint32(hdr[1:5])
	if n > MaxFrameBytes {
		return Frame{}, fmt.Errorf("incoming frame exceeds limit: %d", n)
	}
	var payload []byte
	if n > 0 {
		payload = make([]byte, n)
		if _, err := io.ReadFull(r, payload); err != nil {
			return Frame{}, err
		}
	}
	return Frame{Type: hdr[0], Payload: payload}, nil
}

// WriteJSON marshals v as JSON and writes it as a frame.
func WriteJSON(w io.Writer, msgType uint8, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return WriteFrame(w, msgType, b)
}

// DecodeJSON unmarshals a frame payload into dst.
func DecodeJSON(payload []byte, dst any) error {
	return json.Unmarshal(payload, dst)
}

// Compact binary input encoders/decoders (zero JSON overhead on 120Hz mouse stream).

func EncodeMouseRel(dx, dy int16) []byte {
	var b [4]byte
	binary.BigEndian.PutUint16(b[0:2], uint16(dx))
	binary.BigEndian.PutUint16(b[2:4], uint16(dy))
	return b[:]
}

func DecodeMouseRel(b []byte) (dx, dy int16, err error) {
	if len(b) != 4 {
		return 0, 0, fmt.Errorf("invalid mouse rel len %d", len(b))
	}
	return int16(binary.BigEndian.Uint16(b[0:2])), int16(binary.BigEndian.Uint16(b[2:4])), nil
}

func EncodeMouseAbs(normX, normY float32) []byte {
	var b [8]byte
	binary.BigEndian.PutUint32(b[0:4], math.Float32bits(normX))
	binary.BigEndian.PutUint32(b[4:8], math.Float32bits(normY))
	return b[:]
}

func DecodeMouseAbs(b []byte) (normX, normY float32, err error) {
	if len(b) != 8 {
		return 0, 0, fmt.Errorf("invalid mouse abs len %d", len(b))
	}
	return math.Float32frombits(binary.BigEndian.Uint32(b[0:4])),
		math.Float32frombits(binary.BigEndian.Uint32(b[4:8])), nil
}

func EncodeMouseButton(button uint8, down bool) []byte {
	var d uint8
	if down {
		d = 1
	}
	return []byte{button, d}
}

func DecodeMouseButton(b []byte) (button uint8, down bool, err error) {
	if len(b) != 2 {
		return 0, false, fmt.Errorf("invalid mouse button len %d", len(b))
	}
	return b[0], b[1] != 0, nil
}

func EncodeMouseWheel(dx, dy int16) []byte {
	var b [4]byte
	binary.BigEndian.PutUint16(b[0:2], uint16(dx))
	binary.BigEndian.PutUint16(b[2:4], uint16(dy))
	return b[:]
}

func DecodeMouseWheel(b []byte) (dx, dy int16, err error) {
	if len(b) != 4 {
		return 0, 0, fmt.Errorf("invalid mouse wheel len %d", len(b))
	}
	return int16(binary.BigEndian.Uint16(b[0:2])), int16(binary.BigEndian.Uint16(b[2:4])), nil
}

func EncodeKeyEvent(hid uint16, down bool, mods uint16) []byte {
	var b [5]byte
	binary.BigEndian.PutUint16(b[0:2], hid)
	if down {
		b[2] = 1
	}
	binary.BigEndian.PutUint16(b[3:5], mods)
	return b[:]
}

func DecodeKeyEvent(b []byte) (hid uint16, down bool, mods uint16, err error) {
	if len(b) != 5 {
		return 0, false, 0, fmt.Errorf("invalid key event len %d", len(b))
	}
	return binary.BigEndian.Uint16(b[0:2]), b[2] != 0, binary.BigEndian.Uint16(b[3:5]), nil
}

// EncodeMouseSync encodes an idempotent cumulative cursor state (epoch, moveSeq, cumX, cumY).
func EncodeMouseSync(epoch uint16, moveSeq uint32, cumX, cumY int32) []byte {
	var b [14]byte
	binary.BigEndian.PutUint16(b[0:2], epoch)
	binary.BigEndian.PutUint32(b[2:6], moveSeq)
	binary.BigEndian.PutUint32(b[6:10], uint32(cumX))
	binary.BigEndian.PutUint32(b[10:14], uint32(cumY))
	return b[:]
}

func DecodeMouseSync(b []byte) (epoch uint16, moveSeq uint32, cumX, cumY int32, err error) {
	if len(b) != 14 {
		return 0, 0, 0, 0, fmt.Errorf("invalid mouse sync len %d", len(b))
	}
	return binary.BigEndian.Uint16(b[0:2]),
		binary.BigEndian.Uint32(b[2:6]),
		int32(binary.BigEndian.Uint32(b[6:10])),
		int32(binary.BigEndian.Uint32(b[10:14])), nil
}

// JSON control payloads.

type HelloPayload struct {
	ProtoVer    int    `json:"protoVer"`
	DeviceID    string `json:"deviceId"`
	Name        string `json:"name"`
	OS          string `json:"os"`
	ScreenW     int    `json:"screenW"`
	ScreenH     int    `json:"screenH"`
	DataPort    int    `json:"dataPort"`
	ControlPort int    `json:"controlPort"`
	UDPPort     int    `json:"udpPort,omitempty"`
}

type PairRequestPayload struct {
	DeviceID string `json:"deviceId"`
	Name     string `json:"name"`
	OS       string `json:"os"`
}

type PairChallengePayload struct {
	SessionID string `json:"sessionId"`
	Name      string `json:"name"`
}

type PairVerifyPayload struct {
	SessionID string `json:"sessionId"`
	Proof     string `json:"proof"`
}

type PairResultPayload struct {
	Accepted bool   `json:"accepted"`
	Reason   string `json:"reason,omitempty"`
}

type ScreenTransitionPayload struct {
	Edge    string  `json:"edge"`            // edge being entered or left ("left","right","top","bottom")
	NormPos float32 `json:"normPos"`         // 0.0 .. 1.0 along the edge
	Epoch   uint16  `json:"epoch,omitempty"` // monotonic control-session epoch for cumulative UDP sync
}

type TopologySyncPayload struct {
	// Edge on the SENDER's screen that points to the receiver.
	// Receiver automatically links Edge.Opposite() back to sender.
	SenderEdge string `json:"senderEdge"`
	Unlink     bool   `json:"unlink,omitempty"`
}

type ClipboardMetaPayload struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"` // "text" | "image" | "files"
	Hash       string `json:"hash"`
	Size       int64  `json:"size"`
	Text       string `json:"text,omitempty"`       // inline for small UTF-8 text
	TransferID string `json:"transferId,omitempty"` // bulk stream ID for images/files
}

type TransferItemMeta struct {
	RelPath string `json:"relPath"`
	Size    int64  `json:"size"`
	IsDir   bool   `json:"isDir"`
}

type TransferOfferPayload struct {
	TransferID string             `json:"transferId"`
	Source     string             `json:"source"` // "drag" | "clipboard" | "manual"
	TotalBytes int64              `json:"totalBytes"`
	Items      []TransferItemMeta `json:"items"`
	EnterEdge  string             `json:"enterEdge,omitempty"`
	NormPos    float32            `json:"normPos,omitempty"`
	ClipHash   string             `json:"clipHash,omitempty"`
}

type TransferCancelPayload struct {
	TransferID string `json:"transferId"`
}

type TransferAckPayload struct {
	TransferID string   `json:"transferId"`
	OK         bool     `json:"ok"`
	Error      string   `json:"error,omitempty"`
	SavedPaths []string `json:"savedPaths,omitempty"`
}

// EdgeDragFXPayload synchronizes glowing edge portal visuals across both screens in real time.
type EdgeDragFXPayload struct {
	Edge    string  `json:"edge"`           // edge on the RECEIVER's screen ("left","right","top","bottom")
	NormPos float32 `json:"normPos"`        // 0.0 .. 1.0 along the edge (tracks dragged cursor height)
	Phase   string  `json:"phase"`          // "idle" | "armed" | "hover" | "burst"
	Peer    string  `json:"peer,omitempty"` // sender device name
}
