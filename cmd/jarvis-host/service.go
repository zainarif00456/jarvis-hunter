package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Service mode: a second, system-level copy of the host that starts at boot, before anyone logs in,
// and runs as root/SYSTEM. It is a SEPARATE host (own folder, own pass, "<name> (service)"): it
// gives Jarvis a shell, files and jobs on a machine nobody is logged in to. It cannot see or drive
// a desktop (a boot-time service has no screen session); the per-user app keeps doing that.
//
// The service runs a root-owned COPY of the program, never the one in the user's folder: otherwise
// anything the user can write to would run as root.

const serviceLabel = "com.jarvis.supporthost.service"

type serviceSpec struct {
	Exe    string // the root-owned copy that runs
	Home   string // the service's own config folder
	Server string
	Name   string
}

func serviceLayout(goos string) (exe, home string) {
	switch goos {
	case "windows":
		return `C:\Program Files\JarvisSupportHost\jarvis-host.exe`, `C:\ProgramData\JarvisSupportHost`
	case "darwin":
		return "/usr/local/libexec/jarvis-support-host/jarvis-host", "/Library/Application Support/JarvisSupportHost"
	}
	return "/usr/local/lib/jarvis-support-host/jarvis-host", "/var/lib/jarvis-support-host"
}

// systemdUnit is the unit file for Linux.
func systemdUnit(s serviceSpec) string {
	return fmt.Sprintf(`[Unit]
Description=Jarvis Support Host (service)
Wants=network-online.target
After=network-online.target

[Service]
Environment=JARVIS_HOST_HOME=%s
Environment=JARVIS_HOST_NO_DIALOGS=1
ExecStart=%s --server %s --name %s --hidden
Restart=always
RestartSec=10
User=root

[Install]
WantedBy=multi-user.target
`, s.Home, s.Exe, s.Server, systemdQuote(s.Name))
}

func systemdQuote(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, "$", "$$").Replace(v) + `"`
}

func xmlEscape(v string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(v)
}

// launchdPlist is the LaunchDaemon for macOS.
func launchdPlist(s serviceSpec) string {
	arg := func(v string) string { return "<string>" + xmlEscape(v) + "</string>" }
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key>` + arg(serviceLabel) + `
<key>ProgramArguments</key><array>` + arg(s.Exe) + arg("--server") + arg(s.Server) + arg("--name") + arg(s.Name) + arg("--hidden") + `</array>
<key>EnvironmentVariables</key><dict><key>JARVIS_HOST_HOME</key>` + arg(s.Home) + `<key>JARVIS_HOST_NO_DIALOGS</key><string>1</string></dict>
<key>RunAtLoad</key><true/><key>KeepAlive</key><true/>
<key>StandardErrorPath</key>` + arg(filepath.Join(s.Home, "service.log")) + `
</dict></plist>
`
}

func serviceCmd(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: jarvis-host service install --server URL [--name NAME] | uninstall | status")
		return 2
	}
	fs := flag.NewFlagSet("service", flag.ContinueOnError)
	server := fs.String("server", "", "server base URL")
	name := fs.String("name", "", "name shown to Jarvis (default: this computer's name + \" (service)\")")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	exe, home := serviceLayout(runtime.GOOS)
	host, _ := os.Hostname()
	if *name == "" {
		*name = host + " (service)"
	}
	spec := serviceSpec{Exe: exe, Home: home, Server: *server, Name: *name}

	switch args[0] {
	case "status":
		return serviceStatus()
	case "install", "uninstall", "install-now", "uninstall-now":
		priv := strings.HasSuffix(args[0], "-now")
		verb := strings.TrimSuffix(args[0], "-now")
		if verb == "install" && *server == "" {
			fmt.Fprintln(os.Stderr, "service install needs --server URL (the same address this computer already uses)")
			return 2
		}
		if !priv && !isAdmin() {
			fmt.Println("Installing needs administrator rights. Your computer will ask you for them; the password is typed by you and never passes through Jarvis.")
			return relaunchElevated(append([]string{"service", verb + "-now"}, args[1:]...))
		}
		var err error
		if verb == "install" {
			err = installService(spec)
		} else {
			err = uninstallService(spec)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "service:", err)
			return 1
		}
		fmt.Println("service", verb, "done")
		return 0
	}
	fmt.Fprintln(os.Stderr, "unknown service command", args[0])
	return 2
}

// copySelf puts a root-owned copy of this program where the service will run it.
func copySelf(dst string) error {
	src, err := os.Executable()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".new"
	if err := os.WriteFile(tmp, data, 0o755); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func run1(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
