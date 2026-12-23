package main

import (
	"os"
	"testing"
)

// TestMain shuts libsrt down before the test program ends: its threads must not run into the process exit.
func TestMain(m *testing.M) {
	code := m.Run()
	srtCleanup()
	os.Exit(code)
}
