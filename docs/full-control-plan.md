# jarvis-hunter: full-control plan (re-scoped 22 Dec 2026)

Status: M0 and M1 built (see section 8). Later milestones are still proposals.
Sources read: github.com/zainarif00456/jarvis-hunter @ 3439e99 (v0.1.0) and the private Jarvis repo (`server/jarvis/hosts/*`, `tools/hosts.py`, `media/streams.py`).

## 1. What exists today (verified in code)

Host (Go, pure, CGO off, one binary):
- One outbound WSS to `/ws/host`; hello -> pending/approve/token -> `ready` -> identity sweep. No listening port. Reconnects with backoff + jitter.
- Protocol v1: JSON text frames (`req`/`res`/`evt`/`cancel`/`end`) + binary frames `[channel][idlen][id][payload]`, channels PTY=1, Video=2 (fMP4), File=3.
- Ops (`internal/agent/session.go:43`): `exec`, `file.get`, `file.put`, `fs.list`, `ps.list`, `ps.kill`, `app.launch`, `app.close`, `screenshot`, `camera.*`, `sysinfo`, `console.set`, `disconnect`, `pty.open/resize/close`.
- `exec` = one command line, cwd, timeout (default 120 s), optional `visible` (terminal on the host's screen for sudo). No env, no stdin, no background/long-running jobs, no process handle that survives the call.
- Screenshot = one-shot external tool (screencapture / PowerShell GDI / grim,scrot,...) -> PNG. No stream, no input injection of any kind.
- Visible-to-the-person pieces: `ui/indicator.go` = AppleScript `display dialog` with a Disconnect button (Mac), a PowerShell WinForms window (Windows), zenity/yad/kdialog (Linux). Windows console is hidden only if config `ConsoleVisible=false`; a console-subsystem exe shows a black window first at launch.
- Existing flags: `--background`, `--hidden`, `--no-indicator`, `autostart install`.
- CI: Mac universal DMG (ad-hoc signed, not notarized), Windows x64/arm64 exe, Linux deb; `CGO_ENABLED=0` cross-compile gate.

Server (Python):
- `HostService.serve(ws)` is the door (owner switch, token, invite code, approval). `HostConn.call(op,args)` is request/response; `_bin` listeners per (channel, id) take binary frames.
- MCP tools today: `host_run, host_upload, host_download, host_files, host_processes, host_kill, host_app_launch/close, host_screenshot, host_console, host_disconnect, host_camera_list/relay, host_info, hosts_*`.
- `media/streams.py` already turns an fMP4 byte stream into init segment + 1 s keyframe fragments for browser MediaSource viewers, shared by many viewers, with idle stop and reconnect. Camera relay already pushes host video over ChVideo into it.

Gaps that matter: no durable jobs, no env/stdin, no streaming-output tool for Jarvis, no dir/recursive transfer, no resumable transfer, no repo/deploy helpers, no screen stream, no input channel, no first-run permission checklist.

## 2. Pillar 1 (first priority): Jarvis has complete, dependable control

Goal: Jarvis can carry out multi-step real work on a host (clone a repo, edit, build, deploy, move data) and know exactly what happened, even across a flaky connection.

### 2.1 Host ops to add (protocol v2, all additive; v1 ops keep working)
1. `job.start {argv|command, cwd, env, stdin, shell, timeout_s?, tty?}` -> `job_id`. The host owns the process, not the connection. Output is appended to a ring buffer + on-disk log (`<config>/jobs/<id>/{out,err,meta.json}`). Survives WSS drops and host-app reconnects (the child is detached; on host restart, jobs are rediscovered from meta.json).
2. `job.status`, `job.output {since_offset}` (cursor-based, so a reconnect never loses or duplicates output), `job.write_stdin`, `job.signal {INT|TERM|KILL}`, `job.list`, `job.wait {timeout}`. `exec` stays as the quick path and becomes a thin wrapper over a job.
3. `fs.*` complete set: `fs.stat`, `fs.read {range}`, `fs.write {atomic, mode}`, `fs.mkdir`, `fs.move`, `fs.copy`, `fs.delete {recursive}`, `fs.chmod`, `fs.tree`, `fs.glob`, `fs.watch` (optional later). All paths absolute-or-cwd-resolved on the host.
4. Transfers: directory transfer as streamed tar (zstd if available) with per-file sha256 manifest; resumable via `offset` + sha check; parallel streams multiplexed on the existing File channel. Host-to-host moves are routed server-side (A -> server -> B, never stored).
5. `env.get / which / sysinfo+` (toolchains present: git, node, python, docker, go; disk, battery, network) so Jarvis plans before acting.
6. `git.*` and `deploy.*` are NOT new host ops: Jarvis just runs `git`, `ssh`, `docker`, etc. as jobs. Value is in jobs + fs being reliable. One optional helper: `repo.status` (branch, dirty, ahead/behind) for cheap checks.
7. `net.fetch {url, dest}` so a host can download a release/artifact itself (saves a round trip through Jarvis).
8. Elevation: unchanged rule. `visible` jobs open a terminal on the host; the sudo/admin password is typed by the person there, never sent by Jarvis. Add `job.start {elevate:true}` that triggers the OS prompt (macOS `osascript ... with administrator privileges`, Windows UAC via a visible elevated child, Linux `pkexec`) and fails clearly if nobody answers. Unattended elevation is only possible if Zain pre-installs the host as a service / LaunchDaemon (opt-in, see 5).
9. Reliability: protocol-level `resume` (session id + last acked server seq) so a dropped socket mid-request replays the result; application ping stays at 20 s; add per-request `idempotency_key` so retried `file.put` / `job.start` don't double-run.

### 2.2 Server side (private repo)
- New tools: `host_job_start`, `host_job_output`, `host_job_wait`, `host_job_signal`, `host_job_input`, `host_fs` (stat/mkdir/move/copy/delete/tree/glob), `host_sync` (dir upload/download, host-to-host), `host_env`. Existing tools remain.
- `HostConn.call` gets streaming (`evt`) listeners surfaced to the tool layer, plus reconnect-aware waiting: a tool waiting on a job survives the host reconnecting (job ids are stable).
- Task-level "workspace" concept: Jarvis keeps a named working dir per host + a rolling plan/log, so a deployment spanning an hour of tool calls stays coherent. Stored in the host store, not on the host.
- Audit: every job/fs/transfer already goes to the host's local action log; add the same entries server-side (who asked: Zain's request id) so Zain can review "what did Jarvis do on the office Mac".
- Safety rails Jarvis enforces itself (policy, not protocol limits): dry-run summary before destructive `fs.delete` recursive / `rm -rf` / force-push; per-host "allow-list of roots" optional; kill switch = the existing door switch + `host_disconnect`.
- Tests: extend `tests/support/hosts_rig.py` with a fake host that drops mid-job to prove resume/offset semantics.

