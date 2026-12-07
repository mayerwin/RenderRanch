package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ulikunitz/xz"
)

// ProgressInfo is shown on the web page while something long happens.
type ProgressInfo struct {
	Label   string  `json:"label"`
	Done    int64   `json:"done"`
	Total   int64   `json:"total"`
	Percent float64 `json:"percent"`
	Active  bool    `json:"active"`
	Error   string  `json:"error"`
}

// Progress is a ProgressInfo that several goroutines update.
type Progress struct {
	mu sync.Mutex
	in ProgressInfo
}

func (p *Progress) Set(label string, done, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.in = ProgressInfo{Label: label, Done: done, Total: total, Active: true, Percent: -1}
	if total > 0 {
		p.in.Percent = float64(done) * 100 / float64(total)
	}
}

func (p *Progress) Finish(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.in.Active = false
	p.in.Error = ""
	if err != nil {
		p.in.Error = err.Error()
	}
}

func (p *Progress) Snapshot() ProgressInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.in
}

// No overall timeout (downloads take long), but a server that stops
// answering is noticed: 60 s for the headers, 2 minutes without a byte
// during a download (downloadOnce).
var httpClient = &http.Client{Timeout: 0, Transport: &http.Transport{
	Proxy: http.ProxyFromEnvironment, ResponseHeaderTimeout: 60 * time.Second,
	TLSHandshakeTimeout: 20 * time.Second, IdleConnTimeout: 90 * time.Second}}

const userAgent = "RenderRanch (+https://github.com/mayerwin/RenderRanch)"

func httpGet(url string) (*http.Response, error) {
	return httpGetCtx(context.Background(), url)
}

func httpGetCtx(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	return resp, nil
}

func httpGetString(url string) (string, error) {
	resp, err := httpGet(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return string(b), err
}

// downloadFile saves url to dest, checking the SHA-256 when one is given.
// It retries a few times: home Wi-Fi drops are common during 400 MB downloads.
func downloadFile(url, dest, wantSHA string, prog *Progress, label string) error {
	var lastErr error
	for attempt := 1; attempt <= 4; attempt++ {
		lastErr = downloadOnce(url, dest, wantSHA, prog, label)
		if lastErr == nil {
			return nil
		}
		time.Sleep(time.Duration(attempt*3) * time.Second)
	}
	return lastErr
}

func downloadOnce(url, dest, wantSHA string, prog *Progress, label string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const idle = 2 * time.Minute
	stall := time.AfterFunc(idle, cancel) // no byte for that long: give up (then retry)
	defer stall.Stop()
	resp, err := httpGetCtx(ctx, url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	tmp := dest + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	h := sha256.New()
	total := resp.ContentLength
	var done int64
	buf := make([]byte, 256<<10)
	last := time.Time{}
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			stall.Reset(idle)
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				os.Remove(tmp)
				return werr
			}
			h.Write(buf[:n])
			done += int64(n)
			if prog != nil && time.Since(last) > 300*time.Millisecond {
				prog.Set(label, done, total)
				last = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			os.Remove(tmp)
			return rerr
		}
	}
	f.Close()
	if total > 0 && done != total {
		os.Remove(tmp)
		return fmt.Errorf("download of %s stopped early (%d of %d bytes)", url, done, total)
	}
	if wantSHA != "" {
		got := hex.EncodeToString(h.Sum(nil))
		if !strings.EqualFold(got, wantSHA) {
			os.Remove(tmp)
			return fmt.Errorf("download of %s is corrupted (checksum mismatch)", url)
		}
	}
	return os.Rename(tmp, dest)
}

// noSymlinkOnPath refuses to write through a link an archive created
// earlier (e.g. "a" -> "/etc", then "a/passwd").
func noSymlinkOnPath(root, target string) error {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return err
	}
	cur := root
	for _, part := range strings.Split(filepath.Dir(rel), string(os.PathSeparator)) {
		if part == "." || part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		if fi, err := os.Lstat(cur); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("archive writes through a link: %s", rel)
		}
	}
	return nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// extractArchive unpacks a .zip, .tar.gz or .tar.xz into dest. When keep is
// not nil, only members for which keep(name) returns a non-empty path are
// written, at that path (relative to dest).
func extractArchive(archive, dest string, keep func(name string) string, prog *Progress, label string) error {
	if keep == nil {
		keep = func(n string) string { return n }
	}
	write := func(name string, mode os.FileMode, r io.Reader, isDir bool, linkTarget string) error {
		rel := keep(name)
		if rel == "" {
			return nil
		}
		target := filepath.Join(dest, filepath.FromSlash(rel))
		if !strings.HasPrefix(target, filepath.Clean(dest)+string(os.PathSeparator)) {
			return fmt.Errorf("unsafe path in archive: %s", name)
		}
		if err := noSymlinkOnPath(dest, target); err != nil {
			return err
		}
		if isDir {
			return os.MkdirAll(target, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if linkTarget != "" {
			_ = os.Remove(target)
			return os.Symlink(linkTarget, target)
		}
		if mode == 0 {
			mode = 0o644
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, r)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	}

	if strings.HasSuffix(archive, ".zip") {
		zr, err := zip.OpenReader(archive)
		if err != nil {
			return err
		}
		defer zr.Close()
		for i, zf := range zr.File {
			if prog != nil && i%50 == 0 {
				prog.Set(label, int64(i), int64(len(zr.File)))
			}
			if zf.FileInfo().IsDir() {
				if err := write(zf.Name, 0, nil, true, ""); err != nil {
					return err
				}
				continue
			}
			rc, err := zf.Open()
			if err != nil {
				return err
			}
			err = write(zf.Name, zf.Mode().Perm(), rc, false, "")
			rc.Close()
			if err != nil {
				return err
			}
		}
		return nil
	}

	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	var r io.Reader
	switch {
	case strings.HasSuffix(archive, ".tar.gz"), strings.HasSuffix(archive, ".tgz"):
		gz, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		r = gz
	case strings.HasSuffix(archive, ".tar.xz"):
		xr, err := xz.NewReader(f)
		if err != nil {
			return err
		}
		r = xr
	default:
		return fmt.Errorf("unknown archive type: %s", archive)
	}
	fi, _ := f.Stat()
	tr := tar.NewReader(r)
	for i := 0; ; i++ {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if prog != nil && i%50 == 0 && fi != nil {
			pos, _ := f.Seek(0, io.SeekCurrent)
			prog.Set(label, pos, fi.Size())
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			err = write(hdr.Name, 0, nil, true, "")
		case tar.TypeReg:
			err = write(hdr.Name, os.FileMode(hdr.Mode).Perm(), tr, false, "")
		case tar.TypeSymlink:
			err = write(hdr.Name, 0, nil, false, hdr.Linkname)
		}
		if err != nil {
			return err
		}
	}
}
