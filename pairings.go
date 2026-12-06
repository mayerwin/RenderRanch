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
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Pairing is a farm this computer joined: the server's identity and the
// token it gave us. Stored in <data>/worker/farms.json, readable by this
// account only, and never sent to the page.
type Pairing struct {
	ServerID    string    `json:"server_id"`
	Name        string    `json:"name"`
	Fingerprint string    `json:"fingerprint"`
	Token       string    `json:"token"`
	Since       time.Time `json:"since"`
	LastAddr    string    `json:"last_addr,omitempty"` // where it answered last
}

// FarmView is what the page sees of a pairing (never the token).
type FarmView struct {
	ServerID string    `json:"server_id"`
	Name     string    `json:"name"`
	Since    time.Time `json:"since"`
}

var pairMu sync.Mutex

func pairingsFile(p *Paths) string { return filepath.Join(p.Worker, "farms.json") }

func loadPairings(p *Paths) []Pairing {
	pairMu.Lock()
	defer pairMu.Unlock()
	var list []Pairing
	if b, err := os.ReadFile(pairingsFile(p)); err == nil {
		json.Unmarshal(b, &list)
	}
	return list
}

func savePairing(p *Paths, np Pairing) error {
	pairMu.Lock()
	defer pairMu.Unlock()
	var list []Pairing
	if b, err := os.ReadFile(pairingsFile(p)); err == nil {
		json.Unmarshal(b, &list)
	}
	var keep []Pairing
	for _, x := range list {
		if x.ServerID != np.ServerID {
			keep = append(keep, x)
		}
	}
	return saveJSONPrivate(pairingsFile(p), append(keep, np))
}

func forgetPairing(p *Paths, serverID string) {
	pairMu.Lock()
	defer pairMu.Unlock()
	var list, keep []Pairing
	if b, err := os.ReadFile(pairingsFile(p)); err == nil {
		json.Unmarshal(b, &list)
	}
	for _, x := range list {
		if x.ServerID != serverID {
			keep = append(keep, x)
		}
	}
	saveJSONPrivate(pairingsFile(p), keep)
}

