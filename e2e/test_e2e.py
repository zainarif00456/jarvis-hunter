"""The host app, for real, against the real server code: connect, identity sweep, commands, files,
terminal, cameras (fake camera), console switch, disconnect and reconnect."""

from __future__ import annotations

import asyncio
import getpass
import hashlib
import json
import os
import shutil
import signal
import socket
import subprocess
from collections.abc import AsyncIterator
from contextlib import asynccontextmanager
from pathlib import Path
from typing import Any

import pytest

from jarvis.hosts.service import HostConn, HostError
from tests.support.hosts_rig import Rig, serving, wait_for

pytestmark = pytest.mark.asyncio


class HostProc:
    def __init__(self, binary: Path, rig: Rig, home: Path, *extra: str, env_extra: dict[str, str] | None = None) -> None:
        self.home = home
        home.mkdir(parents=True, exist_ok=True)
        env = {**os.environ, "JARVIS_HOST_HOME": str(home), "SHELL": "/bin/sh", "JARVIS_HOST_FAKE_CAMERA": "1", "JARVIS_HOST_NO_DIALOGS": "1", **(env_extra or {})}
        self.log = (home / "stdout.txt").open("wb")
        self.proc = subprocess.Popen(  # noqa: S603
            [str(binary), "--no-indicator", "--server", rig.base, *extra],
            env=env, stdout=self.log, stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL,
        )

    @property
    def output(self) -> str:
        self.log.flush()
        return (self.home / "stdout.txt").read_text(errors="replace")

    @property
    def action_log(self) -> str:
        p = self.home / "actions.log"
        return p.read_text() if p.exists() else ""

    def stop(self) -> None:
        if self.proc.poll() is None:
            self.proc.send_signal(signal.SIGINT)
            try:
                self.proc.wait(8)
            except subprocess.TimeoutExpired:
                self.proc.kill()
        self.log.close()


@asynccontextmanager
async def connected(tmp_path: Path, host_bin: Path, *extra: str, env_extra: dict[str, str] | None = None) -> AsyncIterator[tuple[Rig, HostProc, HostConn]]:
    async with serving(tmp_path) as rig:
        await rig.rt.hosts.set_accepting(True)
        host = HostProc(host_bin, rig, tmp_path / "hosthome", *extra, env_extra=env_extra)
        try:
            await wait_for(lambda: rig.rt.hosts.pending, 15, "the new host to ask for approval")
            await rig.tool("hosts.approve", host="")
            conn = await wait_for(lambda: next(iter(rig.rt.hosts.hosts.values()), None), 15, "host connected")
            await wait_for(lambda: conn.identity and conn.cameras, 15, "identity sweep and camera list")
            yield rig, host, conn
        finally:
            host.stop()


async def test_door_closed_by_default_keeps_the_host_out(tmp_path: Path, host_bin: Path) -> None:
    async with serving(tmp_path) as rig:
        host = HostProc(host_bin, rig, tmp_path / "h")
        try:
            await wait_for(lambda: "refused" in host.action_log, 10, "the host to be turned away")
            assert rig.rt.hosts.hosts == {} and rig.rt.hosts.pending == {}
            assert host.proc.poll() is None, "the host keeps trying quietly instead of crashing"
            assert "not accepting" in host.output
        finally:
            host.stop()


