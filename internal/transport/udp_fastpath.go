package transport

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"log"
	"net"
	"time"
)

const (
	DefaultUDPPort = 41893

	udpProtoVer  byte = 1
	udpTypePing  byte = 1 // [ver(1), type(1), sentNano(8)]
	udpTypePong  byte = 2 // [ver(1), type(1), sentNano(8)]
	udpTypeMove  byte = 3 // [ver(1), type(1), epoch(2), moveSeq(4), cumX(4), cumY(4)]
	udpExportLbl      = "EXPORTER-glidelink-udp-v1"
)

// initUDPFastPath derives an independent AES-256-GCM session key and 8-byte session tag
// directly from the authenticated TLS 1.3 handshake via RFC 8446 ExportKeyingMaterial.
func (m *Manager) initUDPFastPath(ps *PeerSession, conn *tls.Conn, remoteIP string, remoteUDPPort int) {
	if m.udpConn == nil || remoteUDPPort <= 0 {
		return
	}
	state := conn.ConnectionState()
	ekm, err := state.ExportKeyingMaterial(udpExportLbl, nil, 40)
	if err != nil || len(ekm) != 40 {
		return
	}
	block, err := aes.NewCipher(ekm[:32])
	if err != nil {
		return
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return
	}
	ip := net.ParseIP(remoteIP)
	if ip == nil {
		return
	}

	var tag [8]byte
	copy(tag[:], ekm[32:40])

	// Deterministic directional nonce separation guarantees peers NEVER share a (key, nonce) pair.
	var sendDir byte = 1
	if m.store.DeviceID() < ps.DeviceID {
		sendDir = 0
	}

	ps.udpTag = tag
	ps.udpAEAD = aead
	ps.udpSendDir = sendDir
	ps.udpRecvDir = 1 - sendDir
	ps.udpRemoteMu.Lock()
	ps.udpRemoteAddr = &net.UDPAddr{IP: ip, Port: remoteUDPPort}
	ps.udpRemoteMu.Unlock()
}

// UDPActive reports whether the encrypted low-latency UDP mouse fast-path is verified and live.
func (ps *PeerSession) UDPActive() bool {
	return ps.udpActive.Load()
}

// LatencyMs returns the current smoothed round-trip latency in milliseconds (UDP if active, else TCP).
func (ps *PeerSession) LatencyMs() float64 {
	if ps.udpActive.Load() {
		if us := ps.udpRTTMicros.Load(); us > 0 {
			return float64(us) / 1000.0
		}
	}
	if us := ps.tcpRTTMicros.Load(); us > 0 {
		return float64(us) / 1000.0
	}
	return 0
}

// SendUDPMouseSync transmits an encrypted 48-byte cumulative cursor state packet over UDP.
// Even if intermediate Wi-Fi packets drop, the next packet delivers the exact cumulative offset with zero drift!
func (ps *PeerSession) SendUDPMouseSync(epoch uint16, moveSeq uint32, cumX, cumY int32) error {
	if ps.udpAEAD == nil || ps.mgr == nil || ps.mgr.udpConn == nil {
		return errors.New("udp fast-path unavailable")
	}
	ps.udpRemoteMu.RLock()
	addr := ps.udpRemoteAddr
	ps.udpRemoteMu.RUnlock()
	if addr == nil {
		return errors.New("udp remote addr unset")
	}

	var plain [16]byte
	plain[0] = udpProtoVer
	plain[1] = udpTypeMove
	binary.BigEndian.PutUint16(plain[2:4], epoch)
	binary.BigEndian.PutUint32(plain[4:8], moveSeq)
	binary.BigEndian.PutUint32(plain[8:12], uint32(cumX))
	binary.BigEndian.PutUint32(plain[12:16], uint32(cumY))
	return ps.sendUDPDatagram(addr, plain[:])
}

func (ps *PeerSession) sendUDPPing() error {
	if ps.udpAEAD == nil || ps.mgr == nil || ps.mgr.udpConn == nil {
		return nil
	}
	ps.udpRemoteMu.RLock()
	addr := ps.udpRemoteAddr
	ps.udpRemoteMu.RUnlock()
	if addr == nil {
		return nil
	}
	var plain [10]byte
	plain[0] = udpProtoVer
	plain[1] = udpTypePing
	binary.BigEndian.PutUint64(plain[2:10], uint64(time.Now().UnixNano()))
	return ps.sendUDPDatagram(addr, plain[:])
}

