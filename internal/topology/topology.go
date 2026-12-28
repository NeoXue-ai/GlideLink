package topology

import (
	"sync"

	"github.com/NeoXue-ai/GlideLink/internal/identity"
)

// Mode represents the local device's cursor ownership state.
type Mode string

const (
	ModeLocal              Mode = "local"
	ModeControllingRemote  Mode = "controlling_remote"
	ModeControlledByRemote Mode = "controlled_by_remote"
)

// StateSnapshot summarizes current ownership for UI & logging.
type StateSnapshot struct {
	Mode       Mode          `json:"mode"`
	ActivePeer string        `json:"activePeer,omitempty"`
	ActiveEdge identity.Edge `json:"activeEdge,omitempty"`
}

// StateMachine arbitrates symmetric P2P screen transitions and touch-to-drive reclaim.
type StateMachine struct {
	mu          sync.RWMutex
	mode        Mode
	activePeer  string
	activeEdge  identity.Edge
	onStateChange func(StateSnapshot)
}

// New creates a StateMachine starting in ModeLocal.
func New(onChange func(StateSnapshot)) *StateMachine {
	return &StateMachine{
		mode:          ModeLocal,
		onStateChange: onChange,
	}
}

func (sm *StateMachine) Snapshot() StateSnapshot {
	sm.mu.RLock()
	defer sm.mu.RUnlock()
	return StateSnapshot{
		Mode:       sm.mode,
		ActivePeer: sm.activePeer,
		ActiveEdge: sm.activeEdge,
	}
}

// EnterRemote transitions from ModeLocal to ModeControllingRemote when cursor leaves edge toward peerID.
func (sm *StateMachine) EnterRemote(peerID string, edge identity.Edge) bool {
	sm.mu.Lock()
	if sm.mode != ModeLocal || peerID == "" {
		sm.mu.Unlock()
		return false
	}
	sm.mode = ModeControllingRemote
	sm.activePeer = peerID
	sm.activeEdge = edge
	snap := StateSnapshot{Mode: sm.mode, ActivePeer: sm.activePeer, ActiveEdge: sm.activeEdge}
	sm.mu.Unlock()
	sm.notify(snap)
	return true
}

// AcceptRemoteControl transitions to ModeControlledByRemote when a peer enters our screen.
func (sm *StateMachine) AcceptRemoteControl(peerID string, entryEdge identity.Edge) {
	sm.mu.Lock()
	sm.mode = ModeControlledByRemote
	sm.activePeer = peerID
	sm.activeEdge = entryEdge
	snap := StateSnapshot{Mode: sm.mode, ActivePeer: sm.activePeer, ActiveEdge: sm.activeEdge}
	sm.mu.Unlock()
	sm.notify(snap)
}

// ReleaseToLocal returns unconditionally to ModeLocal (on return edge, disconnect, reclaim, or Escape hotkey).
// Returns the previous peerID if we were controlling or controlled by a remote peer.
func (sm *StateMachine) ReleaseToLocal() (prevMode Mode, prevPeer string, prevEdge identity.Edge) {
	sm.mu.Lock()
	prevMode = sm.mode
	prevPeer = sm.activePeer
	prevEdge = sm.activeEdge
	if sm.mode == ModeLocal {
		sm.mu.Unlock()
		return prevMode, "", ""
	}
	sm.mode = ModeLocal
	sm.activePeer = ""
	sm.activeEdge = ""
	snap := StateSnapshot{Mode: ModeLocal}
	sm.mu.Unlock()
	sm.notify(snap)
	return prevMode, prevPeer, prevEdge
}

// OnPeerDisconnected cleans up ownership if the disconnected peer was active.
func (sm *StateMachine) OnPeerDisconnected(peerID string) (wasControlling bool) {
	sm.mu.Lock()
	if sm.activePeer != peerID {
		sm.mu.Unlock()
		return false
	}
	wasControlling = sm.mode == ModeControllingRemote
	sm.mode = ModeLocal
	sm.activePeer = ""
	sm.activeEdge = ""
	snap := StateSnapshot{Mode: ModeLocal}
	sm.mu.Unlock()
	sm.notify(snap)
	return wasControlling
}

func (sm *StateMachine) notify(snap StateSnapshot) {
	if sm.onStateChange != nil {
		sm.onStateChange(snap)
	}
}
