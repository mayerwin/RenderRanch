package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Flamenco does the scheduling (tasks, retries, worker health). This app
// downloads the official release, configures it and hides it behind a
// simpler page. The pinned version and checksums come from
// https://flamenco.blender.org/downloads/flamenco-3.9.3.sha256
const flamencoVersion = "3.9.3"

var flamencoSHA = map[string]string{
	"windows-amd64.zip":  "941667eca39e566961a892b84b5457b6f78a6f8acfd7ff2a3aa0dd53d82d2de0",
	"linux-amd64.tar.gz": "c3cf18daac34cbfc34e87c8aee883da351c0d31fedd498f445b815698cf504f2",
	"macos-arm64.tar.gz": "a85f66f6889932ab1bbf6d6399df2f4c758b7cb5ba1059b03b1d81f646820d60",
	"macos-amd64.tar.gz": "177a7648a5ff44f74e35388ca7719072f4896b9953c7dcfd62d10078707a59e9",
}

//go:embed internal/flamenco/render_ranch.js
var jobTypeScript []byte

func flamencoArchiveName() (string, error) {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "windows/amd64":
		return "windows-amd64.zip", nil
	case "linux/amd64":
		return "linux-amd64.tar.gz", nil
	case "darwin/arm64":
		return "macos-arm64.tar.gz", nil
	case "darwin/amd64":
		return "macos-amd64.tar.gz", nil
	}
	return "", fmt.Errorf("Flamenco has no build for %s/%s", runtime.GOOS, runtime.GOARCH)
}

// ensureFlamenco returns the folder holding flamenco-manager and flamenco-worker.
func ensureFlamenco(p *Paths, prog *Progress) (string, error) {
	dir := filepath.Join(p.Flamenco, flamencoVersion)
	wrk := filepath.Join(dir, exeName("flamenco-worker"))
	// Versions an older RenderRanch used are not needed any more.
	if entries, err := os.ReadDir(p.Flamenco); err == nil {
		for _, e := range entries {
			if e.IsDir() && e.Name() != flamencoVersion {
				os.RemoveAll(filepath.Join(p.Flamenco, e.Name()))
			}
		}
	}
	os.Remove(filepath.Join(dir, exeName("flamenco-manager"))) // the official Manager is not used any more
	if fileExists(wrk) {
		return dir, nil
	}
	name, err := flamencoArchiveName()
	if err != nil {
		return "", err
	}
	file := "flamenco-" + flamencoVersion + "-" + name
	archive := filepath.Join(p.Flamenco, file)
	if err := downloadFile("https://flamenco.blender.org/downloads/"+file, archive, flamencoSHA[name], prog, "Downloading Flamenco "+flamencoVersion); err != nil {
		return "", err
	}
	defer os.Remove(archive)
	keep := func(n string) string {
		base := path.Base(n)
		switch base {
		case exeName("flamenco-worker"), "LICENSE":
			return base
		}
		return ""
	}
	tmp := dir + ".unpacking"
	os.RemoveAll(tmp)
	if err := extractArchive(archive, tmp, keep, prog, "Unpacking Flamenco"); err != nil {
		return "", err
	}
	os.RemoveAll(dir)
	if err := os.Rename(tmp, dir); err != nil {
		return "", err
	}
	if runtime.GOOS != "windows" {
		os.Chmod(wrk, 0o755)
	}
	return dir, nil
}

