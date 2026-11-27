"""Run Spend Guard or its tests against a fresh, loopback-only PostgreSQL cluster."""

import argparse
import os
from pathlib import Path
import secrets
import shutil
import socket
import subprocess
import sys
import tempfile
import time

ROOT = Path(__file__).resolve().parents[1]


def pg_bin() -> Path:
    if location := os.getenv("PG_BIN"):
        return Path(location)
    if ctl := shutil.which("pg_ctl"):
        return Path(ctl).parent
    raise SystemExit("Set PG_BIN to the local PostgreSQL server's bin directory (initdb and pg_ctl).")


def free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def sh(cmd: list[str], env: dict, cwd: Path = ROOT) -> None:
    subprocess.run(cmd, cwd=cwd, env=env, check=True, shell=os.name == "nt" and cmd[0] in ("npm", "npx"))


def wait_for_port(addr: str, proc: subprocess.Popen) -> None:
    host, port = addr.rsplit(":", 1)
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        if proc.poll() is not None:
            raise SystemExit(f"{proc.args[0]} exited with status {proc.returncode}")
        try:
            socket.create_connection((host, int(port)), timeout=1).close()
            return
        except OSError:
            time.sleep(0.2)
    raise SystemExit(f"nothing listening on {addr} after 30 seconds")


def run(mode: str) -> None:
    bin_dir = pg_bin()
    suffix = ".exe" if os.name == "nt" else ""
    init, ctl = (str(bin_dir / (name + suffix)) for name in ("initdb", "pg_ctl"))
    env = {k: v for k, v in os.environ.items()
           if not k.startswith("PG") and k not in ("GH_TOKEN", "GITHUB_TOKEN")}
    port = free_port()
    password = secrets.token_urlsafe(32)
    root = Path(tempfile.mkdtemp(prefix="spend-guard-"))
    data = root / "data"
    log = root / "postgres.log"
    try:
        with tempfile.NamedTemporaryFile(dir=root, delete=False) as pw:
            pw.write((password + "\n").encode("ascii"))
        try:
            subprocess.run([init, "-D", str(data), "-U", "spend_guard", "-A", "scram-sha-256",
                            "--pwfile", pw.name, "--encoding=UTF8", "--locale=C"],
                           env=env, stdout=subprocess.DEVNULL, check=True)
        finally:
            Path(pw.name).unlink()
        with (data / "postgresql.conf").open("a", encoding="ascii") as config:
            config.write("\nlisten_addresses = '127.0.0.1'\nunix_socket_directories = ''\n"
                         f"port = {port}\ncluster_name = 'spend_guard'\nmax_connections = 200\n")
        subprocess.run([ctl, "-D", str(data), "-l", str(log), "-w", "-t", "25", "start"],
                       env=env, check=True)
        env["DATABASE_URL"] = f"postgres://spend_guard:{password}@127.0.0.1:{port}/postgres?sslmode=disable"
        sh(["go", "build", "-trimpath", "-o", str(root / "bin") + os.sep, "./cmd/..."], env)
        server = str(root / "bin" / ("server" + suffix))
        if mode == "test":
            sh(["go", "test", "-tags=integration", "-count=1", "./..."], env)
        elif mode == "e2e":
            sh(["npm", "run", "build"], env, ROOT / "web")
            env["LISTEN_ADDR"] = f"127.0.0.1:{free_port()}"
            env["BASE_URL"] = "http://" + env["LISTEN_ADDR"]
            proc = subprocess.Popen([server], cwd=ROOT, env=env)
            try:
                wait_for_port(env["LISTEN_ADDR"], proc)
                sh(["npx", "playwright", "test"], env, ROOT / "web")
            finally:
                proc.terminate()
                proc.wait()
        else:
            sh([server], env)
    finally:
        if (data / "postmaster.pid").exists():
            # If shutdown fails, leave this exact directory for inspection instead of deleting a live cluster.
            subprocess.run([ctl, "-D", str(data), "-w", "-t", "180", "-m", "fast", "stop"], env=env, check=True)
        if log.exists() and sys.exc_info()[0] is not None:
            print(log.read_text(encoding="utf-8", errors="replace")[-2400:], file=sys.stderr)
        shutil.rmtree(root)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("up", "test", "e2e"))
    try:
        run(parser.parse_args().mode)
    except (subprocess.CalledProcessError, OSError) as exc:
        sys.exit(str(exc))
    except KeyboardInterrupt:
        pass
