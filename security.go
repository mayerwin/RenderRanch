package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Farm security, in short:
//
//   - The server's farm port speaks TLS with a self-signed certificate. Its
//     SHA-256 fingerprint is the server's identity.
//   - A worker joins a farm once: it asks, and someone clicks Allow on the
//     server page (see below). It then pins the fingerprint and receives a
//     random token.
//   - Every later request carries the token, over TLS to the pinned
//     certificate. A device that answers discovery, takes the server's IP or
//     sits in the middle cannot talk to the worker's Flamenco Worker (which
//     runs whatever the Manager tells it), and a device without a token gets
//     nothing from the server (no .blend, no Flamenco API).

// ---------------------------------------------------------------- certificate

func loadOrCreateFarmCert(dir string) (tls.Certificate, string, error) {
	certFile := filepath.Join(dir, "farm-cert.pem")
	keyFile := filepath.Join(dir, "farm-key.pem")
	if cert, err := tls.LoadX509KeyPair(certFile, keyFile); err == nil {
		return cert, certFingerprint(cert.Certificate[0]), nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "RenderRanch farm " + hostname()},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(30, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return tls.Certificate{}, "", err
	}
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return tls.Certificate{}, "", err
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	return cert, certFingerprint(der), nil
}

func certFingerprint(der []byte) string {
	s := sha256.Sum256(der)
	return hex.EncodeToString(s[:])
}

// pinnedClient talks TLS to a server whose certificate has this fingerprint, and nothing else.
func pinnedTransport(fingerprint string) *http.Transport {
	return &http.Transport{
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true, // replaced by the pin below
			MinVersion:         tls.VersionTLS13,
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
				if len(raw) == 0 || subtle.ConstantTimeCompare([]byte(certFingerprint(raw[0])), []byte(fingerprint)) != 1 {
					return errors.New("the server's identity does not match the farm this computer joined")
				}
				// The certificate must also be correctly self-signed: then each
				// attempt at faking a matching one costs an ECDSA signature.
				c, err := x509.ParseCertificate(raw[0])
				if err != nil || c.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature) != nil {
					return errors.New("the server's certificate is not valid")
				}
				return nil
			},
		},
		Proxy:               nil,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
	}
}

var (
	transportsMu sync.Mutex
	transports   = map[string]*http.Transport{}
)

// pinnedClient reuses one connection pool per server identity (the worker
// asks every few seconds: a new pool each time would pile up connections).
func pinnedClient(fingerprint string, timeout time.Duration) *http.Client {
	transportsMu.Lock()
	tr := transports[fingerprint]
	if tr == nil && len(transports) >= 32 {
		// Many identities seen (e.g. junk discovery replies): start over.
		for k, old := range transports {
			old.CloseIdleConnections()
			delete(transports, k)
		}
	}
	if tr == nil {
		tr = pinnedTransport(fingerprint)
		tr.IdleConnTimeout = 30 * time.Second
		transports[fingerprint] = tr
	}
	transportsMu.Unlock()
	return &http.Client{Transport: tr, Timeout: timeout}
}

