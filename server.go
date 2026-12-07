package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// BlendInfo is what prepare.py reports about a .blend file.
type BlendInfo struct {
	Warnings             []string     `json:"warnings"`
	Errors               []string     `json:"errors"`
	Scene                string       `json:"scene"`
	Scenes               []string     `json:"scenes"`
	BlenderVersion       string       `json:"blender_version"`
	FileVersion          string       `json:"file_version"`
	FrameStart           int          `json:"frame_start"`
	FrameEnd             int          `json:"frame_end"`
	FrameStep            int          `json:"frame_step"`
	FPS                  float64      `json:"fps"`
	FPSNum               int          `json:"fps_num"`
	FPSBase              float64      `json:"fps_base"`
	ResolutionX          int          `json:"resolution_x"`
	ResolutionY          int          `json:"resolution_y"`
	ResolutionPercentage int          `json:"resolution_percentage"`
	Engine               string       `json:"engine"`
	Camera               string       `json:"camera"`
	FileFormat           string       `json:"file_format"`
	FileExt              string       `json:"file_ext"` // Blender's extension for this output (".exr", ".mkv"...)
	CyclesDevice         string       `json:"cycles_device"`
	Denoise              *DenoiseInfo `json:"denoise"`
	OSL                  bool         `json:"osl"` // Open Shading Language: GPU only on OptiX
	// Add-ons on in the server's Blender (all of them turned on for the
	// render everywhere), those packed for the other computers, and those
	// too big to send (only computers that can turn them on render).
	Addons        []string `json:"addons"`
	AddonsShipped []string `json:"addons_shipped"`
	AddonsTooBig  []string `json:"addons_too_big"`
	AddonsHere    []string `json:"addons_here"` // work only on the server's computer (too big, or not working when sent)
	ReadPaths     []string `json:"read_paths"`  // outside files the file reads (trusted computers must reach them)
	IsMovie       bool     `json:"is_movie"`
	Samples       *int     `json:"samples"`
	HasSound      bool     `json:"has_sound"`
	PackedSize    int64    `json:"packed_size"`
	// NeedsTrust: the file runs Python or reads files outside itself, so
	// only computers that trust this farm's files render it (the others
	// would render it differently). TrustReasons says why, for the page.
	NeedsTrust   bool     `json:"needs_trust"`
	TrustReasons []string `json:"trust_reasons"`
	TrustChecked bool     `json:"trust_checked"` // false: prepared before 1.3.1, treated as needing trust
}

// JobOptions are the choices made on the "New render" card.
type JobOptions struct {
	FrameStart           int    `json:"frame_start"`
	FrameEnd             int    `json:"frame_end"`
	FrameStep            int    `json:"frame_step"`
	ResolutionPercentage int    `json:"resolution_percentage"`
	Samples              int    `json:"samples"` // 0 = as in the file
	UseGPU               bool   `json:"use_gpu"`
	MakeVideo            bool   `json:"make_video"`
	OutputDir            string `json:"output_dir"`
	ChunkSize            int    `json:"chunk_size"` // 0 = automatic
	// Addons: the add-ons turned on for this render on every computer
	// (those on in the server's Blender, unless unticked on the card).
	Addons []string `json:"addons"`
	// DenoiseMode, when computers would denoise differently: "match" (only
	// those that denoise like the server's computer render), "cpu" (every
	// computer uses OpenImageDenoise on the CPU) or "any".
	DenoiseMode string `json:"denoise_mode"`
}

// DenoiseInfo: the file's Cycles denoising.
type DenoiseInfo struct {
	On       bool   `json:"on"`
	Denoiser string `json:"denoiser"` // OPTIX, OPENIMAGEDENOISE
	GPU      bool   `json:"gpu"`      // denoise on the GPU when there is one
}

type EncodeState struct {
	State   string `json:"state"` // "", running, done, failed
	Message string `json:"message"`
}

// Job is one render, from picking the file to the finished video.
type Job struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Source     string     `json:"source"`
	Packed     string     `json:"packed"`
	SHA        string     `json:"sha"`
	Size       int64      `json:"size"`
	Info       *BlendInfo `json:"info"`
	Options    JobOptions `json:"options"`
	Frames     []int      `json:"frames"`
	Ext        string     `json:"ext"`
	Digits     int        `json:"digits"`
	FlamencoID string     `json:"flamenco_id"`
	Status     string     `json:"status"` // preparing, ready, rendering, paused, done, failed, canceled
	Error      string     `json:"error"`
	Created    time.Time  `json:"created"`
	Started    time.Time  `json:"started"`
	// RenderStart: when Start was pressed. A frame file older than that in
	// the output folder is from an earlier render, never counted as done.
	RenderStart time.Time   `json:"render_start"`
	AddonsZip   string      `json:"addons_zip,omitempty"` // the add-ons packed for the other computers
	Stuck       string      `json:"stuck,omitempty"`      // every connected computer handed this render back (why, for the page)
	AddonsSHA   string      `json:"addons_sha,omitempty"`
	Finished    time.Time   `json:"finished"`
	Video       string      `json:"video"`
	Tagged      bool        `json:"tagged"` // its Flamenco job is limited to trusted computers
	Encode      EncodeState `json:"encode"`
	BlenderUsed string      `json:"blender_used"`

	received   map[int]time.Time
	lastFrame  string
	flamStatus string
	encodeOnce sync.Once
}

// WorkerReport is the heartbeat each worker app sends to the server.
type WorkerReport struct {
	Name           string            `json:"name"`
	OS             string            `json:"os"`
	AppVersion     string            `json:"app_version"`
	BlenderVersion string            `json:"blender_version"`
	Device         string            `json:"device"`
	Enabled        bool              `json:"enabled"`
	State          string            `json:"state"`
	Progress       *ProgressInfo     `json:"progress"`
	Local          bool              `json:"local"`
	FramesDone     int               `json:"frames_done"`
	Trusted        bool              `json:"trusted"` // renders files that need trust (scripts, network paths)
	LastSeen       time.Time         `json:"last_seen"`
	Level          string            `json:"level"`    // searching, preparing, ready, rendering, paused, error
	Backends       []string          `json:"backends"` // GPU back-ends Cycles finds there (nil: not known yet)
	Denoise        map[string]string `json:"denoise"`  // how it denoises each way a file asks (devices.py)
	LowPriority    bool              `json:"low_priority"`
	UseGPU         bool              `json:"use_gpu"`
	TrustOn        bool              `json:"trust_on"` // its switch "Trust this farm's files" (Trusted: in effect)
	// Manage: "on" when this server may change the settings above, "off"
	// when only that computer's page can, "" from versions before 1.3.3.
	Manage string `json:"manage"`
}

// RemoteSettings are a worker's settings changed from the server's page,
// sent with the answer to its reports until it reports them.
type RemoteSettings struct {
	Enabled     *bool     `json:"enabled,omitempty"`
	LowPriority *bool     `json:"low_priority,omitempty"`
	UseGPU      *bool     `json:"use_gpu,omitempty"`
	at          time.Time // when asked: dropped after 5 minutes (never applied days later)
}

// done: the report shows every setting asked for.
func (m *RemoteSettings) done(r *WorkerReport) bool {
	return (m.Enabled == nil || *m.Enabled == r.Enabled) && (m.LowPriority == nil || *m.LowPriority == r.LowPriority) &&
		(m.UseGPU == nil || *m.UseGPU == r.UseGPU)
}

type Server struct {
	app      *App
	p        *Paths
	ctx      context.Context
	cancel   context.CancelFunc
	stopCh   chan struct{}
	scripts  string
	jobsDir  string
	serverID string

	mu          sync.Mutex
	state       string // starting, ready, error
	message     string
	prog        Progress
	blender     BlenderInstall
	flamDir     string
	api         *flamencoAPI
	mgrCmd      *exec.Cmd
	mgrDone     chan struct{}
	cert        tls.Certificate
	fingerprint string
	auth        *farmAuth
	mgrURL      string
	mgrKey      string
	jobs        map[string]*Job
	reports     map[string]*WorkerReport
	httpSrv     *http.Server
	local       *Worker
	listenErr   string
	trustID     string                     // Flamenco tag of the computers that trust this farm's files
	tagged      map[string]bool            // Flamenco worker ID -> in that tag, as last set
	remote      map[string]*RemoteSettings // by lower-case worker name: settings changed on this page, not applied yet
	devices     DeviceProbe                // what this computer renders and denoises on (devices.py)
	probeMu     sync.Mutex
	flamOwner   map[string]string // Flamenco worker ID -> name of the joined computer that signed in with it
}

func newServer(app *App) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{app: app, p: app.paths, ctx: ctx, cancel: cancel, stopCh: make(chan struct{}),
		jobs: map[string]*Job{}, reports: map[string]*WorkerReport{}, state: "starting",
		jobsDir: filepath.Join(app.paths.Server, "jobs")}
	os.MkdirAll(s.jobsDir, 0o755)
	s.serverID = s.loadServerID()
	cert, fp, err := loadOrCreateFarmCert(app.paths.Server)
	if err != nil {
		log.Printf("cannot create the farm certificate: %v", err)
	}
	s.cert, s.fingerprint = cert, fp
	s.auth = newFarmAuth(app.paths.Server, fp)
	// Every computer is approved on this page (Allow): joining a farm makes
	// the two trust each other, so it is never automatic.
	s.auth.autoAccept = func() bool { return false }
	return s
}

func (s *Server) loadServerID() string {
	f := filepath.Join(s.p.Server, "server-id")
	if b, err := os.ReadFile(f); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		return strings.TrimSpace(string(b))
	}
	id := randomID(8)
	os.WriteFile(f, []byte(id), 0o644)
	return id
}