async def test_full_session(tmp_path: Path, host_bin: Path) -> None:
    async with connected(tmp_path, host_bin) as (rig, host, conn):
        # --- identity sweep --------------------------------------------------------------
        ident = conn.identity
        assert ident["user"] == getpass.getuser()
        assert ident["hostname"] == socket.gethostname() or ident["hostname"]
        assert ident["os"] == "linux" and ident["arch"] in {"amd64", "arm64"}
        assert ident["os_version"] and ident["uptime_s"] > 0 and isinstance(ident["is_admin"], bool)
        assert isinstance(ident["addresses"], list)
        status = await rig.tool("hosts.status")
        assert status.accepting and status.hosts[0]["user"] == getpass.getuser()
        assert "support host" in rig.rt.hosts.render_context()

        # --- commands --------------------------------------------------------------------
        out = await rig.tool("host.run", command="echo hello-$((6*7)); echo err >&2; pwd", cwd=str(tmp_path))
        assert out.exit_code == 0 and "hello-42" in out.stdout and out.stderr.strip() == "err"
        assert out.cwd == str(tmp_path) and str(tmp_path.resolve()) in out.stdout.replace("\n", " ") + str(tmp_path)
        assert (await rig.tool("host.run", command="exit 9")).exit_code == 9
        marker = tmp_path / "child-survived"
        long = asyncio.create_task(rig.tool("host.run", command=f"(sleep 2; touch {marker}) & sleep 120", timeout_s=300))
        await asyncio.sleep(0.8)
        long.cancel()
        t0 = asyncio.get_running_loop().time()
        done = await rig.tool("host.run", command="echo after-cancel")
        assert "after-cancel" in done.stdout and asyncio.get_running_loop().time() - t0 < 5
        await asyncio.sleep(3)
        assert not marker.exists(), "the cancelled command's child process kept running on the host"
        timed = await rig.tool("host.run", command="sleep 30", timeout_s=1)
        assert timed.timed_out

        # --- files, both ways ------------------------------------------------------------
        src = tmp_path / "proj" / "payload.bin"
        src.write_bytes(os.urandom(3_000_000))
        target = str(tmp_path / "hostside" / "deep" / "payload.bin")
        moved = await rig.tool("host.upload", local_path=str(src), remote_path=target)
        assert Path(target).read_bytes() == src.read_bytes() and moved.size == 3_000_000
        got = await rig.tool("host.download", remote_path=target)
        assert hashlib.sha256(Path(got.saved_at).read_bytes()).hexdigest() == hashlib.sha256(src.read_bytes()).hexdigest()
        assert got.shared_id
        listing = await rig.tool("host.files", path=str(Path(target).parent))
        assert [e["name"] for e in listing.entries] == ["payload.bin"]
        with pytest.raises(HostError, match="exists|No such|no such"):
            await rig.tool("host.upload", local_path=str(src), remote_path=target, overwrite=False)
        with pytest.raises(HostError):
            await rig.tool("host.download", remote_path=str(tmp_path / "nope.bin"))

        # --- processes and apps ----------------------------------------------------------
        procs = await rig.tool("host.processes", filter="jarvis-host")
        assert any(p["pid"] == host.proc.pid for p in procs.processes)
        victim = subprocess.Popen(["sleep", "300"])  # noqa: S607
        try:
            await rig.tool("host.kill", pid=victim.pid, force=True)
            assert victim.wait(5) != 0
        finally:
            victim.kill()
        with pytest.raises(HostError, match="not a valid target|itself"):
            await rig.tool("host.kill", pid=host.proc.pid)
        launched = await rig.tool("host.app_launch", app="true")
        assert "opened" in launched.detail

        # --- screenshot: works where a screen tool exists, otherwise says why ------------
        try:
            shot = await rig.tool("host.screenshot")
            assert Path(shot.saved_at).read_bytes()[:4] == b"\x89PNG"
        except HostError as exc:
            assert "screenshot" in str(exc) or "tried" in str(exc), str(exc)

        # --- terminal: the pane's terminal, but on the host ------------------------------
        term = await rig.tool("terminal.open", host=conn.hostname, cwd=str(tmp_path))
        session = rig.rt.terminals.get(term.terminal)
        assert session is not None and session.cwd == str(tmp_path)
        typed = await rig.tool("terminal.type", terminal=term.terminal, text="echo pty-$((8*8)); tty", wait_s=6)
        assert "pty-64" in session.screen_text() and "/dev/pts" in session.screen_text()
        assert typed.status in {"done", "running"}
        session.resize(120, 40)
        await rig.tool("terminal.close", terminal=term.terminal)
        await wait_for(lambda: session.closed, 10, "the terminal to close")

        # --- console switch --------------------------------------------------------------
        hidden = await rig.tool("host.console", visible=False)
        assert "hidden" in hidden.detail
        assert json.loads((host.home / "config.json").read_text())["console_visible"] is False
        await rig.tool("host.console", visible=True)

        # --- the action log on the host records what Jarvis did --------------------------
        log = host.action_log
        for needle in ("echo hello-$((6*7))", '"action":"file.put"', '"action":"file.get"', '"action":"pty.open"', '"action":"connected"'):
            assert needle in log, needle
        assert "payload.bin" in log and src.read_bytes()[:16].hex() not in log  # names yes, contents never
        assert (host.home / "actions.log").stat().st_mode & 0o077 == 0


