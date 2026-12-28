# The spike's pull: python3 pull-ack.py <port> <user> <durable> <+ACK|+TERM|none> pulls one message
# of ENVOY_NOTIFICATIONS's durable <durable> as <user> (fixture password "test"), answers its
# delivery on the delivery's own $JS.ACK reply subject with +ACK, with +TERM, or not at all (none),
# and writes every byte the server sends until 2 s of silence. spike.sh runs it.
import json, socket, sys
port, user, durable, action = int(sys.argv[1]), sys.argv[2], sys.argv[3], sys.argv[4]
connect = json.dumps({"name": user, "user": user, "pass": "test", "headers": True, "no_responders": True})
inbox = "_INBOX.capture." + user.replace("-", "_")
body = b'{"batch":1,"expires":2000000000}'
wire = (("CONNECT " + connect + "\r\nSUB " + inbox + " 1\r\nPUB $JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS." + durable
         + " " + inbox + " " + str(len(body)) + "\r\n").encode() + body + b"\r\nPING\r\n")
seen, answered = b"", action == "none"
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
        seen += chunk
        for line in seen.split(b"\r\n"):
            parts = line.split(b" ")
            if not answered and parts[0] in (b"MSG", b"HMSG") and len(parts) >= 5 and parts[3].startswith(b"$JS.ACK."):
                client.sendall(b"PUB " + parts[3] + b" " + str(len(action)).encode() + b"\r\n" + action.encode() + b"\r\n")
                answered = True
