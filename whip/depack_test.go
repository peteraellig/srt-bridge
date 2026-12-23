package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pion/rtp"
)

// One packet is lost for good and the sender has no periodic keyframes: the keyframe is asked for
// until it comes, ever less often, and not any more after it came.
func TestKeyframeAskedUntilItComes(t *testing.T) {
	var asks []time.Duration
	pics := 0
	start := time.Now()
	now := start
	a := &assembler{dep: depacketizer{codec: codecH264}, maxWait: holeWait, onPic: func(picture) { pics++ },
		askKey: func(string) { asks = append(asks, now.Sub(start)) }}
	seq, ts := uint16(65500), uint32(0) // the sequence number wraps on the way
	send := func(p []byte, marker bool) {
		a.push(&rtp.Packet{Header: rtp.Header{SequenceNumber: seq, Timestamp: ts, Marker: marker}, Payload: p}, now)
		seq++
	}
	key := func() {
		send([]byte{0x67, 1, 2}, false)
		send([]byte{0x68, 1, 2}, false)
		send([]byte{0x65, 1, 2}, true)
	}
	run := func(d time.Duration) {
		for end := now.Add(d); now.Before(end); {
			now = now.Add(20 * time.Millisecond)
			ts += 1800
			send([]byte{0x41, 1, 2}, true)
			a.tick(now)
		}
	}
	key()
	run(5 * time.Second)
	if len(asks) != 0 || pics < 200 {
		t.Fatalf("clean line: %d requests, %d pictures", len(asks), pics)
	}
	seq++ // lost
	run(10 * time.Second)
	if len(asks) < 6 || len(asks) > 8 {
		t.Fatalf("10 s without a keyframe: %d requests at %v", len(asks), asks)
	}
	for i := 1; i < len(asks); i++ {
		if gap := asks[i] - asks[i-1]; gap < keyRetry || gap > keyRetryMax+50*time.Millisecond {
			t.Fatalf("requests %v apart: %v", gap, asks)
		}
	}
	n, before := len(asks), pics
	now, ts = now.Add(20*time.Millisecond), ts+1800
	key()
	run(5 * time.Second)
	if len(asks) != n || pics < before+200 {
		t.Fatalf("after the keyframe: %d more requests, %d pictures", len(asks)-n, pics-before)
	}
}

func TestStatusOnlyForTheBridge(t *testing.T) {
	h := localOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for _, c := range []struct {
		method, host, ctype, origin string
		want                        int
	}{
		{"GET", "127.0.0.1:8792", "", "", 200},
		{"POST", "127.0.0.1:8792", "application/json", "", 200},
		{"POST", "127.0.0.1:8792", "text/plain", "", 403},
		{"POST", "127.0.0.1:8792", "application/json", "https://evil.example", 403},
		{"GET", "evil.example:8792", "", "", 403},
	} {
		r := httptest.NewRequest(c.method, "/api/quit", strings.NewReader("{}"))
		r.Host = c.host
		if c.ctype != "" {
			r.Header.Set("Content-Type", c.ctype)
		}
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%+v: %d", c, w.Code)
		}
	}
}
