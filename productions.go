package main

// Productions: named copies of the setup of the bridge (ports, signals with their keys and passphrases, matrix, WHIP
// input), one JSON file each in the folder "productions" next to config.json. The files can be copied to another PC.
// The current settings are stored in config.json all the time, with or without a production.
// The same idea and the same buttons as in fastvideo SRT sender and receiver.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Production is the part of Config that belongs to a show. What belongs to the place or the PC is not in it: public IP,
// remote access and its password, the key of the data channel, Bridge Output, program paths.
type Production struct {
	Saved      string     `json:"saved"`
	SRTPort    int        `json:"srtPort"`
	PortMode   string     `json:"portMode"`
	LatencyMs  int        `json:"latencyMs"`
	Suffixes   []string   `json:"suffixes"`
	AcceptAny  bool       `json:"acceptAny"`
	NoOriginal bool       `json:"noOriginal"`
	Slots      int        `json:"slots"`
	Places     []*Place   `json:"places"`
	Whip       WhipConfig `json:"whip"` // without the program path
}

// ProductionState is what the interface shows.
type ProductionState struct {
	List    []string `json:"list"`
	Current string   `json:"current"` // the production last saved or loaded
	Changed bool     `json:"changed"` // the settings differ from that file
	Folder  string   `json:"folder"`
}

func (h *Hub) productionDir() string { return filepath.Join(filepath.Dir(h.cfgPath), "productions") }

func (h *Hub) productionFile(name string) string {
	return filepath.Join(h.productionDir(), name+".json")
}

// productionName checks a name that becomes a file name.
func productionName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("enter a name for the production")
	}
	if len([]rune(name)) > 60 {
		return "", errors.New("the name is longer than 60 characters")
	}
	if strings.ContainsAny(name, `\/:*?"<>|`) || strings.IndexFunc(name, func(c rune) bool { return c < 32 }) >= 0 {
		return "", errors.New(`the name must not contain \ / : * ? " < > |`)
	}
	if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") {
		return "", errors.New("the name must not start or end with a dot")
	}
	base := strings.ToUpper(strings.SplitN(name, ".", 2)[0])
	reserved := base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" ||
		(len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '0' && base[3] <= '9')
	if reserved {
		return "", errors.New("Windows does not allow this name")
	}
	return name, nil
}

func settingsOf(c *Config) Production {
	p := Production{SRTPort: c.SRTPort, PortMode: c.PortMode, LatencyMs: c.LatencyMs, Suffixes: c.Suffixes, AcceptAny: c.AcceptAny,
		NoOriginal: c.NoOriginal, Slots: c.Slots, Places: c.Places, Whip: c.Whip}
	p.Whip.Path = ""
	return p
}

// applyTo puts the production into c; the rest of c stays.
func (p Production) applyTo(c *Config) {
	c.SRTPort, c.PortMode, c.LatencyMs, c.Suffixes, c.AcceptAny = p.SRTPort, p.PortMode, p.LatencyMs, p.Suffixes, p.AcceptAny
	c.NoOriginal, c.Slots, c.Places = p.NoOriginal, p.Slots, p.Places
	path := c.Whip.Path
	c.Whip = p.Whip
	c.Whip.Path = path
}

// content is the production without the time it was saved, to compare two of them.
func (p Production) content() []byte {
	p.Saved = ""
	b, _ := json.Marshal(p)
	return b
}

func parseProduction(b []byte, file string) (Production, error) {
	b = bytes.TrimPrefix(b, []byte("\ufeff"))
	p := settingsOf(defaultConfig()) // what an older file does not have yet
	p.Places = nil
	var is struct { // any JSON file can be read as a production with standard values
		SRTPort *int              `json:"srtPort"`
		Places  []json.RawMessage `json:"places"`
	}
	if json.Unmarshal(b, &is) != nil || is.SRTPort == nil || len(is.Places) == 0 {
		return p, fmt.Errorf("%q is not a production of SRT Bridge", file)
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return p, fmt.Errorf("%s: %w", file, err)
	}
	p.Whip.Path = ""
	for i, pl := range p.Places {
		if pl == nil {
			return p, fmt.Errorf("%s: signal %d is empty", file, i+1)
		}
		for _, pass := range []string{pl.PassIn, pl.PassFwd} {
			if why := checkPassphrase(pass); why != "" {
				return p, fmt.Errorf("%s: signal %d: %s", file, i+1, why)
			}
		}
	}
	if err := checkWhipKey(p.Whip.Key); err != nil {
		return p, fmt.Errorf("%s: %w", file, err)
	}
	// normalize repairs a config.json so that the bridge can start. A production that would need a repair (a stream ID
	// used twice, a wrong port) is turned away instead: signals must not lose their key without a word.
	before := p.content()
	c := defaultConfig()
	p.applyTo(c)
	c.Suffixes = append([]string(nil), p.Suffixes...)
	c.Places = nil
	for _, pl := range p.Places {
		v := *pl
		c.Places = append(c.Places, &v)
	}
	c.normalize()
	if !bytes.Equal(before, settingsOf(c).content()) {
		return p, fmt.Errorf("%s: the file contains settings that do not fit together (ports, stream IDs or matrix)", file)
	}
	return p, nil
}

func readProduction(path string) (Production, []byte, error) {
	if st, err := os.Stat(path); err != nil {
		return Production{}, nil, err
	} else if st.Size() > 1<<20 {
		return Production{}, nil, errors.New("the file is too large for a production")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Production{}, nil, err
	}
	p, err := parseProduction(b, filepath.Base(path))
	return p, b, err
}

