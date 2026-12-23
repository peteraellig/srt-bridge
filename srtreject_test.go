package main

import (
	"testing"
	"time"
)

// waitListed waits until an attempt with this short text (tile) or reason is listed for the slot.
func waitListed(t *testing.T, h *Hub, slot int, short, reason, what string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, r := range h.state().Rejected {
			if r.Slot == slot && (short == "" || r.Short == short) && (reason == "" || r.Reason == reason) {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s: not listed (slot %d, %q / %q): %+v", what, slot, short, reason, h.state().Rejected)
}

// libsrt checks the passphrase itself after the handshake check and says why only in its log: the bridge must
// still list the attempt on the right tile with the right text (srtreq.go).
func TestPassphraseReasonsOnTile(t *testing.T) {
	h := testHub(t, true)
	stop := make(chan struct{})
	defer close(stop)
	if err := h.addPlace("cam1"); err != nil {
		t.Fatal(err)
	}
	pass := "geheim-geheim-123"
	set(t, h, PlaceUpdate{Slot: 1, Source: ptr(1), PassFwd: &pass})

	cam1, err := dial("cam1", "")
	if err != nil {
		t.Fatal(err)
	}
	defer cam1.Close()
	go feed(cam1, 'A', stop)
	time.Sleep(300 * time.Millisecond)

	if _, err := dial("cam1*forward", ""); err == nil {
		t.Fatal("forward without passphrase was accepted")
	}
	waitListed(t, h, 1, "forward: passphrase missing", "", "forward without passphrase")

	if _, err := dial("cam1*forward", "falsch-falsch-123"); err == nil {
		t.Fatal("forward with a wrong passphrase was accepted")
	}
	waitListed(t, h, 1, "forward: wrong passphrase", "", "forward with wrong passphrase")

	if _, err := dial("cam1", "geheim-geheim-123"); err == nil {
		t.Fatal("a passphrase on a signal without one was accepted")
	}
	waitListed(t, h, 1, "device sends a passphrase, none is set", "", "passphrase on an open signal")

	// An unknown stream ID with a passphrase must not take a free signal.
	if _, err := dial("stranger", "geheim-geheim-123"); err == nil {
		t.Fatal("an unknown stream ID with a passphrase was accepted")
	}
	waitListed(t, h, 0, "", "unknown stream ID, and the device uses a passphrase", "unknown with passphrase")
	if h.cfg.slot("stranger") >= 0 {
		t.Fatal("the unknown stream ID took a signal although it could not connect")
	}

	// The right passphrase still gets the picture.
	fwd, err := dial("cam1*forward", pass)
	if err != nil {
		t.Fatal(err)
	}
	defer fwd.Close()
	expect(t, fwd, 'A', "forward with passphrase")
}
