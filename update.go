package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Updates, the same way as in Backspace:
//   - while the app runs (and only then: nothing is scheduled on the system),
//     it asks GitHub for the latest release once per period (weekly by default);
//   - if a newer version exists and automatic updates are on, it waits until
//     this computer is not rendering, downloads the new executable, checks its
//     SHA-256 against the release's SHA256SUMS.txt, swaps it in place and
//     restarts on the same role;
//   - the period (daily, weekly, monthly, never) and the automatic install can
//     be changed on the page, and "Check now" / "Install now" work any time.
//
// releaseKey verifies SHA256SUMS.txt.sig of every release (ed25519). The
// private half never leaves the maintainer's computer; a release whose list
// is not signed by it is never installed, even if the GitHub account or the
// build workflow were compromised.
const releaseKey = "27d9b81b8314ca2ad8c7a1c4996e8e566249f28233d94c8e8d009978991b3b08"

var tagRe = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

// signedSums downloads a release's checksum list and checks its signature.
func signedSums(tag string) (string, error) {
	if !tagRe.MatchString(tag) {
		return "", fmt.Errorf("unexpected release tag %q", tag)
	}
	sums, err := httpGetString(downloadBase + tag + "/SHA256SUMS.txt")
	if err != nil {
		return "", fmt.Errorf("cannot get the checksums: %w", err)
	}
	sigText, err := httpGetString(downloadBase + tag + "/SHA256SUMS.txt.sig")
	if err != nil {
		return "", fmt.Errorf("the release is not signed (yet): %w", err)
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sigText))
	pub, _ := hex.DecodeString(releaseKey)
	// The signature covers the tag too: an old signed list cannot be replayed
	// under a newer tag to push an old version.
	if err != nil || !ed25519.Verify(ed25519.PublicKey(pub), []byte("RenderRanch "+tag+"\n"+sums), sig) {
		return "", errors.New("the release's signature is not valid: refusing it")
	}
	return sums, nil
}

// sumFor finds a file's SHA-256 in a checksum list.
func sumFor(sums, name string) string {
	for _, line := range strings.Split(sums, "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name && len(f[0]) == 64 {
			return f[0]
		}
	}
	return ""
}

const (
	releasesAPI  = "https://api.github.com/repos/mayerwin/RenderRanch/releases/latest"
	releasesPage = "https://github.com/mayerwin/RenderRanch/releases/latest"
	downloadBase = "https://github.com/mayerwin/RenderRanch/releases/download/"
)

type UpdateInfo struct {
	Latest     string    `json:"latest"`
	Available  bool      `json:"available"`
	Checked    time.Time `json:"checked"`
	URL        string    `json:"url"`
	Error      string    `json:"error,omitempty"`
	Installing bool      `json:"installing"`
	Waiting    bool      `json:"waiting"`     // auto-install waits for the current render
	CanInstall bool      `json:"can_install"` // the executable can be replaced in place
	Status     string    `json:"status,omitempty"`
	Tag        string    `json:"-"` // the release tag as GitHub names it
	restarting bool
}

var (
	updMu   sync.Mutex
	updInfo UpdateInfo
)

func currentUpdate() UpdateInfo {
	updMu.Lock()
	u := updInfo
	updMu.Unlock()
	u.CanInstall = canSelfUpdateCached() == nil
	return u
}

var (
	canUpdOnce sync.Once
	canUpdErr  error
)

// canSelfUpdateCached tests the folder once: the page asks every second, and
// the exe often sits in a synced folder.
func canSelfUpdateCached() error {
	canUpdOnce.Do(func() { canUpdErr = canSelfUpdate() })
	return canUpdErr
}

func setUpdate(f func(*UpdateInfo)) {
	updMu.Lock()
	f(&updInfo)
	updMu.Unlock()
}

func updatePeriod(s Settings) time.Duration {
	switch s.UpdateCheck {
	case "daily":
		return 24 * time.Hour
	case "monthly":
		return 30 * 24 * time.Hour
	case "never":
		return 0
	}
	return 7 * 24 * time.Hour // weekly, the default
}

// updateLoop runs while the app runs. It wakes up once an hour, which costs
// nothing, and only goes online when a check is due.
func (a *App) updateLoop() {
	s := a.Settings()
	if s.LatestVersion != "" {
		setUpdate(func(u *UpdateInfo) {
			u.Latest, u.Checked, u.URL = s.LatestVersion, s.LastUpdateCheck, releasesPage
			u.Available = newerVersion(s.LatestVersion, Version)
		})
	}
	time.Sleep(20 * time.Second) // let the role start first
	for {
		s := a.Settings()
		if p := updatePeriod(s); p > 0 && time.Since(s.LastUpdateCheck) >= p {
			a.checkUpdates()
		}
		a.maybeAutoInstall()
		time.Sleep(time.Hour)
	}
}