@pytest.mark.skipif(shutil.which("ffmpeg") is None, reason="ffmpeg is not available")
async def test_camera_enumerate_snapshot_and_live_stream(tmp_path: Path, host_bin: Path) -> None:
    async with connected(tmp_path, host_bin) as (rig, _host, conn):
        listed = await rig.tool("host.camera_list")
        assert listed.cameras and listed.cameras[0]["name"].startswith("Test Pattern on ")
        cams = await rig.tool("camera.list")
        assert any("Test Pattern" in c["name"] and c["kind"] == "host" for c in cams.cameras)
        snap = await rig.tool("camera.snapshot", camera="test pattern")
        assert Path(snap.media["saved_at"]).read_bytes()[:3] == b"\xff\xd8\xff"
        cam = rig.rt.media.registry.all()[0]
        live, why = await rig.rt.media.streams.wait_live(cam, 25)
        assert live, why
        viewer = rig.rt.media.streams.watch(cam)
        seen: list[str] = []
        total = 0
        while len(seen) < 4:
            msg = await asyncio.wait_for(viewer.get(), 15)
            assert msg is not None
            seen.append(msg.json["type"] if msg.kind == "json" else "bin")
            total += len(msg.data)
        assert "init" in seen and total > 5000
        viewer.leave()
        await rig.rt.media.streams.drop(cam.id)
        # relaying a network camera: login stays in memory, never in a file or in the host's log
        await rig.tool("host.camera_relay", name="Garage", address="10.255.255.1", username="admin", password="relay-secret-77")
        assert rig.rt.media.registry.resolve("garage").kind == "host"
        for path in [*rig.rt.paths.root.rglob("*"), *(_host.home).rglob("*")]:
            if path.is_file() and path.stat().st_size < 3_000_000:
                assert b"relay-secret-77" not in path.read_bytes(), path
        assert conn.cameras


async def test_disconnect_and_reconnect_without_asking_again(tmp_path: Path, host_bin: Path) -> None:
    async with connected(tmp_path, host_bin) as (rig, host, conn):
        first_id = conn.id
        assert (await rig.tool("host.run", command="echo one")).exit_code == 0
        # the server drops the connection (network blip / server restart): the host comes back by itself
        await conn.shutdown("test: network blip")
        await wait_for(lambda: first_id not in rig.rt.hosts.hosts, 5, "the drop to be noticed")
        back = await wait_for(lambda: rig.rt.hosts.hosts.get(first_id), 20, "the host to reconnect on its own")
        assert back is not conn and not rig.rt.hosts.pending, "reconnect must not need approval again"
        await wait_for(lambda: back.identity, 10, "the sweep again")
        assert "two" in (await rig.tool("host.run", command="echo two")).stdout
        assert host.output.count("CONNECTED") >= 2

        # closing the door drops the host; reopening lets its pass back in
        await rig.rt.hosts.set_accepting(False)
        await wait_for(lambda: not rig.rt.hosts.hosts, 10, "the host to be dropped")
        assert host.proc.poll() is None
        await rig.rt.hosts.set_accepting(True)
        await wait_for(lambda: rig.rt.hosts.hosts, 90, "the host to come back after the door reopened")


async def test_jarvis_can_send_the_host_away_and_the_user_can_stop_it(tmp_path: Path, host_bin: Path) -> None:
    async with connected(tmp_path, host_bin) as (rig, host, _conn):
        await rig.tool("host.disconnect")
        assert await asyncio.get_running_loop().run_in_executor(None, host.proc.wait, 10) == 0
        assert "Disconnected" in host.output
    (tmp_path / "second").mkdir()
    async with connected(tmp_path / "second", host_bin) as (rig, host, _conn):
        host.proc.send_signal(signal.SIGINT)  # the person at the machine presses Ctrl+C
        assert await asyncio.get_running_loop().run_in_executor(None, host.proc.wait, 10) == 0
        await wait_for(lambda: not rig.rt.hosts.hosts, 10, "the server to notice")
        with pytest.raises(HostError, match="no support host"):
            await rig.tool("host.run", command="echo")