### 2.3 Milestone 1 (first build, small enough to review in one sitting)
Host: `job.*` (start/status/output/wait/signal/stdin) with on-disk logs and reconnect survival, `fs.stat/mkdir/move/copy/delete`, protocol `v:2` negotiated in hello, v1 server still works. First-run permission checklist (section 4) as a console/dialog screen, because it is cheap and Zain asked for it.
Server: `host_job_*` + `host_fs` tools, reconnect-aware waits, hosts_rig tests.
Acceptance test (real, scripted): on a host, clone a repo, run its build as a job, kill the host's WSS mid-build, reconnect, collect full output, upload an artifact, run a deploy command, verify sha256. Run on Linux here, then on Mac.
Not in M1: directory sync, host-to-host, elevation helper, service install.

## 3. Pillar 2: human remote desktop (same connection, built after M1)

Reuse, do not reinvent:
- Video: new op `screen.start {display, fps, max_width, bitrate, quality}` / `screen.stop`, host runs ffmpeg exactly like `camera.start` (avfoundation / gdigrab (or ddagrab) / x11grab or pipewire) and writes fMP4 on ChVideo (new stream-kind tag so the server tells screen from camera). Server feeds the existing `Mp4Splitter`/stream hub, so the Jarvis web UI viewer is the same MediaSource player used for cameras. First version = H.264 over WSS (works anywhere ngrok/Cloudflare does, ~1 s latency, fine for "see and drive"). Later: low-latency path (WebRTC via pion, hardware encode, 30-60 fps, adaptive bitrate) behind the same ops, only if latency feels bad.
- Input: new binary channel `ChInput=4` (compact packed events: pointer move/button/wheel, key down/up with scancode + unicode text, touch/gesture, clipboard text) from viewer -> server -> host, coalesced to ~60 Hz for moves. Host injects: Windows `SendInput` (pure Go syscall, same style as the existing `user32` calls); Linux X11 via XTEST (pure Go `xgb`) and Wayland via libei/uinput (needs /dev/uinput access, honest limitation); macOS `CGEventPost` which needs CGO or purego (`ebitengine/purego` is already in go.sum, so we can call CoreGraphics without CGO and keep the cross-compile gate).
- Display model: `display.list` (multiple monitors + scale), coordinates sent normalized 0..1 per display so the viewer never needs the host resolution. Multi-host "switch screens" = viewer picks a host id; one viewer can hold several streams.
- Gestures for later (phone): the input channel already carries `gesture {kind, dx, dy, fingers}`; host maps them per OS (macOS: Ctrl+Left/Right for desktop swipe, Mission Control = Ctrl+Up, etc.; Windows: Win+Ctrl+Left/Right). Documented, not built.
- Clipboard sync and file drag-drop: stage 3.
- Security: viewer session needs an explicit "open control" grant from Zain (separate from "door open"), a view-only mode, idle timeout, and an input kill switch on the host (hotkey, e.g. Ctrl+Alt+Shift+J, plus tray item).

