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


NAME = "envoy_private_projects"
if sys.argv[1] == "create":
    config = {
        "name": "KV_" + NAME, "subjects": [f"$KV.{NAME}.>"], "max_msgs_per_subject": 1, "max_consumers": -1, "max_msgs": -1,
        "max_bytes": -1, "max_age": 0, "max_msg_size": -1, "storage": "file", "retention": "limits", "discard": "new",
        "num_replicas": 1, "duplicate_window": 120000000000, "deny_delete": True, "allow_rollup_hdrs": True, "allow_direct": True,
    }
    print(ask("$JS.API.STREAM.CREATE.KV_" + NAME, json.dumps(config))[:300])
else:
    print(ask("$JS.API.STREAM.MSG.GET.KV_" + NAME, json.dumps({"last_by_subj": f"$KV.{NAME}.{sys.argv[2]}"}))[:400])
