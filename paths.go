package main

import (
	"encoding/json"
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
	"time"
)

// Paths: everything the app writes lives under one folder, so removing the
// app means deleting that folder (the app can do it itself: "Remove downloads").
type Paths struct {
	Root     string // per-user data folder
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

func defaultDataDir() string {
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
	AutoJoin      bool   `json:"auto_join"`       // worker: join the only server found, without a click
	AutoAccept    bool   `json:"auto_accept"`     // server: accept computers that ask, without a click
	TrustFiles    bool   `json:"trust_files"`     // 1.3.1 only: trust any server (now: TrustNext, then TrustedServers)
	// worker: servers (IDs) whose files this computer trusts: it renders
	// their files that run Python or read network shares.
	TrustedServers []string `json:"trusted_servers"`
	TrustNext      bool     `json:"trust_next"`      // trust the server this computer works for next (--trust-files)
	TrustFlagUsed  bool     `json:"trust_flag_used"` // --trust-files was applied once: ignored from then on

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

// setTrust adds or removes a server from the trusted ones.
func (s *Settings) setTrust(serverID string, on bool) {
	var keep []string
	for _, id := range s.TrustedServers {
		if id != serverID {
			keep = append(keep, id)
		}
	}
	if on && serverID != "" {
		keep = append(keep, serverID)
	}
	s.TrustedServers = keep
}

func defaultSettings() Settings {
	return Settings{WorkerEnabled: true, LowPriority: true, UseGPU: true, ServerRenders: true, UpdateCheck: "weekly", AutoUpdate: true,
		AutoJoin: true, AutoAccept: true}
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