func randomID(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) setState(state, msg string) {
	s.mu.Lock()
	s.state, s.message = state, msg
	s.mu.Unlock()
	if msg != "" {
		log.Printf("server: %s", msg)
	}
}

func (s *Server) Start() {
	go func() {
		if err := s.start(); err != nil {
			s.setState("error", err.Error())
			s.prog.Finish(err)
		}
	}()
}

func (s *Server) start() error {
	var err error
	s.scripts, err = writeScripts(s.p)
	if err != nil {
		return err
	}
	if err := installTaskRunner(s.p); err != nil {
		return fmt.Errorf("cannot install the task runner: %w", err)
	}

	if s.ctx.Err() != nil {
		return nil
	}
	// The farm port first, so a second server on the network is caught early.
	if err := s.listenFarm(); err != nil {
		return err
	}

	s.setState("starting", "Getting Flamenco ready…")
	s.flamDir, err = ensureFlamenco(s.p, &s.prog)
	if err != nil {
		return fmt.Errorf("could not get Flamenco: %w", err)
	}
	s.prog.Finish(nil)
	if s.ctx.Err() != nil { // stopped while downloading
		return nil
	}

	s.setState("starting", "Looking for Blender…")
	if err := s.chooseBlender(); err != nil {
		return err
	}
	s.prog.Finish(nil)
	if s.ctx.Err() != nil {
		return nil
	}

	s.setState("starting", "Starting Flamenco Manager…")
	if err := s.startManager(); err != nil {
		return err
	}
	if s.ctx.Err() != nil {
		s.killManager()
		return nil
	}
	s.loadJobs()
	go s.watchManager()
	go s.refreshLoop()

	s.setState("ready", "")
	log.Printf("server ready: Blender %s, Flamenco %s, farm port %d", s.blender.Version, flamencoVersion, farmPort)
	go s.probeDevices(s.blender.Path) // the reference for denoising (measured once per Blender)
	if s.app.Settings().ServerRenders {
		s.startLocalWorker()
	}
	return nil
}

func (s *Server) chooseBlender() error {
	if bp := s.app.settings.BlenderPath; bp != "" && fileExists(bp) {
		if v, err := blenderVersion(bp); err == nil {
			s.blender = BlenderInstall{Path: bp, Version: v}
			return nil
		}
	}
	if all := findBlenders(s.p); len(all) > 0 {
		s.blender = all[0]
		return nil
	}
	s.setState("starting", "Blender is not installed here: downloading the latest version…")
	v, err := latestBlenderVersion()
	if err != nil {
		return fmt.Errorf("no Blender found and none could be downloaded: %w", err)
	}
	path, err := downloadBlender(s.p, v, &s.prog)
	if err != nil {
		return fmt.Errorf("could not download Blender %s: %w", v, err)
	}
	s.blender = BlenderInstall{Path: path, Version: v, Portable: true}
	return nil
}

// addonsOnlyHere turns the add-ons on as another computer would (factory
// settings, only what was sent) and returns those that do not work there.
func (s *Server) addonsOnlyHere(blender, dir, zipPath string, enabled []string) []string {
	trial := filepath.Join(dir, "addons-trial")
	os.RemoveAll(trial)
	defer os.RemoveAll(trial)
	if zipPath != "" {
		if err := unzipSafe(zipPath, trial); err != nil {
			return nil
		}
	}
	os.MkdirAll(filepath.Join(trial, "scripts"), 0o755)
	os.MkdirAll(filepath.Join(trial, "extensions"), 0o755)
	opts, _ := json.Marshal(map[string]any{"addons": enabled, "soft": true})
	cmd := exec.Command(blender, "-b", "--factory-startup", "--python", filepath.Join(s.scripts, "addons_enable.py"))
	cmd.Env = append(os.Environ(), "RR_RENDER_OPTS="+string(opts),
		"BLENDER_USER_SCRIPTS="+filepath.Join(trial, "scripts"), "BLENDER_USER_EXTENSIONS="+filepath.Join(trial, "extensions"))
	hideWindow(cmd)
	dieWithParent(cmd)
	out, _ := cmd.CombinedOutput()
	var res []string
	for _, l := range strings.Split(string(out), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "RR_ADDON_FAILED "); ok {
			name, _, _ := strings.Cut(v, ":")
			if name = strings.TrimSpace(name); name != "" && !contains(res, name) {
				res = append(res, name)
			}
		}
	}
	return res
}

// refDenoise is how the server's computer denoises this render (the
// reference in "match"), "?" when it could not be measured.
func refDenoise(dev DeviceProbe, job *Job, serverGPU bool) string {
	c := denoiseClass(dev, job.Info.Denoise, job.Options.UseGPU && serverGPU, job.Info.OSL)
	if c == "" && job.Options.DenoiseMode == "match" {
		return "?"
	}
	return c
}

// probeDevices measures what this computer's Blender renders and denoises
// on, once per Blender: the reference for denoising (as Blender here does).
func (s *Server) probeDevices(blender string) DeviceProbe {
	s.probeMu.Lock() // one measurement at a time
	defer s.probeMu.Unlock()
	s.mu.Lock()
	p, ok := s.devices, s.devices.Blender == blenderStamp(blender) && s.devices.Denoise != nil
	s.mu.Unlock()
	if ok {
		return p
	}
	p = probeDevices(blender, s.scripts, filepath.Join(s.p.Server, "devices.json"))
	s.mu.Lock()
	s.devices = p
	s.mu.Unlock()
	return p
}

// renderBlenderLocked is the Blender version workers use: the one a render
// in progress (or paused) started with, so a render never mixes versions;
// otherwise the server's.
func (s *Server) renderBlenderLocked() string {
	var first *Job // the oldest, so the answer never flips between two renders
	for _, j := range s.jobs {
		if (j.Status == "rendering" || j.Status == "paused") && j.BlenderUsed != "" && (first == nil || j.Started.Before(first.Started)) {
			first = j
		}
	}
	if first != nil {
		return first.BlenderUsed
	}
	return s.blender.Version
}

// SetBlender switches the farm to another Blender (only between renders).
func (s *Server) SetBlender(path string) error {
	v, err := blenderVersion(path)
	if err != nil {
		return err
	}
	s.mu.Lock()
	for _, j := range s.jobs {
		if (j.Status == "rendering" || j.Status == "paused" || j.Status == "encoding") && j.BlenderUsed != "" && j.BlenderUsed != v {
			s.mu.Unlock()
			return errors.New("a render in progress uses Blender " + j.BlenderUsed + ": change Blender once it is done (or canceled), so one render never mixes versions")
		}
	}
	s.blender = BlenderInstall{Path: path, Version: v}
	s.mu.Unlock()
	s.app.updateSettings(func(st *Settings) { st.BlenderPath = path })
	return nil
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func (s *Server) startManager() error {
	port, err := freePort()
	if err != nil {
		return err
	}
	listen := fmt.Sprintf("127.0.0.1:%d", port)
	mgrExe, err := ensureManager(s.p, s.flamDir, &s.prog)
	if err != nil {
		return fmt.Errorf("could not get Flamenco Manager: %w", err)
	}
	s.prog.Finish(nil)
	work, err := writeManagerConfig(s.p, mgrExe, listen)
	if err != nil {
		return err
	}
	// Append, so the log of a crash survives the automatic restart.
	logf, _ := os.OpenFile(filepath.Join(work, "manager.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if fi, err := logf.Stat(); err == nil && fi.Size() > 5<<20 {
		logf.Truncate(0)
	}
	key := randomID(24)
	cmd := exec.Command(mgrExe)
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "RR_MANAGER_KEY="+key)
	cmd.Stdout, cmd.Stderr = logf, logf
	hideWindow(cmd)
	dieWithParent(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("cannot start Flamenco Manager: %w", err)
	}
	done := make(chan struct{})
	s.mu.Lock()
	if s.ctx.Err() != nil { // stopped meanwhile
		s.mu.Unlock()
		cmd.Process.Kill()
		return errors.New("stopped")
	}
	s.mgrCmd = cmd
	s.mgrDone = done
	s.mgrURL = "http://" + listen
	s.mgrKey = key
	s.api = newFlamencoAPI(s.mgrURL, key)
	s.mu.Unlock()
	go func() { cmd.Wait(); logf.Close(); close(done) }()

	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if v, err := s.api.version(); err == nil {
			// Fail closed: a Manager that answers without the key is not ours.
			probe := http.Client{Timeout: 5 * time.Second}
			if resp, err := probe.Get(s.mgrURL + "/api/v3/version"); err == nil {
				resp.Body.Close()
				if resp.StatusCode != http.StatusForbidden {
					cmd.Process.Kill()
					return errors.New("this Flamenco Manager does not check RenderRanch's key; refusing to run it")
				}
			}
			log.Printf("Flamenco Manager %s is up on %s (key-protected)", v, listen)
			return nil
		}
		select {
		case <-done:
			return fmt.Errorf("Flamenco Manager stopped at startup; see %s", filepath.Join(work, "manager.log"))
		case <-time.After(500 * time.Millisecond):
		}
	}
	// Stop it, so the next try starts a fresh one (instead of waiting on
	// this one forever).
	cmd.Process.Kill()
	return fmt.Errorf("Flamenco Manager did not start; see %s", filepath.Join(work, "manager.log"))
}

// watchManager restarts Flamenco Manager if it ever stops on its own.
func (s *Server) watchManager() {
	for {
		select {
		case <-s.stopCh:
			return
		case <-time.After(3 * time.Second):
		}
		s.mu.Lock()
		cmd, done := s.mgrCmd, s.mgrDone
		s.mu.Unlock()
		exited := false
		if done != nil {
			select {
			case <-done:
				exited = true
			default:
			}
		}
		if cmd != nil && exited && s.ctx.Err() == nil {
			log.Printf("Flamenco Manager stopped; restarting it")
			if err := s.startManager(); err != nil {
				s.setState("error", err.Error())
			} else {
				s.setState("ready", "")
			}
		}
	}
}

