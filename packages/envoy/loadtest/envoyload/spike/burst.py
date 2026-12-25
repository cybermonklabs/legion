# The spike's busy load: python3 burst.py <port> <user> <subject> <count> connects as <user>
# (fixture password "test") and pipelines <count> requests to <subject> without waiting for any
# answer, so the server holds JetStream API requests in flight while spike.sh reads /varz beside
# it. It reads the answers until 5 s of silence and prints one JSON line: the requests sent, the
# answers counted on its own inbox, the protocol errors and the seconds it took. It keeps no wire
# bytes: the per-server raw captures hold the shapes.
import json, socket, sys, time
port, user, subject, count = int(sys.argv[1]), sys.argv[2], sys.argv[3], int(sys.argv[4])
connect = json.dumps({"name": user + " burst", "user": user, "pass": "test", "headers": True, "no_responders": True})
reply = "_INBOX.capture." + user.replace("-", "_") + ".burst"
pub = ("PUB " + subject + " " + reply + " 2\r\n{}\r\n").encode()
wire = ("CONNECT " + connect + "\r\nSUB " + reply + " 1\r\n").encode() + pub * count + b"PING\r\n"
seen, started = bytearray(), time.monotonic()
with socket.create_connection(("127.0.0.1", port), timeout=5) as client:
    client.settimeout(5)
    client.sendall(wire)
    while True:
        try:
            chunk = client.recv(65536)
        except socket.timeout:
            break
        if not chunk:
            break
        seen += chunk
        if b"PING\r\n" in chunk:
            client.sendall(b"PONG\r\n")
errors = seen.count(b"\r\n-ERR ") + (1 if seen.startswith(b"-ERR ") else 0)
answers = seen.count(("\nMSG " + reply + " ").encode()) + seen.count(("\nHMSG " + reply + " ").encode())
print(json.dumps({"subject": subject, "sent": count, "answers": answers, "protocol_errors": errors,
                  "bytes": len(seen), "seconds": round(time.monotonic() - started, 3)}))
