package main

// Data channel: tally, talkback and PTZ between the control room (FastVideo Receiver) and the studio (FastVideo
// Sender), next to the SRT signals. Both sides call the bridge over TLS on TCP <SRT port>, the port remote access
// uses as well, and the bridge passes the frames on: control room -> every studio, studio -> control room.
//
// Why TCP and not SRT: nothing is lost and there is no fixed buffer, so on a good line the delay is that of the line.
// The price is that one lost packet holds back everything behind it. Therefore:
//   - up to three connections per side, "ctl" (tally), "audio" (talkback) and "lan" (network of the cameras, PTZ):
//     neither sound nor the web page of a camera holds up the tally;
//   - every frame carries a time stamp of its sender; the receiving side drops what is too old (package datalink);
//   - sound that waited here for more than dataAudioAge is dropped, oldest first, and a side that takes nothing for
//     dataAudioWrite is cut off so that it connects anew (both values from FastAudio);
//   - every side sends a ping twice a second; silence for dataSilence ends the connection.
//
// The key of the data channel is its own (config "data"). It does not open the interface, and the interface
// password does not open the data channel.
//
// A connection starts as an HTTP/1.1 request that is upgraded:
//   GET /data?role=control|studio&chan=ctl|audio|lan&id=<random>&name=<label>
//   Authorization: Bearer <key>      Upgrade: srt-bridge-data/1
// After the 101 answer both sides send frames, integers big-endian:
//   type u8 | camera u8 | source u8 | 0 | payload length u16 | 0 u16 | sequence u32 | time stamp u64 (us) | payload
// The bridge writes the number of the connection into "source", answers pings itself and tells every side once a
// second who is on the other side (dataPeers, JSON list of names). It does not look into any other frame.

import (
	"bufio"
	"crypto/subtle"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	dataProtocol   = "srt-bridge-data/1"
	dataHeader     = 20
	dataMaxPayload = 4096
	dataPing       = 1
	dataPong       = 2
	dataPeers      = 3
	dataMaxStudios = 8

	dataSilence    = 3 * time.Second
	dataAudioAge   = 100 * time.Millisecond
	dataAudioWrite = 200 * time.Millisecond
	dataCtlWrite   = 2 * time.Second
	dataQueueMax   = 256
)

// DataConfig is saved in config.json.
type DataConfig struct {
	Enabled bool   `json:"enabled"`
	Key     string `json:"key"` // both sides need it; made when the channel is switched on for the first time
}

// DataStatus is what the interface shows.
type DataStatus struct {
	Enabled bool       `json:"enabled"`
	Link    string     `json:"link,omitempty"` // to paste on both sides; holds the key, only shown on the bridge PC
	Peers   []DataPeer `json:"peers"`
}

type DataPeer struct {
	Role    string `json:"role"`
	Channel string `json:"channel"`
	Name    string `json:"name"`
	Addr    string `json:"addr"`
	Since   int64  `json:"since"`
	Dropped uint64 `json:"dropped"` // sound frames that waited too long
}

type dataFrame struct {
	b  []byte
	at time.Time
}

type dataConn struct {
	role, channel, id, name, addr string

	nc    net.Conn
	src   byte
	since time.Time

	mu      sync.Mutex
	queue   []dataFrame
	dropped uint64
	wake    chan struct{}
	done    chan struct{}
	once    sync.Once
}

func (c *dataConn) close() { c.once.Do(func() { close(c.done); c.nc.Close() }) }

// push queues a frame; it never waits.
func (c *dataConn) push(b []byte) {
	now := time.Now()
	c.mu.Lock()
	if c.channel == "audio" {
		for len(c.queue) > 0 && now.Sub(c.queue[0].at) > dataAudioAge {
			c.queue = c.queue[1:]
			c.dropped++
		}
	}
	full := len(c.queue) >= dataQueueMax
	if !full {
		c.queue = append(c.queue, dataFrame{b, now})
	}
	c.mu.Unlock()
	if full {
		c.close() // takes nothing any more
		return
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *dataConn) next() ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.queue) == 0 {
		return nil, false
	}
	b := c.queue[0].b
	c.queue = c.queue[1:]
	return b, true
}

