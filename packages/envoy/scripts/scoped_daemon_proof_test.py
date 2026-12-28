import http.server
import json
import os
from pathlib import Path
import socketserver
import subprocess
import sys
import tempfile
import threading
import unittest


PROOF = Path(__file__).with_name("scoped-daemon-proof.py")
RELEASE_REVISION = "d" * 40

HUB = """
import json, pathlib, sys

home, words = pathlib.Path(__file__).parent, sys.argv[1:]
own, peer = (f"private.{key}.notifications.legion.wake" for key in ("EXAMPLE", "OTHER"))
api, stream = "$JS.API.", "ENVOY_NOTIFICATIONS"
admin, granted = "--nkey" in words, (home / "granted").read_text()
subject = words[-1] if "subscribe" in words else words[words.index("--raw") + 1]
if subject == api + "STREAM.INFO." + stream:
    answer = {"state": {"messages": 0}}
elif admin and subject == api + "CONSUMER.INFO." + stream + ".legion-go-EXAMPLE-private-wake":
    answer = {"config": {"filter_subject": own, "ack_policy": "explicit"},
              "ack_floor": {"stream_seq": 2 if (home / "wake").exists() else 0}}
elif admin and subject in (own, peer):
    (home / ("wake" if subject == own else "peer")).write_text(words[-1])
    answer = {"stream": stream, "seq": 2 if subject == own else 1}
elif subject == api + "DIRECT.GET." + stream + "." + peer and (admin or granted == "read"):
    answer = json.loads((home / "peer").read_text())
elif subject.endswith(".legion-go-OTHER-private-wake." + peer) and granted == "create":
    answer = {"name": "legion-go-OTHER-private-wake"}
else:
    action = "Subscription" if "subscribe" in words else "Publish"
    sys.exit(f'nats: Permissions Violation for {action} to "{subject}"')
print(json.dumps(answer))
"""
DATABASE = """
import json, pathlib, sys

wake = pathlib.Path(__file__).parent / "wake"
event = next(word.partition("=")[2] for word in sys.argv if word.startswith("event_id="))
print("t" if wake.exists() and json.loads(wake.read_text())["event_id"] == event else "f")
"""