func (s *Server) listenFarm() error {
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", farmPort))
	if err != nil {
		if pingFarm(fmt.Sprintf("127.0.0.1:%d", farmPort)) {
			return fmt.Errorf("another RenderRanch server is already running on this computer")
		}
		return fmt.Errorf("port %d is used by another program: %w", farmPort, err)
	}
	if s.fingerprint == "" {
		ln.Close()
		return errors.New("no farm certificate")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/rr/", s.handleFarm)
	mux.HandleFunc("/", s.proxyToManager)
	guard := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !farmHostOK(r.Host) {
			http.Error(w, "unexpected host", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
	s.httpSrv = &http.Server{Handler: lanOnly(guard), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{s.cert}, MinVersion: tls.VersionTLS13}}
	go s.httpSrv.ServeTLS(ln, "", "")
	if err := serveDiscovery(s.stopCh, s.hello); err != nil {
		log.Printf("discovery disabled (UDP %d busy?): %v; workers can still connect by address", farmPort, err)
	}
	return nil
}

// busyLocked: a render is running or being prepared (s.mu held).
func (s *Server) busyLocked() bool {
	for _, j := range s.jobs {
		if j.Status == "rendering" || j.Status == "encoding" || j.Status == "preparing" {
			return true
		}
	}
	return false
}

func isLoopbackRequest(r *http.Request) bool {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) killManager() {
	s.mu.Lock()
	cmd := s.mgrCmd
	s.mgrCmd = nil
	s.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		cmd.Process.Kill()
	}
}

func pingFarm(addr string) bool {
	// Only "is something of ours there?": no secrets are exchanged.
	c := http.Client{Timeout: time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := c.Get("https://" + addr + "/rr/api/hello")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == 200
}

func lanOnly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if ip := net.ParseIP(host); ip == nil || !isPrivateIP(ip) {
			http.Error(w, "local network only", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func (s *Server) proxyToManager(w http.ResponseWriter, r *http.Request) {
	// Paired workers only, and only the part of the Flamenco API that
	// Flamenco Worker uses. Jobs and configuration are changed by this app
	// alone, through the Manager's key.
	if r.URL.Path != "/api/v3/version" && !strings.HasPrefix(r.URL.Path, "/api/v3/worker/") {
		http.Error(w, "not available", http.StatusForbidden)
		return
	}
	if s.auth.check(r) == nil {
		http.Error(w, "this computer has not joined the farm", http.StatusUnauthorized)
		return
	}
	pw := s.auth.check(r)
	r.Header.Del("X-RR-Token") // the Manager does not need it
	s.mu.Lock()
	base, key := s.mgrURL, s.mgrKey
	s.mu.Unlock()
	if base == "" {
		http.Error(w, "Flamenco Manager is starting, try again in a moment", http.StatusServiceUnavailable)
		return
	}
	u, _ := url.Parse(base)
	p := httputil.NewSingleHostReverseProxy(u)
	inner := p.Director
	p.Director = func(req *http.Request) {
		inner(req)
		req.Header.Set("X-RR-Manager-Key", key)
	}
	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		http.Error(w, "Flamenco Manager is not answering: "+err.Error(), http.StatusBadGateway)
	}
	// Flamenco Worker signs in with its worker ID and secret (basic auth):
	// when the Manager accepts them, that Flamenco worker belongs to the
	// joined computer whose farm token came with the request.
	// Only on the Manager's worker endpoints that check those credentials
	// (registering and the version answer to anyone).
	authed := strings.HasPrefix(r.URL.Path, "/api/v3/worker/") && r.URL.Path != "/api/v3/worker/register-worker"
	if id, _, ok := r.BasicAuth(); ok && pw != nil && authed {
		name := pw.Name
		p.ModifyResponse = func(resp *http.Response) error {
			if resp.StatusCode < 300 {
				s.mu.Lock()
				if s.flamOwner == nil {
					s.flamOwner = map[string]string{}
				}
				s.flamOwner[id] = name
				s.mu.Unlock()
			}
			return nil
		}
	}
	p.ServeHTTP(w, r)
}

func (s *Server) hello() Hello {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Hello{App: "renderranch", Proto: protoVersion, Version: Version, Name: hostname(), ServerID: s.serverID,
		Port: farmPort, BlenderVersion: s.renderBlenderLocked(), Ready: s.state == "ready", Addresses: lanAddresses(), Flamenco: flamencoVersion,
		Busy: s.busyLocked(), Fingerprint: s.fingerprint}
}

func (s *Server) dropReport(name string) {
	s.mu.Lock()
	delete(s.reports, strings.ToLower(name))
	s.mu.Unlock()
}

// handleJoin: a computer asking to join (see security.go). Open to the
// network, but nothing is granted without the Allow click on the page.
func (s *Server) handleJoin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		OS     string `json:"os"`
		Commit string `json:"commit"`
		Nonce  string `json:"nonce"`
		Proof  string `json:"proof"` // sent by 1.2.x workers (farm codes)
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
		http.Error(w, "bad request", 400)
		return
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	refuse := func(err error) {
		code := http.StatusForbidden
		if err == errNoRequest {
			code = http.StatusNotFound
		}
		http.Error(w, err.Error(), code)
	}
	switch r.URL.Path {
	case "/rr/api/join":
		id, ns, err := s.auth.ask(in.Name, in.OS, host, in.Commit)
		if err != nil {
			log.Printf("join request refused from %s: %v", host, err)
			refuse(err)
			return
		}
		writeJSON(w, 200, map[string]string{"id": id, "server_nonce": ns})
	case "/rr/api/join/reveal":
		if err := s.auth.reveal(in.ID, in.Nonce); err != nil {
			refuse(err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	case "/rr/api/join/wait":
		state, token, err := s.auth.wait(in.ID, in.Nonce)
		if err != nil {
			refuse(err)
			return
		}
		writeJSON(w, 200, map[string]string{"state": state, "token": token})
	case "/rr/api/join/cancel":
		s.auth.cancel(in.ID, in.Nonce)
		writeJSON(w, 200, map[string]bool{"ok": true})
	default:
		http.Error(w, "not found", 404)
	}
}

// ---------------------------------------------------------------- farm API

var frameRe = regexp.MustCompile(`^/rr/api/jobs/([0-9a-f]+)/frames/(-?\d+)$`)

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (s *Server) handleFarm(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	// Open to anyone on the network: who we are, and asking to join.
	switch {
	case path == "/rr/api/hello":
		writeJSON(w, 200, s.hello())
		return
	case strings.HasPrefix(path, "/rr/api/join") && r.Method == "POST":
		s.handleJoin(w, r)
		return
	}
	// Everything else: paired workers only.
	pw := s.auth.check(r)
	if pw == nil {
		http.Error(w, "this computer has not joined the farm", http.StatusUnauthorized)
		return
	}
	r.Header.Set("X-Worker", pw.Name) // counted under the paired name, not a claimed one
	switch {
	case path == "/rr/api/workers/report" && r.Method == "POST":
		var rep WorkerReport
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&rep); err != nil {
			http.Error(w, "bad report", 400)
			return
		}
		rep.Name = pw.Name
		rep.Local = pw.Local
		rep.LastSeen = time.Now()
		s.mu.Lock()
		if old := s.reports[strings.ToLower(rep.Name)]; old != nil {
			rep.FramesDone = old.FramesDone // counted here, from the uploads
		}
		s.reports[strings.ToLower(rep.Name)] = &rep
		var manage *RemoteSettings
		if m := s.remote[strings.ToLower(rep.Name)]; m != nil {
			if rep.Manage != "on" || m.done(&rep) || time.Since(m.at) > 5*time.Minute {
				delete(s.remote, strings.ToLower(rep.Name))
			} else {
				manage = m
			}
		}
		s.mu.Unlock()
		writeJSON(w, 200, reportReply{Hello: s.hello(), Manage: manage})
		return
	}
	if m := frameRe.FindStringSubmatch(path); m != nil && r.Method == "PUT" {
		n, _ := strconv.Atoi(m[2])
		s.receiveFrame(w, r, m[1], n)
		return
	}
	parts := strings.Split(strings.TrimPrefix(path, "/rr/api/jobs/"), "/")
	if !strings.HasPrefix(path, "/rr/api/jobs/") || len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	job := s.job(parts[0])
	if job == nil {
		http.Error(w, "unknown job (it was removed from the server)", 404)
		return
	}
	switch parts[1] {
	case "spec":
		s.mu.Lock()
		measured := s.devices.Denoise != nil && s.devices.Blender == blenderStamp(s.blender.Path)
		bl := s.blender.Path
		s.mu.Unlock()
		if !measured {
			go s.probeDevices(bl)
			http.Error(w, "the server is measuring how its computer denoises (once per Blender): try again in a moment", http.StatusServiceUnavailable)
			return
		}
		spec, ok := s.taskSpec(job)
		if !ok {
			http.Error(w, "this job is not ready to render", 409)
			return
		}
		writeJSON(w, 200, spec)
	case "blend":
		s.mu.Lock()
		packed, sha := job.Packed, job.SHA
		s.mu.Unlock()
		if packed == "" || !fileExists(packed) {
			http.Error(w, "this job has no packed file", 404)
			return
		}
		w.Header().Set("X-Sha256", sha)
		http.ServeFile(w, r, packed)
	case "addons":
		s.mu.Lock()
		zip, sha := job.AddonsZip, job.AddonsSHA
		s.mu.Unlock()
		if zip == "" || !fileExists(zip) {
			http.Error(w, "this job has no add-ons to send", 404)
			return
		}
		w.Header().Set("X-Sha256", sha)
		http.ServeFile(w, r, zip)
	case "finish":
		writeJSON(w, 200, s.finish(job, r.Method == "POST"))
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) taskSpec(job *Job) (TaskSpec, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if job.Info == nil || job.Packed == "" || len(job.Frames) == 0 {
		return TaskSpec{}, false
	}
	return TaskSpec{JobID: job.ID, Name: job.Name, SHA: job.SHA, Size: job.Size, BlenderVersion: job.BlenderUsed,
		Ext: job.Ext, Digits: job.Digits, Options: RenderOptions{
			ResolutionPercentage: job.Options.ResolutionPercentage, Samples: job.Options.Samples, UseGPU: job.Options.UseGPU,
			ForcePNG: job.Info.IsMovie || (job.Ext == "png" && job.Info.FileFormat != "PNG"), NeedsTrust: job.Info.NeedsTrust, VideoPNG: videoTwins(job), ReadPaths: job.Info.ReadPaths,
			Addons: append([]string{}, job.Options.Addons...), AddonsSHA: job.AddonsSHA,
			Denoise: job.Info.Denoise, OSL: job.Info.OSL, DenoiseMode: job.Options.DenoiseMode,
			DenoiseClass: refDenoise(s.devices, job, s.app.Settings().UseGPU)}}, true
}

func (s *Server) job(id string) *Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.jobs[id]
}

func frameName(j *Job, n int) string {
	return fmt.Sprintf("frame_%0*d.%s", j.Digits, n, j.Ext)
}

// videoTwins: the frames are not PNG and a video is wanted, so workers also
// send a PNG copy of each frame, kept in the job's folder for the video.
func videoTwins(j *Job) bool { return j.Options.MakeVideo && j.Ext != "png" }

func (s *Server) twinPath(j *Job, n int) string {
	return filepath.Join(s.jobsDir, j.ID, "video", fmt.Sprintf("frame_%0*d.png", j.Digits, n))
}

// assignedTo: the computer named who runs a Flamenco task of this render
// that covers frame n (computers are told apart by their farm token, see
// flamOwner, never by the name they give themselves).
func (s *Server) assignedTo(job *Job, who string, n int) bool {
	s.mu.Lock()
	api, fid := s.api, job.FlamencoID
	s.mu.Unlock()
	if api == nil || fid == "" || who == "" {
		return false
	}
	fws, err := api.workers()
	if err != nil {
		return false
	}
	for _, fw := range fws {
		s.mu.Lock()
		owner := s.flamOwner[fw.ID]
		s.mu.Unlock()
		if !strings.EqualFold(owner, who) {
			continue
		}
		// The list has no tasks: ask for this worker's.
		d, err := api.workerDetail(fw.ID)
		if err != nil || d.Task == nil || d.Task.JobID != fid || !strings.HasPrefix(d.Task.Name, "render-") {
			continue
		}
		frames, err := parseFrames(strings.TrimPrefix(d.Task.Name, "render-"))
		if err != nil {
			continue
		}
		for _, f := range frames {
			if f == n {
				return true
			}
		}
	}
	return false
}

func (s *Server) receiveFrame(w http.ResponseWriter, r *http.Request, id string, n int) {
	job := s.job(id)
	if job == nil {
		http.Error(w, "unknown job", 404)
		return
	}
	s.mu.Lock()
	wanted := false
	for _, f := range job.Frames {
		if f == n {
			wanted = true
			break
		}
	}
	s.mu.Unlock()
	if !wanted {
		http.Error(w, "this frame is not part of the job", 400)
		return
	}
	s.mu.Lock()
	accepting := job.Status == "rendering" || job.Status == "paused"
	s.mu.Unlock()
	if !accepting {
		http.Error(w, "this job is not rendering", 409)
		return
	}
	// Only the computer Flamenco gave this frame to may send it: another
	// one in the farm can never replace a frame (by mistake or not).
	if !s.assignedTo(job, r.Header.Get("X-Worker"), n) {
		http.Error(w, "this frame is not this computer's to render (it may have been given to another one)", http.StatusForbidden)
		return
	}
	want := r.Header.Get("X-Sha256")
	if len(want) != 64 {
		http.Error(w, "X-Sha256 header required", 400)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2<<30) // 2 GB: far above any real frame
	twin := r.URL.Query().Get("video") == "1"
	if twin && !videoTwins(job) {
		http.Error(w, "this job takes no video copies", 400)
		return
	}
	dir := job.Options.OutputDir
	final := filepath.Join(dir, frameName(job, n))
	if twin {
		final = s.twinPath(job, n)
		dir = filepath.Dir(final)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	tmp, err := os.CreateTemp(dir, ".incoming-*")
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(tmp, h), r.Body)
	tmp.Close()
	if err != nil {
		os.Remove(tmp.Name())
		http.Error(w, "upload interrupted: "+err.Error(), 400)
		return
	}
	if !strings.EqualFold(want, hex.EncodeToString(h.Sum(nil))) {
		os.Remove(tmp.Name())
		http.Error(w, "frame corrupted in transit", 400)
		return
	}
	ext := job.Ext
	if twin {
		ext = "png" // rewritten by Go: what the video and the preview read
	}
	if err := checkFrame(tmp.Name(), ext); err != nil {
		os.Remove(tmp.Name())
		log.Printf("frame %d of %s refused: %v", n, job.Name, err)
		http.Error(w, err.Error(), 400)
		return
	}
	os.Remove(final)
	if err := os.Rename(tmp.Name(), final); err == nil {
		// The server's clock, not a network drive's: the stale check
		// (frames of an earlier render) compares with it.
		now := time.Now()
		os.Chtimes(final, now, now)
	} else {
		os.Remove(tmp.Name())
		http.Error(w, err.Error(), 500)
		return
	}
	if twin {
		s.mu.Lock()
		job.lastFrame = final // the preview shows the PNG copy
		s.mu.Unlock()
		w.WriteHeader(204)
		return
	}
	who := r.Header.Get("X-Worker")
	s.mu.Lock()
	job.received[n] = time.Now()
	if !videoTwins(job) {
		job.lastFrame = final
	}
	if rep := s.reports[strings.ToLower(who)]; rep != nil {
		rep.FramesDone++
	}
	s.mu.Unlock()
	w.WriteHeader(204)
}

// missingFramesLocked is missingFrames for callers holding s.mu.
func (s *Server) missingFramesLocked(j *Job) []int { return s.missingFrames(j) }

// stale: a file written before this render started (an earlier render of
// the same file into the same folder).
func (j *Job) stale(fi os.FileInfo) bool {
	return !j.RenderStart.IsZero() && fi.ModTime().Before(j.RenderStart.Add(-2*time.Second))
}

// missingFrames lists frames that are not on disk yet.
func (s *Server) missingFrames(j *Job) []int {
	var miss []int
	for _, f := range j.Frames {
		fi, err := os.Stat(filepath.Join(j.Options.OutputDir, frameName(j, f)))
		if err != nil || fi.Size() == 0 || j.stale(fi) {
			miss = append(miss, f)
			continue
		}
		if videoTwins(j) {
			if fi, err := os.Stat(s.twinPath(j, f)); err != nil || fi.Size() == 0 || j.stale(fi) {
				miss = append(miss, f) // its PNG copy for the video
			}
		}
	}
	return miss
}

// finish is called by the last Flamenco task: check every frame, then make the video.
func (s *Server) finish(j *Job, start bool) EncodeState {
	if miss := s.missingFrames(j); len(miss) > 0 {
		return EncodeState{State: "failed", Message: fmt.Sprintf("%d frames are missing (%s)", len(miss), framesToSpec(miss))}
	}
	if !j.Options.MakeVideo {
		return EncodeState{State: "done", Message: "all frames rendered"}
	}
	if start {
		j.encodeOnce.Do(func() { go s.encode(j) })
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if j.Encode.State == "" {
		return EncodeState{State: "running", Message: "starting"}
	}
	return j.Encode
}

func (s *Server) encode(j *Job) {
	set := func(state, msg string) {
		s.mu.Lock()
		j.Encode = EncodeState{State: state, Message: msg}
		s.mu.Unlock()
		s.saveJob(j)
	}
	set("running", "Making the video")
	// The video is made from PNG frames this app rewrote (frames.go): the
	// frames themselves when they are PNG, otherwise their PNG copies.
	frames := make([]string, 0, len(j.Frames))
	for _, f := range j.Frames {
		if videoTwins(j) {
			frames = append(frames, s.twinPath(j, f))
		} else {
			frames = append(frames, filepath.Join(j.Options.OutputDir, frameName(j, f)))
		}
	}
	// A file whose output is a video gets that video, in its own container
	// and with its own settings (encode.py); otherwise the video is an MP4.
	ext := ".mp4"
	if e := cleanExt(j.Info.FileExt); j.Info.IsMovie && e != "" {
		ext = "." + e
	}
	out := filepath.Join(j.Options.OutputDir, blendStem(j.Name)+ext)
	// With a frame step the video is a time-lapse: the scene's sound would not match it.
	audio := j.Info.HasSound && j.Options.FrameStep <= 1
	spec := map[string]any{"frames": frames, "fps_num": j.Info.FPSNum, "fps_base": j.Info.FPSBase,
		"out": out, "scene": j.Info.Scene, "movie": j.Info.IsMovie, "audio": audio, "blend": "",
		"frame_start": j.Options.FrameStart, "frame_end": j.Options.FrameEnd}
	if j.Info.IsMovie || audio {
		spec["blend"] = j.Packed
	}
	specFile := filepath.Join(s.jobsDir, j.ID, "encode.json")
	b, _ := json.Marshal(spec)
	os.WriteFile(specFile, b, 0o644)
	s.mu.Lock()
	bl := s.blender.Path
	s.mu.Unlock()
	cmd := exec.Command(bl, "-b", "--factory-startup", "--python", filepath.Join(s.scripts, "encode.py"), "--", specFile)
	hideWindow(cmd)
	dieWithParent(cmd)
	outb, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(outb), "RR_ENCODE_OK") {
		log.Printf("video for %s failed: %v\n%s", j.Name, err, tail(string(outb), 1500))
		set("failed", "The frames are all there, but the video could not be made: "+lastLine(string(outb)))
		return
	}
	s.mu.Lock()
	j.Video = out
	s.mu.Unlock()
	set("done", "Video ready")
	log.Printf("video ready: %s", out)
}

// blendStem is the file name without ".blend" (any case).
func blendStem(name string) string { return strings.TrimSuffix(name, filepath.Ext(name)) }

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l != "" && !strings.HasPrefix(l, "Blender quit") {
			return l
		}
	}
	return "unknown error"
}

// ---------------------------------------------------------------- jobs

func (s *Server) saveJob(j *Job) {
	s.mu.Lock()
	b, _ := json.MarshalIndent(j, "", "  ")
	s.mu.Unlock()
	dir := filepath.Join(s.jobsDir, j.ID)
	os.MkdirAll(dir, 0o755)
	tmp := filepath.Join(dir, "job.json.tmp")
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, filepath.Join(dir, "job.json"))
	}
}

