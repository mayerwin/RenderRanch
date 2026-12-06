//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
)

func platformInit() {}

func keepAwake() {} // Linux servers do not sleep by themselves; laptops: see README.

func hideWindow(cmd *exec.Cmd) {}

func lowPriority(cmd *exec.Cmd) {
	// Run under "nice": the kernel gives the user's programs priority.
	if cmd.Path != "" {
		if nice, err := exec.LookPath("nice"); err == nil {
			cmd.Args = append([]string{nice, "-n", "10"}, cmd.Args...)
			cmd.Path = nice
		}
	}
}

// dieWithParent asks the kernel to kill the child when we exit (Linux only).
func dieWithParent(cmd *exec.Cmd) {
	if runtime.GOOS != "linux" {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	setPdeathsig(cmd.SysProcAttr)
}

func openBrowser(url string) {
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" && runtime.GOOS == "linux" {
		return
	}
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	_ = exec.Command(opener, url).Start()
}

func openPath(p string) { openBrowser(p) }

func revealFile(p string) { openBrowser(p) }

func pickFile(title, filter string) (string, error) {
	if z, err := exec.LookPath("zenity"); err == nil {
		out, err := exec.Command(z, "--file-selection", "--title="+title, "--file-filter=*.blend").Output()
		return strings.TrimSpace(string(out)), err
	}
	if k, err := exec.LookPath("kdialog"); err == nil {
		out, err := exec.Command(k, "--getopenfilename", ".", "*.blend").Output()
		return strings.TrimSpace(string(out)), err
	}
	return "", errors.New("no file dialog on this computer: type or paste the path instead")
}

func pickFolder(title, start string) (string, error) {
	if z, err := exec.LookPath("zenity"); err == nil {
		out, err := exec.Command(z, "--file-selection", "--directory", "--title="+title, "--filename="+start+"/").Output()
		return strings.TrimSpace(string(out)), err
	}
	return "", errors.New("no folder dialog on this computer: type or paste the path instead")
}

func attachKillOnClose(pid int) {}

func detach(cmd *exec.Cmd) {}

// prepareGroup starts the process in its own process group...
func prepareGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// ...so startGroup's function can end it and everything it started.
func startGroup(cmd *exec.Cmd) func() {
	pid := cmd.Process.Pid
	return func() { syscall.Kill(-pid, syscall.SIGKILL) }
}

func osLabel() string {
	if runtime.GOOS == "darwin" {
		return "macOS"
	}
	return "Linux"
}
