package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Worker keeps a Flamenco Worker running against the server it found, with
// the right Blender, and reports what it does.
type Worker struct {
	app         *App
	p           *Paths
	local       bool   // runs inside the server app
	fixedServer string // host:port; empty = settings or discovery

	mu        sync.Mutex
	level     string // searching, preparing, ready, rendering, paused, error
	state     string // sentence for the page
	addr      string
	hello     Hello
	prog      Progress
	blender   string
	blenderV  string
	flamDir   string
	cmd       *exec.Cmd
	cmdDone   chan struct{}
	rejected  string   // server id that answered 401 to our token
	localPair *Pairing // the server's own worker: paired by the server itself
	pair      *Pairing
	relay     *relay
	helloAt   time.Time
	cmdKill   func()
	cmdKey    string
	lostSince time.Time
	stopCh    chan struct{}
	stopped   bool
	lastRep   time.Time
	others    []Found    // servers on the network this computer has not joined
	joining   *JoinState // asking a server to accept this computer
	joinStop  chan struct{}
	autoAt    time.Time // last automatic join attempt
	trustAsk  string    // the server asks this computer to trust its files (why)
	trustNoID string    // server whose requests the user answered "Not now"...
	trustNoTo time.Time // ...until then
	cmdTrust  bool      // the running Flamenco Worker renders files that need trust
}

// JoinState is shown on the worker page while it asks a server to join.
type JoinState struct {
	Server      string `json:"server"`
	Fingerprint string `json:"fingerprint"`
	Code        string `json:"code"`
	Status      string `json:"status"` // asking, joined, failed
	Error       string `json:"error,omitempty"`
}

// ServerSeen is a server on the network, as the worker page lists it.
type ServerSeen struct {
	Name        string `json:"name"`
	Address     string `json:"address"`
	Fingerprint string `json:"fingerprint"`
	Version     string `json:"version"`
}

func newWorker(app *App, local bool) *Worker {
	return &Worker{app: app, p: app.paths, local: local, stopCh: make(chan struct{}), level: "searching", state: "Starting…"}
}

func (w *Worker) set(level, state string) {
	w.mu.Lock()
	changed := w.state != state
	w.level, w.state = level, state
	w.mu.Unlock()
	if changed && state != "" {
		prefix := "worker"
		if w.local {
			prefix = "local worker"
		}
		log.Printf("%s: %s", prefix, state)
	}
}

func (w *Worker) enabled() bool {
	s := w.app.Settings()
	if w.local {
		return s.ServerRenders
	}
	return s.WorkerEnabled
}

func (w *Worker) Start() { go w.loop() }

func (w *Worker) Stop() {
	w.mu.Lock()
	if !w.stopped {
		w.stopped = true
		close(w.stopCh)
	}
	r := w.relay
	w.relay = nil
	w.mu.Unlock()
	w.stopFlamenco()
	if r != nil {
		r.close()
	}
}

func (w *Worker) sleep(d time.Duration) bool {
	select {
	case <-w.stopCh:
		return false
	case <-time.After(d):
		return true
	}
}

func (w *Worker) loop() {
	if err := installTaskRunner(w.p); err != nil {
		w.set("error", "Cannot install the task runner: "+err.Error())
	}
	if _, err := writeScripts(w.p); err != nil {
		w.set("error", "Cannot write the Blender scripts: "+err.Error())
	}
	for {
		select {
		case <-w.stopCh:
			return
		default:
		}
		if !w.enabled() {
			w.stopFlamenco()
			w.set("paused", "Rendering is turned off on this computer.")
			w.report()
			if !w.sleep(2 * time.Second) {
				return
			}
			continue
		}
		if !w.step() {
			if !w.sleep(2 * time.Second) {
				return
			}
			continue
		}
		w.report()
		if !w.sleep(2 * time.Second) {
			return
		}
	}
}

func (w *Worker) serverAddress() string {
	if w.fixedServer != "" {
		return w.fixedServer
	}
	a := strings.TrimSpace(w.app.Settings().ServerAddress)
	if a != "" && !strings.Contains(a, ":") {
		a = fmt.Sprintf("%s:%d", a, farmPort)
	}
	return a
}