func isHex(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func randomToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func tokenHash(t string) string {
	s := sha256.Sum256([]byte(t))
	return hex.EncodeToString(s[:])
}

// ---------------------------------------------------------------- server side

// PairedWorker is a computer allowed to work for this server.
type PairedWorker struct {
	Name   string    `json:"name"`
	OS     string    `json:"os"`
	Since  time.Time `json:"since"`
	Local  bool      `json:"local,omitempty"`
	TokenH string    `json:"token_sha256"`
}

// Joining a farm works like Bluetooth pairing:
//   - the worker asks a server it found (a click on the worker page, or
//     "renderranch join" on Linux);
//   - the server page shows the request, and someone clicks Allow there
//     (or the server accepts it by itself: "Accept new computers
//     automatically", on by default, see mayAutoAcceptLocked);
//   - both pages show the same 6-digit code. Comparing it is optional: it
//     proves no other device on the network answered in the server's place.
//
// The code comes from the server's certificate fingerprint and two random
// values. The worker commits to its value before it sees the server's, so a
// device in the middle cannot choose values that give both sides the same
// code: it gets one guess in a million per attempt.
//
// With automatic accepting turned off, nobody joins without the Allow click,
// so a stranger on the network gets nothing (no .blend, no Flamenco API).
// Either way a worker cannot make the server run anything: the server only
// stores the frames it asked for, after checking they are images (frames.go).

// pairCode is the code both pages show while a computer asks to join.
func pairCode(fp, workerNonce, serverNonce string) string {
	s := sha256.Sum256([]byte("renderranch-pair|" + fp + "|" + workerNonce + "|" + serverNonce))
	n := binary.BigEndian.Uint32(s[:4]) % 1000000
	return fmt.Sprintf("%03d %03d", n/1000, n%1000)
}

// joinCommit is what the worker sends before revealing its nonce.
func joinCommit(nonce string) string {
	s := sha256.Sum256([]byte("renderranch-join-commit|" + nonce))
	return hex.EncodeToString(s[:])
}

// JoinRequest is a computer asking to join, shown on the server page.
type JoinRequest struct {
	ID   string    `json:"id"`
	Name string    `json:"name"`
	OS   string    `json:"os"`
	Addr string    `json:"addr"`
	Code string    `json:"code"`
	At   time.Time `json:"at"`

	net, commit, serverNonce, workerNonce string
	state                                 string // asking, allowed, refused
	token                                 string
}

const (
	joinAskTTL    = 10 * time.Minute // a request nobody answered
	joinAnswered  = 2 * time.Minute  // an answer the worker did not pick up
	joinRevealTTL = 30 * time.Second // a request whose worker never revealed its nonce
	maxRequests   = 12
	maxPerNet     = 3
)

type farmAuth struct {
	mu       sync.Mutex
	file     string
	fp       string
	workers  map[string]*PairedWorker // by token hash
	requests map[string]*JoinRequest  // by id
	perNet   map[string][]time.Time   // recent requests per address (IPv6: per /64)
	// Requests started but never finished, per address, in the last
	// joinAskTTL. Each one is a free try at matching a code shown elsewhere
	// (a device in the middle would abandon those that don't match), so the
	// page shows them next to the requests.
	abandoned map[string][]time.Time

	autoAccept func() bool     // the server setting "accept new computers automatically"
	autoTimes  []time.Time     // recent automatic accepts (capped, see reveal)
	removed    map[string]bool // names removed from the farm: they need a click to come back
}

func newFarmAuth(dir, fp string) *farmAuth {
	a := &farmAuth{file: filepath.Join(dir, "paired-workers.json"), fp: fp,
		workers: map[string]*PairedWorker{}, requests: map[string]*JoinRequest{}, perNet: map[string][]time.Time{},
		abandoned: map[string][]time.Time{}, removed: map[string]bool{}}
	if b, err := os.ReadFile(a.file); err == nil {
		var list []*PairedWorker
		if json.Unmarshal(b, &list) == nil {
			for _, w := range list {
				a.workers[w.TokenH] = w
			}
		} else {
			// Keep the damaged file for the user instead of silently forgetting every computer.
			os.Rename(a.file, a.file+".damaged-"+time.Now().Format("20060102-150405"))
			log.Printf("the list of joined computers was damaged; computers have to join again")
		}
	}
	if b, err := os.ReadFile(a.removedFile()); err == nil {
		var names []string
		json.Unmarshal(b, &names)
		for _, n := range names {
			a.removed[n] = true
		}
	}
	return a
}

// removedFile keeps the names removed or refused on the server page, so
// automatic accepting never lets them back in, even after a restart.
func (a *farmAuth) removedFile() string {
	return filepath.Join(filepath.Dir(a.file), "removed-computers.json")
}

func (a *farmAuth) saveRemovedLocked() {
	names := make([]string, 0, len(a.removed))
	for n := range a.removed {
		names = append(names, n)
	}
	sort.Strings(names)
	saveJSONPrivate(a.removedFile(), names)
}

func (a *farmAuth) saveLocked() {
	list := make([]*PairedWorker, 0, len(a.workers))
	for _, w := range a.workers {
		list = append(list, w)
	}
	saveJSONPrivate(a.file, list)
}

// check returns the paired worker for a request's token, or nil.
func (a *farmAuth) check(r *http.Request) *PairedWorker {
	t := r.Header.Get("X-RR-Token")
	if len(t) != 64 {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.workers[tokenHash(t)]
}

// localToken pairs the server's own worker without asking.
func (a *farmAuth) localToken() string {
	t := randomToken()
	a.mu.Lock()
	for h, w := range a.workers {
		if w.Local {
			delete(a.workers, h)
		}
	}
	a.workers[tokenHash(t)] = &PairedWorker{Name: hostname(), OS: osLabel(), Since: time.Now(), Local: true, TokenH: tokenHash(t)}
	a.saveLocked()
	a.mu.Unlock()
	return t
}

func netKey(ip string) string {
	p := net.ParseIP(ip)
	if p == nil {
		return ip
	}
	if p4 := p.To4(); p4 != nil {
		return p4.String()
	}
	return p.Mask(net.CIDRMask(64, 128)).String() // one IPv6 network = one requester
}

func (a *farmAuth) pruneLocked(now time.Time) {
	for id, q := range a.requests {
		ttl := joinAskTTL
		switch {
		case q.state != "asking":
			ttl = joinAnswered
		case q.workerNonce == "":
			ttl = joinRevealTTL
		}
		if now.Sub(q.At) > ttl {
			if q.workerNonce == "" {
				a.abandoned[q.net] = append(a.abandoned[q.net], q.At)
			}
			delete(a.requests, id)
		}
	}
	for k, ts := range a.abandoned {
		var keep []time.Time
		for _, t := range ts {
			if now.Sub(t) < joinAskTTL {
				keep = append(keep, t)
			}
		}
		if len(keep) == 0 {
			delete(a.abandoned, k)
		} else {
			a.abandoned[k] = keep
		}
	}
	for k, ts := range a.perNet {
		var keep []time.Time
		for _, t := range ts {
			if now.Sub(t) < time.Minute {
				keep = append(keep, t)
			}
		}
		if len(keep) == 0 {
			delete(a.perNet, k)
		} else {
			a.perNet[k] = keep
		}
	}
}

// dropLocked removes an open request; one that never got as far as the
// page counts as abandoned.
func (a *farmAuth) dropLocked(q *JoinRequest) {
	if q.workerNonce == "" {
		a.abandoned[q.net] = append(a.abandoned[q.net], q.At)
	}
	delete(a.requests, q.ID)
}

var errOldWorker = errors.New("this computer runs an older RenderRanch that joins with farm codes: update it (it updates itself, or download the latest release)")

// ask records a computer asking to join and returns the request id and the
// server's nonce. The request shows on the page once the worker reveals its
// nonce (reveal).
func (a *farmAuth) ask(name, osName, ip, commit string) (id, serverNonce string, err error) {
	if commit == "" {
		return "", "", errOldWorker
	}
	if len(commit) != 64 || !isHex(commit) {
		return "", "", errors.New("bad request")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	a.pruneLocked(now)
	key := netKey(ip)
	if len(a.perNet[key]) >= 4 {
		return "", "", errors.New("too many requests from this computer: wait a minute")
	}
	a.perNet[key] = append(a.perNet[key], now)
	// One address asking again replaces its oldest open requests, so a
	// device cannot fill the list, and a retry does not leave duplicates.
	var mine []*JoinRequest
	for _, q := range a.requests {
		if q.net == key && q.state == "asking" {
			if strings.EqualFold(q.Name, cleanName(name)) {
				a.dropLocked(q) // the same computer asking again
				continue
			}
			mine = append(mine, q)
		}
	}
	sort.Slice(mine, func(i, j int) bool { return mine[i].At.Before(mine[j].At) })
	for len(mine) >= maxPerNet {
		a.dropLocked(mine[0])
		mine = mine[1:]
	}
	open := 0
	var oldestHidden *JoinRequest
	for _, q := range a.requests {
		if q.state != "asking" {
			continue
		}
		open++
		if q.workerNonce == "" && (oldestHidden == nil || q.At.Before(oldestHidden.At)) {
			oldestHidden = q
		}
	}
	if open >= maxRequests && oldestHidden != nil {
		a.dropLocked(oldestHidden)
		open--
	}
	if open >= maxRequests {
		// Still full: make room at the expense of the address with the most
		// open requests, so one device cannot keep everyone else out.
		per := map[string][]*JoinRequest{}
		for _, q := range a.requests {
			if q.state == "asking" {
				per[q.net] = append(per[q.net], q)
			}
		}
		var top []*JoinRequest
		for _, qs := range per {
			if len(qs) > len(top) {
				top = qs
			}
		}
		if len(top) >= 2 {
			sort.Slice(top, func(i, j int) bool { return top[i].At.Before(top[j].At) })
			a.dropLocked(top[0])
			open--
		}
	}
	if open >= maxRequests {
		return "", "", errors.New("too many computers are asking to join right now: refuse the ones you don't know on the server page, or try again in a few minutes")
	}
	q := &JoinRequest{ID: randomToken()[:32], Name: cleanName(name), OS: cleanName(osName), Addr: ip, At: now,
		net: key, commit: strings.ToLower(commit), serverNonce: randomToken(), state: "asking"}
	a.requests[q.ID] = q
	return q.ID, q.serverNonce, nil
}

// reveal takes the worker's nonce, checks it against its commitment and
// makes the request visible with its code.
func (a *farmAuth) reveal(id, nonce string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneLocked(time.Now())
	q := a.requests[id]
	if q == nil {
		return errNoRequest
	}
	if q.workerNonce != "" || len(nonce) < 32 || len(nonce) > 128 || !isHex(nonce) ||
		subtle.ConstantTimeCompare([]byte(joinCommit(nonce)), []byte(q.commit)) != 1 {
		a.dropLocked(q) // counts as abandoned: it never reached the page
		return errors.New("bad request")
	}
	q.workerNonce = nonce
	q.Code = pairCode(a.fp, nonce, q.serverNonce)
	log.Printf("%s (%s) asks to join this farm, code %s", q.Name, q.Addr, q.Code)
	if a.autoAccept != nil && a.autoAccept() && a.mayAutoAcceptLocked(q) {
		a.allowLocked(q, true)
	}
	return nil
}

// mayAutoAcceptLocked: a request is accepted without a click unless its
// name is already in the farm or asked twice (it could be a device taking
// another computer's place: the user compares the codes), or many computers
// joined automatically in the last 10 minutes (a device inventing names).
func (a *farmAuth) mayAutoAcceptLocked(q *JoinRequest) bool {
	if a.removed[strings.ToLower(q.Name)] {
		return false // removed by the user: coming back takes a click
	}
	for _, w := range a.workers {
		if strings.EqualFold(w.Name, q.Name) { // the server's own name too
			return false
		}
	}
	for _, o := range a.requests {
		if o != q && o.state == "asking" && strings.EqualFold(o.Name, q.Name) {
			return false
		}
	}
	now := time.Now()
	var keep []time.Time
	for _, t := range a.autoTimes {
		if now.Sub(t) < 10*time.Minute {
			keep = append(keep, t)
		}
	}
	a.autoTimes = keep
	return len(keep) < 5
}

var errNoRequest = errors.New("this request expired or the server restarted: ask again")

// wait tells the worker how its request stands, and hands over its token
// once (the nonce proves it is the computer that asked).
func (a *farmAuth) wait(id, nonce string) (state, token string, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneLocked(time.Now())
	q := a.requests[id]
	if q == nil {
		return "", "", errNoRequest
	}
	if q.workerNonce == "" || subtle.ConstantTimeCompare([]byte(nonce), []byte(q.workerNonce)) != 1 {
		return "", "", errors.New("bad request")
	}
	// An answer stays readable until joinAnswered runs out: if the reply is
	// lost, the worker asks again and still gets its token.
	return q.state, q.token, nil
}

// cancel: the worker stopped asking (only the computer that asked can).
func (a *farmAuth) cancel(id, nonce string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	q := a.requests[id]
	if q != nil && q.state == "asking" && q.workerNonce != "" && subtle.ConstantTimeCompare([]byte(nonce), []byte(q.workerNonce)) == 1 {
		// Counted like an unfinished request: cancelling right after seeing
		// the code is also a way to try codes until one matches.
		a.abandoned[q.net] = append(a.abandoned[q.net], q.At)
		delete(a.requests, id)
	}
}

// decide is the Allow or Refuse click on the server page.
func (a *farmAuth) decide(id string, allow bool) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	a.pruneLocked(now)
	q := a.requests[id]
	if q == nil || q.workerNonce == "" || q.state != "asking" {
		return "", errors.New("this request is no longer open")
	}
	if !allow {
		q.At = now // the worker has joinAnswered to pick up the answer
		q.state = "refused"
		a.removed[strings.ToLower(q.Name)] = true // coming back takes a click
		a.saveRemovedLocked()
		log.Printf("refused %s (%s)", q.Name, q.Addr)
		return q.Name, nil
	}
	for _, w := range a.workers {
		if w.Local && strings.EqualFold(w.Name, q.Name) {
			return "", errors.New("this computer (the server) has that name: rename the other computer, then let it ask again")
		}
	}
	a.allowLocked(q, false)
	return q.Name, nil
}

// allowLocked pairs the computer of an open request.
func (a *farmAuth) allowLocked(q *JoinRequest, auto bool) {
	now := time.Now()
	q.At = now // the worker has joinAnswered to pick up the answer
	token := randomToken()
	for h, w := range a.workers { // the same computer joining again replaces itself
		if !w.Local && strings.EqualFold(w.Name, q.Name) {
			delete(a.workers, h)
		}
	}
	if a.removed[strings.ToLower(q.Name)] {
		delete(a.removed, strings.ToLower(q.Name))
		a.saveRemovedLocked()
	}
	a.workers[tokenHash(token)] = &PairedWorker{Name: q.Name, OS: q.OS, Since: now, TokenH: tokenHash(token)}
	a.saveLocked()
	q.state, q.token = "allowed", token
	if auto {
		a.autoTimes = append(a.autoTimes, now)
		log.Printf("%s (%s) joined this farm (accepted automatically)", q.Name, q.Addr)
	} else {
		log.Printf("allowed %s (%s) to join this farm", q.Name, q.Addr)
	}
}

// JoinWarning: an address that started join requests and never finished them.
type JoinWarning struct {
	Addr  string `json:"addr"`
	Count int    `json:"count"`
}

// pending lists the requests waiting for a click on the server page, and
// the addresses with unfinished requests.
func (a *farmAuth) pending() ([]JoinRequest, []JoinWarning) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneLocked(time.Now())
	var out []JoinRequest
	for _, q := range a.requests {
		if q.state == "asking" && q.workerNonce != "" {
			out = append(out, JoinRequest{ID: q.ID, Name: q.Name, OS: q.OS, Addr: q.Addr, Code: q.Code, At: q.At})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	var warn []JoinWarning
	for k, ts := range a.abandoned {
		if len(ts) >= 2 { // one can be a closed window or a dropped connection
			warn = append(warn, JoinWarning{Addr: k, Count: len(ts)})
		}
	}
	sort.Slice(warn, func(i, j int) bool { return warn[i].Addr < warn[j].Addr })
	return out, warn
}

// cleanName keeps names short and printable (they are shown on pages).
func cleanName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 32 && r != 127 && b.Len() < 60 {
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		out = "computer"
	}
	return out
}

// forget removes a computer from the farm and returns its name.
func (a *farmAuth) forget(tokenH string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := a.workers[tokenH]
	if w == nil {
		return ""
	}
	delete(a.workers, tokenH)
	a.saveLocked()
	a.removed[strings.ToLower(w.Name)] = true
	a.saveRemovedLocked()
	return w.Name
}

func (a *farmAuth) paired() []PairedWorker {
	a.mu.Lock()
	defer a.mu.Unlock()
	var w []PairedWorker
	for _, x := range a.workers {
		w = append(w, *x)
	}
	return w
}

// farmHostOK: the farm port is reached by IP address (or this computer's
// name). A web page that points its own domain at this IP (DNS rebinding)
// sends its domain as Host and is refused.
func farmHostOK(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	if net.ParseIP(host) != nil {
		return true
	}
	hn := strings.ToLower(hostname())
	return host == "localhost" || host == hn || host == hn+".local"
}
