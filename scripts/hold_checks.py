import argparse
import json
import os
import re
import subprocess
import sys
from collections import defaultdict
from pathlib import Path


EVENTS = {"account-disabled", "account-enabled", "identifier-recycled", "address-bound"}
CONSUMERS = {"dispatch", "cipherd", "envoy-broker"}
REFUSALS = {"dispatch": (401, "MEMBERSHIP_HELD"), "cipher": (400, "membership_held"),
            "listener": (401, "MEMBERSHIP_HELD")}
RIG_IMAGES = ("sign-in", "dispatch", "cipher", "listener")
IMAGE_DIGEST = re.compile(r"sha256:[0-9a-f]{64}")

DISPATCH_QUERY = r"""BEGIN READ ONLY;
SELECT EXISTS (
    SELECT FROM pg_attribute
    WHERE attrelid = 'public.people'::regclass AND attname = 'held_since' AND NOT attisdropped
) AS legacy_column \gset
\if :legacy_column
SELECT json_build_object('legacy_column', true, 'held',
    COALESCE(json_agg(email ORDER BY email), '[]'::json))
FROM public.people WHERE held_since IS NOT NULL;
\else
SELECT json_build_object('legacy_column', false, 'held', '[]'::json);
\endif
COMMIT;
"""
CIPHER_QUERY = """BEGIN READ ONLY;
SELECT COALESCE(json_agg(person ORDER BY person), '[]'::json)
FROM public.person_standing WHERE held IS TRUE;
COMMIT;
"""


class Verdict(Exception):
    def __init__(self, exit_code, subject, message):
        super().__init__(f"{subject}: {message}")
        self.exit_code = exit_code


def require(subject, condition, message):
    if not condition:
        raise Verdict(1, subject, message)


def need(subject, condition, message):
    if not condition:
        raise Verdict(2, subject, message)


def member(row, name, kind, subject):
    value = row.get(name) if isinstance(row, dict) else None
    need(subject, type(value) is kind and (kind is not str or bool(value)), f"could not read {name}")
    return value


def unique_names(values, subject):
    need(subject, all(isinstance(name, str) and name for name in values), "could not read names")
    need(subject, len(set(values)) == len(values), "duplicate names in the read")
    return set(values)


def read_json(command, subject, *, timeout, **kwargs):
    try:
        result = subprocess.run(command, capture_output=True, check=False, timeout=timeout, **kwargs)
    except (OSError, subprocess.TimeoutExpired) as error:
        raise Verdict(2, subject, f"could not read ({type(error).__name__})") from error
    need(subject, result.returncode == 0, f"read command exited {result.returncode}")
    try:
        return json.loads(result.stdout)
    except ValueError as error:
        raise Verdict(2, subject, "no readable JSON response") from error


def evidence(variable, arguments, timeout):
    executable = os.environ.get(variable)
    need(variable, bool(executable), f"no reader configured for {arguments[0]}")
    return read_json([executable, *arguments], f"{variable} {arguments[0]}", timeout=timeout, stdin=subprocess.DEVNULL)


def expected_rig_images():
    setting = "HOLD_SIGNIN_RIG_IMAGES"
    path = os.environ.get(setting)
    need(setting, bool(path), "no production release image list configured")
    try:
        data = json.loads(Path(path).read_text(encoding="utf-8"))
    except (OSError, ValueError) as error:
        raise Verdict(2, setting, f"could not read release images ({type(error).__name__})") from error
    expected = {}
    for name in RIG_IMAGES:
        digest = member(data, name, str, setting)
        need(setting, IMAGE_DIGEST.fullmatch(digest), f"could not read the release digest for {name}")
        expected[name] = digest
    return expected


def verify_rig_images(data, expected):
    images = member(data, "images", dict, "rig release")
    for name, digest in expected.items():
        observed = images.get(name)
        need("release-image-read", isinstance(observed, str) and IMAGE_DIGEST.fullmatch(observed),
             f"could not read the {name} image digest")
        require("release-image-match", observed == digest,
                f"{name.capitalize()} image is {observed}, expected {digest}")
    print("rig images " + " ".join(f"{name}={digest}" for name, digest in expected.items()))


