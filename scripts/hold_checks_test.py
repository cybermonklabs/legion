import copy
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


SCRIPTS = Path(__file__).resolve().parent
EVENTS = ["account-disabled", "account-enabled", "identifier-recycled", "address-bound"]
IMAGES = {"sign-in": "sha256:" + "1" * 64, "dispatch": "sha256:" + "2" * 64,
          "cipher": "sha256:" + "3" * 64, "listener": "sha256:" + "4" * 64}

SOURCE = '''#!/usr/bin/env python3
import json
import os
from pathlib import Path
import sys

expected, data = json.loads(Path(os.environ['FIXTURE']).read_text())
if sys.argv[1:] != expected:
    print(f'unexpected call: {sys.argv[1:]}', file=sys.stderr)
    sys.exit(99)
Path(os.environ['CALL_LOG']).write_text(json.dumps(sys.argv[1:]))
if data is not None:
    print(json.dumps(data))
'''

PSQL = '''#!/usr/bin/env python3
import json
import os
from pathlib import Path
import sys

args = ["-X", "-qAt", "-v", "ON_ERROR_STOP=1"]
queries = {
    "dispatch": ("public.people", "held_since"),
    "cipher": ("public.person_standing", "held"),
}
service = os.environ['PGSERVICE']
if service not in queries or sys.argv[1:] != args:
    sys.exit(99)
sql = sys.stdin.read().lower()
if "begin read only" not in sql or not all(text in sql for text in queries[service]):
    sys.exit(99)
data = json.loads(Path(os.environ['DB_FIXTURE']).read_text())
if service in data:
    print(json.dumps(data[service]))
'''


def probe(path, replica, at, status=200, code=""):
    return dict(path=path, replica=replica, at_ms=at, status=status, code=code)


def roll(stage, first, second, at, active, final=False):
    return dict(stage=stage, at_ms=at, active=active, serving=[
        dict(replica=first, issuer="signin" if final or stage == "issuer-1" else "google", stream=True),
        dict(replica=second, issuer="signin" if final else "google", stream=stage != "stream-1"),
    ])


def bound_observations(switch=False):
    dispatch = ["dispatch-1", "dispatch-2"] if switch else ["dispatch-1"]
    probes = [("dispatch", replica, 401, "MEMBERSHIP_HELD") for replica in dispatch]
    probes.append(("cipher", "cipher-1", 400, "membership_held"))
    if not switch:
        probes.append(("listener", "listener-1", 401, "MEMBERSHIP_HELD"))
    data = dict(
        isolated=True,
        images=IMAGES.copy(),
        probes=[probe(path, replica, 800) for path, replica, _, _ in probes] +
               [probe(path, replica, 1200, code=word, status=status) for path, replica, status, word in probes],
        renewal=dict(address="fixture@example.test", at_ms=900, scheduled=True, error="invalid_grant"),
        hold=dict(address="fixture@example.test", committed_ms=1000),
    )
    if switch:
        data["rollout"] = [
            dict(stage="initial", at_ms=100, active=False, serving=[
                dict(replica="dispatch-old-1", issuer="google", stream=False),
                dict(replica="dispatch-old-2", issuer="google", stream=False),
            ]),
            roll("stream-1", "dispatch-1", "dispatch-old-2", 200, False),
            roll("stream-2", "dispatch-1", "dispatch-2", 300, False),
            roll("active", "dispatch-1", "dispatch-2", 400, True),
            roll("issuer-1", "dispatch-new-1", "dispatch-2", 1400, True),
            roll("issuer-2", "dispatch-new-1", "dispatch-new-2", 1600, True, final=True),
        ]
        for at, replicas in [(1400, ["dispatch-new-1", "dispatch-2"]), (1600, ["dispatch-new-1", "dispatch-new-2"])]:
            data["probes"].extend(probe("dispatch", replica, at, 401, "MEMBERSHIP_HELD") for replica in replicas)
            data["probes"].append(probe("cipher", "cipher-1", at, 400, "membership_held"))
    else:
        data["connections"] = [dict(path=path, opened_ms=800, closed_ms=1200) for path in ("nats", "relay")]
    return data


def stack_observations():
    return dict(
        active=True,
        replicas=[dict(name=f"sign-in-{i}", ready=True, discovery=200, history=200, signing_key="key-a")
                  for i in range(2)],
        redirect="https://signin.example.test/callback",
        google_redirects=["https://signin.example.test/callback"],
        readers=[dict(name=name, instances=[dict(name=f"{name}-0", events=EVENTS[:])],
                      serving=[dict(name=f"{name}-0", enforcing_build=True, stream=True,
                                    signing_key="key-a", recorded=True)])
                 for name in ("dispatch", "cipherd", "envoy-broker")],
    )


