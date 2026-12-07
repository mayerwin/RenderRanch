package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Paths: everything the app writes lives under one folder (on Windows,
// RenderRanch-data next to the app), so removing the app means deleting
// that folder too.
type Paths struct {
	Root     string // RenderRanch-data next to the app (Windows), or the per-user data folder
	Blender  string // portable Blender versions downloaded by the app
	Flamenco string // Flamenco binaries
	Server   string // server state: jobs, packed .blend files, Flamenco Manager database
	Worker   string // worker state: Flamenco Worker config and credentials
	Cache    string // worker: downloaded job files (deleted when done)
	Tmp      string // worker: frames waiting to be uploaded
	Bin      string // the task runner, found on PATH by Flamenco Worker
	Log      string
	Settings string
}

// dataDirName is the folder next to the app (Windows) that holds everything
// it keeps: deleting the app and this folder removes RenderRanch entirely.
const dataDirName = "RenderRanch-data"

// legacyDataDir is where 1.3.4 and older kept their data on Windows (and
// where Linux keeps it: services are installed and removed by a script).
func legacyDataDir() string {
	if runtime.GOOS == "windows" {
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "RenderRanch")
		}
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "renderranch")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "renderranch")
}

// defaultDataDir: on Windows, a RenderRanch-data folder next to the app
// (when that folder can be written; otherwise, e.g. in Program Files, the
// per-user app data). Data from an older version is moved there once.
func defaultDataDir() string {
	legacy := legacyDataDir()
	if runtime.GOOS != "windows" {
		return legacy
	}
	self, err := os.Executable()
	if err != nil {
		return legacy
	}
	if real, err := filepath.EvalSymlinks(self); err == nil {
		self = real
	}
	appDir := filepath.Dir(self)
	// OneDrive and iCloud cannot be told to skip a folder: an app kept there
	// keeps its data in the per-user app data instead (Dropbox can: below).
	for _, env := range []string{"OneDrive", "OneDriveConsumer", "OneDriveCommercial"} {
		if od := os.Getenv(env); od != "" && strings.HasPrefix(strings.ToLower(appDir)+`\`, strings.ToLower(filepath.Clean(od))+`\`) {
			return legacy
		}
	}
	if strings.Contains(strings.ToLower(appDir), `\iclouddrive`) {
		return legacy
	}
	dir := filepath.Join(appDir, dataDirName)
	if !fileExists(dir) {
		if fileExists(filepath.Join(legacy, "settings.json")) {
			// Moved, not copied: the farm keeps its identity and nothing is
			// left behind in AppData. When it cannot be moved now (another
			// copy of the app uses it), it is used where it is this time.
			dropboxIgnore(legacy) // before it lands in a synced folder (it moves with it)
			if err := os.Rename(legacy, dir); err != nil {
				// Only another drive is copied (ERROR_NOT_SAME_DEVICE); a
				// folder in use stays where it is until the next start.
				var le *os.LinkError
				if !errors.As(err, &le) || le.Err != syscall.Errno(17) {
					return legacy
				}
				os.MkdirAll(dir, 0o755)
				dropboxIgnore(dir)
				if copyErr := copyTree(legacy, dir); copyErr != nil {
					os.RemoveAll(dir)
					return legacy
				}
				os.RemoveAll(legacy)
			}
		} else if err := os.MkdirAll(dir, 0o755); err != nil {
			return legacy // the app's folder is read-only
		}
	}
	dropboxIgnore(dir)
	return dir
}

// dropboxIgnore: Blender copies and renders in progress never go to the
// cloud when the app sits in a Dropbox folder (an NTFS stream Dropbox reads;
// harmless elsewhere).
func dropboxIgnore(dir string) {
	os.WriteFile(dir+":com.dropbox.ignored", []byte("1"), 0o644)
}

// copyTree copies a folder (used when moving data to another drive).
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		info, _ := d.Info()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}

func newPaths(root string) (*Paths, error) {
	if root == "" {
		root = defaultDataDir()
	}
	root, _ = filepath.Abs(root)
	p := &Paths{
		Root:     root,
		Blender:  filepath.Join(root, "blender"),
		Flamenco: filepath.Join(root, "flamenco"),
		Server:   filepath.Join(root, "server"),
		Worker:   filepath.Join(root, "worker"),
		Cache:    filepath.Join(root, "cache"),
		Tmp:      filepath.Join(root, "tmp"),
		Bin:      filepath.Join(root, "bin"),
		Log:      filepath.Join(root, "app.log"),
		Settings: filepath.Join(root, "settings.json"),
	}
	for _, d := range []string{p.Root, p.Blender, p.Flamenco, p.Server, p.Worker, p.Cache, p.Tmp, p.Bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// logBuffer keeps the last lines of the log for the web page.
type logBuffer struct {
	mu    sync.Mutex
	lines []string
}

var appLog = &logBuffer{}

func (l *logBuffer) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		l.lines = append(l.lines, s)
	}
	if len(l.lines) > 400 {
		l.lines = l.lines[len(l.lines)-400:]
	}
	return len(b), nil
}

func (l *logBuffer) Tail(n int) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n > len(l.lines) {
		n = len(l.lines)
	}
	return append([]string(nil), l.lines[len(l.lines)-n:]...)
}

func setupLogging(p *Paths) {
	// Keep the log small: start fresh when it passes 2 MB.
	if fi, err := os.Stat(p.Log); err == nil && fi.Size() > 2<<20 {
		_ = os.Remove(p.Log)
	}
	f, err := os.OpenFile(p.Log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	var w io.Writer = appLog
	if err == nil {
		w = io.MultiWriter(f, appLog, os.Stdout)
	} else {
		w = io.MultiWriter(appLog, os.Stdout)
	}
	log.SetOutput(w)
	log.SetFlags(log.Ltime)
}

// Settings are remembered between runs.
type Settings struct {
	Role          string `json:"role"`
	RememberRole  bool   `json:"remember_role"`
	WorkerEnabled bool   `json:"worker_enabled"`  // worker: take part in renders
	LowPriority   bool   `json:"low_priority"`    // worker: keep the computer usable
	UseGPU        bool   `json:"use_gpu"`         // worker: render on the GPU when possible
	ServerRenders bool   `json:"server_renders"`  // server: also render on this computer
	ServerAddress string `json:"server_address"`  // worker: fixed server instead of discovery
	BlenderPath   string `json:"blender_path"`    // server: Blender chosen by the user
	LastOutputDir string `json:"last_output_dir"` // server: remembered output parent
	// Read only to confirm farms joined with 1.3.2 or older (confirmOld):
	// this computer trusted them, or was installed with --trust-files.
	TrustFiles     bool     `json:"trust_files"`
	TrustedServers []string `json:"trusted_servers"`
	TrustNext      bool     `json:"trust_next"` // --trust-files: confirm the farm this computer joined
	// FarmOff: farms whose server turned this computer off from its page
	// (the other farms still get it).
	FarmOff []string `json:"farm_off,omitempty"`
	// Refused: servers (fingerprints) that refused this computer: it never
	// asks them again by itself.
	Refused []string `json:"refused,omitempty"`

	UpdateCheck     string    `json:"update_check"` // daily, weekly (default), monthly, never
	AutoUpdate      bool      `json:"auto_update"`  // install updates by itself (default on)
	LastUpdateCheck time.Time `json:"last_update_check"`
	LatestVersion   string    `json:"latest_version"`
}

// trusts: this computer trusts the files of that server (farm).
func (s Settings) trusts(serverID string) bool {
	for _, id := range s.TrustedServers {
		if serverID != "" && id == serverID {
			return true
		}
	}
	return false
}

func without(list []string, v string) []string {
	var keep []string
	for _, x := range list {
		if x != v {
			keep = append(keep, x)
		}
	}
	return keep
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func defaultSettings() Settings {
	return Settings{WorkerEnabled: true, LowPriority: true, UseGPU: true, ServerRenders: true, UpdateCheck: "weekly", AutoUpdate: true}
}

func loadSettings(path string) Settings {
	s := defaultSettings()
	b, err := os.ReadFile(path)
	if err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

// saveJSONPrivate is saveJSON for files with secrets (tokens): owner-only.
func saveJSONPrivate(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	os.Chmod(tmp, 0o600)
	return os.Rename(tmp, path)
}

func saveJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func uiURL(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://127.0.0.1:" + fmt.Sprint(uiPort) + "/"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/"
}

func pingExisting(listen string) bool {
	c := http.Client{Timeout: 800 * time.Millisecond}
	resp, err := c.Get(uiURL(listen) + "api/hello")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return strings.Contains(string(b), "renderranch")
}

func exeName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

// computerName overrides the hostname (--name), e.g. for virtual machines.
var computerName string

func hostname() string {
	if computerName != "" {
		return computerName
	}
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "computer"
	}
	return h
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
