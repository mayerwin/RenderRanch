package main

import (
	"os"
	"path/filepath"
	"testing"
)

// RR_TEST_BLEND=<file.blend> checks a real file (e.g. a packed job).
func TestCheckBlendPathsReal(t *testing.T) {
	p := os.Getenv("RR_TEST_BLEND")
	if p == "" {
		t.Skip("set RR_TEST_BLEND")
	}
	if err := checkBlendPaths(p); err != nil {
		t.Fatal(err)
	}
}

func TestScanBlendUNC(t *testing.T) {
	// Old-style header, little endian, 8-byte pointers: one LI block with a UNC path.
	b := []byte("BLENDER-v405")
	block := func(code string, data []byte) []byte {
		h := make([]byte, 24)
		copy(h, code)
		h[4] = byte(len(data))
		return append(h, data...)
	}
	b = append(b, block("LI\x00\x00", []byte("\x00\x00"+`\\attacker\share\lib.blend`+"\x00"))...)
	b = append(b, block("ENDB", nil)...)
	p := filepath.Join(t.TempDir(), "x.blend")
	os.WriteFile(p, b, 0o644)
	if err := checkBlendPaths(p); err == nil {
		t.Fatal("UNC library path not refused")
	}
	for _, unc := range []string{`\\h\s\x.ttf`, `/\h\s\x.ttf`, `\/h/s/x.ttf`} {
		v := []byte("BLENDER-v405")
		v = append(v, block("VF\x00\x00", []byte("\x00"+unc+"\x00"))...)
		v = append(v, block("ENDB", nil)...)
		os.WriteFile(p, v, 0o644)
		if err := checkBlendPaths(p); err == nil {
			t.Errorf("%s not refused", unc)
		}
	}
	clean := []byte("BLENDER-v405")
	clean = append(clean, block("LI\x00\x00", []byte("//lib.blend\x00"))...)
	clean = append(clean, block("ENDB", nil)...)
	os.WriteFile(p, clean, 0o644)
	if err := checkBlendPaths(p); err != nil {
		t.Fatal(err)
	}
}
