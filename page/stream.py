import json
import socket
import sys


def ask(subject, body):
    link = socket.create_connection(("127.0.0.1", 24239), 5)
    link.settimeout(5)
    file = link.makefile("rb")
    file.readline()
    payload = body.encode()
    link.sendall(b'CONNECT {"verbose":false,"headers":true}\r\nSUB _INBOX.page 1\r\n')
    link.sendall(b"PUB " + subject.encode() + b" _INBOX.page " + str(len(payload)).encode() + b"\r\n" + payload + b"\r\n")
    while True:
        line = file.readline().decode(errors="replace").strip()
        if line.startswith(("MSG", "HMSG")):
            size = int(line.split()[-1])
            answer = file.read(size).decode(errors="replace")
            link.close()
            return answer


print(ask("$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS", json.dumps({"name": "ENVOY_NOTIFICATIONS", "subjects": ["notifications.>", "private.*.notifications.>"], "retention": "limits", "max_consumers": -1, "max_msgs": -1, "max_bytes": -1, "max_age": 604800000000000, "max_msg_size": -1, "discard": "old", "storage": "file", "num_replicas": 1, "duplicate_window": 120000000000, "allow_direct": True}))[:200])