// farmPost sends a join step to a server, over TLS pinned to the
// fingerprint it announced, and decodes the JSON answer.
func farmPost(addr, fp, path string, in, out any) (int, error) {
	body, _ := json.Marshal(in)
	resp, err := pinnedClient(fp, 15*time.Second).Post("https://"+addr+path, "application/json", bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("cannot reach the server: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, fmt.Errorf("the server refused: %s", strings.TrimSpace(string(raw)))
	}
	if json.Unmarshal(raw, out) != nil {
		return resp.StatusCode, errors.New("unexpected answer from the server")
	}
	return resp.StatusCode, nil
}

// askToJoin asks the server f to accept this computer and waits for the
// Allow click on its page (see security.go). onCode receives the code both
// pages show. It stops when the server answers, after joinAskTTL, or when
// cancel closes.
func askToJoin(p *Paths, f Found, onCode func(string), cancel <-chan struct{}) (string, error) {
	fp := f.Hello.Fingerprint
	if len(fp) != 64 || !isHex(fp) || !isHex(f.Hello.ServerID) {
		return "", errors.New("unexpected server identity")
	}
	nonce := randomToken()
	var asked struct {
		ID          string `json:"id"`
		ServerNonce string `json:"server_nonce"`
	}
	_, err := farmPost(f.Addr, fp, "/rr/api/join", map[string]string{"name": hostname(), "os": osLabel(), "commit": joinCommit(nonce)}, &asked)
	if err != nil {
		if strings.Contains(err.Error(), "no farm code is active") || strings.Contains(err.Error(), "bad request") {
			return "", fmt.Errorf("the server runs RenderRanch %s, which joins with farm codes: update it (it updates itself, or download the latest release)", cleanName(f.Hello.Version))
		}
		return "", err
	}
	if len(asked.ID) != 32 || !isHex(asked.ID) || len(asked.ServerNonce) != 64 || !isHex(asked.ServerNonce) {
		return "", errors.New("unexpected answer from the server")
	}
	var ok struct {
		OK bool `json:"ok"`
	}
	if _, err := farmPost(f.Addr, fp, "/rr/api/join/reveal", map[string]string{"id": asked.ID, "nonce": nonce}, &ok); err != nil {
		return "", err
	}
	select {
	case <-cancel: // cancelled while asking: take the request off the server page
		farmPost(f.Addr, fp, "/rr/api/join/cancel", map[string]string{"id": asked.ID, "nonce": nonce}, &ok)
		return "", errJoinCancelled
	default:
	}
	// Computed here, from what this computer saw: never taken from the server.
	onCode(pairCode(fp, nonce, asked.ServerNonce))
	deadline := time.Now().Add(joinAskTTL)
	for time.Now().Before(deadline) {
		select {
		case <-cancel:
			// Take the request off the server page (best effort).
			farmPost(f.Addr, fp, "/rr/api/join/cancel", map[string]string{"id": asked.ID, "nonce": nonce}, &ok)
			return "", errJoinCancelled
		case <-time.After(1500 * time.Millisecond):
		}
		var st struct {
			State string `json:"state"`
			Token string `json:"token"`
		}
		code, err := farmPost(f.Addr, fp, "/rr/api/join/wait", map[string]string{"id": asked.ID, "nonce": nonce}, &st)
		if err != nil {
			if code == http.StatusNotFound || code == http.StatusForbidden {
				return "", err
			}
			continue // the server may be busy or restarting: keep waiting
		}
		switch st.State {
		case "asking":
			continue
		case "refused":
			return "", fmt.Errorf("%s refused this computer", cleanName(f.Hello.Name))
		case "allowed":
			if len(st.Token) != 64 || !isHex(st.Token) {
				return "", errors.New("unexpected answer from the server")
			}
			select {
			case <-cancel: // cancelled while the answer was on its way
				return "", errJoinCancelled
			default:
			}
			pr := Pairing{ServerID: f.Hello.ServerID, Name: cleanName(f.Hello.Name), Fingerprint: fp, Token: st.Token, Since: time.Now(), LastAddr: f.Addr}
			if err := savePairing(p, pr); err != nil {
				return "", err
			}
			log.Printf("joined the farm of %s", pr.Name)
			return pr.Name, nil
		default:
			return "", errors.New("unexpected answer from the server")
		}
	}
	return "", errors.New("nobody clicked Allow on the server in time: ask again")
}

var errJoinCancelled = errors.New("cancelled")

// findJoinable lists the servers this computer could ask to join: the one
// at manualAddr (typed by hand) first, then those that answer discovery.
func findJoinable(manualAddr string) []Found {
	var res []Found
	seen := map[string]bool{}
	if a := strings.TrimSpace(manualAddr); a != "" {
		if !strings.Contains(a, ":") {
			a = fmt.Sprintf("%s:%d", a, farmPort)
		}
		if h, err := probeServer(a); err == nil {
			res = append(res, Found{Addr: a, Hello: h})
			seen[h.Fingerprint] = true
		}
	}
	for _, f := range discoverServers(3 * time.Second) {
		if !seen[f.Hello.Fingerprint] {
			seen[f.Hello.Fingerprint] = true
			res = append(res, f)
		}
	}
	return res
}

// runJoinCommand: "renderranch join [--server ADDR] [--name NAME] [--data DIR]",
// used on headless Linux workers: it asks the server to accept this
// computer and waits until someone clicks Allow on the server page.
func runJoinCommand(args []string) int {
	var data, server string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--data":
			if i+1 < len(args) {
				data = args[i+1]
				i++
			}
		case "--name":
			if i+1 < len(args) {
				computerName = args[i+1]
				i++
			}
		case "--server":
			if i+1 < len(args) {
				server = args[i+1]
				i++
			}
		default:
			fmt.Println("usage: renderranch join [--server ADDRESS] [--name NAME] [--data DIR]")
			fmt.Println("(farm codes are gone: the server page asks to Allow this computer instead)")
			return 2
		}
	}
	p, err := newPaths(data)
	if err != nil {
		fmt.Println("error:", err)
		return 1
	}
	var found []Found
	if server != "" {
		// Only the server at that address: never another one found by discovery.
		a := server
		if !strings.Contains(a, ":") {
			a = fmt.Sprintf("%s:%d", a, farmPort)
		}
		h, err := probeServer(a)
		if err != nil {
			fmt.Printf("error: no RenderRanch server answered at %s: %v\n", a, err)
			return 1
		}
		found = []Found{{Addr: a, Hello: h}}
	} else {
		found = findJoinable("")
	}
	switch {
	case len(found) == 0:
		if m := versionMismatch(); m != "" {
			fmt.Println("error:", m)
		} else {
			fmt.Println("error: no RenderRanch server answered. Open the app on the server computer (role Server), or give its address with --server.")
		}
		return 1
	case len(found) > 1:
		fmt.Println("Several servers answered; choose one with --server ADDRESS:")
		for _, f := range found {
			fmt.Printf("  %s  %s\n", f.Addr, cleanName(f.Hello.Name))
		}
		return 1
	}
	f := found[0]
	name, err := askToJoin(p, f, func(code string) {
		fmt.Printf("Asking %q (%s) to accept this computer as %q.\n", cleanName(f.Hello.Name), f.Addr, hostname())
		fmt.Printf("On the server's page, click Allow. Optional check: it shows the code %s.\n", code)
		fmt.Println("Waiting (up to 10 minutes)...")
	}, nil)
	if err != nil {
		fmt.Println("error:", err)
		return 1
	}
	fmt.Println("Joined the farm of", name)
	return 0
}
