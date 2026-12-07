package main

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

//go:embed web
var webFS embed.FS

type StateView struct {
	App      string           `json:"app"`
	Version  string           `json:"version"`
	Host     string           `json:"host"`
	OS       string           `json:"os"`
	Role     string           `json:"role"`
	Settings Settings         `json:"settings"`
	Server   *ServerView      `json:"server,omitempty"`
	Worker   *WorkerViewLocal `json:"worker,omitempty"`
	Local    *WorkerViewLocal `json:"local_worker,omitempty"`
	Log      []string         `json:"log"`
	DataDir  string           `json:"data_dir"`
	Update   UpdateInfo       `json:"update"`
	Build    string           `json:"build"`
	Service  bool             `json:"service"`
}

func (a *App) state() StateView {
	v := StateView{App: appName, Version: Version, Host: hostname(), OS: osLabel(), Role: a.Role(),
		Settings: a.Settings(), Log: appLog.Tail(60), DataDir: a.paths.Root, Service: a.service, Update: currentUpdate(), Build: webBuild}
	if s := a.Server(); s != nil {
		sv := s.View()
		v.Server = &sv
		if lw := s.LocalWorker(); lw != nil {
			l := lw.View()
			v.Local = &l
		}
	}
	if w := a.Worker(); w != nil {
		wv := w.View()
		v.Worker = &wv
	}
	return v
}

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

func fail(w http.ResponseWriter, err error) {
	writeJSON(w, 400, map[string]string{"error": err.Error()})
}

func ok(w http.ResponseWriter) { writeJSON(w, 200, map[string]bool{"ok": true}) }

// webBuild identifies the embedded page, so an open tab notices a new version.
var webBuild = func() string {
	h := sha256.New()
	fs.WalkDir(webFS, "web", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := webFS.ReadFile(p)
			h.Write([]byte(p))
			h.Write(b)
		}
		return nil
	})
	return Version + "-" + hex.EncodeToString(h.Sum(nil))[:12]
}()