Server: `/ws/viewer` (authenticated like the Jarvis UI, not the host door), `host_screen_start/stop` tools (Jarvis can also look at the live screen and drive it for GUI-only tasks: click/type/screenshot loop), per-viewer input authorization, recording optional.

## 4. Invisible host + first-run permission prompting (Zain's rule: ask clearly, he grants)

Invisible while running:
- Windows: build with `-ldflags -H=windowsgui` so no console ever appears; log to file; tray icon optional (see consent). Replace the PowerShell WinForms indicator.
- macOS: ship as a `.app` with `LSUIElement=true` (no Dock icon, no menu-bar item unless chosen), launched by a LaunchAgent; replace `osascript display dialog`.
- Linux: systemd user service; no dialog.
- Consent that is not obtrusive: the person/owner sees a one-time enrolment screen at install, then a quiet tray/menu-bar icon (configurable: shown, or hidden) and the local action log `~/.jarvis-host/actions.log`, plus an optional notification when a session opens. Default for Zain's own machines: no indicator at all, log only (his explicit ask). For anyone else's machine (his brother's PC) I recommend keeping the tray icon + a one-line toast on session start, because silent control of a non-owner's computer is the line between support tool and spyware; Zain's call per host (`indicator: none|tray|toast|dialog` per-host setting, default `tray`).

First-run permission checklist (new `jarvis-host setup`, also runs automatically on first launch, GUI window once, then never again):
- Shows exactly what is being asked and why, with live status per row (granted / not granted) and an "Open settings" button each:
  - macOS: Screen Recording (live view, screenshots), Accessibility (mouse/keyboard injection), Full Disk Access (reading Documents/Desktop/Mail etc. for file ops), Automation (app launch/close), Input Monitoring if key capture needed, Camera/Microphone (camera relay), Notifications. Detect via `CGPreflightScreenCaptureAccess`, `AXIsProcessTrusted`, test reads of protected folders.
  - Windows: no per-feature prompts; shows "Run at login", firewall/proxy reachability, and "can control elevated windows" (needs the optional service/UAC-bypass-free elevated helper; otherwise input into elevated windows and the secure desktop/lock screen is blocked by UIPI).
  - Linux: X11 vs Wayland session; Wayland needs the portal prompt for screen capture (xdg-desktop-portal, one-time "allow") and uinput/libei access for input; checks `/dev/uinput`, ffmpeg presence.
- Reports the granted set to the server in `identity` (`capabilities`), so Jarvis knows before it tries and can tell Zain "the office Mac is missing Accessibility".

## 5. Risks and honest limits
- macOS TCC grants are tied to the app's code identity. Ad-hoc/unsigned builds get a new identity per build, so every update can silently revoke Screen Recording/Accessibility. Fix = Apple Developer ID signing + notarization (needs a paid Apple developer account, certificate in CI secrets). Until then: stable bundle id + keep the same ad-hoc signing identity is not reliable; expect re-grants per update. Recommendation: do signing before relying on it remotely.
- macOS cannot be granted remotely: if a permission is missing and Zain is not at the machine, remote control of that feature is impossible. Grant everything at setup, and keep the app signed so it stays granted.
- macOS Sequoia+ re-prompts monthly for Screen Recording on some capture APIs; plan to handle the prompt text and have the setup screen show "expires soon" if detectable.
- Windows: UIPI blocks injected input into elevated apps, UAC prompts and the lock screen unless the host runs elevated/as a service; Defender/SmartScreen will flag an unsigned exe (code-signing cert or Azure Trusted Signing needed). Windows ARM needs its own ffmpeg build.
- Linux Wayland: capture and input are deliberately gated by the compositor; some compositors (GNOME) need a portal prompt per session unless a persistent permission is stored; headless/locked sessions have no screen to stream.
- Locked screen / logged-out sessions: host running as a user process cannot see or control the login window. Needs LaunchDaemon/system service + helper (later, opt-in).
- Tunnel: ngrok works for WSS but adds latency and its free tier has limits; for the video path Tailscale or Cloudflare Tunnel would be better. Not required for M1; revisit at stage 3. Note ngrok is a single point of failure for "depend on this while away", so add a documented fallback.
- Reliability when Zain depends on it: auto-update with signed releases and rollback, watchdog (service restarts the agent), reconnect with resume, heartbeat alerts to Jarvis ("host went silent 3 min ago"), battery/sleep handling (caffeinate / SetThreadExecutionState while a session or job is active; wake-on-LAN is out of scope).
- Safety: this gives Jarvis and a viewer deep reach into real machines. Keep: door default closed, per-session open, owner approval, local action log, separate view/control grants, hard kill switch, no Jarvis-typed admin passwords.
- ffmpeg is a runtime dependency today (found next to the app or on PATH): bundle per-OS ffmpeg in the DMG/installer or screen/camera streaming fails on clean machines.

## 6. Staged build plan
- M0 (small, safe, can ship anytime): `-H=windowsgui`, `.app` with LSUIElement, quiet default indicator setting, `jarvis-host setup` permission checklist, `capabilities` in identity. Fixes Zain's "no dialog / no black console" complaint.
- M1: Jarvis control core, section 2.3.
- M2: Full fs + directory/resumable transfer + host-to-host + elevation helper + `net.fetch` + server-side workspace/audit.
- M3: Live screen (`screen.start`, viewer page in Jarvis UI, multi-display), view-only first.
- M4: Input channel + injection per OS + control grant + kill switch; Jarvis GUI-driving tools (click/type/look loop).
- M5: Hardening: Developer ID signing + notarization, Windows signing, bundled ffmpeg, auto-update, service/daemon mode (lock screen + unattended elevation), better tunnel.
- Later (documented only, not built): phone client (touch to pointer/gesture mapping, host switcher, macOS desktop swipe), analytics-style dashboard, WebRTC low-latency path, clipboard/drag-drop.

## 7. Decisions needed from Zain
1. Indicator policy: none for his own Macs/Linux, tray+toast for other people's machines (brother's PC)? Per-host setting OK?
2. Apple Developer account for signing/notarization (needed before M5, strongly advised before relying on it away from home)?
3. Start M0+M1 now, in that order? M0 is tiny; M1 is the real value.
4. Allow an opt-in always-on service mode (LaunchDaemon / Windows service) later for lock-screen and unattended elevation?
5. Keep ngrok for now, or move to Tailscale/Cloudflare before the video stage?

