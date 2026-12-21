#!/usr/bin/env python3
"""Serve natsimage's JSON-RPC protocol without a Docker socket in the build pod."""

import json
import os
import re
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
    config.write_text(args["Config"])
    log = Path(args["Log"])
    process = None
    try:
        with log.open("wb") as output:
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
                ],
                stdout=output,
                stderr=subprocess.STDOUT,
                stdin=subprocess.DEVNULL,
            )
        deadline = time.monotonic() + 60
        while process.poll() is None and time.monotonic() < deadline:
            text = log.read_text(errors="replace")
            if "Server is ready" in text:
                client = re.search(
                    r"Listening for client connections on (127\.0\.0\.1:\d+)", text
                )
                monitor = re.search(
                    r"Starting http monitor on (127\.0\.0\.1:\d+)", text
                )
                if client and monitor:
                    return work, process, client[1], monitor[1]
                break
            time.sleep(0.05)
        raise RuntimeError(
            f"nats-server did not report ready with both loopback ports:\n{log.read_text(errors='replace')}"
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
                            "URL": "nats://" + client,
                            "Monitor": "http://" + monitor,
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