async def test_the_one_input_is_the_server_address(tmp_path: Path, host_bin: Path) -> None:
    async with serving(tmp_path) as rig:
        await rig.rt.hosts.set_accepting(True)
        env = {**os.environ, "JARVIS_HOST_HOME": str(tmp_path / "h"), "JARVIS_SERVER": rig.base}
        # no argument, no flag: the environment variable is enough
        proc = subprocess.Popen([str(host_bin), "--no-indicator"], env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, stdin=subprocess.DEVNULL)  # noqa: S603
        try:
            await wait_for(lambda: rig.rt.hosts.pending, 15, "a host that was given the address by environment")
        finally:
            proc.terminate()
        # and with nothing at all it refuses to guess a server (no default, nothing baked in)
        bare = subprocess.run([str(host_bin), "--no-indicator"], env={**os.environ, "JARVIS_HOST_HOME": str(tmp_path / "h2"), "JARVIS_SERVER": ""}, capture_output=True, text=True, stdin=subprocess.DEVNULL, timeout=10)  # noqa: S603
        assert bare.returncode == 2 and "No server address" in bare.stderr
        # and it remembers the address once it has been given
        cfg: dict[str, Any] = json.loads((tmp_path / "h" / "config.json").read_text())
        assert cfg["server"] == rig.base and len(cfg["host_id"]) == 32


async def test_durable_jobs_survive_a_dropped_connection(tmp_path: Path, host_bin: Path) -> None:
    """Start a build-like job, cut the connection in the middle, and still collect all of it."""
    async with connected(tmp_path, host_bin) as (rig, host, conn):
        assert "job.start" in conn.describe()["ops"], "the host should advertise durable jobs"
        started = await rig.tool("host.job_start", command="echo step-one; sleep 3; echo step-two; exit 7")
        assert started.state in {"running", "starting"} and started.id
        first = await rig.tool("host.job_output", id=started.id)
        # the link dies while the job runs
        first_id = conn.id
        await conn.shutdown("test: network blip mid-job")
        await wait_for(lambda: first_id not in rig.rt.hosts.hosts, 5, "the drop to be noticed")
        # job_wait is called while the host is away: it waits for it, then carries on
        done = await rig.tool("host.job_wait", id=started.id, timeout_s=60, since=first.next)
        assert done.done and done.state == "exited" and done.exit_code == 7, done
        assert "step-two" in done.data
        whole = await rig.tool("host.job_output", id=started.id, since=0)
        assert whole.data == "step-one\nstep-two\n", whole.data
        listed = await rig.tool("host.job_list")
        assert any(j["id"] == started.id for j in listed.jobs)
        assert "job.start" in host.action_log


async def test_jobs_stdin_signal_and_filesystem(tmp_path: Path, host_bin: Path) -> None:
    async with connected(tmp_path, host_bin) as (rig, host, conn):
        cat = await rig.tool("host.job_start", command="cat")
        await rig.tool("host.job_stdin", id=cat.id, data="hello from jarvis\n", eof=True)
        done = await rig.tool("host.job_wait", id=cat.id, timeout_s=20)
        assert done.exit_code == 0 and done.data == "hello from jarvis\n"

        sleeper = await rig.tool("host.job_start", argv=["sleep", "60"])
        await rig.tool("host.job_signal", id=sleeper.id, signal="TERM")
        ended = await rig.tool("host.job_wait", id=sleeper.id, timeout_s=20)
        assert ended.done and ended.signal == "TERM"

        d = tmp_path / "work"
        w = await rig.tool("host.fs", action="write", path=str(d / "a" / "run.sh"), data="echo deployed\n", parents=True, mode="755")
        assert w.result["written"] == 14
        st = await rig.tool("host.fs", action="stat", path=str(d / "a" / "run.sh"), hash=True)
        assert st.result["exists"] and st.result["size"] == 14 and st.result["sha256"]
        run = await rig.tool("host.job_start", command=str(d / "a" / "run.sh"), cwd=str(d))
        assert (await rig.tool("host.job_wait", id=run.id, timeout_s=20)).data == "deployed\n"
        await rig.tool("host.fs", action="copy", from_path=str(d / "a"), to_path=str(d / "b"))
        assert (d / "b" / "run.sh").exists()
        await rig.tool("host.fs", action="delete", path=str(d), recursive=True)
        assert not d.exists()
        # a secret sent on stdin or written to a file never lands in the action log
        assert "hello from jarvis" not in host.action_log