func (a *App) maybeAutoInstall() {
	if w := a.Worker(); w != nil && w.ServerID() != "" {
		return // in a farm, a worker installs the server's version (followServer)
	}
	u := currentUpdate()
	if !u.Available || !a.Settings().AutoUpdate || !u.CanInstall || u.Installing {
		return
	}
	if a.busyRendering() {
		setUpdate(func(u *UpdateInfo) { u.Waiting = true })
		return
	}
	if err := a.installUpdate(); err != nil {
		log.Printf("update: %v", err)
	}
}

func (a *App) checkUpdates() UpdateInfo {
	body, err := httpGetString(releasesAPI)
	if err != nil {
		setUpdate(func(u *UpdateInfo) { u.Error, u.Checked = "could not reach GitHub", time.Now() })
		return currentUpdate()
	}
	var r struct {
		Tag string `json:"tag_name"`
	}
	if json.Unmarshal([]byte(body), &r) != nil || r.Tag == "" {
		setUpdate(func(u *UpdateInfo) { u.Error = "unexpected answer from GitHub" })
		return currentUpdate()
	}
	latest := strings.TrimPrefix(r.Tag, "v")
	now := time.Now()
	setUpdate(func(u *UpdateInfo) {
		u.Latest, u.Checked, u.URL, u.Error, u.Tag = latest, now, releasesPage, "", r.Tag
		u.Available = newerVersion(latest, Version)
	})
	a.updateSettings(func(st *Settings) { st.LastUpdateCheck, st.LatestVersion = now, latest })
	if newerVersion(latest, Version) {
		log.Printf("update: version %s is available (this is %s)", latest, Version)
	}
	return currentUpdate()
}

func newerVersion(latest, current string) bool {
	if latest == "" || strings.Contains(current, "dev") {
		return false
	}
	return compareVersions(latest, strings.TrimPrefix(current, "v")) > 0
}

// busyRendering: never restart in the middle of a frame.
func (a *App) busyRendering() bool {
	if s := a.Server(); s != nil {
		for _, j := range s.View().Jobs {
			if j.Status == "rendering" || j.Status == "encoding" || j.Status == "preparing" {
				return true
			}
		}
		if lw := s.LocalWorker(); lw != nil && lw.currentTask() != "" {
			return true
		}
	}
	if w := a.Worker(); w != nil {
		if w.currentTask() != "" {
			return true
		}
		// Between two tasks of a render: wait for the whole render, so the
		// farm never ends up with mixed versions in the middle of a job.
		w.mu.Lock()
		busy := w.hello.Busy && time.Since(w.helloAt) < 2*time.Minute
		w.mu.Unlock()
		if busy {
			return true
		}
	}
	return false
}

func releaseAssetName() string {
	if runtime.GOOS == "windows" {
		return "RenderRanch.exe"
	}
	return "renderranch"
}

// canSelfUpdate says whether the running executable can be replaced. It
// cannot when installed read-only (a Linux service in /opt: update those
// with linux/install-worker.sh).
func canSelfUpdate() error {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		return errors.New("not supported on this system")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	dir := filepath.Dir(self)
	f, err := os.CreateTemp(dir, ".renderranch-write-test-*")
	if err != nil {
		return fmt.Errorf("the folder %s is read-only for this account", dir)
	}
	f.Close()
	os.Remove(f.Name())
	return nil
}

var installMu sync.Mutex

// installUpdate downloads, verifies and swaps the executable, then restarts.
func (a *App) installUpdate() error {
	installMu.Lock()
	defer installMu.Unlock()
	u := currentUpdate()
	if u.restarting || u.Installing {
		return nil // already on its way
	}
	if !u.Available {
		return errors.New("no newer version")
	}
	tag := u.Tag
	if tag == "" {
		tag = "v" + u.Latest
	}
	return a.installTagLocked(tag, u.Latest)
}

// The first version that follows its server's version: a worker never
// installs an older one (it could not follow the server any more).
const minFollowVersion = "1.3.3"

var (
	followMu     sync.Mutex
	followTried  = map[string]time.Time{}
	followFailed = map[string]bool{}
	semverRe     = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
)

