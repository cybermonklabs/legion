#!/usr/bin/env python3
"""Serve natsimage's JSON-RPC protocol without a Docker socket in the build pod."""

import json
import os
import signal
import subprocess
import sys
import tempfile
import time
from pathlib import Path


def stop(process):
    process.terminate()
    try:
        process.wait(timeout=5)
    except subprocess.TimeoutExpired:
        process.kill()
        process.wait()


def start(args, binary, root):
    work = tempfile.TemporaryDirectory(dir=root)
    path = Path(work.name)
    config = path / "nats.conf"
    log_path = args.get("Log")
    log = Path(log_path) if log_path else path / "nats.log"
    process = None
    try:
        config.write_text(args.get("Config") or "")
        with log.open("ab") as output:
            process = subprocess.Popen(
                [
                    binary,
                    "-c",
                    str(config),
                    "-js",
                    "-a",
                    "127.0.0.1",
                    "-p",
                    "-1",
                    "-m",
                    "-1",
                    "-sd",
                    str(path / "store"),
                    "-D",
                    "-V",
                    "--ports_file_dir",
                    str(path),
                ],
                stdout=output,
                stderr=subprocess.STDOUT,
                stdin=subprocess.DEVNULL,
            )
        # Read the server's own endpoints, not the caller's shared or write-only log.
        ports_file = path / f"{Path(binary).name}_{process.pid}.ports"
        deadline = time.monotonic() + 60
        while process.poll() is None and time.monotonic() < deadline:
            try:
                ports = json.loads(ports_file.read_text())
            except (FileNotFoundError, json.JSONDecodeError):
                time.sleep(0.05)
                continue
            (client,) = ports["nats"]
            (monitor,) = ports["monitoring"]
            return work, process, client, monitor
        raise RuntimeError(
            "nats-server did not report its client and monitoring endpoints"
        )
    except BaseException:
        if process is not None:
            stop(process)
        work.cleanup()
        raise


def main():
    stopping = False

    def interrupted(_signal, _frame):
        nonlocal stopping
        if not stopping:
            stopping = True
            # Wake a blocked read without interrupting the handoff of a child to cleanup.
            os.close(sys.stdin.fileno())

    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, interrupted)
    binary = os.environ["JOB_NATS_SERVER"]
    version = subprocess.check_output(
        [binary, "--version"], text=True, timeout=10
    ).strip()
    running = {}
    with tempfile.TemporaryDirectory(prefix="nats-image-") as root:
        try:
            for line in sys.stdin:
                if stopping:
                    break
                request = json.loads(line)
                result, error = None, None
                try:
                    method, (arg,) = request["method"], request["params"]
                    if method == "Helper.Start":
                        if version != "nats-server: v" + arg["Release"]:
                            raise ValueError(
                                f"requested nats-server {arg['Release']}, staged executable reports {version}"
                            )
                        work, process, client, monitor = start(arg, binary, root)
                        ident = Path(work.name).name
                        running[ident] = (work, process)
                        result = {
                            "Container": ident,
                            "URL": client,
                            "Monitor": monitor,
                        }
                    elif method == "Helper.Stop":
                        work, process = running[arg]
                        stop(process)
                        work.cleanup()
                        del running[arg]
                        result = True
                    else:
                        raise ValueError(f"unknown method {method}")
                except (KeyError, OSError, ValueError, RuntimeError) as exc:
                    error = str(exc)
                if stopping:
                    break
                print(
                    json.dumps({"id": request["id"], "result": result, "error": error}),
                    flush=True,
                )
        except OSError:
            if not stopping:
                raise
        finally:
            for _, process in running.values():
                stop(process)


if __name__ == "__main__":
    main()
