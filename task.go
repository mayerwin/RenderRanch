package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// TaskSpec is what a worker needs to render frames of a job.
type TaskSpec struct {
	JobID          string        `json:"job_id"`
	Name           string        `json:"name"`
	SHA            string        `json:"sha"`
	Size           int64         `json:"size"`
	BlenderVersion string        `json:"blender_version"`
	Ext            string        `json:"ext"`
	Digits         int           `json:"digits"`
	Options        RenderOptions `json:"options"`
}

// RenderOptions are passed to setup_render.py.
type RenderOptions struct {
	ResolutionPercentage int  `json:"resolution_percentage"`
	Samples              int  `json:"samples"`
	UseGPU               bool `json:"use_gpu"`
	ForcePNG             bool `json:"force_png"`
	// ReadPaths: files outside the .blend it reads; a computer that cannot
	// read one hands the frames back rather than render without it.
	ReadPaths  []string `json:"read_paths,omitempty"`
	NeedsTrust bool     `json:"needs_trust"` // only computers that trust the farm's files render it
	// VideoPNG: the frames are not PNG but a video is wanted, so each frame
	// also goes up as a PNG copy made here; the server builds the video from
	// those (rewritten by Go) and never parses a worker's EXR, TIFF, JPEG...
	VideoPNG bool `json:"video_png,omitempty"`
	// Addons: turned on before the .blend opens (addons_enable.py), the
	// same on every computer; AddonsSHA: those not part of Blender, packed
	// by the server (fetched once per worker).
	Addons    []string `json:"addons"`
	AddonsSHA string   `json:"addons_sha,omitempty"`
	// DenoiseMode "match": only a computer that denoises like the server's
	// (DenoiseClass) renders; "cpu": OpenImageDenoise on the CPU everywhere.
	DenoiseMode  string       `json:"denoise_mode,omitempty"`
	DenoiseClass string       `json:"denoise_class,omitempty"`
	Denoise      *DenoiseInfo `json:"denoise,omitempty"`
	OSL          bool         `json:"osl,omitempty"`
}

// CurrentTask is written by the task runner so the worker page can say what it does.
type CurrentTask struct {
	Label   string    `json:"label"`
	Updated time.Time `json:"updated"`
}

// runTask is started by Flamenco Worker ("rr-task render <job> <frames>").
// Everything it prints ends up in the task log of the Flamenco dashboard.
func runTask(args []string) int {
	if len(args) < 2 {
		fmt.Println("usage: rr-task render <job> <frames> | finish <job>")
		return 2
	}
	server := strings.TrimRight(os.Getenv("RR_SERVER"), "/")
	if server == "" {
		fmt.Println("RR_SERVER is not set: this command is run by the app's Flamenco Worker only")
		return 2
	}
	switch args[0] {
	case "render":
		if len(args) < 3 {
			return 2
		}
		if err := taskRender(server, args[1], args[2]); err != nil {
			fmt.Println("ERROR:", err)
			return 1
		}
		return 0
	case "finish":
		if err := taskFinish(server, args[1]); err != nil {
			fmt.Println("ERROR:", err)
			return 1
		}
		return 0
	}
	fmt.Println("unknown task", args[0])
	return 2
}

// parseFrames reads Flamenco chunks like "1-5" or "1,3,5-7".
func parseFrames(spec string) ([]int, error) {
	var res []int
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if i := strings.Index(part[1:], "-"); i >= 0 {
			a, err1 := strconv.Atoi(part[:i+1])
			b, err2 := strconv.Atoi(part[i+2:])
			if err1 != nil || err2 != nil || b < a {
				return nil, fmt.Errorf("bad frame range %q", part)
			}
			for f := a; f <= b; f++ {
				res = append(res, f)
			}
			continue
		}
		f, err := strconv.Atoi(part)
		if err != nil {
			return nil, fmt.Errorf("bad frame %q", part)
		}
		res = append(res, f)
	}
	return res, nil
}

func blenderFrameArg(frames []int) string {
	// framesToSpec gives "1-3,7"; Blender wants "1..3,7".
	return strings.ReplaceAll(framesToSpec(frames), "-", "..")
}

var savedRe = regexp.MustCompile(`Saved: '(.+)'`)
var frameNumRe = regexp.MustCompile(`frame_(-?\d+)\.[A-Za-z0-9]+$`)