func (s *Server) loadJobs() {
	entries, _ := os.ReadDir(s.jobsDir)
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(s.jobsDir, e.Name(), "job.json"))
		if err != nil {
			continue
		}
		j := &Job{}
		if json.Unmarshal(b, j) != nil || j.ID == "" {
			continue
		}
		j.received = map[int]time.Time{}
		if j.Info != nil && !j.Info.TrustChecked && bytes.Contains(b, []byte(`"trust_reasons"`)) {
			j.Info.TrustChecked = true // prepared by 1.3.1, which checked already
		}
		if j.Info != nil && !j.Info.TrustChecked {
			// Prepared by an older version, which did not check for scripts
			// or outside files: only computers that trust the farm render it.
			j.Info.NeedsTrust, j.Info.TrustChecked = true, true
			j.Info.TrustReasons = []string{"it was checked by an older version of RenderRanch (pick the file again to check it)"}
		}
		if j.Status == "preparing" {
			j.Status, j.Error = "failed", "The app was closed while checking this file. Pick it again."
		}
		if j.Encode.State == "running" {
			j.Encode = EncodeState{}
		}
		if j.Video != "" && !fileExists(j.Video) {
			j.Video = "" // moved or deleted since
		}
		if j.Status == "encoding" { // the app closed while making the video
			j.Status, j.Error = "failed", "The app was closed while making the video. Press the button below to make it again."
		}
		for _, f := range j.Frames {
			p := filepath.Join(j.Options.OutputDir, frameName(j, f))
			if fi, err := os.Stat(p); err == nil && fi.Size() > 0 && !j.stale(fi) {
				j.received[f] = fi.ModTime()
				j.lastFrame = p
			}
		}
		if j.Status == "done" && len(j.Frames) > 0 && len(j.received) < len(j.Frames) {
			j.Status, j.Error = "failed", fmt.Sprintf("%d frames are no longer in %s (moved or deleted).", len(j.Frames)-len(j.received), j.Options.OutputDir)
		}
		s.jobs[j.ID] = j
	}
}