func (w *Worker) pairingFor(serverID string) *Pairing {
	if w.localPair != nil {
		if w.localPair.ServerID == serverID {
			return w.localPair
		}
		return nil
	}
	for _, p := range loadPairings(w.p) {
		if p.ServerID == serverID {
			pp := p
			return &pp
		}
	}
	return nil
}

// findServer returns a server this computer joined, if one answers with the
// certificate it had when joining. Nothing else is ever used: an unknown
// server is ignored (joining needs the Allow click on the server page).
func (w *Worker) findServer() (Found, bool) {
	if w.localPair != nil {
		h, err := fetchHello(w.fixedServer, w.localPair.Fingerprint)
		return Found{Addr: w.fixedServer, Hello: h}, err == nil
	}
	pairs := loadPairings(w.p)
	if len(pairs) == 0 {
		return Found{}, false
	}
	try := func(addr string) (Found, bool) {
		for _, p := range pairs {
			if h, err := fetchHello(addr, p.Fingerprint); err == nil && h.ServerID == p.ServerID {
				return Found{Addr: addr, Hello: h}, true
			}
		}
		return Found{}, false
	}
	if a := w.serverAddress(); a != "" {
		if f, ok := try(a); ok {
			return f, true
		}
	}
	// The address that worked last time (kept with the pairing, so it
	// survives restarts where discovery is blocked, e.g. VMs).
	for _, p := range pairs {
		if p.LastAddr != "" {
			if f, ok := try(p.LastAddr); ok {
				return f, true
			}
		}
	}
	w.mu.Lock()
	last := w.addr
	w.mu.Unlock()
	if last != "" {
		if f, ok := try(last); ok {
			return f, true
		}
	}
	found := findJoinable(w.serverAddress())
	for _, f := range found {
		for _, p := range pairs {
			if p.ServerID == f.Hello.ServerID && p.Fingerprint == f.Hello.Fingerprint {
				return f, true
			}
		}
	}
	w.refreshOthers(found)
	return Found{}, false
}

// refreshOthers keeps the list of servers the page offers to join (found =
// nil: look now).
func (w *Worker) refreshOthers(found []Found) {
	if found == nil {
		found = findJoinable(w.serverAddress())
	}
	joined := map[string]bool{}
	for _, p := range loadPairings(w.p) {
		joined[p.Fingerprint] = true
	}
	fixed := w.serverAddress()
	var others []Found
	for _, f := range found {
		if fixed != "" && f.Addr != fixed {
			continue // an address was given: never offer (or auto-join) another server
		}
		if !joined[f.Hello.Fingerprint] {
			others = append(others, f)
		}
	}
	w.mu.Lock()
	w.others = others
	w.mu.Unlock()
}

func (w *Worker) joinMessage(prefix string) string {
	w.mu.Lock()
	asking, server, n := false, "", len(w.others)
	if w.joining != nil {
		asking, server = w.joining.Status == "asking", w.joining.Server
	}
	w.mu.Unlock()
	switch {
	case asking:
		return "Waiting for someone to click Allow on " + server + "…"
	case n == 0:
		return prefix + " Looking for a RenderRanch server on the network… Open the app on the server computer."
	}
	return prefix + " Choose the server to join below."
}

// autoJoin: a computer in no farm yet asks the only server it finds (or the
// one at the address it was given), when "Join automatically" is on.
func (w *Worker) autoJoin() {
	if w.local || !w.app.Settings().AutoJoin {
		return
	}
	w.mu.Lock()
	busy := w.joining != nil && w.joining.Status == "asking"
	recent := time.Since(w.autoAt) < time.Minute
	var only string
	if len(w.others) == 1 {
		only = w.others[0].Hello.Fingerprint
	}
	w.mu.Unlock()
	if busy || recent || only == "" {
		return
	}
	w.mu.Lock()
	w.autoAt = time.Now()
	w.mu.Unlock()
	log.Printf("joining the only server found, automatically")
	w.Join(only)
}