// managerAsset is the name of RenderRanch's Flamenco Manager build in each release.
func managerAsset() string {
	name := "flamenco-manager-rr-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

// ensureManager returns RenderRanch's build of Flamenco Manager: the official
// source plus RenderRanch's patches (flamenco-manager/): one makes it
// refuse every request without a per-run key (another keeps a job going when
// a task fails in a two-computer farm). Only RenderRanch's proxy knows
// the key, so no other program or web page on the server can use the
// Manager's API, which can run programs and change its configuration.
// The build comes from the RenderRanch release of the same version, checked
// against that release's SHA256SUMS.txt.
func ensureManager(p *Paths, flamDir string, prog *Progress) (string, error) {
	if dev := os.Getenv("RR_MANAGER_PATH"); dev != "" && strings.Contains(Version, "dev") {
		return dev, nil // development builds: a locally built patched Manager
	}
	// One copy per RenderRanch version, checked against the hash stored when
	// it was downloaded (from the signed list): no network needed after that.
	dst := filepath.Join(flamDir, exeName("flamenco-manager-rr-"+strings.TrimPrefix(Version, "v")))
	if want, _ := os.ReadFile(dst + ".sha256"); len(want) == 64 {
		if got, err := sha256File(dst); err == nil && got == string(want) {
			return dst, nil
		}
	}
	tag := "v" + strings.TrimPrefix(Version, "v")
	sums, err := signedSums(tag)
	if err != nil {
		return "", fmt.Errorf("Flamenco Manager build: %w", err)
	}
	want := sumFor(sums, managerAsset())
	if want == "" {
		return "", fmt.Errorf("release %s has no Flamenco Manager build for this system", tag)
	}
	if got, err := sha256File(dst); err == nil && got == want {
		return dst, nil
	}
	if err := downloadFile(downloadBase+tag+"/"+managerAsset(), dst, want, prog, "Downloading Flamenco Manager"); err != nil {
		return "", err
	}
	os.Chmod(dst, 0o755)
	os.WriteFile(dst+".sha256", []byte(want), 0o644)
	// Builds for older RenderRanch versions are no longer needed.
	if olds, _ := filepath.Glob(filepath.Join(flamDir, "flamenco-manager-rr*")); olds != nil {
		for _, o := range olds {
			if o != dst && o != dst+".sha256" {
				os.Remove(o)
			}
		}
	}
	return dst, nil
}

// writeManagerConfig prepares a Flamenco Manager that only listens on this
// computer; workers reach it through the app's own port (see server.go).
func writeManagerConfig(p *Paths, managerExe string, listen string) (string, error) {
	flamencoDir := filepath.Dir(managerExe) // Flamenco looks for scripts/ next to its executable
	work := filepath.Join(p.Server, "flamenco")
	shared := filepath.Join(work, "shared-storage-unused")
	for _, d := range []string{work, shared, filepath.Join(flamencoDir, "scripts")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return "", err
		}
	}
	// The scripts folder belongs to this app: only our job type lives there.
	cleanDir(filepath.Join(flamencoDir, "scripts"))
	if err := os.WriteFile(filepath.Join(flamencoDir, "scripts", "render_ranch.js"), jobTypeScript, 0o644); err != nil {
		return "", err
	}
	// Forward slashes keep the YAML simple on every platform.
	fw := func(s string) string { return filepath.ToSlash(s) }
	cfg := fmt.Sprintf(`# Written by RenderRanch on every start; edits are overwritten.
_meta:
  version: 3
manager_name: RenderRanch
database: %q
listen: %q
autodiscoverable: false
local_manager_storage_path: %q
shared_storage_path: %q
shaman:
  enabled: false
task_timeout: 30m0s
worker_timeout: 1m0s
blocklist_threshold: 3
task_fail_after_softfail_count: 12
variables:
  blender:
    values:
      - platform: all
        value: blender
  blenderArgs:
    values:
      - platform: all
        value: -b -y
`, fw(filepath.Join(work, "flamenco-manager.sqlite")), listen, fw(filepath.Join(work, "manager-storage")), fw(shared))
	if err := os.WriteFile(filepath.Join(work, "flamenco-manager.yaml"), []byte(cfg), 0o644); err != nil {
		return "", err
	}
	return work, nil
}

// flamencoAPI is a tiny client for the Manager REST API (v3).
type flamencoAPI struct {
	base string // e.g. http://127.0.0.1:52011
	key  string // RR_MANAGER_KEY of this Manager run
	c    *http.Client
}

func newFlamencoAPI(base, key string) *flamencoAPI {
	return &flamencoAPI{base: strings.TrimRight(base, "/"), key: key, c: &http.Client{Timeout: 20 * time.Second}}
}

func (f *flamencoAPI) do(method, p string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, f.base+p, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-RR-Manager-Key", f.key)
	resp, err := f.c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &e)
		if e.Message == "" {
			e.Message = strings.TrimSpace(string(b))
		}
		return fmt.Errorf("Flamenco %s %s: HTTP %d: %s", method, p, resp.StatusCode, e.Message)
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

// taskLogTail is the last lines of a task's log.
func (f *flamencoAPI) taskLogTail(id string) string {
	req, err := http.NewRequest("GET", f.base+"/api/v3/tasks/"+id+"/logtail", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("X-RR-Manager-Key", f.key)
	resp, err := f.c.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return ""
	}
	return string(b)
}