func (c *dataConn) writeLoop() {
	defer c.close()
	limit := dataCtlWrite
	if c.channel == "audio" {
		limit = dataAudioWrite
	}
	for {
		select {
		case <-c.done:
			return
		case <-c.wake:
		}
		for {
			b, ok := c.next()
			if !ok {
				break
			}
			c.nc.SetWriteDeadline(time.Now().Add(limit))
			if _, err := c.nc.Write(b); err != nil {
				return
			}
		}
	}
}

type dataHub struct {
	h *Hub

	mu      sync.Mutex
	conns   map[*dataConn]bool
	lastSrc byte
	refused time.Time // a wrong key is noted at most every 30 s
}

func newDataHub(h *Hub) *dataHub { return &dataHub{h: h, conns: map[*dataConn]bool{}} }

func (h *Hub) dataConf() DataConfig {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cfg.Data
}

// DataUpdate changes the data channel; a nil field stays as it is.
type DataUpdate struct {
	Enabled *bool `json:"enabled"`
	NewKey  bool  `json:"newKey"`
}

// update saves the change; whoever is connected has to come back after a switch-off or with the new key.
func (d *dataHub) update(u DataUpdate) error {
	h := d.h
	h.mu.Lock()
	next := *h.cfg
	if u.Enabled != nil {
		next.Data.Enabled = *u.Enabled
	}
	if u.NewKey || (next.Data.Enabled && next.Data.Key == "") {
		next.Data.Key = newToken()
	}
	old := h.cfg.Data
	err := h.commitLocked(next)
	if err == nil {
		if old.Enabled != next.Data.Enabled {
			h.eventf("data channel switched %s", map[bool]string{true: "on", false: "off"}[next.Data.Enabled])
		}
		if old.Key != "" && old.Key != next.Data.Key {
			h.eventf("data channel: new key, the old one no longer works")
		}
	}
	h.mu.Unlock()
	if err == nil && (!next.Data.Enabled || old.Key != next.Data.Key) {
		d.closeAll()
	}
	return err
}

func (d *dataHub) closeAll() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for c := range d.conns {
		c.close()
	}
}

func (d *dataHub) status() *DataStatus {
	st := &DataStatus{Enabled: d.h.dataConf().Enabled, Peers: []DataPeer{}}
	d.mu.Lock()
	defer d.mu.Unlock()
	for c := range d.conns {
		c.mu.Lock()
		st.Peers = append(st.Peers, DataPeer{c.role, c.channel, c.name, c.addr, c.since.Unix(), c.dropped})
		c.mu.Unlock()
	}
	sort.Slice(st.Peers, func(i, j int) bool {
		a, b := st.Peers[i], st.Peers[j]
		return a.Role+a.Name+a.Channel+a.Addr < b.Role+b.Name+b.Channel+b.Addr
	})
	return st
}

// add takes the connection in, or says why not.
func (d *dataHub) add(c *dataConn) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	var old *dataConn
	same := 0
	for o := range d.conns {
		if o.role != c.role || o.channel != c.channel {
			continue
		}
		if o.id == c.id {
			old = o // the same program again: its old connection hangs
			continue
		}
		same++
	}
	if c.role == "control" && same > 0 {
		return errors.New("another control room is connected")
	}
	if c.channel == "lan" && same > 0 {
		return errors.New("another studio has camera control switched on") // two would both move their cameras
	}
	if same >= dataMaxStudios {
		return errors.New("too many studios are connected")
	}
	if old != nil {
		delete(d.conns, old)
		old.close()
	}
	for used := true; used; {
		d.lastSrc++
		used = d.lastSrc == 0
		for o := range d.conns {
			used = used || o.src == d.lastSrc
		}
	}
	c.src = d.lastSrc
	d.conns[c] = true
	return nil
}

func (d *dataHub) remove(c *dataConn) {
	d.mu.Lock()
	delete(d.conns, c)
	d.mu.Unlock()
}

// relay passes a frame to everybody on the other side of the same channel.
func (d *dataHub) relay(from *dataConn, b []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for c := range d.conns {
		if c.channel == from.channel && c.role != from.role {
			c.push(b)
		}
	}
}

