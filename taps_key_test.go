package main

import (
	"sync/atomic"
	"testing"
	"time"
)

// Bridge Output takes a signal as plain UDP and asks for a key picture through /api/taps (1.0.15). Only signals it
// takes are asked for, and wrong numbers do no harm.
func TestBridgeOutputAsksForKeyPicture(t *testing.T) {
	old := keyEvery
	keyEvery = 300 * time.Millisecond
	defer func() { keyEvery = old }()
	h := testHub(t, false)
	stop := make(chan struct{})
	defer close(stop)
	if err := h.addPlace("cam1"); err != nil {
		t.Fatal(err)
	}
	cam1, err := dial("cam1", "")
	if err != nil {
		t.Fatal(err)
	}
	defer cam1.Close()
	go feed(cam1, 'A', stop)
	var asked atomic.Int32
	go countKeyRequests(cam1, &asked)
	time.Sleep(500 * time.Millisecond)

	h.askTapKeys([]int{0, 1, 2, 99}) // no tap yet
	time.Sleep(400 * time.Millisecond)
	if n := asked.Load(); n != 0 {
		t.Fatalf("%d requests without a tap", n)
	}
	if err := h.setTaps(map[int]int{1: 19201}); err != nil {
		t.Fatal(err)
	}
	h.askTapKeys([]int{0, 1, 2, 99})
	waitCount(t, &asked, 1, 2*time.Second, "Bridge Output started")
}