type fJob struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Status    string         `json:"status"`
	Activity  string         `json:"activity"`
	WorkerTag string         `json:"worker_tag"`
	Settings  map[string]any `json:"settings"`
	Created   time.Time      `json:"created"`
	Updated   time.Time      `json:"updated"`
}

type fTaskSummary struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Priority int    `json:"priority"`
	Updated  string `json:"updated"`
}

type fWorker struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Version    string `json:"version"`
	Platform   string `json:"platform"`
	LastSeen   string `json:"last_seen"`
	StatusText string `json:"-"`
	Task       *struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		JobID  string `json:"job_id"`
		Status string `json:"status"`
	} `json:"task,omitempty"`
}

func (f *flamencoAPI) version() (string, error) {
	var v struct {
		Version string `json:"version"`
	}
	err := f.do("GET", "/api/v3/version", nil, &v)
	return v.Version, err
}

func (f *flamencoAPI) submitJob(name string, settings map[string]any, metadata map[string]string, workerTag string) (*fJob, error) {
	in := map[string]any{
		"name":               name,
		"type":               "render-ranch",
		"priority":           50,
		"settings":           settings,
		"metadata":           metadata,
		"submitter_platform": "manager",
	}
	if workerTag != "" {
		in["worker_tag"] = workerTag
	}
	var out fJob
	err := f.do("POST", "/api/v3/jobs", in, &out)
	return &out, err
}

func (f *flamencoAPI) job(id string) (*fJob, error) {
	var out fJob
	err := f.do("GET", "/api/v3/jobs/"+id, nil, &out)
	return &out, err
}

func (f *flamencoAPI) tasks(jobID string) ([]fTaskSummary, error) {
	var out struct {
		Tasks []fTaskSummary `json:"tasks"`
	}
	err := f.do("GET", "/api/v3/jobs/"+jobID+"/tasks", nil, &out)
	return out.Tasks, err
}

func (f *flamencoAPI) setJobStatus(id, status, reason string) error {
	return f.do("POST", "/api/v3/jobs/"+id+"/setstatus", map[string]string{"status": status, "reason": reason}, nil)
}

func (f *flamencoAPI) deleteJob(id string) error {
	return f.do("DELETE", "/api/v3/jobs/"+id, nil, nil)
}

// fBlock: a worker Flamenco no longer gives tasks of a job to (it failed
// or handed back several).
type fBlock struct {
	WorkerID   string `json:"worker_id"`
	TaskType   string `json:"task_type"`
	WorkerName string `json:"worker_name,omitempty"`
}

func (f *flamencoAPI) jobBlocklist(id string) ([]fBlock, error) {
	var out []fBlock
	err := f.do("GET", "/api/v3/jobs/"+id+"/blocklist", nil, &out)
	return out, err
}

func (f *flamencoAPI) clearJobBlocklist(id string, list []fBlock) error {
	return f.do("DELETE", "/api/v3/jobs/"+id+"/blocklist", list, nil)
}

func (f *flamencoAPI) workers() ([]fWorker, error) {
	var out struct {
		Workers []fWorker `json:"workers"`
	}
	err := f.do("GET", "/api/v3/worker-mgt/workers", nil, &out)
	return out.Workers, err
}

func (f *flamencoAPI) workerDetail(id string) (*fWorker, error) {
	var out fWorker
	err := f.do("GET", "/api/v3/worker-mgt/workers/"+id, nil, &out)
	return &out, err
}

type fTag struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

func (f *flamencoAPI) tags() ([]fTag, error) {
	var out struct {
		Tags []fTag `json:"tags"`
	}
	err := f.do("GET", "/api/v3/worker-mgt/tags", nil, &out)
	return out.Tags, err
}

func (f *flamencoAPI) createTag(t fTag) (*fTag, error) {
	var out fTag
	err := f.do("POST", "/api/v3/worker-mgt/tags", t, &out)
	return &out, err
}

func (f *flamencoAPI) setWorkerTags(workerID string, tagIDs []string) error {
	if tagIDs == nil {
		tagIDs = []string{}
	}
	return f.do("POST", "/api/v3/worker-mgt/workers/"+workerID+"/settags", map[string]any{"tag_ids": tagIDs}, nil)
}

func (f *flamencoAPI) deleteWorker(id string) error {
	return f.do("DELETE", "/api/v3/worker-mgt/workers/"+id, nil, nil)
}