## 8. Added 23 Dec 2026 (Zain)

### 8.1 Status
- M0 (invisible host, first-run permission checklist) and M1 (durable jobs `job.*`, filesystem `fs.*`, reconnect hardening, `ops` list in hello, server tools `host.job_*` / `host.fs`) are BUILT on `main` in both repos. See the README section "Jarvis control" for the operation list.
- Defaults now: no dialog, no console, no tray. `--indicator toast|dialog` or config `indicator` brings a notice back per host.

### 8.2 Device and host detection at connection time (needed for the phone phase; designed now, built with M3/M4)
- Host side (already partly there): `hello` carries os/arch/ops/protocol; identity carries `capabilities` (OS permissions) and `indicator`. M3 adds `form` (laptop | desktop | headless | server), `displays` (id, size, scale, primary), `session_type` (x11 | wayland | aqua | windows | none), `locked` (is the screen locked), `has_input_access`.
- Viewer side: when a viewer (browser, later the phone app) opens `/ws/viewer` its hello states `kind` (phone | tablet | desktop), `touch` (bool), `pointer` (coarse | fine), `screen` (w, h, dpr), `os`, `network` hint. The server combines the two and replies with a control PROFILE: phone/tablet = touch surface (tap = click, long-press = right click, two-finger drag = scroll, pinch = zoom the view not the remote, edge/3-finger swipes = OS gestures mapped per host OS, on-screen keyboard + modifier bar, host switcher); desktop = real mouse and keyboard passthrough. The profile is chosen by the server from detected facts, never by the host, and can be overridden by the user.
- Phone client itself stays a later phase (documented only).

