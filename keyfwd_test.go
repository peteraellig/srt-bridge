package main

import (
	"sync/atomic"
	"testing"
	"time"

	srt "github.com/datarhei/gosrt"
)

// countKeyRequests reads what the bridge sends back to a sender and counts the key requests.
func countKeyRequests(c srt.Conn, n *atomic.Int32) {
	buf := make([]byte, 2048)
	for {
		k, err := c.Read(buf)
		if err != nil {
			return
		}
		if isKeyRequest(buf[:k]) {
			n.Add(1)
		}
	}
}

func waitCount(t *testing.T, n *atomic.Int32, want int32, within time.Duration, what string) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if n.Load() >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s: %d key requests at the sender, want %d", what, n.Load(), want)
}

func TestKeyRequestsReachTheSender(t *testing.T) {
	old := keyEvery
	keyEvery = 600 * time.Millisecond
	defer func() { keyEvery = old }()
	h := testHub(t, false)
	stop := make(chan struct{})
	defer close(stop)
	if err := h.addPlace("cam1"); err != nil {
		t.Fatal(err)
	}
	set(t, h, PlaceUpdate{Slot: 1, Source: ptr(1)})

	cam1, err := dial("cam1", "")
	if err != nil {
		t.Fatal(err)
	}
	defer cam1.Close()
	go feed(cam1, 'A', stop)
	var asked atomic.Int32
	go countKeyRequests(cam1, &asked)
	time.Sleep(300 * time.Millisecond)

	// A new forward receiver asks by itself (devices such as vMix never ask).
	fwd, err := dial("cam1*forward", "")
	if err != nil {
		t.Fatal(err)
	}
	defer fwd.Close()
	waitCount(t, &asked, 1, 2*time.Second, "new forward receiver")
	expect(t, fwd, 'A', "forward")

	// Two requests right after: they wait for the end of keyEvery and go as one.
	time.Sleep(keyEvery + 100*time.Millisecond)
	before := asked.Load()
	fwd.Write(keyRequestMsg)
	time.Sleep(50 * time.Millisecond)
	fwd.Write(keyRequestMsg)
	time.Sleep(50 * time.Millisecond)
	fwd.Write(keyRequestMsg)
	waitCount(t, &asked, before+1, time.Second, "first request")
	time.Sleep(keyEvery + 300*time.Millisecond)
	if got := asked.Load() - before; got != 2 {
		t.Fatalf("three requests within %v gave %d at the sender, want 2 (one now, one held back)", keyEvery, got)
	}
	time.Sleep(keyEvery + 300*time.Millisecond)
	if got := asked.Load() - before; got != 2 {
		t.Fatalf("requests kept coming without being asked: %d", got)
	}

	// A receiver of the original that asks is not a second sender.
	orig, err := dial("cam1", "")
	if err != nil {
		t.Fatal(err)
	}
	defer orig.Close()
	expect(t, orig, 'A', "original")
	time.Sleep(keyEvery + 100*time.Millisecond)
	before = asked.Load()
	orig.Write(keyRequestMsg)
	waitCount(t, &asked, before+1, 2*time.Second, "request from the original receiver")
	expect(t, orig, 'A', "original after its request")
	for _, r := range h.state().Rejected {
		if r.Short == "second sender turned away" {
			t.Fatalf("the asking receiver was taken for a second sender: %+v", r)
		}
	}
}
