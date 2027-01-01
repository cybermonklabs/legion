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


class ScopedDaemonProofTest(unittest.TestCase):
    account = "system:serviceaccount:example:example-daemon"
    inbox = "_INBOX.system_3aserviceaccount_3aexample_3aexample-daemon.reply"

    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.scratch = Path(directory.name)
        (self.scratch / "token").write_text("scratch", encoding="utf-8")
        nats = self.scratch / "nats"
        nats.write_text("""#!/usr/bin/env bash
refuse() { echo "nats: Permissions Violation for $1 to \\"$2\\"" >&2; exit 1; }
floor=$(cat "$0.floor" 2>/dev/null || echo 0)
for ((word = 1; word < $#; word++)); do
    [ "${!word}" = --raw ] && subject=$((word + 1)) && subject=${!subject}
done
case "$*" in
    *' --inbox-prefix '*'$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS'*) refuse Publish "$subject" ;;
    *'$JS.API.CONSUMER.INFO.'*) [ -e "$0.lost" ] && exit 1 ;;&
    *'$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS'*) [ ! -e "$0.lost" ] && echo '{"state":{"messages":0}}' ;;
    *'$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-EXAMPLE-private-wake'*)
        echo '{"config":{"filter_subject":"private.EXAMPLE.notifications.legion.wake","ack_policy":"explicit"},"ack_floor":{"stream_seq":'$floor'}}' ;;
    *'$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-EXAMPLE-wake-project'*)
        echo '{"config":{"filter_subject":"notifications.legion.example.wake","ack_policy":"explicit"},"ack_floor":{"stream_seq":'$floor'}}' ;;
    *'$JS.ACK.'*) . "$0.ack" ;;
    *' --inbox-prefix '*' subscribe '*) refuse Subscription "${!#}" ;;
    *' --inbox-prefix '*) [ -e "$0.wide" ] && echo '{}' && exit; refuse Publish "$subject" ;;
    *'$JS.API.DIRECT.GET.'*) cat "$0.peer" ;;
    *' notifications.legion.other.wake '*) echo "${!#}" > "$0.peer"; echo '{"stream":"ENVOY_NOTIFICATIONS","seq":1}' ;;
    *'.wake '*) echo '{"stream":"ENVOY_NOTIFICATIONS","seq":2}' ;;
    *) exit 1 ;;
esac
""", encoding="utf-8")
        nats.chmod(0o755)
        self.acknowledge(self.refusal())

    def refusal(self, consumer="legion-go-EXAMPLE-wake-project"):
        return f"""echo 'nats: Permissions Violation for Publish to "$JS.ACK.ENVOY_NOTIFICATIONS.{consumer}.1.1.1.0.0"' >&2; exit 1"""

    def acknowledge(self, answer):
        (self.scratch / "nats.ack").write_text(answer, encoding="utf-8")

    def acknowledged_through(self, seq):
        (self.scratch / "nats.floor").write_text(str(seq), encoding="utf-8")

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
            "consumer": "legion-go-EXAMPLE-wake-project", "scratch-admin-seed": str(self.scratch / "seed"),
            "scratch-token-file": str(self.scratch / "token"),
            **override,
        }
        return subprocess.run(
            [sys.executable, str(PROOF), *(word for name, value in options.items() for word in (("--" + name,) if value is True else ("--" + name, value)))],
            env={"PATH": os.pathsep.join([str(self.scratch), os.environ["PATH"]])},
            text=True, capture_output=True, timeout=60, check=False,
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

    def test_a_second_client_of_the_daemons_account_is_unknown(self):
        self.acknowledged_through(2)
        other = {**self.daemon(self.inbox), "name": "legion-daemon EXAMPLE legion@" + "e" * 40}
        stranger = {**other, "authorized_user": "daemon/system:serviceaccount:example:another-daemon"}
        for connections, code, words in (((self.daemon(self.inbox), other), 3, "another client"),
                                         ((self.daemon(self.inbox), stranger), 0, '"verdict": "pass"')):
            with self.subTest(connections=connections):
                result = self.prove(*connections)
                self.assertEqual(result.returncode, code, result.stdout + result.stderr)
                self.assertIn(words, result.stdout + result.stderr)

    def test_the_proof_passes_only_where_the_daemon_acknowledged_the_wake_of_its_own_reader(self):
        for options in ({}, {"consumer": "legion-go-EXAMPLE-private-wake", "private": True}):
            for floor, code, words in ((2, 0, '"wake_acknowledged_through": 2'), (0, 1, "did not acknowledge the proof wake"),
                                       (3, 1, "unexpected traffic")):
                with self.subTest(options=options, floor=floor):
                    self.acknowledged_through(floor)
                    self.acknowledge(self.refusal(options.get("consumer", "legion-go-EXAMPLE-wake-project")))
                    result = self.prove(self.daemon(self.inbox), **options)
                    self.assertEqual(result.returncode, code, result.stdout + result.stderr)
                    self.assertIn(words, result.stdout + result.stderr)

    def test_unreadable_scratch_data_is_unknown(self):
        (self.scratch / "nats.lost").touch()
        result = self.prove(self.daemon(self.inbox))
        self.assertEqual(result.returncode, 3, result.stdout + result.stderr)
        self.assertIn("STREAM.INFO", result.stderr)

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
        def first(answer, then=None):
            return f'if [ ! -e "$0.first" ]; then touch "$0.first"; {answer}; exit; fi; {then or self.refusal()}'

        for answer, code, error in (("echo +OK", 1, "no broker permission refusal"),
                                    (first("exit 1", then="echo +OK"), 1, "no broker permission refusal"),
                                    (first("echo +OK", then="exit 1"), 1, "no broker permission refusal"),
                                    ("exit 1", 1, "neither try of Publish to $JS.ACK."), ("exit 124", 1, "neither try of Publish to $JS.ACK."),
                                    (first("echo +OK"), 3, "at the second try alone"), (first("exit 1"), 3, "at the second try alone"),
                                    ('touch "$0.lost"; exit 1', 3, "CONSUMER.INFO")):
            with self.subTest(answer=answer):
                (self.scratch / "nats.first").unlink(missing_ok=True)
                self.acknowledge(answer)
                result = self.prove(self.daemon(self.inbox))
                self.assertEqual(result.returncode, code, result.stdout + result.stderr)
                self.assertIn(error, result.stderr)
                verdict = {1: "scoped daemon proof failed: ", 3: "UNKNOWN: the scoped daemon proof could not judge the candidate: "}
                self.assertTrue(result.stderr.startswith(verdict[code]), result.stderr)

    def test_a_daemon_login_that_the_hub_refuses_nothing_fails(self):
        (self.scratch / "nats.wide").touch()
        result = self.prove(self.daemon(self.inbox))
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("no broker permission refusal for Publish", result.stderr)

    def test_the_old_client_control_fails(self):
        result = self.prove(self.daemon("_INBOX.abcdefghijklmnopqrstuv.*"))
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("scoped inbox", result.stderr)

    def test_the_consumer_is_the_reader_of_its_subject(self):
        public, private = "legion-go-EXAMPLE-wake-project", "legion-go-EXAMPLE-private-wake"
        self.acknowledged_through(2)
        passed, refused = (0, '"verdict": "pass"'), (2, "invalid full revision, project pair")
        for (code, reached), options in (
            (passed, {"consumer": public}),
            (passed, {"consumer": private, "private": True}),
            (refused, {"consumer": private}),
            (refused, {"consumer": public, "private": True}),
            (refused, {"consumer": private + "~0123456789abcdefghijkl", "private": True}),
        ):
            with self.subTest(options=options):
                self.acknowledge(self.refusal(options["consumer"]))
                result = self.prove(self.daemon(self.inbox), **options)
                self.assertEqual(result.returncode, code, result.stdout + result.stderr)
                self.assertIn(reached, result.stdout + result.stderr)

    def test_an_invalid_input_is_no_failed_check(self):
        result = self.prove(self.daemon(self.inbox), server="nats://hub.example:4222")
        self.assertEqual(result.returncode, 2, result.stdout + result.stderr)


if __name__ == "__main__":
    unittest.main()
