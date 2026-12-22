//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const winServiceName = "JarvisSupportHost"

func isAdmin() bool { return windows.GetCurrentProcessToken().IsElevated() }

// relaunchElevated runs this program again through the Windows UAC prompt (the person answers it).
func relaunchElevated(args []string) int {
	exe, _ := os.Executable()
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = "'" + strings.ReplaceAll(a, "'", "''") + "'"
	}
	ps := fmt.Sprintf("Start-Process -FilePath '%s' -ArgumentList %s -Verb RunAs -Wait", strings.ReplaceAll(exe, "'", "''"), strings.Join(q, ","))
	if out, err := exec.Command("powershell", "-NoProfile", "-Command", ps).CombinedOutput(); err != nil {
		fmt.Fprintln(os.Stderr, "not installed:", err, strings.TrimSpace(string(out)))
		return 1
	}
	return 0
}

func installService(s serviceSpec) error {
	if err := copySelf(s.Exe); err != nil {
		return err
	}
	if err := os.MkdirAll(s.Home, 0o700); err != nil {
		return err
	}
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if old, err := m.OpenService(winServiceName); err == nil {
		old.Close()
		return fmt.Errorf("already installed: run 'service uninstall' first")
	}
	svcH, err := m.CreateService(winServiceName, s.Exe, mgr.Config{
		DisplayName: "Jarvis Support Host", StartType: mgr.StartAutomatic,
		Description: "Lets Jarvis reach this computer while nobody is logged in.",
	}, "service-run", "--server", s.Server, "--name", s.Name)
	if err != nil {
		return err
	}
	defer svcH.Close()
	_ = svcH.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 10 * time.Second}, {Type: mgr.ServiceRestart, Delay: 30 * time.Second}, {Type: mgr.ServiceRestart, Delay: time.Minute},
	}, 86400)
	return svcH.Start()
}

func uninstallService(s serviceSpec) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if h, err := m.OpenService(winServiceName); err == nil {
		_, _ = h.Control(svc.Stop)
		time.Sleep(2 * time.Second)
		err = h.Delete()
		h.Close()
		if err != nil {
			return err
		}
	}
	return nil // files stay until the next reboot frees them; the config folder is kept
}

func serviceStatus() int {
	m, err := mgr.Connect()
	if err != nil {
		fmt.Println("service: cannot be queried:", err)
		return 1
	}
	defer m.Disconnect()
	h, err := m.OpenService(winServiceName)
	if err != nil {
		fmt.Println("service: not installed")
		return 1
	}
	defer h.Close()
	if st, err := h.Query(); err == nil && st.State == svc.Running {
		fmt.Println("service: running")
		return 0
	}
	fmt.Println("service: installed, not running")
	return 1
}

type winSvc struct{ args []string }

func (w winSvc) Execute(_ []string, req <-chan svc.ChangeRequest, st chan<- svc.Status) (bool, uint32) {
	st <- svc.Status{State: svc.StartPending}
	done := make(chan int, 1)
	go func() { done <- run(w.args) }()
	st <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case c := <-req:
			if c.Cmd == svc.Stop || c.Cmd == svc.Shutdown {
				st <- svc.Status{State: svc.StopPending}
				return false, 0
			}
		case code := <-done:
			return false, uint32(code)
		}
	}
}

// runAsWindowsService is called for "jarvis-host service-run ...": the Service Control Manager's entry.
func runAsWindowsService(args []string) int {
	_, home := serviceLayout("windows")
	os.Setenv("JARVIS_HOST_HOME", home)
	os.Setenv("JARVIS_HOST_NO_DIALOGS", "1")
	if err := svc.Run(winServiceName, winSvc{args: append(args, "--hidden")}); err != nil {
		return 1
	}
	return 0
}