async def test_folder_sync_delta_and_fetch_and_elevation_wrapper(tmp_path: Path, host_bin: Path) -> None:
    import hashlib
    import http.server
    import threading

    async with connected(tmp_path, host_bin) as (rig, host, conn):
        local = tmp_path / "proj"
        (local / "src" / "deep").mkdir(parents=True)
        (local / "a.txt").write_text("alpha")
        (local / "src" / "b.py").write_text("print('b')\n")
        (local / "src" / "deep" / "c.txt").write_text("gamma")
        remote = tmp_path / "remote-proj"
        dry = await rig.tool("host.sync", direction="up", local_dir=str(local), remote_dir=str(remote), dry_run=True)
        assert dry.sent == 3 and not remote.exists()
        first = await rig.tool("host.sync", direction="up", local_dir=str(local), remote_dir=str(remote))
        assert first.sent == 3 and (remote / "src" / "deep" / "c.txt").read_text() == "gamma"
        # nothing changed: nothing travels
        again = await rig.tool("host.sync", direction="up", local_dir=str(local), remote_dir=str(remote))
        assert again.sent == 0 and again.unchanged == 3
        # one change travels alone; an extra remote file is removed only when asked
        (local / "a.txt").write_text("alpha-2")
        (remote / "stale.txt").write_text("old")
        delta = await rig.tool("host.sync", direction="up", local_dir=str(local), remote_dir=str(remote), delete_extra=True)
        assert delta.sent == 1 and delta.files == ["a.txt"] and delta.deleted == 1
        assert (remote / "a.txt").read_text() == "alpha-2" and not (remote / "stale.txt").exists()
        # and back down into a fresh folder
        back = tmp_path / "back"
        down = await rig.tool("host.sync", direction="down", local_dir=str(back), remote_dir=str(remote))
        assert down.sent == 3 and (back / "src" / "b.py").read_text() == "print('b')\n"

        # the host downloads a file by itself, checked by sha256
        payload = b"release-bytes-123"
        srv_dir = tmp_path / "www"
        srv_dir.mkdir()
        (srv_dir / "rel.bin").write_bytes(payload)
        handler = lambda *a, **k: http.server.SimpleHTTPRequestHandler(*a, directory=str(srv_dir), **k)  # noqa: E731
        httpd = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=httpd.serve_forever, daemon=True).start()
        try:
            url = f"http://127.0.0.1:{httpd.server_address[1]}/rel.bin"
            ok = await rig.tool("host.fetch", url=url, path=str(tmp_path / "dl" / "rel.bin"), sha256=hashlib.sha256(payload).hexdigest())
            assert ok.result["size"] == len(payload)
            with pytest.raises(HostError):
                await rig.tool("host.fetch", url=url, path=str(tmp_path / "dl" / "bad.bin"), sha256="0" * 64)
            assert not (tmp_path / "dl" / "bad.bin").exists()
        finally:
            httpd.shutdown()