// Prepare checks and packs a .blend; the job appears at once as "preparing".
func (s *Server) Prepare(path string) (*Job, error) {
	path = strings.Trim(strings.TrimSpace(path), `"`)
	path = filepath.Clean(filepath.FromSlash(path))
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return nil, fmt.Errorf("file not found: %s", path)
	}
	if !strings.EqualFold(filepath.Ext(path), ".blend") {
		return nil, fmt.Errorf("this is not a .blend file: %s", filepath.Base(path))
	}
	s.mu.Lock()
	if s.state != "ready" {
		s.mu.Unlock()
		return nil, errors.New("the server is still starting")
	}
	j := &Job{ID: randomID(16), Name: filepath.Base(path), Source: path, Status: "preparing", Created: time.Now(),
		received: map[int]time.Time{}, BlenderUsed: s.blender.Version}
	s.jobs[j.ID] = j
	bl := s.blender.Path
	s.mu.Unlock()
	s.saveJob(j)
	go s.prepare(j, bl)
	return j, nil
}

func (s *Server) prepare(j *Job, blender string) {
	dir := filepath.Join(s.jobsDir, j.ID)
	os.MkdirAll(dir, 0o755)
	packed := filepath.Join(dir, "packed.blend")
	infoFile := filepath.Join(dir, "info.json")
	fail := func(msg string) {
		s.mu.Lock()
		j.Status, j.Error = "failed", msg
		s.mu.Unlock()
		s.saveJob(j)
		log.Printf("prepare %s: %s", j.Name, msg)
	}
	// The add-ons on in this computer's Blender (its preferences): every
	// computer renders with exactly these.
	addonsJSON, addonsZip := filepath.Join(dir, "addons.json"), filepath.Join(dir, "addons.zip")
	os.Remove(addonsZip)
	acmd := exec.Command(blender, "-b", "--python", filepath.Join(s.scripts, "addons.py"), "--", addonsJSON, addonsZip)
	hideWindow(acmd)
	dieWithParent(acmd)
	if aout, err := acmd.CombinedOutput(); err != nil || !strings.Contains(string(aout), "RR_ADDONS_OK") {
		log.Printf("add-ons output:\n%s", tail(string(aout), 2000))
		fail("could not read the add-ons of this computer's Blender: " + lastLine(string(aout)))
		return
	}
	var addons struct {
		Enabled []string `json:"enabled"`
		Shipped []string `json:"shipped"`
		TooBig  []string `json:"too_big"`
	}
	if b, err := os.ReadFile(addonsJSON); err != nil || json.Unmarshal(b, &addons) != nil {
		fail("could not read the add-ons of this computer's Blender")
		return
	}
	s.probeDevices(blender)
	opts, _ := json.Marshal(map[string]any{"addons": append([]string{}, addons.Enabled...), "soft": true})
	cmd := exec.Command(blender, "-b", "--factory-startup", "-y", "--python", filepath.Join(s.scripts, "addons_enable.py"),
		j.Source, "--python", filepath.Join(s.scripts, "prepare.py"), "--", packed, infoFile)
	cmd.Env = append(os.Environ(), "RR_RENDER_OPTS="+string(opts))
	hideWindow(cmd)
	dieWithParent(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "RR_PREPARE_OK") {
		log.Printf("prepare output:\n%s", tail(string(out), 3000))
		fail("Blender could not open or pack this file: " + lastLine(string(out)))
		return
	}
	var info BlendInfo
	b, err := os.ReadFile(infoFile)
	if err != nil || json.Unmarshal(b, &info) != nil {
		fail("could not read the file's settings")
		return
	}
	sha, err := sha256File(packed)
	if err != nil {
		fail(err.Error())
		return
	}
	fi, _ := os.Stat(packed)
	if err := checkBlendPaths(packed); err != nil && !info.NeedsTrust {
		// What a worker that does not trust the farm would refuse.
		info.NeedsTrust = true
		info.TrustReasons = append(info.TrustReasons, "a path Blender could not make relative points at a network share")
	}
	if compareVersions(info.FileVersion+".0", j.BlenderUsed) > 0 && !strings.HasPrefix(j.BlenderUsed, info.FileVersion) {
		info.Warnings = append(info.Warnings, fmt.Sprintf("This file was saved with Blender %s, newer than the farm's Blender %s. Install Blender %s on this computer for an exact match.", info.FileVersion, j.BlenderUsed, info.FileVersion))
	}
	info.Addons, info.AddonsShipped, info.AddonsTooBig = addons.Enabled, addons.Shipped, addons.TooBig
	azip, asha := "", ""
	if len(addons.Shipped) > 0 && fileExists(addonsZip) {
		if h, err := sha256File(addonsZip); err == nil {
			azip, asha = addonsZip, h
		}
	}
	// Try the add-ons as another computer gets them (Blender's factory
	// settings plus what was sent): those that do not work there are only
	// on this computer.
	info.AddonsHere = s.addonsOnlyHere(blender, dir, azip, addons.Enabled)
	for _, a := range addons.TooBig {
		if !contains(info.AddonsHere, a) {
			info.AddonsHere = append(info.AddonsHere, a)
		}
	}
	if len(info.AddonsHere) > 0 {
		info.Warnings = append(info.Warnings, fmt.Sprintf("The add-on %s works only on this computer (too big to send, or it needs something only this computer has): while it is on for this render, only this computer renders it. Untick it under Add-ons if the file does not need it.", strings.Join(info.AddonsHere, ", ")))
	}
	stem := strings.TrimSuffix(j.Name, filepath.Ext(j.Name))
	parent := filepath.Dir(j.Source)
	s.mu.Lock()
	j.AddonsZip, j.AddonsSHA = azip, asha
	j.Packed, j.SHA, j.Size, j.Info = packed, sha, fi.Size(), &info
	j.Options = JobOptions{FrameStart: info.FrameStart, FrameEnd: info.FrameEnd, FrameStep: max(1, info.FrameStep),
		ResolutionPercentage: info.ResolutionPercentage, UseGPU: info.Engine != "CYCLES" || info.CyclesDevice == "GPU", MakeVideo: true,
		OutputDir: filepath.Join(parent, stem+" render"), Addons: append([]string{}, addons.Enabled...), DenoiseMode: "match"}
	if info.Samples != nil {
		j.Options.Samples = *info.Samples
	}
	j.Status = "ready"
	if len(info.Errors) > 0 {
		j.Status, j.Error = "failed", strings.Join(info.Errors, " ")
	}
	s.mu.Unlock()
	s.saveJob(j)
	log.Printf("ready to render: %s (%d-%d, %s)", j.Name, info.FrameStart, info.FrameEnd, info.Engine)
}

