package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// relay is the worker's only way to the server. Flamenco Worker and the task
// runner talk plain HTTP to it on 127.0.0.1; it forwards over TLS, checks
// the server's certificate against the pinned fingerprint and adds the
// farm token. So Flamenco Worker (which runs what the Manager tells it) can
// only ever be driven by the paired server.
type relay struct {
	mu    sync.Mutex
	addr  string // server host:port
	fp    string
	token string
	port  int
	srv   *http.Server
	tr    *http.Transport
}

func newRelay() (*relay, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	r := &relay{port: ln.Addr().(*net.TCPAddr).Port}
	r.srv = &http.Server{Handler: http.HandlerFunc(r.serve), ReadHeaderTimeout: 30 * time.Second}
	go r.srv.Serve(ln)
	return r, nil
}

func (r *relay) URL() string { return "http://127.0.0.1:" + strconv.Itoa(r.port) }

func (r *relay) set(addr, fp, token string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fp != fp || r.tr == nil {
		if r.tr != nil {
			r.tr.CloseIdleConnections()
		}
		r.tr = pinnedTransport(fp)
	}
	r.addr, r.fp, r.token = addr, fp, token
}

func (r *relay) close() {
	if r.srv != nil {
		r.srv.Close()
	}
}

var (
	frameSpecRe = regexp.MustCompile(`^[0-9]+(-[0-9]+)?(,[0-9]+(-[0-9]+)?)*$`)
	jobIDRe     = regexp.MustCompile(`^[0-9a-f]{8,64}$`)
)

// checkAssignedTask is a second lock: even the paired server's Manager may
// only hand out "rr-task render <job> <frames>" or "rr-task finish <job>".
// Flamenco Worker would otherwise run any program a Manager names.
func checkAssignedTask(resp *http.Response) error {
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if err != nil {
		return err
	}
	var task struct {
		Commands []struct {
			Name       string         `json:"name"`
			Parameters map[string]any `json:"parameters"`
		} `json:"commands"`
	}
	ok := json.Unmarshal(body, &task) == nil && len(task.Commands) > 0
	for _, c := range task.Commands {
		if !ok {
			break
		}
		exe, _ := c.Parameters["exe"].(string)
		raw, _ := c.Parameters["args"].([]any)
		var args []string
		for _, a := range raw {
			if s, isStr := a.(string); isStr {
				args = append(args, s)
			}
		}
		ok = c.Name == "exec" && exe == "rr-task" && len(args) == len(raw) && len(c.Parameters) == 2 &&
			((len(args) == 3 && args[0] == "render" && jobIDRe.MatchString(args[1]) && frameSpecRe.MatchString(args[2])) ||
				(len(args) == 2 && args[0] == "finish" && jobIDRe.MatchString(args[1])))
	}
	if !ok {
		log.Printf("relay: refused a task that is not a RenderRanch render task")
		return errors.New("task refused")
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return nil
}

// relayPathOK: what Flamenco Worker and the task runner need, nothing more.
func relayPathOK(p string) bool {
	return p == "/api/v3/version" || strings.HasPrefix(p, "/api/v3/worker/") || strings.HasPrefix(p, "/rr/api/jobs/")
}

func (r *relay) serve(w http.ResponseWriter, req *http.Request) {
	// Only programs on this computer, addressing it by IP: a web page using
	// DNS rebinding sends its own domain as Host and is refused.
	if req.Host != "127.0.0.1:"+strconv.Itoa(r.port) || !isLoopbackRequest(req) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if !relayPathOK(req.URL.Path) || strings.Contains(req.URL.Path, "..") {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	// A browser always sends Origin on cross-site POST/PUT, and a Mozilla
	// User-Agent on everything; Flamenco Worker and rr-task send neither.
	if req.Header.Get("Origin") != "" || strings.Contains(req.Header.Get("User-Agent"), "Mozilla") {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	r.mu.Lock()
	addr, token, tr := r.addr, r.token, r.tr
	r.mu.Unlock()
	if addr == "" {
		http.Error(w, "not connected to the server", http.StatusBadGateway)
		return
	}
	target := &url.URL{Scheme: "https", Host: addr}
	p := httputil.NewSingleHostReverseProxy(target)
	p.Transport = tr
	inner := p.Director
	p.Director = func(out *http.Request) {
		inner(out)
		out.Host = addr
		out.Header.Set("X-RR-Token", token)
	}
	if req.URL.Path == "/api/v3/worker/task" {
		p.ModifyResponse = checkAssignedTask
	}
	p.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		http.Error(w, "server not reachable: "+err.Error(), http.StatusBadGateway)
	}
	p.ServeHTTP(w, req)
}
