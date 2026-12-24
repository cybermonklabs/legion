#!/usr/bin/env python3
"""relay_follow.py URL HEADERS ISSUES READY STOP: unmeasured.sh's 5-relay (README.txt). Stdlib only."""
import base64
import json
import os
import resource
import selectors
import socket
import struct
import sys
import time
import urllib.parse

url, headers, issues, ready, stop = sys.argv[1:6]
target = urllib.parse.urlsplit(url)
auth = [line.strip() for line in open(headers) if line.strip()]
keys = [line.strip() for line in open(issues) if line.strip()]
PER_SOCKET = 64


def masked(opcode, payload):
    mask, n = os.urandom(4), len(payload)
    size = bytes([0x80 | n]) if n < 126 else (b"\xfe" + struct.pack("!H", n) if n < 65536 else b"\xff" + struct.pack("!Q", n))
    return bytes([0x80 | opcode]) + size + mask + bytes(b ^ mask[i & 3] for i, b in enumerate(payload))


class Live:
    def __init__(self, first):
        self.sock = socket.create_connection((target.hostname, target.port), timeout=60)
        request = [f"GET {target.path} HTTP/1.1", f"Host: {target.netloc}", "Upgrade: websocket", "Connection: Upgrade",
                   "Sec-WebSocket-Version: 13", "Sec-WebSocket-Key: " + base64.b64encode(os.urandom(16)).decode(),
                   "User-Agent: loadgen-relay-follow", *auth]
        self.sock.sendall(("\r\n".join(request) + "\r\n\r\n").encode())
        self.buf, self.message, self.open = b"", b"", True
        while b"\r\n\r\n" not in self.buf:
            data = self.sock.recv(65536)
            if not data:
                sys.exit("relay_follow.py: the live socket closed before its upgrade")
            self.buf += data
        head, self.buf = self.buf.split(b"\r\n\r\n", 1)
        if not head.startswith(b"HTTP/1.1 101"):
            sys.exit("relay_follow.py: the live socket answered " + head.decode(errors="replace").splitlines()[0])
        for n in range(first, min(first + PER_SOCKET, len(keys))):
            subscribe = {"type": "subscribe", "sub": f"b{n}", "view": {"kind": "backlink_count", "issue": keys[n]}}
            self.sock.sendall(masked(1, json.dumps(subscribe).encode()))

    def read(self):
        try:
            data = self.sock.recv(65536)
        except OSError:
            data = b""
        self.open = self.open and bool(data)
        self.buf += data
        messages = []
        while len(self.buf) >= 2:
            fin, opcode, n, at = self.buf[0] & 0x80, self.buf[0] & 0x0F, self.buf[1] & 0x7F, 2
            if n > 125:
                at = 4 if n == 126 else 10
                if len(self.buf) < at:
                    break
                n = int.from_bytes(self.buf[2:at], "big")
            if len(self.buf) < at + n:
                break
            payload, self.buf = self.buf[at:at + n], self.buf[at + n:]
            if opcode == 9:
                self.sock.sendall(masked(10, payload))
            elif opcode == 8:
                self.open = False
            elif opcode in (0, 1):
                self.message += payload
                if fin:
                    messages.append(json.loads(self.message))
                    self.message = b""
        return messages


started = time.monotonic()
# More sockets than select()'s 1,024 descriptors or the default soft limit.
resource.setrlimit(resource.RLIMIT_NOFILE, (resource.getrlimit(resource.RLIMIT_NOFILE)[1],) * 2)
selector, lives = selectors.DefaultSelector(), []
for first in range(0, len(keys), PER_SOCKET):
    lives.append(Live(first))
    selector.register(lives[-1].sock, selectors.EVENT_READ, lives[-1])
firsts, refused, notices, answered = set(), {}, 0, False
while not (answered and os.path.exists(stop)) and any(live.open for live in lives):
    for event, _ in selector.select(0.5):
        live = event.data
        for message in live.read():
            sub = message.get("sub")
            if message.get("type") == "error":
                refused[sub] = message.get("code")
            elif message.get("type") == "backlink_count":
                notices += sub in firsts
                firsts.add(sub)
        if not live.open:
            selector.unregister(live.sock)
    if not answered and (len(firsts) + len(refused) >= len(keys) or not all(live.open for live in lives)):
        answered = True
        codes = {code: list(refused.values()).count(code) for code in set(refused.values())}
        with open(ready + ".partial", "w") as out:
            json.dump({"issues": len(keys), "sockets": len(lives), "followed": len(firsts), "refused": codes,
                       "closed": sum(not live.open for live in lives), "seconds": round(time.monotonic() - started, 1)}, out)
        os.replace(ready + ".partial", ready)
for live in lives:
    if live.open:
        live.sock.sendall(masked(8, struct.pack("!H", 1000)))
print(f"relay_follow.py followed={len(firsts)} refused={len(refused)} notices={notices} "
      f"closed_by_server={sum(not live.open for live in lives)} seconds={round(time.monotonic() - started, 1)}")