func framesFor(o JobOptions) []int {
	var f []int
	step := max(1, o.FrameStep)
	for i := o.FrameStart; i <= o.FrameEnd; i += step {
		f = append(f, i)
	}
	return f
}

// framesToSpec turns [1 2 3 7 9 10] into "1-3,7,9-10" (Flamenco's frame syntax).
func framesToSpec(frames []int) string {
	if len(frames) == 0 {
		return ""
	}
	sorted := append([]int(nil), frames...)
	sort.Ints(sorted)
	var parts []string
	start, prev := sorted[0], sorted[0]
	flush := func() {
		if start == prev {
			parts = append(parts, strconv.Itoa(start))
		} else {
			parts = append(parts, fmt.Sprintf("%d-%d", start, prev))
		}
	}
	for _, f := range sorted[1:] {
		if f == prev+1 {
			prev = f
			continue
		}
		flush()
		start, prev = f, f
	}
	flush()
	return strings.Join(parts, ",")
}

// autoChunk picks how many frames each task renders. Every task starts
// Blender and loads the file (5-15 s), so tasks should be big enough to
// amortise that, yet small enough that each computer gets several and they
// all finish together.
func autoChunk(frames, workers int) int {
	if workers < 1 {
		workers = 1
	}
	c := (frames + workers*4 - 1) / (workers * 4)
	if c < 1 {
		c = 1
	}
	if c > 20 {
		c = 20
	}
	return c
}

// activeWorkers counts computers that reported in the last 30 s and render.
func (s *Server) activeWorkers() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.reports {
		if r.Enabled && time.Since(r.LastSeen) < 30*time.Second {
			n++
		}
	}
	return n
}

// Start sends a prepared job to Flamenco.
func (s *Server) StartJob(id string, o JobOptions) error {
	j := s.job(id)
	if j == nil {
		return errors.New("unknown render")
	}
	s.mu.Lock()
	if j.Status != "ready" {
		s.mu.Unlock()
		return errors.New("this render was already started")
	}
	if j.BlenderUsed != s.blender.Version {
		s.mu.Unlock()
		return fmt.Errorf("this file was checked with Blender %s and the server now uses %s: pick the file again to render it with %s", j.BlenderUsed, s.blender.Version, s.blender.Version)
	}
	for _, o := range s.jobs {
		if o != j && (o.Status == "rendering" || o.Status == "paused" || o.Status == "encoding") && o.BlenderUsed != j.BlenderUsed {
			s.mu.Unlock()
			return fmt.Errorf("the render of %s uses Blender %s: start this one when it is done, so every computer uses one version", blendStem(o.Name), o.BlenderUsed)
		}
	}
	if o.FrameEnd < o.FrameStart {
		s.mu.Unlock()
		return errors.New("the last frame is before the first one")
	}
	if o.FrameStart < 0 {
		s.mu.Unlock()
		return errors.New("frames below 0 are not supported: shift the animation to start at frame 0 or later")
	}
	if o.ResolutionPercentage < 1 || o.ResolutionPercentage > 1000 {
		o.ResolutionPercentage = j.Info.ResolutionPercentage
	}
	if strings.TrimSpace(o.OutputDir) == "" {
		o.OutputDir = j.Options.OutputDir
	}
	if o.Addons == nil {
		o.Addons = j.Options.Addons
	}
	for _, a := range o.Addons {
		if !contains(j.Info.Addons, a) {
			s.mu.Unlock()
			return fmt.Errorf("unknown add-on %q", a)
		}
	}
	switch o.DenoiseMode {
	case "match", "cpu", "any":
	default:
		o.DenoiseMode = "match"
	}
	if o.DenoiseMode == "match" && j.Info.Denoise != nil && j.Info.Denoise.On &&
		denoiseClass(s.devices, j.Info.Denoise, o.UseGPU && s.app.Settings().UseGPU, j.Info.OSL) == "" {
		s.mu.Unlock()
		return errors.New("how this computer denoises could not be measured: choose \"OpenImageDenoise on the CPU\" or \"its own denoiser\" under Denoising")
	}
	j.Options = o
	j.Frames = framesFor(o)
	j.RenderStart = time.Now()
	j.Ext = "png"
	if !j.Info.IsMovie {
		j.Ext = extForFormat(j.Info.FileFormat, j.Info.FileExt)
	}
	j.Digits = max(5, len(strconv.Itoa(o.FrameEnd)))
	s.mu.Unlock()

	if err := os.MkdirAll(o.OutputDir, 0o755); err != nil {
		return fmt.Errorf("cannot create the output folder: %w", err)
	}
	s.app.updateSettings(func(st *Settings) { st.LastOutputDir = filepath.Dir(o.OutputDir) })
	return s.submit(j, j.Frames)
}

// cleanExt is Blender's extension for an output (".exr"), checked: letters
// and digits only, "" when unusable.
func cleanExt(e string) string {
	e = strings.ToLower(strings.TrimPrefix(e, "."))
	if len(e) < 1 || len(e) > 5 {
		return ""
	}
	for _, c := range e {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return ""
		}
	}
	return e
}

// extForFormat names the frames' extension. A format this app has no name
// for keeps Blender's own extension: the frames are always rendered in the
// file's format.
func extForFormat(f, blenderExt string) string {
	switch f {
	case "JPEG":
		return "jpg"
	case "JPEG2000":
		return "jp2"
	case "OPEN_EXR", "OPEN_EXR_MULTILAYER":
		return "exr"
	case "TIFF":
		return "tif"
	case "TARGA", "TARGA_RAW":
		return "tga"
	case "BMP":
		return "bmp"
	case "WEBP":
		return "webp"
	case "HDR":
		return "hdr"
	case "CINEON":
		return "cin"
	case "DPX":
		return "dpx"
	case "IRIS":
		return "rgb"
	case "AVIF":
		return "avif"
	case "PNG":
		return "png"
	}
	if e := cleanExt(blenderExt); e != "" {
		return e
	}
	return "png"
}

func (s *Server) submit(j *Job, frames []int) error {
	chunk := j.Options.ChunkSize
	if chunk <= 0 {
		chunk = autoChunk(len(frames), s.activeWorkers())
	}
	tag := "" // every computer of the farm renders every file (a chosen farm is trusted)
	fj, err := s.api.submitJob(blendStem(j.Name), map[string]any{
		"rr_job": j.ID, "frames": framesToSpec(frames), "chunk_size": chunk,
	}, map[string]string{"rr_job": j.ID, "source": j.Source}, tag)
	if err != nil {
		return err
	}
	s.mu.Lock()
	j.Tagged = tag != ""
	j.FlamencoID = fj.ID
	j.Status = "rendering"
	j.Error = ""
	j.Started = time.Now()
	j.Finished = time.Time{}
	j.Encode = EncodeState{}
	j.encodeOnce = sync.Once{}
	j.flamStatus = fj.Status
	s.mu.Unlock()
	s.saveJob(j)
	log.Printf("render started: %s, %d frames, %d per task", j.Name, len(frames), chunk)
	return nil
}

const trustTagName = "RenderRanch: trusts the farm's files"

// reportReply answers a worker's report. TrustAsk is set while the user
// asks the farm's computers to trust its files (from a render card): the
// worker shows it on its own page, where only its user can say yes.
type reportReply struct {
	Hello
	Manage *RemoteSettings `json:"manage,omitempty"` // settings changed on this page
}

// SetWorkerSettings changes a connected computer's settings from this page.
func (s *Server) SetWorkerSettings(name string, m RemoteSettings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.ToLower(name)
	rep := s.reports[key]
	switch {
	case rep == nil || time.Since(rep.LastSeen) > 30*time.Second:
		return errors.New(name + " is not connected")
	case rep.Local:
		return errors.New("change this computer's settings on this page's own switches")
	case rep.Manage == "":
		return errors.New(name + " runs an older version: it updates itself soon, then this works")
	case rep.Manage != "on":
		return errors.New("on " + name + ", only its own page can change its settings (its owner turned off \"Let the farm manage this computer\")")
	}
	if s.remote == nil {
		s.remote = map[string]*RemoteSettings{}
	}
	cur := s.remote[key]
	if cur == nil {
		cur = &RemoteSettings{}
		s.remote[key] = cur
	}
	if m.Enabled != nil {
		cur.Enabled = m.Enabled
	}
	if m.LowPriority != nil {
		cur.LowPriority = m.LowPriority
	}
	if m.UseGPU != nil {
		cur.UseGPU = m.UseGPU
	}
	cur.at = time.Now()
	log.Printf("settings of %s changed from this page", rep.Name)
	return nil
}

// trustTag returns the ID of the Flamenco worker tag that holds the
// computers trusting this farm's files, creating it the first time.
func (s *Server) trustTag() (string, error) {
	s.mu.Lock()
	id, api := s.trustID, s.api
	s.mu.Unlock()
	if id != "" {
		return id, nil
	}
	if api == nil {
		return "", errors.New("the farm is not ready")
	}
	tags, err := api.tags()
	if err != nil {
		return "", err
	}
	for _, t := range tags {
		if t.Name == trustTagName {
			id = t.ID
		}
	}
	if id == "" {
		t, err := api.createTag(fTag{Name: trustTagName, Description: "Renders .blend files that run Python or read network shares. Set by RenderRanch."})
		if err != nil {
			return "", err
		}
		id = t.ID
	}
	s.mu.Lock()
	s.trustID = id
	s.mu.Unlock()
	return id, nil
}