def database(stack, database_name, query):
    setting = f"HOLD_{stack.upper()}_{database_name.upper()}_PGSERVICE"
    service = os.environ.get(setting)
    need(database_name, bool(service), f"{setting} is unset")
    return read_json(["psql", "-X", "-qAt", "-v", "ON_ERROR_STOP=1"], database_name,
                     input=query.encode(), env=dict(os.environ, PGSERVICE=service, PGCONNECT_TIMEOUT="10"), timeout=30)


def zero_holds(stack):
    stored = evidence("HOLD_SIGNIN_STACK_READ", ["legacy-holds", "--stack", stack], 120)
    need("sign-in", isinstance(stored, list), "could not read legacy hold records")
    sign_in = unique_names(stored, "sign-in")
    dispatch = database(stack, "Dispatch", DISPATCH_QUERY)
    legacy_column = member(dispatch, "legacy_column", bool, "Dispatch")
    held = unique_names(member(dispatch, "held", list, "Dispatch"), "Dispatch")
    standing = database(stack, "Cipher", CIPHER_QUERY)
    need("Cipher", isinstance(standing, list), "could not read held person_standing rows")
    cipher = unique_names(standing, "Cipher")
    print(f"{stack} Dispatch={len(held)} sign-in={len(sign_in)} Cipher={len(cipher)}")
    missing = sorted(held - sign_in)
    require("missing-legacy-hold", not missing, "sign-in has no hold for " + ", ".join(missing))
    require("legacy-dispatch-hold", not legacy_column and not held,
            "Dispatch has held_since or legacy holds" + (": " + ", ".join(sorted(held)) if held else ""))
    require("legacy-cipher-hold", not cipher, "Cipher has held rows: " + ", ".join(sorted(cipher)))
    require("unexpected-transfer", not sign_in, "sign-in has legacy holds without Dispatch rows: " + ", ".join(sorted(sign_in)))


def signin_stack(stack):
    data = evidence("HOLD_SIGNIN_STACK_READ", ["signin", "--stack", stack], 120)
    active = member(data, "active", bool, "people history")
    replicas = member(data, "replicas", list, "sign-in")
    names = unique_names([member(row, "name", str, "sign-in replica") for row in replicas], "sign-in replicas")
    need("sign-in replicas", bool(names), "could not read any replica")
    require("replica-count", len(names) == 2, f"read {len(names)} replicas, expected 2: {', '.join(sorted(names))}")
    keys = set()
    for replica in replicas:
        name = replica["name"]
        require("signin-replica-ready", member(replica, "ready", bool, name), f"{name} is stopped or unready")
        require("signin-replica-discovery", member(replica, "discovery", int, name) == 200, f"{name} discovery did not return 200")
        require("signin-replica-history", member(replica, "history", int, name) == 200, f"{name} people history did not return 200")
        keys.add(member(replica, "signing_key", str, name))
    require("replica-keys", len(keys) == 1, "sign-in replicas returned different signing keys")
    redirects = unique_names(member(data, "google_redirects", list, "Google OAuth client"), "Google OAuth client")
    redirect = member(data, "redirect", str, "sign-in")
    require("google-redirect", redirect in redirects, f"Google OAuth client is missing redirect {redirect}")

    readers = member(data, "readers", list, "SIGNIN_EVENT_READERS")
    names = unique_names([member(row, "name", str, "consumer") for row in readers], "SIGNIN_EVENT_READERS")
    require("listed-consumers", CONSUMERS <= names, "missing consumers: " + ", ".join(sorted(CONSUMERS - names)))
    instances_count = pod_count = 0
    for reader in readers:
        name = reader["name"]
        instances = member(reader, "instances", list, name)
        pods = member(reader, "serving", list, name)
        require("no-instances", bool(instances), f"{name}: no reader instance in the last day")
        require("no-serving-pods", bool(pods), f"{name}: no serving pod")
        unique_names([member(row, "name", str, name) for row in instances], name)
        unique_names([member(row, "name", str, name) for row in pods], name)
        for instance in instances:
            pod_name = instance["name"]
            events = unique_names(member(instance, "events", list, pod_name), pod_name)
            require("instance-events", EVENTS <= events, f"{pod_name} did not declare: {', '.join(sorted(EVENTS - events))}")
        for pod in pods:
            pod_name = pod["name"]
            require("consumer-build", member(pod, "enforcing_build", bool, pod_name), f"{pod_name} build does not read applied holds")
            require("consumer-stream", member(pod, "stream", bool, pod_name), f"{pod_name} has no stream settings")
            require("consumer-record", member(pod, "recorded", bool, pod_name), f"no activation read for {pod_name}")
            key = member(pod, "signing_key", str, pod_name)
            require("consumer-key", key in keys, f"{pod_name} names a different signing key")
        instances_count += len(instances)
        pod_count += len(pods)
    require("stack-active", active, f"{stack} people history is inactive")
    print(f"{stack} replicas={len(replicas)} consumers={len(readers)} instances={instances_count} recorded_pods={pod_count}")


