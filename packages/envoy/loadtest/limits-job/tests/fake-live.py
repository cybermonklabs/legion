#!/usr/bin/env python3
"""fake-live.py AUTH REFUSED LOG: Dispatch's live socket (/ws/live) as relay_follow.py reads it, on
127.0.0.1, for test-unmeasured.sh. An upgrade without the header line AUTH, or to another path, is
answered 401. Each backlink_count subscription of an issue REFUSED names (comma-separated) is
answered with an error frame (NOT_FOUND), each other with its first frame, every third of them in
two frames (a text frame and its continuation), and a 65th subscription on one socket with
TOO_MANY_SUBSCRIPTIONS, as Dispatch answers them. After a socket's first subscription the server
pings it once. LOG gets "connection <n> subscriptions=<k>" at each socket's end, "pong <n> ok" or
"pong <n> wrong" per pong, "refused-upgrade <path>" per refused upgrade and "too-many <n>". Prints
"PORT <n>" once it listens.
"""
import base64
import hashlib
import json
import socket
import struct
import sys
import threading

auth, refused, log_path = sys.argv[1], set(filter(None, sys.argv[2].split(","))), sys.argv[3]
lock = threading.Lock()


def append(text):
    with lock, open(log_path, "a") as f:
        f.write(text + "\n")


def frame(opcode, payload, fin=True):
    n = len(payload)
    size = bytes([n]) if n < 126 else b"\x7e" + struct.pack("!H", n)
    return bytes([(0x80 if fin else 0) | opcode]) + size + payload


def read_exactly(conn, n):
    data = b""
    while len(data) < n:
        chunk = conn.recv(n - len(data))
        if not chunk:
            raise EOFError
        data += chunk
    return data


def client_frame(conn):
    head = read_exactly(conn, 2)
    n = head[1] & 0x7F
    if n == 126:
        n = struct.unpack("!H", read_exactly(conn, 2))[0]
    elif n == 127:
        n = struct.unpack("!Q", read_exactly(conn, 8))[0]
    if not head[1] & 0x80:
        raise ValueError("a client frame must be masked")
    mask = read_exactly(conn, 4)
    return head[0] & 0x0F, bytes(b ^ mask[i & 3] for i, b in enumerate(read_exactly(conn, n)))


def serve(conn, number):
    request = b""
    while b"\r\n\r\n" not in request:
        request += conn.recv(4096)
    lines = request.decode().split("\r\n")
    path = lines[0].split()[1]
    headers = {line.split(":", 1)[0].lower(): line.split(":", 1)[1].strip() for line in lines[1:] if ":" in line}
    if path != "/ws/live" or auth not in lines:
        append(f"refused-upgrade {path}")
        conn.sendall(b"HTTP/1.1 401 Unauthorized\r\nContent-Length: 0\r\n\r\n")
        conn.close()
        return
    accept = base64.b64encode(hashlib.sha1((headers["sec-websocket-key"] + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").encode()).digest())
    conn.sendall(b"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + b"\r\n\r\n")
    subscriptions, ping = 0, f"p{number}".encode()
    try:
        while True:
            opcode, payload = client_frame(conn)
            if opcode == 8:
                break
            if opcode == 10:
                append(f"pong {number} {'ok' if payload == ping else 'wrong'}")
                continue
            message = json.loads(payload)
            sub, issue = message["sub"], message["view"]["issue"]
            if subscriptions == 64:
                append(f"too-many {number}")
                conn.sendall(frame(1, json.dumps({"type": "error", "sub": sub, "code": "TOO_MANY_SUBSCRIPTIONS"}).encode()))
                continue
            subscriptions += 1
            if issue in refused:
                conn.sendall(frame(1, json.dumps({"type": "error", "sub": sub, "code": "NOT_FOUND", "message": "not found"}).encode()))
            else:
                first = json.dumps({"type": "backlink_count", "sub": sub, "issue": issue, "count": {"count": len(issue)}}).encode()
                if subscriptions % 3:
                    conn.sendall(frame(1, first))
                else:
                    conn.sendall(frame(1, first[:10], fin=False) + frame(0, first[10:]))
            if subscriptions == 1:
                conn.sendall(frame(9, ping))
    except (EOFError, OSError):
        pass
    append(f"connection {number} subscriptions={subscriptions}")
    conn.close()


server = socket.socket()
server.bind(("127.0.0.1", 0))
server.listen(256)
print(f"PORT {server.getsockname()[1]}", flush=True)
count = 0
while True:
    connection, _ = server.accept()
    count += 1
    threading.Thread(target=serve, args=(connection, count), daemon=True).start()
