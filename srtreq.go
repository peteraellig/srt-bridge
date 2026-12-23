package main

// Connection requests on libsrt. libsrt asks in two steps, the bridge decides with the same code (handleLocked)
// in both:
//
//  1. Handshake (handshakeReq): libsrt calls srtListener.checkSock with the stream ID and the address. The bridge
//     says "turn away" or "go on, with this passphrase". Nothing changes yet: no signal is taken, no connection
//     exists. libsrt itself then checks the passphrase; if it does not fit it turns the device away and only says
//     so in its log ("@<socket>: newConnection: connection rejected due to: ... ERROR:BADSECRET"), which
//     watchSRTRejects reads to list the attempt on the right tile with the usual text.
//  2. Connected (acceptedReq): srt_accept returned the connection. The bridge decides again (settings may have
//     changed in the meantime) and now takes the signal and serves the connection; "turn away" closes it.
//
// gosrt answered whether a device uses a passphrase already in the handshake; libsrt does not, it only checks.

import (
	"errors"
	"net"
	"regexp"
	"strconv"
	"sync/atomic"
	"time"
)

// Rejection reasons. libsrt takes only reasons from 1000 on (SRT_REJC_PREDEFINED + an HTTP-like code); devices
// show them as "rejected" with the number. UNSECURE and BADSECRET come from libsrt itself in the handshake; the
// bridge uses its own two codes for them only when it closes a connection after the handshake.
const (
	rejPeer      = 1403 // forbidden: signal off, unknown stream ID, wrong kind of call
	rejUnsecure  = 1401 // passphrase on one side only
	rejBadSecret = 1401 // wrong passphrase
)

var errHandshakeOnly = errors.New("handshake: decided, not connected yet")

// targetAddr: host:port as text, IPv6 in brackets (srtlib.go).
func targetAddr(host string, port int) string { return net.JoinHostPort(host, strconv.Itoa(port)) }

type connRequest interface {
	StreamId() string
	RemoteAddr() string
	IsEncrypted() bool
	SetPassphrase(pass string) error
	Reject(code int)
	Accept() (*srtConn, error)
	handshake() bool
	expect(n passNote) // handshake: what to say if libsrt turns the device away over the passphrase
}

// passNote: how to list the attempt if libsrt turns it away over the passphrase after the handshake check.
type passNote struct {
	pass    string // what the signal asks for ("" = none)
	where   string // put in front of the reason
	part    string // put in front of the short text on the tile
	slot    int    // 1-based signal, 0 = none
	unknown bool   // an unknown stream ID: a new signal has no passphrase yet
}

type handshakeReq struct {
	sock     srtSocket
	id, peer string
	pass     string
	reject   int
	accepted bool
	note     passNote
}

func (r *handshakeReq) StreamId() string             { return r.id }
func (r *handshakeReq) RemoteAddr() string           { return r.peer }
func (r *handshakeReq) IsEncrypted() bool            { return false } // not known yet, see passLocked
func (r *handshakeReq) SetPassphrase(p string) error { r.pass = p; return nil }
func (r *handshakeReq) Reject(code int)              { r.reject = code }
func (r *handshakeReq) Accept() (*srtConn, error)    { r.accepted = true; return nil, errHandshakeOnly }
func (r *handshakeReq) handshake() bool              { return true }
func (r *handshakeReq) expect(n passNote)            { r.note, r.pass = n, n.pass }

type acceptedReq struct {
	c    *srtConn
	id   string
	pass string // the passphrase libsrt checked in the handshake ("" = none)
}

func (r *acceptedReq) StreamId() string   { return r.id }
func (r *acceptedReq) RemoteAddr() string { return r.c.Peer() }

// IsEncrypted: libsrt let the device in with the passphrase set in the handshake, so it uses one exactly then.
func (r *acceptedReq) IsEncrypted() bool { return r.pass != "" }

func (r *acceptedReq) SetPassphrase(p string) error {
	if p != r.pass {
		return errors.New("the passphrase changed after the handshake")
	}
	return nil
}
func (r *acceptedReq) Reject(int)                 { r.c.Close() }
func (r *acceptedReq) Accept() (*srtConn, error) { return r.c, nil }
func (r *acceptedReq) handshake() bool           { return false }
func (r *acceptedReq) expect(passNote)           {}