def signin_rig():
    images = expected_rig_images()
    data = evidence("HOLD_SIGNIN_RIG", ["burst", "--accounts", "100"], 900)
    require("burst-rig-isolation", member(data, "isolated", bool, "rig"), "isolated rig required")
    verify_rig_images(data, images)
    consumers = unique_names(member(data, "consumers", list, "rig"), "rig consumers")
    require("burst-consumers", CONSUMERS <= consumers, "missing consumers: " + ", ".join(sorted(CONSUMERS - consumers)))
    holds = member(data, "holds", list, "rig burst")
    need("rig burst", bool(holds), "could not read any hold commit")
    require("burst-count", len(holds) == 100, f"read {len(holds)} commitments, expected 100")
    seen = set()
    max_apply = 0
    for row in holds:
        address = member(row, "address", str, "rig hold")
        require("burst-duplicate", address not in seen, f"repeated hold for {address}")
        seen.add(address)
        committed = member(row, "committed_ms", int, address)
        applied = member(row, "applied_ms", dict, address)
        for consumer in sorted(consumers):
            observed = applied.get(consumer)
            need("burst-apply-unread", type(observed) is int, f"could not read {consumer} applying {address}")
            if observed is None:
                continue
            elapsed = observed - committed
            require("burst-bound", 0 <= elapsed <= 2000, f"{consumer} applied {address} after {elapsed} ms")
            max_apply = max(max_apply, elapsed)
    waits = member(data, "max_pool_wait_ms", dict, "rig pool")
    names = ("sign-in", "dispatch", "cipher")
    for service in names:
        wait = member(waits, service, int, "rig pool")
        require("burst-pool", 0 <= wait <= 100, f"{service} pool wait was {wait} ms")
    print(f"rig holds={len(holds)} consumers={len(consumers)} max_apply_ms={max_apply} "
          + " ".join(f"{name}_pool_wait_ms={waits[name]}" for name in names))