// rememberProductionLocked keeps the stored form of the current production, to tell whether something changed.
func (h *Hub) rememberProductionLocked() {
	h.prodStored = nil
	if h.cfg.Production == "" {
		return
	}
	if p, _, err := readProduction(h.productionFile(h.cfg.Production)); err == nil {
		h.prodStored = p.content()
	}
}

func (h *Hub) productionState() *ProductionState {
	st := &ProductionState{List: []string{}, Folder: h.productionDir()}
	files, _ := os.ReadDir(st.Folder)
	for _, f := range files {
		if n := f.Name(); !f.IsDir() && strings.EqualFold(filepath.Ext(n), ".json") {
			st.List = append(st.List, n[:len(n)-5])
		}
	}
	sort.Slice(st.List, func(a, b int) bool { return strings.ToLower(st.List[a]) < strings.ToLower(st.List[b]) })
	h.mu.Lock()
	defer h.mu.Unlock()
	st.Current = h.cfg.Production
	st.Changed = st.Current != "" && !bytes.Equal(settingsOf(h.cfg).content(), h.prodStored)
	return st
}

// setProductionLocked notes in config.json which production is the present one.
func (h *Hub) setProductionLocked(name string) error {
	next := *h.cfg
	next.Production = name
	if err := h.commitLocked(next); err != nil {
		return err
	}
	h.rememberProductionLocked()
	return nil
}

// writeProductionLocked stores the present setup in a file.
func (h *Hub) writeProductionLocked(path string) error {
	p := settingsOf(h.cfg)
	p.Saved = time.Now().Format("2006-01-02 15:04:05")
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, b, true)
}

func (h *Hub) saveProduction(name string) error {
	name, err := productionName(name)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := os.MkdirAll(h.productionDir(), 0o700); err != nil {
		return err
	}
	if err := h.writeProductionLocked(h.productionFile(name)); err != nil {
		return err
	}
	if err := h.setProductionLocked(name); err != nil {
		return err
	}
	h.eventf("production %q saved", name)
	return nil
}

// saveAsStart is the name the window «Save as» offers. It has no folder: the window is for other places than the list,
// and Windows begins where the last file was.
func (h *Hub) saveAsStart() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cfg.Production == "" {
		return "production.json"
	}
	return h.cfg.Production + ".json"
}

// saveProductionAs stores the setup where the window «Save as» says. In the folder of the list it becomes the present
// production; anywhere else (a USB stick) only the file is written, and list and present production stay.
func (h *Hub) saveProductionAs(path string) (name string, listed bool, err error) {
	if !strings.EqualFold(filepath.Ext(path), ".json") {
		path += ".json"
		if _, err := os.Stat(path); err == nil { // Windows has asked about the name without the ending
			return "", false, fmt.Errorf("%q exists already, choose it in the window to replace it", filepath.Base(path))
		}
	}
	name = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if sameFolder(filepath.Dir(path), h.productionDir()) {
		return name, true, h.saveProduction(name)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return name, false, h.writeProductionLocked(path)
}

// importProduction copies a production file into the list, without loading it. replace is asked when the name is
// taken; "" = not replaced.
func (h *Hub) importProduction(path string, replace func(name string) bool) (string, error) {
	name, err := productionName(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
	if err != nil {
		return "", err
	}
	if sameFolder(filepath.Dir(path), h.productionDir()) {
		return "", fmt.Errorf("%q is in the list already", name)
	}
	_, b, err := readProduction(path)
	if err != nil {
		return "", err
	}
	to := h.productionFile(name)
	if _, err := os.Stat(to); err == nil && !replace(name) {
		return "", nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := os.MkdirAll(h.productionDir(), 0o700); err != nil {
		return "", err
	}
	if err := writeFile(to, b, true); err != nil {
		return "", err
	}
	if strings.EqualFold(h.cfg.Production, name) {
		h.rememberProductionLocked() // the running setup now differs from it
	}
	return name, nil
}

// loadProduction takes over a stored setup. Every device is disconnected once and calls again; it then meets the new
// signals. remote: over remote access the port must stay, it is the port of the viewer too.
// whipRestart: srt-bridge-whip has to start again with the new settings.
func (h *Hub) loadProduction(name string, remote bool) (whipRestart bool, err error) {
	name, err = productionName(name)
	if err != nil {
		return false, err
	}
	p, _, err := readProduction(h.productionFile(name))
	if err != nil {
		return false, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if remote && (p.SRTPort != h.cfg.SRTPort || p.PortMode != h.cfg.PortMode) {
		return false, errors.New("this production has another port or port mode; it can only be loaded on the bridge PC itself")
	}
	next := *h.cfg
	p.applyTo(&next)
	next.Production = name
	if next.whipOn() {
		if err := next.checkWhipPort(next.Whip.Port); err != nil {
			return false, err
		}
	}
	old := h.cfg.Whip
	if err := h.commitLocked(next); err != nil {
		return false, err
	}
	h.stopLocked()
	for i := range h.rt {
		h.detachLocked(i)
	}
	for len(h.rt) < next.Slots {
		h.rt = append(h.rt, newPlaceRT())
	}
	h.rt = h.rt[:next.Slots]
	h.rejected = nil
	h.whip.off.Store(next.Whip.Off)
	h.rebuildLocked()
	h.eventf("production %q loaded: every device reconnects", name)
	if !h.closed {
		h.startLocked()
	}
	h.rememberProductionLocked()
	w := next.Whip
	return old.Port != w.Port || old.Key != w.Key || old.Bitrate != w.Bitrate || old.Enabled != w.Enabled, nil
}

func (h *Hub) deleteProduction(name string) error {
	name, err := productionName(name)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := os.Remove(h.productionFile(name)); err != nil {
		return err
	}
	h.eventf("production %q deleted", name)
	if strings.EqualFold(h.cfg.Production, name) {
		return h.setProductionLocked("")
	}
	return nil
}