func (d *dataHub) peersFrame(to *dataConn) []byte {
	names := []string{}
	d.mu.Lock()
	for c := range d.conns {
		if c.channel == to.channel && c.role != to.role {
			names = append(names, c.name)
		}
	}
	d.mu.Unlock()
	sort.Strings(names)
	p, _ := json.Marshal(names)
	if len(p) > dataMaxPayload {
		p = []byte("[]")
	}
	b := make([]byte, dataHeader, dataHeader+len(p))
	b[0] = dataPeers
	binary.BigEndian.PutUint16(b[4:], uint16(len(p)))
	return append(b, p...)
}

func cleanName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if r := []rune(s); len(r) > 40 {
		s = string(r[:40])
	}
	return s
}

// serve answers GET /data on the HTTPS port.
func (d *dataHub) serve(w http.ResponseWriter, r *http.Request) {
	conf := d.h.dataConf()
	if !conf.Enabled {
		http.NotFound(w, r)
		return
	}
	bearer, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if conf.Key == "" || subtle.ConstantTimeCompare([]byte(bearer), []byte(conf.Key)) != 1 {
		d.mu.Lock()
		tell := time.Since(d.refused) > 30*time.Second
		if tell {
			d.refused = time.Now()
		}
		d.mu.Unlock()
		if tell {
			d.h.note("data channel: %s turned away, wrong key", clientIP(r))
		}
		jsonError(w, http.StatusUnauthorized, "wrong key")
		return
	}
	q := r.URL.Query()
	c := &dataConn{role: q.Get("role"), channel: q.Get("chan"), id: q.Get("id"), name: cleanName(q.Get("name")), addr: r.RemoteAddr,
		since: time.Now(), wake: make(chan struct{}, 1), done: make(chan struct{})}
	if r.Method != http.MethodGet || r.Header.Get("Upgrade") != dataProtocol || (c.role != "control" && c.role != "studio") ||
		(c.channel != "ctl" && c.channel != "audio" && c.channel != "lan") || len(c.id) < 8 || len(c.id) > 64 {
		jsonError(w, http.StatusBadRequest, "bad request")
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		jsonError(w, http.StatusHTTPVersionNotSupported, "HTTP/1.1 needed")
		return
	}
	nc, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	nc.SetDeadline(time.Time{}) // the time limits of the web server end here
	c.nc = nc
	if err := d.add(c); err != nil {
		nc.SetDeadline(time.Now().Add(2 * time.Second))
		io.WriteString(nc, "HTTP/1.1 409 Conflict\r\nConnection: close\r\nContent-Type: text/plain\r\n\r\n"+err.Error())
		nc.Close()
		return
	}
	defer d.remove(c)
	defer c.close()
	if t, ok := nc.(*tls.Conn); ok && c.channel == "audio" {
		if tc, ok := t.NetConn().(*net.TCPConn); ok {
			tc.SetWriteBuffer(16 << 10) // sound must not pile up in Windows either
		}
	}
	nc.SetWriteDeadline(time.Now().Add(dataCtlWrite))
	if _, err := io.WriteString(nc, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: "+dataProtocol+"\r\n\r\n"); err != nil {
		return
	}
	// The setting may have changed since the check above.
	if now := d.h.dataConf(); !now.Enabled || now.Key != conf.Key {
		return
	}
	d.h.note("data channel: %s %q connected (%s, %s)", c.role, c.name, c.channel, c.addr)
	go c.writeLoop()
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			c.push(d.peersFrame(c))
			select {
			case <-c.done:
				return
			case <-t.C:
			}
		}
	}()
	err = d.readLoop(c, rw.Reader)
	d.h.note("data channel: %s %q gone after %s (%s, %v)", c.role, c.name, time.Since(c.since).Round(time.Second), c.channel, err)
}

func (d *dataHub) readLoop(c *dataConn, r *bufio.Reader) error {
	head := make([]byte, dataHeader)
	for {
		c.nc.SetReadDeadline(time.Now().Add(dataSilence))
		if _, err := io.ReadFull(r, head); err != nil {
			return err
		}
		n := int(binary.BigEndian.Uint16(head[4:]))
		if n > dataMaxPayload {
			return errors.New("frame too long")
		}
		b := make([]byte, dataHeader+n)
		copy(b, head)
		if _, err := io.ReadFull(r, b[dataHeader:]); err != nil {
			return err
		}
		b[2] = c.src
		switch b[0] {
		case dataPing:
			b[0] = dataPong
			c.push(b)
		case dataPong, dataPeers:
			// only the bridge sends these
		default:
			d.relay(c, b)
		}
	}
}
