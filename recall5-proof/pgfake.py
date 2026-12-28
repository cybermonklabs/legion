"""A loopback server that speaks just enough PostgreSQL to hold a statement open.

hold: accept a session, never answer its first statement, serve a cancel request after 1 s, then end the session.
silent: as hold, but never answer the cancel request and never end the session.
close: close each connection at once.
"""
import os
import socket
import struct
import sys
import threading
import time

mode, port_path, log_path = sys.argv[1:4]
start = time.monotonic()
lock = threading.Lock()


def log(event):
    with lock, open(log_path, "a") as f:
        f.write(f"{time.time():.3f} {event}\n")


def message(kind, body):
    return kind + struct.pack("!I", len(body) + 4) + body


cancelled = threading.Event()


def read(conn, n):
    data = b""
    while len(data) < n:
        part = conn.recv(n - len(data))
        if not part:
            return None
        data += part
    return data


kept = []


def session(conn):
    kept.append(conn)
    if mode == "close":
        log("accepted_and_closed")
        conn.close()
        return
    size, code = struct.unpack("!II", read(conn, 8))
    read(conn, size - 8)
    if code == 80877102:
        log("cancel_received")
        if mode == "silent":
            return
        time.sleep(1)
        log("cancel_served")
        cancelled.set()
        conn.close()
        return
    conn.sendall(message(b"R", struct.pack("!I", 0)) + message(b"K", struct.pack("!II", 1, 1)) + message(b"Z", b"I"))
    log("session_ready")
    if read(conn, 1):
        log("statement_held")
    cancelled.wait()
    conn.close()
    log("session_ended")


server = socket.socket()
server.bind(("127.0.0.1", 0))
server.listen(8)
with open(port_path + ".tmp", "w") as f:
    f.write(str(server.getsockname()[1]))
os.rename(port_path + ".tmp", port_path)
while True:
    conn, _ = server.accept()
    threading.Thread(target=session, args=(conn,), daemon=True).start()
