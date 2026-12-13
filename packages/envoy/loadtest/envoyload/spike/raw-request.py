# The spike's raw request: python3 raw-request.py <port> <user> <subject> [payload] [header]
# connects as <user> (fixture password "test") with headers and no_responders on, subscribes
# _INBOX.capture.<user>, publishes one message to <subject> with that reply (HPUB with the header
# line, if given) and writes every byte the server sends until 2 s of silence. spike.sh runs it.
import json, socket, sys
port, user, subject = int(sys.argv[1]), sys.argv[2], sys.argv[3]
payload = (sys.argv[4] if len(sys.argv) > 4 else "{}").encode()
header = sys.argv[5] if len(sys.argv) > 5 else ""
connect = json.dumps({"name": user, "user": user, "pass": "test", "headers": True, "no_responders": True})
reply = "_INBOX.capture." + user.replace("-", "_")
if header:
    head = ("NATS/1.0\r\n" + header + "\r\n\r\n").encode()
    pub = ("HPUB " + subject + " " + reply + " " + str(len(head)) + " " + str(len(head) + len(payload)) + "\r\n").encode() + head
else:
    pub = ("PUB " + subject + " " + reply + " " + str(len(payload)) + "\r\n").encode()
wire = ("CONNECT " + connect + "\r\nSUB " + reply + " 1\r\n").encode() + pub + payload + b"\r\nPING\r\n"
with socket.create_connection(("127.0.0.1", port), timeout=2) as client:
    client.settimeout(2)
    client.sendall(wire)
    while True:
        try:
            chunk = client.recv(65536)
        except socket.timeout:
            break
        if not chunk:
            break
        sys.stdout.buffer.write(chunk)