// pendingHandshake: a call libsrt let through the check, until srt_accept returns it or libsrt turns it away.
type pendingHandshake struct {
	id, peer string
	pass     string
	note     passNote
	at       time.Time
}

// bridgeLn is one open SRT port. closing is set before the listener is closed: its handshake check must then stop
// waiting for h.mu (whoever closes may hold it, and libsrt's close waits for a check that is running).
type bridgeLn struct {
	ln      *srtListener
	closing atomic.Bool
}

// lockForHandshake takes h.mu for a handshake check, or gives up when the port is being closed.
func (h *Hub) lockForHandshake(b *bridgeLn) bool {
	for !h.mu.TryLock() {
		if b.closing.Load() {
			return false
		}
		time.Sleep(200 * time.Microsecond)
	}
	if b.closing.Load() {
		h.mu.Unlock()
		return false
	}
	return true
}

// checkHandshake runs in libsrt's handshake: the passphrase the call needs, or a rejection reason.
func (h *Hub) checkHandshake(b *bridgeLn, sock srtSocket, id, peer string, slot int) (string, int) {
	if !h.lockForHandshake(b) {
		return "", rejPeer
	}
	defer h.mu.Unlock()
	r := &handshakeReq{sock: sock, id: id, peer: peer}
	h.handleLocked(r, slot)
	if !r.accepted {
		if r.reject == 0 {
			r.reject = rejPeer
		}
		return "", r.reject
	}
	now := time.Now()
	for s, p := range h.handshakes { // calls that ended without either answer (timeout)
		if now.Sub(p.at) > 30*time.Second {
			delete(h.handshakes, s)
		}
	}
	h.handshakes[sock] = &pendingHandshake{id: id, peer: peer, pass: r.pass, note: r.note, at: now}
	return r.pass, 0
}

// handleAccepted takes a connection that libsrt has set up.
func (h *Hub) handleAccepted(c *srtConn, id string, slot int) {
	c.SetSendNonBlocking()
	h.mu.Lock()
	defer h.mu.Unlock()
	r := &acceptedReq{c: c, id: id}
	if p := h.handshakes[c.sock]; p != nil {
		r.pass = p.pass
		delete(h.handshakes, c.sock)
	}
	h.handleLocked(r, slot)
}

var srtRejectLine = regexp.MustCompile(`@(\d+): ?newConnection: connection rejected due to: .*ERROR:(\w+)`)

type srtReject struct {
	sock srtSocket
	why  string
}

// watchSRTRejects lists the attempts libsrt turned away itself after the handshake check (passphrase).
func (h *Hub) watchSRTRejects() {
	ch := make(chan srtReject, 64)
	hook := func(text string) {
		m := srtRejectLine.FindStringSubmatch(text)
		if m == nil {
			return
		}
		n, err := strconv.ParseInt(m[1], 10, 32)
		if err != nil {
			return
		}
		select { // never wait: this runs inside libsrt
		case ch <- srtReject{srtSocket(n), m[2]}:
		default:
		}
	}
	srtLogHook.Store(&hook)
	for r := range ch {
		h.mu.Lock()
		if p := h.handshakes[r.sock]; p != nil {
			delete(h.handshakes, r.sock)
			h.noteHandshakeRejectLocked(p, r.why)
		}
		h.mu.Unlock()
	}
}

func (h *Hub) noteHandshakeRejectLocked(p *pendingHandshake, why string) {
	n, ip := p.note, ipOf(p.peer)
	switch {
	case why != "UNSECURE" && why != "BADSECRET":
		h.noteRejectedLocked(p.id, ip, n.where+"handshake failed: "+why, false, n.slot, n.part+"handshake failed")
	case n.unknown:
		h.noteRejectedLocked(p.id, ip, "unknown stream ID, and the device uses a passphrase", true, 0, "")
	case why == "BADSECRET":
		h.noteRejectedLocked(p.id, ip, n.where+"wrong passphrase", false, n.slot, n.part+"wrong passphrase")
	case n.pass == "":
		h.noteRejectedLocked(p.id, ip, n.where+"the device uses a passphrase, the signal has none", false, n.slot, n.part+"device sends a passphrase, none is set")
	default:
		h.noteRejectedLocked(p.id, ip, n.where+"the signal needs a passphrase, the device sent none", false, n.slot, n.part+"passphrase missing")
	}
}