### 8.3 View-only is a first-class mode (M3), not a stepping stone
- A viewer session has a ROLE: `watch` or `control`. The role is set when the session is created, enforced twice: by the server (a `watch` viewer's input frames are dropped) and by the host (`screen.start {mode: "watch"}` makes the host refuse every `input.*` op for that stream, even if a buggy or hostile server sent one).
- Watch sessions are cheap and safe to leave open: no input channel allocated, lower default bitrate, many watchers per host allowed, a watcher can be promoted to control only by an explicit grant from Zain.
- Main use: Zain opens a live stream of a host and watches while Jarvis (jobs, GUI-driving tools) or somebody else works on it. Jarvis's own GUI actions are visible in the stream.
- The action log records `screen.watch` start/stop with the viewer id, so consent stays honest even though nothing shows on the host.
- Acceptance for M3: watch-only works end to end (live stream in the Jarvis UI, reconnects by itself, idle-stops) with the input code not even compiled into the path.

## 9. Status after M2-M5 (23 Dec 2026)
M2 (sync, host-to-host, elevation), M3 (watch-only screen), M4 (input with kill switch) and M5 (signed
auto-update with rollback, service mode, ffmpeg fetch, signing scripts) are built on main. Verified on
Linux/X11 with the real binary against the real server code (e2e), including input on a private Xvfb.
Windows and macOS code paths are compile-checked only. Real limits: macOS permissions follow the code
signature (needs a Developer ID to be stable); Windows elevated windows/lock screen need an elevated
or service desktop helper (not built); Wayland capture/input not supported; X11/Windows cannot detect a
password field. See the README "Limits to know".