func taskRender(server, jobID, chunk string) error {
	p, err := newPaths(os.Getenv("RR_DATA"))
	if err != nil {
		return err
	}
	if !isHex(jobID) {
		return fmt.Errorf("bad job id")
	}
	frames, err := parseFrames(chunk)
	if err != nil {
		return err
	}
	var spec TaskSpec
	var err2 error
	for try := 0; try < 40; try++ { // up to about 4 minutes while the server measures its computer (503)
		if err2 = getJSON(server+"/rr/api/jobs/"+jobID+"/spec", &spec, 30*time.Second); err2 == nil || !strings.Contains(err2.Error(), "HTTP 503") {
			break
		}
		time.Sleep(6 * time.Second)
	}
	if err := err2; err != nil {
		return fmt.Errorf("cannot get the job from the server: %w", err)
	}
	blender := os.Getenv("RR_BLENDER")
	if blender == "" {
		return fmt.Errorf("RR_BLENDER is not set")
	}
	// The worker app picked this Blender for the server's exact version.
	// A render keeps the version it started with: a computer that has
	// another one hands the task back (it gets the right one first).
	if v := os.Getenv("RR_BLENDER_VERSION"); v != "" && spec.BlenderVersion != "" && v != spec.BlenderVersion {
		return fmt.Errorf("this render uses Blender %s and this computer has %s ready: it gets %s first", spec.BlenderVersion, v, spec.BlenderVersion)
	}

	label := blendStem(spec.Name) + ": " + taskLabel("render-"+chunk, "")
	writeCurrent := func() {
		b, _ := json.Marshal(CurrentTask{Label: label, Updated: time.Now()})
		os.WriteFile(filepath.Join(p.Worker, "current-task.json"), b, 0o644)
	}
	writeCurrent()
	defer os.Remove(filepath.Join(p.Worker, "current-task.json"))

	blend, err := cachedBlend(p, server, spec)
	if err != nil {
		return err
	}

	// Denoising like the server's computer ("match"): a computer that
	// denoises on another device hands the frames back before rendering.
	if spec.Options.DenoiseMode == "match" && spec.Options.DenoiseClass != "" && spec.Options.DenoiseClass != "none" {
		if spec.Options.DenoiseClass == "?" {
			fmt.Println("RR_ERROR how the server's computer denoises could not be measured: cancel this render and start it again with another Denoising choice")
			return errors.New("handed back: the server's computer could not be measured")
		}
		mine := denoiseClass(myDevices(p), spec.Options.Denoise, spec.Options.UseGPU && os.Getenv("RR_GPU") != "0", spec.Options.OSL)
		if mine != spec.Options.DenoiseClass {
			if mine == "" {
				mine = "a device that could not be measured"
			}
			fmt.Printf("RR_ERROR this computer denoises with %s, the server's computer with %s: the computers that denoise the same way render these frames\n", mine, spec.Options.DenoiseClass)
			return fmt.Errorf("handed back: this computer denoises with %s, the server's computer with %s", mine, spec.Options.DenoiseClass)
		}
	}

	addonsDir, err := jobAddons(p, server, spec)
	if err != nil {
		return err
	}

	out, err := os.MkdirTemp(p.Tmp, "frames-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(out)

	scripts, err := writeScripts(p)
	if err != nil {
		return err
	}
	opts := spec.Options
	opts.UseGPU = opts.UseGPU && os.Getenv("RR_GPU") != "0"
	missing, blenderFailed, err := renderFrames(p, server, jobID, spec, blend, out, scripts, addonsDir, frames, opts, writeCurrent, label)
	sameOnCPU := spec.Options.DenoiseMode != "match" || spec.Options.DenoiseClass == "" || spec.Options.DenoiseClass == "none" ||
		denoiseClass(myDevices(p), spec.Options.Denoise, false, spec.Options.OSL) == spec.Options.DenoiseClass
	if err != nil && blenderFailed && opts.UseGPU && len(missing) > 0 && sameOnCPU {
		// Blender failed on the GPU (driver, memory): render what is left on
		// the CPU. Frames that were only not sent are not rendered again.
		fmt.Println("The GPU could not render these frames; trying again on the CPU.")
		os.WriteFile(filepath.Join(p.Worker, "device.txt"), []byte("CPU (the GPU failed)"), 0o644)
		opts.UseGPU = false
		_, _, err = renderFrames(p, server, jobID, spec, blend, out, scripts, addonsDir, missing, opts, writeCurrent, label)
	}
	return err
}

// renderFrames runs Blender once for these frames and uploads each one as it
// is saved. It returns the frames that did not reach the server, and whether
// Blender itself failed (rather than only the upload).
func renderFrames(p *Paths, server, jobID string, spec TaskSpec, blend, out, scripts, addonsDir string, frames []int,
	opts RenderOptions, writeCurrent func(), label string) ([]int, bool, error) {
	blender := os.Getenv("RR_BLENDER")
	optJSON, _ := json.Marshal(opts)
	digits := spec.Digits
	if digits < 1 {
		digits = 5
	}
	pattern := filepath.Join(out, "frame_"+strings.Repeat("#", digits))
	// Python inside the .blend (scripted drivers, auto-run scripts) runs only
	// when this computer allows it ("Trust this farm's files", or the
	// server's own worker): a file from another computer must not be able to
	// run programs here. setup_render.py is ours and runs either way.
	autoexec := "--disable-autoexec"
	if os.Getenv("RR_TRUST_BLEND") == "1" {
		autoexec = "--enable-autoexec"
	}
	// Blender's factory settings with exactly the server's add-ons (turned
	// on before the file opens, as at Blender's start): this computer's own
	// preferences, add-ons and startup scripts play no part.
	args := []string{"-b", "--factory-startup"}
	if os.Getenv("RR_LOCAL") == "1" {
		// The server's own computer: its Blender as you use it (preferences,
		// script folders, extension repositories), as a render there would.
		args = []string{"-b"}
	}
	args = append(args, autoexec, "--python", filepath.Join(scripts, "addons_enable.py"),
		blend, "--python", filepath.Join(scripts, "setup_render.py"), "-o", pattern, "-f", blenderFrameArg(frames))
	cmd := exec.Command(blender, args...)
	cmd.Env = append(os.Environ(), "RR_RENDER_OPTS="+string(optJSON))
	if os.Getenv("RR_LOCAL") != "1" {
		// Another computer: only the add-ons the server sent. The server's
		// own computer keeps its add-on folders (where they all are).
		cmd.Env = append(cmd.Env, "BLENDER_USER_SCRIPTS="+filepath.Join(addonsDir, "scripts"), "BLENDER_USER_EXTENSIONS="+filepath.Join(addonsDir, "extensions"))
	}
	hideWindow(cmd)
	dieWithParent(cmd)
	if os.Getenv("RR_LOWPRIO") == "1" {
		lowPriority(cmd)
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return frames, true, err
	}
	cmd.Stderr = cmd.Stdout
	fmt.Printf("Rendering %s on %s with Blender %s\n", label, os.Getenv("RR_WORKER"), spec.BlenderVersion)
	if err := cmd.Start(); err != nil {
		return frames, true, fmt.Errorf("cannot start Blender: %w", err)
	}
	attachKillOnClose(cmd.Process.Pid)

	// Upload each frame as soon as Blender saves it (and its PNG copy for
	// the video, when the job wants one).
	uploads := make(chan string, 2*len(frames)+4)
	var upErr error
	uploaded := map[int]bool{}
	twins := map[int]bool{}
	files := map[string]bool{} // every file Blender saved (frames and copies)
	twinDir := filepath.Join(out, "png")
	var wg sync.WaitGroup
	var umu sync.Mutex
	wg.Add(1)
	go func() {
		defer wg.Done()
		for f := range uploads {
			m := frameNumRe.FindStringSubmatch(f)
			if m == nil {
				continue
			}
			n, _ := strconv.Atoi(m[1])
			twin := filepath.Clean(filepath.Dir(f)) == filepath.Clean(twinDir)
			umu.Lock()
			files[f] = true
			umu.Unlock()
			if err := uploadFrame(server, jobID, n, f, twin); err != nil {
				umu.Lock()
				upErr = err
				umu.Unlock()
				continue
			}
			umu.Lock()
			if twin {
				twins[n] = true
			} else {
				uploaded[n] = true
				fmt.Printf("Frame %d sent to the server\n", n)
			}
			umu.Unlock()
		}
	}()

	stopBeat := make(chan struct{})
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stopBeat:
				return
			case <-t.C:
				writeCurrent()
			}
		}
	}()

	refused := false
	sc := bufio.NewScanner(pipe)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := sc.Text()
		fmt.Println(line)
		if m := savedRe.FindStringSubmatch(line); m != nil && filepath.Clean(filepath.Dir(m[1])) == filepath.Clean(out) {
			// Only frames Blender wrote into this task's folder: the .blend
			// can make Blender print other "Saved:" paths.
			uploads <- m[1]
		} else if t, ok := strings.CutPrefix(line, "RR_PNG "); ok && filepath.Clean(filepath.Dir(t)) == filepath.Clean(twinDir) {
			uploads <- t
		} else if strings.HasPrefix(line, "RR_ERROR") {
			refused = true // setup_render.py stopped on purpose: not a GPU problem
		} else if strings.HasPrefix(line, "RR_DEVICE ") {
			os.WriteFile(filepath.Join(p.Worker, "device.txt"), []byte(strings.TrimPrefix(line, "RR_DEVICE ")), 0o644)
		}
	}
	waitErr := cmd.Wait()
	close(stopBeat)
	close(uploads)
	wg.Wait()

	// Frames saved but not sent (server busy, network hiccup): send them
	// again a few times before giving the task back.
	for try := 0; try < 3; try++ {
		var left []string
		for f := range files {
			m := frameNumRe.FindStringSubmatch(f)
			if m == nil {
				continue
			}
			n, _ := strconv.Atoi(m[1])
			twin := filepath.Clean(filepath.Dir(f)) == filepath.Clean(twinDir)
			if (twin && !twins[n]) || (!twin && !uploaded[n]) {
				left = append(left, f)
			}
		}
		if len(left) == 0 {
			break
		}
		time.Sleep(time.Duration(10*(try+1)) * time.Second)
		for _, f := range left {
			n, _ := strconv.Atoi(frameNumRe.FindStringSubmatch(f)[1])
			twin := filepath.Clean(filepath.Dir(f)) == filepath.Clean(twinDir)
			if err := uploadFrame(server, jobID, n, f, twin); err != nil {
				upErr = err
				continue
			}
			if twin {
				twins[n] = true
			} else {
				uploaded[n] = true
				fmt.Printf("Frame %d sent to the server\n", n)
			}
		}
	}

	var missing []int
	blenderFailed := waitErr != nil
	for _, f := range frames {
		if !uploaded[f] || (opts.VideoPNG && !twins[f]) {
			missing = append(missing, f)
			if !fileExists(filepath.Join(out, fmt.Sprintf("frame_%0*d.%s", digits, f, spec.Ext))) {
				blenderFailed = true // not even saved
			}
		}
	}
	if refused {
		blenderFailed = false
	}
	if len(missing) > 0 {
		reason := "Blender did not save them"
		if waitErr != nil {
			reason = "Blender stopped: " + waitErr.Error()
		}
		if upErr != nil {
			reason += "; upload error: " + upErr.Error()
		}
		return missing, blenderFailed, fmt.Errorf("frames %s not rendered (%s)", framesToSpec(missing), reason)
	}
	return nil, false, nil
}

