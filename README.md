# Jarvis Support Host

A small background app you drop onto **any computer** (a MacBook, a brother's Mac, a Windows PC, a
Linux box). It connects **outward** to your Jarvis server, so Jarvis (the brain, on your own machine)
can look after that computer: run commands, open a terminal, move files, list and close programs,
take screenshots, and use its camera. Call these machines **hosts**. It is tech support, not a doctor.

```
 host (Mac/Windows/Linux)                         Jarvis server ("Hunter")
 jarvis-host  ── WSS, outward only ───────────►  /ws/host   (door: OFF unless "accepting support hosts")
 no open port, no SSH, no static IP               host.* tools · terminal pane · camera.show · notices
```

## Download and install (for everyone else)
Open the [Releases page](../../releases/latest) and download the file for your computer:

| Computer | File | How |
|---|---|---|
| Mac (Apple silicon and Intel) | `JarvisSupportHost-<version>-mac-universal.dmg` | open it, drag **Jarvis Support Host** to Applications, then follow "First open on a Mac" |
| Windows | `JarvisSupportHost-windows-x64.exe` (ARM: `-arm64.exe`) | plain exe, no installer: double-click, follow "First open on Windows" |
| Linux (Debian/Ubuntu/Kali) | `jarvis-support-host_<version>_amd64.deb` | `sudo apt install ./jarvis-support-host_*.deb`, then run `jarvis-host` |
| Linux (other) | `jarvis-host-<version>-linux-amd64.tar.gz` | unpack, run `./jarvis-host` |

A console window opens and asks for the address of the Jarvis server once. Zain approves the computer once.

### First open on a Mac (the app is not signed yet)
macOS blocks apps that are not signed by a registered developer. This is expected; you allow it once:
1. Drag **Jarvis Support Host** into Applications and double-click it. macOS says it cannot be opened. Click **Done** (not "Move to Bin").
2. Open **System Settings > Privacy & Security**, scroll down to the Security section. It says
   *"Jarvis Support Host" was blocked*. Click **Open Anyway**, enter your Mac password, then **Open Anyway** again.
   (Older macOS: right-click the app > **Open** > **Open**.)
3. Terminal opens and asks for the server address.
4. If macOS says the app is "damaged": open Terminal and run
   `xattr -dr com.apple.quarantine "/Applications/Jarvis Support Host.app"`, then open it again.
5. Allow Camera / Screen Recording when asked (System Settings > Privacy & Security) if Jarvis needs them.

### First open on Windows
SmartScreen may say "Windows protected your PC". Click **More info > Run anyway**.

### Building the installers (GitHub Actions)
`.github/workflows/build.yml` builds on GitHub's own Mac, Windows and Linux runners. Push a tag
(`git tag v0.1.0 && git push origin v0.1.0`) to build everything and publish a Release; or Actions >
build > Run workflow for artifacts only. Signing: still a placeholder in `scripts/sign.sh`
(the workflow marks where the secrets would go).

## Run it

1. Build (or copy a build from `dist/`): `scripts/build.sh` (needs Go; no C compiler).
2. On the Jarvis server, open the door (default is closed):
   `jarvis hosts on` (or tell Jarvis "accept support hosts", or `POST /api/hosts/accepting`).
3. On the host: `./jarvis-host https://your-jarvis.example.com`
   - The server address is the **only** input. It can be the first argument, `--server URL`, or the
     `JARVIS_SERVER` environment variable. If none is given it asks once. Nothing is baked in and there
     is no default; it remembers the answer.
4. The first time, the server shows "a new support host wants to connect"; you say "approve it"
   (`hosts.approve`). Or skip that with a one-time invite: Jarvis runs `hosts.invite`, you run
   `./jarvis-host --code ABCD-2345 <server>`. After approval the host keeps a private pass and
   reconnects by itself (backoff 1s to 60s, with jitter).
5. Jarvis says "support host connected: <machine, user>" and waits. Say "show/hide the terminal" and
   Jarvis calls `host.console`.

Other flags: `--background` (detach, runs quietly), `--hidden`/`--show` (console), `--name`,
`--no-indicator`, `--fake-camera`; `jarvis-host autostart install|uninstall` (start at login),
`jarvis-host forget`. Default: console visible on first run.

