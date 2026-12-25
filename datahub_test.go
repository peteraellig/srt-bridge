package main

import (
	"bufio"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type dataPeerConn struct {
	*tls.Conn
	r *bufio.Reader
}

// dataDial connects one side; code is the answer of the bridge (101 = connected).
func dataDial(t *testing.T, base, key, query string) (c *dataPeerConn, code int) {
	t.Helper()
	addr := strings.TrimPrefix(base, "https://")
	nc, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { nc.Close() })
	nc.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(nc, "GET /data?%s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nConnection: Upgrade\r\nUpgrade: %s\r\n\r\n", query, addr, key, dataProtocol)
	r := bufio.NewReader(nc)
	res, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &dataPeerConn{nc, r}, res.StatusCode
}

func (c *dataPeerConn) send(typ, cam byte, payload string) {
	b := make([]byte, dataHeader)
	b[0], b[1] = typ, cam
	binary.BigEndian.PutUint16(b[4:], uint16(len(payload)))
	c.Write(append(b, payload...))
}

// want reads until a frame of this type comes.
func (c *dataPeerConn) want(t *testing.T, typ byte) (head []byte, payload string) {
	t.Helper()
	for {
		head = make([]byte, dataHeader)
		if _, err := io.ReadFull(c.r, head); err != nil {
			t.Fatalf("waiting for frame type %d: %v", typ, err)
		}
		p := make([]byte, binary.BigEndian.Uint16(head[4:]))
		if _, err := io.ReadFull(c.r, p); err != nil {
			t.Fatal(err)
		}
		if head[0] == typ {
			return head, string(p)
		}
	}
}

