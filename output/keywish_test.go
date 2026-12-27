package main

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestKeyWish(t *testing.T) {
	var k keyWish
	want := func(state string, pictures, gaps int, live, expected bool) {
		t.Helper()
		if got := k.want(json.RawMessage(fmt.Sprintf(`{"state":%q,"pictures":%d,"gaps":%d}`, state, pictures, gaps)), live); got != expected {
			t.Fatalf("%s, %d pictures, %d gaps, live %v: %v", state, pictures, gaps, live, got)
		}
	}
	want("checking", 0, 0, true, false) // not listening yet: the key picture would be lost
	want("waiting", 0, 0, false, false) // no input: does not count as a try
	for i := 0; i < 5; i++ {
		want("starting", 0, 0, true, true)
	}
	want("starting", 0, 0, true, false) // no use asking on
	want("running", 50, 0, true, false)
	want("running", 100, 2, true, true) // data went missing
	want("running", 150, 2, true, false)
	if k.want(nil, true) {
		t.Fatal("asked without a status")
	}
}