// followServer installs the version its server runs, so that the whole
// farm runs the same app (and the same Blender scripts): newer or older.
// needed: this computer cannot work for the server until then (protocol
// change); otherwise it waits until no render runs, and only with
// automatic updates on. It returns true when it installs (or tries to).
func (a *App) followServer(ver string, needed bool) bool {
	ver = strings.TrimPrefix(strings.TrimSpace(ver), "v")
	cur := strings.TrimPrefix(Version, "v")
	if !semverRe.MatchString(ver) || !semverRe.MatchString(cur) || ver == cur || compareVersions(ver, minFollowVersion) < 0 {
		return false
	}
	if !needed && (!a.Settings().AutoUpdate || a.busyRendering()) {
		return false
	}
	if canSelfUpdateCached() != nil {
		return false
	}
	if u := currentUpdate(); u.Installing || u.restarting {
		return true
	}
	followMu.Lock()
	if time.Since(followTried[ver]) < 30*time.Minute && followFailed[ver] {
		followMu.Unlock()
		return false // the last try failed: say so (and try again later)
	}
	recent := time.Since(followTried[ver]) < 30*time.Minute
	if !recent {
		followTried[ver] = time.Now()
	}
	followMu.Unlock()
	if !recent {
		log.Printf("update: the server runs version %s: installing it (this is %s)", ver, cur)
		go func() {
			installMu.Lock()
			defer installMu.Unlock()
			err := a.installTagLocked("v"+ver, ver)
			followMu.Lock()
			followFailed[ver] = err != nil
			followMu.Unlock()
			if err != nil {
				log.Printf("update: %v", err)
			}
		}()
	}
	return true
}

// installTagLocked installs the release with this tag (installMu held).
func (a *App) installTagLocked(tag, latest string) error {
	if u := currentUpdate(); u.restarting || u.Installing {
		return nil
	}
	if err := canSelfUpdate(); err != nil {
		return err
	}
	setUpdate(func(u *UpdateInfo) {
		u.Installing, u.Waiting, u.Error, u.Status = true, false, "", "Downloading version "+latest
	})
	fail := func(err error) error {
		setUpdate(func(u *UpdateInfo) { u.Installing, u.Status, u.Error = false, "", err.Error() })
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	if real, err := filepath.EvalSymlinks(self); err == nil {
		self = real
	}
	sums, err := signedSums(tag)
	if err != nil {
		return fail(err)
	}
	want := sumFor(sums, releaseAssetName())
	if want == "" {
		return fail(errors.New("the new release is incomplete (no file for this system yet); it will be tried again later"))
	}
	newFile := self + ".new"
	if err := downloadFile(downloadBase+tag+"/"+releaseAssetName(), newFile, want, nil, ""); err != nil {
		return fail(err)
	}
	os.Chmod(newFile, 0o755)
	// A running executable cannot be overwritten on Windows, but it can be renamed.
	old := self + ".old"
	os.Remove(old)
	if err := os.Rename(self, old); err != nil {
		os.Remove(newFile)
		return fail(fmt.Errorf("cannot move the running app aside: %w", err))
	}
	if err := os.Rename(newFile, self); err != nil {
		os.Rename(old, self)
		return fail(fmt.Errorf("cannot put the new version in place: %w", err))
	}
	log.Printf("update: version %s installed; restarting", latest)
	setUpdate(func(u *UpdateInfo) { u.Status, u.restarting = "Restarting with the new version", true })
	go func() {
		time.Sleep(500 * time.Millisecond) // let the page get its answer
		if err := a.restart(self); err != nil {
			// Keep running the old version (it is still loaded); the new one starts next time.
			log.Printf("update: %v", err)
			setUpdate(func(u *UpdateInfo) {
				u.Installing, u.restarting, u.Status = false, false, ""
				u.Error = "Version " + latest + " is installed and starts the next time you open RenderRanch."
				u.Available = false
			})
		}
	}()
	return nil
}

// restart starts the new executable with the same role and stops this one.
// The new one is started first (it waits for the ports): if it cannot start,
// this one keeps running.
func (a *App) restart(exe string) error {
	st := a.Settings()
	args := []string{"--after-update", "--no-browser", "--listen", a.listen}
	if r := a.Role(); r != "" {
		args = append(args, "--role", r)
	}
	if a.service {
		args = append(args, "--service")
		if runtime.GOOS == "linux" && os.Getenv("INVOCATION_ID") != "" && os.Getppid() == 1 {
			// A systemd service: exit with a failure code and systemd starts
			// the new executable (Restart=on-failure). A child started here
			// would be stopped with this process's group.
			a.shutdown()
			os.Exit(75)
		}
	}
	if computerName != "" {
		args = append(args, "--name", computerName)
	}
	if dataFlag != "" {
		args = append(args, "--data", dataFlag)
	}
	if st.ServerAddress != "" {
		args = append(args, "--server", st.ServerAddress)
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	detach(cmd) // must outlive this process (and its kill-on-exit job on Windows)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("could not start the new version: %w", err)
	}
	a.shutdown()
	os.Exit(0)
	return nil
}

// cleanOldExecutable removes what an update left behind.
func cleanOldExecutable() {
	if self, err := os.Executable(); err == nil {
		os.Remove(self + ".old")
		os.Remove(self + ".new")
	}
}
