package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// BlenderInstall is one Blender found on this computer (or downloaded by the app).
type BlenderInstall struct {
	Path     string `json:"path"`
	Version  string `json:"version"`  // e.g. "5.3.0"
	Portable bool   `json:"portable"` // downloaded by this app
}

var versionRe = regexp.MustCompile(`Blender (\d+\.\d+(?:\.\d+)?)`)

var versionCache sync.Map // path+mtime -> version

// blenderVersion runs "blender --version" (cached per file and date).
func blenderVersion(path string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	key := fmt.Sprintf("%s|%d", path, fi.ModTime().UnixNano())
	if v, ok := versionCache.Load(key); ok {
		return v.(string), nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--factory-startup", "--version")
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		return "", err
	}
	m := versionRe.FindStringSubmatch(string(out))
	if m == nil {
		return "", fmt.Errorf("could not read the Blender version of %s", path)
	}
	v := m[1]
	if strings.Count(v, ".") == 1 {
		v += ".0"
	}
	versionCache.Store(key, v)
	return v, nil
}

// candidateBlenders lists the Blender executables we know where to look for.
func candidateBlenders(p *Paths) []string {
	var c []string
	// Portable copies downloaded by this app.
	if entries, err := os.ReadDir(p.Blender); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				c = append(c, filepath.Join(p.Blender, e.Name(), exeName("blender")))
			}
		}
	}
	if runtime.GOOS == "windows" {
		for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramW6432"), `C:\Program Files`} {
			if root == "" {
				continue
			}
			m, _ := filepath.Glob(filepath.Join(root, "Blender Foundation", "*", "blender.exe"))
			c = append(c, m...)
			c = append(c, filepath.Join(root, "Steam", "steamapps", "common", "Blender", "blender.exe"))
		}
		if pf86 := os.Getenv("ProgramFiles(x86)"); pf86 != "" {
			c = append(c, filepath.Join(pf86, "Steam", "steamapps", "common", "Blender", "blender.exe"))
		}
	} else {
		if lp, err := exec.LookPath("blender"); err == nil {
			c = append(c, lp)
		}
		c = append(c, "/usr/bin/blender", "/usr/local/bin/blender", "/snap/bin/blender")
		m, _ := filepath.Glob("/opt/blender*/blender")
		c = append(c, m...)
		home, _ := os.UserHomeDir()
		m, _ = filepath.Glob(filepath.Join(home, "blender*", "blender"))
		c = append(c, m...)
	}
	seen := map[string]bool{}
	var out []string
	for _, x := range c {
		x = filepath.Clean(x)
		if seen[strings.ToLower(x)] || !fileExists(x) {
			continue
		}
		seen[strings.ToLower(x)] = true
		out = append(out, x)
	}
	return out
}

func findBlenders(p *Paths) []BlenderInstall {
	var res []BlenderInstall
	for _, path := range candidateBlenders(p) {
		v, err := blenderVersion(path)
		if err != nil {
			continue
		}
		res = append(res, BlenderInstall{Path: path, Version: v, Portable: strings.HasPrefix(path, p.Blender)})
	}
	sort.Slice(res, func(i, j int) bool { return compareVersions(res[i].Version, res[j].Version) > 0 })
	return res
}

func compareVersions(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 3; i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	return 0
}

func blenderPlatformSuffix() (string, error) {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "windows/amd64":
		return "windows-x64.zip", nil
	case "windows/arm64":
		return "windows-arm64.zip", nil
	case "linux/amd64":
		return "linux-x64.tar.xz", nil
	}
	return "", fmt.Errorf("no portable Blender download for %s/%s", runtime.GOOS, runtime.GOARCH)
}

// latestBlenderVersion reads download.blender.org to find the newest release.
func latestBlenderVersion() (string, error) {
	page, err := httpGetString("https://download.blender.org/release/")
	if err != nil {
		return "", err
	}
	dirs := regexp.MustCompile(`href="Blender(\d+\.\d+)/"`).FindAllStringSubmatch(page, -1)
	if len(dirs) == 0 {
		return "", fmt.Errorf("no Blender releases listed")
	}
	sort.Slice(dirs, func(i, j int) bool { return compareVersions(dirs[i][1], dirs[j][1]) > 0 })
	suffix, err := blenderPlatformSuffix()
	if err != nil {
		return "", err
	}
	for _, d := range dirs[:min(3, len(dirs))] {
		list, err := httpGetString("https://download.blender.org/release/Blender" + d[1] + "/")
		if err != nil {
			continue
		}
		re := regexp.MustCompile(`blender-(\d+\.\d+\.\d+)-` + regexp.QuoteMeta(suffix))
		var best string
		for _, m := range re.FindAllStringSubmatch(list, -1) {
			if best == "" || compareVersions(m[1], best) > 0 {
				best = m[1]
			}
		}
		if best != "" {
			return best, nil
		}
	}
	return "", fmt.Errorf("no Blender download found for this computer")
}