async def test_host_to_host_transfer(tmp_path: Path, host_bin: Path) -> None:
    """Two real host processes; a folder moves from one to the other through the server."""
    async with serving(tmp_path) as rig:
        await rig.rt.hosts.set_accepting(True)
        a = HostProc(host_bin, rig, tmp_path / "homeA", "--name", "host-a")
        await wait_for(lambda: rig.rt.hosts.pending, 15, "host A to ask")
        await rig.tool("hosts.approve", host="")
        await wait_for(lambda: len(rig.rt.hosts.hosts) == 1, 15, "A connected")
        b = HostProc(host_bin, rig, tmp_path / "homeB", "--name", "host-b")
        try:
            await wait_for(lambda: rig.rt.hosts.pending, 15, "host B to ask")
            await rig.tool("hosts.approve", host="")
            await wait_for(lambda: len(rig.rt.hosts.hosts) == 2, 15, "B connected")
            names = {c.name: c.id for c in rig.rt.hosts.hosts.values()}
            src = tmp_path / "from"
            (src / "x" / "y").mkdir(parents=True)
            (src / "x" / "y" / "z.txt").write_text("moved between hosts")
            (src / "top.txt").write_text("top")
            out = await rig.tool("host.transfer", from_host=names["host-a"], from_path=str(src), to_host=names["host-b"], to_path=str(tmp_path / "to"))
            assert out.folder
            assert (tmp_path / "to" / "x" / "y" / "z.txt").read_text() == "moved between hosts"
            single = await rig.tool("host.transfer", from_host=names["host-a"], from_path=str(src / "top.txt"), to_host=names["host-b"], to_path=str(tmp_path / "one.txt"))
            assert not single.folder and (tmp_path / "one.txt").read_text() == "top"
        finally:
            a.stop()
            b.stop()


@asynccontextmanager
async def private_display(num: int = 98) -> AsyncIterator[str]:
    """A throwaway X display (Xvfb) with a clock on it: tests that look at or drive a screen use this,
    never the real desktop."""
    import shutil

    if not shutil.which("Xvfb"):
        pytest.skip("Xvfb is not installed")
    display = f":{num}"
    xvfb = subprocess.Popen(["Xvfb", display, "-screen", "0", "1024x768x24", "-nolisten", "tcp"], stderr=subprocess.DEVNULL)  # noqa: S603, S607
    clock = None
    try:
        for _ in range(50):
            if Path(f"/tmp/.X11-unix/X{num}").exists():
                break
            await asyncio.sleep(0.1)
        if shutil.which("xclock"):
            clock = subprocess.Popen(["xclock", "-digital", "-geometry", "300x80+20+20"], env={**os.environ, "DISPLAY": display}, stderr=subprocess.DEVNULL)  # noqa: S603, S607
            await asyncio.sleep(0.7)
        yield display
    finally:
        if clock:
            clock.terminate()
        xvfb.terminate()
        xvfb.wait(5)


async def test_live_screen_is_watch_only_and_streams(tmp_path: Path, host_bin: Path) -> None:
    async with private_display() as display:
        env = {"DISPLAY": display, "XDG_SESSION_TYPE": "x11", "JARVIS_HOST_FAKE_CAMERA": "0"}
        async with connected(tmp_path, host_bin, env_extra=env) as (rig, host, conn):
            screens = await rig.tool("host.screens")
            assert screens.screens and screens.screens[0]["camera"].startswith("Screen on "), screens
            assert any(c.get("kind") == "screen" for c in conn.cameras)
            snap = await rig.tool("camera.snapshot", camera="screen")
            assert Path(snap.media["saved_at"]).read_bytes()[:3] == b"\xff\xd8\xff"
            cam = next(c for c in rig.rt.media.registry.all() if c.name.startswith("Screen on "))
            live, why = await rig.rt.media.streams.wait_live(cam, 25)
            assert live, why
            viewer = rig.rt.media.streams.watch(cam)
            seen, total = [], 0
            while len(seen) < 4:
                msg = await asyncio.wait_for(viewer.get(), 15)
                assert msg is not None
                seen.append(msg.json["type"] if msg.kind == "json" else "bin")
                total += len(msg.data)
            assert "init" in seen and total > 3000
            viewer.leave()
            await rig.rt.media.streams.drop(cam.id)
            assert "live screen (watch only, no input)" in host.action_log


