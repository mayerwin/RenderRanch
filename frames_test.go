package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestSanitizeFrame(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, b, 0o644)
		return p
	}
	src := image.NewNRGBA64(image.Rect(0, 0, 8, 8))
	src.Set(3, 4, color.NRGBA64{R: 0x1234, G: 0xffff, B: 7, A: 0xffff})
	var good bytes.Buffer
	png.Encode(&good, src)

	p := write("good.png", good.Bytes())
	if err := sanitizeFrame(p); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	got, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if got.At(3, 4) != src.At(3, 4) && color.NRGBA64Model.Convert(got.At(3, 4)) != src.At(3, 4) {
		t.Fatalf("pixel changed: %v", got.At(3, 4))
	}

	for name, data := range map[string][]byte{
		"truncated": good.Bytes()[:good.Len()-20],
		"script":    []byte("@echo off\r\ncalc.exe\r\n"),
		"exr":       []byte("\x76\x2f\x31\x01rest"),
		"html":      []byte("<html><script>alert(1)</script>"),
	} {
		if err := sanitizeFrame(write(name, data)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestCheckFrameFormats(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		ext, data string
		ok        bool
	}{
		{"exr", "\x76\x2f\x31\x01rest", true},
		{"exr", "<html>", false},
		{"jpg", "\xff\xd8\xff\xe0", true},
		{"tif", "II*\x00....", true},
		{"tif", "@echo off", false},
		{"tga", "\x00\x00\x02\x00", true},
		{"tga", "MZ\x90\x00", false},
	} {
		p := filepath.Join(dir, "f."+c.ext)
		os.WriteFile(p, []byte(c.data), 0o644)
		if err := checkFrame(p, c.ext); (err == nil) != c.ok {
			t.Errorf("%s %q: got %v", c.ext, c.data, err)
		}
	}
}

// RR_TEST_PNG=<frame.png> checks a real Blender frame keeps its pixels.
func TestSanitizeRealFrame(t *testing.T) {
	src := os.Getenv("RR_TEST_PNG")
	if src == "" {
		t.Skip("set RR_TEST_PNG")
	}
	raw, _ := os.ReadFile(src)
	p := filepath.Join(t.TempDir(), "f.png")
	os.WriteFile(p, raw, 0o644)
	if err := sanitizeFrame(p); err != nil {
		t.Fatal(err)
	}
	a, _ := png.Decode(bytes.NewReader(raw))
	bb, _ := os.ReadFile(p)
	b, err := png.Decode(bytes.NewReader(bb))
	if err != nil {
		t.Fatal(err)
	}
	r := a.Bounds()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			r1, g1, b1, a1 := a.At(x, y).RGBA()
			r2, g2, b2, a2 := b.At(x, y).RGBA()
			if r1 != r2 || g1 != g2 || b1 != b2 || a1 != a2 {
				t.Fatalf("pixel %d,%d differs", x, y)
			}
		}
	}
	t.Logf("%d -> %d bytes", len(raw), len(bb))
}
