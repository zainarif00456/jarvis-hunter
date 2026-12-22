package ops

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Elevation: a job with elevate:true asks the OPERATING SYSTEM for administrator rights. The prompt
// appears on the host's screen and the person at that computer types the password into the OS's own
// dialog. Jarvis never sees, sends or stores it. If nobody answers (or there is no screen), the job
// ends with the OS's refusal in its output. Limits: macOS returns the output when the command ends,
// and stopping the job ends the prompt wrapper but may not stop an already-running root process.

func appleScriptString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func quoteSh(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// elevatedArgs builds the program and arguments that run the job's command with admin rights.
func elevatedArgs(goos string, spec JobSpec, dir string) (string, []string) {
	command := spec.Command
	if len(spec.Argv) > 0 {
		q := make([]string, len(spec.Argv))
		for i, a := range spec.Argv {
			q[i] = quoteSh(a)
		}
		command = strings.Join(q, " ")
	}
	switch goos {
	case "darwin":
		if spec.Cwd != "" {
			command = "cd " + quoteSh(spec.Cwd) + " && " + command
		}
		return "osascript", []string{"-e", "do shell script " + appleScriptString("("+command+") 2>&1") + " with administrator privileges"}
	case "windows":
		out := filepath.Join(dir, "out.log")
		inner := command + ` >> "` + out + `" 2>&1`
		if len(spec.Argv) > 0 {
			inner = strings.Join(spec.Argv, " ") + ` >> "` + out + `" 2>&1`
		}
		ps := `$p = Start-Process -FilePath cmd.exe -Verb RunAs -Wait -PassThru -WindowStyle Hidden -ArgumentList '/D','/S','/C','` +
			strings.ReplaceAll(inner, "'", "''") + `'; exit $p.ExitCode`
		return "powershell", []string{"-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", ps}
	default:
		if spec.Cwd != "" {
			command = "cd " + quoteSh(spec.Cwd) + " && " + command
		}
		return "pkexec", []string{"/bin/sh", "-c", command}
	}
}

func elevatedCommand(spec JobSpec, dir string) *exec.Cmd {
	name, args := elevatedArgs(runtime.GOOS, spec, dir)
	return exec.Command(name, args...)
}