func dataSetup(t *testing.T) (*Hub, *Remote, string, string) {
	h, rm, _, base := remoteSetup(t)
	on := true
	if err := rm.data.update(DataUpdate{Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	return h, rm, base, h.dataConf().Key
}

func TestDataRelay(t *testing.T) {
	_, rm, base, key := dataSetup(t)
	ctl, code := dataDial(t, base, key, "role=control&chan=ctl&id=control-1&name=Regie")
	if code != 101 {
		t.Fatalf("control room: %d", code)
	}
	s1, _ := dataDial(t, base, key, "role=studio&chan=ctl&id=studio-01&name=Studio+A")
	s2, _ := dataDial(t, base, key, "role=studio&chan=ctl&id=studio-02&name=Studio+B")
	snd, _ := dataDial(t, base, key, "role=studio&chan=audio&id=studio-01&name=Studio+A")
	for _, s := range []*dataPeerConn{s1, s2, snd} {
		s.want(t, dataPeers) // connected
	}

	ctl.send(10, 0, "tally")
	h1, p1 := s1.want(t, 10)
	_, p2 := s2.want(t, 10)
	if p1 != "tally" || p2 != "tally" || h1[2] == 0 {
		t.Fatalf("studios got %q %q from source %d", p1, p2, h1[2])
	}
	s2.send(31, 2, "ptz")
	if h, p := ctl.want(t, 31); p != "ptz" || h[1] != 2 {
		t.Fatalf("control room got %q for camera %d", p, h[1])
	}
	// One studio does not hear the other, and the control frames do not reach the sound connection.
	s1.send(dataPing, 0, "x")
	if _, p := s1.want(t, dataPong); p != "x" {
		t.Fatalf("pong %q", p)
	}
	snd.send(dataPing, 0, "y")
	for {
		h, _ := snd.wantAny(t)
		if h[0] == dataPong {
			break
		}
		if h[0] != dataPeers {
			t.Fatalf("frame type %d on the sound connection", h[0])
		}
	}
	if n := len(rm.data.status().Peers); n != 4 {
		t.Fatalf("%d connections shown, want 4", n)
	}
}

func (c *dataPeerConn) wantAny(t *testing.T) ([]byte, string) {
	t.Helper()
	head := make([]byte, dataHeader)
	if _, err := io.ReadFull(c.r, head); err != nil {
		t.Fatal(err)
	}
	p := make([]byte, binary.BigEndian.Uint16(head[4:]))
	io.ReadFull(c.r, p)
	return head, string(p)
}

func TestDataAccess(t *testing.T) {
	h, rm, base, key := dataSetup(t)
	const ok = "role=control&chan=ctl&id=control-1&name=Regie"
	if _, code := dataDial(t, base, "wrong", ok); code != 401 {
		t.Fatalf("wrong key: %d", code)
	}
	if _, code := dataDial(t, base, h.cfg.Remote.APIToken, ok); code != 401 {
		t.Fatalf("the API token must not open the data channel: %d", code)
	}
	if _, code := dataDial(t, base, key, "role=other&chan=ctl&id=control-1"); code != 400 {
		t.Fatalf("unknown role: %d", code)
	}
	first, code := dataDial(t, base, key, ok)
	if code != 101 {
		t.Fatalf("right key: %d", code)
	}
	first.want(t, dataPeers)
	if _, code := dataDial(t, base, key, "role=control&chan=ctl&id=control-2&name=Other"); code != 409 {
		t.Fatalf("second control room: %d", code)
	}
	again, code := dataDial(t, base, key, ok) // the same program: replaces its hanging connection
	if code != 101 {
		t.Fatalf("same control room again: %d", code)
	}
	again.want(t, dataPeers)
	if _, err := io.Copy(io.Discard, first.r); err != nil && strings.Contains(err.Error(), "timeout") {
		t.Fatal("the old connection of the same program stayed open")
	}

	// The key of the data channel does not open the interface.
	if code, _ := call(t, client(), "GET", base+"/api/state", nil, "Authorization", "Bearer "+key); code != 401 {
		t.Fatalf("interface with the data key: %d", code)
	}
	// Remote access off: the port stays open for the data channel, the interface is gone.
	off := false
	if err := h.updateRemote(RemoteUpdate{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	rm.sync()
	for _, p := range []string{"/", "/api/state", "/api/login"} {
		if code, _ := call(t, client(), "GET", base+p, nil); code != 404 {
			t.Fatalf("%s with remote access off: %d", p, code)
		}
	}
	if st := rm.status(httptest.NewRequest("GET", "/", nil)); st.Listening {
		t.Fatal("remote access is shown as on")
	}
	st := rm.dataStatus(httptest.NewRequest("GET", "/", nil))
	if !strings.Contains(st.Link, "key="+key) || strings.Contains(st.Link, "fp=&") || !strings.Contains(st.Link, "fp=") {
		t.Fatalf("link %q", st.Link)
	}
	// A new key ends what is connected.
	if err := rm.data.update(DataUpdate{NewKey: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, again.r); err != nil && strings.Contains(err.Error(), "timeout") {
		t.Fatal("still connected with the old key")
	}
	if _, code := dataDial(t, base, key, ok); code != 401 {
		t.Fatalf("old key: %d", code)
	}
	if err := rm.data.update(DataUpdate{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	rm.sync()
	if rm.firewallPort() != 0 {
		t.Fatal("nothing is on, the TCP port must be closed")
	}
}

// Sound that waited too long is dropped, control frames never are.
func TestDataAudioAge(t *testing.T) {
	for _, ch := range []string{"audio", "ctl"} {
		c := &dataConn{channel: ch, wake: make(chan struct{}, 1), done: make(chan struct{})}
		c.push([]byte{1})
		c.push([]byte{2})
		time.Sleep(dataAudioAge + 30*time.Millisecond)
		c.push([]byte{3})
		want := map[string]int{"audio": 1, "ctl": 3}[ch]
		if len(c.queue) != want || c.dropped != uint64(3-want) {
			t.Fatalf("%s: %d queued, %d dropped", ch, len(c.queue), c.dropped)
		}
	}
}

// The network of the cameras has its own channel, and only one studio may be on it.
func TestDataLan(t *testing.T) {
	_, _, base, key := dataSetup(t)
	control, code := dataDial(t, base, key, "role=control&chan=lan&id=aaaaaaaa&name=Regie")
	if code != 101 {
		t.Fatalf("control room: %d", code)
	}
	studio, code := dataDial(t, base, key, "role=studio&chan=lan&id=bbbbbbbb&name=Studio")
	if code != 101 {
		t.Fatalf("studio: %d", code)
	}
	if _, code := dataDial(t, base, key, "role=studio&chan=lan&id=cccccccc&name=Other"); code != 409 {
		t.Fatalf("second studio: %d", code)
	}
	tally, code := dataDial(t, base, key, "role=studio&chan=ctl&id=bbbbbbbb&name=Studio")
	if code != 101 {
		t.Fatalf("tally next to it: %d", code)
	}
	control.send(35, 1, "drive")
	if head, p := studio.want(t, 35); head[1] != 1 || p != "drive" {
		t.Fatalf("got %v %q", head, p)
	}
	studio.send(35, 1, "ack")
	if _, p := control.want(t, 35); p != "ack" {
		t.Fatalf("got %q", p)
	}
	control.send(4, 0, "")
	tally.send(1, 0, "")
	if head, _ := tally.wantAny(t); head[0] == 4 {
		t.Fatal("a frame of the cameras reached the tally")
	}
}
