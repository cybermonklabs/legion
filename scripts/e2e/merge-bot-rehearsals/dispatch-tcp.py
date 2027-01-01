#!/usr/bin/env python3
"""Run a command with DISPATCH_URL pointing at a loopback TCP port that forwards to `dispatch proxy`'s
Unix socket (DISPATCH_PROXY_SOCKET), so a program that reads Dispatch over HTTP with DISPATCH_URL and
DISPATCH_TOKEN (merge-bot-check) gets this session's credential from the proxy instead.

    dispatch proxy --socket "$(mktemp -d)/s" -- python3 -I dispatch-tcp.py -- <command> [<argument>...]

The command gets DISPATCH_URL=http://127.0.0.1:<port> and DISPATCH_TOKEN=proxy (the proxy replaces the
credential). The script exits with the command's exit code.
"""

import os
import socket
import subprocess
import sys
import threading


def pipe(src: socket.socket, dst: socket.socket) -> None:
    try:
        while data := src.recv(65536):
            dst.sendall(data)
    except OSError:
        pass
    finally:
        for s in (src, dst):
            try:
                s.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass


def serve(listener: socket.socket, path: str) -> None:
    while True:
        client, _ = listener.accept()
        upstream = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        upstream.connect(path)
        threading.Thread(target=pipe, args=(client, upstream), daemon=True).start()
        threading.Thread(target=pipe, args=(upstream, client), daemon=True).start()


def main() -> None:
    args = sys.argv[1:]
    if args[:1] == ["--"]:
        args = args[1:]
    if not args:
        sys.exit("usage: dispatch-tcp.py -- <command> [<argument>...]")
    path = os.environ.get("DISPATCH_PROXY_SOCKET")
    if not path:
        sys.exit("DISPATCH_PROXY_SOCKET is unset: run this under `dispatch proxy`")
    listener = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    listener.bind(("127.0.0.1", 0))
    listener.listen(64)
    threading.Thread(target=serve, args=(listener, path), daemon=True).start()
    env = dict(os.environ, DISPATCH_URL=f"http://127.0.0.1:{listener.getsockname()[1]}", DISPATCH_TOKEN="proxy")
    sys.exit(subprocess.run(args, env=env).returncode)


if __name__ == "__main__":
    main()
