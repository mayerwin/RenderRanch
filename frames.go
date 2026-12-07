package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image/png"
	"io"
	"os"
)

// checkFrame accepts an uploaded frame only if it is an image of the job's
// format. PNG frames (the default, and what video renders use) are also
// rewritten by sanitizeFrame; the other formats (EXR, TIFF, JPEG...) are
// kept exactly as rendered, so only their first bytes are checked.
func checkFrame(path, ext string) error {
	if ext == "png" {
		return sanitizeFrame(path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	head := make([]byte, 16)
	n, _ := io.ReadFull(f, head)
	f.Close()
	head = head[:n]
	has := func(sig string) bool { return bytes.HasPrefix(head, []byte(sig)) }
	ok := false
	switch ext {
	case "jpg":
		ok = has("\xff\xd8\xff")
	case "exr":
		ok = has("\x76\x2f\x31\x01")
	case "tif":
		ok = has("II*\x00") || has("MM\x00*")
	case "bmp":
		ok = has("BM")
	case "webp":
		ok = has("RIFF") && len(head) >= 12 && string(head[8:12]) == "WEBP"
	case "hdr":
		ok = has("#?RADIANCE") || has("#?RGBE")
	case "dpx":
		ok = has("SDPX") || has("XPDS")
	case "cin":
		ok = has("\x80\x2a\x5f\xd7") || has("\xd7\x5f\x2a\x80")
	case "jp2":
		ok = has("\x00\x00\x00\x0cjP  ") || has("\xff\x4f\xff\x51")
	case "rgb":
		ok = has("\x01\xda")
	case "avif":
		ok = len(head) >= 12 && (string(head[4:12]) == "ftypavif" || string(head[4:12]) == "ftypavis")
	default:
		// A format this app has no check for (a newer Blender's): kept as
		// rendered, never opened by the server.
		ok = n > 0
	case "tga":
		// TGA has no signature: image type 1-3 or 9-11, colour map 0 or 1.
		ok = len(head) >= 3 && head[1] <= 1 && (head[2] >= 1 && head[2] <= 3 || head[2] >= 9 && head[2] <= 11)
	}
	if !ok {
		return errors.New("the uploaded frame is not a ." + ext + " image")
	}
	return nil
}

// sanitizeFrame turns an uploaded frame into a PNG written by Go itself,
// before it joins the output folder. A worker only ever sends data, never
// anything the server runs; rewriting that data means what reads the frames
// later (Blender's video encoder, the page's preview, your image viewer)
// only ever parses bytes this app produced, never bytes a worker chose.
// Pixels and bit depth are kept; of the other chunks, only the colour and
// text ones Blender writes are copied, after checking their sizes
// (sRGB, gAMA, cHRM, cICP, pHYs, tEXt).
func sanitizeFrame(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	bad := errors.New("the uploaded frame is not a valid PNG image")
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 32768 || cfg.Height > 32768 ||
		int64(cfg.Width)*int64(cfg.Height) > 300_000_000 {
		return bad
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return bad
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return err
	}
	clean := out.Bytes()
	// Go's encoder writes signature + IHDR (8 + 25 bytes) first: the allowed
	// chunks of the original go right after it.
	keep := safeChunks(raw)
	res := make([]byte, 0, len(clean)+len(keep))
	res = append(res, clean[:33]...)
	res = append(res, keep...)
	res = append(res, clean[33:]...)
	return os.WriteFile(path, res, 0o644)
}

func safeChunks(b []byte) []byte {
	var out []byte
	sizes := map[string][2]int{"sRGB": {1, 1}, "gAMA": {4, 4}, "cHRM": {32, 32}, "cICP": {4, 4}, "pHYs": {9, 9}, "tEXt": {2, 65536}}
	texts := 0
	for i := 8; i+12 <= len(b); {
		n := int(binary.BigEndian.Uint32(b[i:]))
		if n < 0 || n > len(b)-i-12 {
			break
		}
		typ := string(b[i+4 : i+8])
		data := b[i+8 : i+8+n]
		i += 12 + n
		if typ == "IDAT" || typ == "IEND" {
			break
		}
		lim, ok := sizes[typ]
		if !ok || n < lim[0] || n > lim[1] {
			continue
		}
		if typ == "sRGB" && data[0] > 3 {
			continue
		}
		if typ == "tEXt" {
			if texts++; texts > 256 || !validText(data) {
				continue
			}
		}
		var c []byte
		c = binary.BigEndian.AppendUint32(c, uint32(n))
		c = append(c, typ...)
		c = append(c, data...)
		c = binary.BigEndian.AppendUint32(c, crc32.ChecksumIEEE(c[4:]))
		out = append(out, c...)
	}
	return out
}

// validText: a tEXt chunk is "keyword\0text", keyword 1-79 printable Latin-1
// characters, text without NULs.
func validText(d []byte) bool {
	k := bytes.IndexByte(d, 0)
	if k < 1 || k > 79 || bytes.IndexByte(d[k+1:], 0) >= 0 {
		return false
	}
	for _, c := range d[:k] {
		if c < 32 || (c > 126 && c < 161) {
			return false
		}
	}
	return true
}
