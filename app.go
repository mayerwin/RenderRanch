package main

import (
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// App holds the chosen role (server or worker) and the shared settings.
type App struct {
	paths    *Paths
	listen   string
	service  bool
	started  time.Time
	mu       sync.Mutex
	roleMu   sync.Mutex
	settings Settings
	role     string
	server   *Server
	worker   *Worker
	quitting bool
}

func newApp(p *Paths, listen string, service bool) (*App, error) {
	a := &App{paths: p, listen: listen, service: service, started: time.Now(), settings: loadSettings(p.Settings)}
	cleanOldExecutable()
	go a.updateLoop()
	// Leftovers of a previous run (crash, power cut) are never needed.
	cleanDir(p.Tmp)
	cleanDir(p.Cache)
	return a, nil
}

func cleanDir(d string) {
	entries, _ := os.ReadDir(d)
	for _, e := range entries {
		os.RemoveAll(filepath.Join(d, e.Name()))
	}
}

func (a *App) Settings() Settings {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.settings
}

func (a *App) updateSettings(f func(*Settings)) {
	a.mu.Lock()
	f(&a.settings)
	s := a.settings
	a.mu.Unlock()
	if err := saveJSON(a.paths.Settings, s); err != nil {
		log.Printf("cannot save settings: %v", err)
	}
}

func (a *App) Role() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.role
}

// startRole switches this computer to "server", "worker" or "" (back to the choice).
func (a *App) startRole(role string) {
	// One switch at a time: two quick clicks must not leave a server running
	// while the page says "no role".
	a.roleMu.Lock()
	defer a.roleMu.Unlock()
	a.mu.Lock()
	if a.role == role {
		a.mu.Unlock()
		return
	}
	srv, wrk := a.server, a.worker
	a.server, a.worker, a.role = nil, nil, role
	a.mu.Unlock()
	if srv != nil {
		srv.Stop()
	}
	if wrk != nil {
		wrk.Stop()
	}
	if role != "" {
		a.updateSettings(func(s *Settings) { s.Role = role })
		awakeOnce.Do(keepAwake)
	}
	switch role {
	case "server":
		s := newServer(a)
		a.mu.Lock()
		a.server = s
		a.mu.Unlock()
		log.Printf("this computer is the server")
		s.Start()
	case "worker":
		w := newWorker(a, false)
		a.mu.Lock()
		a.worker = w
		a.mu.Unlock()
		log.Printf("this computer is a worker")
		w.Start()
	}
}

func (a *App) Server() *Server {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.server
}

func (a *App) Worker() *Worker {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.worker
}

func (a *App) shutdown() {
	a.mu.Lock()
	if a.quitting {
		a.mu.Unlock()
		return
	}
	a.quitting = true
	srv, wrk := a.server, a.worker
	a.mu.Unlock()
	log.Printf("stopping")
	if srv != nil {
		srv.Stop()
	}
	if wrk != nil {
		wrk.Stop()
	}
	// Downloaded job files and frames in transit are only useful while running.
	cleanDir(a.paths.Cache)
	cleanDir(a.paths.Tmp)
}

// removeDownloads deletes Blender and Flamenco copies the app downloaded.
func (a *App) removeDownloads() error {
	if a.Role() != "" {
		return errStopFirst
	}
	for _, d := range []string{a.paths.Blender, a.paths.Flamenco, a.paths.Cache, a.paths.Tmp, a.paths.Bin} {
		cleanDir(d)
	}
	return nil
}

var awakeOnce sync.Once

type appError string

func (e appError) Error() string { return string(e) }

const errStopFirst = appError("Go back to the start screen first (the app is using those files).")
