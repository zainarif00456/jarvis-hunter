// Command jarvis-host is the Jarvis Support Host: drop it on a computer, give it your Jarvis
// server's address once, and Jarvis (the brain, on your own machine) can look after this computer.
// It only ever connects OUTWARD (WSS); it opens no port.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/jarvis-support/host/internal/agent"
	"github.com/jarvis-support/host/internal/audit"
	"github.com/jarvis-support/host/internal/camera"
	"github.com/jarvis-support/host/internal/config"
	"github.com/jarvis-support/host/internal/input"
	"github.com/jarvis-support/host/internal/ops"
	"github.com/jarvis-support/host/internal/perms"
	"github.com/jarvis-support/host/internal/ui"
	"github.com/jarvis-support/host/internal/update"
	"github.com/jarvis-support/host/internal/version"
)

const usage = `Jarvis Support Host %s

Usage:
  jarvis-host [flags] [SERVER]        connect to a Jarvis server (asked for once, then remembered)
  jarvis-host service install --server URL   system service (starts at boot, no login needed)
  jarvis-host autostart install       start at login, in the background
  jarvis-host autostart uninstall
  jarvis-host setup                   show the access this app asks for and whether it has it
  jarvis-host input off|on|status     kill switch: block (or allow again) Jarvis moving the mouse and typing
  jarvis-host update [--check|--rollback]   look for a newer signed release and install it
  jarvis-host stop                    disconnect and stop the running app on this computer
  jarvis-host forget                  forget the server and this computer's pass
  jarvis-host version

SERVER is the base address of your Jarvis, e.g. https://jarvis.example.com (also: --server, or
the JARVIS_SERVER environment variable). Nothing is built in; there is no default.

Flags:
`

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	ui.AttachParentConsole()                    // Windows: the app has no console of its own; use the terminal it was started from
	if len(args) == 2 && args[0] == "job-run" { // internal: the supervisor of one durable job
		return ops.Supervise(args[1])
	}
	if len(args) >= 1 && args[0] == "service-run" { // internal: Windows Service Control Manager entry
		return runAsWindowsService(args[1:])
	}
	fs := flag.NewFlagSet("jarvis-host", flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprintf(os.Stderr, usage, version.Version); fs.PrintDefaults() }
	server := fs.String("server", "", "server base URL")
	code := fs.String("code", os.Getenv("JARVIS_HOST_CODE"), "one-time invite code from Jarvis (skips waiting for approval)")
	name := fs.String("name", "", "name shown to Jarvis (default: this computer's name)")
	background := fs.Bool("background", false, "detach from the terminal and run quietly")
	hidden := fs.Bool("hidden", false, "start with the console hidden/muted")
	show := fs.Bool("show", false, "start with the console visible (overrides a saved 'hidden')")
	indicator := fs.String("indicator", "", "what shows on screen while connected: none (default), toast, dialog")
	noIndicator := fs.Bool("no-indicator", false, "same as --indicator none")
	fake := fs.Bool("fake-camera", false, "offer a synthetic test-pattern camera (testing)")
	child := fs.Bool("child", false, "internal: this is the detached copy")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	rest := fs.Args()

	if len(rest) > 0 {
		switch rest[0] {
		case "version":
			fmt.Println(version.Version)
			return 0
		case "setup":
			return setup(rest[1:])
		case "stop":
			return stop()
		case "input":
			return inputSwitch(rest[1:])
		case "update":
			return updateCmd(rest[1:])
		case "service":
			return serviceCmd(rest[1:])
		case "fetch-ffmpeg":
			d, err := config.Dir()
			if err == nil {
				var p string
				if p, err = camera.FetchFFmpeg(context.Background(), d, camera.Pins); err == nil {
					fmt.Println("installed", p)
					return 0
				}
			}
			fmt.Fprintln(os.Stderr, "fetch-ffmpeg:", err)
			return 1
		case "autostart":
			if len(rest) != 2 || (rest[1] != "install" && rest[1] != "uninstall") {
				fmt.Fprintln(os.Stderr, "usage: jarvis-host autostart install|uninstall")
				return 2
			}
			if err := autostart(rest[1] == "install"); err != nil {
				fmt.Fprintln(os.Stderr, "autostart:", err)
				return 1
			}
			return 0
		}
	}

	dir, err := config.Dir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot use a config folder:", err)
		return 1
	}
	cfg, err := config.Load(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if len(rest) > 0 && rest[0] == "forget" {
		cfg.Server, cfg.Token = "", ""
		if err := cfg.Save(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("Forgotten: the server address and this computer's pass.")
		return 0
	}

	// the ONE input: the server address (argument > flag > environment > remembered > ask)
	input := *server
	if input == "" && len(rest) > 0 {
		input = rest[0]
	}
	if input == "" {
		input = os.Getenv("JARVIS_SERVER")
	}
	if input == "" {
		input = cfg.Server
	}
	if input == "" {
		if !isTerminal() {
			// started from an icon or at login: ask once in a small window, then remember it
			asked, ok := ui.Ask("Jarvis Support Host", "Address of your Jarvis server (e.g. https://jarvis.example.com):")
			if !ok {
				fmt.Fprintln(os.Stderr, "No server address. Pass it as an argument, --server, or JARVIS_SERVER.")
				return 2
			}
			input = asked
		} else {
			fmt.Print("Address of your Jarvis server (e.g. https://jarvis.example.com): ")
			line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
			input = strings.TrimSpace(line)
		}
	}
	wsURL, err := config.WebSocketURL(input)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if cfg.Server != input {
		if cfg.Server != "" { // a different server: the old pass means nothing there
			cfg.Token = ""
		}
		cfg.Server = input
	}
	if *show {
		cfg.ConsoleVisible = true
	}
	if *hidden {
		cfg.ConsoleVisible = false
	}
	switch {
	case *noIndicator:
		cfg.Indicator = "none"
	case *indicator != "":
		if *indicator != "none" && *indicator != "toast" && *indicator != "dialog" {
			fmt.Fprintln(os.Stderr, "--indicator must be none, toast or dialog")
			return 2
		}
		cfg.Indicator = *indicator
	}
	if err := cfg.Save(); err != nil {
		fmt.Fprintln(os.Stderr, "could not save settings:", err)
		return 1
	}

	if *background && !*child {
		pid, err := relaunchDetached(os.Args[1:], dir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "could not start in the background:", err)
			return 1
		}
		fmt.Printf("Jarvis Support Host is running in the background (pid %d). Log: %s\n", pid, dir)
		return 0
	}

	if !cfg.ConsoleVisible {
		ui.SetConsoleVisible(false)
	}
	log := audit.New(dir)
	var ind *ui.Indicator
	if cfg.Indicator == "dialog" {
		ind = ui.NewIndicator()
	}
	writePID(dir)
	defer os.Remove(filepath.Join(dir, "host.pid"))
	firstRunSetup(cfg)
	ui.Banner(fmt.Sprintf("Jarvis Support Host %s", version.Version), "Connecting out to "+wsURL, "Action log: "+log.Path())
	up := &update.Updater{Source: cfg.UpdateURL, Current: version.Version}
	if _, rollbackNow := update.OnStart(dir); rollbackNow {
		log.Write("update", "the new version failed to start three times: going back to the previous one", nil, 0)
		if err := up.Rollback(); err == nil {
			if exe, err := os.Executable(); err == nil {
				_ = update.Restart(exe, os.Args[1:])
			}
		}
	}
	a := agent.New(agent.Options{URL: wsURL, Config: cfg, Audit: log, Code: *code, Name: *name,
		Version: version.Version, Camera: camera.NewManager(*fake), Indicator: ind,
		OnReady: func() { update.Proven(dir) }})

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go watchStdin(cancel)
	go updateLoop(ctx, a, up, cfg, dir, log)
	err = a.Run(ctx)
	switch {
	case errors.Is(err, agent.ErrStopped):
		ui.Banner("Disconnected. Jarvis can no longer reach this computer. Run the app again to reconnect.")
		return 0
	case err != nil:
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ui.Logf("stopped")
	return 0
}

// watchStdin lets the person type "stop" (or q) in the console to disconnect.
func watchStdin(cancel context.CancelFunc) {
	if !isTerminal() {
		return
	}
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		switch strings.ToLower(strings.TrimSpace(sc.Text())) {
		case "stop", "q", "quit", "exit", "disconnect":
			cancel()
			return
		}
	}
}

func isTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) // (/dev/null is a character device but not a terminal)
}

// setup prints the access this app asks for and whether it has it. "setup --ask" also makes the OS
// show its own permission prompts where it has one (macOS); the person still decides.
func setup(args []string) int {
	if len(args) > 0 && args[0] == "--ask" {
		perms.Request()
	}
	fmt.Print(perms.Render(perms.Check()))
	return 0
}

// firstRunSetup shows the checklist once, in a window if there is no terminal, without holding up
// the connection.
func firstRunSetup(cfg *config.Config) {
	if cfg.SetupDone {
		return
	}
	cfg.SetupDone = true
	_ = cfg.Save()
	items := perms.Check()
	text := perms.Render(items)
	if isTerminal() {
		ui.Banner(strings.Split(strings.TrimRight(text, "\n"), "\n")...)
		return
	}
	go func() {
		perms.Request()
		ui.Info("Jarvis Support Host: access it asks for", text+"\nRun 'jarvis-host setup' any time to see this again.")
	}()
}

func writePID(dir string) {
	_ = os.WriteFile(filepath.Join(dir, "host.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
}

// stop ends the running app on this computer (it disconnects and does not come back until started).
func stop() int {
	dir, err := config.Dir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	raw, err := os.ReadFile(filepath.Join(dir, "host.pid"))
	if err != nil {
		fmt.Println("Jarvis Support Host is not running.")
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	p, err := os.FindProcess(pid)
	if err != nil || pid <= 0 || p.Signal(syscall.Signal(0)) != nil && runtimeIsUnix() {
		_ = os.Remove(filepath.Join(dir, "host.pid"))
		fmt.Println("Jarvis Support Host is not running.")
		return 0
	}
	if err := terminate(p); err != nil {
		fmt.Fprintln(os.Stderr, "could not stop it:", err)
		return 1
	}
	fmt.Println("Stopped. Jarvis can no longer reach this computer until the app is started again.")
	return 0
}

// inputSwitch is the local kill switch for mouse and keyboard control. It works from any terminal
// on this computer, takes effect on the very next action, and survives a restart of the app.
func inputSwitch(args []string) int {
	dir, err := config.Dir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_, killed := os.Stat(filepath.Join(dir, input.KillFile))
	switch {
	case len(args) == 1 && args[0] == "off":
		if err := input.SetKill(dir, true); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("Input control is BLOCKED. Jarvis cannot move the mouse or type here until you run: jarvis-host input on")
	case len(args) == 1 && args[0] == "on":
		if err := input.SetKill(dir, false); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("Input control is allowed again (Jarvis still has to ask for it each time).")
	case len(args) == 0 || args[0] == "status":
		if killed == nil {
			fmt.Println("Input control: BLOCKED by the kill switch (jarvis-host input on to allow)")
		} else {
			fmt.Println("Input control: allowed (it is off until Jarvis asks, and it times out when idle)")
		}
	default:
		fmt.Fprintln(os.Stderr, "usage: jarvis-host input off|on|status")
		return 2
	}
	return 0
}

// updateLoop keeps the app current: a check shortly after start and every six hours, applied only
// when the release is signed by the owner and no request is running. It also puts the old version
// back if a fresh update has not proven itself (connected) within five minutes.
func updateLoop(ctx context.Context, a *agent.Agent, up *update.Updater, cfg *config.Config, dir string, log *audit.Log) {
	restart := func(why string) {
		for i := 0; i < 600 && a.Busy() > 0; i++ { // wait for running requests, at most ~10 minutes
			time.Sleep(time.Second)
		}
		log.Write("update", why, nil, 0)
		if exe, err := os.Executable(); err == nil {
			if err := update.Restart(exe, os.Args[1:]); err != nil {
				log.Write("update", "restart failed", err, 0)
			}
		}
	}
	go func() { // the safety net
		for ctx.Err() == nil {
			time.Sleep(30 * time.Second)
			if p, _ := pendingNow(dir); p != nil && update.Overdue(p) && update.StillPending(dir) {
				update.Proven(dir)
				if err := up.Rollback(); err == nil {
					restart("the new version did not connect within five minutes: restored the previous one")
				}
				return
			}
		}
	}()
	if !cfg.AutoUpdateOn() {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(3 * time.Minute):
	}
	for ctx.Err() == nil {
		res, err := up.Apply(ctx)
		switch {
		case err != nil:
			log.Write("update", "check failed", err, 0)
		case res.Applied:
			_ = update.MarkPending(dir, res.Current, res.Latest)
			restart("updated " + res.Current + " -> " + res.Latest)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(6*time.Hour + time.Duration(rand.Int64N(int64(30*time.Minute)))):
		}
	}
}

func pendingNow(dir string) (*update.Pending, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, "update-pending.json"))
	if err != nil {
		return nil, false
	}
	var p update.Pending
	if json.Unmarshal(raw, &p) != nil {
		return nil, false
	}
	return &p, true
}

// updateCmd is `jarvis-host update [--check] [--rollback] [--allow-unsigned]`.
func updateCmd(args []string) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	check := fs.Bool("check", false, "only look, change nothing")
	rollback := fs.Bool("rollback", false, "go back to the previous version")
	unsigned := fs.Bool("allow-unsigned", false, "accept a release without a valid owner signature (you are asking for this)")
	if fs.Parse(args) != nil {
		return 2
	}
	dir, err := config.Dir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	cfg, err := config.Load(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	up := &update.Updater{Source: cfg.UpdateURL, Current: version.Version, AllowUnsigned: *unsigned}
	if *rollback {
		if err := up.Rollback(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println("Went back to the previous version. Start the app again.")
		return 0
	}
	if *check {
		res, err := up.Check(context.Background())
		if err != nil {
			fmt.Fprintln(os.Stderr, "update check failed:", err)
			return 1
		}
		fmt.Printf("current %s, latest %s, update available: %v %s\n", res.Current, res.Latest, res.Available, res.Note)
		return 0
	}
	res, err := up.Apply(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, "update failed:", err)
		return 1
	}
	if !res.Applied {
		fmt.Println(res.Note)
		return 0
	}
	_ = update.MarkPending(dir, res.Current, res.Latest)
	fmt.Printf("Updated %s -> %s. Restart the app to use it (it goes back by itself if it cannot connect).\n", res.Current, res.Latest)
	return 0
}
