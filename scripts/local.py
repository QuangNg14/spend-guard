"""Run Spend Guard or its tests against a fresh, loopback-only PostgreSQL cluster."""

import argparse
import json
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
# Temporal CLI 1.10.1 (Temporal Server 1.32.2), pinned by digest.
TEMPORAL_IMAGE = "temporalio/temporal@sha256:b228dadf9cdb6c7c02a1394b89dd76f827aac9760e458fce42f0899a10141225"


# The people local runs use, with the roles each one holds.
PEOPLE = {"admin": "admin", "manager": "approver", "finance": "finance", "ops": "operator", "dana": ""}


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


def start_temporal(env: dict) -> str:
    """Start a throwaway, in-memory Temporal dev server on loopback ports and return its container name."""
    port, ui = free_port(), free_port()
    name = f"spend-guard-temporal-{port}"
    subprocess.run(["docker", "run", "--rm", "-d", "--name", name, "-p", f"127.0.0.1:{port}:7233",
                    "-p", f"127.0.0.1:{ui}:8233", TEMPORAL_IMAGE, "server", "start-dev", "--ip", "0.0.0.0"],
                   check=True, stdout=subprocess.DEVNULL)
    deadline = time.monotonic() + 60
    while subprocess.run(["docker", "exec", name, "temporal", "operator", "namespace", "describe", "default"],
                         capture_output=True).returncode != 0:
        if time.monotonic() > deadline:
            subprocess.run(["docker", "stop", name], stdout=subprocess.DEVNULL, check=False)
            raise SystemExit("Temporal dev server did not become ready within 60 seconds")
        time.sleep(1)
    env["TEMPORAL_ADDRESS"] = f"127.0.0.1:{port}"
    env["TEMPORAL_UI"] = f"127.0.0.1:{ui}"
    return name


def issue_tokens(person: Path, env: dict) -> dict[str, str]:
    return {name: subprocess.run([str(person), "-id", f"{name}@example.test", "-roles", roles, "-ttl", "24h"],
                                 env=env, check=True, capture_output=True, text=True).stdout.strip()
            for name, roles in PEOPLE.items()}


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
        server, worker, adapter = (str(root / "bin" / (name + suffix)) for name in ("server", "worker", "spend-guard-mcp"))
        env["WORKER_BIN"], env["MCP_BIN"] = worker, adapter
        temporal = start_temporal(env)
        procs: list[subprocess.Popen] = []
        try:
            if mode == "test":
                sh(["go", "test", "-tags=integration", "-count=1", "./..."], env)
                return
            if mode == "e2e":
                sh(["npm", "run", "build"], env, ROOT / "web")
            if mode != "up":
                env["LISTEN_ADDR"] = f"127.0.0.1:{free_port()}"
                env["RATE_LIMIT"] = "0"  # the load generator is one person
                env["BASE_URL"] = "http://" + env["LISTEN_ADDR"]
            procs.append(subprocess.Popen([worker], cwd=ROOT, env=env))
            procs.append(subprocess.Popen([server], cwd=ROOT, env=env))
            wait_for_port(env.get("LISTEN_ADDR", "127.0.0.1:8080"), procs[-1])
            tokens = issue_tokens(root / "bin" / ("person" + suffix), env)
            if mode == "e2e":
                sh(["npx", "playwright", "test"], {**env, "E2E_TOKENS": json.dumps(tokens)}, ROOT / "web")
            elif mode == "bench":
                env["SPEND_GUARD_TOKEN"] = tokens["admin"]
                loadtest = [str(root / "bin" / ("loadtest" + suffix)), "-url", env["BASE_URL"]]
                print("synchronous_commit = on (default)", flush=True)
                for clients in ("1", "16"):
                    sh(loadtest + ["-c", clients], env)
                print("a monthly budget on every category", flush=True)
                for clients in ("1", "16"):
                    sh(loadtest + ["-c", clients, "-budget", "100000000"], env)
                procs[-1].terminate()
                procs[-1].wait()
                no_sync = {**env, "DATABASE_URL": env["DATABASE_URL"] + "&options=-c%20synchronous_commit%3Doff"}
                procs.append(subprocess.Popen([server], cwd=ROOT, env=no_sync))
                wait_for_port(env["LISTEN_ADDR"], procs[-1])
                print("synchronous_commit = off (comparison only)", flush=True)
                sh(loadtest + ["-c", "16"], env)
            else:
                token_file = root / "agent-token.txt"
                with token_file.open("w", encoding="ascii") as f:
                    subprocess.run([str(root / "bin" / ("apiclient" + suffix)), "-id", "local-agent",
                                    "-scopes", "check_policy,submit_expense"], cwd=ROOT, env=env, stdout=f, check=True)
                token_file.with_name("people.json").write_text(json.dumps(tokens, indent=2), encoding="ascii")
                print(f"Sign-in tokens for {', '.join(PEOPLE)}: {token_file.with_name('people.json')} (deleted on exit)", flush=True)
                print(f"Temporal UI: http://{env['TEMPORAL_UI']}", flush=True)
                print(f"MCP token for client local-agent: {token_file} (deleted on exit)", flush=True)
                print("Ctrl-C stops everything", flush=True)
                procs[-1].wait()
        finally:
            for p in procs:
                p.terminate()
                p.wait()
            subprocess.run(["docker", "stop", temporal], stdout=subprocess.DEVNULL, check=False)
    finally:
        if (data / "postmaster.pid").exists():
            # If shutdown fails, leave this exact directory for inspection instead of deleting a live cluster.
            subprocess.run([ctl, "-D", str(data), "-w", "-t", "180", "-m", "fast", "stop"], env=env, check=True)
        if log.exists() and sys.exc_info()[0] is not None:
            print(log.read_text(encoding="utf-8", errors="replace")[-2400:], file=sys.stderr)
        shutil.rmtree(root)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("up", "test", "e2e", "bench"))
    try:
        run(parser.parse_args().mode)
    except (subprocess.CalledProcessError, OSError) as exc:
        sys.exit(str(exc))
    except KeyboardInterrupt:
        pass