// syncTrustTags puts in the trust tag exactly the computers that trust this
// farm's files: this computer, and those with "Trust this farm's files" on.
// Renders that need trust are limited to that tag, so a computer whose
// switch is off never gets one and never renders it differently.
func (s *Server) syncTrustTags() {
	s.mu.Lock()
	api := s.api
	s.mu.Unlock()
	if api == nil {
		return
	}
	id, err := s.trustTag()
	if err != nil {
		return
	}
	fws, err := api.workers()
	if err != nil {
		return
	}
	for _, fw := range fws {
		s.mu.Lock()
		// Matched through the farm token the Flamenco Worker came in with,
		// not through the name it gives itself.
		owner, ok := s.flamOwner[fw.ID]
		var rep *WorkerReport
		if ok {
			rep = s.reports[strings.ToLower(owner)]
		}
		want := rep != nil && (rep.Local || rep.Trusted)
		have, known := s.tagged[fw.ID]
		s.mu.Unlock()
		if (rep == nil && !(known && have)) || (known && have == want) {
			continue // nothing to change (a computer not seen yet is never tagged)
		}
		var ids []string
		if want {
			ids = []string{id}
		}
		if api.setWorkerTags(fw.ID, ids) == nil {
			s.mu.Lock()
			if s.tagged == nil {
				s.tagged = map[string]bool{}
			}
			s.tagged[fw.ID] = want
			s.mu.Unlock()
		}
	}
}

// Action handles the buttons of a render card.
func (s *Server) Action(id, action string) error {
	j := s.job(id)
	if j == nil {
		return errors.New("unknown render")
	}
	switch action {
	case "pause":
		return s.api.setJobStatus(j.FlamencoID, "pause-requested", "paused from RenderRanch")
	case "unblock":
		// Every computer may try this render again.
		blocks, err := s.api.jobBlocklist(j.FlamencoID)
		if err != nil {
			return err
		}
		if len(blocks) > 0 {
			if err := s.api.clearJobBlocklist(j.FlamencoID, blocks); err != nil {
				return err
			}
		}
		s.mu.Lock()
		j.Stuck = ""
		s.mu.Unlock()
		return s.api.setJobStatus(j.FlamencoID, "requeueing", "tried again from RenderRanch")
	case "resume":
		return s.api.setJobStatus(j.FlamencoID, "requeueing", "resumed from RenderRanch")
	case "cancel":
		return s.api.setJobStatus(j.FlamencoID, "cancel-requested", "canceled from RenderRanch")
	case "retry":
		miss := s.missingFrames(j)
		if len(miss) == 0 {
			// Every frame is there: only the video is left to make.
			s.mu.Lock()
			j.Encode = EncodeState{}
			j.Status, j.Error = "encoding", ""
			s.mu.Unlock()
			go func() {
				if j.Options.MakeVideo {
					s.encode(j)
				}
				s.mu.Lock()
				j.Finished = time.Now()
				if j.Encode.State == "failed" {
					j.Status, j.Error = "failed", j.Encode.Message
				} else {
					j.Status = "done"
				}
				s.mu.Unlock()
				s.saveJob(j)
			}()
			return nil
		}
		return s.submit(j, miss)
	case "remove":
		if j.FlamencoID != "" && (j.Status == "rendering" || j.Status == "paused") {
			s.api.setJobStatus(j.FlamencoID, "cancel-requested", "removed")
		}
		s.mu.Lock()
		delete(s.jobs, id)
		s.mu.Unlock()
		os.RemoveAll(filepath.Join(s.jobsDir, id))
		return nil
	case "open-folder":
		if j.Video != "" && fileExists(j.Video) {
			revealFile(j.Video)
		} else {
			openPath(j.Options.OutputDir)
		}
		return nil
	case "open-video":
		if j.Video != "" {
			openPath(j.Video)
		}
		return nil
	}
	return fmt.Errorf("unknown action %q", action)
}

// refreshLoop follows Flamenco's view of each running render.
func (s *Server) refreshLoop() {
	for {
		select {
		case <-s.stopCh:
			return
		case <-time.After(2 * time.Second):
		}
		s.syncTrustTags()
		s.mu.Lock()
		var active []*Job
		for _, j := range s.jobs {
			if j.FlamencoID != "" && (j.Status == "rendering" || j.Status == "paused") {
				active = append(active, j)
			}
		}
		api := s.api
		s.mu.Unlock()
		for _, j := range active {
			fj, err := api.job(j.FlamencoID)
			if err != nil {
				continue
			}
			s.checkStuck(api, j, fj.Status)
			s.mu.Lock()
			j.flamStatus = fj.Status
			old := j.Status
			switch fj.Status {
			case "paused", "pause-requested":
				j.Status = "paused"
			case "canceled", "cancel-requested":
				j.Status = "canceled"
				j.Finished = time.Now()
			case "failed":
				j.Status = "failed"
				j.Error = friendlyFailure(fj.Activity, j)
				if why := handBackReason(api, j.FlamencoID); why != "" {
					j.Error = "No computer could render some frames: " + why + " Change the render's choices if needed, then render the missing frames."
				}
				j.Finished = time.Now()
			case "completed":
				j.Status = "done"
				j.Finished = time.Now()
				if miss := s.missingFramesLocked(j); len(miss) > 0 {
					// Never call a render done unless every frame is on disk.
					j.Status = "failed"
					j.Error = fmt.Sprintf("%d frames are missing (%s).", len(miss), framesToSpec(miss))
				}
			default:
				j.Status = "rendering"
			}
			changed := old != j.Status
			s.mu.Unlock()
			if changed {
				s.saveJob(j)
				log.Printf("%s: %s", j.Name, j.Status)
			}
		}
	}
}

// checkStuck: when every computer connected now was blocked from a render
// (each handed it back several times), the render would wait forever:
// the card says so and offers to try again.
// tasksRefusedByAll: nothing of the render is running, and each task left
// was handed back by every connected computer (Flamenco never gives a task
// again to a computer that failed it, even before blocking it from the job).
func (s *Server) tasksRefusedByAll(api *flamencoAPI, jobID string, live []string, blocked map[string]bool) bool {
	tasks, err := api.tasks(jobID)
	if err != nil {
		return false
	}
	var left []string
	for _, t := range tasks {
		if !strings.HasPrefix(t.Name, "render-") {
			continue // the last task (frames check, video) waits for the others
		}
		switch t.Status {
		case "active":
			return false // something is being rendered
		case "queued", "soft-failed":
			left = append(left, t.ID)
		}
	}
	if len(left) == 0 {
		return false
	}
	for _, id := range left {
		var t struct {
			FailedBy []struct {
				ID string `json:"id"`
			} `json:"failed_by_workers"`
		}
		if api.do("GET", "/api/v3/tasks/"+id, nil, &t) != nil {
			return false
		}
		failed := map[string]bool{}
		for _, w := range t.FailedBy {
			failed[w.ID] = true
		}
		for _, w := range live {
			if !blocked[w] && !failed[w] {
				return false // this computer can still take that task
			}
		}
	}
	return true
}

func (s *Server) checkStuck(api *flamencoAPI, j *Job, status string) {
	msg := ""
	if status == "active" || status == "queued" {
		blocks, err := api.jobBlocklist(j.FlamencoID)
		fws, err2 := api.workers()
		if err != nil || err2 != nil {
			return
		}
		blocked := map[string]bool{}
		for _, b := range blocks {
			blocked[b.WorkerID] = true
		}
		var live, names []string
		s.mu.Lock()
		for _, fw := range fws {
			if fw.Status == "offline" || fw.Status == "error" {
				continue
			}
			owner := s.flamOwner[fw.ID]
			rep := s.reports[strings.ToLower(owner)]
			if owner == "" || rep == nil || time.Since(rep.LastSeen) > 30*time.Second || !rep.Enabled {
				continue
			}
			live = append(live, fw.ID)
			if blocked[fw.ID] {
				names = append(names, owner)
			}
		}
		s.mu.Unlock()
		if len(live) > 0 && len(names) < len(live) && s.tasksRefusedByAll(api, j.FlamencoID, live, blocked) {
			names = names[:0]
			s.mu.Lock()
			for _, id := range live {
				names = append(names, s.flamOwner[id])
			}
			s.mu.Unlock()
		}
		if len(live) > 0 && len(names) == len(live) {
			msg = fmt.Sprintf("Every connected computer handed this render back (%s), so it is waiting. Look at the render's choices (denoising, add-ons that work only on this computer, files on a drive the others can't reach), or turn on \"This computer renders too\", then press Try again.", strings.Join(names, ", "))
		}
	}
	s.mu.Lock()
	changed := j.Stuck != msg
	j.Stuck = msg
	s.mu.Unlock()
	if changed && msg != "" {
		log.Printf("%s: %s", j.Name, msg)
	}
}

// handBackReason: why a computer handed a failed task back (its RR_ERROR
// line), or "".
func handBackReason(api *flamencoAPI, jobID string) string {
	tasks, err := api.tasks(jobID)
	if err != nil {
		return ""
	}
	for _, t := range tasks {
		if t.Status != "failed" && t.Status != "soft-failed" {
			continue
		}
		lines := strings.Split(api.taskLogTail(t.ID), "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			if _, v, ok := strings.Cut(lines[i], "RR_ERROR "); ok {
				return strings.TrimSpace(v) + "."
			}
		}
	}
	return ""
}

func friendlyFailure(activity string, j *Job) string {
	if j.Encode.State == "failed" {
		return j.Encode.Message
	}
	if activity == "" {
		return "Some frames failed several times. See the details in the Flamenco dashboard."
	}
	return activity
}