// myDevices is what this computer measured (devices.json, written by the
// worker app once per Blender).
func myDevices(p *Paths) DeviceProbe {
	var dp DeviceProbe
	b, _ := os.ReadFile(filepath.Join(p.Worker, "devices.json"))
	json.Unmarshal(b, &dp)
	return dp
}

// jobAddons returns the folder with the add-ons the server packed for this
// render (downloaded once per worker), or an empty one.
func jobAddons(p *Paths, server string, spec TaskSpec) (string, error) {
	name := "addons-none"
	if spec.Options.AddonsSHA != "" {
		if !isHex(spec.Options.AddonsSHA) || len(spec.Options.AddonsSHA) != 64 {
			return "", fmt.Errorf("bad add-ons checksum from the server")
		}
		name = "addons-" + spec.Options.AddonsSHA
	}
	dir := filepath.Join(p.Cache, name)
	if spec.Options.AddonsSHA != "" && !fileExists(filepath.Join(dir, ".complete")) {
		old, _ := filepath.Glob(filepath.Join(p.Cache, "addons-*"))
		for _, o := range old {
			os.RemoveAll(o)
		}
		zipPath := dir + ".zip"
		fmt.Println("Downloading the add-ons of the server's Blender")
		if err := downloadFile(server+"/rr/api/jobs/"+spec.JobID+"/addons", zipPath, spec.Options.AddonsSHA, nil, ""); err != nil {
			return "", fmt.Errorf("cannot download the add-ons: %w", err)
		}
		if err := unzipSafe(zipPath, dir); err != nil {
			return "", fmt.Errorf("cannot unpack the add-ons: %w", err)
		}
		os.Remove(zipPath)
		os.WriteFile(filepath.Join(dir, ".complete"), nil, 0o644)
	}
	for _, d := range []string{"scripts", "extensions"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// unzipSafe extracts a zip into dir, refusing names that leave it.
func unzipSafe(zipPath, dir string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	root, _ := filepath.Abs(dir)
	for _, f := range zr.File {
		dst := filepath.Join(root, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(dst, root+string(os.PathSeparator)) || strings.Contains(f.Name, "..") || f.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("unexpected file name %q", f.Name)
		}
		if f.FileInfo().IsDir() {
			os.MkdirAll(dst, 0o755)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		w, err := os.Create(dst)
		if err != nil {
			rc.Close()
			return err
		}
		_, err = io.Copy(w, rc)
		rc.Close()
		w.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// cachedBlend downloads the job's packed .blend once per worker.
func cachedBlend(p *Paths, server string, spec TaskSpec) (string, error) {
	if !isHex(spec.SHA) || len(spec.SHA) != 64 {
		return "", fmt.Errorf("bad checksum from the server")
	}
	dst := filepath.Join(p.Cache, spec.SHA+".blend")
	if fileExists(dst) {
		return dst, nil
	}
	// One job at a time per worker: drop files of older jobs.
	old, _ := filepath.Glob(filepath.Join(p.Cache, "*.blend"))
	for _, o := range old {
		os.Remove(o)
	}
	fmt.Printf("Downloading %s (%.1f MB) from the server\n", spec.Name, float64(spec.Size)/1e6)
	if err := downloadFile(server+"/rr/api/jobs/"+spec.JobID+"/blend", dst, spec.SHA, nil, ""); err != nil {
		return "", fmt.Errorf("cannot download the .blend file: %w", err)
	}
	return dst, nil
}

func uploadFrame(server, jobID string, n int, path string, twin bool) error {
	var last error
	for attempt := 1; attempt <= 6; attempt++ {
		last = uploadFrameOnce(server, jobID, n, path, twin)
		if last == nil {
			return nil
		}
		time.Sleep(time.Duration(attempt*2) * time.Second)
	}
	return last
}

func uploadFrameOnce(server, jobID string, n int, path string, twin bool) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(b)
	u := fmt.Sprintf("%s/rr/api/jobs/%s/frames/%d", server, jobID, n)
	if twin {
		u += "?video=1"
	}
	req, err := http.NewRequest("PUT", u, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("X-Sha256", hex.EncodeToString(sum[:]))
	req.Header.Set("X-Worker", os.Getenv("RR_WORKER"))
	c := http.Client{Timeout: 5 * time.Minute}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return fmt.Errorf("server refused frame %d: %s", n, strings.TrimSpace(string(msg)))
	}
	return nil
}

// taskFinish waits for the server to check the frames and make the video.
func taskFinish(server, jobID string) error {
	c := http.Client{Timeout: 30 * time.Second}
	var st EncodeState
	post := func() error {
		resp, err := c.Post(server+"/rr/api/jobs/"+jobID+"/finish", "application/json", nil)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode == 404 {
			st = EncodeState{State: "failed", Message: "the job was removed from the server"}
			return nil
		}
		if resp.StatusCode != 200 {
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return json.NewDecoder(resp.Body).Decode(&st)
	}
	if err := post(); err != nil {
		return err
	}
	last := ""
	failures := 0
	for {
		if st.Message != last {
			fmt.Println(st.State+":", st.Message)
			last = st.Message
		}
		switch st.State {
		case "done":
			return nil
		case "failed":
			return fmt.Errorf("%s", st.Message)
		}
		time.Sleep(3 * time.Second)
		// POST is idempotent: it starts the video only once, then reports progress.
		if err := post(); err != nil {
			failures++
			fmt.Println("server not answering, retrying:", err)
			if failures >= 40 { // about 2 minutes: give the task back to Flamenco
				return fmt.Errorf("the server stopped answering: %w", err)
			}
		} else {
			failures = 0
		}
	}
}
