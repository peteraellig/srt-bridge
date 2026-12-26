package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func prodHub(t *testing.T) *Hub {
	t.Helper()
	cfg := defaultConfig()
	return newHub(cfg, filepath.Join(t.TempDir(), "config.json")) // not started: no port is opened
}

func TestProductionFiles(t *testing.T) {
	h, stick := prodHub(t), t.TempDir()
	if name, listed, err := h.saveProductionAs(filepath.Join(strings.ToUpper(h.productionDir()), "Abend.json")); err != nil || !listed || name != "Abend" || h.cfg.Production != "Abend" {
		t.Fatal("save as in the own folder:", name, listed, err, h.cfg.Production)
	}
	if h.productionState().Changed {
		t.Error("changed right after saving")
	}
	if c, err := loadConfig(h.cfgPath); err != nil || c.Production != "Abend" || newHub(c, h.cfgPath).productionState().Changed {
		t.Error("after a restart:", err)
	}
	set(t, h, PlaceUpdate{Slot: 2, ID: ptr("gala-key"), PassIn: ptr("0123456789")})
	if name, listed, err := h.saveProductionAs(filepath.Join(stick, "Gala")); err != nil || listed || name != "Gala" || h.cfg.Production != "Abend" {
		t.Fatal("save as on a stick:", name, listed, err, h.cfg.Production)
	}
	if st := h.productionState(); len(st.List) != 1 || !st.Changed {
		t.Fatalf("a file on the stick changed the list: %+v", st)
	}
	never := func(string) bool { t.Error("asked without need"); return false }
	gala, stored := filepath.Join(stick, "Gala.json"), h.productionFile("Gala")
	if name, err := h.importProduction(gala, never); err != nil || name != "Gala" || h.cfg.Production != "Abend" {
		t.Fatal("import:", name, err)
	}
	os.WriteFile(stored, []byte("own"), 0o600)
	if name, err := h.importProduction(gala, func(string) bool { return false }); err != nil || name != "" {
		t.Fatal("not replaced:", name, err)
	}
	if b, _ := os.ReadFile(stored); string(b) != "own" {
		t.Fatal("replaced without permission")
	}
	if _, err := h.importProduction(gala, func(string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if _, err := h.importProduction(stored, never); err == nil {
		t.Error("imported a file of the list onto itself")
	}
	good, _ := os.ReadFile(gala)
	other := filepath.Join(stick, "other.json")
	for _, content := range []string{`{}`, `{"places":[]}`, `[1]`, `no json`, `{"srtPort":21101,"places":[null]}`,
		strings.Replace(string(good), `"id": ""`, `"id": "gala-key"`, 1), // the same key twice
		strings.Replace(string(good), `"0123456789"`, `"short"`, 1),
		strings.Replace(string(good), `"srtPort": 21101`, `"srtPort": 99999`, 1)} {
		os.WriteFile(other, []byte(content), 0o600)
		if _, err := h.importProduction(other, never); err == nil {
			t.Errorf("imported: %.80s", content)
		}
	}
	for _, name := range []string{"", "..", `a\b`, "a/b", "CON", "com1.x"} {
		if h.saveProduction(name) == nil {
			t.Errorf("name accepted: %q", name)
		}
	}

	mux := http.NewServeMux()
	productionDialogs(mux, h, func(save bool, title, start string) (string, error) {
		if save && start != "Abend.json" {
			t.Error("save as starts at", start)
		}
		return "", nil
	}, never)
	for _, p := range []string{"/api/import-production", "/api/save-production-as"} {
		r := httptest.NewRequest("POST", p, strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		if mux.ServeHTTP(w, r); w.Code != 200 || !strings.Contains(w.Body.String(), `"path":""`) {
			t.Error("cancelled:", p, w.Code, w.Body)
		}
		if !localOnlyAPI(r) {
			t.Error("a file window can be opened over remote access:", p)
		}
	}
}

// Loading brings back keys and matrix, a different number of signals included, devices can connect with the new keys,
// and what belongs to the PC stays.
func TestProductionLoad(t *testing.T) {
	h := testHub(t, false)
	set(t, h, PlaceUpdate{Slot: 1, ID: ptr("show-a"), Source: ptr(2)})
	set(t, h, PlaceUpdate{Slot: 2, ID: ptr("show-a2")})
	if err := h.saveProduction("A"); err != nil {
		t.Fatal(err)
	}
	set(t, h, PlaceUpdate{Slot: 1, ID: ptr("show-b"), Source: ptr(1)})
	if err := h.updateSettings(SettingsUpdate{SRTPort: 19001, LatencyMs: 120, Suffixes: []string{"forward"}, Slots: 12}); err != nil {
		t.Fatal(err)
	}
	h.cfg.PublicIP, h.cfg.Remote.APIToken, h.cfg.Data.Key, h.cfg.Whip.Path = "203.0.113.10", "token", "datakey", `C:\x\w.exe`
	if b, err := dial("show-b", ""); err != nil {
		t.Fatal(err)
	} else {
		defer b.Close()
	}
	if _, err := h.loadProduction("A", false); err != nil {
		t.Fatal(err)
	}
	c := h.cfg
	if c.Slots != 8 || len(h.rt) != 8 || c.Places[0].ID != "show-a" || c.Places[0].Source != 2 || c.Production != "A" || h.productionState().Changed {
		t.Fatalf("loaded: %d signals, %+v", c.Slots, c.Places[0])
	}
	if c.PublicIP != "203.0.113.10" || c.Remote.APIToken != "token" || c.Data.Key != "datakey" || c.Whip.Path != `C:\x\w.exe` {
		t.Error("the production changed settings of this PC")
	}
	if n := h.connCount(); n != 0 {
		t.Error("connections left:", n)
	}
	if h.srtErr != "" {
		t.Fatal("port:", h.srtErr)
	}
	if x, err := dial("show-b", ""); err == nil {
		x.Close()
		t.Error("the old key still works")
	}
	a, err := dial("show-a", "")
	if err != nil {
		t.Fatal("the key of the production:", err)
	}
	a.Close()

	// Over remote access the port stays.
	if err := h.updateSettings(SettingsUpdate{SRTPort: 19011, LatencyMs: 120, Suffixes: []string{"forward"}, Slots: 8}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.loadProduction("A", true); err == nil {
		t.Error("remote access changed the port")
	}
	if err := h.deleteProduction("A"); err != nil || h.cfg.Production != "" || len(h.productionState().List) != 0 {
		t.Error("delete:", err)
	}
}
