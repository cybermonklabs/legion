#!/usr/bin/env python3
"""Private driver for daemon-wait-capture.sh; run only in its isolated namespaces."""

import contextlib
import json
import os
from pathlib import Path
import socket
import socketserver
import struct
import subprocess
import sys
import threading


FETCH = r"""
function shape(error) {
  if (error === null || typeof error !== "object") return error;
  const result = {};
  for (const key of ["name", "code", "message"]) {
    const value = error[key];
    if (typeof value === "string" || typeof value === "number") result[key] = value;
  }
  if (error.cause !== undefined) result.cause = shape(error.cause);
  return result;
}
const signal = AbortSignal.timeout(Number(process.env.CAPTURE_TIMEOUT_MS));
let error = null;
let body = null;
try {
  const response = await fetch(process.env.CAPTURE_URL, { signal, keepalive: false });
  body = await response.text();
} catch (caught) {
  error = shape(caught);
}
console.log(JSON.stringify({
  runtime: { bun: Bun.version, revision: Bun.revision },
  aborted: signal.aborted,
  error,
  body,
}));
"""

ALIASES = (
    "ConnectionRefused", "ECONNREFUSED", "ECONNRESET", "EPIPE", "ConnectionClosed",
    "ENOTFOUND", "EAI_AGAIN", "EHOSTUNREACH", "ENETUNREACH", "ConnectionTimeout",
    "ETIMEDOUT", "ESOCKETTIMEDOUT",
)
seen = set()
seen_lock = threading.Lock()


def mark(cause):
    with seen_lock:
        seen.add(cause)


