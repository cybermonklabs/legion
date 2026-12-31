import json
from pathlib import Path
import subprocess
import unittest


LIB = Path(__file__).with_name("lib")
BUILD = "legion@" + "a" * 40
SERVICES = (
    "listener/example-hub/*=system:serviceaccount:example-ns:example-listener "
    "role-service/-/*=system:serviceaccount:example-ns:example-role-service"
)
USER_KEY = "U" + "A" * 55
AUTH_CONF = f"""authorization {{
  users: [
    # example-auth
    {{"nkey": "{USER_KEY}", "permissions": {{"publish": {{"allow": ["$SYS._INBOX.>"]}}, "subscribe": {{"allow": ["$SYS.REQ.USER.AUTH envoy-auth"]}}}}}}
  ]
  auth_callout {{
    issuer: "A{'A' * 55}"
    auth_users: ["{USER_KEY}"]
    xkey: "X{'A' * 55}"
  }}
}}
"""


def leg(name, answer, arg="0"):
    out = answer if isinstance(answer, str) else json.dumps(answer)
    return {"leg": name, "arg": arg, "rc": 0, "out": out, "err": ""}


def subjects(family, *names):
    state = {"subjects": {name: 1 for name in names}}
    answer = {"type": "io.nats.jetstream.api.v1.stream_info_response", "total": len(names), "offset": 0, "state": state}
    return leg("subjects", answer, f"{family} 0")


def second_reading(classified):
    """What the gate reads on a hub that is past the old subjects, whose auth service admits SERVICES."""
    listener = {"ns": "example-ns", "pod": "example-listener-0", "uid": "uid-1", "container": "listener", "restarts": 0, "machine": "example-hub", "running": True}
    metrics = 'envoy_listener_start_time_seconds{machine="example-hub"} 1000\n# TYPE envoy_listener_legacy_subjects_total counter\n'
    consumers = [
        {"name": "legion-go-example-dispatch", "config": {"filter_subject": "notifications.dispatch.issue.EXAMPLE.*.created"}, "ack_floor": {"stream_seq": 90}},
        {"name": "listener-example-hub", "config": {"filter_subject": "notifications.github.>"}, "ack_floor": {"stream_seq": 90}},
    ]
    stream = {"type": "io.nats.jetstream.api.v1.stream_info_response", "config": {"metadata": {"envoy_stream_id": "stream-1"}}, "state": {"last_seq": 90}}
    connections = [{"cid": 1, "name": "example-census"}, {"cid": 2, "name": f"envoy-listener {BUILD}"}]
    census = {"server": {"name": "hub-0"}, "data": {"total": 2, "offset": 0, "connections": connections}}
    return {
        "context": "example", "started_at": 5000, "finished_at": 5010,
        "earlier": {
            "verdict": "complete", "read_at": "1970-01-01T00:50:00Z", "finished_at": 3000, "stream": {"id": "stream-1", "last_seq": 80},
            "listeners": [{"id": "the listener", "kind": "pod", "uid": "uid-1", "container": "listener", "restarts": 0, "read_at": 2990, "start": 1000, "counts": {}}],
        },
        "pods_error": None, "other_bus": [], "bus": "nats://hub:4222", "bus_aliases": [], "outside": [],
        "pods": [listener | {"read": {"ok": True, "at": 4990, "text": metrics}}],
        "job": {"ok": True, "error": None, "lines": [
            leg("user_info", {"data": {"user": "listener/example-hub", "account": "A"}}),
            leg("stream_info", stream),
            leg("consumers", {"type": "io.nats.jetstream.api.v1.consumer_list_response", "total": 2, "offset": 0, "consumers": consumers}),
            subjects("notifications.dispatch.issue.>", "notifications.dispatch.issue.EXAMPLE.EXAMPLE-1.created"),
            subjects("notifications.agent.>", "notifications.agent.EXAMPLE.ses_a"),
            subjects("notifications.envoy.exceptions.notifications.agent.>"),
            subjects("notifications.envoy.kept.>"),
            leg("interest_keys", "ses_a\n"),
            leg("interest", {"session_id": "ses_a", "topics": ["notifications.github.>"]}, "ses_a"),
            leg("end", ""),
        ]},
        "facts": {
            "new_form_commit": "c" * 40,
            "a1": {"missing": [], "rc": 0, "error": None, "lines": ["PASS: envoy runs a build past the old form", "GATE OPEN"]},
            "census": {"missing": [], "name": "example-census", "error": None, "lines": [leg("census", census)]},
            "hub": {"error": None, "servers": ["hub-0"]},
            "builds": {BUILD: {"verdict": "pass", "detail": "ahead"}},
            "a3": {
                "missing": [], "rc": 0, "error": None, "outside": [], "lines": ["PASS: envoy runs a build past the old form", "GATE OPEN"],
                "auth": {"error": None, "configmap": "example", "text": AUTH_CONF}, "broker": {"given": True, "value": SERVICES},
                "callout_kinds": classified["kinds"], "callout_session": classified["session"],
                "map": [{"identity": "listener/example-hub", "key": "envoy"}],
            },
        },
    }


class RoleServiceEntryTest(unittest.TestCase):
    def judge(self, classified):
        run = subprocess.run(
            ["jq", "-L", str(LIB), "-f", str(LIB / "legacy-subjects-gate-judge.jq")],
            input=json.dumps(second_reading(classified)), capture_output=True, text=True, check=False,
        )
        self.assertEqual(run.returncode, 0, run.stderr)
        return json.loads(run.stdout)

    def test_the_gate_opens_on_a_hub_whose_auth_service_admits_a_role_service(self):
        classified = json.loads((LIB / "legacy-subjects-gate-callout-publishers.json").read_text())
        judged = self.judge(classified)
        self.assertEqual(judged["verdict"], "open", "\n".join(judged["lines"]))
        self.assertEqual(judged["record"]["facts"]["publishers"]["users"], ["listener/example-hub"])

        del classified["kinds"]["role-service"]
        judged = self.judge(classified)
        self.assertEqual(judged["verdict"], "unknown", "\n".join(judged["lines"]))
        [why] = judged["record"]["unknown"]
        self.assertIn("admits entries of the kind(s) role-service", why)


if __name__ == "__main__":
    unittest.main()
