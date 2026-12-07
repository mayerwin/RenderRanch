// RenderRanch: render a Blender animation on every computer
// in the house, without shared drives or configuration.
//
// One executable:
//
//	RenderRanch                 opens the app (pick Server or Worker)
//	RenderRanch --role worker   starts straight as a worker
//	renderranch gate            Linux: on/off switch for a systemd worker service
//	rr-task render|finish ...   internal: run by Flamenco Worker for each task
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Version is set at build time with -ldflags "-X main.Version=x.y.z".
var Version = "1.3.1-dev"

// dataFlag is --data as given, so a restart after an update keeps it.
var dataFlag string

const (
	appName      = "RenderRanch"
	uiPort       = 47800 // local web UI (127.0.0.1 unless --listen says otherwise)
	farmPort     = 47801 // server: LAN port for workers (TCP) and discovery (UDP)
	protoVersion = 5     // bumped when server and worker stop understanding each other (3: TLS + pinned identities, 4: trusted-only renders, 5: chosen farms trusted, add-ons, denoising)
)

func main() {
	// Flamenco Worker runs the copy named rr-task: "rr-task render <job> <frames>".
	// That copy must never start the app itself (it would open a browser tab per task).
	if strings.HasPrefix(strings.ToLower(filepath.Base(os.Args[0])), "rr-task") {
		os.Exit(runTask(os.Args[1:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "confirm" {
		os.Exit(runConfirmCommand(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "join" {
		os.Exit(runJoinCommand(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "gate" {
		os.Exit(runGate(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "task" {
		os.Exit(runTask(os.Args[2:]))
	}

	role := flag.String("role", "", "start directly as \"server\" or \"worker\" instead of asking")
	service := flag.Bool("service", false, "headless mode: no browser, no prompts (for Linux services)")
	listen := flag.String("listen", fmt.Sprintf("127.0.0.1:%d", uiPort), "address of the local web interface")
	dataDir := flag.String("data", "", "folder for everything the app keeps (default: RenderRanch-data next to the app on Windows, ~/.local/share/renderranch on Linux)")
	serverAddr := flag.String("server", "", "worker: server address (host or host:port) instead of auto-discovery")
	showVersion := flag.Bool("version", false, "print the version and exit")
	noBrowser := flag.Bool("no-browser", false, "do not open the control page in the browser")
	afterUpdate := flag.Bool("after-update", false, "internal: started by the updater")
	flag.StringVar(&computerName, "name", "", "name shown for this computer (default: its hostname)")
	trustFiles := flag.Bool("trust-files", false, "worker (kept for older install scripts): confirm the farm this computer joined, like \"renderranch confirm\"")
	flag.Parse()
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unexpected arguments: %v (see --help)\n", flag.Args())
		os.Exit(2)
	}

	// The control page can start renders and change settings: it only ever
	// listens on this computer. (Linux services are switched by the gate.)
	if h, _, err := net.SplitHostPort(*listen); err != nil || net.ParseIP(h) == nil || !net.ParseIP(h).IsLoopback() {
		fmt.Fprintln(os.Stderr, "--listen must be a 127.0.0.1 address")
		os.Exit(2)
	}
	if *showVersion {
		fmt.Println(appName, Version)
		return
	}

	dataFlag = *dataDir
	paths, err := newPaths(*dataDir)
	if err != nil {
		log.Fatalf("cannot create the data folder: %v", err)
	}
	setupLogging(paths)

	if *afterUpdate {
		// The previous version is still closing: wait for its ports.
		for i := 0; i < 60; i++ {
			if l, err := net.Listen("tcp", *listen); err == nil {
				l.Close()
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	// Another copy already running? Then just show it.
	if !*service && !*afterUpdate && pingExisting(*listen) {
		fmt.Println(appName + " is already running; opening it in your browser.")
		if !*noBrowser {
			openBrowser(uiURL(*listen))
		}
		return
	}

	platformInit()

	app, err := newApp(paths, *listen, *service)
	if err != nil {
		log.Fatalf("startup failed: %v", err)
	}
	if *serverAddr != "" {
		app.settings.ServerAddress = *serverAddr
	}
	if *trustFiles {
		// Trust the farm this computer works for (a service's command line:
		// on every start, so a reinstalled server is trusted again too).
		app.updateSettings(func(st *Settings) { st.TrustNext = true })
	}

	switch *role {
	case "":
		if app.settings.RememberRole && app.settings.Role != "" {
			app.startRole(app.settings.Role)
		}
	case "server", "worker":
		app.startRole(*role)
	default:
		log.Fatalf("unknown role %q (use server or worker)", *role)
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		app.shutdown()
		os.Exit(0)
	}()

	printBanner(*listen, *service)
	if !*service && !*noBrowser {
		go openBrowser(uiURL(*listen))
	}
	if err := app.serveUI(); err != nil {
		log.Fatalf("web interface stopped: %v", err)
	}
}

func printBanner(listen string, service bool) {
	fmt.Println()
	fmt.Println("  " + appName + " " + Version)
	fmt.Println("  ------------------------------------------------------------")
	fmt.Println("  Control page: " + uiURL(listen))
	if !service {
		fmt.Println("  Keep this window open while rendering. Close it to stop.")
	}
	fmt.Println()
}
