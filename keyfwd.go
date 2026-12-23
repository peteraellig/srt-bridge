package main

// Key pictures on request through the bridge (0.6.0). fastvideo SRT sender can send without periodic key pictures
// ("On request"): a key picture comes when the encoder starts, when it connects, and when the receiving side asks
// for one with the payload "FVKEYREQ1" on the same SRT connection. Before 0.6.0 the bridge dropped such requests,
// so behind the bridge a receiver whose decoder restarted, or that joined later, never got a picture again; a
// receiver on the bare stream ID was even taken for a second sender. Now:
//   - a request from a receiver goes to the sender of the signal it gets (original, or forward through the matrix);
//   - a new receiver asks by itself (vMix and other devices never ask);
//   - per signal at most one request every keyEvery: more requests in between become one, so several receivers
//     do not make the picture pulse for everybody.
// Nothing is periodic: on a clean line no key picture comes after the start, as with a direct connection.

import (
	"bytes"
	"log"
	"time"
)

// keyRequestMsg is the payload fastvideo receivers send (keyreq.go in sender/receiver). Not a TS packet.
var keyRequestMsg = []byte("FVKEYREQ1")

func isKeyRequest(b []byte) bool { return bytes.HasPrefix(b, keyRequestMsg) }

// keyEvery: at most one request per signal in this time (the sender itself lets one through every 500 ms).
var keyEvery = 2 * time.Second

// keyState is the request state of one signal (placeRT.key), under h.mu.
type keyState struct {
	last  time.Time   // when the last request went to the sender
	timer *time.Timer // a request waits for the end of keyEvery
	sent   int         // requests passed to the sender (for tests and the log)
	logged time.Time   // the log names a request at most every 10 s
}

// sourceOfLocked: the running signal whose input c receives, or nil (nothing assigned).
func (h *Hub) sourceOfLocked(c *conn) *placeRT {
	if c.role.Load() != roleForward {
		return c.rt // the original of its own signal
	}
	for i, rt := range h.rt {
		if rt != c.rt {
			continue
		}
		src := h.cfg.Places[i].Source
		if src == whipSource {
			return h.whip.rt
		}
		if src >= 1 && src <= len(h.rt) {
			return h.rt[src-1]
		}
		return nil
	}
	return nil
}

// askKeyLocked asks the sender of src for a key picture now, or at the end of keyEvery.
func (h *Hub) askKeyLocked(src *placeRT, why string) {
	if src == nil {
		return
	}
	if src == h.whip.rt {
		h.whip.wantKey.Store(true) // the WHIP input asks its WebRTC sender itself, and limits how often
		return
	}
	if src.key.timer != nil {
		return // one is waiting already: this request goes with it
	}
	wait := keyEvery - time.Since(src.key.last)
	if wait <= 0 {
		h.sendKeyLocked(src, why)
		return
	}
	src.key.timer = time.AfterFunc(wait, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		src.key.timer = nil
		h.sendKeyLocked(src, why+", held back")
	})
}

func (h *Hub) sendKeyLocked(src *placeRT, why string) {
	s := src.sender
	if s == nil {
		return // no input: the sender sends a key picture anyway when it connects
	}
	src.key.last = time.Now()
	src.key.sent++
	go s.sc.Write(keyRequestMsg) // libsrt does not wait (SNDSYN off); a sender that does not know it ignores it
	if time.Since(src.key.logged) >= 10*time.Second {
		src.key.logged = time.Now()
		log.Printf("%q: key picture asked from %s (%s; logged at most every 10 s)", s.place, s.addr, why)
	}
}