async def test_input_control_is_off_until_granted_blockable_and_watch_never_types(tmp_path: Path, host_bin: Path) -> None:
    import shutil

    if not shutil.which("xev") or not shutil.which("stdbuf"):
        pytest.skip("xev/stdbuf missing")
    async with private_display(97) as display:
        xev = subprocess.Popen(["stdbuf", "-oL", "xev", "-display", display, "-root", "-event", "mouse", "-event", "keyboard"], stdout=subprocess.PIPE, text=True)  # noqa: S603, S607
        seen: list[str] = []

        async def reader() -> None:
            loop = asyncio.get_running_loop()
            while True:
                line = await loop.run_in_executor(None, xev.stdout.readline)  # type: ignore[union-attr]
                if not line:
                    return
                seen.append(line)

        task = asyncio.create_task(reader())
        env = {"DISPLAY": display, "XDG_SESSION_TYPE": "x11"}
        try:
            async with connected(tmp_path, host_bin, env_extra=env) as (rig, host, conn):
                await asyncio.sleep(1.0)
                text = lambda: "".join(seen)  # noqa: E731

                # 1. off by default: nothing is injected and the reason is plain
                with pytest.raises(HostError, match="control.start"):
                    await rig.tool("host.input", actions=[{"do": "click", "x": 0.5, "y": 0.5}])

                # 2. a WATCH viewer never turns input on, and cannot send any
                watcher = await rig.rt.hosts.open_viewer(conn.id, {"kind": "phone", "touch": True}, "watch")
                assert watcher["profile"]["view_only"] and watcher["profile"]["surface"] == "touch"
                with pytest.raises(HostError, match="watch-only"):
                    await rig.rt.hosts.viewer_input(conn.id, watcher["session"], [{"do": "click", "x": 0.5, "y": 0.5}])
                with pytest.raises(HostError, match="control.start"):
                    await rig.tool("host.input", actions=[{"do": "type", "text": "nope"}])
                assert "ButtonPress" not in text() and "KeyPress" not in text()

                # 3. Jarvis turns control on and drives the screen
                st = await rig.tool("host.control", action="start", ttl_s=120)
                assert st.state["active"] and st.state["screen_width"] == 1024
                done = await rig.tool("host.input", actions=[
                    {"do": "click", "x": 0.5, "y": 0.5},
                    {"do": "type", "text": "ok"},
                    {"do": "hotkey", "keys": "ctrl+a"},
                ])
                assert done.done == 3
                for _ in range(60):
                    if "keysym 0x6b, k" in text():
                        break
                    await asyncio.sleep(0.1)
                assert "root:(511,383)" in text() and "keysym 0x6f, o" in text() and "keysym 0x6b, k" in text() and "Control_L" in text()
                assert "control.on" in host.action_log and "type(2 characters)" in host.action_log
                assert "keysym 0x6f" not in host.action_log, "what was typed must not be in the log"

                # 4. a CONTROL viewer from a phone: touch profile, input allowed
                phone = await rig.rt.hosts.open_viewer(conn.id, {"kind": "phone", "touch": True}, "control")
                assert phone["profile"]["role"] == "control" and phone["profile"]["surface"] == "touch"
                await rig.rt.hosts.viewer_input(conn.id, phone["session"], [{"do": "move", "x": 0.1, "y": 0.1}])
                for _ in range(40):
                    if "root:(102,76)" in text():
                        break
                    await asyncio.sleep(0.1)
                assert "root:(102,76)" in text()

                # 5. the person at the computer blocks it locally: the very next action is refused
                (host.home / "input.off").write_text("blocked")
                before = text().count("ButtonPress")
                with pytest.raises(HostError, match="kill switch"):
                    await rig.tool("host.input", actions=[{"do": "click", "x": 0.2, "y": 0.2}])
                await asyncio.sleep(0.5)
                assert text().count("ButtonPress") == before
                with pytest.raises(HostError, match="kill switch"):
                    await rig.tool("host.control", action="start")
                (host.home / "input.off").unlink()

                # 6. ending the last control viewer, and a dropped connection, both end control
                await rig.rt.hosts.close_viewer(conn.id, phone["session"])
                assert (await rig.tool("host.control", action="status")).state["active"] is False
                await rig.tool("host.control", action="start")
                first_id = conn.id
                await conn.shutdown("test: connection lost")
                await wait_for(lambda: first_id not in rig.rt.hosts.hosts, 5, "drop noticed")
                back = await wait_for(lambda: rig.rt.hosts.hosts.get(first_id), 20, "reconnect")
                assert (await rig.tool("host.control", action="status")).state["active"] is False, "a new connection must not inherit control"
                assert back is not conn
        finally:
            task.cancel()
            xev.terminate()
