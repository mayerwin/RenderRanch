package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

// runGate answers one HTTP request on stdin/stdout, for a systemd socket with
// Accept=yes. It turns the worker's systemd service on or off, so that "off"
// means no RenderRanch process at all: only systemd keeps the port open.
//
//	GET  /api/worker                  -> {"enabled": true, "status": "...", "detail": "..."}
//	POST /api/worker {"enabled":false} -> stops the service (and Blender with it)
func runGate(args []string) int {
	fs := flag.NewFlagSet("gate", flag.ContinueOnError)
	unit := fs.String("unit", "renderranch.service", "systemd unit to start and stop")
	local := fs.String("local", "127.0.0.1:47809", "the worker's own control page, for status details")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	br := bufio.NewReader(io.LimitReader(os.Stdin, 64<<10))
	req, err := http.ReadRequest(br)
	if err != nil {
		return 1
	}
	code, body := gateHandle(req, *unit, *local)
	b, _ := json.Marshal(body)
	resp := &http.Response{StatusCode: code, ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{},
		Body: io.NopCloser(bytes.NewReader(b)), ContentLength: int64(len(b)), Close: true}
	resp.Header.Set("Content-Type", "application/json")
	resp.Write(os.Stdout)
	return 0
}

func gateHandle(req *http.Request, unit, local string) (int, map[string]any) {
	if req.URL.Path != "/api/worker" {
		return 404, map[string]any{"error": "use /api/worker"}
	}
	// Web pages: a browser always sends Origin on a cross-site POST, and a
	// page cannot send JSON without asking first (CORS preflight, refused).
	// Home Assistant and curl send neither.
	if req.Header.Get("Origin") != "" {
		return 403, map[string]any{"error": "browsers are not allowed"}
	}
	if req.Method == "POST" && !strings.HasPrefix(strings.ToLower(req.Header.Get("Content-Type")), "application/json") {
		return 415, map[string]any{"error": "send Content-Type: application/json"}
	}
	switch req.Method {
	case "GET":
	case "POST":
		var in struct {
			Enabled *bool `json:"enabled"`
		}
		if err := json.NewDecoder(io.LimitReader(req.Body, 4096)).Decode(&in); err != nil || in.Enabled == nil {
			return 400, map[string]any{"error": `send {"enabled": true} or {"enabled": false}`}
		}
		action := "stop"
		if *in.Enabled {
			action = "start"
		}
		// --no-block: answer at once; systemd finishes the start/stop.
		if out, err := systemctl(action, "--no-block", unit); err != nil {
			return 500, map[string]any{"error": strings.TrimSpace(out)}
		}
		time.Sleep(300 * time.Millisecond)
	default:
		return 405, map[string]any{"error": "GET or POST"}
	}
	state, _ := systemctl("is-active", unit)
	state = strings.TrimSpace(state)
	on := state == "active" || state == "activating" || state == "reloading"
	res := map[string]any{"enabled": on, "service": state}
	if state == "active" {
		var w map[string]any
		if getJSON("http://"+local+"/api/worker", &w, 2*time.Second) == nil {
			res["status"], res["detail"] = w["status"], w["detail"]
		}
	} else if !on {
		res["status"], res["detail"] = "off", "Service stopped: nothing is running."
	}
	return 200, res
}

func systemctl(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
	if err != nil && args[0] != "is-active" {
		return fmt.Sprintf("%s: %s", err, out), err
	}
	return string(out), nil
}
