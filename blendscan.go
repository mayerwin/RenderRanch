package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/klauspost/compress/zstd"
)

// checkBlendPaths reads a .blend from the server before Blender opens it,
// and refuses one whose libraries, sounds, caches, volumes, movie clips or
// images point at a network path (\\host\share). Blender reads linked
// libraries as soon as it opens a file, before any of our scripts run, and
// on Windows opening \\host\... makes the system sign in to that host with
// this account's credentials. A server's packed files never need such paths:
// what was packed is inside the file, and what was not can't be read by the
// other computers anyway.
func checkBlendPaths(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 1<<16)
	magic, _ := br.Peek(4)
	var r io.Reader = br
	if bytes.Equal(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}) {
		d, err := zstd.NewReader(br, zstd.WithDecoderMaxMemory(4<<30))
		if err != nil {
			return err
		}
		defer d.Close()
		r = bufio.NewReaderSize(d, 1<<16)
	}
	return scanBlend(r)
}

var errBadBlend = errors.New("the .blend file from the server is not a valid Blender file")

func scanBlend(r io.Reader) error {
	head := make([]byte, 12)
	if _, err := io.ReadFull(r, head); err != nil || string(head[:7]) != "BLENDER" {
		return errBadBlend
	}
	var order binary.ByteOrder = binary.LittleEndian
	large := false // Blender 5 file format: 64-bit block sizes
	ptr := 8
	switch {
	case head[7] == '1' && head[8] == '7': // "BLENDER17-01v0503"
		rest := make([]byte, 5)
		if _, err := io.ReadFull(r, rest); err != nil || head[9] != '-' {
			return errBadBlend
		}
		if rest[0] == 'V' {
			order = binary.BigEndian
		}
		large = true
	case head[7] == '_' || head[7] == '-':
		if head[7] == '_' {
			ptr = 4
		}
		if head[8] == 'V' {
			order = binary.BigEndian
		}
	default:
		return errBadBlend
	}
	hdrLen := 16 + ptr
	if large {
		hdrLen = 32
	}
	bh := make([]byte, hdrLen)
	for {
		if _, err := io.ReadFull(r, bh); err != nil {
			return errBadBlend // the file must end with an ENDB block
		}
		code := string(bytes.TrimRight(bh[:4], "\x00"))
		var size int64
		if large {
			size = int64(order.Uint64(bh[16:24]))
		} else {
			size = int64(order.Uint32(bh[4:8]))
		}
		if code == "ENDB" {
			return nil
		}
		if size < 0 || size > 8<<30 {
			return errBadBlend
		}
		switch code {
		case "LI", "SO", "CF", "VO", "MC", "IM", "VF":
			if size > 1<<20 { // these blocks hold a struct, not data
				return errBadBlend
			}
			data := make([]byte, size)
			if _, err := io.ReadFull(r, data); err != nil {
				return errBadBlend
			}
			if p := uncPath(data); p != "" {
				return fmt.Errorf("the .blend file from the server refers to a network path (%s): not opening it", p)
			}
		default:
			if _, err := io.CopyN(io.Discard, r, size); err != nil {
				return errBadBlend
			}
		}
	}
}

// leading separators (\\, \/, /\) as one; Blender reads only "//" as
// leading separators (\, \/, /\) as one; Blender reads only "//" as
// "next to the .blend", so a path starting with two separators of which at
// least one is a backslash is a network path.
func uncPath(b []byte) string {
	sep := func(c byte) bool { return c == '\\' || c == '/' }
	for i := 0; i+3 < len(b); i++ {
		if sep(b[i]) && sep(b[i+1]) && (b[i] == '\\' || b[i+1] == '\\') && b[i+2] > ' ' && b[i+2] < 127 {
			end := i
			for end < len(b) && end-i < 80 && b[end] >= ' ' && b[end] < 127 {
				end++
			}
			return string(b[i:end])
		}
	}
	return ""
}