class ScopedDaemonProofTest(unittest.TestCase):
    account = "system:serviceaccount:example:example-daemon"
    inbox = "_INBOX.system_3aserviceaccount_3aexample_3aexample-daemon.reply"
    refusal = """echo 'nats: Permissions Violation for Publish to "$JS.ACK.ENVOY_NOTIFICATIONS.legion-go-EXAMPLE-private-wake.1.1.1.0.0"' >&2; exit 1"""

    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.scratch = Path(directory.name)
        (self.scratch / "token").write_text("scratch", encoding="utf-8")
        nats = self.scratch / "nats"
        nats.write_text("""#!/usr/bin/env bash
case "$*" in
    *'$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS'*) [ ! -e "$0.lost" ] && echo '{"state":{"messages":0}}' ;;
    *'$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-EXAMPLE-private-wake'*)
        echo '{"config":{"filter_subject":"private.EXAMPLE.notifications.legion.wake","ack_policy":"explicit"}}' ;;
    *) . "$0.ack" ;;
esac
""", encoding="utf-8")
        nats.chmod(0o755)
        self.acknowledge(self.refusal)

    def scoped_release(self, granted=""):
        (self.scratch / "granted").write_text(granted, encoding="utf-8")
        for name, program in (("nats", HUB), ("psql", DATABASE)):
            (self.scratch / name).write_text(f"#!{sys.executable}\n{program}", encoding="utf-8")
            (self.scratch / name).chmod(0o755)

    def acknowledge(self, answer):
        (self.scratch / "nats.ack").write_text(answer, encoding="utf-8")

    def prove(self, *connections, **override):
        answers = {"/varz": {"server_name": "legion-scoped-proof-example", "port": 4222},
                   "/connz": {"total": len(connections), "connections": connections}}

        class Monitor(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(200)
                self.end_headers()
                self.wfile.write(json.dumps(answers[self.path.partition("?")[0]]).encode())

            def log_message(self, *args):
                pass

        server = http.server.HTTPServer(("127.0.0.1", 0), Monitor)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        options = {
            "server": "nats://127.0.0.1:4222", "monitor": f"http://127.0.0.1:{server.server_port}",
            "scratch-name": "legion-scoped-proof-example", "project": "EXAMPLE", "peer": "OTHER",
            "revision": RELEASE_REVISION, "account": self.account, "nats-account": "$G",
            "consumer": "legion-go-EXAMPLE-private-wake", "scratch-admin-seed": str(self.scratch / "seed"),
            "scratch-token-file": str(self.scratch / "token"), "scratch-db-port": "1", "scratch-db-user": "reader",
            **override,
        }
        return subprocess.run(
            [sys.executable, str(PROOF), *(word for name, value in options.items() for word in ("--" + name, value))],
            env={"PATH": os.pathsep.join([str(self.scratch), os.environ["PATH"]])},
            text=True, capture_output=True, timeout=15, check=False,
        )

    def daemon(self, inbox):
        return {"name": f"legion-daemon EXAMPLE legion@{RELEASE_REVISION}", "authorized_user": "daemon/" + self.account,
                "subscriptions_list": [inbox]}

    def test_an_absent_candidate_is_unknown(self):
        for connections in ((), ({**self.daemon(self.inbox), "name": "legion-daemon OTHER legion@" + RELEASE_REVISION},)):
            with self.subTest(connections=connections):
                result = self.prove(*connections)
                self.assertEqual(result.returncode, 3, result.stdout + result.stderr)
                self.assertIn("UNKNOWN", result.stderr)
                self.assertEqual(result.stdout, "")

    def test_unreadable_scratch_data_is_unknown(self):
        result = self.prove(self.daemon(self.inbox))
        self.assertEqual(result.returncode, 3, result.stdout + result.stderr)
        self.assertIn("scratch database", result.stderr)

    def test_a_monitor_that_speaks_no_http_is_unknown(self):
        class Hub(socketserver.BaseRequestHandler):
            def handle(self):
                self.request.sendall(b"INFO {}\r\n")

        server = socketserver.TCPServer(("127.0.0.1", 0), Hub)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        result = self.prove(monitor=f"http://127.0.0.1:{server.server_address[1]}")
        self.assertEqual(result.returncode, 3, result.stdout + result.stderr)
        self.assertIn("UNKNOWN", result.stderr)

    def test_a_missing_refusal_fails_only_on_a_hub_that_still_answers(self):
        def first(answer):
            return f'if [ ! -e "$0.first" ]; then touch "$0.first"; {answer}; exit; fi; {self.refusal}'

        for answer, code, error in (("echo +OK", 1, "no broker permission refusal"),
                                    (first("echo +OK"), 3, "at the second try alone"), (first("exit 1"), 3, "at the second try alone"),
                                    ('touch "$0.lost"; exit 1', 3, "STREAM.INFO")):
            with self.subTest(answer=answer):
                (self.scratch / "nats.first").unlink(missing_ok=True)
                self.acknowledge(answer)
                result = self.prove(self.daemon(self.inbox))
                self.assertEqual(result.returncode, code, result.stdout + result.stderr)
                self.assertIn(error, result.stderr)

    def test_a_scoped_release_passes(self):
        self.scoped_release()
        result = self.prove(self.daemon(self.inbox))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(json.loads(result.stdout)["verdict"], "pass")

    def test_a_grant_on_the_peers_lane_fails(self):
        for granted in ("read", "create"):
            with self.subTest(granted=granted):
                self.scoped_release(granted)
                (self.scratch / "wake").unlink(missing_ok=True)
                result = self.prove(self.daemon(self.inbox))
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertIn("no broker permission refusal", result.stderr)

    def test_the_old_client_control_fails(self):
        result = self.prove(self.daemon("_INBOX.abcdefghijklmnopqrstuv.*"))
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("scoped inbox", result.stderr)

    def test_an_invalid_input_is_no_failed_check(self):
        result = self.prove(self.daemon(self.inbox), server="nats://hub.example:4222")
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)


if __name__ == "__main__":
    unittest.main()