// downloadBlender fetches the official portable build of an exact version
// into the app's data folder (no installer, nothing outside that folder).
func downloadBlender(p *Paths, version string, prog *Progress) (string, error) {
	suffix, err := blenderPlatformSuffix()
	if err != nil {
		return "", err
	}
	parts := strings.Split(version, ".")
	if len(parts) < 2 {
		return "", fmt.Errorf("bad Blender version %q", version)
	}
	series := parts[0] + "." + parts[1]
	base := "https://download.blender.org/release/Blender" + series + "/"
	file := "blender-" + version + "-" + suffix
	sums, err := httpGetString(base + "blender-" + version + ".sha256")
	if err != nil {
		return "", fmt.Errorf("cannot reach download.blender.org: %w", err)
	}
	var want string
	sc := bufio.NewScanner(strings.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == file {
			want = f[0]
		}
	}
	if want == "" {
		return "", fmt.Errorf("Blender %s has no download for this computer", version)
	}
	dest := filepath.Join(p.Blender, version)
	archive := filepath.Join(p.Blender, file)
	label := "Downloading Blender " + version
	if err := downloadFile(base+file, archive, want, prog, label); err != nil {
		return "", err
	}
	defer os.Remove(archive)
	tmp := dest + ".unpacking"
	os.RemoveAll(tmp)
	// The archive has one top folder (blender-5.3.0-windows-x64/...): strip it.
	strip := func(name string) string {
		i := strings.Index(name, "/")
		if i < 0 || i == len(name)-1 {
			return ""
		}
		return name[i+1:]
	}
	if err := extractArchive(archive, tmp, strip, prog, "Unpacking Blender "+version); err != nil {
		os.RemoveAll(tmp)
		return "", err
	}
	os.RemoveAll(dest)
	if err := os.Rename(tmp, dest); err != nil {
		return "", err
	}
	exe := filepath.Join(dest, exeName("blender"))
	if !fileExists(exe) {
		return "", fmt.Errorf("the Blender download did not contain %s", exeName("blender"))
	}
	return exe, nil
}

// ensureBlenderVersion returns a Blender of exactly this version, downloading it if needed.
var blenderVersionRe = regexp.MustCompile(`^(\d{1,2})\.(\d{1,2})(\.\d{1,3})?$`)

// minBlender is the oldest Blender a worker accepts to run for a server: a
// server cannot make workers run an old build with known-vulnerable file
// readers.
const minBlenderMajor, minBlenderMinor = 4, 2

func blenderVersionOK(v string) bool {
	m := blenderVersionRe.FindStringSubmatch(v)
	if m == nil {
		return false
	}
	maj, _ := strconv.Atoi(m[1])
	mnr, _ := strconv.Atoi(m[2])
	return maj > minBlenderMajor || maj == minBlenderMajor && mnr >= minBlenderMinor
}

func ensureBlenderVersion(p *Paths, version string, prog *Progress) (string, error) {
	if !blenderVersionOK(version) {
		return "", fmt.Errorf("the server asks for Blender %q: workers only use Blender %d.%d or newer", cleanName(version), minBlenderMajor, minBlenderMinor)
	}
	for _, b := range findBlenders(p) {
		if b.Version == version {
			return b.Path, nil
		}
	}
	return downloadBlender(p, version, prog)
}

// RecentFile is a .blend file Blender opened recently.
type RecentFile struct {
	Path     string    `json:"path"`
	Name     string    `json:"name"`
	Modified time.Time `json:"modified"`
}

func blenderConfigRoots() []string {
	if runtime.GOOS == "windows" {
		return []string{filepath.Join(os.Getenv("APPDATA"), "Blender Foundation", "Blender")}
	}
	home, _ := os.UserHomeDir()
	roots := []string{filepath.Join(home, ".config", "blender")}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		roots = append(roots, filepath.Join(x, "blender"))
	}
	return roots
}

// recentBlendFiles reads Blender's own "recent files" lists (all versions).
func recentBlendFiles() []RecentFile {
	seen := map[string]bool{}
	var res []RecentFile
	for _, root := range blenderConfigRoots() {
		lists, _ := filepath.Glob(filepath.Join(root, "*", "config", "recent-files.txt"))
		for _, l := range lists {
			b, err := os.ReadFile(l)
			if err != nil {
				continue
			}
			for _, line := range strings.Split(string(b), "\n") {
				line = strings.TrimSpace(line)
				if line == "" || seen[strings.ToLower(line)] {
					continue
				}
				seen[strings.ToLower(line)] = true
				fi, err := os.Stat(line)
				if err != nil || fi.IsDir() {
					continue
				}
				res = append(res, RecentFile{Path: line, Name: filepath.Base(line), Modified: fi.ModTime()})
			}
		}
	}
	sort.Slice(res, func(i, j int) bool { return res[i].Modified.After(res[j].Modified) })
	if len(res) > 12 {
		res = res[:12]
	}
	return res
}