Safety for whoever sits at the host (none of it limits what Jarvis can do): a banner in the console
and a **"Jarvis is connected" window with a Disconnect button** (AppleScript / PowerShell / zenity),
Ctrl+C or typing `stop` also disconnect, and an **action log** (`actions.log` in the config folder:
every command, file path, app, process and camera start, one JSON line each; never file contents or
keystrokes; passwords in URLs are redacted).

Sudo/admin: Jarvis never types or stores a password. A sudo command from Jarvis opens a terminal window
**on the host's screen** and the person there types the password; the interactive terminal detects
password prompts and Jarvis refuses to type into them.

## What Jarvis can do (server tools, all with `host=` to pick the machine)
`host.run` (streamed stdout/stderr, exit code, cwd, timeout, cancel kills the process tree),
`terminal.open host=…` (a real PTY/ConPTY in the normal terminal pane), `host.upload/download`
(SHA-256 checked, downloads land in Jarvis's Files), `host.files`, `host.processes`, `host.kill`,
`host.app_launch/app_close`, `host.screenshot`, `host.info`, `host.console`, `host.disconnect`,
`host.camera_list`, `camera.show/snapshot` (host cameras show up as "<camera> on <machine>"),
`host.camera_relay` (RTSP/HTTP camera the host can reach; login kept in memory only),
`hosts.status/accepting/approve/invite/forget`.

### Jarvis control (protocol v2): durable jobs and the filesystem
For real work (builds, deploys, git, installs, moving data) Jarvis uses **jobs**, which belong to the
host, not the connection. `host.job_start` (command or argv, cwd, env, stdin, timeout) returns an id at
once; the process is run by a detached supervisor (`jarvis-host job-run`) that writes output to
`<config>/jobs/<id>/out.log` and records the exit in `state.json`. If the link drops, or the host app
restarts, the job keeps going. Jarvis collects it with `host.job_wait` / `host.job_output` using a
**byte cursor** (repeat-safe), feeds it with `host.job_stdin`, stops it with `host.job_signal`
(INT/TERM/KILL for the whole tree), lists with `host.job_list`. A start carries a key, so a retried
start never runs twice; a job whose supervisor vanished is reported `lost`, never "running" forever.
Server calls that continue a job wait for the same host to dial back in (up to 3 minutes).
`host.fs` does stat (optional sha256), read slice, write/append (atomic, mode), mkdir, move, copy,
delete (refuses `/` and the home folder itself). The hello lists the host's `ops`, so the server knows
what each host can do. Job stdin text and file contents never go into the action log.

### Sync, moves, and elevation (M2)
`host.sync` mirrors a folder between Jarvis and a host by sha256 delta (`delete_extra`, `dry_run`);
`host.transfer` moves a file or folder host-to-host (through a temp file on the server); `host.fetch`
makes the host download a URL itself (checksum-checked). `host.job_start elevate=true` runs a job through
the OS's own prompt (pkexec / macOS administrator dialog / Windows UAC): **the person at the machine types
the password; Jarvis never sees or sends it.** (Elevation was not run live in testing: only the command builders are tested.)

### Live screen, watch only (M3)
A screen is a capture source named `screen:...` in `host.camera_list`, shown through `camera.show` /
`camera.snapshot`, listed by `host.screens`. It is a **watch-only** stream: no input path exists on it.
Capture uses ffmpeg (x11grab / avfoundation / gdigrab). On Wayland and on a machine with no screen
session the host says so instead of failing silently.

### Mouse and keyboard control (M4)
Off until Jarvis (or a person) asks with `host.control start`; it expires after idle (default 10 min),
ends with the connection, and can be killed locally at any time: `jarvis-host input off` (creates
`<config>/input.off`; `input on` re-allows, `input status` shows). Actions: move, click, double, drag,
scroll, key, hotkey, type via `host.input`. Typed text never goes to the action log, and the host refuses
to type when macOS says a password field has focus (X11 and Windows cannot tell: do not use it for
credentials; the person types those). The server picks touch gestures for a phone and a pointer map
for a computer (`/api/hosts/{id}/viewer`, role `watch` or `control`; a host without permission is forced
to watch). Drivers: X11 XTEST (pure Go), Windows SendInput, macOS CoreGraphics.

### Updates, signing, service (M5)
**Auto-update** checks the release feed (first after 3 min, then about every 6 h), downloads only when a
release's `SHA256SUMS` carries a valid ed25519 signature from the owner's release key (embedded in the
program), checks the binary against it, keeps the old file as `.old`, restarts only when no request is
running, and **rolls itself back** if the new version cannot connect within 5 minutes or fails to start
3 times. `jarvis-host update [--check|--rollback]`; `auto_update:false` in config turns it off.
The key is made with `jarvis-release keygen`; CI signs with the `RELEASE_SIGNING_KEY` secret. A release
published without it is simply never installed by hosts.
**Service mode:** `jarvis-host service install --server URL` (asks the OS for administrator rights; the
person types the password) installs a **separate** system host "<name> (service)" at boot (systemd
system unit / LaunchDaemon / Windows service), running a root-owned copy of the program with its own
folder and pass (approve it once like any host). It gives Jarvis shell, files and jobs while nobody is
logged in. It **cannot** capture the screen or send input: a boot-time service has no desktop. The
per-user app keeps doing that, so Jarvis sees two entries for one machine.
**ffmpeg:** `jarvis-host fetch-ffmpeg` (or op `ffmpeg.fetch`) downloads a pinned, sha256-checked build
into `<config>/bin` for macOS and Windows; on Linux use the package manager.

### Invisible by default, honest about access
No dialog, no console, no tray: `indicator` is `none` unless set (`--indicator toast|dialog`). Windows
builds are GUI-subsystem (no console ever; output still goes to the terminal that started it); the Mac
app is background-only (`LSUIElement`). The action log is the consent trail; `jarvis-host stop` ends
the app. On first run it shows the access it asks for (`jarvis-host setup` shows it again): Screen
Recording, Accessibility, Full Disk Access on macOS; session type, portal and `/dev/uinput` on Linux;
admin rights on Windows. It never grants or hides these; the person allows each in system settings.
The state is reported to Jarvis as `capabilities`. `JARVIS_HOST_NO_DIALOGS=1` forbids every window.

## Why Go
One static binary per OS, no runtime to install on someone else's machine; `CGO_ENABLED=0`, so all six
targets (Mac arm64/x64, Windows x64/arm64, Linux x64/arm64) cross-compile from one Linux laptop with
`go build`; first-class WebSocket/TLS/concurrency (many streams over one socket), small (~7 MB), starts
instantly. Alternatives were worse here: Python/Node need an interpreter on the host or a bundler that
cannot cross-build, Rust is a fine fit but cross-compiling to Mac/Windows needs linkers and SDKs.
Cost: no native GUI without cgo, so the indicator uses each OS's own scripting, and cameras go through
a separate ffmpeg (see Limits).

## Architecture
`cmd/jarvis-host` (flags, the one input, autostart) → `internal/agent` (dial, hello/approval/pass,
reconnect, request dispatch, cancellation) → `internal/ops` (exec, files, processes, apps,
screenshot) · `internal/term` (PTY / ConPTY) · `internal/camera` (ffmpeg) · `internal/sweep` (identity)
· `internal/ui` (console, indicator) · `internal/audit` (action log) · `internal/config` (server, id, pass).

Protocol v1 (documented on the server side in `docs/support-hosts.md`): JSON text frames
(`hello/ready/pending/refused`, `req/res/evt/cancel/end`, `identity`, `ping`) plus binary frames
`channel|idlen|id|payload` for terminal bytes, camera fMP4 and file chunks. The server side lives on
branch `feat/support-host` of `project-jarvis` (`server/jarvis/hosts/`, `tools/hosts.py`): the door
(`/ws/host`) with the **accepting** switch (default off; `jarvis hosts on|off`, tool, REST), enrolment by
approval/invite/pass (only an HMAC is stored), notices and spoken announcement on connect, host
terminals in the existing terminal pane, host cameras in the existing camera system.

## Build, USB, signing
`scripts/build.sh` (all targets → `dist/`, checksums; universal Mac binary if run on a Mac),
`scripts/build.ps1` (on Windows), `scripts/make-usb.sh <dest>` (folders mac/windows/linux with
double-click launchers and a plain-English README; optional bundled ffmpeg).
**Program signing is wired but needs certificates that do not exist yet.** `scripts/sign.sh` (Developer ID
`SIGN_IDENTITY`; Windows `WIN_SIGN_PFX`/`WIN_SIGN_PASS`) and `scripts/notarize.sh` do the work when the
secrets are set, and say "UNSIGNED" when not. Unsigned means Mac Gatekeeper and Windows SmartScreen
warn. **Important for M3/M4 on a Mac:** macOS ties Screen Recording and Accessibility permission to the
code signature. An ad-hoc signed build changes identity every build, so the grants must be repeated
after each update (and a stale grant can look on but not work). A stable Developer ID signature fixes
this; that needs an Apple Developer account. Separately, update *authenticity* (the ed25519 release
signature) is independent of Apple/Microsoft signing and is on.

## Tests
`scripts/test.sh` runs: Go unit and agent tests (fake server), a cross-compile check for all six
targets, and the end-to-end suite (`e2e/`): the real binary against a throwaway instance of the real
server code on a spare port. Server tests: `tests/integration/test_hosts.py` in the project-jarvis branch.

## Verified vs not (plain list)
Added in v0.2 (Linux x64, real binary against the real server code): durable jobs surviving a dropped
connection mid-run, cursor reads, stdin/EOF, signals, timeouts, idempotent start, `lost` detection,
filesystem toolkit, reconnect with a 15 s cap, no secrets in the action log, Windows exe is a GUI-subsystem
PE. **Compiles, not run:** the Mac permission probes (purego calls to CoreGraphics/ApplicationServices,
`job-run` on macOS/Windows, taskkill-based signals, PowerShell/AppleScript setup dialogs, the background
Mac app launcher). Treat those as unverified until run on a Mac and a Windows PC.

Verified here (Linux x64): connect, identity sweep, approval/invite/pass/reconnect, door closed by
default, commands (streaming, exit code, cwd, timeout, cancel kills children), file transfer both ways
with checksums, PTY terminal through the real terminal pane, processes/kill/launch, console switch +
persistence, fake camera enumerate + still + live fMP4 to viewers, network-camera relay login never on
disk, action log, Disconnect/Ctrl+C/`host.disconnect`, one input (arg/env/prompt, no default).
**Compiles but NOT run:** macOS (arm64/x64) and Windows (x64/arm64) binaries. So **not verified**: the
Mac and Windows indicator windows, ConPTY, Windows console hide, `screencapture`/PowerShell screenshots,
`open -a`/`start` app launching, the visible-window sudo flow (Terminal.app / cmd), real webcam
capture via avfoundation/dshow (the device-list parsers are unit-tested on sample output only),
autostart (launchd/registry/systemd), the macOS Camera/Screen-Recording permission prompts, universal
binary (needs `lipo` on a Mac). Linux webcam hardware and the Linux indicator (needs zenity/yad/kdialog
and a desktop) were not exercised either: this machine had no camera or display session.

## Limits to know
- **Windows:** input into elevated windows, UAC prompts and the lock screen is blocked for a normal
  per-user app; only a service or elevated process reaches them, and service mode here has no desktop.
- **Wayland:** screen capture is not supported yet (a portal flow is needed) and input needs `/dev/uinput`.
- **Runtime-unverified:** Windows (SendInput, service, gdigrab, UAC) and macOS (Quartz input, avfoundation,
  launchd, osascript elevation, TCC) are compile-checked only. Linux/X11 is the verified path.
- Not built: the human viewer UI (browser/desktop/phone). The server REST and role layer exist.
- ffmpeg: fetch-on-demand (pinned URLs can disappear; update `camera.Pins`), not bundled.
- Cameras need **ffmpeg** on the host (next to the app, in `bin/`, or on PATH); video only (no audio).
- A relayed camera's login is in memory only, but is visible to other users on the host in the ffmpeg
  command line while streaming.
- Hiding the console: Windows hides the window; on Mac/Linux it mutes output (use `--background` to detach).
- On macOS the user must grant Screen Recording (screenshots) and Camera permission the first time.
- The host trusts the server it was pointed at completely (that is the point); use https/wss over the internet.
