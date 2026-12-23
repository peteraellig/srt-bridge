package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A fastvideo receiver on the WHIP stream ID asks for a key picture: the WHIP input must hear it.
func TestWhipKeyRequestFromReceiver(t *testing.T) {
	h := whipOnHub(t)
	set(t, h, PlaceUpdate{Slot: 1, ID: ptr("venue")})
	src := whipSource
	set(t, h, PlaceUpdate{Slot: 1, Source: &src})
	stop := make(chan struct{})
	defer close(stop)
	whipFeed(t, h, 'W', stop)
	for _, id := range []string{"whipcam", "venue*forward"} {
		rx, err := dial(id, "")
		if err != nil {
			t.Fatal(err)
		}
		defer rx.Close()
		expect(t, rx, 'W', id)
		h.whip.wantKey.Store(false)
		rx.Write(keyRequestMsg)
		deadline := time.Now().Add(2 * time.Second)
		for !h.whip.wantKey.Load() {
			if time.Now().After(deadline) {
				t.Fatalf("%s: the key request did not reach the WHIP input", id)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestDamagedConfigTakesBackup(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	c := defaultConfig()
	c.Places[2].ID, c.LatencyMs = "cam3", 333
	if err := c.save(p); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{make([]byte, 2000), {}, []byte(`{"srtPort": 211`)} {
		os.WriteFile(p, bad, 0o600)
		got, err := loadConfig(p)
		if err != nil {
			t.Fatal(err)
		}
		if got.slot("cam3") != 2 || got.LatencyMs != 333 || got.restored == "" {
			t.Fatalf("backup not taken: %+v", got)
		}
		if again, err := loadConfig(p); err != nil || again.restored != "" || again.slot("cam3") != 2 {
			t.Fatalf("the file was not repaired: %v", err)
		}
		if kept, _ := os.ReadFile(p + ".broken"); len(kept) != len(bad) {
			t.Fatalf("the damaged file was not kept: %d bytes", len(kept))
		}
	}
	// Without a backup the damage is reported, never replaced by an empty configuration.
	os.WriteFile(p, []byte("{"), 0o600)
	os.Remove(p + backupExt)
	if _, err := loadConfig(p); err == nil {
		t.Fatal("a damaged file without a backup must be an error")
	}
	// A configuration from an older version gets its backup on the first start.
	os.WriteFile(p, []byte(`{"srtPort":21500}`), 0o600)
	if _, err := loadConfig(p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p + backupExt); err != nil {
		t.Fatal("no backup of an existing configuration")
	}
}

func TestLocalOnlyHost(t *testing.T) {
	web := localOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for host, want := range map[string]int{
		"127.0.0.1:8790": 200, "localhost:8790": 200, "[::1]:8790": 200, "LOCALHOST": 200, "[::1]": 200,
		"evil.example:8790": 403, "127.0.0.1.evil.example": 403, "192.168.1.5:8790": 403, "": 403,
	} {
		r := httptest.NewRequest("GET", "/api/state", nil)
		r.Host = host
		w := httptest.NewRecorder()
		web.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("host %q: %d, want %d", host, w.Code, want)
		}
	}
}

func TestRemoteLockParallel(t *testing.T) {
	_, _, _, base := remoteSetup(t)
	c := client()
	var checked, locked atomic.Int32
	var wg sync.WaitGroup
	for range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := c.Post(base+"/api/login", "application/json", strings.NewReader(`{"password":"wrong-password"}`))
			if err != nil {
				t.Error(err)
				return
			}
			r.Body.Close()
			switch r.StatusCode {
			case http.StatusUnauthorized:
				checked.Add(1)
			case http.StatusTooManyRequests:
				locked.Add(1)
			}
		}()
	}
	wg.Wait()
	if checked.Load() != failsBeforeLock || locked.Load() != 40-failsBeforeLock {
		t.Fatalf("%d passwords checked, %d turned away; want %d checked", checked.Load(), locked.Load(), failsBeforeLock)
	}
}

// A right password after some wrong ones starts the count again.
func TestRemoteLoginResetsCount(t *testing.T) {
	_, _, _, base := remoteSetup(t)
	c := client()
	for range 2 {
		for range failsBeforeLock - 1 {
			call(t, c, "POST", base+"/api/login", map[string]string{"password": "wrong-password"})
		}
		if code, _ := call(t, c, "POST", base+"/api/login", map[string]string{"password": "remote-password-1"}); code != 200 {
			t.Fatalf("right password: %d", code)
		}
	}
}

// The bridge ends a Bridge Output without a window that an earlier bridge left behind, never one with a window.
func TestOutputLeftOver(t *testing.T) {
	for _, headless := range []bool{true, false} {
		var srv *httptest.Server
		quits := make(chan struct{}, 1)
		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(map[string]any{"version": "9", "headless": headless})
		})
		mux.HandleFunc("POST /api/quit", func(w http.ResponseWriter, r *http.Request) {
			quits <- struct{}{}
			go srv.Close()
		})
		srv = httptest.NewServer(mux)
		cfg := defaultConfig()
		cfg.OutputAddr = strings.TrimPrefix(srv.URL, "http://")
		out := newOutput(newHub(cfg, filepath.Join(t.TempDir(), "config.json")))
		out.poll()
		if out.status().Ours != headless {
			t.Fatalf("headless %v: ours %v", headless, out.status().Ours)
		}
		out.shutdown()
		if got := len(quits) == 1; got != headless {
			t.Fatalf("headless %v: asked to quit %v", headless, got)
		}
		if err := out.start(); err != nil || out.cmd != nil {
			t.Fatal("started again while the bridge ends")
		}
		srv.Close()
	}
}

// While the bridge ends, the WHIP program is not started again.
func TestWhipNotStartedWhileClosing(t *testing.T) {
	h := whipOnHub(t)
	exe := filepath.Join(os.Getenv("SystemRoot"), "System32", "where.exe") // any program that exists
	if _, err := h.updateWhip(WhipUpdate{Path: &exe}); err != nil {
		t.Fatal(err)
	}
	w := newWhip(h)
	w.shutdown()
	w.poll()
	if err := w.start(); err != nil || w.cmd != nil || !w.lastStart.IsZero() {
		t.Fatalf("started while the bridge ends: %v", err)
	}
}
