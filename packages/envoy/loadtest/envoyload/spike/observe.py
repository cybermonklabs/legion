# The spike's plain observer: python3 observe.py <port> <user> <subjects> <seconds> connects as
# <user> (fixture password "test") with headers on, subscribes to each subject of the
# comma-separated list, answers each of the server's PINGs and writes every byte the server sends,
# unchanged, until the stated seconds pass or the server closes the connection. It publishes
# nothing. It finds a PING by the protocol's framing, as check.py splits a capture: a control line
# may end in a later read than the one it began in, and each MSG or HMSG frame's headers, payload
# and closing CRLF are passed over by the byte count its line states, so PING text inside a frame
# is no PING. A MSG or HMSG line that states no byte count ends it with exit 1, since no later PING
# could then be found. spike.sh runs it.
import json, socket, sys, time
port, user, subjects, seconds = int(sys.argv[1]), sys.argv[2], sys.argv[3].split(","), float(sys.argv[4])
connect = json.dumps({"name": user, "user": user, "pass": "test", "headers": True})
subs = "".join("SUB " + s + " " + str(i + 1) + "\r\n" for i, s in enumerate(subjects))
wire = ("CONNECT " + connect + "\r\n" + subs + "PING\r\n").encode()
deadline = time.monotonic() + seconds
# line is a control line that the last read left without its CRLF; body is how many bytes of a
# frame (headers, payload and closing CRLF) are still to come.
line, body = b"", 0
with socket.create_connection(("127.0.0.1", port), timeout=2) as client:
    client.sendall(wire)
    while time.monotonic() < deadline:
        client.settimeout(max(0.1, deadline - time.monotonic()))
        try:
            chunk = client.recv(65536)
        except socket.timeout:
            break
        if not chunk:
            break
        sys.stdout.buffer.write(chunk)
        data, pos, pings = line + chunk, 0, 0
        while True:
            # A body that runs past this read takes all of it, so no CRLF is found after it.
            skip = min(body, len(data) - pos)
            pos, body = pos + skip, body - skip
            end = data.find(b"\r\n", pos)
            if end < 0:
                break
            op, pos = data[pos:end].split(b" "), end + 2
            if op[0] in (b"MSG", b"HMSG"):
                if len(op) not in ((4, 5) if op[0] == b"MSG" else (5, 6)) or not op[-1].isdigit():
                    sys.exit("observe.py: a " + op[0].decode() + " line states no byte count, so its frame cannot be passed over")
                body = int(op[-1]) + 2
            elif op == [b"PING"]:
                pings += 1
        line = data[pos:]
        if pings:
            client.sendall(b"PONG\r\n" * pings)
