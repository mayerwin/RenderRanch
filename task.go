package main

import (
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
	NeedsTrust           bool `json:"needs_trust"` // only computers that trust the farm's files render it
	// VideoPNG: the frames are not PNG but a video is wanted, so each frame
	// also goes up as a PNG copy made here; the server builds the video from
	// those (rewritten by Go) and never parses a worker's EXR, TIFF, JPEG...
	VideoPNG bool `json:"video_png,omitempty"`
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
	if err := getJSON(server+"/rr/api/jobs/"+jobID+"/spec", &spec, 30*time.Second); err != nil {
		return fmt.Errorf("cannot get the job from the server: %w", err)
	}
	blender := os.Getenv("RR_BLENDER")
	if blender == "" {
		return fmt.Errorf("RR_BLENDER is not set")
	}
	// The worker app picked this Blender for the server's exact version.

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
	if os.Getenv("RR_TRUST_BLEND") != "1" {
		if spec.Options.NeedsTrust {
			// The server gives these only to trusted computers; one whose
			// switch was just turned off hands the task back instead of
			// rendering it differently.
			return errors.New("this render runs scripts or reads network files: only computers that trust this farm's files render it")
		}
		if err := checkBlendPaths(blend); err != nil {
			return err
		}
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
	missing, err := renderFrames(p, server, jobID, spec, blend, out, scripts, frames, opts, writeCurrent, label)
	if err != nil && opts.UseGPU && len(missing) > 0 {
		// The GPU failed (driver, memory): render what is left on the CPU.
		fmt.Println("The GPU could not render these frames; trying again on the CPU.")
		os.WriteFile(filepath.Join(p.Worker, "device.txt"), []byte("CPU (the GPU failed)"), 0o644)
		opts.UseGPU = false
		_, err = renderFrames(p, server, jobID, spec, blend, out, scripts, missing, opts, writeCurrent, label)
	}
	return err
}

// renderFrames runs Blender once for these frames and uploads each one as it
// is saved. It returns the frames that did not reach the server.
func renderFrames(p *Paths, server, jobID string, spec TaskSpec, blend, out, scripts string, frames []int,
	opts RenderOptions, writeCurrent func(), label string) ([]int, error) {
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
	cmd := exec.Command(blender, "-b", autoexec, blend, "--python", filepath.Join(scripts, "setup_render.py"),
		"-o", pattern, "-f", blenderFrameArg(frames))
	cmd.Env = append(os.Environ(), "RR_RENDER_OPTS="+string(optJSON))
	hideWindow(cmd)
	dieWithParent(cmd)
	if os.Getenv("RR_LOWPRIO") == "1" {
		lowPriority(cmd)
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return frames, err
	}
	cmd.Stderr = cmd.Stdout
	fmt.Printf("Rendering %s on %s with Blender %s\n", label, os.Getenv("RR_WORKER"), spec.BlenderVersion)
	if err := cmd.Start(); err != nil {
		return frames, fmt.Errorf("cannot start Blender: %w", err)
	}
	attachKillOnClose(cmd.Process.Pid)

	// Upload each frame as soon as Blender saves it (and its PNG copy for
	// the video, when the job wants one).
	uploads := make(chan string, 2*len(frames)+4)
	var upErr error
	uploaded := map[int]bool{}
	twins := map[int]bool{}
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
		} else if strings.HasPrefix(line, "RR_DEVICE ") {
			os.WriteFile(filepath.Join(p.Worker, "device.txt"), []byte(strings.TrimPrefix(line, "RR_DEVICE ")), 0o644)
		}
	}
	waitErr := cmd.Wait()
	close(stopBeat)
	close(uploads)
	wg.Wait()

	var missing []int
	for _, f := range frames {
		if !uploaded[f] || (opts.VideoPNG && !twins[f]) {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		reason := "Blender did not save them"
		if waitErr != nil {
			reason = "Blender stopped: " + waitErr.Error()
		}
		if upErr != nil {
			reason += "; upload error: " + upErr.Error()
		}
		return missing, fmt.Errorf("frames %s not rendered (%s)", framesToSpec(missing), reason)
	}
	return nil, nil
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