// Join asks the server with this fingerprint (from the page's list) to
// accept this computer. It runs in the background; the page shows the code.
func (w *Worker) Join(fingerprint string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	var target *Found
	for i := range w.others {
		if w.others[i].Hello.Fingerprint == fingerprint {
			target = &w.others[i]
		}
	}
	if target == nil {
		return errors.New("this server is no longer on the network: wait a moment and try again")
	}
	if w.joinStop != nil {
		close(w.joinStop) // asking another server replaces the current request
	}
	stop := make(chan struct{})
	js := &JoinState{Server: cleanName(target.Hello.Name), Fingerprint: fingerprint, Status: "asking"}
	w.joinStop, w.joining = stop, js
	f := *target
	go func() {
		name, err := askToJoin(w.p, f, func(code string) {
			w.mu.Lock()
			js.Code = code
			w.mu.Unlock()
		}, stop)
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.joining != js {
			return // replaced or cancelled
		}
		w.joinStop = nil
		if err != nil {
			js.Status, js.Error = "failed", err.Error()
			return
		}
		js.Status = "joined"
		js.Server = name
		w.rejected = ""
		var keep []Found
		for _, o := range w.others {
			if o.Hello.Fingerprint != fingerprint {
				keep = append(keep, o)
			}
		}
		w.others = keep
	}()
	return nil
}

// CancelJoin stops asking (or clears a finished request from the page).
func (w *Worker) CancelJoin() {
	w.mu.Lock()
	if w.joinStop != nil {
		close(w.joinStop)
	}
	w.joinStop, w.joining = nil, nil
	w.mu.Unlock()
}

// step does one round of: find server, join it if needed, get tools, keep
// Flamenco Worker running behind the relay.
func (w *Worker) step() bool {
	if w.localPair == nil && len(loadPairings(w.p)) == 0 {
		w.stopFlamenco()
		if m := versionMismatch(); m != "" {
			w.set("error", m)
			return false
		}
		w.refreshOthers(nil)
		w.autoJoin()
		w.set("join", w.joinMessage("Not part of a farm yet."))
		return false
	}
	f, ok := w.findServer()
	if !ok {
		if m := versionMismatch(); m != "" {
			w.set("error", m)
			return false
		}
		w.set("searching", "Looking for the server of your farm on the local network… Open the app on that computer. If it was reinstalled, ask it again below.")
		return false
	}
	hello := f.Hello
	pair := w.pairingFor(hello.ServerID)
	if pair == nil {
		return false
	}
	if w.localPair == nil && pair.LastAddr != f.Addr {
		pair.LastAddr = f.Addr
		savePairing(w.p, *pair)
	}
	w.mu.Lock()
	rej := w.rejected == hello.ServerID
	w.mu.Unlock()
	if rej {
		w.mu.Lock()
		w.others = []Found{f}
		w.mu.Unlock()
		w.set("join", w.joinMessage("The server \""+hello.Name+"\" no longer accepts this computer (it was removed from its list)."))
		return false
	}
	w.mu.Lock()
	w.lostSince = time.Time{}
	w.addr = f.Addr
	w.hello = hello
	w.helloAt = time.Now()
	w.mu.Unlock()

	if hello.Proto != protoVersion || (hello.Flamenco != "" && hello.Flamenco != flamencoVersion) {
		w.set("error", fmt.Sprintf("The server runs app version %s, this computer %s. Use the same version everywhere.", hello.Version, Version))
		return false
	}
	if !hello.Ready || hello.BlenderVersion == "" {
		w.set("preparing", "Connected to "+hello.Name+"; waiting for it to finish starting…")
		return false
	}

	if w.flamDir == "" {
		w.set("preparing", "Getting Flamenco Worker ready…")
		dir, err := ensureFlamenco(w.p, &w.prog)
		w.prog.Finish(err)
		if err != nil {
			w.set("error", "Could not get Flamenco: "+err.Error())
			w.sleep(20 * time.Second)
			return false
		}
		w.flamDir = dir
	}

	if w.blenderV != hello.BlenderVersion {
		w.set("preparing", "Getting Blender "+hello.BlenderVersion+" (the server's version)…")
		path, err := ensureBlenderVersion(w.p, hello.BlenderVersion, &w.prog)
		w.prog.Finish(err)
		if err != nil {
			w.set("error", "Could not get Blender "+hello.BlenderVersion+": "+err.Error())
			w.sleep(20 * time.Second)
			return false
		}
		w.mu.Lock()
		w.blender, w.blenderV = path, hello.BlenderVersion
		w.mu.Unlock()
	}

	w.mu.Lock()
	if w.stopped { // the user switched role while we were downloading
		w.mu.Unlock()
		return false
	}
	rl := w.relay
	w.mu.Unlock()
	if rl == nil {
		r, err := newRelay()
		if err != nil {
			w.set("error", "Could not open the local relay: "+err.Error())
			return false
		}
		w.mu.Lock()
		if w.stopped {
			w.mu.Unlock()
			r.close()
			return false
		}
		w.relay, rl = r, r
		w.mu.Unlock()
	}
	rl.set(f.Addr, pair.Fingerprint, pair.Token)
	w.mu.Lock()
	w.pair = pair
	w.mu.Unlock()

	if err := w.ensureFlamenco(rl.URL(), hello); err != nil {
		w.set("error", "Could not start Flamenco Worker: "+err.Error())
		return false
	}
	if cur := w.currentTask(); cur != "" {
		w.set("rendering", "Rendering "+cur)
	} else {
		w.set("ready", "Ready. Waiting for frames to render from "+hello.Name+".")
	}
	w.mu.Lock()
	if w.joining != nil && w.joining.Status == "joined" {
		w.joining = nil // connected: the page no longer needs the join banner
	}
	w.mu.Unlock()
	return true
}

