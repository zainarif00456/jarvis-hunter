"""The real binary updates itself from a (fake) release server, only when the release is signed by the owner."""

from __future__ import annotations

import hashlib
import http.server
import json
import os
import shutil
import subprocess
import threading
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parent.parent
GO = shutil.which("go") or str(Path.home() / ".local/go/bin/go")
PKG = "github.com/jarvis-support/host"


def build(out: Path, version: str, pubkey: str) -> None:
    subprocess.run(  # noqa: S603
        [GO, "build", "-trimpath", "-ldflags", f"-X {PKG}/internal/version.Version={version} -X {PKG}/internal/update.PublicKey={pubkey}", "-o", str(out), "./cmd/jarvis-host"],
        cwd=ROOT, check=True, env={**os.environ, "CGO_ENABLED": "0"},
    )


def release_tool(*args: str) -> str:
    return subprocess.run([GO, "run", "./cmd/jarvis-release", *args], cwd=ROOT, check=True, capture_output=True, text=True).stdout.strip()  # noqa: S603


class Release:
    def __init__(self, root: Path, tag: str) -> None:
        self.root, self.tag = root, tag
        handler = lambda *a, **k: http.server.SimpleHTTPRequestHandler(*a, directory=str(root), **k)  # noqa: E731
        self.httpd = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=self.httpd.serve_forever, daemon=True).start()
        self.base = f"http://127.0.0.1:{self.httpd.server_address[1]}"

    def publish(self, binary: Path, sign_with: Path | None) -> None:
        name = "jarvis-host-linux-amd64"
        shutil.copy(binary, self.root / name)
        digest = hashlib.sha256((self.root / name).read_bytes()).hexdigest()
        (self.root / "SHA256SUMS").write_text(f"{digest}  {name}\n")
        sig = self.root / "SHA256SUMS.sig"
        sig.unlink(missing_ok=True)
        if sign_with:
            release_tool("sign", str(sign_with), str(self.root / "SHA256SUMS"))
        assets = [{"name": n, "browser_download_url": f"{self.base}/{n}"} for n in (name, "SHA256SUMS", "SHA256SUMS.sig") if (self.root / n).exists()]
        (self.root / "latest").write_text(json.dumps({"tag_name": self.tag, "assets": assets}))


def version_of(exe: Path) -> str:
    return subprocess.run([str(exe), "version"], capture_output=True, text=True, check=True).stdout.strip()  # noqa: S603


def run(exe: Path, home: Path, *args: str) -> subprocess.CompletedProcess[str]:
    return subprocess.run([str(exe), *args], capture_output=True, text=True, env={**os.environ, "JARVIS_HOST_HOME": str(home), "JARVIS_HOST_NO_DIALOGS": "1"})  # noqa: S603


def test_signed_update_installs_unsigned_and_foreign_ones_are_refused(tmp_path: Path) -> None:
    key, other = tmp_path / "owner.key", tmp_path / "other.key"
    pub = release_tool("keygen", str(key))
    release_tool("keygen", str(other))
    old, new = tmp_path / "jarvis-host", tmp_path / "new-build"
    build(old, "0.1.0", pub)
    build(new, "0.3.0", pub)
    home = tmp_path / "home"
    home.mkdir()
    web = tmp_path / "www"
    web.mkdir()
    rel = Release(web, "v0.3.0")
    (home / "config.json").write_text(json.dumps({"update_url": f"{rel.base}/latest", "host_id": "a" * 32}))

    # signed by someone else: refused, the program on disk is untouched
    rel.publish(new, other)
    r = run(old, home, "update")
    assert r.returncode == 1 and "NOT signed" in r.stderr, r
    assert version_of(old) == "0.1.0"
    # not signed at all: refused
    rel.publish(new, None)
    assert run(old, home, "update").returncode == 1 and version_of(old) == "0.1.0"
    # a checksum that does not match the signed list: refused
    rel.publish(new, key)
    (web / "jarvis-host-linux-amd64").write_bytes(b"#!/bin/sh\necho 0.3.0\n# swapped after signing\n")
    r = run(old, home, "update")
    assert r.returncode == 1 and "checksum" in r.stderr and version_of(old) == "0.1.0", r

    # signed by the owner: installed, old one kept, and it can be rolled back
    rel.publish(new, key)
    assert "update available: true" in run(old, home, "update", "--check").stdout
    r = run(old, home, "update")
    assert r.returncode == 0 and "0.1.0 -> 0.3.0" in r.stdout, r
    assert version_of(old) == "0.3.0" and version_of(Path(str(old) + ".old")) == "0.1.0"
    assert (home / "update-pending.json").exists(), "an update must be proven by connecting before it is trusted"
    assert run(old, home, "update").stdout.strip() == "already up to date"
    r = run(old, home, "update", "--rollback")
    assert r.returncode == 0 and version_of(old) == "0.1.0"