def rollout(data):
    stages = member(data, "rollout", list, "Dispatch rollout")
    schedule = ("initial", "stream-1", "stream-2", "active", "issuer-1", "issuer-2")
    by_name = {member(stage, "stage", str, "Dispatch rollout"): stage for stage in stages}
    if list(by_name) == list(schedule[:3]):
        missing = member(data, "activation_missing_consumer", str, "people history activation")
        require("activation-absent", False, f"people history stayed inactive: {missing} never asked")
    need("Dispatch rollout", len(by_name) == len(stages) and tuple(by_name) == schedule,
         "could not read every phase of the two rolling updates in order")
    previous = {}
    last_time = -1
    for index, stage in enumerate(stages):
        name = stage["stage"]
        at = member(stage, "at_ms", int, name)
        require("rollout-clock", at > last_time, f"{name} clock did not advance")
        last_time = at
        active = member(stage, "active", bool, name)
        pods = member(stage, "serving", list, name)
        names = unique_names([member(row, "replica", str, name) for row in pods], name)
        need(name, len(names) == 2, "could not read two serving Dispatch replicas")
        serving = {pod["replica"]: (member(pod, "issuer", str, pod["replica"]),
                                    member(pod, "stream", bool, pod["replica"])) for pod in pods}
        unconfigured = sorted(replica for replica, (_, stream) in serving.items() if not stream)
        require("activation-early", not (active and unconfigured and index < 4),
                f"{name} activated with stream settings unset on {', '.join(unconfigured)}")
        require("activation-state", active == (index >= 3) or (index < 3 and bool(unconfigured)),
                f"{name} has an unexpected activation state")
        expected_streams = min(index, 2)
        if index < 4:
            require("google-issuer", all(issuer == "google" for issuer, _ in serving.values()),
                    f"{name} changed issuer before the hold")
            require("stream-roll", 2 - len(unconfigured) == expected_streams,
                    f"{name} has unexpected stream settings on {', '.join(sorted(serving))}")
        else:
            require("forward-stream", not unconfigured, "forward update lacks stream settings on " + ", ".join(unconfigured))
            signin = [replica for replica, (issuer, _) in serving.items() if issuer == "signin"]
            require("forward-issuer", len(signin) == index - 3 and all(issuer in ("google", "signin") for issuer, _ in serving.values()),
                    f"{name} has unexpected issuers: {serving}")
        if previous:
            shared = previous.keys() & serving.keys()
            stays = len(shared) == 2 if name == "active" else len(shared) == 1
            require("roll-one-at-time", stays and all(previous[pod] == serving[pod] for pod in shared),
                    f"{name} did not preserve each surviving replica's settings: {serving}")
        previous = serving
    return by_name["active"], stages[-2:]


def first_probe(probes, action_at, name):
    need(name, bool(probes), "could not read the first probe")
    at, status, code = probes[0]
    require("initial-admission", status == 200 and not code and at < action_at,
            f"{name} first probe returned {status} {code} at {at} ms, expected 200 before renewal")