class TCPPeer(socketserver.BaseRequestHandler):
    def handle(self):
        try:
            request = b""
            while b"\r\n\r\n" not in request:
                chunk = self.request.recv(65536)
                if not chunk:
                    return
                request += chunk
            cause = self.server.cause
            mark(cause)
            if cause == "reset":
                self.request.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
                self.request.close()
            elif cause == "closed":
                self.request.shutdown(socket.SHUT_WR)
            elif cause == "healthy":
                self.request.sendall(b"HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
            elif cause in ("body-closed", "body-timeout"):
                self.request.sendall(b"HTTP/1.1 200 OK\r\nContent-Length: 100\r\nConnection: close\r\n\r\nx")
                if cause == "body-timeout":
                    self.request.recv(1)
            elif cause == "headers-timeout":
                self.request.recv(1)
        except OSError:
            # The timeout rows abort while their peer still owns the connection.
            return


class TCPServer(socketserver.ThreadingTCPServer):
    daemon_threads = True


class DNSPeer(socketserver.BaseRequestHandler):
    def handle(self):
        query, transport = self.request
        labels = []
        offset = 12
        while offset < len(query) and query[offset]:
            size = query[offset]
            labels.append(query[offset + 1:offset + 1 + size])
            offset += size + 1
        question_end = offset + 5
        name = b".".join(labels).lower()
        if question_end > len(query) or name not in (b"missing.invalid", b"again.invalid"):
            return
        cause = "dns-not-found" if name == b"missing.invalid" else "dns-again"
        mark(cause)
        response = bytearray(query[:question_end])
        response[2] = 0x80 | (query[2] & 1)
        response[3] = 0x80 | (3 if cause == "dns-not-found" else 2)
        response[6:12] = b"\0" * 6
        transport.sendto(response, self.client_address)


def serve(stack, server):
    stack.enter_context(server)
    thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
    thread.start()
    stack.callback(thread.join)
    stack.callback(server.shutdown)
    return server.server_address[1]


def normalized(value):
    if isinstance(value, str):
        return value.replace("missing.invalid", "<dns-host>").replace("again.invalid", "<dns-host>")
    if isinstance(value, dict):
        return {key: normalized(item) for key, item in value.items()}
    return value


def codes(error):
    if not isinstance(error, dict):
        return set()
    result = {error["code"]} if isinstance(error.get("code"), str) else set()
    return result | codes(error.get("cause"))


def capture(bun, url, milliseconds):
    completed = subprocess.run(
        [bun, "--no-env-file", "--eval", FETCH],
        env={**os.environ, "CAPTURE_URL": url, "CAPTURE_TIMEOUT_MS": str(milliseconds)},
        capture_output=True,
        text=True,
        timeout=6,
        check=False,
    )
    if completed.returncode != 0:
        raise RuntimeError("Bun did not finish the fetch capture")
    return json.loads(completed.stdout)


def save(path, evidence):
    path.write_text(json.dumps(evidence, indent=2) + "\n", encoding="utf-8")
    # The namespace's root writes into the runner's evidence directory; the uploader is not root.
    path.chmod(0o644)


def main():
    if len(sys.argv) != 4:
        raise RuntimeError("use daemon-wait-capture.sh, not this driver directly")
    bun, output, pin_file = sys.argv[1:]
    output = Path(output)
    pin = Path(pin_file).read_text(encoding="utf-8").strip()
    evidence = {
        "command": "bash scripts/e2e/daemon-wait-capture.sh",
        "runtime": None,
        "observed": [],
        "collapsed": [],
        "injected_aliases": [],
    }
    with contextlib.ExitStack() as stack:
        refused = stack.enter_context(socket.socket())
        refused.bind(("127.0.0.1", 18081))
        ports = {}
        for cause, port in (
            ("healthy", 18080), ("reset", 18082), ("closed", 18083),
            ("body-closed", 18084), ("headers-timeout", 18085), ("body-timeout", 18086),
        ):
            server = TCPServer(("127.0.0.1", port), TCPPeer)
            server.cause = cause
            ports[cause] = serve(stack, server)
        serve(stack, socketserver.UDPServer(("127.0.0.1", 53), DNSPeer))
        healthy = capture(bun, f"http://127.0.0.1:{ports['healthy']}/", 4000)
        evidence["runtime"] = healthy["runtime"]
        save(output, evidence)
        if healthy["runtime"]["bun"] != pin:
            raise RuntimeError("Bun does not match .bun-version")
        if healthy["error"] is not None or healthy["body"] != "ok":
            raise RuntimeError("the healthy peer did not answer")
        print(f"runtime: Bun {pin}", flush=True)
        rows = [
            ("refused", "http://127.0.0.1:18081/"),
            ("reset", f"http://127.0.0.1:{ports['reset']}/"),
            ("closed", f"http://127.0.0.1:{ports['closed']}/"),
            ("body-closed", f"http://127.0.0.1:{ports['body-closed']}/"),
            ("dns-not-found", "http://missing.invalid/"),
            ("dns-again", "http://again.invalid/"),
            ("host-unreachable", "http://192.0.2.1/"),
            ("network-unreachable", "http://198.51.100.1/"),
            ("headers-timeout", f"http://127.0.0.1:{ports['headers-timeout']}/"),
            ("body-timeout", f"http://127.0.0.1:{ports['body-timeout']}/"),
        ]
        groups = {}
        observed_codes = set()
        for cause, url in rows:
            expects_abort = cause.endswith("-timeout")
            milliseconds = 250 if expects_abort else 4000
            captured = capture(bun, url, milliseconds)
            error = normalized(captured["error"])
            if error is None:
                raise RuntimeError(f"{cause}: fetch unexpectedly succeeded")
            evidence["observed"].append({
                "cause": cause,
                "command": (
                    f'await (await fetch("{url}", {{ keepalive: false, '
                    f'signal: AbortSignal.timeout({milliseconds}) }})).text()'
                ),
                "error": error,
            })
            groups.setdefault(json.dumps(error, sort_keys=True), []).append(cause)
            evidence["collapsed"] = [causes for causes in groups.values() if len(causes) > 1]
            observed_codes.update(codes(error))
            save(output, evidence)
            if captured["aborted"] != expects_abort:
                raise RuntimeError(f"{cause}: the capture guard, not the intended cause, ended fetch")
            if cause in ports or cause.startswith("dns-"):
                with seen_lock:
                    if cause not in seen:
                        raise RuntimeError(f"{cause}: the peer did not observe the request")
            print(f"captured: {cause}", flush=True)
        evidence["injected_aliases"] = [
            {
                "origin": "injected-alias-not-observed",
                "error": {"name": "Error", "code": code, "message": f"Injected {code} alias"},
            }
            for code in ALIASES if code not in observed_codes
        ]
        save(output, evidence)


if __name__ == "__main__":
    try:
        main()
    except (OSError, ValueError, RuntimeError, subprocess.TimeoutExpired) as error:
        # Subprocess diagnostics and Python tracebacks are not sanitized evidence.
        message = str(error) if isinstance(error, RuntimeError) else type(error).__name__
        print(f"daemon-wait-capture: {message}", file=sys.stderr)
        sys.exit(1)