// serverRequest sends a request to the paired server (reports).
func (w *Worker) serverClient() (*http.Client, string, string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pair == nil || w.addr == "" {
		return nil, "", ""
	}
	return pinnedClient(w.pair.Fingerprint, 5*time.Second), w.addr, w.pair.Token
}

func getJSON(url string, out any, timeout time.Duration) error {
	c := http.Client{Timeout: timeout}
	resp, err := c.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (w *Worker) workerName() string { return hostname() }

// ServerID is the farm this computer works for now ("" when none).
func (w *Worker) ServerID() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pair == nil && w.localPair == nil {
		return ""
	}
	return w.hello.ServerID
}

func (w *Worker) ensureFlamenco(relayURL string, hello Hello) error {
	if s := w.app.Settings(); !w.local && (s.TrustNext || s.TrustFiles) && isHex(hello.ServerID) {
		// --trust-files (or the 1.3.1 switch): trust the farm it works for.
		w.app.updateSettings(func(st *Settings) {
			st.setTrust(hello.ServerID, true)
			st.TrustNext, st.TrustFiles, st.TrustFlagUsed = false, false, true
		})
	}
	s := w.app.Settings()
	// The server's own worker renders the user's own files; another computer
	// runs scripts only for a farm it chose to trust.
	scripts := w.local || s.trusts(hello.ServerID)
	key := fmt.Sprintf("%s|%s|%s|%v|%v|%v", relayURL, hello.ServerID, w.blender, s.LowPriority, s.UseGPU, scripts)
	w.mu.Lock()
	running := w.cmd != nil && !closed(w.cmdDone)
	sameKey := w.cmdKey == key
	w.mu.Unlock()
	if running && sameKey {
		return nil
	}
	if running {
		log.Printf("worker settings changed; restarting Flamenco Worker")
		w.stopFlamenco()
	}

	if !isHex(hello.ServerID) {
		return fmt.Errorf("bad server id")
	}
	dir := filepath.Join(w.p.Worker, hello.ServerID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	cfg := fmt.Sprintf("# Written by RenderRanch on every start.\nmanager_url: %s/\nworker_name: %q\ntask_types: [render-ranch]\n", relayURL, w.workerName())
	if err := os.WriteFile(filepath.Join(dir, "flamenco-worker.yaml"), []byte(cfg), 0o644); err != nil {
		return err
	}
	logf, _ := os.Create(filepath.Join(dir, "flamenco-worker.log"))
	cmd := exec.Command(filepath.Join(w.flamDir, exeName("flamenco-worker")))
	cmd.Dir = dir
	env := os.Environ()
	pathSep := string(os.PathListSeparator)
	for i, e := range env {
		if strings.HasPrefix(strings.ToUpper(e), "PATH=") {
			env[i] = e[:5] + w.p.Bin + pathSep + e[5:]
		}
	}
	b2s := func(b bool) string {
		if b {
			return "1"
		}
		return "0"
	}
	env = append(env,
		"FLAMENCO_HOME="+dir,
		"RR_SERVER="+relayURL,
		"RR_DATA="+w.p.Root,
		"RR_BLENDER="+w.blender,
		"RR_LOWPRIO="+b2s(s.LowPriority),
		"RR_GPU="+b2s(s.UseGPU),
		"RR_TRUST_BLEND="+b2s(scripts),
		"RR_WORKER="+w.workerName(),
	)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = logf, logf
	hideWindow(cmd)
	dieWithParent(cmd)
	prepareGroup(cmd)
	if err := cmd.Start(); err != nil {
		if logf != nil {
			logf.Close()
		}
		return err
	}
	// Flamenco Worker, the task runner and Blender form one group, stopped together.
	kill := startGroup(cmd)
	if kill == nil {
		log.Printf("note: could not group Flamenco Worker with its children; stopping may leave Blender running")
	}
	done := make(chan struct{})
	w.mu.Lock()
	if w.stopped { // Stop() ran while we were starting it
		w.mu.Unlock()
		if kill != nil {
			kill()
		}
		cmd.Process.Kill()
		go func() {
			cmd.Wait()
			if logf != nil {
				logf.Close()
			}
		}()
		return errors.New("stopped")
	}
	w.cmd, w.cmdKey, w.cmdDone, w.cmdKill = cmd, key, done, kill
	w.cmdTrust = scripts
	w.mu.Unlock()
	go func() {
		err := cmd.Wait()
		close(done)
		if logf != nil {
			logf.Close()
		}
		w.mu.Lock()
		stopped := w.stopped || w.cmd != cmd
		w.mu.Unlock()
		if !stopped {
			log.Printf("Flamenco Worker stopped (%v); it will be restarted", err)
		}
	}()
	log.Printf("Flamenco Worker started for %s (Blender %s)", hello.Name, w.blenderV)
	return nil
}

func (w *Worker) stopFlamenco() {
	w.mu.Lock()
	cmd, done, kill := w.cmd, w.cmdDone, w.cmdKill
	w.cmd, w.cmdDone, w.cmdKill = nil, nil, nil
	w.cmdKey = ""
	w.cmdTrust = false
	w.mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		return
	}
	// Linux/macOS: let Flamenco Worker sign off, so the Manager hands its
	// task to another computer at once.
	if runtime.GOOS != "windows" && !closed(done) {
		cmd.Process.Signal(os.Interrupt)
		select {
		case <-done:
		case <-time.After(8 * time.Second):
		}
	}
	// Then make sure nothing of it is left: worker, task runner and Blender.
	if kill != nil {
		kill()
	}
	cmd.Process.Kill()
}