// ---------------------------------------------------------------- view for the web page

type JobView struct {
	*Job
	Total      int     `json:"total"`
	Done       int     `json:"done"`
	Percent    float64 `json:"percent"`
	ETA        string  `json:"eta"`
	Elapsed    string  `json:"elapsed"`
	HasThumb   bool    `json:"has_thumb"`
	ThumbStamp int64   `json:"thumb_stamp"`
	Flamenco   string  `json:"flamenco_status"`
}

type WorkerView struct {
	Name       string        `json:"name"`
	OS         string        `json:"os"`
	State      string        `json:"state"`
	Detail     string        `json:"detail"`
	Device     string        `json:"device"`
	Blender    string        `json:"blender"`
	Local      bool          `json:"local"`
	Trusted    bool          `json:"trusted"`
	FramesDone int           `json:"frames_done"`
	Progress   *ProgressInfo `json:"progress"`
	// Its settings, changeable from this page when Manage is "on".
	Enabled     bool              `json:"enabled"`
	LowPriority bool              `json:"low_priority"`
	UseGPU      bool              `json:"use_gpu"`
	TrustOn     bool              `json:"trust_on"`
	Manage      string            `json:"manage"`
	Version     string            `json:"version"`
	Pending     bool              `json:"pending"` // a change made here is on its way
	Backends    []string          `json:"backends"`
	Denoise     map[string]string `json:"denoise"`
}

func (s *Server) settingsView(wv *WorkerView, rep *WorkerReport) {
	wv.Enabled, wv.LowPriority, wv.UseGPU, wv.TrustOn, wv.Manage, wv.Version = rep.Enabled, rep.LowPriority, rep.UseGPU, rep.TrustOn, rep.Manage, rep.AppVersion
	wv.Backends, wv.Denoise = rep.Backends, rep.Denoise
	if m := s.remote[strings.ToLower(rep.Name)]; m != nil && time.Since(m.at) < 5*time.Minute {
		wv.Pending = true
	}
	if rep.Level == "error" {
		wv.State, wv.Detail = "error", rep.State
	}
	if rep.Level == "join" {
		wv.State, wv.Detail = "paused", "Joined with an older version: confirm on that computer's page that it keeps working for this farm (or run \"renderranch confirm\" there)"
	}
}

type ServerView struct {
	State     string           `json:"state"`
	Message   string           `json:"message"`
	Progress  ProgressInfo     `json:"progress"`
	Blender   BlenderInstall   `json:"blender"`
	Blenders  []BlenderInstall `json:"blenders,omitempty"`
	Addresses []string         `json:"addresses"`
	Devices   DeviceProbe      `json:"devices"` // what this computer renders and denoises on (the reference for denoising)
	Port      int              `json:"port"`
	Jobs      []JobView        `json:"jobs"`
	Workers   []WorkerView     `json:"workers"`
	Paired    []PairedWorker   `json:"paired"`
	Requests  []JoinRequest    `json:"requests"`
	JoinWarn  []JoinWarning    `json:"join_warnings"`
}

func human(d time.Duration) string {
	if d < 0 {
		return ""
	}
	d = d.Round(time.Second)
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	sec := int(d.Seconds()) % 60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh %02dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm %02ds", m, sec)
	}
	return fmt.Sprintf("%ds", sec)
}

func (s *Server) View() ServerView {
	var fws []fWorker
	s.mu.Lock()
	api := s.api
	s.mu.Unlock()
	if api != nil {
		fws, _ = api.workers()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	v := ServerView{State: s.state, Message: s.message, Progress: s.prog.Snapshot(), Blender: s.blender,
		Addresses: lanAddresses(), Port: farmPort, Devices: s.devices}
	v.Paired = s.auth.paired()
	v.Requests, v.JoinWarn = s.auth.pending()
	for _, j := range s.jobs {
		jv := JobView{Job: j, Total: len(j.Frames), Flamenco: j.flamStatus}
		for _, f := range j.Frames {
			if _, ok := j.received[f]; ok {
				jv.Done++
			}
		}
		if jv.Total > 0 {
			jv.Percent = float64(jv.Done) * 100 / float64(jv.Total)
		}
		if !j.Started.IsZero() {
			end := time.Now()
			if !j.Finished.IsZero() {
				end = j.Finished
			}
			jv.Elapsed = human(end.Sub(j.Started))
			if j.Status == "rendering" && jv.Done > 0 && jv.Done < jv.Total {
				// Rate over the frames received since this render started.
				var first, last time.Time
				n := 0
				for _, t := range j.received {
					if t.Before(j.Started) {
						continue
					}
					n++
					if first.IsZero() || t.Before(first) {
						first = t
					}
					if t.After(last) {
						last = t
					}
				}
				if n >= 2 {
					per := time.Since(j.Started) / time.Duration(n)
					jv.ETA = human(per * time.Duration(jv.Total-jv.Done))
				}
			}
		}
		if j.lastFrame != "" {
			ext := strings.ToLower(filepath.Ext(j.lastFrame))
			if ext == ".png" || ext == ".jpg" || ext == ".webp" || ext == ".bmp" {
				jv.HasThumb = true
				if fi, err := os.Stat(j.lastFrame); err == nil {
					jv.ThumbStamp = fi.ModTime().UnixMilli()
				}
			}
		}
		v.Jobs = append(v.Jobs, jv)
	}
	sort.Slice(v.Jobs, func(a, b int) bool { return v.Jobs[a].Created.After(v.Jobs[b].Created) })

	// Workers: Flamenco's list, enriched with what each worker app reports.
	jobNames := map[string]string{}
	for _, j := range s.jobs {
		if j.FlamencoID != "" {
			jobNames[j.FlamencoID] = blendStem(j.Name)
		}
	}
	seen := map[string]bool{}
	for _, fw := range fws {
		key := strings.ToLower(fw.Name)
		if seen[key] {
			continue
		}
		rep := s.reports[key]
		// Workers that stopped reporting (closed, crashed, old test names)
		// only clutter the list, unless Flamenco still sees them working.
		if fw.Task == nil && (rep == nil || time.Since(rep.LastSeen) > 30*time.Second) {
			continue
		}
		seen[key] = true
		wv := WorkerView{Name: fw.Name, OS: fw.Platform, State: fw.Status}
		if fw.Task != nil {
			wv.State = "rendering"
			wv.Detail = taskLabel(fw.Task.Name, jobNames[fw.Task.JobID])
		}
		if rep != nil && time.Since(rep.LastSeen) < 30*time.Second {
			wv.Device, wv.Blender, wv.Local, wv.FramesDone, wv.Trusted = rep.Device, rep.BlenderVersion, rep.Local, rep.FramesDone, rep.Trusted || rep.Local
			if wv.OS == "" {
				wv.OS = rep.OS
			}
			if strings.HasPrefix(rep.State, "Rendering ") {
				wv.State, wv.Detail = "rendering", strings.TrimPrefix(rep.State, "Rendering ")
			}
			if !rep.Enabled {
				wv.State, wv.Detail = "paused", "Rendering turned off on that computer"
			}
			s.settingsView(&wv, rep)
		}
		v.Workers = append(v.Workers, wv)
	}
	for key, rep := range s.reports {
		if seen[key] || time.Since(rep.LastSeen) > 30*time.Second {
			continue
		}
		wv := WorkerView{Name: rep.Name, OS: rep.OS, State: "preparing", Detail: rep.State, Device: rep.Device,
			Blender: rep.BlenderVersion, Local: rep.Local, Trusted: rep.Trusted || rep.Local, FramesDone: rep.FramesDone, Progress: rep.Progress}
		if !rep.Enabled {
			wv.State, wv.Detail = "paused", "Rendering turned off on that computer"
		}
		s.settingsView(&wv, rep)
		v.Workers = append(v.Workers, wv)
	}
	sort.Slice(v.Workers, func(a, b int) bool {
		if v.Workers[a].Local != v.Workers[b].Local {
			return v.Workers[a].Local
		}
		return v.Workers[a].Name < v.Workers[b].Name
	})
	return v
}

func taskLabel(task, job string) string {
	t := strings.TrimPrefix(task, "render-")
	if task == "check-and-make-video" {
		return "Checking frames and making the video"
	}
	label := "frame " + t
	if strings.ContainsAny(t, "-,") {
		label = "frames " + t
	}
	if job != "" {
		return job + ": " + label
	}
	return label
}

func (s *Server) LatestFrame(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j := s.jobs[id]; j != nil {
		return j.lastFrame
	}
	return ""
}

func (s *Server) startLocalWorker() {
	s.mu.Lock()
	if s.local != nil || s.ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	w := newWorker(s.app, true)
	s.local = w
	s.mu.Unlock()
	w.fixedServer = fmt.Sprintf("127.0.0.1:%d", farmPort)
	// The server's own worker is paired without asking.
	w.localPair = &Pairing{ServerID: s.serverID, Name: hostname(), Fingerprint: s.fingerprint, Token: s.auth.localToken()}
	w.Start()
}

func (s *Server) stopLocalWorker() {
	s.mu.Lock()
	w := s.local
	s.local = nil
	s.mu.Unlock()
	if w != nil {
		w.Stop()
	}
}

func (s *Server) LocalWorker() *Worker {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.local
}

func (s *Server) Stop() {
	s.stopLocalWorker()
	select {
	case <-s.stopCh:
	default:
		close(s.stopCh)
	}
	s.cancel()
	if s.httpSrv != nil {
		s.httpSrv.Close()
	}
	s.mu.Lock()
	cmd := s.mgrCmd
	s.mgrCmd = nil
	s.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		cmd.Process.Kill()
	}
}