func (ps *PeerSession) sendUDPPong(addr *net.UDPAddr, sentNano uint64) error {
	var plain [10]byte
	plain[0] = udpProtoVer
	plain[1] = udpTypePong
	binary.BigEndian.PutUint64(plain[2:10], sentNano)
	return ps.sendUDPDatagram(addr, plain[:])
}

func (ps *PeerSession) sendUDPDatagram(addr *net.UDPAddr, plain []byte) error {
	seq := ps.udpSendSeq.Add(1)
	var nonce [12]byte
	nonce[0] = ps.udpSendDir
	binary.BigEndian.PutUint64(nonce[4:12], seq)

	var pkt [64]byte
	copy(pkt[0:8], ps.udpTag[:])
	binary.BigEndian.PutUint64(pkt[8:16], seq)
	out := ps.udpAEAD.Seal(pkt[:16], nonce[:], plain, pkt[:16])
	_, err := ps.mgr.udpConn.WriteToUDP(out, addr)
	return err
}

func (m *Manager) udpReadLoop(ctx context.Context) {
	var buf [256]byte
	var plainBuf [64]byte
	var nonce [12]byte

	for {
		n, remote, err := m.udpConn.ReadFromUDP(buf[:])
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if n < 34 || n > len(buf) || remote == nil {
			continue
		}

		var tag [8]byte
		copy(tag[:], buf[0:8])

		m.mu.RLock()
		ps := m.udpSessions[tag]
		m.mu.RUnlock()
		if ps == nil || ps.udpAEAD == nil {
			continue
		}

		seq := binary.BigEndian.Uint64(buf[8:16])
		nonce[0] = ps.udpRecvDir
		nonce[1], nonce[2], nonce[3] = 0, 0, 0
		binary.BigEndian.PutUint64(nonce[4:12], seq)

		plain, err := ps.udpAEAD.Open(plainBuf[:0], nonce[:], buf[16:n], buf[0:16])
		if err != nil || len(plain) < 2 || plain[0] != udpProtoVer {
			continue
		}

		switch plain[1] {
		case udpTypeMove:
			if len(plain) != 16 {
				continue
			}
			// Drop out-of-order / duplicate packets strictly by monotonic sequence number
			for {
				prev := ps.udpLastMoveSeq.Load()
				if seq <= prev {
					goto nextPkt
				}
				if ps.udpLastMoveSeq.CompareAndSwap(prev, seq) {
					break
				}
			}
			epoch := binary.BigEndian.Uint16(plain[2:4])
			moveSeq := binary.BigEndian.Uint32(plain[4:8])
			cumX := int32(binary.BigEndian.Uint32(plain[8:12]))
			cumY := int32(binary.BigEndian.Uint32(plain[12:16]))
			if m.cb.OnUDPMouseSync != nil {
				m.cb.OnUDPMouseSync(ps, epoch, moveSeq, cumX, cumY)
			}

		case udpTypePing:
			if len(plain) != 10 {
				continue
			}
			// Keep peer UDP address fresh if routed through another local NIC
			ps.udpRemoteMu.Lock()
			ps.udpRemoteAddr = &net.UDPAddr{IP: append(net.IP(nil), remote.IP...), Port: remote.Port}
			ps.udpRemoteMu.Unlock()
			sentNano := binary.BigEndian.Uint64(plain[2:10])
			_ = ps.sendUDPPong(remote, sentNano)

		case udpTypePong:
			if len(plain) != 10 {
				continue
			}
			sentNano := int64(binary.BigEndian.Uint64(plain[2:10]))
			now := time.Now().UnixNano()
			rttUs := (now - sentNano) / 1000
			if rttUs > 0 && rttUs < 5_000_000 {
				prev := ps.udpRTTMicros.Load()
				if prev <= 0 {
					ps.udpRTTMicros.Store(rttUs)
				} else {
					ps.udpRTTMicros.Store((prev*7 + rttUs*3) / 10)
				}
			}
			ps.lastUDPPongNano.Store(now)
			wasActive := ps.udpActive.Swap(true)
			if !wasActive {
				log.Printf("[net] UDP fast-path active for %s (rtt=%.2fms)", ps.Name, ps.LatencyMs())
				if m.cb.OnSessionStats != nil {
					m.cb.OnSessionStats(ps)
				}
			}
		}
	nextPkt:
	}
}