def burst_observations():
    return dict(
        isolated=True,
        images=IMAGES.copy(),
        consumers=["dispatch", "cipherd", "envoy-broker"],
        holds=[dict(address=f"test-{n}@example.test", committed_ms=n * 100,
                    applied_ms={name: n * 100 + 400 for name in ("dispatch", "cipherd", "envoy-broker")})
               for n in range(100)],
        max_pool_wait_ms={"sign-in": 10, "dispatch": 20, "cipher": 30},
    )


class HoldChecks(unittest.TestCase):
    def run_check(self, check, args, data, source_args, status, text, *, database=None):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            for name, program in (("capture", SOURCE), ("psql", PSQL)):
                path = root / name
                path.write_text(program)
                path.chmod(0o755)
            (root / "response.json").write_text(json.dumps([source_args, data]))
            (root / "db.json").write_text(json.dumps(database))
            images = root / "expected-images.json"
            images.write_text(json.dumps(IMAGES))
            env = dict(os.environ, FIXTURE=str(root / "response.json"), DB_FIXTURE=str(root / "db.json"),
                       CALL_LOG=str(root / "calls"), HOLD_SIGNIN_RIG=str(root / "capture"),
                       HOLD_SIGNIN_RIG_IMAGES=str(images),
                       HOLD_SIGNIN_STACK_READ=str(root / "capture"),
                       HOLD_STAGING_DISPATCH_PGSERVICE="dispatch", HOLD_STAGING_CIPHER_PGSERVICE="cipher",
                       HOLD_PRODUCTION_DISPATCH_PGSERVICE="dispatch", HOLD_PRODUCTION_CIPHER_PGSERVICE="cipher",
                       PATH=f"{root}{os.pathsep}{os.environ['PATH']}")
            result = subprocess.run(["bash", str(SCRIPTS / f"hold-{check}.sh"), *args],
                                    env=env, capture_output=True, text=True, timeout=10, check=False)
            output = result.stdout + result.stderr
            self.assertEqual(result.returncode, status, output)
            self.assertIn(text, output)
            self.assertEqual(json.loads((root / "calls").read_text()), source_args)

    def test_bound_live(self):
        good = bound_observations()
        cases = [("complete", good, 0, "PASS")]
        cases.append(("shared staging", dict(good, isolated=False), 1, "isolated rig required"))
        cases.append(("wrong image", dict(good, images=dict(IMAGES, dispatch="sha256:" + "5" * 64)),
                      1, "Dispatch image"))
        cases.append(("missing image", dict(good, images={"sign-in": IMAGES["sign-in"]}), 2, "image"))
        different = copy.deepcopy(good)
        different["hold"]["address"] = "different@example.test"
        cases.append(("different hold address", different, 1, "tie the held address"))
        late = copy.deepcopy(good)
        late["probes"][4]["at_ms"] = 11200
        cases.append(("stopped cipher reader", late, 1, "cipher-1"))
        expired = copy.deepcopy(good)
        expired["probes"][0].update(status=401, code="EXPIRED")
        cases.append(("expired token", expired, 1, "dispatch-1"))
        slow_relay = copy.deepcopy(good)
        slow_relay["connections"][1]["closed_ms"] = 11001
        cases.append(("late relay close", slow_relay, 1, "relay"))
        slow_nats = copy.deepcopy(good)
        slow_nats["connections"][0]["closed_ms"] = 11001
        cases.append(("late NATS close", slow_nats, 1, "nats"))
        forced = copy.deepcopy(good)
        forced["renewal"]["scheduled"] = False
        cases.append(("forced renewal", forced, 1, "scheduled"))
        wrong = copy.deepcopy(good)
        wrong["probes"].append(probe("listener", "listener-1", 1100, 503, "HOLD_UNCHECKABLE"))
        cases.extend([("wrong refusal", wrong, 1, "listener-1"), ("empty read", None, 2, "UNKNOWN")])
        for name, data, status, text in cases:
            with self.subTest(name=name):
                self.run_check("bound-live", ["--rig"], data, ["bound", "--probe-ms", "200"], status, text)

    def test_bound_switch(self):
        good = bound_observations(switch=True)
        cases = [("complete", good, 0, "PASS")]
        inactive = copy.deepcopy(good)
        inactive["rollout"] = inactive["rollout"][:3]
        inactive["activation_missing_consumer"] = "cipherd"
        cases.append(("cipher stream unset", inactive, 1, "cipherd"))
        ignores = copy.deepcopy(good)
        ignores["probes"][5].update(status=200, code="")
        cases.append(("cipher ignores hold", ignores, 1, "cipher-1"))
        no_stream = copy.deepcopy(good)
        no_stream["rollout"][4]["serving"][0]["stream"] = False
        no_stream["probes"][6].update(status=200, code="")
        cases.append(("new issuer without stream", no_stream, 1, "forward update lacks stream settings on dispatch-new-1"))
        first_ignores = copy.deepcopy(good)
        first_ignores["probes"][4].update(status=200, code="")
        cases.append(("old issuer ignores applied hold", first_ignores, 1, "dispatch-2"))
        early = copy.deepcopy(good)
        early["rollout"][1]["active"] = True
        cases.append(("early activation", early, 1, "dispatch-old-2"))
        back = copy.deepcopy(good)
        back["rollout"][5]["serving"][0]["issuer"] = "google"
        cases.append(("reverse issuer switch", back, 1, "issuer-2 has unexpected issuers"))
        lapsed = copy.deepcopy(good)
        lapsed["probes"][9].update(status=200, code="")
        cases.append(("new replica serves during the issuer update", lapsed, 1, "dispatch-new-1 returned 200"))
        both = copy.deepcopy(good)
        both["rollout"][1]["serving"][1]["replica"] = "dispatch-unknown"
        cases.append(("first update replaces both replicas", both, 1, "did not preserve"))
        for name, replica, at in [
            ("retired replica still serves", "dispatch-1", 1450),
            ("new replica serves before snapshot", "dispatch-new-1", 1300),
            ("unlisted replica still serves", "dispatch-3", 1500),
        ]:
            bad = copy.deepcopy(good)
            bad["probes"].append(probe("dispatch", replica, at))
            cases.append((name, bad, 1, f"{replica} returned 200"))
        issuer = copy.deepcopy(good)
        for snapshot in issuer["rollout"][:2]:
            snapshot["serving"][1]["issuer"] = "signin"
        cases.append(("stream update changes the issuer", issuer, 1, "changed issuer before the hold"))
        stream = copy.deepcopy(good)
        stream["rollout"][2]["serving"][1]["stream"] = False
        cases.append(("stream update omits settings", stream, 1, "stream-2 has unexpected stream settings"))
        renewal = copy.deepcopy(good)
        renewal["renewal"]["at_ms"] = 380
        for row in renewal["probes"][:3]:
            row["at_ms"] = 360
        cases.append(("renewal before activation", renewal, 1, "renewal and commit must follow activation"))
        clock = copy.deepcopy(good)
        clock["rollout"][2]["at_ms"] = clock["rollout"][1]["at_ms"]
        cases.append(("rollout clock repeats", clock, 1, "clock did not advance"))
        for name, data, status, text in cases:
            with self.subTest(name=name):
                self.run_check("bound-live", ["--rig", "--switch"], data,
                               ["bound", "--probe-ms", "200", "--switch"], status, text)

    def test_zero_dispatch_holds(self):
        empty = dict(dispatch=dict(legacy_column=False, held=[]), cipher=[])
        legacy = copy.deepcopy(empty)
        legacy["dispatch"] = dict(legacy_column=True, held=["ada@example.test"])
        cipher = dict(empty, cipher=["fran@example.test"])
        cases = [
            ("both zero", empty, [], 0, "Dispatch=0 sign-in=0 Cipher=0"),
            ("legacy hold recorded", legacy, ["ada@example.test"], 1,
             "Dispatch has held_since or legacy holds: ada@example.test"),
            ("missing sign-in hold", legacy, [], 1, "sign-in has no hold for ada@example.test"),
            ("empty legacy column", dict(empty, dispatch=dict(legacy_column=True, held=[])), [], 1, "Dispatch has held_since"),
            ("sign-in record without Dispatch row", empty, ["hold@example.test"], 1, "hold@example.test"),
            ("cipher holds", cipher, [], 1, "fran@example.test"),
            ("unread sign-in", empty, None, 2, "UNKNOWN"),
            ("unread Dispatch", dict(cipher=[]), [], 2, "Dispatch"),
        ]
        for stack in ("staging", "production"):
            for name, database, data, status, text in cases:
                with self.subTest(stack=stack, name=name):
                    self.run_check("zero-dispatch-holds", ["--stack", stack], data,
                                   ["legacy-holds", "--stack", stack], status, text, database=database)

    def test_signin_stack(self):
        good = stack_observations()
        cases = [("complete", good, 0, "replicas=2 consumers=3 instances=3 recorded_pods=3")]
        cases.append(("inactive history", dict(good, active=False), 1, "people history is inactive"))
        stopped = copy.deepcopy(good)
        stopped["replicas"][1]["ready"] = False
        cases.append(("stopped replica", stopped, 1, "sign-in-1"))
        absent = copy.deepcopy(good)
        absent["replicas"].pop()
        cases.append(("only one replica", absent, 1, "expected 2"))
        no_discovery = copy.deepcopy(good)
        no_discovery["replicas"][1]["discovery"] = 503
        cases.append(("discovery error", no_discovery, 1, "sign-in-1 discovery"))
        no_history = copy.deepcopy(good)
        no_history["replicas"][1]["history"] = 503
        cases.append(("history error", no_history, 1, "sign-in-1"))
        drift = copy.deepcopy(good)
        drift["replicas"][1]["signing_key"] = "key-b"
        cases.append(("replicas disagree on key", drift, 1, "different signing keys"))
        cases.append(("missing configured consumer", dict(good, readers=good["readers"][:2]), 1, "envoy-broker"))
        mismatch = copy.deepcopy(good)
        mismatch["readers"][1]["serving"][0]["signing_key"] = "wrong"
        cases.append(("different key", mismatch, 1, "cipherd-0"))
        redirect = copy.deepcopy(good)
        redirect["google_redirects"] = ["https://somewhere.example.test/callback"]
        cases.append(("missing redirect", redirect, 1, "redirect"))
        for field in ("enforcing_build", "stream", "recorded"):
            bad = copy.deepcopy(good)
            bad["active"] = False
            bad["readers"][0]["serving"][0][field] = False
            cases.append((field, bad, 1, "dispatch-0"))
        three = copy.deepcopy(good)
        three["active"] = False
        three["readers"][0]["instances"].append(dict(name="dispatch-older-1", events=EVENTS[:3]))
        cases.append(("older instance declares three", three, 1, "dispatch-older-1"))
        no_reader = copy.deepcopy(good)
        no_reader["readers"][1]["instances"] = []
        no_pods = copy.deepcopy(good)
        no_pods["readers"][1]["serving"] = []
        cases.append(("no serving pod", no_pods, 1, "cipherd: no serving pod"))
        cases.extend([("no instance", no_reader, 1, "cipherd"), ("unread stack", None, 2, "UNKNOWN")])
        for stack in ("staging", "production"):
            for name, data, status, text in cases:
                with self.subTest(stack=stack, name=name):
                    self.run_check("signin-deployed", ["--stack", stack], data,
                                   ["signin", "--stack", stack], status, text)

    def test_signin_rig(self):
        good = burst_observations()
        cases = [("complete", good, 0, "holds=100 consumers=3")]
        cases.append(("shared staging in burst", dict(good, isolated=False), 1, "isolated rig required"))
        cases.append(("unknown burst image", dict(good, images={"cipher": IMAGES["cipher"]}), 2, "image"))
        cases.append(("missing burst consumer", dict(good, consumers=["dispatch", "cipherd"]), 1, "envoy-broker"))
        pool = copy.deepcopy(good)
        pool["max_pool_wait_ms"]["cipher"] = 101
        cases.append(("pool with two connections", pool, 1, "cipher"))
        late = copy.deepcopy(good)
        late["holds"][0]["applied_ms"]["envoy-broker"] = 2001
        cases.append(("late apply", late, 1, "envoy-broker"))
        missing = copy.deepcopy(good)
        missing["holds"][0]["applied_ms"].pop("dispatch")
        cases.append(("unread apply", missing, 2, "dispatch"))
        few = copy.deepcopy(good)
        few["holds"].pop()
        cases.append(("fewer commits", few, 1, "99"))
        duplicated = copy.deepcopy(good)
        duplicated["holds"][1]["address"] = duplicated["holds"][0]["address"]
        cases.extend([("duplicate commit", duplicated, 1, "test-0"), ("unread rig", None, 2, "UNKNOWN")])
        for name, data, status, text in cases:
            with self.subTest(name=name):
                self.run_check("signin-deployed", ["--rig"], data, ["burst", "--accounts", "100"], status, text)


if __name__ == "__main__":
    unittest.main()
