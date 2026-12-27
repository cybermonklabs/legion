import argparse
import json
import socket
import struct
import subprocess
import sys
import threading

SSL_REQUEST = 80877103
GSSENC_REQUEST = 80877104
CANCEL_REQUEST = 80877102
HIDDEN = {"user", "database"}


def receive(sock, size):
    data = bytearray()
    while len(data) < size:
        chunk = sock.recv(size - len(data))
        if not chunk:
            return None
        data.extend(chunk)
    return bytes(data)


def close_write(sock):
    try:
        sock.shutdown(socket.SHUT_WR)
    except OSError:
        pass


def pump(source, sink):
    try:
        while True:
            chunk = source.recv(65536)
            if not chunk:
                break
            sink.sendall(chunk)
    except OSError:
        pass
    close_write(sink)


def relay(client, server):
    upstream = threading.Thread(target=pump, args=(client, server), daemon=True)
    upstream.start()
    pump(server, client)
    upstream.join()


def startup_parameters(body):
    fields = body.split(b"\0")
    params = {}
    for key, value in zip(fields[0::2], fields[1::2]):
        if not key:
            break
        name = key.decode("utf-8", "replace")
        params[name] = (
            "<hidden>" if name in HIDDEN else value.decode("utf-8", "replace")
        )
    return params


def error_code(body):
    for field in body.split(b"\0"):
        if field[:1] == b"C":
            return field[1:].decode("ascii", "replace")
    return ""


def watch_server(server, client, record):
    while True:
        head = receive(server, 5)
        if head is None:
            close_write(client)
            return False
        length = struct.unpack("!I", head[1:])[0]
        body = receive(server, length - 4) if length > 4 else b""
        if body is None:
            client.sendall(head)
            close_write(client)
            return False
        client.sendall(head + body)
        kind = head[:1]
        if kind == b"R":
            record["authentication"].append(struct.unpack("!I", body[:4])[0])
        elif kind == b"K":
            record["backend_pid"] = struct.unpack("!I", body[:4])[0]
        elif kind == b"E":
            record["server_errors"].append(error_code(body))
        elif kind == b"Z":
            record["ready"] = True
            return True


def serve_session(client, server, record):
    upstream = threading.Thread(target=pump, args=(client, server), daemon=True)
    upstream.start()
    try:
        if watch_server(server, client, record):
            pump(server, client)
    except OSError:
        close_write(client)
    upstream.join()


def forward(client, socket_path, record):
    server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    try:
        server.connect(socket_path)
    except OSError as error:
        record["upstream_error"] = type(error).__name__
        client.close()
        server.close()
        return
    try:
        while True:
            head = receive(client, 8)
            if head is None:
                return
            length, code = struct.unpack("!II", head)
            body = receive(client, length - 8) if length > 8 else b""
            if body is None:
                return
            server.sendall(head + body)
            if code in (SSL_REQUEST, GSSENC_REQUEST):
                record["requests"].append("ssl" if code == SSL_REQUEST else "gssenc")
                answer = receive(server, 1)
                if answer is None:
                    return
                client.sendall(answer)
                record["answers"].append(answer.decode("ascii", "replace"))
                if answer != b"N":
                    relay(client, server)
                    return
                continue
            if code == CANCEL_REQUEST:
                record["requests"].append("cancel")
                relay(client, server)
                return
            record["protocol"] = f"{code >> 16}.{code & 0xFFFF}"
            record["startup"] = startup_parameters(body)
            break
        serve_session(client, server, record)
    except OSError as error:
        record["relay_error"] = type(error).__name__
    finally:
        client.close()
        server.close()


def refuse(client, record):
    client.close()


class Listener:
    def __init__(self, address, handle):
        host, port = address.rsplit(":", 1)
        self.address = address
        self.handle = handle
        self.accepted = 0
        self.connections = []
        self.workers = []
        self.stopping = threading.Event()
        self.sock = socket.create_server((host, int(port)))
        self.sock.settimeout(0.1)
        self.thread = threading.Thread(target=self.serve, daemon=True)
        self.thread.start()

    def serve(self):
        while not self.stopping.is_set():
            try:
                client, _ = self.sock.accept()
            except TimeoutError:
                continue
            except OSError:
                return
            client.settimeout(None)
            self.accepted += 1
            record = {
                "requests": [],
                "answers": [],
                "protocol": None,
                "startup": None,
                "authentication": [],
                "backend_pid": None,
                "server_errors": [],
                "ready": False,
            }
            self.connections.append(record)
            worker = threading.Thread(
                target=self.handle, args=(client, record), daemon=True
            )
            worker.start()
            self.workers.append(worker)

    def stop(self, wait):
        self.stopping.set()
        self.thread.join()
        self.sock.close()
        for worker in self.workers:
            worker.join(wait)
        return {
            "address": self.address,
            "accepted": self.accepted,
            "connections": self.connections,
            "unfinished": sum(1 for worker in self.workers if worker.is_alive()),
        }


def main():
    parser = argparse.ArgumentParser(prog="store-precheck-proxy.py")
    parser.add_argument("--socket")
    parser.add_argument("--forward", required=True)
    parser.add_argument("--decoy", required=True)
    parser.add_argument("--record", required=True)
    parser.add_argument("--stdout", required=True)
    parser.add_argument("--stderr", required=True)
    parser.add_argument("--timeout", type=float, default=120)
    parser.add_argument("command", nargs=argparse.REMAINDER)
    args = parser.parse_args()
    command = args.command[1:] if args.command[:1] == ["--"] else args.command
    if not command:
        parser.error("no command after --")
    forwarder = None
    if args.socket:
        forwarder = Listener(
            args.forward, lambda client, record: forward(client, args.socket, record)
        )
    decoy = Listener(args.decoy, refuse)
    timed_out = False
    with open(args.stdout, "wb") as out, open(args.stderr, "wb") as err:
        child = subprocess.Popen(
            command, stdin=subprocess.DEVNULL, stdout=out, stderr=err
        )
        try:
            status = child.wait(args.timeout)
        except subprocess.TimeoutExpired:
            timed_out = True
            child.kill()
            status = child.wait()
    record = {
        "command_exit": status,
        "timed_out": timed_out,
        "forwarder": forwarder.stop(10) if forwarder else None,
        "decoy": decoy.stop(10),
    }
    with open(args.record, "w", encoding="utf-8") as handle:
        json.dump(record, handle, indent=2)
        handle.write("\n")


if __name__ == "__main__":
    sys.exit(main())