def bound_live(switch):
    args = ["bound", "--probe-ms", "200"]
    if switch:
        args.append("--switch")
    images = expected_rig_images()
    data = evidence("HOLD_SIGNIN_RIG", args, 5400)
    require("bound-rig-isolation", member(data, "isolated", bool, "rig"), "isolated rig required")
    verify_rig_images(data, images)
    active, forward = rollout(data) if switch else ({}, [])
    renewal = member(data, "renewal", dict, "issuer renewal")
    scheduled = member(renewal, "scheduled", bool, "issuer renewal")
    grant_error = member(renewal, "error", str, "issuer renewal")
    require("scheduled-renewal", scheduled and grant_error == "invalid_grant", "expected invalid_grant at scheduled renewal")
    requested = member(renewal, "at_ms", int, "issuer renewal")
    hold = member(data, "hold", dict, "people history commit")
    committed = member(hold, "committed_ms", int, "people history commit")
    require("matching-hold", member(renewal, "address", str, "issuer renewal") == member(hold, "address", str, "people history commit")
            and committed >= requested, "could not tie the held address and commit to the scheduled renewal")

    grouped = defaultdict(list)
    answers = []
    for probe in member(data, "probes", list, "rig probes"):
        name = member(probe, "replica", str, "rig probe")
        path = member(probe, "path", str, name)
        status = member(probe, "status", int, name)
        at = member(probe, "at_ms", int, name)
        code = probe.get("code")
        need(name, path in REFUSALS and isinstance(code, str) and 100 <= status <= 599,
             f"could not read a response for {path} at {at} ms")
        print(f"{at} ms {path} {name} {status} {code}".rstrip(), flush=True)
        grouped[path, name].append((at, status, code))
        answers.append((at, path, name, status, code))
    expected = {"dispatch", "cipher"} if switch else set(REFUSALS)
    need("rig probes", expected <= {path for path, _ in grouped},
         "missing probes: " + ", ".join(sorted(expected - {path for path, _ in grouped})))

    end = forward[0]["at_ms"] if switch else None
    active_pods = {pod["replica"] for pod in active.get("serving", [])}
    settled_at = committed
    if switch:
        require("active-before-renewal", active["at_ms"] < requested and committed < end,
                "renewal and commit must follow activation and precede the issuer update")
        need("Dispatch", all(("dispatch", name) in grouped for name in active_pods), "missing probe from a first-phase replica")
    for (path, name), probes in sorted(grouped.items()):
        if switch and (path == "listener" or (path == "dispatch" and name not in active_pods)):
            continue
        probes.sort()
        first_probe(probes, requested, name)
        held = []
        for at, status, code in probes[1:]:
            if end is not None and at >= end:
                break
            if at >= committed and (status, code) == REFUSALS[path]:
                held.append(at)
            else:
                require("refusal-code", (status, code) == (200, "") and not held,
                        f"{name} returned {status} {code} at {at} ms")
        within = bool(held) and held[0] - committed <= 10000
        if not switch:
            require("bound-deadline", within, f"{name} did not refuse within 10 seconds of the commit")
        elif path == "dispatch":
            require("pre-roll-refusal", within, f"{name} did not refuse under Google's issuer within 10 seconds")
        elif path == "cipher":
            require("cipher-hold-refusal", within, f"{name} did not refuse the machine login within 10 seconds")
        if switch:
            settled_at = max(settled_at, held[0] if within else end)

    if switch:
        for at, path, name, status, code in sorted(answers):
            if at >= settled_at and path in expected:
                require("no-lapsed-refusal", (status, code) == REFUSALS[path],
                        f"{path} {name} returned {status} {code} at {at} ms")
        for index, stage in enumerate(forward):
            at = stage["at_ms"]
            stop = forward[index + 1]["at_ms"] if index + 1 < len(forward) else None
            targets = [("dispatch", pod["replica"]) for pod in stage["serving"]]
            targets.extend((path, name) for path, name in grouped if path == "cipher")
            for path, name in targets:
                responses = grouped.get((path, name), ())
                need(name, any(t >= at and (stop is None or t < stop) for t, _, _ in responses),
                     f"could not read {path} during {stage['stage']}")
    else:
        connections = member(data, "connections", list, "rig open connections")
        by_path = {member(row, "path", str, "rig open connection"): row for row in connections}
        need("rig connections", len(connections) == 2 and by_path.keys() == {"nats", "relay"},
             "could not read the open NATS connection and relay socket")
        for path, row in sorted(by_path.items()):
            opened = member(row, "opened_ms", int, path)
            closed = member(row, "closed_ms", int, path)
            condition = opened < requested <= committed <= closed <= committed + 10000
            if path == "nats":
                require("nats-close", condition, f"nats open and close at {opened} and {closed} ms, commit at {committed} ms")
            else:
                require("relay-close", condition, f"relay open and close at {opened} and {closed} ms, commit at {committed} ms")
            print(f"{path} connection opened_ms={opened} closed_ms={closed} committed_ms={committed}")


def main(check, args):
    parser = argparse.ArgumentParser(prog=f"hold-{check}.sh")
    parser.epilog = (
        "A read command writes one JSON value on stdout with the observations from this invocation. "
        "Use milliseconds on a shared clock for rig observations. "
        "HOLD_SIGNIN_RIG_IMAGES names a JSON file of expected production release digests "
        "(sign-in, dispatch, cipher, listener), compared to the rig response's images object. "
        "The zero-holds check also reads PostgreSQL with "
        "HOLD_<STAGING|PRODUCTION>_<DISPATCH|CIPHER>_PGSERVICE."
    )
    mode = parser.add_mutually_exclusive_group(required=True)
    if check != "bound-live":
        mode.add_argument("--stack", choices=("staging", "production"), help="Read with HOLD_SIGNIN_STACK_READ.")
    if check != "zero-dispatch-holds":
        mode.add_argument("--rig", action="store_true", help="Run the isolated rig with HOLD_SIGNIN_RIG.")
    if check == "bound-live":
        parser.add_argument("--switch", action="store_true", help="Check both forward rolling updates.")
    options = parser.parse_args(args)
    try:
        if check == "bound-live":
            bound_live(options.switch)
        elif check == "zero-dispatch-holds":
            zero_holds(options.stack)
        elif options.rig:
            signin_rig()
        else:
            signin_stack(options.stack)
    except Verdict as error:
        print(f"{'FAIL' if error.exit_code == 1 else 'UNKNOWN'} {error}")
        return error.exit_code
    print(f"PASS c-{check}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1], sys.argv[2:]))