func closed(ch chan struct{}) bool {
	if ch == nil {
		return true
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// currentTask reads what the task runner is doing right now, if anything.
func (w *Worker) currentTask() string {
	b, err := os.ReadFile(filepath.Join(w.p.Worker, "current-task.json"))
	if err != nil {
		return ""
	}
	var c CurrentTask
	if json.Unmarshal(b, &c) != nil || time.Since(c.Updated) > 2*time.Minute {
		return ""
	}
	return c.Label
}

func (w *Worker) device() string {
	b, _ := os.ReadFile(filepath.Join(w.p.Worker, "device.txt"))
	return strings.TrimSpace(string(b))
}

// report tells the server how this computer is doing (shown on its page).
func (w *Worker) report() {
	c, addr, token := w.serverClient()
	w.mu.Lock()
	if c == nil || time.Since(w.lastRep) < 4*time.Second {
		w.mu.Unlock()
		return
	}
	w.lastRep = time.Now()
	prog := w.prog.Snapshot()
	rep := WorkerReport{Name: w.workerName(), OS: osLabel(), AppVersion: Version, BlenderVersion: w.blenderV,
		Device: w.device(), Enabled: w.enabled(), State: w.state, Local: w.local, Trusted: w.cmdTrust && w.cmd != nil && !closed(w.cmdDone)}
	if prog.Active {
		rep.Progress = &prog
	}
	w.mu.Unlock()
	b, _ := json.Marshal(rep)
	req, _ := http.NewRequest("POST", "https://"+addr+"/rr/api/workers/report", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-RR-Token", token)
	resp, err := c.Do(req)
	if err != nil {
		return
	}
	var reply struct {
		TrustAsk string `json:"trust_ask"`
	}
	if resp.StatusCode == 200 {
		json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&reply)
	}
	resp.Body.Close()
	w.mu.Lock()
	w.trustAsk = cleanText(reply.TrustAsk, 300)
	w.mu.Unlock()
	if resp.StatusCode == http.StatusUnauthorized && w.localPair == nil {
		// The server no longer knows this computer (removed from its list).
		// Keep the pairing (the user decides), stop working for it, and say so.
		w.mu.Lock()
		w.rejected = w.hello.ServerID
		w.pair = nil
		w.mu.Unlock()
		w.stopFlamenco()
		log.Printf("the server no longer accepts this computer")
	}
}

type WorkerViewLocal struct {
	Level    string       `json:"level"`
	State    string       `json:"state"`
	Server   string       `json:"server"`
	Address  string       `json:"address"`
	Blender  string       `json:"blender"`
	Device   string       `json:"device"`
	Progress ProgressInfo `json:"progress"`
	Enabled  bool         `json:"enabled"`
	Farms    []FarmView   `json:"farms"`
	Servers  []ServerSeen `json:"servers"` // on the network, not joined
	Joining  *JoinState   `json:"joining,omitempty"`
	// TrustAsk: the server's user asks this computer to trust the farm's
	// files, for this render (shown until answered or dismissed).
	TrustAsk string `json:"trust_ask,omitempty"`
	Trusted  bool   `json:"trusted"` // this computer trusts the files of the farm it works for
}

// DismissTrustAsk hides that server's requests for 6 hours ("Not now").
func (w *Worker) DismissTrustAsk() {
	w.mu.Lock()
	w.trustNoID, w.trustNoTo = w.hello.ServerID, time.Now().Add(6*time.Hour)
	w.mu.Unlock()
}

// cleanText keeps printable characters only, at most n bytes.
func cleanText(s string, n int) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 32 && r != 127 && b.Len() < n {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func (w *Worker) View() WorkerViewLocal {
	w.mu.Lock()
	defer w.mu.Unlock()
	addr := w.addr
	if w.fixedServer != "" {
		addr = w.fixedServer
	}
	v := WorkerViewLocal{Level: w.level, State: w.state, Server: w.hello.Name, Address: addr,
		Blender: w.blenderV, Device: w.device(), Progress: w.prog.Snapshot(), Enabled: w.enabled()}
	for _, f := range w.others {
		v.Servers = append(v.Servers, ServerSeen{Name: cleanName(f.Hello.Name), Address: f.Addr, Fingerprint: f.Hello.Fingerprint, Version: cleanName(f.Hello.Version)})
	}
	if w.joining != nil {
		j := *w.joining
		v.Joining = &j
	}
	st := w.app.Settings()
	v.Trusted = w.local || st.trusts(w.hello.ServerID) || st.TrustNext
	dismissed := w.trustNoID == w.hello.ServerID && time.Now().Before(w.trustNoTo)
	if w.trustAsk != "" && !dismissed && !v.Trusted {
		_, v.TrustAsk, _ = strings.Cut(w.trustAsk, "|")
	}
	for _, p := range loadPairings(w.p) {
		v.Farms = append(v.Farms, FarmView{ServerID: p.ServerID, Name: p.Name, Since: p.Since}) // no token on the page
	}
	return v
}