func (a *App) serveUI() error {
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFS, "web")
	files := http.FileServer(http.FS(static))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache") // always the page of the running version
		files.ServeHTTP(w, r)
	}))

	mux.HandleFunc("/api/hello", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"app": "renderranch", "version": Version})
	})
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, a.state())
	})
	mux.HandleFunc("/api/role", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Role     string `json:"role"`
			Remember bool   `json:"remember"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, err)
			return
		}
		if in.Role != "" && in.Role != "server" && in.Role != "worker" {
			fail(w, appError("unknown role"))
			return
		}
		a.updateSettings(func(s *Settings) {
			s.RememberRole = in.Remember && in.Role != ""
		})
		go a.startRole(in.Role)
		ok(w)
	})
	mux.HandleFunc("/api/settings", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		if err := readJSON(r, &in); err != nil {
			fail(w, err)
			return
		}
		a.updateSettings(func(s *Settings) {
			for k, v := range in {
				switch k {
				case "worker_enabled":
					s.WorkerEnabled, _ = v.(bool)
					if s.WorkerEnabled {
						s.FarmOff = nil // turned on here: for every farm
					}
				case "low_priority":
					s.LowPriority, _ = v.(bool)
				case "use_gpu":
					s.UseGPU, _ = v.(bool)
				case "server_renders":
					s.ServerRenders, _ = v.(bool)
				case "server_address":
					s.ServerAddress, _ = v.(string)
				case "remember_role":
					s.RememberRole, _ = v.(bool)
				case "auto_update":
					s.AutoUpdate, _ = v.(bool)
				case "update_check":
					if p, _ := v.(string); p == "daily" || p == "weekly" || p == "monthly" || p == "never" {
						s.UpdateCheck = p
					}
				}
			}
		})
		if srv := a.Server(); srv != nil {
			if a.Settings().ServerRenders {
				srv.startLocalWorker()
			}
		}
		ok(w)
	})
	mux.HandleFunc("/api/quit", func(w http.ResponseWriter, r *http.Request) {
		ok(w)
		go func() {
			time.Sleep(300 * time.Millisecond)
			a.shutdown()
			os.Exit(0)
		}()
	})
	mux.HandleFunc("/api/check-updates", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, a.checkUpdates()) // installing stays a separate click (or the hourly loop)
	})
	mux.HandleFunc("/api/install-update", func(w http.ResponseWriter, r *http.Request) {
		if a.busyRendering() {
			fail(w, appError("This computer is rendering: install when the render is done (or it installs by itself then)."))
			return
		}
		if err := a.installUpdate(); err != nil {
			fail(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("/api/open-data", func(w http.ResponseWriter, r *http.Request) {
		openPath(a.paths.Root)
		ok(w)
	})
	mux.HandleFunc("/api/data-usage", func(w http.ResponseWriter, r *http.Request) {
		// The data folder's size, so the page can say what it holds and
		// what "Free disk space" gives back.
		total := dirSize(a.paths.Root)
		var downloads int64
		for _, d := range []string{a.paths.Blender, a.paths.Flamenco, a.paths.Cache, a.paths.Tmp, a.paths.Bin} {
			downloads += dirSize(d)
		}
		writeJSON(w, 200, map[string]any{"path": a.paths.Root, "total": total, "downloads": downloads})
	})
	mux.HandleFunc("/api/cleanup", func(w http.ResponseWriter, r *http.Request) {
		if err := a.removeDownloads(); err != nil {
			fail(w, err)
			return
		}
		ok(w)
	})

	// --- server role
	srv := func(w http.ResponseWriter) *Server {
		s := a.Server()
		if s == nil {
			fail(w, appError("this computer is not the server"))
		}
		return s
	}
	mux.HandleFunc("/api/server/recent", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, recentBlendFiles())
	})
	mux.HandleFunc("/api/server/pick-file", func(w http.ResponseWriter, r *http.Request) {
		p, err := pickFile("Choose the Blender file to render", "Blender files (*.blend)|*.blend")
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, map[string]string{"path": p})
	})
	mux.HandleFunc("/api/server/pick-folder", func(w http.ResponseWriter, r *http.Request) {
		start := r.URL.Query().Get("start")
		p, err := pickFolder("Where should the frames and the video go?", start)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, map[string]string{"path": p})
	})
	mux.HandleFunc("/api/server/prepare", func(w http.ResponseWriter, r *http.Request) {
		s := srv(w)
		if s == nil {
			return
		}
		var in struct {
			Path string `json:"path"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, err)
			return
		}
		j, err := s.Prepare(in.Path)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, map[string]string{"id": j.ID})
	})
	mux.HandleFunc("/api/server/start", func(w http.ResponseWriter, r *http.Request) {
		s := srv(w)
		if s == nil {
			return
		}
		var in struct {
			ID      string     `json:"id"`
			Options JobOptions `json:"options"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, err)
			return
		}
		if err := s.StartJob(in.ID, in.Options); err != nil {
			fail(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("/api/server/action", func(w http.ResponseWriter, r *http.Request) {
		s := srv(w)
		if s == nil {
			return
		}
		var in struct {
			ID     string `json:"id"`
			Action string `json:"action"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, err)
			return
		}
		if err := s.Action(in.ID, in.Action); err != nil {
			fail(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("/api/server/join-decide", func(w http.ResponseWriter, r *http.Request) {
		s := srv(w)
		if s == nil {
			return
		}
		var in struct {
			ID    string `json:"id"`
			Allow bool   `json:"allow"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, err)
			return
		}
		name, err := s.auth.decide(in.ID, in.Allow)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, map[string]string{"name": name})
	})
	mux.HandleFunc("/api/server/worker-settings", func(w http.ResponseWriter, r *http.Request) {
		s := srv(w)
		if s == nil {
			return
		}
		var in struct {
			Name string `json:"name"`
			RemoteSettings
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, err)
			return
		}
		if err := s.SetWorkerSettings(in.Name, in.RemoteSettings); err != nil {
			fail(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("/api/worker/confirm", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ServerID string `json:"server_id"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, err)
			return
		}
		if !confirmPairing(a.paths, in.ServerID) {
			fail(w, errors.New("this farm is no longer in the list"))
			return
		}
		ok(w)
	})
	mux.HandleFunc("/api/server/forget-worker", func(w http.ResponseWriter, r *http.Request) {
		s := srv(w)
		if s == nil {
			return
		}
		var in struct {
			Token string `json:"token_sha256"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, err)
			return
		}
		if name := s.auth.forget(in.Token); name != "" {
			s.dropReport(name) // off the list now, not when its last report expires
		}
		ok(w)
	})
	mux.HandleFunc("/api/worker/join", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Fingerprint string `json:"fingerprint"`
			Cancel      bool   `json:"cancel"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, err)
			return
		}
		wk := a.Worker()
		if wk == nil {
			fail(w, errors.New("choose the Worker role first"))
			return
		}
		if in.Cancel {
			wk.CancelJoin()
			ok(w)
			return
		}
		if err := wk.Join(in.Fingerprint); err != nil {
			fail(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("/api/worker/forget", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ServerID string `json:"server_id"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, err)
			return
		}
		forgetPairing(a.paths, in.ServerID)
		if wk := a.Worker(); wk != nil {
			wk.stopFlamenco()
		}
		ok(w)
	})
	mux.HandleFunc("/api/server/blenders", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, findBlenders(a.paths))
	})
	mux.HandleFunc("/api/server/blender", func(w http.ResponseWriter, r *http.Request) {
		s := srv(w)
		if s == nil {
			return
		}
		var in struct {
			Path string `json:"path"`
		}
		if err := readJSON(r, &in); err != nil {
			fail(w, err)
			return
		}
		if err := s.SetBlender(in.Path); err != nil {
			fail(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("/api/server/frame", func(w http.ResponseWriter, r *http.Request) {
		s := a.Server()
		if s == nil {
			http.NotFound(w, r)
			return
		}
		p := s.LatestFrame(r.URL.Query().Get("id"))
		if p == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		http.ServeFile(w, r, p)
	})
	mux.HandleFunc("/api/server/open", func(w http.ResponseWriter, r *http.Request) {
		// Opens the Flamenco dashboard or the data folder in the default app.
		switch r.URL.Query().Get("what") {
		case "data":
			openPath(a.paths.Root)
		case "log":
			openPath(a.paths.Log)
		}
		ok(w)
	})

	// --- worker switch (also used by Home Assistant's RESTful switch)
	mux.HandleFunc("/api/worker", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			var in struct {
				Enabled *bool `json:"enabled"`
			}
			if err := readJSON(r, &in); err != nil || in.Enabled == nil {
				fail(w, appError(`send {"enabled": true} or {"enabled": false}`))
				return
			}
			en := *in.Enabled
			isServer := a.Role() == "server" // read before updateSettings takes the lock
			a.updateSettings(func(s *Settings) {
				if isServer {
					s.ServerRenders = en
				} else {
					s.WorkerEnabled = en
				}
			})
			if srv := a.Server(); srv != nil && en {
				srv.startLocalWorker()
			}
		}
		st := a.Settings()
		en := st.WorkerEnabled
		var view *WorkerViewLocal
		if a.Role() == "server" {
			en = st.ServerRenders
			if s := a.Server(); s != nil && s.LocalWorker() != nil {
				v := s.LocalWorker().View()
				view = &v
			}
		} else if wk := a.Worker(); wk != nil {
			v := wk.View()
			view = &v
		}
		out := map[string]any{"enabled": en, "role": a.Role()}
		if view != nil {
			out["status"] = view.Level
			out["detail"] = view.State
		}
		writeJSON(w, 200, out)
	})

	ln, err := net.Listen("tcp", a.listen)
	if err != nil {
		return err
	}
	var h http.Handler = mux
	host, _, _ := net.SplitHostPort(a.listen)
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		h = lanOnly(mux)
	}
	return (&http.Server{Handler: guardUI(noCache(h), host), ReadHeaderTimeout: 30 * time.Second}).Serve(ln)
}

// guardUI keeps other web pages away from the control page: they could
// otherwise make the browser send requests to 127.0.0.1 (CSRF) or reach it
// through a DNS name that points to 127.0.0.1 (DNS rebinding).
//   - the Host header must be this computer (or the address given to --listen);
//   - a request that changes something must be a POST with a JSON body, which
//     a page on another site cannot send without the browser asking us first;
//   - if the browser says where the request comes from (Origin), it must be us.
//
// readOnlyAPI lists the only /api/ paths answered to GET; everything else
// must be a JSON POST (a link or an <img> on another site cannot do that).
var readOnlyAPI = map[string]bool{"/api/hello": true, "/api/state": true, "/api/worker": true, "/api/data-usage": true,
	"/api/server/recent": true, "/api/server/frame": true, "/api/server/blenders": true}

func guardUI(h http.Handler, listenHost string) http.Handler {
	okHost := func(hostport string) bool {
		host := hostport
		if hh, _, err := net.SplitHostPort(hostport); err == nil {
			host = hh
		}
		host = strings.Trim(strings.ToLower(host), "[]")
		if host == "localhost" || host == strings.Trim(strings.ToLower(listenHost), "[]") {
			return true
		}
		if hn := strings.ToLower(hostname()); host == hn || host == hn+".local" {
			return true
		}
		ip := net.ParseIP(host)
		if ip == nil {
			return false
		}
		if ip.IsLoopback() {
			return true
		}
		// Listening on all interfaces (Linux services): any of this machine's private addresses.
		return (listenHost == "" || listenHost == "0.0.0.0" || listenHost == "::") && isPrivateIP(ip)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !okHost(r.Host) {
			http.Error(w, "unexpected host", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" && o != "null" {
			if u, err := url.Parse(o); err != nil || !okHost(u.Host) {
				http.Error(w, "cross-site request refused", http.StatusForbidden)
				return
			}
		}
		readOnly := (r.Method == http.MethodGet || r.Method == http.MethodHead) && readOnlyAPI[r.URL.Path]
		if strings.HasPrefix(r.URL.Path, "/api/") && !readOnly {
			if r.Method != http.MethodPost || !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
				http.Error(w, "send a POST with Content-Type: application/json", http.StatusUnsupportedMediaType)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

func noCache(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		h.ServeHTTP(w, r)
	})
}

// Used by the page to show a sensible default folder.
func homeDir() string {
	h, _ := os.UserHomeDir()
	if runtime.GOOS == "windows" {
		return filepath.Join(h, "Videos")
	}
	return h
}

// dirSize adds up the files under a folder.
func dirSize(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}
