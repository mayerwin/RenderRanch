//go:build windows

package main

import (
	"log"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32                    = windows.NewLazySystemDLL("kernel32.dll")
	procSetThreadExecutionState = kernel32.NewProc("SetThreadExecutionState")
)

const (
	esContinuous     = 0x80000000
	esSystemRequired = 0x00000001
)

// platformInit puts this process in a Windows job object that kills every
// child (Flamenco, Blender) when the app exits, even if it is killed.
func platformInit() {
	if err := killChildrenWithMe(); err != nil {
		log.Printf("note: child processes may survive a crash: %v", err)
	}
}

func killChildrenWithMe() error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	// BREAKAWAY_OK: only the restart after an update leaves the job on purpose.
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return err
	}
	return windows.AssignProcessToJobObject(job, windows.CurrentProcess())
	// The handle is deliberately never closed: it closes when the process ends.
}

// keepAwake stops Windows from sleeping while the app runs (not the screen).
func keepAwake() {
	go func() {
		runtime.LockOSThread()
		procSetThreadExecutionState.Call(uintptr(esContinuous | esSystemRequired))
		select {} // keep this thread (and its execution state) alive
	}()
}

func hideWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}

// lowPriority makes a child process yield to whatever the user is doing.
func lowPriority(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.BELOW_NORMAL_PRIORITY_CLASS
}

// dieWithParent: on Windows the job object of the task runner does this.
func dieWithParent(cmd *exec.Cmd) {}

func openBrowser(url string) {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	_ = cmd.Start()
}

func openPath(p string) {
	cmd := exec.Command("explorer", p)
	_ = cmd.Start()
}

func revealFile(p string) {
	cmd := exec.Command("explorer", "/select,", p)
	_ = cmd.Start()
}

// pickFile shows the standard Windows "Open" dialog in front of the browser.
func pickFile(title, filter string) (string, error) {
	return runDialogScript(`
Add-Type -AssemblyName System.Windows.Forms
$owner = New-Object System.Windows.Forms.Form -Property @{TopMost=$true; ShowInTaskbar=$false; WindowState='Minimized'}
$d = New-Object System.Windows.Forms.OpenFileDialog
$d.Title = '` + psEscape(title) + `'
$d.Filter = '` + psEscape(filter) + `'
$d.CheckFileExists = $true
if ($d.ShowDialog($owner) -eq 'OK') { [Console]::Out.Write($d.FileName) }
`)
}

func pickFolder(title, start string) (string, error) {
	return runDialogScriptEnv(start, `
Add-Type -AssemblyName System.Windows.Forms
$owner = New-Object System.Windows.Forms.Form -Property @{TopMost=$true; ShowInTaskbar=$false; WindowState='Minimized'}
$d = New-Object System.Windows.Forms.OpenFileDialog
$d.Title = '`+psEscape(title)+`'
$d.ValidateNames = $false
$d.CheckFileExists = $false
$d.CheckPathExists = $true
$d.FileName = 'Use this folder'
if ($env:RR_DIALOG_START -and (Test-Path -LiteralPath $env:RR_DIALOG_START)) { $d.InitialDirectory = $env:RR_DIALOG_START }
if ($d.ShowDialog($owner) -eq 'OK') { [Console]::Out.Write([IO.Path]::GetDirectoryName($d.FileName)) }
`)
}

// psEscape is not used for anything coming from outside: values reach the
// dialog scripts through environment variables (see runDialogScript).
func psEscape(s string) string { return strings.ReplaceAll(s, "'", "''") }

func runDialogScript(script string) (string, error) { return runDialogScriptEnv("", script) }

// runDialogScriptEnv passes the starting folder as an environment variable,
// never inside the script text, so no folder name can change the script.
func runDialogScriptEnv(start, script string) (string, error) {
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-STA", "-ExecutionPolicy", "Bypass", "-Command", "[Console]::OutputEncoding=[Text.Encoding]::UTF8;"+script)
	cmd.Env = append(os.Environ(), "RR_DIALOG_START="+start)
	hideWindow(cmd)
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// newChildJob returns a function that ties a started child to a fresh job
// object owned by this process, so killing the task runner kills Blender.
func attachKillOnClose(pid int) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	windows.AssignProcessToJobObject(job, h)
}

func osLabel() string { return "Windows" }

func prepareGroup(cmd *exec.Cmd) {}

func detach(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_BREAKAWAY_FROM_JOB
}

// startGroup puts a started process in its own job object; every process it
// starts later joins it. The returned function ends them all.
func startGroup(cmd *exec.Cmd) func() {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		windows.CloseHandle(job)
		return nil
	}
	err = windows.AssignProcessToJobObject(job, h)
	windows.CloseHandle(h)
	if err != nil {
		windows.CloseHandle(job)
		return nil
	}
	return func() {
		windows.TerminateJobObject(job, 1)
		windows.CloseHandle(job)
	}
}
