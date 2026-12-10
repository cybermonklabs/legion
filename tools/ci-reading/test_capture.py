"""Rows of the capture path of ci-reading.py: each method of CapturePathTests is one named row.

Run one row at a time from the repository root:
  PYTHONPATH=tools/ci-reading python3 -m unittest test_capture.CapturePathTests.test_<row>_<suffix> -v
"""

import base64
import copy
import hashlib
import importlib.util
import io
import itertools
import json
import os
import random
import shutil
import signal
import socket
import stat
import subprocess
import sys
import tempfile
import time
import unittest
import zipfile
import zlib
from pathlib import Path

HERE = Path(__file__).resolve().parent
SCRIPT = HERE / "ci-reading.py"
GOLDEN_DIR = HERE / "testdata" / "capture"
GOLDEN_PREFIX = "publisher-handoff-v94-golden"

# The SHA-256 of each shared golden file's exact bytes, as the capture-publisher interface's table
# of shared golden files states it.
GOLDEN_SHA256 = {
    "frames.jsonl": "0ef3130b836e71d653d08a5540a0d68028782d229a0d25bc147d92f3795dc375",
    "json": "95ad0e7335667b0c839c69f8fcd6c9af27d9f6d76f475ee8b91079f627ea33c9",
    "lifecycle.jsonl": "8df5d967bee2bcebaa7830646c00a98a496458531425cb758eac53c76bc68888",
    "preimage.json": "6da724b0a8c2bd2d369bd6de56fd3be75a0b2fb57db3210e8d47e832554eb355",
    "records.jsonl": "108bbf937a79df1beed99b43ca69ec1209f9eeb453e7eeb489529857458f1675",
    "vector.json": "f2d8e8f7c144840e0c08ebe5f9d0dbfb856b1d9fe369cb212045dca75a3dd327",
}

RECORD_TAG = b"ci-capture-publication "
LIFECYCLE_TAG = b"ci-capture-lifecycle "
DEFAULT_BRANCH = "main"
PROOF_BRANCH = "legion/ci-reading-proof"
OTHER_BRANCH = "feature/other-branch"
SECOND_NS = 1_000_000_000
PUBLICATION_WIRE_BYTES = 92_274_688
H0 = "sha256:" + "0" * 64
TWIRP_RESERVATION = {
    "core_units": 0,
    "host_class": "results",
    "max_request_bytes": 65536,
    "max_response_bytes": 65536,
    "method": "POST",
    "op": "twirp_error",
    "publication_sequence": 6,
    "secondary_points": 0,
}
ABSENT_ANSWER = (
    b'{"consumer_control":null,"control":null,"present":false,"purpose":null,'
    b'"schema_version":1,"step_minutes":81}\n'
)

# Every *_ns member of the closed shapes, by the validator member table that names it.
NS_INVENTORY = {
    ("CAP_CLOCK_MEMBERS", "t0_ns"),
    ("CAP_CLOCK_MEMBERS", "setup_end_ns"),
    ("CAP_CLOCK_MEMBERS", "deadline_ns"),
    ("CAP_CLOCK_MEMBERS", "term_ns"),
    ("CAP_CLOCK_MEMBERS", "kill_ns"),
    ("CAP_PUBLICATION_MEMBERS", "deadline_ns"),
    ("CAP_RECORD_COMMON_MEMBERS", "t0_ns"),
    ("CAP_RECORD_KIND_MEMBERS.start", "start_ns"),
    ("CAP_RECORD_KIND_MEMBERS.end", "end_ns"),
    ("CAP_RECORD_KIND_MEMBERS.uncertain", "end_ns"),
    ("CAP_RECORD_KIND_MEMBERS.not_sent", "at_ns"),
    ("CAP_RECORD_KIND_MEMBERS.close", "finish_ns"),
    ("CAP_LIFECYCLE_MEMBERS", "t0_ns"),
    ("CAP_LIFECYCLE_MEMBERS", "at_ns"),
}


def load_reader():
    spec = importlib.util.spec_from_file_location("ci_reading", SCRIPT)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def golden_bytes(suffix):
    return (GOLDEN_DIR / f"{GOLDEN_PREFIX}.{suffix}").read_bytes()


def golden_lines(suffix):
    data = golden_bytes(suffix)
    if not data.endswith(b"\n"):
        raise AssertionError(f"{suffix} does not end with a newline")
    return [line + b"\n" for line in data[:-1].split(b"\n")]


def golden_json(suffix):
    return json.loads(golden_bytes(suffix))


def canonical(value):
    """RFC 8785 bytes of a test value whose keys are ASCII and whose numbers are integers."""
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=False).encode("utf-8")


def rehash(handoff):
    preimage = {key: value for key, value in handoff.items() if key != "handoff_id"}
    handoff["handoff_id"] = "sha256:" + hashlib.sha256(canonical(preimage)).hexdigest()
    return handoff


def handoff_for(purpose):
    handoff = golden_json("json")
    handoff["purpose"] = purpose
    if purpose in ("transport_proof", "fixture"):
        handoff["request_digest"] = None
        handoff["sequence"] = None
        handoff["artifact_name"] = {
            "transport_proof": "ci-capture-publication-proof-456",
            "fixture": "ci-capture-fixture-456",
        }[purpose]
    if purpose == "fixture":
        handoff["reservations"].append(dict(TWIRP_RESERVATION))
    return rehash(handoff)


def publication_member():
    handoff = golden_json("json")
    return {
        "label": "reserved_upper_bound",
        "reservations": handoff["reservations"],
        "wire_bytes": PUBLICATION_WIRE_BYTES,
        "deadline_ns": handoff["clock"]["deadline_ns"],
        "requested_at": handoff["requested_at"],
        "requested_expires_at": handoff["requested_expires_at"],
        "actual": None,
    }


def set_path(value, path, new):
    for key in path[:-1]:
        value = value[key]
    value[path[-1]] = new


GIT_FIXTURES = GOLDEN_DIR / "git-upload-pack"
CAPTURE_PROFILE = "sha256:" + "a" * 64
CAPTURE_COMPETITOR = {
    "repository": "cybermonklabs/oh-my-pi",
    "repository_id": "1335655950",
    "role": "competing_occupancy",
}
GIT_WANTS = {
    "commit": "843acbaa181a3a27152f30c7c6799c7d97766d39",
    "tree": "e2952c8b5d330925203c5a8069121c23a932eeca",
    "blob": "d645695673349e3947e8e5ae42332d0ac3164cd7",
    "absent": "0123456789abcdef0123456789abcdef01234567",
}


def capture_request(kind):
    """Synthetic requests exercise the closed input shapes, not acquired source evidence."""
    jobs = [
        {"workflow_path": ".github/workflows/ci.yaml", "event": event, "job_check_name": "test"}
        for event in ("merge_group", "pull_request")
    ]
    wants = [{"oid": oid, "kind": kind} for kind, oid in sorted(GIT_WANTS.items(), key=lambda item: item[1]) if kind != "absent"]
    selections = {
        "supplementary": {
            "start": "2026-12-01T00:00:00Z", "end": "2026-12-03T00:00:00Z", "jobs": jobs,
            "a_bundle_digest": H0, "needs_digest": CAPTURE_PROFILE,
        },
        "window_b": {"effective_at": "2026-12-01T00:00:00Z", "merges": 100, "exclude_pr": 123},
        "fallback_14d": {
            "window_b_digest": H0, "window_b_end": "2026-12-03T00:00:00Z", "missing_pairs_digest": CAPTURE_PROFILE,
            "pairs": [{key: job[key] for key in ("workflow_path", "event")} for job in jobs],
        },
        "arrival": {
            "start": "2026-12-01T00:00:00Z", "end": "2026-12-03T00:00:00Z",
            "carry_in_from": "2026-11-30T00:00:00Z", "run_out_to": "2026-12-04T00:00:00Z",
            "competitor": dict(CAPTURE_COMPETITOR),
        },
        "objects": {
            "round": 1, "wants": wants, "wants_digest": "sha256:" + hashlib.sha256(canonical(wants)).hexdigest(), "prior": [],
        },
    }
    return {
        "schema_version": 1, "kind": kind, "repository": "cybermonklabs/legion", "repository_id": "1146927990",
        "default_branch": "main", "workload_revision": "1" * 40, "query_profile_digest": CAPTURE_PROFILE,
        "selection": selections[kind],
    }


def feasibility_member(verdict="pass"):
    """Synthetic known counts and times; pending variants explicitly mark unknown values."""
    def counters():
        return {
            "sends": {host: 0 for host in ("api", "results", "storage", "archive", "git")},
            **{key: 0 for key in ("core_units", "graphql_points", "secondary_points", "unknown_charges", "wire_bytes", "decoded_bytes")},
        }

    return {
        "verdict": verdict, "reasons": [{"code": "volume_unknown", "source": None}] if verdict == "refused" else [],
        "counts": {key: 1 for key in ("endpoints", "ranges", "pages", "runs", "attempts", "jobs", "archives")},
        "raw_byte_bounds": {"wire": 100, "decoded": 100},
        "costs": {key: counters() for key in ("probe", "control", "publication")},
        "retention": [{"source": "runs", "retained_until": "2027-03-01T00:00:00Z", "evidence_seq": None}],
        "earliest_expiry": "2027-03-01T00:00:00Z",
        "yield": {"source_units_per_execution": 1, "guard_seconds": 3601},
        "scheduled_opportunities": 1, "headroom": {"core_units": 900, "graphql_points": 900},
        "totals": counters(), "schedule": {"executions": 1, "completes_by": "2026-12-04T00:00:00Z", "before_earliest_expiry": True},
    }


def object_paths(value, path=()):
    """Every object in a shape, including entries inside arrays."""
    if isinstance(value, dict):
        yield path, value
        for key, item in value.items():
            yield from object_paths(item, path + (key,))
    elif isinstance(value, list):
        for index, item in enumerate(value):
            yield from object_paths(item, path + (index,))


def at_path(value, path):
    for key in path:
        value = value[key]
    return value


def packet(payload):
    return f"{len(payload) + 4:04x}".encode() + payload


def plain_pack_entries(pack):
    """Split the captured tree/blob packs, which contain no delta entries."""
    offset = 12
    entries = []
    for _ in range(int.from_bytes(pack[8:12], "big")):
        start = offset
        byte = pack[offset]
        kind = (byte >> 4) & 7
        size = byte & 15
        shift = 4
        offset += 1
        while byte & 128:
            byte = pack[offset]
            size |= (byte & 127) << shift
            shift += 7
            offset += 1
        if kind not in (2, 3):
            raise AssertionError("the tree/blob fixture unexpectedly contains another object type")
        decoder = zlib.decompressobj()
        raw = decoder.decompress(pack[offset:])
        offset = len(pack) - len(decoder.unused_data)
        if not decoder.eof or len(raw) != size:
            raise AssertionError("the captured object did not inflate exactly")
        entries.append((pack[start:offset], raw))
    if offset != len(pack) - 20:
        raise AssertionError("the captured pack has unexpected trailing data")
    return entries


def derived_pack(entries):
    body = b"PACK" + (2).to_bytes(4, "big") + len(entries).to_bytes(4, "big") + b"".join(entries)
    return body + hashlib.sha1(body).digest()


def derived_tree(raw):
    size = len(raw)
    byte = 0x20 | (size & 15)
    size >>= 4
    header = bytearray()
    while size:
        header.append(byte | 128)
        byte = size & 127
        size >>= 7
    header.append(byte)
    return bytes(header) + zlib.compress(raw)


class Raw:
    """A JSON token that no Python value serializes to, put into the text in place of a member."""

    def __init__(self, token):
        self.token = token


# The Node side of the capture path: the action's three modules, run under the real node.
NODE = shutil.which("node")
ACTION_DIR = HERE.parent.parent / ".github" / "actions" / "ci-capture-publish"
PUBLISH_MJS = ACTION_DIR / "publish.mjs"
SEND_MJS = ACTION_DIR / "send.mjs"
WATCHDOG_MJS = ACTION_DIR / "watchdog.mjs"
PROTOCOL_SHA256 = "sha256:eea594941d8ee535974e0fbc03bbdf567f3abc78194f224b93f2df9a887ee2e9"
# Planted sentinels: values that no code path may copy into a child, a line, a frame or a file.
JOB_TOKEN = "ghs_JOBTOKENSENTINEL0123456789abcdef"
RUNTIME_SIGNATURE = "RUNTIMESIGNATURESENTINEL"
RESULTS_HOST = "results-host-sentinel.example.invalid"
RESULTS_URL = f"https://{RESULTS_HOST}/"
UNRELATED_SENTINEL = "UNRELATEDACTIONSSENTINEL"
SIGNED_SENTINEL = "SIGNEDURLSENTINEL"
SENTINELS = (JOB_TOKEN, RUNTIME_SIGNATURE, RESULTS_HOST, UNRELATED_SENTINEL, SIGNED_SENTINEL)
RUN_BACKEND_ID = "11111111-2222-3333-4444-555555555555"
JOB_BACKEND_ID = "66666666-7777-8888-9999-000000000000"
# The design's bound on the expanded content of a chunk ZIP.
ZIP_EXPANDED_MAX = 72 * 1024 * 1024
# The offsets of a field in a ZIP's local header and in its central directory entry, and its width.
ZIP_FIELDS = {"flags": (6, 8, 2), "crc": (14, 16, 4)}
TWIRP_PREFIX = "/twirp/github.actions.results.api.v1.ArtifactService/"
# The route_template of each send's start record, by publication_sequence.
ROUTE_TEMPLATES = {
    1: TWIRP_PREFIX + "CreateArtifact", 2: "<signed upload URL path>", 3: TWIRP_PREFIX + "FinalizeArtifact",
    4: TWIRP_PREFIX + "ListArtifacts", 5: "/repos/{owner}/{repo}/actions/artifacts/{artifact_id}", 6: TWIRP_PREFIX + "ListArtifacts",
}
# GitHub's documented workflow event names, the closed events of a capture request's job tuples.
WORKFLOW_EVENTS = (
    "branch_protection_rule", "check_run", "check_suite", "create", "delete", "deployment", "deployment_status", "discussion",
    "discussion_comment", "fork", "gollum", "image_version", "issue_comment", "issues", "label", "merge_group", "milestone",
    "page_build", "public", "pull_request", "pull_request_review", "pull_request_review_comment", "pull_request_target", "push",
    "registry_package", "release", "repository_dispatch", "schedule", "status", "watch", "workflow_call", "workflow_dispatch",
    "workflow_run",
)
# A Dispatch reference and a value that reads as a private name: no closed field holds either.
DISPATCH_REFERENCE = "dispatch://LEGION-1"
PRIVATE_LOOKING = "runner-7.internal.example"
PYTHON_ENV = {
    "PATH", "HOME", "LANG", "TZ", "RUNNER_TEMP", "GITHUB_WORKSPACE", "GITHUB_REPOSITORY", "GITHUB_REPOSITORY_ID",
    "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "GITHUB_JOB", "GITHUB_REF", "GITHUB_EVENT_NAME", "GITHUB_SHA",
    "GITHUB_WORKFLOW_REF", "GITHUB_API_URL", "GITHUB_RETENTION_DAYS", "CI_CAPTURE_LIFECYCLE",
}
# The recorder's non-secret names, which the Python process receives beside PYTHON_ENV.
RECORDER_ENV = {"GITHUB_ACTION", "GITHUB_WORKFLOW_SHA"}

# The contract is keyed by artifact-name template, never by a caller-selected purpose.
CHUNK_ARTIFACT_TEMPLATE = "ci-capture-chunk-<hex64>-<sha1-hex40>"
MEMBER_TEMPLATES = {
    CHUNK_ARTIFACT_TEMPLATE: [
        "state/control.json", "state/frontier-<n>.jsonl", "state/completed-<n>.jsonl", "state/journal-<n>.jsonl",
        "manifest.json",
    ],
    "ci-capture-publication-proof-<run_id>": ["capture-proof/label.json", "capture-proof/payload-<n>.bin"],
    "ci-capture-fixture-<run_id>": ["capture-proof/label.json", "capture-proof/payload-<n>.bin"],
}


def chunk_members(phase="discovery"):
    return [
        ("state/control.json", canonical({"phase": phase})),
        ("state/frontier-0.jsonl", b"{}\n"), ("state/frontier-1.jsonl", b"{}\n"),
        ("state/completed-0.jsonl", b"{}\n"), ("state/journal-0.jsonl", b"{}\n"),
        *([("manifest.json", b"{}")] if phase == "complete" else []),
    ]


def invalid_chunk_members():
    base = chunk_members()
    for name in (
        "/state/control.json", "../state/control.json", "state/frontier-00.jsonl", "state/frontier-10000.jsonl",
        "raw/0/log.txt", "raw/0/x", "unknown.json", "state/", "manifest.json", "capture-proof/label.json",
        "state/control.json\n", "api-replay/traces.json", "api-replay/bindings.json", "api-replay/reference.jsonl",
        "api-replay/other.json",
    ):
        yield name, base + [(name, b"{}")]
    yield "a shard gap", [item for item in base if item[0] != "state/frontier-0.jsonl"]
    yield "shards out of order", [base[0], base[2], base[1], *base[3:]]
    yield "duplicate member", base + [base[0]]
    yield "missing control", base[1:]
    yield "final without manifest", chunk_members("complete")[:-1]
    for body in (b"{}", b'{"phase":"unknown"}', b'{"phase":"complete","phase":"discovery"}', b"[]", b"\xff"):
        yield "invalid control", [("state/control.json", body), *base[1:]]
    yield "control beyond Node's nesting bound", [("state/control.json", b'{"phase":"discovery","nested":' + b"[" * 64 + b"0" + b"]" * 64 + b"}"), *base[1:]]
    yield "control integer beyond Node's strict reader", [("state/control.json", b'{"phase":"discovery","n":9007199254740992}'), *base[1:]]


def proof_members():
    return [("capture-proof/label.json", b'{"label":"synthetic"}'), ("capture-proof/payload-0.bin", b"x")]


def invalid_proof_members():
    base = proof_members()
    for name in (
        "/capture-proof/label.json", "../capture-proof/label.json", "capture-proof/payload-01.bin",
        "capture-proof/payload-10000.bin", "capture-proof/", "raw/0/log.txt", "raw/0/x", "other", "unknown",
        "capture-proof/label.json\n", "state/control.json", "api-replay/traces.json", "api-replay/bindings.json",
        "api-replay/reference.jsonl", "api-replay/other.json",
    ):
        yield name, base + [(name, b"{}")]
    yield "a payload gap at zero", [base[0], ("capture-proof/payload-1.bin", b"x")]
    yield "a payload gap after zero", base + [("capture-proof/payload-2.bin", b"x")]
    yield "empty proof", []
    yield "payload only", base[1:]
    yield "label only", base[:1]
    yield "label not first", list(reversed(base))
    yield "two labels", base + [base[0]]


def member_validation_cases():
    yield CHUNK_ARTIFACT_TEMPLATE, "permitted chunk names", chunk_members(), True
    yield CHUNK_ARTIFACT_TEMPLATE, "permitted final chunk names", chunk_members("complete"), True
    for label, members in invalid_chunk_members():
        yield CHUNK_ARTIFACT_TEMPLATE, label, members, False
    for artifact in ("ci-capture-publication-proof-<run_id>", "ci-capture-fixture-<run_id>"):
        yield artifact, "label and payload zero", proof_members(), True
        # The name checker alone has no member-count ceiling: readZip/the packers own that bound.
        yield artifact, "payload index 9999 with every predecessor", [
            proof_members()[0], *[(f"capture-proof/payload-{n}.bin", b"") for n in range(10_000)],
        ], True
        for label, members in invalid_proof_members():
            yield artifact, label, members, False


def artifact_name_cases():
    valid = [golden_json("json"), *[handoff_for(purpose) for purpose in ("capture", "capture_proof", "transport_proof", "fixture")]]
    bad = [
        "ci-capture-chunk-" + "A" * 64 + "-" + "b" * 40,
        "ci-capture-chunk-" + "a" * 64 + "-" + "B" * 40,
        "ci-capture-chunk-" + "a" * 63 + "-" + "b" * 40,
        "ci-capture-chunk-" + "a" * 64 + "-" + "b" * 39,
        "ci-capture-publication-proof-01", "ci-capture-publication-proof-0",
        "ci-capture-fixture-01", "ci-capture-fixture-0", "ci-capture-other-1",
        *[handoff["artifact_name"] + suffix for handoff in valid for suffix in ("x", "\n")],
    ]
    return valid, bad


def zip_of(members, comment=b""):
    """The ZIP that Python's zipfile writes of members, each (name, data, compression), and comment."""
    buffer = io.BytesIO()
    with zipfile.ZipFile(buffer, "w") as archive:
        for name, data, compression in members:
            archive.writestr(zipfile.ZipInfo(name, (2026, 12, 9, 9, 0, 0)), data, compress_type=compression)
        archive.comment = comment
    return buffer.getvalue()


# The transport harness's small labelled ZIP, independent of the packers under test.
PROOF_ZIP = zip_of([(name, body, zipfile.ZIP_STORED) for name, body in proof_members()])


def zip_with(data, field, change):
    """A one-member ZIP with no comment whose field, in its local header and central entry, is change(field)."""
    local, central, width = ZIP_FIELDS[field]
    directory = int.from_bytes(data[-6:-2], "little")
    changed = bytearray(data)
    for at in (local, directory + central):
        changed[at : at + width] = change(int.from_bytes(changed[at : at + width], "little")).to_bytes(width, "little")
    return bytes(changed)


def runtime_token(scp=f"Actions.GenericRead:x Actions.Results:{RUN_BACKEND_ID}:{JOB_BACKEND_ID}", payload=None):
    """A JWS-shaped runtime token whose payload holds scp; its signature part is a sentinel."""

    def part(value):
        return base64.urlsafe_b64encode(canonical(value)).rstrip(b"=").decode()

    return part({"alg": "RS256", "typ": "JWT"}) + "." + part({"exp": 1765270800, "scp": scp} if payload is None else payload) + "." + RUNTIME_SIGNATURE


def proc_stat(pid):
    """State, parent, group, session and start time of one process, from its /proc/<pid>/stat."""
    try:
        data = Path(f"/proc/{pid}/stat").read_text()
    except OSError:
        return None
    fields = data[data.rindex(")") + 2 :].split()
    return {"state": fields[0], "ppid": int(fields[1]), "pgrp": int(fields[2]), "session": int(fields[3]), "starttime": fields[19]}


def proc_alive(pid, starttime=None):
    stat_ = proc_stat(pid)
    return stat_ is not None and stat_["state"] not in ("Z", "X") and (starttime is None or stat_["starttime"] == starttime)


# A stand-in for the Python capture process. Node starts it in place of ci-reading.py; it reads
# Node's argv, token pipe and frame pipes as the capture process does, logs what it saw, and
# then follows its scenario. A --proof-control start is logged and handed to the real reader.
STUB = r'''
import datetime, hashlib, importlib.util, json, os, signal, subprocess, sys, time

SCENARIO = json.loads(__SCENARIO__)
DESCENDANT = """
import os, signal, sys, time
if sys.argv[2] == "1":
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
open(sys.argv[1], "w").close()
end = time.monotonic() + 60
while time.monotonic() < end:
    time.sleep(0.05)
"""


def log(**entry):
    entry["at_ns"] = time.monotonic_ns()
    with open(SCENARIO["log"], "a") as handle:
        handle.write(json.dumps(entry) + "\n")


def wait_for(path):
    end = time.monotonic() + 60
    while not os.path.exists(path):
        if time.monotonic() > end:
            os._exit(9)
        time.sleep(0.02)


def linger():
    end = time.monotonic() + 60
    while time.monotonic() < end:
        time.sleep(0.05)
    os._exit(8)


argv = sys.argv[1:]
if argv[:1] == ["--proof-control"]:
    log(kind="proof_control", pid=os.getpid(), argv=argv, env=sorted(os.environ))
    if SCENARIO.get("proceed"):
        wait_for(SCENARIO["proceed"] + ".pc")
    os.execv(sys.executable, [sys.executable, "-B", SCENARIO["reader"], *argv])

spec = importlib.util.spec_from_file_location("ci_reading", SCENARIO["reader"])
cr = importlib.util.module_from_spec(spec)
spec.loader.exec_module(cr)
values, bare, index = {}, [], 0
while index < len(argv):
    if argv[index] in ("--capture-chunk", "--capture-publication-proof"):
        bare.append(argv[index])
        index += 1
    else:
        values[argv[index]] = argv[index + 1]
        index += 2
with os.fdopen(int(values["--token-fd"]), "rb") as handle:
    token = handle.read()
frames_in = os.fdopen(int(values["--frames-in"]), "rb")
frames_out = os.fdopen(int(values["--frames-out"]), "wb")
if SCENARIO.get("ignore_term"):
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
if SCENARIO.get("term_exit") is not None:
    # A Python process that ends with an integer status when a TERM reaches it.
    signal.signal(signal.SIGTERM, lambda *_: os._exit(SCENARIO["term_exit"]))
child = None
if SCENARIO.get("descendant"):
    ready = SCENARIO["log"] + ".child"
    flag = "1" if SCENARIO.get("descendant_ignores_term") else "0"
    # True: a child that left the group with setsid and keeps the marker. "group": a child that
    # stays in the group with an environment that holds no marker.
    in_group = SCENARIO["descendant"] == "group"
    env = {name: value for name, value in os.environ.items() if name != "CI_CAPTURE_LIFECYCLE"} if in_group else None
    child = subprocess.Popen([sys.executable, "-c", DESCENDANT, ready, flag], start_new_session=not in_group, env=env)
    wait_for(ready)
request = values.get("--capture-request")
log(
    kind="start", pid=os.getpid(), pgid=os.getpgid(0), sid=os.getsid(0), argv=argv, bare=bare, env=sorted(os.environ),
    marker=os.environ.get("CI_CAPTURE_LIFECYCLE"), token_ok=hashlib.sha256(token).hexdigest() == SCENARIO["token_sha256"],
    child=None if child is None else child.pid,
    request=None if request is None else open(request, "rb").read().decode(),
    request_mode=None if request is None else os.stat(request).st_mode & 0o777,
    request_dir_mode=None if request is None else os.stat(os.path.dirname(request)).st_mode & 0o777,
)
if SCENARIO.get("proceed"):
    wait_for(SCENARIO["proceed"])
time.sleep(SCENARIO.get("pause_s", 0))


def frame(obj):
    frames_out.write(cr.cap_encode_frame(obj))
    frames_out.flush()


def raw(text):
    frames_out.write(text.encode("latin-1"))
    frames_out.flush()


behaviour = SCENARIO["behaviour"]
if behaviour == "exit":
    sys.exit(SCENARIO.get("status", 0))
if behaviour == "sleep":
    linger()
if behaviour == "raw":
    raw(SCENARIO["raw"])
    if SCENARIO.get("then") == "exit":
        sys.exit(SCENARIO.get("status", 0))
    linger()
if behaviour == "no_handoff":
    time.sleep(SCENARIO.get("delay_s", 0))
    frame({"schema_version": 1, "type": "no_handoff", "stop_reason": "recovery_incomplete"})
    if SCENARIO.get("raw"):
        raw(SCENARIO["raw"])
        linger()
    if SCENARIO.get("close_frames"):
        frames_out.close()
    # A Python process that stays after its no_handoff, with its frame pipe open or closed.
    time.sleep(SCENARIO.get("after_s", 0))
    sys.exit(SCENARIO.get("status", 0))

t0 = int(values["--t0-ns"])
purpose = values["--purpose"]


def digest(name):
    with open(os.path.join(SCENARIO["action_dir"], name), "rb") as handle:
        return cr.cap_h(handle.read())


profile = cr.cap_profile_sha256(SCENARIO["protocol"], digest("publish.mjs"), digest("send.mjs"), digest("watchdog.mjs"))
zip_bytes = bytes.fromhex(SCENARIO["zip_hex"])
directory = os.path.join(os.environ["RUNNER_TEMP"], "ci-capture")
os.makedirs(directory, mode=0o700, exist_ok=True)
with open(os.path.join(directory, "chunk.zip"), "wb") as handle:
    handle.write(zip_bytes)
at = datetime.datetime.now(datetime.timezone.utc).replace(microsecond=0)
chunk = purpose in ("capture", "capture_proof")
sends = [
    (1, "create", "results", "POST", 65536, 65536, 0), (2, "upload", "storage", "PUT", 83886080, 65536, 0),
    (3, "finalize", "results", "POST", 65536, 65536, 0), (4, "confirm", "results", "POST", 65536, 1048576, 0),
    (5, "retention", "api", "GET", 65536, 262144, 1),
]
if purpose == "fixture":
    sends.append((6, "twirp_error", "results", "POST", 65536, 65536, 0))
deadline = min(time.monotonic_ns() + int(SCENARIO.get("deadline_s", 30) * 10**9), t0 + 4756 * 10**9)
fields = {
    "schema_version": 1, "profile_sha256": profile, "purpose": purpose,
    "request_digest": "sha256:" + "4" * 64 if chunk else None,
    "reader_branch": os.environ["GITHUB_REF"].removeprefix("refs/heads/"), "reader_revision": os.environ["GITHUB_SHA"],
    "repository": os.environ["GITHUB_REPOSITORY"], "repository_id": os.environ["GITHUB_REPOSITORY_ID"],
    "run_id": os.environ["GITHUB_RUN_ID"], "run_attempt": 1, "sequence": 0 if chunk else None, "artifact_name": "",
    "zip_path": "ci-capture/chunk.zip", "zip_length": len(zip_bytes), "zip_sha256": cr.cap_h(zip_bytes),
    "clock": {
        "t0_ns": str(t0), "setup_end_ns": str(t0 + 1), "deadline_ns": str(deadline),
        "term_ns": str(t0 + 4785 * 10**9), "kill_ns": str(t0 + 4800 * 10**9),
    },
    "requested_at": at.strftime("%Y-%m-%dT%H:%M:%SZ"),
    "requested_expires_at": (at + datetime.timedelta(days=90)).strftime("%Y-%m-%dT%H:%M:%SZ"),
    "reservations": [
        {
            "publication_sequence": sequence, "op": op, "host_class": host, "method": method, "max_request_bytes": request,
            "max_response_bytes": response, "core_units": units, "secondary_points": units,
        }
        for sequence, op, host, method, request, response, units in sends
    ],
    "secondary_refused": False,
}
fields["artifact_name"] = cr.cap_artifact_name(fields)


def apply(target, operations):
    for operation in operations:
        if operation["op"] == "name":
            target["artifact_name"] = cr.cap_artifact_name(target)
            continue
        node = target
        for key in operation["path"][:-1]:
            node = node[key]
        value = operation.get("value")
        if isinstance(value, dict) and "t0_plus" in value:
            value = str(t0 + value["t0_plus"])
        if operation["op"] == "delete":
            del node[operation["path"][-1]]
        elif operation["op"] == "append":
            node[operation["path"][-1]].append(value)
        else:
            node[operation["path"][-1]] = value


apply(fields, SCENARIO.get("mutations", []))
handoff = dict(fields, handoff_id=cr.cap_h(cr.cap_jcs(fields)))
apply(handoff, SCENARIO.get("post", []))
data = cr.cap_jcs(handoff)
if SCENARIO.get("form") == "pretty":
    data = json.dumps(handoff, indent=1).encode()
elif SCENARIO.get("form") == "duplicate":
    data = data.replace(b'"clock":{', b'"clock":{"kill_ns":"1",', 1)
descriptor = os.open(os.path.join(directory, "publication-handoff.json"), os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
os.fchmod(descriptor, SCENARIO.get("mode", 0o600))
os.write(descriptor, data)
os.close(descriptor)
frame({"schema_version": 1, "type": "handoff_ready", "handoff_id": SCENARIO.get("frame_handoff_id", handoff["handoff_id"])})
if SCENARIO.get("after_ready"):
    raw(SCENARIO["after_ready"])
line = frames_in.readline(4096)
if not line:
    log(kind="eof", rest="")
    sys.exit(SCENARIO.get("status", 0))
log(kind="check", frame=line.decode("latin-1"))
check = json.loads(line)
reply = SCENARIO.get("reply", {"state": "verified", "expires_at": "requested", "failure_code": None})
if reply == "die":
    os.kill(os.getpid(), signal.SIGKILL)
if reply == "silent":
    linger()
if reply == "exit":
    # No result: the Python process ends its frame pipe and exits.
    sys.exit(SCENARIO.get("status", 0))
if reply == "orphan_exit":
    # No result: a child that stays in the group holds the frame pipe open while the Python process exits.
    ready = SCENARIO["log"] + ".orphan"
    orphan = subprocess.Popen([sys.executable, "-c", DESCENDANT, ready, "0"], pass_fds=(frames_out.fileno(),))
    wait_for(ready)
    log(kind="orphan", child=orphan.pid)
    sys.exit(SCENARIO.get("status", 0))
result = {"schema_version": 1, "type": "retention_result", "handoff_id": check["handoff_id"], "artifact_id": check["artifact_id"], **reply}
if result["expires_at"] == "requested":
    result["expires_at"] = handoff["requested_expires_at"]
elif isinstance(result["expires_at"], dict):
    requested = datetime.datetime.strptime(handoff["requested_expires_at"], "%Y-%m-%dT%H:%M:%SZ")
    moved = requested + datetime.timedelta(seconds=result["expires_at"]["requested_plus"])
    result["expires_at"] = moved.strftime("%Y-%m-%dT%H:%M:%SZ")
for _ in range(SCENARIO.get("replies", 1)):
    frame(result)
rest = frames_in.read()
log(kind="eof", rest=rest.decode("latin-1"))
sys.exit(SCENARIO.get("status", 0))
'''

# The harness imports publish.mjs and calls main(options) with the case's parameters. Its fake
# transport logs each request without a secret and answers from the case's table; its stand-in
# parsers read that table's own answer bodies, not any service's response shape.
HARNESS = r'''
import fs from 'node:fs';
import { createHash } from 'node:crypto';
import { main } from __PUBLISH_URL__;
import { wireOf } from __SEND_URL__;

const config = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const digest = (data) => createHash('sha256').update(data).digest('hex');
const expectedAuthorization = digest('Bearer ' + (process.env.ACTIONS_RUNTIME_TOKEN ?? ''));
let resultsOrigin = null;
try { resultsOrigin = new URL(process.env.ACTIONS_RESULTS_URL).origin; } catch {}
if (config.ignore_sigterm) process.on('SIGTERM', () => {});
const options = {};
if (config.term_after_ns !== undefined) options.termAfterNs = BigInt(config.term_after_ns);
if (config.kill_after_ns !== undefined) options.killAfterNs = BigInt(config.kill_after_ns);
if (config.watchdog_argv !== undefined) options.watchdogArgv = config.watchdog_argv;
if (config.watchdog_delay_ms !== undefined) options.watchdogDelayMs = config.watchdog_delay_ms;
if (config.python !== undefined) options.python = config.python;
if (config.script !== undefined) options.script = config.script;
if (config.wedge) options.wedgeAfterPythonStart = true;
if (config.exit_stage_ms !== undefined) options.exitStageMs = config.exit_stage_ms;
if (config.transport) {
  const { answers, log } = config.transport;
  options.transport = async (request) => {
    const wire = wireOf(request);
    const url = new URL(wire.url);
    const headers = {};
    let authorization = 'absent';
    for (const [name, value] of Object.entries(wire.headers)) {
      if (name.toLowerCase() === 'authorization') authorization = digest(value) === expectedAuthorization ? 'bearer' : 'other';
      else headers[name] = value;
    }
    const twirp = request.op !== 'upload';
    fs.appendFileSync(log, JSON.stringify({
      publication_sequence: request.publication_sequence, op: request.op, method: wire.method, protocol: url.protocol,
      results_origin: url.origin === resultsOrigin, host: twirp ? null : url.host, path: twirp ? url.pathname : null,
      query: url.search !== '', headers, authorization, body_length: wire.body.length, body_sha256: digest(wire.body),
      body: twirp ? wire.body.toString('utf8') : null,
    }) + '\n');
    const answer = answers[String(request.publication_sequence)];
    if (answer.uncertain) {
      return { outcome: 'uncertain', reason: answer.uncertain, request_bytes: 0, response_header_bytes: 0, response_body_bytes: 0 };
    }
    const body = Buffer.from(JSON.stringify(answer.body ?? null));
    // A case may make the transport report other paid counters: the request bytes it sent, and
    // the response's header and body bytes together, whose header part it then reports.
    const requestBytes = answer.request_bytes ?? wire.body.length;
    const headerBytes = answer.response_bytes === undefined ? 64 : answer.response_bytes - body.length;
    return { outcome: 'response', status: answer.status, request_bytes: requestBytes, response_header_bytes: headerBytes, response_body_bytes: body.length, body };
  };
  const standIn = (response) => JSON.parse(response.body.toString('utf8'));
  options.parsers = { create: standIn, finalize: standIn, confirm: standIn };
}
await main(options);
'''

# One node process that runs a list of calls into send.mjs and watchdog.mjs and writes each
# result or closed refusal code; bytes travel as {"$b64"} and BigInts as {"$bigint"}.
UNIT = r'''
import fs from 'node:fs';
import * as send from __SEND_URL__;
import * as watchdog from __WATCHDOG_URL__;

const decode = (value) => {
  if (Array.isArray(value)) return value.map(decode);
  if (value === null || typeof value !== 'object') return value;
  if ('$file' in value) return fs.readFileSync(value.$file);
  if ('$zipfile' in value) return send.readZip(fs.readFileSync(value.$zipfile));
  if ('$b64' in value) return Buffer.from(value.$b64, 'base64');
  if ('$bigint' in value) return BigInt(value.$bigint);
  return Object.fromEntries(Object.entries(value).map(([key, item]) => [key, decode(item)]));
};
const encode = (value) => {
  if (Buffer.isBuffer(value)) return { $b64: value.toString('base64') };
  if (typeof value === 'bigint') return { $bigint: value.toString() };
  if (value === undefined) return null;
  if (Array.isArray(value)) return value.map(encode);
  if (value === null || typeof value !== 'object') return value;
  return Object.fromEntries(Object.entries(value).map(([key, item]) => [key, encode(item)]));
};
const calls = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
const results = calls.map(({ module, fn, args, constant, summary }) => {
  const target = module === 'watchdog' ? watchdog : send;
  if (constant !== undefined) return { ok: encode(target[constant]) };
  try {
    const value = target[fn](...decode(args ?? []));
    return { ok: summary === 'zip' ? { count: value.length, expanded: value.reduce((sum, member) => sum + member.data.length, 0) } : encode(value) };
  } catch (error) {
    if (error instanceof send.Refusal) return { code: error.code, reason: error.reason };
    return { error: String(error && error.name) };
  }
});
fs.writeFileSync(process.argv[3], JSON.stringify(results));
'''

# A watchdog that reads its start message and never confirms it.
SILENT_WATCHDOG = r'''
import { runWatchdog } from __WATCHDOG_URL__;
await runWatchdog({ silent: true });
'''

# The watchdog's tracker of the registered process group, over a proc reader whose processes each
# step names: the generations of process ids that no test can make a real kernel reuse on demand.
GROUP_STEPS = r'''
import fs from 'node:fs';
import { GroupContinuity } from __WATCHDOG_URL__;

const steps = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));
let world = {};
const group = new GroupContinuity({ pids: () => Object.keys(world).map(Number), stat: (pid) => world[pid] ?? null });
const results = steps.map((step) => {
  world = step.world;
  return step.call === 'register' ? group.register(...step.args) : group.refresh();
});
fs.writeFileSync(process.argv[3], JSON.stringify(results));
'''


def b64(data):
    return {"$b64": base64.b64encode(data).decode()}


def bigint(value):
    return {"$bigint": str(value)}


class CaptureRun:
    """What one run of publish.mjs showed: its status, its job-log lines, the stub's log and the sends."""

    def __init__(self, cr, proc, stdout, stderr, log, calls):
        self.returncode = proc.returncode
        self.pid = proc.pid
        self.stdout = stdout
        self.stderr = stderr
        self.lines = [line + b"\n" for line in stdout.split(b"\n")[:-1]] if stdout.endswith(b"\n") else stdout.split(b"\n")
        self.lifecycle = [cr.cap_parse_lifecycle_line(line) for line in self.lines if line.startswith(LIFECYCLE_TAG)]
        self.records = [cr.cap_parse_record_line(line) for line in self.lines if line.startswith(RECORD_TAG)]
        self.other = [line for line in self.lines if not line.startswith((LIFECYCLE_TAG, RECORD_TAG))]
        self.entries = [json.loads(line) for line in log.read_text().splitlines()]
        self.calls = [json.loads(line) for line in calls.read_text().splitlines()]
        node = [line for line in self.lifecycle if line["writer"] == "node"]
        self.t0 = int(node[0]["t0_ns"]) if node and node[0]["kind"] == "t0" else None
        exits = [line for line in node if line["kind"] == "exit"]
        self.exit = exits[0]["reason"] if exits else None

    def kind(self, kind, writer=None):
        return [line for line in self.lifecycle if line["kind"] == kind and (writer is None or line["writer"] == writer)]

    def entry(self, kind):
        found = [entry for entry in self.entries if entry["kind"] == kind]
        return found[0] if found else None

    def close(self):
        closes = [record for record in self.records if record["kind"] == "close"]
        return closes[0] if closes else None

    def watchdog_pids(self):
        return {line["pids"][0] for line in self.lifecycle if line["writer"] == "watchdog" and line["kind"] in ("watchdog_ready", "exit")}


class CaptureRig:
    """A temporary checkout, runner directory and test directory for runs of the real publish.mjs.

    Every pid a run reports is tracked with its start time, and the cleanup sends SIGKILL to any
    of them that is still the same live process, so a failed case leaves nothing running.
    """

    def __init__(self, test, root):
        self.test = test
        self.cr = test.cr
        root = Path(root)
        self.dir, self.runner, self.ws, self.home = (root / name for name in ("test", "runner", "ws", "home"))
        for directory in (self.dir, self.runner, self.ws / ".github", self.home):
            directory.mkdir(parents=True)
        urls = {
            "__PUBLISH_URL__": json.dumps(PUBLISH_MJS.as_uri()),
            "__SEND_URL__": json.dumps(SEND_MJS.as_uri()),
            "__WATCHDOG_URL__": json.dumps(WATCHDOG_MJS.as_uri()),
        }
        scripts = (("harness.mjs", HARNESS), ("unit.mjs", UNIT), ("silent-watchdog.mjs", SILENT_WATCHDOG), ("group-steps.mjs", GROUP_STEPS))
        for name, source in scripts:
            for key, value in urls.items():
                source = source.replace(key, value)
            (self.dir / name).write_text(source)
        self.silent = self.dir / "silent-watchdog.mjs"
        self.count = 0
        self.tracked = {}
        test.addCleanup(self.kill_tracked)

    def track(self, pid):
        if pid and pid not in self.tracked:
            stat_ = proc_stat(pid)
            self.tracked[pid] = None if stat_ is None else stat_["starttime"]

    def kill_tracked(self):
        for pid, starttime in self.tracked.items():
            if starttime is not None and proc_alive(pid, starttime):
                os.kill(pid, signal.SIGKILL)

    def proof(self, purpose="transport_proof", control=None, consumer=None):
        path = self.ws / ".github" / "ci-capture-proof.json"
        if purpose is None:
            path.unlink(missing_ok=True)
        else:
            path.write_bytes(canonical({"consumer_control": consumer, "control": control, "purpose": purpose, "schema_version": 1}))

    def env(self, **changes):
        env = {
            "PATH": os.environ["PATH"], "HOME": str(self.home), "LANG": "C.UTF-8", "TZ": "UTC",
            "RUNNER_TEMP": str(self.runner), "GITHUB_WORKSPACE": str(self.ws),
            "GITHUB_REPOSITORY": "cybermonklabs/legion", "GITHUB_REPOSITORY_ID": "1146927990", "GITHUB_RUN_ID": "456",
            "GITHUB_RUN_ATTEMPT": "1", "GITHUB_JOB": "capture", "GITHUB_EVENT_NAME": "push",
            "GITHUB_REF": "refs/heads/" + PROOF_BRANCH, "GITHUB_REF_NAME": PROOF_BRANCH, "GITHUB_SHA": "5" * 40,
            "GITHUB_WORKFLOW_REF": "cybermonklabs/legion/.github/workflows/ci-reading.yaml@refs/heads/" + PROOF_BRANCH,
            "GITHUB_API_URL": "https://api.github.com",
            "INPUT_CAPTURE-MODE": "", "INPUT_CAPTURE-REQUEST": "", "INPUT_DEFAULT-BRANCH": DEFAULT_BRANCH,
            "INPUT_GITHUB-TOKEN": JOB_TOKEN, "ACTIONS_RUNTIME_TOKEN": runtime_token(), "ACTIONS_RESULTS_URL": RESULTS_URL,
        }
        for name, value in changes.items():
            name = name.replace("__", "-")
            if value is None:
                env.pop(name, None)
            else:
                env[name] = value
        return env

    def dispatch_env(self, ref=OTHER_BRANCH, request='{"schema_version":1}', **changes):
        """A workflow_dispatch context with the capture inputs set."""
        return self.env(
            GITHUB_EVENT_NAME="workflow_dispatch", GITHUB_REF="refs/heads/" + ref, GITHUB_REF_NAME=ref,
            INPUT_CAPTURE__MODE="capacity", INPUT_CAPTURE__REQUEST=request, **changes,
        )

    def answers(self, name="ci-capture-publication-proof-456", zip_bytes=PROOF_ZIP, **changes):
        """The fake transport's answers to P1 to P4 of one successful publication, by sequence."""
        table = {
            "1": {"status": 200, "body": {"ok": True, "signed_upload_url": f"https://blob.example.invalid/c/{name}.zip?sig={SIGNED_SENTINEL}"}},
            "2": {"status": 201},
            "3": {"status": 200, "body": {"ok": True, "artifact_id": "789"}},
            "4": {"status": 200, "body": {"artifacts": [{
                "workflow_run_backend_id": RUN_BACKEND_ID, "workflow_job_run_backend_id": JOB_BACKEND_ID, "database_id": "789",
                "name": name, "size": str(len(zip_bytes)), "digest": self.cr.cap_h(zip_bytes),
            }]}},
        }
        table.update({key.lstrip("p"): value for key, value in changes.items()})
        return table

    def run(self, scenario=None, *, env=None, transport=None, during=None, timeout=90, **config):
        """Run the harness once and wait until it and every process it reported are gone."""
        self.count += 1
        log = self.dir / f"python-{self.count}.jsonl"
        calls = self.dir / f"transport-{self.count}.jsonl"
        log.touch()
        calls.touch()
        scenario = dict(
            {"behaviour": "exit", "status": 0, "zip_hex": PROOF_ZIP.hex()}, **(scenario or {}), log=str(log), reader=str(SCRIPT),
            action_dir=str(ACTION_DIR), protocol=PROTOCOL_SHA256, token_sha256=hashlib.sha256((JOB_TOKEN + "\n").encode()).hexdigest(),
        )
        stub = self.dir / f"stub-{self.count}.py"
        stub.write_text(STUB.replace("__SCENARIO__", repr(json.dumps(scenario))))
        config = dict({"python": sys.executable, "script": str(stub)}, **config)
        # Each run starts with the empty RUNNER_TEMP of a fresh job.
        shutil.rmtree(self.runner / "ci-capture", ignore_errors=True)
        if transport is not None:
            config["transport"] = {"log": str(calls), "answers": transport}
        config_path = self.dir / f"config-{self.count}.json"
        config_path.write_text(json.dumps(config))
        self.test.assertIsNotNone(NODE, "node is not on PATH")
        proc = subprocess.Popen(
            [NODE, str(self.dir / "harness.mjs"), str(config_path)], cwd=self.ws, env=self.env() if env is None else env,
            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
        )
        self.track(proc.pid)
        try:
            if during is not None:
                during(proc, log)
            stdout, stderr = proc.communicate(timeout=timeout)
        except BaseException:
            self.track_log(log)
            proc.kill()
            self.kill_tracked()
            try:
                proc.communicate(timeout=20)
            except subprocess.TimeoutExpired:
                pass
            raise
        self.track_log(log)
        run = CaptureRun(self.cr, proc, stdout, stderr, log, calls)
        pids = {proc.pid} | run.watchdog_pids()
        for entry in run.entries:
            pids |= {entry.get("pid"), entry.get("child")} - {None}
        for pid in pids:
            self.track(pid)
        for pid in pids:
            self.wait_gone(pid, 15)
        for line in run.stdout.split(b"\n") + run.stderr.split(b"\n"):
            self.test.assertLessEqual(len(line), 4096)
        return run

    def track_log(self, log):
        for line in log.read_text().splitlines():
            entry = json.loads(line)
            self.track(entry.get("pid"))
            self.track(entry.get("child"))

    def wait_gone(self, pid, seconds):
        starttime = self.tracked.get(pid)
        end = time.monotonic() + seconds
        while proc_alive(pid, starttime):
            if time.monotonic() > end:
                self.test.fail(f"process {pid} is still alive {seconds} s after its run")
            time.sleep(0.05)

    def wait_entry(self, log, kind, proc, seconds=30):
        """The stub's first entry of kind, waiting while the run's node process lives."""
        end = time.monotonic() + seconds
        while True:
            for line in log.read_text().splitlines():
                entry = json.loads(line)
                if entry["kind"] == kind:
                    self.track(entry.get("pid"))
                    self.track(entry.get("child"))
                    return entry
            if proc.poll() is not None:
                self.test.fail(f"the run ended (status {proc.returncode}) before the stub logged a {kind} entry")
            if time.monotonic() > end:
                self.test.fail(f"the stub logged no {kind} entry within {seconds} s")
            time.sleep(0.02)

    def unit(self, calls, script="unit.mjs"):
        """Run calls into the Node modules in one node process and return each outcome."""
        self.test.assertIsNotNone(NODE, "node is not on PATH")
        self.count += 1
        source = self.dir / f"unit-{self.count}.json"
        target = self.dir / f"unit-{self.count}.out.json"
        source.write_text(json.dumps(calls))
        done = subprocess.run(
            [NODE, str(self.dir / script), str(source), str(target)], env={"PATH": os.environ["PATH"], "HOME": str(self.home)},
            stdin=subprocess.DEVNULL, capture_output=True, timeout=120,
        )
        self.test.assertEqual(done.returncode, 0, done.stderr.decode(errors="replace"))
        return json.loads(target.read_text())

    def group_steps(self, steps):
        """Each step's answer of one GroupContinuity of watchdog.mjs, as its proc reader shows the step's world."""
        return self.unit(steps, script="group-steps.mjs")

    def outcomes(self, fn, argument_lists, module=None):
        """("ok", value) or ("code", code) for fn applied to each argument list."""
        calls = [{"fn": fn, "args": args, **({"module": module} if module else {})} for args in argument_lists]
        return [("ok", result["ok"]) if "ok" in result else ("code", result.get("code", result.get("error"))) for result in self.unit(calls)]

    def constant(self, name, module=None):
        return self.unit([{"constant": name, **({"module": module} if module else {})}])[0]["ok"]


def python_outcome(cr, fn, *args, **kwargs):
    try:
        return ("ok", fn(*args, **kwargs))
    except cr.CapRefused as refusal:
        return ("code", refusal.code)


SHAPE_VALUES = [None, 0, -1, 1, 2, "", "x", "1", "0", True, False, [], {}, 2**53, "sha256:" + "0" * 64, "2026-12-09T09:00:00Z"]


def shape_variants(shape):
    """Single-member mutations of a shape: each member deleted, replaced by each value, plus one unknown member."""
    for path, obj in object_paths(shape):
        for key in list(obj):
            changed = copy.deepcopy(shape)
            del at_path(changed, path)[key]
            yield f"{path}/{key} deleted", changed
            for value in SHAPE_VALUES:
                changed = copy.deepcopy(shape)
                at_path(changed, path)[key] = value
                yield f"{path}/{key}={value!r}", changed
        changed = copy.deepcopy(shape)
        at_path(changed, path)["zz_unknown"] = "x"
        yield f"{path}/zz_unknown", changed
    for path, value in list_paths(shape):
        for index in range(len(value)):
            changed = copy.deepcopy(shape)
            del at_path(changed, path)[index]
            yield f"{path}[{index}] deleted", changed
            for item in (None, 1, "x"):
                changed = copy.deepcopy(shape)
                at_path(changed, path)[index] = item
                yield f"{path}[{index}]={item!r}", changed


def list_paths(value, path=()):
    if isinstance(value, dict):
        for key, item in value.items():
            yield from list_paths(item, path + (key,))
    elif isinstance(value, list):
        yield path, value
        for index, item in enumerate(value):
            yield from list_paths(item, path + (index,))


class CapturePathTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.cr = load_reader()

    def assertRefused(self, code, fn, *args, **kwargs):
        with self.assertRaises(self.cr.CapRefused) as caught:
            fn(*args, **kwargs)
        self.assertEqual(caught.exception.code, code, str(caught.exception))
        return caught.exception

    def records(self):
        return [json.loads(line) for line in golden_lines("records.jsonl")]

    def lifecycle(self):
        return [json.loads(line) for line in golden_lines("lifecycle.jsonl")]

    def p5_start(self):
        record = self.records()[1]
        record.update(
            writer="python",
            publication_sequence=5,
            op="retention",
            host_class="api",
            method="GET",
            route_template="/repos/{owner}/{repo}/actions/artifacts/{artifact_id}",
            reservation={"core_units": 1, "max_request_bytes": 65536, "max_response_bytes": 262144, "secondary_points": 1},
        )
        return record

    def fixture_close(self):
        record = self.records()[6]
        record["purpose"] = "fixture"
        record["dispositions"]["6"] = "not_sent"
        return record

    def lifecycle_reasons(self):
        """Lines of each closed reason of each lifecycle kind and writer, and lines of reasons outside them."""
        writers = ("node", "watchdog", "python")

        def line(kind, writer, reason):
            return dict(self.lifecycle()[0], kind=kind, writer=writer, reason=reason)

        node_exits = list(self.cr.CAP_CLOSE_EXIT_REASONS) + ["no_proof_control", "rerun_refused"]
        closed = [line(kind, writer, None) for kind in ("t0", "watchdog_ready", "setup_end") for writer in writers]
        closed += [line(kind, writer, reason) for kind in ("term", "kill") for writer in writers for reason in ("deadline", "pipe_end")]
        closed += [line("exit", "node", reason) for reason in node_exits]
        closed += [line("exit", "watchdog", reason) for reason in ("no_process", "bound", "start_invalid")]
        outside = [
            line("t0", "node", "deadline"), line("watchdog_ready", "watchdog", "no_process"), line("setup_end", "python", "published"),
            line("term", "watchdog", None), line("term", "watchdog", "no_process"), line("kill", "watchdog", "bound"),
            line("exit", "node", None), line("exit", "node", "no_process"), line("exit", "node", "pipe_end"),
            line("exit", "watchdog", None), line("exit", "watchdog", "published"), line("exit", "watchdog", "deadline"),
            # The Python process writes no exit line: the Node main process's exit line ends the run.
            *[line("exit", "python", reason) for reason in (None, "published", "no_handoff", "no_process", "complete")],
        ]
        outside += [
            line(kind, writer, reason)
            for kind in ("t0", "watchdog_ready", "setup_end", "term", "kill", "exit")
            for writer in writers
            for reason in (DISPATCH_REFERENCE, PRIVATE_LOOKING)
        ]
        return closed, outside

    def route_templates(self):
        """A start record of each send with its own route_template, and start records with any other route."""
        sends = {
            1: ("create", "results", "POST"), 2: ("upload", "storage", "PUT"), 3: ("finalize", "results", "POST"),
            4: ("confirm", "results", "POST"), 6: ("twirp_error", "results", "POST"),
        }
        starts = {
            sequence: dict(
                self.records()[1], purpose="fixture", publication_sequence=sequence, op=op, host_class=host, method=method,
                route_template=ROUTE_TEMPLATES[sequence],
            )
            for sequence, (op, host, method) in sends.items()
        }
        starts[5] = dict(self.p5_start(), purpose="fixture")
        closed = [starts[sequence] for sequence in sorted(starts)]
        others = sorted(set(ROUTE_TEMPLATES.values()) | {DISPATCH_REFERENCE, PRIVATE_LOOKING, TWIRP_PREFIX + "DeleteArtifact", "/c/ci-capture-chunk.zip"})
        outside = [dict(record, route_template=route) for record in closed for route in others if route != record["route_template"]]
        return closed, outside

    def frame_pipes(self, node_bytes=b""):
        """A channel over two real pipes; node_bytes is what Node wrote before it closed its end."""
        python_in_r, python_in_w = os.pipe()
        node_in_r, node_in_w = os.pipe()
        os.write(python_in_w, node_bytes)
        os.close(python_in_w)
        reader = os.fdopen(python_in_r, "rb")
        writer = os.fdopen(node_in_w, "wb")
        node_reader = os.fdopen(node_in_r, "rb")
        for pipe in (reader, writer, node_reader):
            self.addCleanup(pipe.close)
        return self.cr.CapFrameChannel(reader, writer), writer, node_reader

    def sent_to_node(self, writer, node_reader):
        writer.close()
        return node_reader.read()

    def rig(self):
        tmp = tempfile.TemporaryDirectory(dir=os.environ.get("TMPDIR"))
        self.addCleanup(tmp.cleanup)
        return CaptureRig(self, tmp.name)

    def assertNotSent(self, run, reason):
        """The run exited non-zero with reason, after no send and no retention check."""
        self.assertEqual((run.returncode, run.exit), (1, reason), run.stderr.decode(errors="replace"))
        self.assertEqual(run.calls, [])
        self.assertIsNone(run.entry("check"))

    def test_O48_one_chunk_artifact_and_retention(self):
        cr = self.cr
        self.assertEqual(cr.CAP_MEMBER_TEMPLATES, MEMBER_TEMPLATES)
        valid, bad = artifact_name_cases()
        for handoff in valid:
            cr.cap_check_handoff(handoff)
            self.assertEqual(len(cr.cap_artifact_templates(handoff["artifact_name"])), 1)
        for name in bad:
            self.assertEqual(cr.cap_artifact_templates(name), ())
            self.assertRefused("publication_handoff", cr.cap_check_handoff, rehash(dict(valid[0], artifact_name=name)))
        for artifact, label, members, accepted in member_validation_cases():
            code = "chunk_member_invalid" if artifact == CHUNK_ARTIFACT_TEMPLATE else "proof_zip_invalid"
            with self.subTest(artifact=artifact, member_names=label):
                if accepted:
                    self.assertIsNone(cr.cap_check_zip_members(members, artifact, code))
                else:
                    self.assertRefused(code, cr.cap_check_zip_members, members, artifact, code)
        for label, members in invalid_proof_members():
            with self.subTest(proof_zip_refused=label):
                data = zip_of([(name, body, zipfile.ZIP_STORED) for name, body in members])
                self.assertRefused("proof_zip_invalid", cr.cap_validate_zip, data, kind="proof", held=[])
        for phase in cr.CAP_PHASES:
            members = chunk_members(phase)
            packed = cr.cap_pack_chunk(members, held=[])
            self.assertEqual((packed.length, packed.sha256), (len(packed.data), cr.cap_h(packed.data)))
            self.assertEqual(cr.cap_pack_chunk(members, held=[]), packed)
            with zipfile.ZipFile(io.BytesIO(packed.data)) as archive:
                self.assertEqual(archive.namelist(), [name for name, _ in members])
                self.assertIsNone(archive.testzip())
                self.assertEqual([archive.read(name) for name, _ in members], [body for _, body in members])
                self.assertTrue(all(info.compress_type == zipfile.ZIP_DEFLATED and not info.flag_bits & 8 for info in archive.infolist()))
                self.assertEqual(len({info.date_time for info in archive.infolist()}), 1)
        for label, members in invalid_chunk_members():
            with self.subTest(member_refused=label):
                self.assertRefused("chunk_member_invalid", cr.cap_pack_chunk, members, held=[])
        planted = chunk_members() + [("state/journal-1.jsonl", ("before " + JOB_TOKEN + " after").encode())]
        refusal = self.assertRefused("zip_credential_held", cr.cap_pack_chunk, planted, held=[JOB_TOKEN])
        self.assertNotIn(JOB_TOKEN, str(refusal))
        # A held value in the ZIP headers, not in any member body.
        self.assertRefused("zip_credential_held", cr.cap_pack_chunk, chunk_members(), held=["state/control.json"])
        one = cr.cap_pack_chunk([("state/control.json", b'{"phase":"discovery"}')], held=[])
        self.assertRefused("zip_unverified", cr.cap_validate_zip, zip_with(one.data, "crc", lambda value: value ^ 1), kind="chunk", held=[])

    def test_O49_state_reservation_and_bound_failure(self):
        cr = self.cr
        self.assertEqual((cr.CAP_ZIP_MEMBERS_MAX, cr.CAP_ZIP_EXPANDED_MAX_BYTES, cr.CAP_ZIP_PACKED_MAX_BYTES),
                         (4096, ZIP_EXPANDED_MAX, 80 * 1024 * 1024))
        members = [("state/control.json", b'{"phase":"discovery"}')] + [(f"state/frontier-{n}.jsonl", b"") for n in range(4095)]
        packed = cr.cap_pack_chunk(members, held=[])
        with zipfile.ZipFile(io.BytesIO(packed.data)) as archive:
            self.assertEqual(len(archive.infolist()), 4096)
        self.assertRefused("chunk_bound_exceeded", cr.cap_pack_chunk, members + [("state/frontier-4095.jsonl", b"")], held=[])
        del packed, members
        control = b'{"phase":"discovery"}'
        big = bytes(ZIP_EXPANDED_MAX + 1 - len(control))
        packed = cr.cap_pack_chunk([("state/control.json", control), ("state/frontier-0.jsonl", big[:-1])], held=[])
        with zipfile.ZipFile(io.BytesIO(packed.data)) as archive:
            self.assertEqual(sum(info.file_size for info in archive.infolist()), ZIP_EXPANDED_MAX)
        self.assertEqual(len(control) + len(big), ZIP_EXPANDED_MAX + 1)
        self.assertRefused("chunk_bound_exceeded", cr.cap_pack_chunk, [("state/control.json", control), ("state/frontier-0.jsonl", big)], held=[])
        del packed, big

        # Closed chunk names and deflate cannot expand 72 MiB past 80 MiB. Exercise the same
        # reopen validator at that packed boundary with real, valid extra-field records.
        def padded_chunk(target):
            names = ["state/control.json"] + [f"state/frontier-{n}.jsonl" for n in range(640)]
            base = 22 + sum(76 + 2 * len(name) for name in names) + len(control)
            payload = b"x" * ((target - base) % 2)
            left = (target - base - len(payload)) // 2
            buffer = io.BytesIO()
            with zipfile.ZipFile(buffer, "w", allowZip64=False) as archive:
                for index, name in enumerate(names):
                    size = min(left, 65535)
                    if 0 < left - size < 4:
                        size -= 4 - (left - size)
                    info = zipfile.ZipInfo(name, (2026, 1, 1, 0, 0, 0))
                    if size:
                        info.extra = b"GL" + (size - 4).to_bytes(2, "little") + bytes(size - 4)
                    archive.writestr(info, control if index == 0 else payload if index == 1 else b"")
                    left -= size
            self.assertEqual(left, 0)
            return buffer.getvalue()

        for extra in (0, 1):
            data = padded_chunk(80 * 1024 * 1024 + extra)
            self.assertEqual(len(data), 80 * 1024 * 1024 + extra)
            if extra:
                self.assertRefused("chunk_bound_exceeded", cr.cap_validate_zip, data, kind="chunk", held=[])
            else:
                self.assertEqual(cr.cap_validate_zip(data, kind="chunk", held=[]).length, len(data))
            del data
        for purpose, size in (("fixture", 4096), ("transport_proof", 83_000_000)):
            packed = cr.cap_pack_proof(purpose, size, held=[], rng=random.Random(17).randbytes)
            self.assertEqual((packed.length, len(packed.data), packed.sha256), (size, size, cr.cap_h(packed.data)))
            with zipfile.ZipFile(io.BytesIO(packed.data)) as archive:
                infos = archive.infolist()
                self.assertLessEqual(len(infos), 4096)
                self.assertLessEqual(sum(info.file_size for info in infos), ZIP_EXPANDED_MAX)
                self.assertIsNone(archive.testzip())
                label_bytes = archive.read("capture-proof/label.json")
                label = cr.cap_strict_loads(label_bytes)
                self.assertEqual(label_bytes, canonical(label))
                expected = []
                for n, info in enumerate(infos[1:]):
                    self.assertEqual((info.filename, info.compress_type), (f"capture-proof/payload-{n}.bin", zipfile.ZIP_STORED))
                    body = archive.read(info)
                    self.assertGreater(len(body), 0)
                    self.assertGreater(len(zlib.compress(body)), len(body) * .99)
                    expected.append({"member": info.filename, "length": len(body), "sha256": cr.cap_h(body)})
                    self.assertLessEqual(len(info.extra), 65535)
                    if info.extra:
                        self.assertEqual(int.from_bytes(info.extra[:2], "little"), 0x4C47)
                        self.assertEqual(int.from_bytes(info.extra[2:4], "little"), len(info.extra) - 4)
                self.assertEqual(label, {"schema_version": 1, "label": "synthetic", "purpose": purpose, "zip_bytes": size, "payload": expected})
            if purpose == "transport_proof":
                rig = self.rig()
                path = rig.dir / "proof.zip"
                path.write_bytes(packed.data)
                result = rig.unit([{"fn": "readZip", "args": [{"$file": str(path)}], "summary": "zip"}])[0]
                self.assertEqual(result, {"ok": {"count": len(infos), "expanded": sum(info.file_size for info in infos)}})
                self.assertEqual(rig.outcomes("checkZipMembers", [[{"$zipfile": str(path)}, "ci-capture-publication-proof-456"]]), [("ok", None)])
                path.unlink()
            del packed
        boundary = cr.cap_pack_proof("fixture", 80 * 1024 * 1024, held=[], rng=random.Random(19).randbytes)
        self.assertEqual(boundary.length, 80 * 1024 * 1024)
        del boundary
        for purpose, size in (("fixture", 0), ("fixture", 1), ("fixture", 400), ("fixture", 80 * 1024 * 1024 + 1),
                              ("capture", 4096), ("fixture", True), ("fixture", 4096.0)):
            self.assertRefused("proof_zip_invalid", cr.cap_pack_proof, purpose, size, held=[])
        # Find the smallest representable ZIP using only small real builds; its predecessor refuses.
        minimum = next(size for size in range(250, 800) if python_outcome(cr, cr.cap_pack_proof, "fixture", size, held=[])[0] == "ok")
        self.assertEqual(cr.cap_pack_proof("fixture", minimum, held=[]).length, minimum)
        self.assertRefused("proof_zip_invalid", cr.cap_pack_proof, "fixture", minimum - 1, held=[])
        def planted_rng(size):
            return (JOB_TOKEN.encode() + bytes(size))[:size]
        self.assertRefused("zip_credential_held", cr.cap_pack_proof, "fixture", 4096, held=[JOB_TOKEN], rng=planted_rng)
        self.assertRefused("zip_credential_held", cr.cap_pack_proof, "fixture", 4096, held=["capture-proof/label.json"])

    def test_O51_publication_exit_and_watchdog_bounds(self):
        rig = self.rig()
        s = SECOND_NS
        rig.proof(None)

        with self.subTest("TERM at T0 + 5 s and KILL by T0 + 8 s, whatever the watchdog's start and the loops do"):
            seen = {}

            def during(proc, log):
                seen.update(rig.wait_entry(log, "start", proc))
                seen["child_stat"] = proc_stat(seen["child"])

            # The watchdog starts 1.5 s late; Node's loop is wedged and its harness ignores TERM;
            # the Python process ignores TERM; its child left the group with setsid and ignores TERM.
            run = rig.run(
                {"behaviour": "sleep", "ignore_term": True, "descendant": True, "descendant_ignores_term": True},
                env=rig.dispatch_env(), during=during, term_after_ns=5 * s, kill_after_ns=8 * s,
                watchdog_delay_ms=1500, wedge=True, ignore_sigterm=True,
            )
            t0 = run.t0
            self.assertEqual(run.returncode, -signal.SIGKILL)
            self.assertIsNone(run.exit)
            self.assertEqual(run.calls, [])
            self.assertEqual({line["t0_ns"] for line in run.lifecycle}, {str(t0)})
            self.assertEqual((seen["pgid"], seen["sid"]), (seen["pid"], seen["pid"]))
            self.assertEqual(seen["child_stat"]["session"], seen["child"])
            self.assertIsNotNone(seen["marker"])
            self.assertLess(seen["at_ns"] - t0, 5 * s)
            ready = run.kind("watchdog_ready", "watchdog")
            self.assertEqual(len(ready), 1)
            self.assertGreaterEqual(int(ready[0]["at_ns"]) - t0, 1500 * 10**6)
            targets = {run.pid, seen["pid"], seen["child"]}
            for kind, bound in (("term", 5 * s), ("kill", 8 * s)):
                lines = [line for line in run.kind(kind, "watchdog") if line["reason"] == "deadline"]
                self.assertEqual(len(lines), 1, kind)
                self.assertGreaterEqual(int(lines[0]["at_ns"]) - t0, bound, kind)
                self.assertLess(int(lines[0]["at_ns"]) - t0, bound + s, kind)
                self.assertLessEqual(targets, set(lines[0]["pids"]), kind)
            exits = run.kind("exit", "watchdog")
            self.assertEqual([line["reason"] for line in exits], ["no_process"])
            self.assertLess(int(exits[0]["at_ns"]) - t0, 8 * s + 15 * s)

        with self.subTest("the watchdog acts as soon as the Node main process dies"):
            seen = {}

            def during(proc, log):
                seen.update(rig.wait_entry(log, "start", proc))
                seen["killed_ns"] = time.monotonic_ns()
                proc.send_signal(signal.SIGKILL)

            run = rig.run(
                {"behaviour": "sleep", "descendant": True, "descendant_ignores_term": True},
                env=rig.dispatch_env(), during=during, term_after_ns=40 * s, kill_after_ns=45 * s,
            )
            self.assertEqual(run.returncode, -signal.SIGKILL)
            self.assertEqual(run.calls, [])
            terms = run.kind("term", "watchdog")
            kills = run.kind("kill", "watchdog")
            self.assertEqual([line["reason"] for line in terms + kills], ["pipe_end", "pipe_end"])
            self.assertGreaterEqual(int(terms[0]["at_ns"]), seen["killed_ns"])
            self.assertLess(int(terms[0]["at_ns"]) - seen["killed_ns"], s)
            self.assertLessEqual({seen["pid"], seen["child"]}, set(terms[0]["pids"]))
            self.assertIn(seen["child"], kills[0]["pids"])
            exits = run.kind("exit", "watchdog")
            self.assertEqual([line["reason"] for line in exits], ["no_process"])
            self.assertLess(int(exits[0]["at_ns"]) - seen["killed_ns"], 15 * s)

        with self.subTest("a watchdog that does not confirm within 5 s: no Python process and no send"):
            rig.proof("transport_proof")
            run = rig.run({"behaviour": "exit"}, transport=rig.answers(), watchdog_argv=[str(rig.silent)])
            self.assertNotSent(run, "lifecycle_watchdog")
            elapsed = int(run.kind("exit", "node")[0]["at_ns"]) - run.t0
            self.assertGreaterEqual(elapsed, 5 * s)
            self.assertLess(elapsed, 7 * s)
            self.assertEqual(run.entries, [])
            self.assertEqual(run.records, [])
            self.assertEqual(run.kind("watchdog_ready"), [])
            self.assertEqual([line["reason"] for line in run.kind("exit", "watchdog")], ["no_process"])
            rig.proof(None)

        def t0_of(start):
            return int(start["argv"][start["argv"].index("--t0-ns") + 1])

        with self.subTest("a pipe end just before the KILL deadline does not move KILL past it"):
            seen = {}

            def during(proc, log):
                seen.update(rig.wait_entry(log, "start", proc))
                while time.monotonic_ns() < t0_of(seen) + 5 * s + s // 2:
                    time.sleep(0.01)
                seen["killed_ns"] = time.monotonic_ns()
                proc.send_signal(signal.SIGKILL)

            # TERM at T0 + 3 s reaches the Node main process, whose harness ignores it, and the Python
            # process, which ignores it too; the Node main process dies at T0 + 5.5 s.
            run = rig.run(
                {"behaviour": "sleep", "ignore_term": True}, env=rig.dispatch_env(), during=during,
                term_after_ns=3 * s, kill_after_ns=6 * s, ignore_sigterm=True,
            )
            self.assertEqual(run.returncode, -signal.SIGKILL)
            terms = run.kind("term", "watchdog")
            self.assertEqual([line["reason"] for line in terms], ["deadline", "pipe_end"])
            self.assertGreaterEqual(int(terms[1]["at_ns"]), seen["killed_ns"])
            self.assertIn(seen["pid"], terms[1]["pids"])
            kills = run.kind("kill", "watchdog")
            self.assertEqual([line["reason"] for line in kills], ["deadline"])
            self.assertIn(seen["pid"], kills[0]["pids"])
            # The short grace after the pipe end would have sent KILL at T0 + 7.5 s.
            self.assertGreaterEqual(int(kills[0]["at_ns"]) - run.t0, 6 * s)
            self.assertLess(int(kills[0]["at_ns"]) - run.t0, 7 * s)
            self.assertEqual([line["reason"] for line in run.kind("exit", "watchdog")], ["no_process"])

        with self.subTest("a child that stays in the group without the marker is stopped after its leader is reaped"):
            seen = {}

            def during(proc, log):
                seen.update(rig.wait_entry(log, "start", proc))
                seen["child_stat"] = proc_stat(seen["child"])
                seen["child_environ"] = Path(f"/proc/{seen['child']}/environ").read_bytes()

            # The Python process starts the child, which ignores TERM, waits 2 s and exits before any
            # frame; the Node main process reaps it and stops, and only then does the pipe end.
            run = rig.run(
                {"behaviour": "exit", "descendant": "group", "descendant_ignores_term": True, "pause_s": 2},
                env=rig.dispatch_env(), during=during, term_after_ns=40 * s, kill_after_ns=45 * s,
            )
            self.assertEqual((run.returncode, run.exit), (1, "capture_process_failed"), run.stderr.decode(errors="replace"))
            self.assertEqual((seen["child_stat"]["pgrp"], seen["child_stat"]["session"]), (seen["pid"], seen["pid"]))
            self.assertNotIn(b"CI_CAPTURE_LIFECYCLE", seen["child_environ"])
            terms = run.kind("term", "watchdog")
            kills = run.kind("kill", "watchdog")
            self.assertEqual([line["reason"] for line in terms + kills], ["pipe_end", "pipe_end"])
            self.assertEqual((terms[0]["pids"], kills[0]["pids"]), ([seen["child"]], [seen["child"]]))
            self.assertEqual([line["reason"] for line in run.kind("exit", "watchdog")], ["no_process"])

        with self.subTest("the group is reached only while a process once seen in it shows that it is the same group"):
            def proc(starttime, pgrp=100, state="S"):
                return {"state": state, "ppid": 1, "pgrp": pgrp, "session": pgrp, "starttime": starttime}

            def member(pid, starttime, live=True):
                return {"pid": pid, "starttime": starttime, "live": live}

            other = proc("9", pgrp=999)
            first = {"100": proc("10"), "101": proc("11"), "999": other}
            steps = [
                {"world": first, "call": "register", "args": [100, "10"]},
                {"world": first, "call": "refresh"},
                # The leader is reaped; the member seen in the group still shows it, and its new child joins.
                {"world": {"101": proc("11"), "102": proc("12"), "999": other}, "call": "refresh"},
                # A member that ended unreaped still shows the group.
                {"world": {"102": proc("12", state="Z")}, "call": "refresh"},
                # The group emptied, and its id now names a group whose new leader already ended.
                {"world": {"103": proc("13")}, "call": "refresh"},
                # Lost stays lost, whatever group id 100 names later and whatever register asks.
                {"world": {"100": proc("20"), "104": proc("14")}, "call": "refresh"},
                {"world": {"100": proc("20")}, "call": "register", "args": [100, "20"]},
                {"world": {"100": proc("20")}, "call": "refresh"},
            ]
            self.assertEqual(rig.group_steps(steps), [
                True,
                [member(100, "10"), member(101, "11")],
                [member(101, "11"), member(102, "12")],
                [member(102, "12", live=False)],
                None, None, False, None,
            ])
            reused = [
                {"world": {"100": proc("10"), "101": proc("11")}, "call": "register", "args": [100, "10"]},
                # The leader's id leads a new group of the same id, started later.
                {"world": {"100": proc("30"), "101": proc("11", pgrp=101)}, "call": "refresh"},
                {"world": {"100": proc("30")}, "call": "refresh"},
            ]
            self.assertEqual(rig.group_steps(reused), [True, None, None])
            refused = [
                {"world": {"100": proc("10")}, "call": "register", "args": [100, "11"]},
                {"world": {"100": proc("10")}, "call": "register", "args": [100, "10"]},
                {"world": {"100": proc("10")}, "call": "refresh"},
            ]
            self.assertEqual(rig.group_steps(refused), [False, False, None])
            self.assertEqual(rig.group_steps([
                {"world": {"100": proc("10", pgrp=7)}, "call": "register", "args": [100, "10"]},
                {"world": {"100": proc("10", pgrp=7)}, "call": "refresh"},
            ]), [False, None])

        with self.subTest("after no_handoff, a Python process that keeps its frame pipe open ends within the 15 s exit stage"):
            run = rig.run({"behaviour": "no_handoff", "after_s": 60}, env=rig.dispatch_env(), term_after_ns=30 * s, kill_after_ns=35 * s)
            self.assertNotSent(run, "capture_process_failed")
            close = run.close()
            self.assertEqual((close["exit_reason"], close["handoff_id"]), ("capture_process_failed", None))
            self.assertEqual(close["retention"], {"failure_code": None, "state": "not_checked"})
            self.assertEqual([line for line in run.kind("term", "watchdog") if line["reason"] == "deadline"], [])
            elapsed = int(run.kind("exit", "node")[0]["at_ns"]) - run.entry("start")["at_ns"]
            self.assertGreaterEqual(elapsed, 12 * s)
            self.assertLess(elapsed, 15 * s + s // 2)

        with self.subTest("after no_handoff, a Python process that ignores TERM is killed at the end of the exit stage"):
            run = rig.run(
                {"behaviour": "no_handoff", "close_frames": True, "after_s": 60, "ignore_term": True},
                env=rig.dispatch_env(), term_after_ns=30 * s, kill_after_ns=35 * s, exit_stage_ms=4000,
            )
            self.assertNotSent(run, "capture_process_failed")
            self.assertEqual(run.close()["exit_reason"], "capture_process_failed")
            self.assertEqual([line for line in run.kind("term", "watchdog") if line["reason"] == "deadline"], [])
            elapsed = int(run.kind("exit", "node")[0]["at_ns"]) - run.entry("start")["at_ns"]
            self.assertGreaterEqual(elapsed, 4 * s)
            self.assertLess(elapsed, 5 * s)

        with self.subTest("a TERM or KILL of many processes is written as lines of at most 4,096 bytes, each pid once, in order"):
            pids = list(range(4_194_304 - 1_000, 4_194_304))
            t0 = {"$bigint": "9007199254740993"}
            [(state, value)] = rig.outcomes("lifecycleLines", [["term", "watchdog", t0, pids, "deadline"]])
            self.assertEqual(state, "ok")
            lines = [base64.b64decode(item["$b64"]) for item in value]
            self.assertGreater(len(lines), 1)
            written = []
            for line in lines:
                self.assertLessEqual(len(line), 4_096)
                obj = self.cr.cap_parse_lifecycle_line(line)
                self.assertEqual((obj["kind"], obj["writer"], obj["reason"], obj["t0_ns"]), ("term", "watchdog", "deadline", "9007199254740993"))
                written.extend(obj["pids"])
            self.assertEqual(written, pids)
            [(state, value)] = rig.outcomes("lifecycleLines", [["kill", "watchdog", t0, [101, 102], "pipe_end"]])
            self.assertEqual(len(value), 1)
            many = {"schema_version": 1, "kind": "term", "writer": "watchdog", "t0_ns": "1", "at_ns": "2",
                    "at": "2026-12-09T09:00:00Z", "pids": pids, "reason": "deadline"}
            self.assertEqual(rig.outcomes("lifecycleLine", [[many]]), [("code", "lifecycle_invalid")])
            self.assertRefused("lifecycle_invalid", self.cr.cap_lifecycle_line, many)

    def test_O54_publication_handoff_reservations_and_clock(self):
        cr = self.cr
        handoff_bytes = golden_bytes("json")
        preimage_bytes = golden_bytes("preimage.json")
        vector = golden_json("vector.json")
        golden = golden_json("json")

        for suffix, digest in GOLDEN_SHA256.items():
            with self.subTest(golden_sha256=suffix):
                self.assertEqual(hashlib.sha256(golden_bytes(suffix)).hexdigest(), digest)
        for entry in vector["files"]:
            with self.subTest(vector_file=entry["path"]):
                data = (GOLDEN_DIR / entry["path"]).read_bytes()
                self.assertEqual(len(data), entry["length"])
                self.assertEqual(cr.cap_h(data), entry["sha256"])

        with self.subTest("each golden JSON file is the RFC 8785 bytes of its own parse"):
            self.assertEqual(cr.cap_jcs(cr.cap_strict_loads(handoff_bytes)), handoff_bytes)
            self.assertEqual(cr.cap_jcs(cr.cap_strict_loads(preimage_bytes)), preimage_bytes)
            self.assertEqual(cr.cap_jcs(cr.cap_strict_loads(golden_bytes("vector.json"))) + b"\n", golden_bytes("vector.json"))
        with self.subTest("the preimage is the handoff without handoff_id"):
            self.assertEqual(cr.cap_jcs({k: v for k, v in golden.items() if k != "handoff_id"}), preimage_bytes)
        with self.subTest("handoff_id is the SHA-256 of the preimage"):
            expected = "sha256:6da724b0a8c2bd2d369bd6de56fd3be75a0b2fb57db3210e8d47e832554eb355"
            self.assertEqual(cr.cap_h(preimage_bytes), expected)
            self.assertEqual(cr.cap_handoff_id(golden), expected)
            self.assertEqual(golden["handoff_id"], expected)
            self.assertEqual(vector["handoff_id"], expected)
        with self.subTest("profile_sha256 of the four pinned digests"):
            self.assertEqual(cr.cap_profile_sha256(**vector["profile_preimage"]), vector["profile_sha256"])
            self.assertEqual(cr.cap_h(cr.cap_jcs(vector["profile_preimage"])), vector["profile_sha256"])
            self.assertEqual(golden["profile_sha256"], vector["profile_sha256"])
            bad = dict(vector["profile_preimage"], send_mjs_sha256="2" * 64)
            self.assertRefused("publication_handoff", cr.cap_profile_sha256, **bad)

        with self.subTest("RFC 8785 scalars and escapes"):
            self.assertEqual(cr.cap_jcs(None), b"null")
            self.assertEqual(cr.cap_jcs(True), b"true")
            self.assertEqual(cr.cap_jcs(False), b"false")
            self.assertEqual(cr.cap_jcs(0), b"0")
            self.assertEqual(cr.cap_jcs(-1), b"-1")
            self.assertEqual(cr.cap_jcs(2**53 - 1), b"9007199254740991")
            self.assertEqual(cr.cap_jcs(-(2**53 - 1)), b"-9007199254740991")
            self.assertEqual(
                cr.cap_jcs('"\\\b\t\n\f\r\x00\x01\x1f\x7f\u2028/\u00e9\U0001f600'),
                ('"\\"\\\\\\b\\t\\n\\f\\r\\u0000\\u0001\\u001f' + "\x7f\u2028/\u00e9\U0001f600" + '"').encode("utf-8"),
            )
        with self.subTest("RFC 8785 orders keys by UTF-16 code units"):
            value = {"\ue000": 1, "\U0001f600": 2, "a": 3, "": 4, "aa": 5, "b": 6}
            self.assertEqual(cr.cap_jcs(value), '{"":4,"a":3,"aa":5,"b":6,"\U0001f600":2,"\ue000":1}'.encode("utf-8"))
            self.assertEqual(cr.cap_jcs({"b": [1, {"d": None, "c": "x"}], "a": {}}), b'{"a":{},"b":[1,{"c":"x","d":null}]}')
        for label, value in [
            ("2^53", 2**53),
            ("-2^53", -(2**53)),
            ("a float", 1.0),
            ("NaN", float("nan")),
            ("a lone surrogate", "\ud800"),
            ("a lone surrogate key", {"\udc00": 1}),
            ("a non-string key", {1: 2}),
            ("a tuple", (1, 2)),
            ("bytes", b"x"),
            ("a nested float", {"a": [1.5]}),
        ]:
            with self.subTest(jcs_refuses=label):
                self.assertRefused("jcs_invalid", cr.cap_jcs, value)
        with self.subTest("cap_h"):
            self.assertEqual(cr.cap_h(b""), "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855")

        for purpose in ("capture", "capture_proof", "transport_proof", "fixture"):
            with self.subTest(valid_purpose=purpose):
                handoff = handoff_for(purpose)
                self.assertIs(cr.cap_check_handoff(handoff), handoff)
        with self.subTest("the golden handoff passes with its profile and before its deadline"):
            deadline = int(golden["clock"]["deadline_ns"])
            cr.cap_check_handoff(golden, profile_sha256=vector["profile_sha256"], now_ns=deadline - 1)
        with self.subTest("a profile_sha256 mismatch"):
            self.assertRefused("publication_handoff", cr.cap_check_handoff, golden, profile_sha256=H0)
        for label, now in [("at the deadline", 0), ("after the deadline", 1)]:
            with self.subTest(passed_deadline=label):
                deadline = int(golden["clock"]["deadline_ns"])
                self.assertRefused("publication_handoff", cr.cap_check_handoff, golden, now_ns=deadline + now)

        t0 = int(golden["clock"]["t0_ns"])
        for label, member, value in [
            ("setup_end at t0", "setup_end_ns", t0),
            ("setup_end at t0 + 600 s", "setup_end_ns", t0 + 600 * SECOND_NS),
            ("deadline at t0 + 4,756 s", "deadline_ns", t0 + 4756 * SECOND_NS),
        ]:
            with self.subTest(clock_bound_passes=label):
                handoff = golden_json("json")
                handoff["clock"][member] = str(value)
                cr.cap_check_handoff(rehash(handoff))
        with self.subTest("byte bounds that sum to exactly 88 MiB pass"):
            handoff = golden_json("json")
            handoff["reservations"][1]["max_request_bytes"] += 6_619_136
            cr.cap_check_handoff(rehash(handoff))

        def clock(member, offset_s, offset_ns=0):
            def mutate(handoff):
                handoff["clock"][member] = str(t0 + offset_s * SECOND_NS + offset_ns)

            return mutate

        def reservation(index, **changes):
            def mutate(handoff):
                handoff["reservations"][index].update(changes)

            return mutate

        def member(**changes):
            def mutate(handoff):
                handoff.update(changes)

            return mutate

        def swap_first_two(handoff):
            handoff["reservations"][0], handoff["reservations"][1] = handoff["reservations"][1], handoff["reservations"][0]

        refusals = [
            ("schema_version 2", "capture", member(schema_version=2)),
            ("schema_version true", "capture", member(schema_version=True)),
            ("an unknown purpose", "capture", member(purpose="capture_chunk")),
            ("profile_sha256 not H", "capture", member(profile_sha256="sha256:" + "A" * 64)),
            ("request_digest null for capture", "capture", member(request_digest=None)),
            ("request_digest null for capture_proof", "capture_proof", member(request_digest=None)),
            ("request_digest without its prefix", "capture", member(request_digest="4" * 64)),
            ("request_digest for transport_proof", "transport_proof", member(request_digest="sha256:" + "4" * 64)),
            ("request_digest for fixture", "fixture", member(request_digest="sha256:" + "4" * 64)),
            ("sequence null for capture", "capture", member(sequence=None)),
            ("sequence null for capture_proof", "capture_proof", member(sequence=None)),
            ("sequence for transport_proof", "transport_proof", member(sequence=0)),
            ("sequence for fixture", "fixture", member(sequence=0)),
            ("a negative sequence", "capture", member(sequence=-1)),
            ("an empty reader_branch", "capture", member(reader_branch="")),
            ("a short reader_revision", "capture", member(reader_revision="5" * 39)),
            ("an uppercase reader_revision", "capture", member(reader_revision="A" * 40)),
            ("a repository without an owner", "capture", member(repository="legion")),
            ("repository_id an integer", "capture", member(repository_id=1146927990)),
            ("repository_id with a leading zero", "capture", member(repository_id="01146927990")),
            ("run_id zero", "capture", member(run_id="0")),
            ("run_id an integer", "capture", member(run_id=456)),
            ("run_attempt 2", "capture", member(run_attempt=2)),
            ("run_attempt a string", "capture", member(run_attempt="1")),
            ("run_attempt true", "capture", member(run_attempt=True)),
            ("zip_length zero", "capture", member(zip_length=0)),
            ("a negative zip_length", "capture", member(zip_length=-1)),
            ("zip_sha256 not H", "capture", member(zip_sha256="6" * 64)),
            ("zip_path not a string", "capture", member(zip_path=5)),
            ("an empty zip_path", "capture", member(zip_path="")),
            ("a zip_path outside RUNNER_TEMP", "capture", member(zip_path="../chunk.zip")),
            ("an absolute zip_path", "capture", member(zip_path="/ci-capture/chunk.zip")),
            ("another ZIP under ci-capture", "capture", member(zip_path="ci-capture/other.zip")),
            ("the ZIP outside ci-capture", "capture", member(zip_path="chunk.zip")),
            ("a zip_path with a trailing slash", "capture", member(zip_path="ci-capture/chunk.zip/")),
            ("a 2,000-character zip_path", "capture", member(zip_path="ci-capture/" + "a" * 2000 + ".zip")),
            ("a zip_path that is a dispatch reference", "capture", member(zip_path=DISPATCH_REFERENCE)),
            ("a private-looking zip_path", "capture", member(zip_path=PRIVATE_LOOKING + "/chunk.zip")),
            ("another zip_path for transport_proof", "transport_proof", member(zip_path="ci-capture/proof.zip")),
            ("a dispatch reference as the zip_path of fixture", "fixture", member(zip_path=DISPATCH_REFERENCE)),
            ("secondary_refused not a boolean", "capture", member(secondary_refused=0)),
            ("setup_end before t0", "capture", clock("setup_end_ns", 0, -1)),
            ("setup_end past t0 + 600 s", "capture", clock("setup_end_ns", 600, 1)),
            ("deadline at setup_end", "capture", clock("deadline_ns", 120)),
            ("deadline before setup_end", "capture", clock("deadline_ns", 119)),
            ("deadline past t0 + 4,756 s", "capture", clock("deadline_ns", 4756, 1)),
            ("term one ns early", "capture", clock("term_ns", 4785, -1)),
            ("term one ns late", "capture", clock("term_ns", 4785, 1)),
            ("kill one ns early", "capture", clock("kill_ns", 4800, -1)),
            ("kill one ns late", "capture", clock("kill_ns", 4800, 1)),
            ("a clock without kill_ns", "capture", lambda h: h["clock"].pop("kill_ns")),
            ("a clock with an unknown member", "capture", lambda h: h["clock"].update(now_ns="1")),
            ("a clock that is not an object", "capture", member(clock=[])),
            ("requested_at with a fraction", "capture", member(requested_at="2026-12-09T09:00:00.5Z")),
            ("requested_at not a real date", "capture", member(requested_at="2026-11-31T09:00:00Z")),
            ("requested_at with an offset", "capture", member(requested_at="2026-12-09T09:00:00+00:00")),
            ("expires one second past 90 days", "capture", member(requested_expires_at="2027-03-09T09:00:01Z")),
            ("expires at 89 days", "capture", member(requested_expires_at="2027-03-08T09:00:00Z")),
            ("expires null", "capture", member(requested_expires_at=None)),
            ("no retention reservation", "capture", lambda h: h["reservations"].pop()),
            ("no create reservation", "capture", lambda h: h["reservations"].pop(0)),
            ("no reservations", "capture", member(reservations=[])),
            ("reservations not a list", "capture", member(reservations={})),
            ("reservations out of order", "capture", swap_first_two),
            ("a sixth reservation for capture", "capture", lambda h: h["reservations"].append(dict(TWIRP_RESERVATION))),
            ("a sixth reservation for capture_proof", "capture_proof", lambda h: h["reservations"].append(dict(TWIRP_RESERVATION))),
            ("a sixth reservation for transport_proof", "transport_proof", lambda h: h["reservations"].append(dict(TWIRP_RESERVATION))),
            ("fixture without its sixth reservation", "fixture", lambda h: h["reservations"].pop()),
            ("a seventh reservation for fixture", "fixture", lambda h: h["reservations"].append(dict(TWIRP_RESERVATION, publication_sequence=7))),
            ("a reservation without core_units", "capture", lambda h: h["reservations"][0].pop("core_units")),
            ("a reservation with an unknown member", "capture", reservation(0, url="https://upload.example.invalid/")),
            ("P1 with op upload", "capture", reservation(0, op="upload")),
            ("P2 with op create", "capture", reservation(1, op="create")),
            ("P1 on host storage", "capture", reservation(0, host_class="storage")),
            ("P2 on host results", "capture", reservation(1, host_class="results")),
            ("P5 on host results", "capture", reservation(4, host_class="results")),
            ("P1 with method GET", "capture", reservation(0, method="GET")),
            ("P2 with method POST", "capture", reservation(1, method="POST")),
            ("P5 with method POST", "capture", reservation(4, method="POST")),
            ("P1 with a core unit", "capture", reservation(0, core_units=1)),
            ("P3 with a secondary point", "capture", reservation(2, secondary_points=1)),
            ("P5 without its core unit", "capture", reservation(4, core_units=0)),
            ("P5 with two secondary points", "capture", reservation(4, secondary_points=2)),
            ("twirp_error with method GET", "fixture", reservation(5, method="GET")),
            ("a negative byte bound", "capture", reservation(0, max_request_bytes=-1)),
            ("a byte bound as a string", "capture", reservation(0, max_response_bytes="65536")),
            ("byte bounds one byte over 88 MiB", "capture", reservation(1, max_request_bytes=83886080 + 6_619_136 + 1)),
            ("a github_token member", "capture", member(github_token="x")),
            ("a signed_upload_url member", "capture", member(signed_upload_url="https://upload.example.invalid/")),
        ]
        names = {
            "chunk": "ci-capture-chunk-" + "4" * 64 + "-" + "5" * 40,
            "chunk of another request": "ci-capture-chunk-" + "7" * 64 + "-" + "5" * 40,
            "chunk of another head": "ci-capture-chunk-" + "4" * 64 + "-" + "8" * 40,
            "transport proof": "ci-capture-publication-proof-456",
            "transport proof of another run": "ci-capture-publication-proof-457",
            "fixture": "ci-capture-fixture-456",
            "fixture of another run": "ci-capture-fixture-457",
        }
        own_name = {"capture": "chunk", "capture_proof": "chunk", "transport_proof": "transport proof", "fixture": "fixture"}
        for purpose, own in own_name.items():
            for label, name in names.items():
                if label != own:
                    refusals.append((f"{purpose} named as {label}", purpose, member(artifact_name=name)))
        for label, purpose, mutate in refusals:
            with self.subTest(refused=label):
                handoff = handoff_for(purpose)
                mutate(handoff)
                self.assertRefused("publication_handoff", cr.cap_check_handoff, rehash(handoff))
        for name in golden:
            with self.subTest(missing_member=name):
                handoff = golden_json("json")
                del handoff[name]
                if name != "handoff_id":
                    rehash(handoff)
                self.assertRefused("publication_handoff", cr.cap_check_handoff, handoff)
        with self.subTest("a handoff_id that is not the preimage's"):
            self.assertRefused("publication_handoff", cr.cap_check_handoff, dict(golden, handoff_id=H0))
        with self.subTest("a member changed after handoff_id was computed"):
            self.assertRefused("publication_handoff", cr.cap_check_handoff, dict(golden, zip_length=4097))
        with self.subTest("a handoff that is not an object"):
            self.assertRefused("publication_handoff", cr.cap_check_handoff, [golden])

        fields = {key: value for key, value in golden.items() if key != "handoff_id"}
        with self.subTest("the builder computes the golden handoff"):
            built = cr.cap_build_handoff(**copy.deepcopy(fields))
            self.assertEqual(built, golden)
            self.assertEqual(cr.cap_jcs(built), handoff_bytes)
        with self.subTest("the builder refuses a given handoff_id"):
            self.assertRefused("publication_handoff", cr.cap_build_handoff, **golden)
        with self.subTest("the builder refuses a missing member"):
            short = dict(fields)
            del short["zip_sha256"]
            self.assertRefused("publication_handoff", cr.cap_build_handoff, **short)
        with self.subTest("the builder refuses a float"):
            self.assertRefused("publication_handoff", cr.cap_build_handoff, **dict(fields, zip_length=4096.0))

        with tempfile.TemporaryDirectory(dir=os.environ.get("TMPDIR")) as tmp:
            parent = Path(tmp) / "ci-capture"
            path = parent / "publication-handoff.json"
            with self.subTest("the writer writes the exact bytes with mode 0600 in a 0700 directory"):
                cr.cap_write_handoff(str(path), golden)
                self.assertEqual(path.read_bytes(), handoff_bytes)
                self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o600)
                self.assertEqual(stat.S_IMODE(parent.stat().st_mode), 0o700)
            with self.subTest("the writer refuses an existing file"):
                self.assertRefused("publication_handoff", cr.cap_write_handoff, str(path), handoff_for("capture_proof"))
                self.assertEqual(path.read_bytes(), handoff_bytes)
            with self.subTest("the writer refuses an invalid handoff and writes nothing"):
                other = parent / "other.json"
                self.assertRefused("publication_handoff", cr.cap_write_handoff, str(other), dict(golden, zip_length=0))
                self.assertFalse(other.exists())

        with self.subTest("the publication member of control.json"):
            cr.cap_check_publication_member(publication_member())
        for label, mutate in [
            ("another label", lambda m: m.update(label="observed")),
            ("an actual value", lambda m: m.update(actual={})),
            ("a sixth reservation", lambda m: m["reservations"].append(dict(TWIRP_RESERVATION))),
            ("a missing reservation", lambda m: m["reservations"].pop()),
            ("wire_bytes over 88 MiB", lambda m: m.update(wire_bytes=PUBLICATION_WIRE_BYTES + 1)),
            ("wire_bytes below the reserved byte bounds", lambda m: m.update(wire_bytes=85_655_551)),
            ("wire_bytes a string", lambda m: m.update(wire_bytes=str(PUBLICATION_WIRE_BYTES))),
            ("expires at 91 days", lambda m: m.update(requested_expires_at="2027-03-10T09:00:00Z")),
            ("an unknown member", lambda m: m.update(kind="publication")),
            ("a missing member", lambda m: m.pop("actual")),
        ]:
            with self.subTest(publication_member_refused=label):
                value = publication_member()
                mutate(value)
                self.assertRefused("publication_member_invalid", cr.cap_check_publication_member, value)
        self.node_half_O54()

    def node_half_O54(self):
        """Node agrees with Python's encoder and handoff check, and refuses each O54 defect before any send."""
        cr = self.cr
        rig = self.rig()
        with self.subTest("the artifact-keyed member table and phase list are equal in Node and Python"):
            self.assertEqual(rig.constant("MEMBER_TEMPLATES"), MEMBER_TEMPLATES)
            self.assertEqual(rig.constant("PHASES"), list(cr.CAP_PHASES))
        valid_names, invalid_names = artifact_name_cases()
        self.assertEqual(rig.outcomes("artifactTemplates", [[handoff["artifact_name"]] for handoff in valid_names]),
                         [("ok", list(cr.cap_artifact_templates(handoff["artifact_name"]))) for handoff in valid_names])
        self.assertEqual(rig.outcomes("artifactTemplates", [[name] for name in invalid_names]), [("ok", [])] * len(invalid_names))
        member_cases = list(member_validation_cases())
        artifact_names = {
            CHUNK_ARTIFACT_TEMPLATE: "ci-capture-chunk-" + "4" * 64 + "-" + "5" * 40,
            "ci-capture-publication-proof-<run_id>": "ci-capture-publication-proof-456",
            "ci-capture-fixture-<run_id>": "ci-capture-fixture-456",
        }
        outcomes = rig.outcomes("checkZipMembers", [
            [[{"name": name, "data": b64(body)} for name, body in members], artifact_names[artifact]]
            for artifact, _, members, _ in member_cases
        ])
        for (artifact, label, _, accepted), outcome in zip(member_cases, outcomes):
            with self.subTest(node_artifact=artifact, node_member_names=label):
                self.assertEqual(outcome, ("ok", None) if accepted else ("code", "publication_zip"))
        chunk_name = "ci-capture-chunk-" + "4" * 64 + "-" + "5" * 40
        rig.proof(None)
        for phase in ("discovery", "complete"):
            packed = cr.cap_pack_chunk(chunk_members(phase), held=[])
            path = rig.dir / "chunk.zip"
            path.write_bytes(packed.data)
            self.assertEqual(rig.outcomes("checkZipMembers", [[{"$zipfile": str(path)}, chunk_name]]), [("ok", None)])
            self.assertEqual(rig.unit([{"fn": "checkZipCredentials", "args": [{"$file": str(path)}, []], "summary": "zip"}])[0]["ok"]["count"],
                             len(chunk_members(phase)))
            run = rig.run({"behaviour": "handoff", "zip_hex": packed.data.hex()}, env=rig.dispatch_env(),
                          transport=rig.answers(name=chunk_name, zip_bytes=packed.data))
            self.assertEqual((run.returncode, run.exit), (0, "published"), run.stderr.decode(errors="replace"))
        for label, members in invalid_chunk_members():
            with self.subTest(node_member_refused=label):
                data = zip_of([(name, body, zipfile.ZIP_DEFLATED) for name, body in members])
                run = rig.run({"behaviour": "handoff", "zip_hex": data.hex()}, env=rig.dispatch_env(),
                              transport=rig.answers(name=chunk_name, zip_bytes=data))
                self.assertNotSent(run, "publication_zip")
        rig.proof("transport_proof")
        proof = cr.cap_pack_proof("transport_proof", 4096, held=[], rng=random.Random(31).randbytes)
        path = rig.dir / "small-proof.zip"
        path.write_bytes(proof.data)
        self.assertEqual(rig.unit([{"fn": "checkZipCredentials", "args": [{"$file": str(path)}, []], "summary": "zip"}])[0]["ok"]["count"], 2)
        self.assertEqual(rig.outcomes("checkZipMembers", [[{"$zipfile": str(path)}, "ci-capture-publication-proof-456"]]), [("ok", None)])
        run = rig.run({"behaviour": "handoff", "zip_hex": proof.data.hex()}, transport=rig.answers(zip_bytes=proof.data))
        self.assertEqual((run.returncode, run.exit), (0, "published"), run.stderr.decode(errors="replace"))
        fixture = cr.cap_pack_proof("fixture", 4096, held=[], rng=random.Random(33).randbytes)
        fixture_path = rig.dir / "fixture.zip"
        fixture_path.write_bytes(fixture.data)
        self.assertEqual(rig.outcomes("checkZipMembers", [[{"$zipfile": str(fixture_path)}, "ci-capture-fixture-456"]]), [("ok", None)])
        rig.proof("fixture")
        run = rig.run({"behaviour": "handoff", "zip_hex": fixture.data.hex()},
                      transport=rig.answers(name="ci-capture-fixture-456", zip_bytes=fixture.data))
        self.assertEqual((run.returncode, run.exit), (0, "published"), run.stderr.decode(errors="replace"))
        rig.proof("transport_proof")
        for label, members in invalid_proof_members():
            with self.subTest(node_proof_member_refused=label):
                data = zip_of([(name, body, zipfile.ZIP_STORED) for name, body in members])
                run = rig.run({"behaviour": "handoff", "zip_hex": data.hex()}, transport=rig.answers(zip_bytes=data))
                self.assertNotSent(run, "publication_zip")
        golden = golden_json("json")
        vector = golden_json("vector.json")
        values = [
            None, True, False, 0, -1, 2**53 - 1, -(2**53 - 1), '"\\\b\t\n\f\r\x00\x01\x1f\x7f\u2028/\u00e9\U0001f600',
            {"\ue000": 1, "\U0001f600": 2, "a": 3, "": 4, "aa": 5, "b": 6}, {"b": [1, {"d": None, "c": "x"}], "a": {}},
            golden, golden_json("preimage.json"), vector,
        ]
        with self.subTest("Node's RFC 8785 bytes equal Python's"):
            self.assertEqual(rig.outcomes("jcs", [[value] for value in values]), [("ok", b64(cr.cap_jcs(value))) for value in values])
        refused = [2**53, -(2**53), 1.5, "\ud800", {"\udc00": 1}, {"a": [0.5]}, bigint(1)]
        with self.subTest("Node's encoder refuses what RFC 8785 bytes of these shapes cannot hold"):
            self.assertEqual(rig.outcomes("jcs", [[value] for value in refused]), [("code", "jcs_invalid")] * len(refused))
        with self.subTest("Node's strict reader reads each golden JSON file to Python's value"):
            files = [golden_bytes("json"), golden_bytes("preimage.json"), golden_bytes("vector.json")]
            self.assertEqual(rig.outcomes("strictParse", [[b64(data)] for data in files]), [("ok", json.loads(data)) for data in files])
        with self.subTest("handoff_id and profile_sha256"):
            bad = dict(vector["profile_preimage"], send_mjs_sha256="2" * 64)
            self.assertEqual(rig.outcomes("handoffId", [[golden]]), [("ok", golden["handoff_id"])])
            self.assertEqual(
                rig.outcomes("profileSha256", [[vector["profile_preimage"]], [bad]]),
                [("ok", vector["profile_sha256"]), ("code", "publication_handoff")],
            )
        deadline = int(golden["clock"]["deadline_ns"])
        context = {name: golden[name] for name in ("repository", "repository_id", "run_id", "purpose", "reader_branch", "reader_revision")}
        context["t0_ns"] = golden["clock"]["t0_ns"]
        with self.subTest("the golden handoff, with its synthetic context, passes the Node check"):
            results = rig.outcomes("checkHandoff", [
                [golden, {"profileSha256": vector["profile_sha256"], "nowNs": bigint(deadline - 1), "context": context}],
                [golden, {"profileSha256": H0}],
                [golden, {"nowNs": bigint(deadline)}],
                *[[golden, {"context": dict(context, **{name: "x"})}] for name in context],
            ])
            self.assertEqual(results[0], ("ok", golden))
            self.assertEqual(results[1:], [("code", "publication_handoff")] * (len(results) - 1))
        zip_paths = [
            "", "../chunk.zip", "/ci-capture/chunk.zip", "ci-capture/other.zip", "chunk.zip", "ci-capture/chunk.zip/",
            "ci-capture/" + "a" * 2000 + ".zip", DISPATCH_REFERENCE, PRIVATE_LOOKING + "/chunk.zip",
        ]
        with self.subTest("Node's handoff check takes only the zip_path ci-capture/chunk.zip, for every purpose"):
            handoffs = [handoff_for(purpose) for purpose in ("capture", "capture_proof", "transport_proof", "fixture")]
            outside = [rehash(dict(handoff, zip_path=path)) for handoff in handoffs for path in zip_paths]
            self.assertEqual({handoff["zip_path"] for handoff in handoffs}, {"ci-capture/chunk.zip"})
            self.assertEqual(
                rig.outcomes("checkHandoff", [[handoff] for handoff in handoffs + outside]),
                [("ok", handoff) for handoff in handoffs] + [("code", "publication_handoff")] * len(outside),
            )
            for handoff in outside:
                self.assertRefused("publication_handoff", cr.cap_check_handoff, handoff)
        variants = []
        for purpose in ("capture", "fixture"):
            for label, variant in shape_variants(handoff_for(purpose)):
                if not label.startswith("()/handoff_id"):
                    rehash(variant)
                variants.append((f"{purpose} {label}", variant))
        for (label, variant), outcome in zip(variants, rig.outcomes("checkHandoff", [[variant] for _, variant in variants])):
            with self.subTest(handoff_variant=label):
                expected = python_outcome(cr, cr.cap_check_handoff, variant)
                self.assertEqual(outcome[0], expected[0])
                if expected[0] == "code":
                    self.assertEqual(outcome, expected)
        tokens = [
            (runtime_token(), True), (runtime_token(f"Actions.Results:{RUN_BACKEND_ID}:{JOB_BACKEND_ID}"), True),
            (runtime_token("Actions.GenericRead:x"), False), (runtime_token("Actions.Results:a:b Actions.Results:c:d"), False),
            (runtime_token(f"Actions.Results:{RUN_BACKEND_ID}"), False), (runtime_token(f"Actions.Results:{RUN_BACKEND_ID}:{JOB_BACKEND_ID}:x"), False),
            (runtime_token("Actions.Results::x"), False), (runtime_token(payload={}), False),
            (runtime_token(payload={"scp": ["Actions.Results:a:b"]}), False), (runtime_token(payload={"exp": 1.5, "scp": "Actions.Results:a:b"}), False),
            ("x", False), ("a.b", False), ("", False), (None, False),
        ]
        ids = {"workflow_job_run_backend_id": JOB_BACKEND_ID, "workflow_run_backend_id": RUN_BACKEND_ID}
        with self.subTest("backend ids come from exactly one Actions.Results scope"):
            self.assertEqual(
                rig.outcomes("backendIds", [[token] for token, _ in tokens]),
                [("ok", ids) if valid else ("code", "publication_context") for _, valid in tokens],
            )

        rig.proof("transport_proof")
        with self.subTest("a valid handoff passes, and with no transport the first send refuses"):
            run = rig.run({"behaviour": "handoff"}, env=rig.env(GITHUB_RETENTION_DAYS="90"))
            self.assertNotSent(run, "publication_transport")
            handoff = cr.cap_strict_loads((rig.runner / "ci-capture" / "publication-handoff.json").read_bytes())
            close = run.close()
            self.assertEqual([record["kind"] for record in run.records], ["close"])
            self.assertEqual((close["handoff_id"], close["profile_sha256"]), (handoff["handoff_id"], handoff["profile_sha256"]))
            self.assertEqual(close["dispositions"], {"1": "not_sent", "2": "not_sent", "3": "not_sent", "4": "not_sent"})
            self.assertEqual(close["retention"], {"failure_code": None, "state": "not_checked"})
            self.assertEqual(run.entry("eof")["rest"], "")

        def at(*path, value):
            return {"op": "set", "path": list(path), "value": value}

        cases = [
            ("the frame names another handoff_id", {"frame_handoff_id": H0}),
            ("handoff_id is not the preimage's", {"post": [at("zip_length", value=23)]}),
            ("a profile_sha256 mismatch", {"mutations": [at("profile_sha256", value=H0)]}),
            ("an artifact_name of another run", {"mutations": [at("artifact_name", value="ci-capture-publication-proof-457")]}),
            ("a reader_branch other than the run's", {"mutations": [at("reader_branch", value=OTHER_BRANCH)]}),
            ("a reader_revision other than the run's", {"mutations": [at("reader_revision", value="6" * 40)]}),
            ("another repository_id", {"mutations": [at("repository_id", value="1")]}),
            ("another run_id", {"mutations": [at("run_id", value="457"), {"op": "name"}]}),
            ("another purpose", {"mutations": [
                at("purpose", value="fixture"), {"op": "append", "path": ["reservations"], "value": TWIRP_RESERVATION}, {"op": "name"},
            ]}),
            ("another T0", {"mutations": [
                at("clock", "t0_ns", value={"t0_plus": 1}), at("clock", "setup_end_ns", value={"t0_plus": 2}),
                at("clock", "term_ns", value={"t0_plus": 4785 * SECOND_NS + 1}), at("clock", "kill_ns", value={"t0_plus": 4800 * SECOND_NS + 1}),
            ]}),
            ("a passed deadline", {"mutations": [at("clock", "deadline_ns", value={"t0_plus": 2})]}),
            ("a missing reservation", {"mutations": [{"op": "delete", "path": ["reservations", 4]}]}),
            ("an unknown member", {"mutations": [at("github_token", value="x")]}),
            ("a missing member", {"mutations": [{"op": "delete", "path": ["secondary_refused"]}]}),
            ("a ZIP length mismatch", {"mutations": [at("zip_length", value=23)]}),
            ("a ZIP digest mismatch", {"mutations": [at("zip_sha256", value=H0)]}),
            ("a P2 reservation smaller than the ZIP", {"mutations": [at("reservations", 1, "max_request_bytes", value=21)]}),
            ("a zip_path outside RUNNER_TEMP", {"mutations": [at("zip_path", value="../chunk.zip")]}),
            ("a zip_path inside RUNNER_TEMP other than ci-capture/chunk.zip", {"mutations": [at("zip_path", value="ci-capture/other.zip")]}),
            ("a zip_path that is a dispatch reference", {"mutations": [at("zip_path", value=DISPATCH_REFERENCE)]}),
            ("a handoff file of mode 0644", {"mode": 0o644}),
            ("handoff bytes that are not RFC 8785", {"form": "pretty"}),
            ("a duplicate member inside the clock", {"form": "duplicate"}),
        ]
        for label, scenario in cases:
            with self.subTest(refused=label):
                run = rig.run(dict({"behaviour": "handoff"}, **scenario), transport=rig.answers())
                self.assertNotSent(run, "publication_handoff")
                close = run.close()
                self.assertEqual((close["handoff_id"], close["profile_sha256"]), (None, None))
                self.assertEqual(set(close["dispositions"].values()), {"not_sent"})
                self.assertEqual(run.entry("eof")["rest"], "")
        # A ZIP that the handoff names with its true length and SHA-256, but that the reader cannot read whole.
        stored = zip_of([("chunk/a.txt", b"capture", zipfile.ZIP_STORED)])
        two = zip_of([("chunk/a.txt", b"a", zipfile.ZIP_STORED), ("chunk/b.txt", b"b", zipfile.ZIP_STORED)])
        end = len(two) - 22
        unreadable = [
            ("a member of an unsupported compression method", zip_of([("chunk/a.txt", b"capture " * 64, zipfile.ZIP_BZIP2)])),
            ("a member with the encrypted flag", zip_with(stored, "flags", lambda flags: flags | 1)),
            ("a member whose CRC-32 is not its data's", zip_with(stored, "crc", lambda crc: crc ^ 1)),
            ("a central directory cut short before its end record", two[: end - 10] + two[end:]),
            ("members that expand one byte past 72 MiB", zip_of([("chunk/big.bin", bytes(ZIP_EXPANDED_MAX + 1), zipfile.ZIP_DEFLATED)])),
        ]
        for label, data in unreadable:
            with self.subTest(zip_refused=label):
                run = rig.run({"behaviour": "handoff", "zip_hex": data.hex()}, transport=rig.answers(zip_bytes=data))
                self.assertNotSent(run, "publication_zip")
                close = run.close()
                self.assertEqual((close["exit_reason"], set(close["dispositions"].values())), ("publication_zip", {"not_sent"}))
                self.assertEqual(run.entry("eof")["rest"], "")
        for label, env, reason in [
            ("a known retention maximum below 90 days", rig.env(GITHUB_RETENTION_DAYS="30"), "publication_retention"),
            ("a runtime token without an Actions.Results scope",
             rig.env(**{"ACTIONS_RUNTIME_TOKEN": runtime_token("Actions.GenericRead:x")}), "publication_context"),
            ("a runtime token with two Actions.Results scopes",
             rig.env(**{"ACTIONS_RUNTIME_TOKEN": runtime_token("Actions.Results:a:b Actions.Results:c:d")}), "publication_context"),
            ("no runtime token", rig.env(ACTIONS_RUNTIME_TOKEN=None), "publication_context"),
        ]:
            with self.subTest(refused=label):
                run = rig.run({"behaviour": "handoff"}, env=env, transport=rig.answers())
                self.assertNotSent(run, reason)
                self.assertEqual((run.entries, run.records), ([], []))
        default = rig.answers()
        with self.subTest("an answer whose headers and body together reach exactly its reserved response bytes is accepted"):
            run = rig.run({"behaviour": "handoff"}, transport=rig.answers(p1=dict(default["1"], response_bytes=65536)))
            self.assertEqual((run.returncode, run.exit), (0, "published"), run.stderr.decode(errors="replace"))
            end = [record for record in run.records if record["kind"] == "end"][0]
            self.assertEqual(end["response_header_bytes"] + end["response_body_bytes"], 65536)
        for label, answers, reason, sent, paid in [
            # P1's body alone fits its 65,536 reserved response bytes; with its headers it passes them.
            ("P1's headers and body pass its reserved response bytes", rig.answers(p1=dict(default["1"], response_bytes=65537)), "publication_response", [1], {"response": 65537}),
            ("P3 reports a request byte past its reserved request bytes", rig.answers(p3=dict(default["3"], request_bytes=65537)), "publication_transport", [1, 2, 3], {"request_bytes": 65537}),
            ("P2 uploads other than the ZIP's length", rig.answers(p2=dict(default["2"], request_bytes=len(PROOF_ZIP) - 1)), "publication_upload_incomplete", [1, 2], {"request_bytes": len(PROOF_ZIP) - 1}),
        ]:
            with self.subTest(observed=label):
                run = rig.run({"behaviour": "handoff"}, transport=answers)
                self.assertEqual((run.returncode, run.exit), (1, reason), run.stderr.decode(errors="replace"))
                self.assertEqual([call["publication_sequence"] for call in run.calls], sent)
                self.assertIsNone(run.entry("check"))
                self.assertEqual(run.entry("eof")["rest"], "")
                ends = [record for record in run.records if record["kind"] == "end"]
                self.assertEqual([record["publication_sequence"] for record in ends], sent)
                # The offending send keeps the counters the transport reported, unclamped.
                last = ends[-1]
                observed = {"response": last["response_header_bytes"] + last["response_body_bytes"], "request_bytes": last["request_bytes"]}
                self.assertEqual({name: observed[name] for name in paid}, paid)
                close = run.close()
                self.assertEqual(close["dispositions"], {str(n): "completed" if n in sent else "not_sent" for n in (1, 2, 3, 4)})
                self.assertEqual((close["exit_reason"], close["retention"]), (reason, {"failure_code": None, "state": "not_checked"}))

    def test_O57_publisher_secret_containment(self):
        cr = self.cr
        rig = self.rig()
        rig.proof("transport_proof")
        # Every name of the allowlist is set, so the Python process's environment is exactly the allowlist.
        env = rig.env(
            ACTIONS_CACHE_URL="https://cache.example.invalid/" + UNRELATED_SENTINEL,
            **{"ACTIONS_ID_TOKEN_REQUEST_TOKEN": UNRELATED_SENTINEL},
            GITHUB_ACTION="__run", GITHUB_WORKFLOW_SHA="7" * 40, GITHUB_RETENTION_DAYS="90",
        )
        proceed = rig.dir / "proceed"
        scans = {}

        def scan(label, pid):
            for part in ("environ", "cmdline"):
                scans[(label, part)] = Path(f"/proc/{pid}/{part}").read_bytes()

        def during(proc, log):
            scan("the proof-control reader", rig.wait_entry(log, "proof_control", proc)["pid"])
            Path(str(proceed) + ".pc").touch()
            start = rig.wait_entry(log, "start", proc)
            scan("the Python process", start["pid"])
            scan("its descendant", start["child"])
            proceed.touch()

        run = rig.run({"behaviour": "handoff", "proceed": str(proceed), "descendant": True}, env=env, transport=rig.answers(), during=during)
        self.assertEqual((run.returncode, run.exit), (0, "published"), run.stderr.decode(errors="replace"))
        self.assertEqual(len(scans), 6)
        for (label, part), data in scans.items():
            with self.subTest(scanned=label, part=part):
                for sentinel in SENTINELS:
                    self.assertNotIn(sentinel.encode(), data)
                if part == "environ":
                    names = {entry.split(b"=", 1)[0].decode() for entry in data.split(b"\0") if entry}
                    self.assertEqual(names, PYTHON_ENV | RECORDER_ENV)
                    self.assertEqual([name for name in names if name.startswith(("ACTIONS_", "INPUT_"))], [])
                    self.assertIn("CI_CAPTURE_LIFECYCLE", names)
        start = run.entry("start")
        with self.subTest("the job token reaches the Python process once, on its token pipe"):
            self.assertTrue(start["token_ok"])
            self.assertEqual(set(start["env"]), PYTHON_ENV | RECORDER_ENV)
            self.assertRegex(start["marker"], r"\A[0-9a-f]{32}\Z")
            self.assertEqual(run.entry("proof_control")["env"], start["env"])
        with self.subTest("no sentinel in a line, a frame, a record or a file the run wrote"):
            written = [run.stdout, run.stderr] + [path.read_bytes() for path in rig.runner.rglob("*") if path.is_file()]
            written += [path.read_bytes() for pattern in ("python-*.jsonl", "transport-*.jsonl") for path in rig.dir.glob(pattern)]
            self.assertGreater(len(written), 4)
            for data in written:
                for sentinel in SENTINELS:
                    self.assertNotIn(sentinel.encode(), data)
        handoff = cr.cap_strict_loads((rig.runner / "ci-capture" / "publication-handoff.json").read_bytes())
        name = handoff["artifact_name"]
        ids = {"workflow_run_backend_id": RUN_BACKEND_ID, "workflow_job_run_backend_id": JOB_BACKEND_ID}
        bodies = [
            dict(ids, name=name, expires_at=handoff["requested_expires_at"], version=7, mime_type="application/zip"),
            None,
            dict(ids, name=name, size=str(len(PROOF_ZIP)), hash=cr.cap_h(PROOF_ZIP)),
            dict(ids, name_filter=name, id_filter="789"),
        ]
        methods = ["CreateArtifact", None, "FinalizeArtifact", "ListArtifacts"]
        with self.subTest("P1 to P4 are the pinned messages: the bearer only to the results origin, the signed URL only to P2"):
            self.assertEqual([call["publication_sequence"] for call in run.calls], [1, 2, 3, 4])
            for call, body, method in zip(run.calls, bodies, methods):
                self.assertEqual(call["protocol"], "https:")
                if body is None:
                    self.assertEqual((call["method"], call["results_origin"], call["host"], call["query"]), ("PUT", False, "blob.example.invalid", True))
                    self.assertEqual(call["headers"], {
                        "x-ms-blob-type": "BlockBlob", "x-ms-version": "2026-02-06", "Content-Type": "application/zip",
                        "Content-Length": str(len(PROOF_ZIP)),
                    })
                    self.assertEqual((call["authorization"], call["body_sha256"]), ("absent", hashlib.sha256(PROOF_ZIP).hexdigest()))
                else:
                    self.assertEqual((call["method"], call["results_origin"], call["path"], call["query"]), ("POST", True, TWIRP_PREFIX + method, False))
                    self.assertEqual((call["headers"], call["authorization"]), ({"Content-Type": "application/json"}, "bearer"))
                    self.assertEqual(call["body"], json.dumps(body, separators=(",", ":")))
            self.assertEqual(json.loads(run.entry("check")["frame"]), {
                "artifact_id": "789", "handoff_id": handoff["handoff_id"], "schema_version": 1, "type": "retention_check",
            })
        for label, url in [
            ("a signed URL over http:", f"http://blob.example.invalid/c?sig={SIGNED_SENTINEL}"),
            ("a signed URL on the results origin", f"https://{RESULTS_HOST}/c?sig={SIGNED_SENTINEL}"),
            ("a signed URL on api.github.com", f"https://api.github.com/c?sig={SIGNED_SENTINEL}"),
        ]:
            with self.subTest(refused=label):
                answers = rig.answers(p1={"status": 200, "body": {"ok": True, "signed_upload_url": url}})
                run = rig.run({"behaviour": "handoff"}, transport=answers)
                self.assertEqual((run.returncode, run.exit), (1, "publication_response"))
                self.assertEqual([call["publication_sequence"] for call in run.calls], [1])
                self.assertEqual(run.close()["dispositions"], {"1": "completed", "2": "not_sent", "3": "not_sent", "4": "not_sent"})
                self.assertIsNone(run.entry("check"))
                for sentinel in SENTINELS:
                    self.assertNotIn(sentinel.encode(), run.stdout + run.stderr)
        with self.subTest("an http: results URL refuses before any Python start or send"):
            run = rig.run({"behaviour": "handoff"}, env=rig.env(ACTIONS_RESULTS_URL="http://results.example.invalid/"), transport=rig.answers())
            self.assertNotSent(run, "publication_context")
            self.assertEqual(run.entries, [])
        # The exact value of each credential the run holds, in the ZIP that the handoff names with its
        # true length and SHA-256: the token input, the runtime token and the ID token request token.
        held = [("the job token", JOB_TOKEN), ("the runtime token", runtime_token()), ("the ID token request token", UNRELATED_SENTINEL)]
        planted = []
        for name, value in held:
            for kind, compression in (("stored", zipfile.ZIP_STORED), ("deflated", zipfile.ZIP_DEFLATED)):
                data = zip_of([(name, body, zipfile.ZIP_STORED) for name, body in proof_members()[:1]]
                              + [("capture-proof/payload-0.bin", f"before {value} after".encode(), compression)])
                planted.append((f"{name} in a {kind} member", value, kind == "deflated", data))
        planted += [
            ("the job token in a member name", JOB_TOKEN, False, zip_of([
                ("capture-proof/label.json", b'{"label":"synthetic"}', zipfile.ZIP_STORED),
                (f"capture-proof/{JOB_TOKEN}.bin", b"x", zipfile.ZIP_STORED),
            ])),
            ("the job token in the ZIP comment", JOB_TOKEN, False,
             zip_of([(name, body, zipfile.ZIP_STORED) for name, body in proof_members()], comment=JOB_TOKEN.encode())),
        ]
        for label, value, deflated, data in planted:
            with self.subTest(credential_refused=label):
                # Only the member's uncompressed bytes hold a deflated value; the ZIP's own bytes do not.
                self.assertEqual(value.encode() in data, not deflated)
                run = rig.run({"behaviour": "handoff", "zip_hex": data.hex()}, env=env, transport=rig.answers(zip_bytes=data))
                self.assertNotSent(run, "publication_zip")
                close = run.close()
                self.assertEqual((close["exit_reason"], set(close["dispositions"].values())), ("publication_zip", {"not_sent"}))
                for sentinel in SENTINELS:
                    self.assertNotIn(sentinel.encode(), run.stdout + run.stderr)
        valid = zip_of([("capture-proof/label.json", b'{"a":1}', zipfile.ZIP_STORED), ("capture-proof/payload-0.bin", b"capture " * 512, zipfile.ZIP_DEFLATED)])
        with self.subTest("a ZIP of stored and deflated members that holds no credential publishes"):
            run = rig.run({"behaviour": "handoff", "zip_hex": valid.hex()}, env=env, transport=rig.answers(zip_bytes=valid))
            self.assertEqual((run.returncode, run.exit), (0, "published"), run.stderr.decode(errors="replace"))
            upload = run.calls[1]
            self.assertEqual((upload["publication_sequence"], upload["body_sha256"]), (2, hashlib.sha256(valid).hexdigest()))
        with self.subTest("the same bytes as the ID token request token's case publish from a run that holds no such token"):
            data = {label: data for label, _, _, data in planted}["the ID token request token in a deflated member"]
            run = rig.run({"behaviour": "handoff", "zip_hex": data.hex()}, transport=rig.answers(zip_bytes=data))
            self.assertEqual((run.returncode, run.exit), (0, "published"), run.stderr.decode(errors="replace"))

    def test_O59_retention_frames_closed_and_nullable(self):
        cr = self.cr
        lines = golden_lines("frames.jsonl")
        self.assertEqual(len(lines), 9)
        handoff_id = golden_json("json")["handoff_id"]

        for index, line in enumerate(lines):
            with self.subTest(golden_frame=index):
                self.assertLessEqual(len(line), 1024)
                frame = cr.cap_decode_frame(line)
                self.assertEqual(frame, json.loads(line))
                self.assertEqual(cr.cap_encode_frame(frame), line)
        members = {
            "handoff_ready": {"schema_version", "type", "handoff_id"},
            "no_handoff": {"schema_version", "type", "stop_reason"},
            "retention_check": {"schema_version", "type", "handoff_id", "artifact_id"},
            "retention_result": {"schema_version", "type", "handoff_id", "artifact_id", "state", "expires_at", "failure_code"},
        }
        for line in lines[:4]:
            frame = json.loads(line)
            with self.subTest(exact_members=frame["type"]):
                self.assertEqual(set(frame), members[frame["type"]])
            for name in frame:
                with self.subTest(frame=frame["type"], missing=name):
                    short = {k: v for k, v in frame.items() if k != name}
                    self.assertRefused("publication_frame", cr.cap_encode_frame, short)
                    self.assertRefused("publication_frame", cr.cap_decode_frame, canonical(short) + b"\n")
            with self.subTest(frame=frame["type"], unknown="token"):
                extra = dict(frame, token="x")
                self.assertRefused("publication_frame", cr.cap_encode_frame, extra)
                self.assertRefused("publication_frame", cr.cap_decode_frame, canonical(extra) + b"\n")
            with self.subTest(frame=frame["type"], schema_version=2):
                self.assertRefused("publication_frame", cr.cap_decode_frame, canonical(dict(frame, schema_version=2)) + b"\n")
            with self.subTest(frame=frame["type"], schema_version="1"):
                self.assertRefused("publication_frame", cr.cap_decode_frame, canonical(dict(frame, schema_version="1")) + b"\n")

        check = json.loads(lines[2])
        for label, frame in [
            ("an unknown type", {"schema_version": 1, "type": "retention_probe", "handoff_id": handoff_id}),
            ("handoff_ready with a bare digest", {"schema_version": 1, "type": "handoff_ready", "handoff_id": handoff_id[7:]}),
            ("no_handoff with an unknown stop reason", {"schema_version": 1, "type": "no_handoff", "stop_reason": "crashed"}),
            ("artifact_id an integer", dict(check, artifact_id=789)),
            ("artifact_id zero", dict(check, artifact_id="0")),
            ("artifact_id with a leading zero", dict(check, artifact_id="0789")),
            ("a frame that is not an object", [check]),
        ]:
            with self.subTest(refused=label):
                self.assertRefused("publication_frame", cr.cap_encode_frame, frame)
                self.assertRefused("publication_frame", cr.cap_decode_frame, canonical(frame) + b"\n")

        states = ["verified", "provisional", "rejected", "pending"]
        expiries = ["2027-03-09T09:00:00Z", None, "2027-03-09T09:00:00.5Z", "2027-02-30T09:00:00Z", 1]
        codes = [None, "not_admitted", "secondary_refused", "retention_unavailable", "metadata_invalid", "retention_short", "timeout"]
        valid = {
            ("verified", 0, None),
            ("provisional", 1, "not_admitted"),
            ("provisional", 1, "secondary_refused"),
            ("provisional", 1, "retention_unavailable"),
            ("rejected", 1, "metadata_invalid"),
            ("rejected", 0, "retention_short"),
        }
        result = json.loads(lines[3])
        for state, expiry_index, code in itertools.product(states, range(len(expiries)), codes):
            frame = dict(result, state=state, expires_at=expiries[expiry_index], failure_code=code)
            with self.subTest(state=state, expires_at=expiries[expiry_index], failure_code=code):
                if (state, expiry_index, code) in valid:
                    encoded = cr.cap_encode_frame(frame)
                    self.assertEqual(cr.cap_decode_frame(encoded), frame)
                else:
                    self.assertRefused("publication_frame", cr.cap_encode_frame, frame)
                    self.assertRefused("publication_frame", cr.cap_decode_frame, canonical(frame) + b"\n")

        base = len(canonical(dict(check, artifact_id="1")) + b"\n")
        at_bound = dict(check, artifact_id="1" * (1024 - base + 1))
        over_bound = dict(check, artifact_id="1" * (1024 - base + 2))
        with self.subTest("a frame of exactly 1,024 bytes"):
            self.assertEqual(len(cr.cap_encode_frame(at_bound)), 1024)
            self.assertEqual(cr.cap_decode_frame(canonical(at_bound) + b"\n"), at_bound)
        with self.subTest("a frame of 1,025 bytes"):
            self.assertRefused("publication_frame", cr.cap_encode_frame, over_bound)
            self.assertRefused("publication_frame", cr.cap_decode_frame, canonical(over_bound) + b"\n")
        for label, line in [
            ("no newline", lines[2][:-1]),
            ("two frames on one line", lines[2][:-1] + lines[0]),
            ("a newline inside", lines[2][:-2] + b"\n}\n"),
            ("a duplicate member", lines[2].replace(b'"schema_version":1', b'"schema_version":1,"schema_version":1')),
            ("a byte order mark", b"\xef\xbb\xbf" + lines[2]),
            ("invalid UTF-8", lines[1].replace(b"recovery_incomplete", b"recovery_incomplete\xff")),
            ("a lone surrogate", lines[1].replace(b"recovery_incomplete", b"\\ud800")),
            ("a float schema_version", lines[2].replace(b'"schema_version":1', b'"schema_version":1.0')),
            ("an exponent schema_version", lines[2].replace(b'"schema_version":1', b'"schema_version":1e0')),
            ("NaN", lines[2].replace(b'"schema_version":1', b'"schema_version":NaN')),
            ("trailing data", lines[2][:-1] + b" x\n"),
            ("not JSON", b"retention_check\n"),
            ("an empty line", b"\n"),
            ("a str line", lines[2].decode()),
        ]:
            with self.subTest(decode_refused=label):
                self.assertRefused("publication_frame", cr.cap_decode_frame, line)

        for label, data in [
            ("a nested duplicate member", b'{"a":{"b":1,"b":2}}'),
            ("a duplicate member inside an array", b'[{"a":1,"a":1}]'),
            ("a byte order mark", b'\xef\xbb\xbf{"a":1}'),
            ("a str byte order mark", '\ufeff{"a":1}'),
            ("invalid UTF-8", b'{"a":"\xc3"}'),
            ("an encoded surrogate", b'{"a":"\xed\xa0\x80"}'),
            ("an escaped lone surrogate", b'{"a":"\\udc00"}'),
            ("a lone surrogate in a str", '{"a":"\ud800"}'),
            ("a lone surrogate key", b'{"\\ud800":1}'),
            ("NaN", b"NaN"),
            ("Infinity", b'{"a":Infinity}'),
            ("-Infinity", b"[-Infinity]"),
            ("a fraction", b"[0.5]"),
            ("an exponent", b"[1E3]"),
            ("trailing data", b'{"a":1}{}'),
            ("trailing text", b'{"a":1} x'),
            ("an integer of 5,000 digits", b"[" + b"1" * 5000 + b"]"),
            ("not text", 5),
        ]:
            with self.subTest(strict_loads_refused=label):
                self.assertRefused("json_invalid", cr.cap_strict_loads, data)
        with self.subTest("the strict reader keeps a valid surrogate pair and exact integers"):
            self.assertEqual(cr.cap_strict_loads(b'{"a":"\\ud83d\\ude00","b":9007199254740993}'), {"a": "\U0001f600", "b": 9007199254740993})

        with self.subTest("one execution: handoff_ready, the check, one result"):
            channel, writer, node_reader = self.frame_pipes(lines[2])
            channel.send_handoff_ready(handoff_id)
            self.assertEqual(channel.receive_check(), check)
            channel.send_result("verified", "2027-03-09T09:00:00Z", None)
            self.assertIsNone(channel.receive_check())
            self.assertRefused("publication_frame", channel.send_result, "verified", "2027-03-09T09:00:00Z", None)
            self.assertEqual(self.sent_to_node(writer, node_reader), lines[0] + lines[3])
        for index in range(4, 9):
            expected = json.loads(lines[index])
            with self.subTest(result_frame=index):
                channel, writer, node_reader = self.frame_pipes(lines[2])
                channel.send_handoff_ready(handoff_id)
                channel.receive_check()
                channel.send_result(expected["state"], expected["expires_at"], expected["failure_code"])
                self.assertEqual(self.sent_to_node(writer, node_reader), lines[0] + lines[index])
        with self.subTest("no_handoff, then nothing else"):
            channel, writer, node_reader = self.frame_pipes(lines[2])
            channel.send_no_handoff("recovery_incomplete")
            self.assertRefused("publication_frame", channel.send_handoff_ready, handoff_id)
            self.assertRefused("publication_frame", channel.send_no_handoff, "recovery_incomplete")
            self.assertRefused("publication_frame", channel.receive_check)
            self.assertEqual(self.sent_to_node(writer, node_reader), lines[1])
        with self.subTest("a second handoff_ready and a no_handoff after handoff_ready"):
            channel, writer, node_reader = self.frame_pipes()
            channel.send_handoff_ready(handoff_id)
            self.assertRefused("publication_frame", channel.send_handoff_ready, handoff_id)
            self.assertRefused("publication_frame", channel.send_no_handoff, "recovery_incomplete")
            self.assertEqual(self.sent_to_node(writer, node_reader), lines[0])
        with self.subTest("an invalid handoff_ready sends nothing and binds nothing"):
            channel, writer, node_reader = self.frame_pipes()
            self.assertRefused("publication_frame", channel.send_handoff_ready, handoff_id[7:])
            channel.send_handoff_ready(handoff_id)
            self.assertEqual(self.sent_to_node(writer, node_reader), lines[0])
        with self.subTest("a check before any handoff_ready"):
            channel, _, _ = self.frame_pipes(lines[2])
            self.assertRefused("publication_frame", channel.receive_check)
        with self.subTest("a second check"):
            channel, _, _ = self.frame_pipes(lines[2] + lines[2])
            channel.send_handoff_ready(handoff_id)
            channel.receive_check()
            self.assertRefused("publication_frame", channel.receive_check)
        with self.subTest("a check bound to another handoff"):
            channel, _, _ = self.frame_pipes(canonical(dict(check, handoff_id=H0)) + b"\n")
            channel.send_handoff_ready(handoff_id)
            self.assertRefused("publication_frame", channel.receive_check)
        for index in (0, 1, 3):
            with self.subTest(frame_python_never_receives=json.loads(lines[index])["type"]):
                channel, _, _ = self.frame_pipes(lines[index])
                channel.send_handoff_ready(handoff_id)
                self.assertRefused("publication_frame", channel.receive_check)
        for label, data in [
            ("an oversized line", b"{" + b" " * 2000 + b"}\n"),
            ("a check of 1,025 bytes", canonical(dict(over_bound, handoff_id=handoff_id)) + b"\n"),
            ("a malformed line", b"not json\n"),
            ("a duplicate member", lines[2].replace(b'"schema_version":1', b'"schema_version":1,"schema_version":1')),
            ("no newline at the end of the pipe", lines[2][:-1]),
        ]:
            with self.subTest(pipe_refused=label):
                channel, _, _ = self.frame_pipes(data)
                channel.send_handoff_ready(handoff_id)
                self.assertRefused("publication_frame", channel.receive_check)
                self.assertRefused("publication_frame", channel.receive_check)
        with self.subTest("the pipe ends without a check"):
            channel, writer, node_reader = self.frame_pipes()
            channel.send_handoff_ready(handoff_id)
            self.assertIsNone(channel.receive_check())
            self.assertRefused("publication_frame", channel.send_result, "provisional", None, "not_admitted")
            self.assertEqual(self.sent_to_node(writer, node_reader), lines[0])
        with self.subTest("a result outside the matrix sends nothing"):
            channel, writer, node_reader = self.frame_pipes(lines[2])
            channel.send_handoff_ready(handoff_id)
            channel.receive_check()
            self.assertRefused("publication_frame", channel.send_result, "verified", None, None)
            channel.send_result("provisional", None, "retention_unavailable")
            self.assertEqual(self.sent_to_node(writer, node_reader), lines[0] + lines[6])
        self.node_half_O59()

    def assertSameOutcome(self, node, python):
        """A Node outcome agrees with Python's: both accept, or both refuse with one code."""
        self.assertEqual(node[0], python[0])
        if python[0] == "code":
            self.assertEqual(node, python)

    def node_half_O59(self):
        """Node's frame codec agrees with Python's, and each bad frame stops a real run with publication_frame."""
        cr = self.cr
        rig = self.rig()
        lines = golden_lines("frames.jsonl")
        with self.subTest("Node decodes and encodes every golden frame to the same bytes"):
            self.assertEqual(rig.outcomes("decodeFrame", [[b64(line)] for line in lines]), [("ok", json.loads(line)) for line in lines])
            self.assertEqual(rig.outcomes("encodeFrame", [[json.loads(line)] for line in lines]), [("ok", b64(line)) for line in lines])
        check = json.loads(lines[2])
        base = len(canonical(dict(check, artifact_id="1")) + b"\n")
        variants = [
            ("a frame of 1,024 bytes", canonical(dict(check, artifact_id="1" * (1024 - base + 1))) + b"\n"),
            ("a frame of 1,025 bytes", canonical(dict(check, artifact_id="1" * (1024 - base + 2))) + b"\n"),
            ("no newline", lines[2][:-1]),
            ("two frames on one line", lines[2][:-1] + lines[0]),
            ("a newline inside", lines[2][:-2] + b"\n}\n"),
            ("a duplicate member", lines[2].replace(b'"schema_version":1', b'"schema_version":1,"schema_version":1')),
            ("a byte order mark", b"\xef\xbb\xbf" + lines[2]),
            ("invalid UTF-8", lines[1].replace(b"recovery_incomplete", b"recovery_incomplete\xff")),
            ("a lone surrogate", lines[1].replace(b"recovery_incomplete", b"\\ud800")),
            ("a float schema_version", lines[2].replace(b'"schema_version":1', b'"schema_version":1.0')),
            ("an exponent schema_version", lines[2].replace(b'"schema_version":1', b'"schema_version":1e0')),
            ("NaN", lines[2].replace(b'"schema_version":1', b'"schema_version":NaN')),
            ("trailing data", lines[2][:-1] + b" x\n"),
            ("not JSON", b"retention_check\n"),
            ("an empty line", b"\n"),
        ]
        for index in (0, 1, 2, 3, 4, 7, 8):
            for label, variant in shape_variants(json.loads(lines[index])):
                variants.append((f"golden frame {index}: {label}", canonical(variant) + b"\n"))
        for (label, data), outcome in zip(variants, rig.outcomes("decodeFrame", [[b64(data)] for _, data in variants])):
            with self.subTest(frame=label):
                self.assertSameOutcome(outcome, python_outcome(cr, cr.cap_decode_frame, data))
        strict = [
            b'{"a":{"b":1,"b":2}}', b'[{"a":1,"a":1}]', b'{"a":[{"b":{"c":1,"c":1}}]}', b'{"a":1,"b":{"x":[1,{"y":2,"y":3}]}}',
            b'\xef\xbb\xbf{"a":1}', b'{"a":"\xc3"}', b'{"a":"\xed\xa0\x80"}', b'{"a":"\\udc00"}', b'{"\\ud800":1}', b"NaN",
            b'{"a":Infinity}', b"[-Infinity]", b"[0.5]", b"[1E3]", b'{"a":1}{}', b'{"a":1} x', b"[" + b"1" * 5000 + b"]", b"",
            b"[01]", b"[1,]", b'{"a":1,}', b"'a'", b'{"a"}', b'["\x01"]', b"[-]", b"tru", b'{"a":"\\x"}',
            b'{"a":"\\ud83d\\ude00","b":[true,false,null],"c":-0}', b' {"a" : [ 1 , 2 ] }\n',
        ]
        for data, outcome in zip(strict, rig.outcomes("strictParse", [[b64(data)] for data in strict])):
            with self.subTest(strict=data[:40]):
                self.assertSameOutcome(outcome, python_outcome(cr, cr.cap_strict_loads, data))
        with self.subTest("Node refuses an integer beyond 2^53 - 1, which no closed shape holds, and nesting past its bound"):
            self.assertEqual(
                rig.outcomes("strictParse", [[b64(b'{"b":9007199254740993}')], [b64(b"[" * 65 + b"]" * 65)], [b64(b"[" * 64 + b"]" * 64)]]),
                [("code", "json_invalid"), ("code", "json_invalid"), ("ok", json.loads(b"[" * 64 + b"]" * 64))],
            )

        rig.proof("transport_proof")
        verified = {"state": "verified", "expires_at": "requested", "failure_code": None}
        for label, reply, expected in [
            ("verified", verified, (0, "published")),
            ("provisional", {"state": "provisional", "expires_at": None, "failure_code": "retention_unavailable"}, (0, "published")),
            ("rejected", {"state": "rejected", "expires_at": None, "failure_code": "metadata_invalid"}, (1, "publication_retention_rejected")),
        ]:
            with self.subTest(result=label):
                run = rig.run({"behaviour": "handoff", "reply": reply}, transport=rig.answers())
                self.assertEqual((run.returncode, run.exit), expected, run.stderr.decode(errors="replace"))
                self.assertEqual([call["publication_sequence"] for call in run.calls], [1, 2, 3, 4])
                self.assertEqual(run.close()["retention"], {"failure_code": reply["failure_code"], "state": reply["state"]})
                self.assertIsNotNone(run.entry("check"))
        for label, scenario in [
            ("a Python death after P4", {"reply": "die"}),
            ("no result before the publication deadline", {"reply": "silent", "deadline_s": 4}),
            ("no result before the deadline, and Node's TERM ends the Python process with status 143", {"reply": "silent", "term_exit": 143, "deadline_s": 4}),
        ]:
            with self.subTest(no_reply=label):
                run = rig.run(dict({"behaviour": "handoff"}, **scenario), transport=rig.answers())
                self.assertEqual((run.returncode, run.exit), (0, "published"), run.stderr.decode(errors="replace"))
                self.assertEqual(run.close()["retention"], {"failure_code": None, "state": "no_reply"})
                self.assertIsNotNone(run.entry("check"))
        no_reply = {"failure_code": None, "state": "no_reply"}
        provisional = {"state": "provisional", "expires_at": None, "failure_code": "not_admitted"}
        rejected = {"state": "rejected", "expires_at": None, "failure_code": "metadata_invalid"}
        for label, scenario, reason, retention in [
            ("verified, then exit status 7", {"status": 7}, "capture_process_failed", {"failure_code": None, "state": "verified"}),
            ("provisional, then exit status 7", {"reply": provisional, "status": 7}, "capture_process_failed", {"failure_code": "not_admitted", "state": "provisional"}),
            ("no result: the pipe ends and the status is 7", {"reply": "exit", "status": 7}, "capture_process_failed", no_reply),
            # A child holds the frame pipe open, so Node waits to the deadline; its TERM then finds
            # no Python process to reach, and the status 7 is the process's own.
            ("no result: exit status 7 before the deadline's TERM", {"reply": "orphan_exit", "status": 7, "deadline_s": 4}, "capture_process_failed", no_reply),
            ("rejected, then exit status 7", {"reply": rejected, "status": 7}, "publication_retention_rejected", {"failure_code": "metadata_invalid", "state": "rejected"}),
        ]:
            with self.subTest(after_publication=label):
                run = rig.run(dict({"behaviour": "handoff"}, **scenario), transport=rig.answers())
                self.assertEqual((run.returncode, run.exit), (1, reason), run.stderr.decode(errors="replace"))
                self.assertEqual([call["publication_sequence"] for call in run.calls], [1, 2, 3, 4])
                self.assertIsNotNone(run.entry("check"))
                close = run.close()
                self.assertEqual((close["exit_reason"], close["retention"]), (reason, retention))
                self.assertEqual(close["dispositions"], {"1": "completed", "2": "completed", "3": "completed", "4": "completed"})
        short = {"state": "rejected", "failure_code": "retention_short"}
        for label, reply, reason, retention in [
            ("verified one second before the requested expiry", dict(verified, expires_at={"requested_plus": -1}), "publication_frame", no_reply),
            ("retention_short at the requested expiry", dict(short, expires_at="requested"), "publication_frame", no_reply),
            ("retention_short one second after the requested expiry", dict(short, expires_at={"requested_plus": 1}), "publication_frame", no_reply),
            ("verified one second after the requested expiry", dict(verified, expires_at={"requested_plus": 1}), "published", {"failure_code": None, "state": "verified"}),
            ("retention_short one second before the requested expiry", dict(short, expires_at={"requested_plus": -1}), "publication_retention_rejected", {"failure_code": "retention_short", "state": "rejected"}),
        ]:
            with self.subTest(expiry=label):
                run = rig.run({"behaviour": "handoff", "reply": reply}, transport=rig.answers())
                self.assertEqual((run.returncode, run.exit), (0 if reason == "published" else 1, reason), run.stderr.decode(errors="replace"))
                self.assertIsNotNone(run.entry("check"))
                close = run.close()
                self.assertEqual((close["exit_reason"], close["retention"]), (reason, retention))
        with self.subTest("no retention check follows a P1 to P4 failure"):
            run = rig.run({"behaviour": "handoff"}, transport=rig.answers(p3={"status": 500, "body": {"msg": "x"}}))
            self.assertEqual((run.returncode, run.exit), (1, "publication_refused"))
            self.assertEqual([call["publication_sequence"] for call in run.calls], [1, 2, 3])
            self.assertIsNone(run.entry("check"))
            self.assertEqual(run.entry("eof")["rest"], "")
            close = run.close()
            self.assertEqual(close["dispositions"], {"1": "completed", "2": "completed", "3": "completed", "4": "not_sent"})
            self.assertEqual(close["retention"], {"failure_code": None, "state": "not_checked"})
        probe = canonical({"handoff_id": H0, "schema_version": 1, "type": "retention_probe"}).decode() + "\n"
        for label, scenario in [
            ("a malformed first frame", {"behaviour": "raw", "raw": "not json\n"}),
            ("a duplicate member", {"behaviour": "raw", "raw": lines[0].decode().replace('"schema_version":1', '"schema_version":1,"schema_version":1')}),
            ("an unknown frame type", {"behaviour": "raw", "raw": probe}),
            ("a frame Node never receives", {"behaviour": "raw", "raw": lines[2].decode()}),
            ("an oversized line", {"behaviour": "raw", "raw": "{" + " " * 2000}),
            ("a line cut by the end of the pipe", {"behaviour": "raw", "raw": lines[1].decode()[:-1], "then": "exit"}),
            ("a result before any check", {"behaviour": "handoff", "after_ready": lines[3].decode()}),
            ("a second handoff_ready", {"behaviour": "handoff", "after_ready": lines[0].decode()}),
            ("a frame after no_handoff", {"behaviour": "no_handoff", "raw": lines[1].decode()}),
            ("a result bound to another handoff", {"behaviour": "handoff", "reply": dict(verified, handoff_id=H0)}),
            ("a result bound to another artifact", {"behaviour": "handoff", "reply": dict(verified, artifact_id="790")}),
            ("a second result", {"behaviour": "handoff", "replies": 2}),
        ]:
            with self.subTest(frame_refused=label):
                run = rig.run(scenario, transport=rig.answers())
                self.assertEqual((run.returncode, run.exit), (1, "publication_frame"), run.stderr.decode(errors="replace"))
                self.assertEqual(run.close()["exit_reason"], "publication_frame")
                if scenario["behaviour"] != "handoff" or "after_ready" in scenario:
                    self.assertIsNone(run.entry("check"))

    def test_O60_publication_records_sequence_and_grouping(self):
        cr = self.cr
        lines = golden_lines("records.jsonl")
        self.assertEqual(len(lines), 7)
        records = self.records()

        for index, line in enumerate(lines):
            with self.subTest(golden_record=index):
                tagged = RECORD_TAG + line
                self.assertLessEqual(len(tagged), 4096)
                record = cr.cap_parse_record_line(tagged)
                self.assertEqual(record, records[index])
                cr.cap_check_record(cr.cap_strict_loads(line))
                self.assertEqual(cr.cap_record_line(record), tagged)
                self.assertEqual(cr.cap_jcs(record) + b"\n", line)
        with self.subTest("the handoff record holds the handoff file"):
            self.assertEqual(cr.cap_jcs(records[0]["handoff"]), golden_bytes("json"))
            self.assertEqual(records[0]["handoff_id"], records[0]["handoff"]["handoff_id"])
            self.assertEqual(records[0]["profile_sha256"], records[0]["handoff"]["profile_sha256"])

        p6_start = dict(records[1], purpose="fixture", publication_sequence=6, op="twirp_error", route_template=ROUTE_TEMPLATES[6])
        for label, record in [
            ("P5 start from python", self.p5_start()),
            ("fixture's sixth send from node", p6_start),
            ("fixture close with its sixth disposition", self.fixture_close()),
            ("an end with a rate", dict(records[2], rate={"limit": 5000, "remaining": 4999, "reset": 1765270800, "resource": "core", "used": 1})),
            ("a close of an execution with no handoff", dict(records[6], handoff_id=None, profile_sha256=None)),
            ("not_sent with no handoff", dict(records[5], reason="no_handoff", handoff_id=None, profile_sha256=None)),
        ]:
            with self.subTest(valid=label):
                self.assertIs(cr.cap_check_record(record), record)
                self.assertEqual(cr.cap_parse_record_line(cr.cap_record_line(record)), record)
        for reason in ("secondary_refused", "not_admitted", "stale_observation", "no_reservation", "no_check", "no_handoff"):
            with self.subTest(not_sent_reason=reason):
                cr.cap_check_record(dict(records[5], reason=reason))
        for reason in ("timeout", "transport", "truncated", "terminated"):
            with self.subTest(uncertain_reason=reason):
                cr.cap_check_record(dict(records[4], reason=reason))
        for state, code in [
            ("verified", None),
            ("provisional", "not_admitted"),
            ("provisional", "secondary_refused"),
            ("provisional", "retention_unavailable"),
            ("rejected", "metadata_invalid"),
            ("rejected", "retention_short"),
            ("no_reply", None),
            ("not_checked", None),
        ]:
            with self.subTest(close_retention=(state, code)):
                cr.cap_check_record(dict(records[6], retention={"failure_code": code, "state": state}))
        for reason in cr.CAP_CLOSE_EXIT_REASONS:
            with self.subTest(exit_reason=reason):
                cr.cap_check_record(dict(records[6], exit_reason=reason))
        with self.subTest("successful close reasons are explicit"):
            self.assertIn("published", cr.CAP_CLOSE_EXIT_REASONS)
            self.assertIn("no_handoff", cr.CAP_CLOSE_EXIT_REASONS)
            self.assertEqual(len(cr.CAP_CLOSE_EXIT_REASONS), 17)
        closed, outside = self.route_templates()
        for record in closed:
            with self.subTest(route_template=record["publication_sequence"]):
                self.assertIs(cr.cap_check_record(record), record)
                self.assertEqual(cr.cap_parse_record_line(cr.cap_record_line(record)), record)
        for record in outside:
            with self.subTest(route_template_refused=(record["publication_sequence"], record["route_template"])):
                self.assertRefused("record_invalid", cr.cap_check_record, record)
                self.assertRefused("record_invalid", cr.cap_record_line, record)

        def dispositions(**changes):
            value = dict(records[6]["dispositions"], **changes)
            return {key: item for key, item in value.items() if item is not None}

        refusals = [
            ("handoff with a publication_sequence", dict(records[0], publication_sequence=1)),
            ("handoff with an op", dict(records[0], op="create")),
            ("close with a publication_sequence", dict(records[6], publication_sequence=5)),
            ("close with an op", dict(records[6], op="retention")),
            ("close with both", dict(records[6], publication_sequence=1, op="create")),
            ("not_sent with a null publication_sequence", dict(records[5], publication_sequence=None)),
            ("not_sent with a null op", dict(records[5], op=None)),
            ("not_sent for P1", dict(records[5], publication_sequence=1, op="create")),
            ("not_sent with the op of another send", dict(records[5], op="confirm")),
            ("start with a null publication_sequence", dict(records[1], publication_sequence=None)),
            ("start with a null op", dict(records[1], op=None)),
            ("start with both null", dict(records[1], publication_sequence=None, op=None)),
            ("end with a null publication_sequence", dict(records[2], publication_sequence=None)),
            ("end with a null op", dict(records[2], op=None)),
            ("uncertain with a null publication_sequence", dict(records[4], publication_sequence=None)),
            ("uncertain with a null op", dict(records[4], op=None)),
            ("start with the op of another send", dict(records[1], op="upload")),
            ("a sixth send outside fixture", dict(records[1], publication_sequence=6, op="twirp_error")),
            ("publication_sequence 0", dict(records[1], publication_sequence=0)),
            ("publication_sequence 7", dict(records[1], publication_sequence=7)),
            ("publication_sequence a string", dict(records[1], publication_sequence="1")),
            ("handoff from node", dict(records[0], writer="node")),
            ("not_sent from node", dict(records[5], writer="node")),
            ("close from python", dict(records[6], writer="python")),
            ("P1 start from python", dict(records[1], writer="python")),
            ("P1 end from python", dict(records[2], writer="python")),
            ("P5 start from node", dict(self.p5_start(), writer="node")),
            ("a watchdog writer", dict(records[1], writer="watchdog")),
            ("schema_version 2", dict(records[1], schema_version=2)),
            ("an unknown kind", dict(records[1], kind="retry")),
            ("an unknown purpose", dict(records[1], purpose="capture_chunk")),
            ("run_id an integer", dict(records[1], run_id=456)),
            ("run_attempt 2", dict(records[1], run_attempt=2)),
            ("handoff_id not H", dict(records[1], handoff_id="6da724b0")),
            ("profile_sha256 without handoff_id", dict(records[1], handoff_id=None)),
            ("handoff_id without profile_sha256", dict(records[1], profile_sha256=None)),
            ("start on the wrong host", dict(records[1], host_class="storage")),
            ("start with the wrong method", dict(records[1], method="PUT")),
            ("start with an empty route_template", dict(records[1], route_template="")),
            ("start with a core unit on P1", dict(records[1], reservation=dict(records[1]["reservation"], core_units=1))),
            ("start with a reservation missing a member", dict(records[1], reservation={"core_units": 0, "secondary_points": 0, "max_request_bytes": 1})),
            ("start with started_at at a fraction", dict(records[1], started_at="2026-12-09T09:00:00.1Z")),
            ("end with a status string", dict(records[2], status="200")),
            ("end with status 600", dict(records[2], status=600)),
            ("end with negative bytes", dict(records[2], request_bytes=-1)),
            ("end with a rate missing a member", dict(records[2], rate={"limit": 1, "remaining": 1, "reset": 1, "resource": "core"})),
            ("an unknown uncertain reason", dict(records[4], reason="no_check")),
            ("an unknown not_sent reason", dict(records[5], reason="timeout")),
            ("not_sent at a fraction", dict(records[5], at="2026-12-09T09:00:33.0Z")),
            ("close without disposition 4", dict(records[6], dispositions=dispositions(**{"4": None}))),
            ("close with disposition 5", dict(records[6], dispositions=dispositions(**{"5": "not_sent"}))),
            ("capture close with disposition 6", dict(records[6], dispositions=dispositions(**{"6": "not_sent"}))),
            ("fixture close without disposition 6", dict(records[6], purpose="fixture")),
            ("a disposition outside the set", dict(records[6], dispositions=dispositions(**{"1": "sent"}))),
            ("p5_sequence 4", dict(records[6], p5_sequence=4)),
            ("p5_sequence a string", dict(records[6], p5_sequence="5")),
            ("an unknown retention state", dict(records[6], retention={"failure_code": None, "state": "pending"})),
            ("provisional without a code", dict(records[6], retention={"failure_code": None, "state": "provisional"})),
            ("not_checked with a code", dict(records[6], retention={"failure_code": "not_admitted", "state": "not_checked"})),
            ("verified with a code", dict(records[6], retention={"failure_code": "retention_short", "state": "verified"})),
            ("retention with an unknown member", dict(records[6], retention={"failure_code": None, "state": "no_reply", "expires_at": None})),
            ("an unknown exit_reason", dict(records[6], exit_reason="crashed")),
            ("a null exit_reason", dict(records[6], exit_reason=None)),
            ("the handoff record bound to another handoff_id", dict(records[0], handoff_id=H0)),
            ("the handoff record of another purpose", dict(records[0], purpose="capture_proof")),
            ("the handoff record of another run", dict(records[0], run_id="457")),
            ("the handoff record of another profile", dict(records[0], profile_sha256=H0)),
            ("the handoff record on another clock", dict(records[0], t0_ns="9007199254740994")),
            ("a record that is not an object", [records[1]]),
        ]
        for kind_index in range(7):
            record = records[kind_index]
            refusals.append((f"{record['kind']} with an unknown member", dict(record, token="x")))
            for name in record:
                refusals.append((f"{record['kind']} without {name}", {k: v for k, v in record.items() if k != name}))
        refusals.append(("start with a member of end", dict(records[1], status=200)))
        for label, record in refusals:
            with self.subTest(refused=label):
                self.assertRefused("record_invalid", cr.cap_check_record, record)
                self.assertRefused("record_invalid", cr.cap_record_line, record)
        with self.subTest("a handoff record whose handoff fails"):
            broken = copy.deepcopy(records[0])
            broken["handoff"]["zip_length"] = 0
            rehash(broken["handoff"])
            broken["handoff_id"] = broken["handoff"]["handoff_id"]
            self.assertRefused("publication_handoff", cr.cap_check_record, broken)

        # The padding is GitHub's own text, rate.resource, which no closed grammar narrows.
        rated = dict(records[2], rate={"limit": 5000, "remaining": 4999, "reset": 1765270800, "resource": "c", "used": 1})
        base = cr.cap_record_line(rated)
        at_bound = dict(rated, rate=dict(rated["rate"], resource="c" + "a" * (4096 - len(base))))
        over_bound = dict(rated, rate=dict(rated["rate"], resource="c" + "a" * (4096 - len(base) + 1)))
        with self.subTest("a record line of exactly 4,096 bytes"):
            line = cr.cap_record_line(at_bound)
            self.assertEqual(len(line), 4096)
            self.assertEqual(cr.cap_parse_record_line(line), at_bound)
        with self.subTest("a record line of 4,097 bytes"):
            self.assertRefused("record_invalid", cr.cap_record_line, over_bound)
            self.assertRefused("record_invalid", cr.cap_parse_record_line, RECORD_TAG + canonical(over_bound) + b"\n")
        with self.subTest("a handoff record over 4,096 bytes"):
            big = copy.deepcopy(records[0])
            big["handoff"]["reader_branch"] = "legion/LEGION-1-reader-" + "a" * 2000
            rehash(big["handoff"])
            big["handoff_id"] = big["handoff"]["handoff_id"]
            cr.cap_check_record(big)
            self.assertRefused("record_invalid", cr.cap_record_line, big)
        with self.subTest("a handoff record whose handoff names a 2,000-character zip_path"):
            long_path = copy.deepcopy(records[0])
            long_path["handoff"]["zip_path"] = "ci-capture/" + "a" * 2000 + ".zip"
            rehash(long_path["handoff"])
            long_path["handoff_id"] = long_path["handoff"]["handoff_id"]
            self.assertRefused("publication_handoff", cr.cap_check_record, long_path)
            self.assertRefused("publication_handoff", cr.cap_record_line, long_path)
        for label, line in [
            ("no tag", lines[1]),
            ("the lifecycle tag", LIFECYCLE_TAG + lines[1]),
            ("no space after the tag", RECORD_TAG[:-1] + lines[1]),
            ("no newline", RECORD_TAG + lines[1][:-1]),
            ("a newline inside", RECORD_TAG + lines[1][:-2] + b"\n}\n"),
            ("a duplicate member", RECORD_TAG + lines[1].replace(b'"kind":"start"', b'"kind":"start","kind":"start"')),
            ("a float", RECORD_TAG + lines[1].replace(b'"run_attempt":1', b'"run_attempt":1.0')),
            ("invalid UTF-8", RECORD_TAG + lines[1].replace(b"CreateArtifact", b"Create\xffArtifact")),
        ]:
            with self.subTest(line_refused=label):
                self.assertRefused("record_invalid", cr.cap_parse_record_line, line)

        with self.subTest("identical records are one"):
            groups, conflicts = cr.cap_group_records(records + [copy.deepcopy(records[1]), copy.deepcopy(records[6])])
            self.assertEqual(conflicts, {})
            self.assertEqual(
                set(groups),
                {
                    ("456", 1, None, "handoff"),
                    ("456", 1, 1, "start"),
                    ("456", 1, 1, "end"),
                    ("456", 1, 2, "start"),
                    ("456", 1, 2, "uncertain"),
                    ("456", 1, 5, "not_sent"),
                    ("456", 1, None, "close"),
                },
            )
            self.assertEqual(groups[("456", 1, 1, "start")], records[1])
        with self.subTest("a record with its members in another order is identical"):
            reordered = dict(reversed(list(records[2].items())))
            groups, conflicts = cr.cap_group_records(records + [reordered])
            self.assertEqual((len(groups), conflicts), (7, {}))
        with self.subTest("two different records of one kind and key are a conflict"):
            differing = dict(records[2], status=201)
            groups, conflicts = cr.cap_group_records(records + [differing, copy.deepcopy(records[2])])
            key = ("456", 1, 1, "end")
            self.assertEqual(conflicts, {key: [records[2], differing]})
            self.assertNotIn(key, groups)
            self.assertEqual(len(groups), 6)
        with self.subTest("records of another run are another group"):
            groups, conflicts = cr.cap_group_records(records + [dict(records[2], run_id="457")])
            self.assertEqual(conflicts, {})
            self.assertIn(("457", 1, 1, "end"), groups)
        with self.subTest("grouping refuses an invalid record"):
            self.assertRefused("record_invalid", cr.cap_group_records, records + [dict(records[2], kind="retry")])

        lifecycle_lines = golden_lines("lifecycle.jsonl")
        self.assertEqual(len(lifecycle_lines), 6)
        self.assertEqual([json.loads(line)["kind"] for line in lifecycle_lines], ["t0", "watchdog_ready", "setup_end", "term", "kill", "exit"])
        for index, line in enumerate(lifecycle_lines):
            with self.subTest(golden_lifecycle=index):
                tagged = LIFECYCLE_TAG + line
                value = cr.cap_parse_lifecycle_line(tagged)
                self.assertEqual(value, json.loads(line))
                self.assertIs(cr.cap_check_lifecycle(value), value)
                self.assertEqual(cr.cap_lifecycle_line(value), tagged)
        lifecycle = self.lifecycle()
        for label, value in [
            ("an unknown kind", dict(lifecycle[0], kind="start")),
            ("an unknown writer", dict(lifecycle[0], writer="recorder")),
            ("schema_version 2", dict(lifecycle[0], schema_version=2)),
            ("a zero pid", dict(lifecycle[3], pids=[100, 0])),
            ("a negative pid", dict(lifecycle[3], pids=[-1])),
            ("a pid string", dict(lifecycle[3], pids=["100"])),
            ("a pid boolean", dict(lifecycle[3], pids=[True])),
            ("pids not a list", dict(lifecycle[3], pids=100)),
            ("an empty reason", dict(lifecycle[3], reason="")),
            ("a reason number", dict(lifecycle[3], reason=5)),
            ("at with a fraction", dict(lifecycle[0], at="2026-12-09T07:53:20.0Z")),
            ("an unknown member", dict(lifecycle[0], marker="x")),
            ("a missing member", {k: v for k, v in lifecycle[0].items() if k != "reason"}),
        ]:
            with self.subTest(lifecycle_refused=label):
                self.assertRefused("lifecycle_invalid", cr.cap_check_lifecycle, value)
                self.assertRefused("lifecycle_invalid", cr.cap_lifecycle_line, value)
        closed, outside = self.lifecycle_reasons()
        for value in closed:
            with self.subTest(lifecycle_reason=(value["kind"], value["writer"], value["reason"])):
                self.assertIs(cr.cap_check_lifecycle(value), value)
                self.assertEqual(cr.cap_parse_lifecycle_line(cr.cap_lifecycle_line(value)), value)
        for value in outside:
            with self.subTest(lifecycle_reason_refused=(value["kind"], value["writer"], value["reason"])):
                self.assertRefused("lifecycle_invalid", cr.cap_check_lifecycle, value)
                self.assertRefused("lifecycle_invalid", cr.cap_lifecycle_line, value)
        for label, line in [
            ("the record tag", RECORD_TAG + lifecycle_lines[0]),
            ("no newline", LIFECYCLE_TAG + lifecycle_lines[0][:-1]),
            ("a duplicate member", LIFECYCLE_TAG + lifecycle_lines[0].replace(b'"kind":"t0"', b'"kind":"t0","kind":"t0"')),
        ]:
            with self.subTest(lifecycle_line_refused=label):
                self.assertRefused("lifecycle_invalid", cr.cap_parse_lifecycle_line, line)
        self.node_half_O60()

    def node_half_O60(self):
        """Node's record and lifecycle shapes agree with Python's, and a real run writes records Python accepts."""
        cr = self.cr
        rig = self.rig()
        lines = golden_lines("records.jsonl")
        records = self.records()
        with self.subTest("Node reads every golden record, and re-encodes its own records byte-equal"):
            self.assertEqual(rig.outcomes("parseRecordLine", [[b64(RECORD_TAG + line)] for line in lines]), [("ok", record) for record in records])
            node_records = [record for record in records if record["writer"] == "node"]
            self.assertEqual([record["kind"] for record in node_records], ["start", "end", "start", "uncertain", "close"])
            self.assertEqual(
                rig.outcomes("recordLine", [[record] for record in node_records]),
                [("ok", b64(RECORD_TAG + cr.cap_jcs(record) + b"\n")) for record in node_records],
            )
        extra = [
            self.p5_start(), dict(records[1], purpose="fixture", publication_sequence=6, op="twirp_error", route_template=ROUTE_TEMPLATES[6]),
            self.fixture_close(),
            dict(records[2], rate={"limit": 5000, "remaining": 4999, "reset": 1765270800, "resource": "core", "used": 1}),
            dict(records[6], handoff_id=None, profile_sha256=None), dict(records[5], reason="no_handoff", handoff_id=None, profile_sha256=None),
        ]
        variants = [(f"valid {index}", record) for index, record in enumerate(extra)]
        for index, record in enumerate(records):
            for label, variant in shape_variants(record):
                variants.append((f"golden record {index}: {label}", variant))
        for (label, variant), outcome in zip(variants, rig.outcomes("checkRecord", [[variant] for _, variant in variants])):
            with self.subTest(record=label):
                self.assertSameOutcome(outcome, python_outcome(cr, cr.cap_check_record, variant))
        closed, outside = self.route_templates()
        with self.subTest("Node's start-record check takes exactly the route_template of each send"):
            self.assertEqual(
                rig.outcomes("checkRecord", [[record] for record in closed + outside]),
                [("ok", record) for record in closed] + [("code", "record_invalid")] * len(outside),
            )
        with self.subTest("Node's request builders name the route_template of their send"):
            context = {
                "origin": "https://results.example.invalid", "bearer": "x", "handoff": golden_json("json"),
                "ids": {"workflow_run_backend_id": RUN_BACKEND_ID, "workflow_job_run_backend_id": JOB_BACKEND_ID},
            }
            requests = rig.unit([
                {"fn": "createRequest", "args": [context]},
                {"fn": "uploadRequest", "args": [{"signedUrl": "https://blob.example.invalid/c/chunk.zip?sig=x", "zip": b64(PROOF_ZIP)}]},
                {"fn": "finalizeRequest", "args": [context]},
                {"fn": "confirmRequest", "args": [dict(context, artifactId="789")]},
            ])
            self.assertEqual(
                [(result["ok"]["publication_sequence"], result["ok"]["route_template"]) for result in requests],
                [(sequence, ROUTE_TEMPLATES[sequence]) for sequence in (1, 2, 3, 4)],
            )
        lifecycle_lines = golden_lines("lifecycle.jsonl")
        lifecycle = self.lifecycle()
        with self.subTest("Node reads and re-encodes every golden lifecycle line"):
            tagged = [LIFECYCLE_TAG + line for line in lifecycle_lines]
            self.assertEqual(rig.outcomes("parseLifecycleLine", [[b64(line)] for line in tagged]), [("ok", value) for value in lifecycle])
            self.assertEqual(rig.outcomes("lifecycleLine", [[value] for value in lifecycle]), [("ok", b64(line)) for line in tagged])
        variants = []
        for index, value in enumerate(lifecycle):
            for label, variant in shape_variants(value):
                variants.append((f"golden lifecycle {index}: {label}", variant))
        for (label, variant), outcome in zip(variants, rig.outcomes("checkLifecycle", [[variant] for _, variant in variants])):
            with self.subTest(lifecycle=label):
                self.assertSameOutcome(outcome, python_outcome(cr, cr.cap_check_lifecycle, variant))
        with self.subTest("one exported set of exit reasons; a close record takes Python's closed set"):
            close = list(cr.CAP_CLOSE_EXIT_REASONS)
            self.assertEqual(rig.constant("EXIT_REASONS"), close + ["no_proof_control", "rerun_refused"])
            self.assertEqual(rig.constant("CLOSE_EXIT_REASONS"), close)
            reasons = ["no_proof_control", "rerun_refused", None] + close
            self.assertEqual(
                rig.outcomes("checkRecord", [[dict(records[6], exit_reason=reason)] for reason in reasons]),
                [("code", "record_invalid")] * 3 + [("ok", dict(records[6], exit_reason=reason)) for reason in close],
            )
        closed, outside = self.lifecycle_reasons()
        with self.subTest("one closed table of lifecycle reasons, equal in Node and Python"):
            self.assertEqual(rig.constant("LIFECYCLE_REASONS"), {
                kind: {writer: list(reasons) for writer, reasons in by_writer.items()} for kind, by_writer in cr.CAP_LIFECYCLE_REASONS.items()
            })
        with self.subTest("Node's lifecycle writer emits each closed reason as a line Python reads, and refuses every other reason"):
            written = rig.outcomes("lifecycleLine", [[value] for value in closed + outside])
            self.assertEqual(written[len(closed):], [("code", "lifecycle_invalid")] * len(outside))
            for value, (state, line) in zip(closed, written):
                self.assertEqual(state, "ok", value)
                self.assertEqual(cr.cap_parse_lifecycle_line(base64.b64decode(line["$b64"])), value)

        rig.proof("transport_proof")
        with self.subTest("a publication's records: each start before the wire, then its end, and one close"):
            run = rig.run({"behaviour": "handoff"}, transport=rig.answers())
            self.assertEqual((run.returncode, run.exit), (0, "published"), run.stderr.decode(errors="replace"))
            handoff = cr.cap_strict_loads((rig.runner / "ci-capture" / "publication-handoff.json").read_bytes())
            order = [(record["publication_sequence"], record["kind"]) for record in run.records]
            self.assertEqual(order, [(1, "start"), (1, "end"), (2, "start"), (2, "end"), (3, "start"), (3, "end"), (4, "start"), (4, "end"), (None, "close")])
            for record in run.records:
                self.assertEqual(
                    (record["writer"], record["handoff_id"], record["profile_sha256"], record["t0_ns"], record["run_id"], record["purpose"]),
                    ("node", handoff["handoff_id"], handoff["profile_sha256"], str(run.t0), "456", "transport_proof"),
                )
            close = run.close()
            self.assertEqual(close["dispositions"], {"1": "completed", "2": "completed", "3": "completed", "4": "completed"})
            self.assertEqual((close["p5_sequence"], close["exit_reason"]), (5, "published"))
            self.assertEqual(close["retention"], {"failure_code": None, "state": "verified"})
            self.assertEqual([record["status"] for record in run.records if record["kind"] == "end"], [200, 201, 200, 200])
            self.assertEqual([record["route_template"] for record in run.records if record["kind"] == "start"][::2], [
                TWIRP_PREFIX + "CreateArtifact", TWIRP_PREFIX + "FinalizeArtifact",
            ])
        with self.subTest("an uncertain P2: the golden execution's shape"):
            run = rig.run({"behaviour": "handoff"}, transport=rig.answers(p2={"uncertain": "timeout"}))
            self.assertEqual((run.returncode, run.exit), (1, "publication_transport"))
            order = [(record["publication_sequence"], record["kind"]) for record in run.records]
            golden_node = [(record["publication_sequence"], record["kind"]) for record in records if record["writer"] == "node"]
            self.assertEqual(order, golden_node)
            self.assertEqual(run.close()["dispositions"], records[6]["dispositions"])
            self.assertEqual((run.close()["retention"], run.close()["exit_reason"]), (records[6]["retention"], records[6]["exit_reason"]))
            self.assertEqual([record["reason"] for record in run.records if record["kind"] == "uncertain"], ["timeout"])
        with self.subTest("a fixture close carries disposition 6"):
            rig.proof("fixture")
            run = rig.run({"behaviour": "handoff"}, transport=rig.answers(name="ci-capture-fixture-456"))
            self.assertEqual((run.returncode, run.exit), (0, "published"), run.stderr.decode(errors="replace"))
            self.assertEqual(run.close()["dispositions"], {"1": "completed", "2": "completed", "3": "completed", "4": "completed", "6": "not_sent"})
        with self.subTest("no_handoff: one close with no handoff"):
            rig.proof("transport_proof")
            run = rig.run({"behaviour": "no_handoff"}, transport=rig.answers())
            self.assertEqual((run.returncode, run.exit, run.calls), (0, "no_handoff", []))
            self.assertEqual([record["kind"] for record in run.records], ["close"])
            close = run.close()
            self.assertEqual((close["handoff_id"], close["profile_sha256"], close["exit_reason"]), (None, None, "no_handoff"))
            self.assertEqual(set(close["dispositions"].values()), {"not_sent"})
            self.assertEqual(close["retention"], {"failure_code": None, "state": "not_checked"})

    def test_O65_purpose_context_proof_control_and_timeout(self):
        cr = self.cr
        files = [None]
        for purpose, control, consumer in itertools.product(
            ("capture_proof", "transport_proof", "fixture"), (None, "job_timeout"), (None, "cold_guard")
        ):
            if (control is not None or consumer is not None) and purpose != "capture_proof":
                continue
            files.append({"consumer_control": consumer, "control": control, "purpose": purpose, "schema_version": 1})
        inputs = {"empty": ("", ""), "mode only": ("capacity", ""), "both": ("capacity", '{"schema_version":1}')}

        # The rows of the purpose table; every other combination refuses.
        def row(event, ref, mode, request, file):
            purpose = None if file is None else file["purpose"]
            if event == "workflow_dispatch" and file is None and mode == "capacity" and request:
                return "capture"
            if event == "workflow_dispatch" and ref != DEFAULT_BRANCH and purpose == "capture_proof" and mode and request:
                return "capture_proof"
            if event == "push" and ref == PROOF_BRANCH and not mode and not request:
                if file is None:
                    return "no_proof_control"
                if purpose in ("transport_proof", "fixture"):
                    return purpose
            return None

        seen = set()
        for event, ref, attempt, input_name, file in itertools.product(
            ("push", "workflow_dispatch", "schedule"), (DEFAULT_BRANCH, PROOF_BRANCH, OTHER_BRANCH), (1, 2), inputs, files
        ):
            mode, request = inputs[input_name]
            with self.subTest(event=event, ref=ref, attempt=attempt, inputs=input_name, file=file):
                expected = row(event, ref, mode, request, file)
                args = (event, ref, DEFAULT_BRANCH, attempt, mode, request, copy.deepcopy(file))
                if attempt != 1:
                    self.assertRefused("rerun_refused", cr.cap_purpose_for_context, *args)
                elif expected is None:
                    self.assertRefused("publication_context", cr.cap_purpose_for_context, *args)
                else:
                    self.assertEqual(cr.cap_purpose_for_context(*args), expected)
                    seen.add(expected)
        with self.subTest("every outcome of the table is reached"):
            self.assertEqual(seen, {"capture", "capture_proof", "transport_proof", "fixture", "no_proof_control"})
        for label, args, code in [
            ("an attempt as a string", ("workflow_dispatch", OTHER_BRANCH, DEFAULT_BRANCH, "2", "capacity", "r", None), "rerun_refused"),
            ("an attempt that is no number", ("workflow_dispatch", OTHER_BRANCH, DEFAULT_BRANCH, "x", "capacity", "r", None), "publication_context"),
            ("an attempt of zero", ("workflow_dispatch", OTHER_BRANCH, DEFAULT_BRANCH, 0, "capacity", "r", None), "publication_context"),
            ("a mode other than capacity", ("workflow_dispatch", OTHER_BRANCH, DEFAULT_BRANCH, 1, "count", "r", None), "publication_context"),
            ("a request without a mode", ("workflow_dispatch", OTHER_BRANCH, DEFAULT_BRANCH, 1, "", "r", None), "publication_context"),
            ("a pull_request event", ("pull_request", OTHER_BRANCH, DEFAULT_BRANCH, 1, "capacity", "r", None), "publication_context"),
            ("an invalid proof-control file", ("push", PROOF_BRANCH, DEFAULT_BRANCH, 1, "", "", {"purpose": "fixture"}), "proof_control_invalid"),
        ]:
            with self.subTest(context=label):
                self.assertRefused(code, cr.cap_purpose_for_context, *args)
        with self.subTest("an attempt string of 1"):
            self.assertEqual(cr.cap_purpose_for_context("workflow_dispatch", OTHER_BRANCH, DEFAULT_BRANCH, "1", "capacity", "r", None), "capture")
        for file in files:
            with self.subTest(step_minutes=file):
                expected = 95 if file is not None and file["control"] == "job_timeout" else 81
                self.assertEqual(cr.cap_step_minutes(file), expected)

        with tempfile.TemporaryDirectory(dir=os.environ.get("TMPDIR")) as tmp:
            tmp = Path(tmp)
            absent = tmp / "absent" / "ci-capture-proof.json"
            with self.subTest("an absent file"):
                self.assertIsNone(cr.cap_read_proof_control(str(absent)))
            for index, file in enumerate(files[1:]):
                path = tmp / f"valid-{index}.json"
                path.write_bytes(canonical(file))
                with self.subTest(valid_file=file):
                    self.assertEqual(cr.cap_read_proof_control(str(path)), file)
            spaced = tmp / "spaced.json"
            spaced.write_bytes(b'{\n  "schema_version": 1,\n  "purpose": "fixture",\n  "control": null,\n  "consumer_control": null\n}\n')
            with self.subTest("a file with insignificant whitespace"):
                self.assertEqual(cr.cap_read_proof_control(str(spaced))["purpose"], "fixture")
            valid = {"consumer_control": None, "control": None, "purpose": "capture_proof", "schema_version": 1}
            invalid = [
                ("job_timeout with transport_proof", canonical(dict(valid, purpose="transport_proof", control="job_timeout"))),
                ("job_timeout with fixture", canonical(dict(valid, purpose="fixture", control="job_timeout"))),
                ("consumer_control with transport_proof", canonical(dict(valid, purpose="transport_proof", consumer_control="cold_guard"))),
                ("consumer_control with fixture", canonical(dict(valid, purpose="fixture", consumer_control="setup_limit"))),
                ("purpose capture", canonical(dict(valid, purpose="capture"))),
                ("an unknown purpose", canonical(dict(valid, purpose="job_timeout_proof"))),
                ("an unknown control", canonical(dict(valid, control="watchdog_off"))),
                ("an empty consumer_control", canonical(dict(valid, consumer_control=""))),
                ("an uppercase consumer_control", canonical(dict(valid, consumer_control="Cold_guard"))),
                ("a hyphen in consumer_control", canonical(dict(valid, consumer_control="cold-guard"))),
                ("a consumer_control of 65 characters", canonical(dict(valid, consumer_control="a" * 65))),
                ("a consumer_control number", canonical(dict(valid, consumer_control=1))),
                ("schema_version 2", canonical(dict(valid, schema_version=2))),
                ("schema_version a string", canonical(dict(valid, schema_version="1"))),
                ("a missing member", canonical({k: v for k, v in valid.items() if k != "control"})),
                ("an unknown member", canonical(dict(valid, request="x"))),
                ("a duplicate member", b'{"consumer_control":null,"control":null,"purpose":"fixture","purpose":"fixture","schema_version":1}'),
                ("a float", b'{"consumer_control":null,"control":null,"purpose":"fixture","schema_version":1.0}'),
                ("trailing data", canonical(valid) + b"{}"),
                ("a byte order mark", b"\xef\xbb\xbf" + canonical(valid)),
                ("invalid UTF-8", canonical(dict(valid, consumer_control="cold")).replace(b"cold", b"c\xffld")),
                ("an array", canonical([valid])),
                ("an empty file", b""),
            ]
            for index, (label, data) in enumerate(invalid):
                path = tmp / f"invalid-{index}.json"
                path.write_bytes(data)
                with self.subTest(invalid_file=label):
                    self.assertRefused("proof_control_invalid", cr.cap_read_proof_control, str(path))
            with self.subTest("a consumer_control of 64 characters"):
                path = tmp / "long.json"
                path.write_bytes(canonical(dict(valid, consumer_control="a" * 64)))
                self.assertEqual(cr.cap_read_proof_control(str(path))["consumer_control"], "a" * 64)
            with self.subTest("a directory"):
                self.assertRefused("proof_control_invalid", cr.cap_read_proof_control, str(tmp))

            cwd = tmp / "cwd"
            cwd.mkdir()

            def run(args, output=None):
                env = {key: value for key, value in os.environ.items() if key != "GITHUB_OUTPUT"}
                if output is not None:
                    env["GITHUB_OUTPUT"] = str(output)
                done = subprocess.run([sys.executable, "-B", str(SCRIPT), *args], env=env, cwd=cwd, capture_output=True, timeout=60)
                self.assertEqual(list(cwd.iterdir()), [])
                return done

            with self.subTest("the CLI on an absent file"):
                output = tmp / "absent-output"
                output.write_bytes(b"earlier=1\n")
                done = run(["--proof-control", str(absent)], output)
                self.assertEqual((done.returncode, done.stdout, done.stderr), (0, ABSENT_ANSWER, b""))
                self.assertEqual(output.read_bytes(), b"earlier=1\nstep_minutes=81\n")
            with self.subTest("the CLI on an absent file without GITHUB_OUTPUT"):
                before = sorted(tmp.iterdir())
                done = run(["--proof-control", str(absent)])
                self.assertEqual((done.returncode, done.stdout, done.stderr), (0, ABSENT_ANSWER, b""))
                self.assertEqual(sorted(tmp.iterdir()), before)
            for file, minutes in [
                ({"consumer_control": "cold_guard", "control": "job_timeout", "purpose": "capture_proof", "schema_version": 1}, 95),
                ({"consumer_control": None, "control": None, "purpose": "capture_proof", "schema_version": 1}, 81),
                ({"consumer_control": None, "control": None, "purpose": "transport_proof", "schema_version": 1}, 81),
                ({"consumer_control": None, "control": None, "purpose": "fixture", "schema_version": 1}, 81),
            ]:
                with self.subTest(cli_valid=file):
                    path = tmp / "cli-valid.json"
                    path.write_bytes(canonical(file))
                    output = tmp / "valid-output"
                    output.write_bytes(b"")
                    done = run(["--proof-control", str(path)], output)
                    answer = dict(file, present=True, step_minutes=minutes)
                    self.assertEqual((done.returncode, done.stdout, done.stderr), (0, canonical(answer) + b"\n", b""))
                    self.assertEqual(output.read_bytes(), f"step_minutes={minutes}\n".encode())
            for label, data in [
                ("job_timeout with fixture", canonical(dict(valid, purpose="fixture", control="job_timeout"))),
                ("consumer_control with transport_proof", canonical(dict(valid, purpose="transport_proof", consumer_control="cold_guard"))),
                ("consumer_control with fixture", canonical(dict(valid, purpose="fixture", consumer_control="setup_limit"))),
                ("an uppercase consumer_control", canonical(dict(valid, consumer_control="SENTINEL_TOKEN_VALUE"))),
                ("an unknown member", canonical(dict(valid, token="SENTINEL_TOKEN_VALUE"))),
                ("a duplicate member", b'{"consumer_control":null,"control":null,"purpose":"fixture","purpose":"fixture","schema_version":1}'),
            ]:
                with self.subTest(cli_invalid=label):
                    path = tmp / "cli-invalid.json"
                    path.write_bytes(data)
                    output = tmp / "invalid-output"
                    output.write_bytes(b"earlier=1\n")
                    done = run(["--proof-control", str(path)], output)
                    self.assertEqual((done.returncode, done.stdout), (2, b""))
                    self.assertTrue(done.stderr.startswith(b"ci-reading: proof_control_invalid: "), done.stderr)
                    self.assertTrue(done.stderr.endswith(b"\n"))
                    self.assertEqual(done.stderr.count(b"\n"), 1)
                    self.assertNotIn(b"SENTINEL", done.stderr)
                    self.assertEqual(output.read_bytes(), b"earlier=1\n")
            for args in (["--proof-control"], ["--proof-control", str(absent), "--extra"], [f"--proof-control={absent}"]):
                with self.subTest(cli_argv=args):
                    done = run(args)
                    self.assertEqual((done.returncode, done.stdout), (2, b""))
                    self.assertTrue(done.stderr.startswith(b"ci-reading: argv_invalid: "), done.stderr)
            with self.subTest("argv without a capture flag"):
                self.assertIsNone(cr.capture_main([]))
                self.assertIsNone(cr.capture_main(["--start", "2026-12-07T04:00:00Z", "--merges", "100"]))

        audit = {
            "command": ["gh", "workflow", "run", "ci-reading.yaml", "--ref", "legion/LEGION-1-reader", "-f", "capture-mode=capacity"],
            "head_sha": "5" * 40,
            "outcome": "accepted",
            "purpose": "capture",
            "ref": "legion/LEGION-1-reader",
            "request_digest": "sha256:" + "4" * 64,
            "run_attempt": 1,
            "run_id": "456",
            "schema_version": 1,
            "submitted_at": "2026-12-09T09:00:00.123456Z",
        }
        for label, value in [
            ("an accepted submission with its run", audit),
            ("an accepted submission whose run was not found", dict(audit, run_id=None, run_attempt=None)),
            ("a refused submission", dict(audit, outcome="refused", run_id=None, run_attempt=None)),
            ("a transport proof push", dict(audit, purpose="transport_proof", request_digest=None, command=["jj", "git", "push"])),
            ("nine fraction digits", dict(audit, submitted_at="2026-12-09T09:00:00.123456789Z")),
            ("an empty argument", dict(audit, command=["gh", ""])),
        ]:
            with self.subTest(audit_valid=label):
                self.assertIs(cr.cap_check_dispatch_audit(value), value)
        for label, value in [
            ("a refused submission with a run", dict(audit, outcome="refused")),
            ("a run_attempt without its run", dict(audit, run_id=None)),
            ("a run without its run_attempt", dict(audit, run_attempt=None)),
            ("run_attempt 2", dict(audit, run_attempt=2)),
            ("run_id an integer", dict(audit, run_id=456)),
            ("whole seconds", dict(audit, submitted_at="2026-12-09T09:00:00Z")),
            ("ten fraction digits", dict(audit, submitted_at="2026-12-09T09:00:00.1234567890Z")),
            ("not a real date", dict(audit, submitted_at="2026-02-29T09:00:00.1Z")),
            ("an empty command", dict(audit, command=[])),
            ("a command number", dict(audit, command=["gh", 1])),
            ("a command string", dict(audit, command="gh workflow run")),
            ("an unknown outcome", dict(audit, outcome="pending")),
            ("an uppercase head_sha", dict(audit, head_sha="A" * 40)),
            ("capture without a request_digest", dict(audit, request_digest=None)),
            ("transport_proof with a request_digest", dict(audit, purpose="transport_proof")),
            ("an unknown purpose", dict(audit, purpose="job_timeout_proof")),
            ("an empty ref", dict(audit, ref="")),
            ("schema_version 2", dict(audit, schema_version=2)),
            ("an unknown member", dict(audit, token="x")),
            ("a missing member", {k: v for k, v in audit.items() if k != "ref"}),
        ]:
            with self.subTest(audit_refused=label):
                self.assertRefused("audit_invalid", cr.cap_check_dispatch_audit, value)
        self.node_half_O65()

    def node_half_O65(self):
        """Node's purpose decision equals Python's on one table, and a real run of each context reaches only its row."""
        cr = self.cr
        rig = self.rig()
        s = SECOND_NS
        files = [None]
        for purpose, control, consumer in itertools.product(("capture_proof", "transport_proof", "fixture"), (None, "job_timeout"), (None, "cold_guard")):
            files.append({"consumer_control": consumer, "control": control, "purpose": purpose, "schema_version": 1})
        files += [{"purpose": "fixture"}, {"consumer_control": None, "control": "job_timeout", "purpose": "fixture", "schema_version": 1}]
        inputs = [("", ""), ("capacity", ""), ("capacity", '{"schema_version":1}'), ("count", "r"), ("", "r"), (None, None)]
        rows = [
            [event, ref, DEFAULT_BRANCH, attempt, mode, request, file]
            for event, ref, attempt, (mode, request), file in itertools.product(
                ("push", "workflow_dispatch", "schedule", "pull_request"), (DEFAULT_BRANCH, PROOF_BRANCH, OTHER_BRANCH),
                (1, 2, "1", "2", "x", 0, True, "01"), inputs, files,
            )
        ]
        rows += [
            ["workflow_dispatch", "", DEFAULT_BRANCH, 1, "capacity", "r", None], ["workflow_dispatch", OTHER_BRANCH, "", 1, "capacity", "r", None],
            [None, OTHER_BRANCH, DEFAULT_BRANCH, 1, "capacity", "r", None], ["workflow_dispatch", OTHER_BRANCH, DEFAULT_BRANCH, 1, 5, "r", None],
        ]
        seen = set()
        for row, outcome in zip(rows, rig.outcomes("purposeForContext", rows)):
            with self.subTest(context=row):
                expected = python_outcome(cr, cr.cap_purpose_for_context, *copy.deepcopy(row))
                self.assertEqual(outcome, expected)
                seen.add(expected[1])
        self.assertLessEqual({"capture", "capture_proof", "transport_proof", "fixture", "no_proof_control", "rerun_refused"}, seen)

        rig.proof(None)
        with self.subTest("a push with no proof-control file exits 0 with no Python start and no send"):
            run = rig.run({"behaviour": "handoff"}, transport=rig.answers())
            self.assertEqual((run.returncode, run.exit), (0, "no_proof_control"))
            self.assertEqual((run.entries, run.calls, run.records), ([], [], []))
            self.assertEqual(len(run.kind("watchdog_ready", "watchdog")), 1)
            self.assertEqual([line["reason"] for line in run.kind("exit", "watchdog")], ["no_process"])
        for label, env, reason in [
            ("a push to another branch", rig.env(GITHUB_REF="refs/heads/" + OTHER_BRANCH, GITHUB_REF_NAME=OTHER_BRANCH), "publication_context"),
            ("a re-run attempt", rig.env(GITHUB_RUN_ATTEMPT="2"), "rerun_refused"),
            ("a ref that is no branch", rig.env(GITHUB_REF="refs/tags/" + PROOF_BRANCH), "publication_context"),
            ("a dispatch with no capture-request", rig.dispatch_env(request=""), "publication_context"),
        ]:
            with self.subTest(refused=label):
                run = rig.run({"behaviour": "handoff"}, env=env, transport=rig.answers())
                self.assertNotSent(run, reason)
                self.assertEqual((run.entries, run.records), ([], []))
        with self.subTest("a proof-control file on the default branch refuses before anything reads it"):
            rig.proof("capture_proof")
            run = rig.run({"behaviour": "handoff"}, env=rig.dispatch_env(ref=DEFAULT_BRANCH), transport=rig.answers())
            self.assertNotSent(run, "publication_context")
            self.assertEqual(run.entries, [])
        with self.subTest("an invalid proof-control file refuses before the Python process starts"):
            (rig.ws / ".github" / "ci-capture-proof.json").write_bytes(b'{"purpose":"fixture"}')
            run = rig.run({"behaviour": "handoff"}, transport=rig.answers())
            self.assertNotSent(run, "publication_context")
            self.assertEqual([entry["kind"] for entry in run.entries], ["proof_control"])

        rig.proof(None)
        request = canonical(capture_request("window_b")).decode()
        with self.subTest("capture: the request file of mode 0600 and the Python process's argv"):
            run = rig.run({"behaviour": "no_handoff"}, env=rig.dispatch_env(request=request))
            self.assertEqual((run.returncode, run.exit, run.calls), (0, "no_handoff", []), run.stderr.decode(errors="replace"))
            start = run.entry("start")
            path = str(rig.runner / "ci-capture" / "capture-request.json")
            self.assertEqual(start["bare"], ["--capture-chunk"])
            self.assertEqual(start["argv"][:3], ["--capture-chunk", "--capture-request", path])
            self.assertEqual(start["argv"][3:9], ["--purpose", "capture", "--t0-ns", str(run.t0), "--frames-in", start["argv"][8]])
            self.assertEqual(start["argv"][9:], ["--frames-out", start["argv"][10], "--token-fd", start["argv"][12]])
            self.assertEqual((start["request"], start["request_mode"], start["request_dir_mode"]), (request, 0o600, 0o700))
            self.assertIsNone(run.entry("proof_control"))
            close = run.close()
            self.assertEqual((close["purpose"], close["handoff_id"], close["exit_reason"]), ("capture", None, "no_handoff"))
        for label, scenario in [
            ("a Python exit before any frame", {"behaviour": "exit", "status": 0}),
            ("a no_handoff from a failed Python process", {"behaviour": "no_handoff", "status": 3}),
        ]:
            with self.subTest(failed=label):
                run = rig.run(scenario, env=rig.dispatch_env(request=request))
                self.assertNotSent(run, "capture_process_failed")
                self.assertEqual(run.close()["exit_reason"], "capture_process_failed")
        for purpose, size in (("transport_proof", "83000000"), ("fixture", "4096")):
            with self.subTest(proof_argv=purpose):
                rig.proof(purpose)
                run = rig.run({"behaviour": "no_handoff"})
                self.assertEqual((run.returncode, run.exit), (0, "no_handoff"))
                start = run.entry("start")
                self.assertEqual(start["argv"][:5], ["--capture-publication-proof", "--proof-zip-bytes", size, "--purpose", purpose])
                self.assertNotIn("--control", start["argv"])
                self.assertEqual([entry["kind"] for entry in run.entries], ["proof_control", "start"])
        with self.subTest("job_timeout: the watchdog sends no deadline signal, and nothing in Node ends the proof early"):
            rig.proof("capture_proof", control="job_timeout", consumer="cold_guard")
            run = rig.run({"behaviour": "no_handoff", "delay_s": 6.5}, env=rig.dispatch_env(request=request), term_after_ns=3 * s, kill_after_ns=5 * s)
            self.assertEqual((run.returncode, run.exit), (0, "no_handoff"), run.stderr.decode(errors="replace"))
            start = run.entry("start")
            self.assertEqual(start["argv"][3:5], ["--purpose", "capture_proof"])
            self.assertEqual(start["argv"][-4:], ["--control", "job_timeout", "--consumer-control", "cold_guard"])
            self.assertEqual(run.kind("term") + run.kind("kill"), [])
            self.assertGreater(int(run.kind("exit", "node")[0]["at_ns"]) - run.t0, 6 * s)
        with self.subTest("job_timeout: after no_handoff, Node waits past the exit stage until the Python process ends"):
            run = rig.run({"behaviour": "no_handoff", "close_frames": True, "after_s": 5}, env=rig.dispatch_env(request=request), exit_stage_ms=3000)
            self.assertEqual((run.returncode, run.exit), (0, "no_handoff"), run.stderr.decode(errors="replace"))
            self.assertGreater(int(run.kind("exit", "node")[0]["at_ns"]) - run.entry("start")["at_ns"], 5 * s)
        with self.subTest("job_timeout: a pipe end still stops the tree, with KILL a short grace later and not at the disabled deadline"):
            seen = {}

            def during(proc, log):
                seen.update(rig.wait_entry(log, "start", proc))
                t0 = int(seen["argv"][seen["argv"].index("--t0-ns") + 1])
                while time.monotonic_ns() < t0 + 4 * s + s // 2:
                    time.sleep(0.01)
                seen["killed_ns"] = time.monotonic_ns()
                proc.send_signal(signal.SIGKILL)

            run = rig.run(
                {"behaviour": "sleep", "ignore_term": True}, env=rig.dispatch_env(request=request), during=during,
                term_after_ns=3 * s, kill_after_ns=5 * s,
            )
            self.assertEqual(run.returncode, -signal.SIGKILL)
            terms = run.kind("term", "watchdog")
            kills = run.kind("kill", "watchdog")
            self.assertEqual([line["reason"] for line in terms + kills], ["pipe_end", "pipe_end"])
            self.assertIn(seen["pid"], terms[0]["pids"])
            self.assertIn(seen["pid"], kills[0]["pids"])
            self.assertGreaterEqual(int(kills[0]["at_ns"]) - seen["killed_ns"], 2 * s)
            self.assertLess(int(kills[0]["at_ns"]) - seen["killed_ns"], 3 * s)
        with self.subTest("without job_timeout the same deadlines end the process tree"):
            rig.proof("capture_proof")
            seen = {}
            run = rig.run(
                {"behaviour": "no_handoff", "delay_s": 6.5}, env=rig.dispatch_env(request=request), term_after_ns=3 * s, kill_after_ns=5 * s,
                during=lambda proc, log: seen.update(rig.wait_entry(log, "start", proc)),
            )
            self.assertEqual(run.returncode, -signal.SIGTERM)
            self.assertNotIn("--control", seen["argv"])
            terms = [line for line in run.kind("term", "watchdog") if line["reason"] == "deadline"]
            self.assertEqual(len(terms), 1)
            self.assertLessEqual({run.pid, seen["pid"]}, set(terms[0]["pids"]))
            self.assertGreaterEqual(int(terms[0]["at_ns"]) - run.t0, 3 * s)
            self.assertLess(int(terms[0]["at_ns"]) - run.t0, 4 * s)
        with self.subTest("without job_timeout, a capture_proof is held to the exit stage after no_handoff"):
            run = rig.run({"behaviour": "no_handoff", "close_frames": True, "after_s": 5}, env=rig.dispatch_env(request=request), exit_stage_ms=3000)
            self.assertNotSent(run, "capture_process_failed")
            self.assertEqual(run.close()["exit_reason"], "capture_process_failed")
            self.assertLess(int(run.kind("exit", "node")[0]["at_ns"]) - run.entry("start")["at_ns"], 3 * s + s // 2)
        rig.proof(None)

    def test_O75_every_ns_member_is_a_canonical_decimal_string(self):
        cr = self.cr
        tables = {}
        for name, value in vars(cr).items():
            if name.startswith("CAP_") and name.endswith("_MEMBERS"):
                if isinstance(value, dict):
                    for key, members in value.items():
                        tables[f"{name}.{key}"] = tuple(members)
                else:
                    tables[name] = tuple(value)
        with self.subTest("the inventory equals every *_ns member of the validators' member tables"):
            found = {(table, member) for table, members in tables.items() for member in members if member.endswith("_ns")}
            self.assertEqual(found, NS_INVENTORY)
        records = self.records()
        lifecycle = self.lifecycle()
        golden = golden_json("json")
        with self.subTest("the member tables are the golden shapes' members"):
            self.assertEqual(set(tables["CAP_HANDOFF_MEMBERS"]), set(golden))
            self.assertEqual(set(tables["CAP_CLOCK_MEMBERS"]), set(golden["clock"]))
            self.assertEqual(set(tables["CAP_RESERVATION_MEMBERS"]), set(golden["reservations"][0]))
            self.assertEqual(set(tables["CAP_PUBLICATION_MEMBERS"]), set(publication_member()))
            self.assertEqual(set(tables["CAP_LIFECYCLE_MEMBERS"]), set(lifecycle[0]))
            for record in records:
                kind = record["kind"]
                self.assertEqual(set(tables["CAP_RECORD_COMMON_MEMBERS"]) | set(tables[f"CAP_RECORD_KIND_MEMBERS.{kind}"]), set(record))
            self.assertEqual(
                {key.split(".", 1)[1] for key in tables if key.startswith("CAP_RECORD_KIND_MEMBERS.")},
                {"start", "end", "uncertain", "handoff", "not_sent", "close"},
            )

        def handoff_reader(data):
            return cr.cap_check_handoff(cr.cap_strict_loads(data))

        def member_reader(data):
            return cr.cap_check_publication_member(cr.cap_strict_loads(data))

        def record_reader(data):
            return cr.cap_parse_record_line(RECORD_TAG + data + b"\n")

        def lifecycle_reader(data):
            return cr.cap_parse_lifecycle_line(LIFECYCLE_TAG + data + b"\n")

        # Each site is (label, valid shape, path to the member, reader, refusal code, the handoff to rehash).
        sites = {entry: [] for entry in NS_INVENTORY}
        for member in golden["clock"]:
            sites[("CAP_CLOCK_MEMBERS", member)].append(("handoff file", golden, ("clock", member), handoff_reader, "publication_handoff", ()))
            sites[("CAP_CLOCK_MEMBERS", member)].append(
                ("handoff record", records[0], ("handoff", "clock", member), record_reader, "publication_handoff", ("handoff",))
            )
        sites[("CAP_PUBLICATION_MEMBERS", "deadline_ns")].append(
            ("publication member", publication_member(), ("deadline_ns",), member_reader, "publication_member_invalid", None)
        )
        for record in records:
            sites[("CAP_RECORD_COMMON_MEMBERS", "t0_ns")].append((f"{record['kind']} record", record, ("t0_ns",), record_reader, "ns_invalid", None))
        for index, member in [(1, "start_ns"), (3, "start_ns"), (2, "end_ns"), (4, "end_ns"), (5, "at_ns"), (6, "finish_ns")]:
            record = records[index]
            sites[(f"CAP_RECORD_KIND_MEMBERS.{record['kind']}", member)].append(
                (f"{record['kind']} record", record, (member,), record_reader, "ns_invalid", None)
            )
        for value in lifecycle:
            for member in ("t0_ns", "at_ns"):
                sites[("CAP_LIFECYCLE_MEMBERS", member)].append((f"{value['kind']} line", value, (member,), lifecycle_reader, "ns_invalid", None))
        with self.subTest("every inventory entry has a site"):
            self.assertEqual({entry for entry, found in sites.items() if found}, NS_INVENTORY)

        def mutated(shape, path, new, handoff_path):
            value = copy.deepcopy(shape)
            if isinstance(new, Raw):
                set_path(value, path, "@@ns@@")
                return canonical(value).replace(b'"@@ns@@"', new.token.encode())
            set_path(value, path, new)
            if handoff_path is not None:
                handoff = value
                for key in handoff_path:
                    handoff = handoff[key]
                rehash(handoff)
                if handoff_path:
                    value["handoff_id"] = handoff["handoff_id"]
            return canonical(value)

        for entry in sorted(NS_INVENTORY):
            for label, shape, path, reader, code, handoff_path in sites[entry]:
                digits = shape
                for key in path:
                    digits = digits[key]
                with self.subTest(entry=entry, site=label, form="canonical"):
                    reader(mutated(shape, path, digits, handoff_path))
                forms = [
                    ("a JSON number", int(digits)),
                    ("a negative JSON number", -int(digits)),
                    ("a JSON number with an exponent", Raw(digits + "e0")),
                    ("a JSON number with a fraction", Raw(digits + ".0")),
                    ("a leading zero", "0" + digits),
                    ("a plus sign", "+" + digits),
                    ("a minus sign", "-" + digits),
                    ("an exponent", digits[0] + "e" + str(len(digits) - 1)),
                    ("a fraction", digits + ".0"),
                    ("leading whitespace", " " + digits),
                    ("trailing whitespace", digits + " "),
                    ("a trailing newline", digits + "\n"),
                    ("an empty string", ""),
                    ("null", None),
                    ("a non-ASCII digit", "\u0661" + digits[1:]),
                    ("hexadecimal", "0x" + digits),
                ]
                for form, new in forms:
                    with self.subTest(entry=entry, site=label, form=form):
                        data = mutated(shape, path, new, handoff_path)
                        with self.assertRaises(cr.CapRefused) as caught:
                            reader(data)
                        if not isinstance(new, Raw):
                            self.assertEqual(caught.exception.code, code, str(caught.exception))
                            self.assertIn(path[-1], str(caught.exception))

        t0 = int(golden["clock"]["t0_ns"])
        with self.subTest("an *_ns string parses to its exact integer"):
            self.assertEqual(cr.cap_parse_ns("9007199254740993"), 9007199254740993)
            self.assertEqual(cr.cap_parse_ns("0"), 0)
            self.assertRefused("ns_invalid", cr.cap_parse_ns, 9007199254740993)
            self.assertRefused("ns_invalid", cr.cap_parse_ns, "00")
        with self.subTest("term one ns off above 2^53 is refused, as only exact integers show"):
            handoff = golden_json("json")
            handoff["clock"]["term_ns"] = str(t0 + 4785 * SECOND_NS - 1)
            self.assertRefused("publication_handoff", cr.cap_check_handoff, rehash(handoff))

        with self.subTest("each Python writer refuses an *_ns number"):
            fields = {key: value for key, value in golden.items() if key != "handoff_id"}
            fields["clock"] = dict(golden["clock"], t0_ns=t0)
            self.assertRefused("publication_handoff", cr.cap_build_handoff, **fields)
            self.assertRefused("ns_invalid", cr.cap_record_line, dict(records[1], start_ns=int(records[1]["start_ns"])))
            self.assertRefused("ns_invalid", cr.cap_lifecycle_line, dict(lifecycle[0], at_ns=int(lifecycle[0]["at_ns"])))

        integer_sites = [
            ("handoff zip_length", golden, ("zip_length",), handoff_reader, "publication_handoff", ()),
            ("handoff sequence", golden, ("sequence",), handoff_reader, "publication_handoff", ()),
            ("reservation publication_sequence", golden, ("reservations", 0, "publication_sequence"), handoff_reader, "publication_handoff", ()),
            ("reservation max_request_bytes", golden, ("reservations", 1, "max_request_bytes"), handoff_reader, "publication_handoff", ()),
            ("reservation max_response_bytes", golden, ("reservations", 3, "max_response_bytes"), handoff_reader, "publication_handoff", ()),
            ("reservation core_units", golden, ("reservations", 4, "core_units"), handoff_reader, "publication_handoff", ()),
            ("reservation secondary_points", golden, ("reservations", 4, "secondary_points"), handoff_reader, "publication_handoff", ()),
            ("handoff record zip_length", records[0], ("handoff", "zip_length"), record_reader, "publication_handoff", ("handoff",)),
            ("publication member wire_bytes", publication_member(), ("wire_bytes",), member_reader, "publication_member_invalid", None),
            ("publication member max_request_bytes", publication_member(), ("reservations", 1, "max_request_bytes"), member_reader, "publication_member_invalid", None),
            ("start publication_sequence", records[1], ("publication_sequence",), record_reader, "record_invalid", None),
            ("start reservation core_units", records[1], ("reservation", "core_units"), record_reader, "record_invalid", None),
            ("start reservation max_request_bytes", records[1], ("reservation", "max_request_bytes"), record_reader, "record_invalid", None),
            ("end status", records[2], ("status",), record_reader, "record_invalid", None),
            ("end request_bytes", records[2], ("request_bytes",), record_reader, "record_invalid", None),
            ("end response_header_bytes", records[2], ("response_header_bytes",), record_reader, "record_invalid", None),
            ("end response_body_bytes", records[2], ("response_body_bytes",), record_reader, "record_invalid", None),
            ("uncertain request_bytes", records[4], ("request_bytes",), record_reader, "record_invalid", None),
            ("close p5_sequence", records[6], ("p5_sequence",), record_reader, "record_invalid", None),
            ("lifecycle pid", lifecycle[3], ("pids", 0), lifecycle_reader, "lifecycle_invalid", None),
        ]
        for label, shape, path, reader, code, handoff_path in integer_sites:
            value = shape
            for key in path:
                value = value[key]
            with self.subTest(integer_as_string=label):
                self.assertIsInstance(value, int)
                reader(mutated(shape, path, value, handoff_path))
                with self.assertRaises(cr.CapRefused) as caught:
                    reader(mutated(shape, path, str(value), handoff_path))
                self.assertEqual(caught.exception.code, code, str(caught.exception))
                name = next(key for key in reversed(path) if isinstance(key, str))
                self.assertIn(name, str(caught.exception))
        self.node_half_O75()

    def node_half_O75(self):
        """Node's writers emit canonical *_ns strings, and Node's readers refuse every other form."""
        cr = self.cr
        rig = self.rig()
        golden = golden_json("json")
        records = self.records()
        lifecycle = self.lifecycle()

        def mutated(shape, path, new, handoff_path):
            value = copy.deepcopy(shape)
            if isinstance(new, Raw):
                set_path(value, path, "@@ns@@")
                return canonical(value).replace(b'"@@ns@@"', new.token.encode())
            set_path(value, path, new)
            if handoff_path is not None:
                handoff = at_path(value, handoff_path)
                rehash(handoff)
                if handoff_path:
                    value["handoff_id"] = handoff["handoff_id"]
            return canonical(value)

        def forms(digits):
            return [
                ("a JSON number", int(digits)), ("a negative JSON number", -int(digits)),
                ("a JSON number with an exponent", Raw(digits + "e0")), ("a JSON number with a fraction", Raw(digits + ".0")),
                ("a leading zero", "0" + digits), ("a plus sign", "+" + digits), ("a minus sign", "-" + digits),
                ("an exponent", digits[0] + "e" + str(len(digits) - 1)), ("a fraction", digits + ".0"),
                ("leading whitespace", " " + digits), ("trailing whitespace", digits + " "), ("a trailing newline", digits + "\n"),
                ("an empty string", ""), ("null", None), ("a non-ASCII digit", "\u0661" + digits[1:]), ("hexadecimal", "0x" + digits),
            ]

        def handoff_reader(data):
            return cr.cap_check_handoff(cr.cap_strict_loads(data))

        def record_reader(data):
            return cr.cap_parse_record_line(RECORD_TAG + data + b"\n")

        def lifecycle_reader(data):
            return cr.cap_parse_lifecycle_line(LIFECYCLE_TAG + data + b"\n")

        sites = []
        for member in golden["clock"]:
            sites.append(("handoff file", golden, ("clock", member), "parseHandoff", handoff_reader, (), b""))
            sites.append(("handoff record", records[0], ("handoff", "clock", member), "parseRecordLine", record_reader, ("handoff",), RECORD_TAG))
        for record in records:
            sites.append((f"{record['kind']} record", record, ("t0_ns",), "parseRecordLine", record_reader, None, RECORD_TAG))
        for index, member in [(1, "start_ns"), (2, "end_ns"), (4, "end_ns"), (5, "at_ns"), (6, "finish_ns")]:
            sites.append((f"{records[index]['kind']} record", records[index], (member,), "parseRecordLine", record_reader, None, RECORD_TAG))
        for value in lifecycle:
            for member in ("t0_ns", "at_ns"):
                sites.append((f"{value['kind']} line", value, (member,), "parseLifecycleLine", lifecycle_reader, None, LIFECYCLE_TAG))
        cases = []
        for label, shape, path, fn, reader, handoff_path, tag in sites:
            digits = at_path(shape, path)
            cases.append((label, path, "canonical", fn, reader, mutated(shape, path, digits, handoff_path), tag))
            for form, new in forms(digits):
                cases.append((label, path, form, fn, reader, mutated(shape, path, new, handoff_path), tag))
        calls = [{"fn": fn, "args": [b64(tag + data + (b"\n" if tag else b""))]} for _, _, _, fn, _, data, tag in cases]
        for (label, path, form, fn, reader, data, _), result in zip(cases, rig.unit(calls)):
            with self.subTest(site=label, member=path[-1], form=form):
                expected = python_outcome(cr, reader, data)
                if form == "canonical":
                    self.assertIn("ok", result)
                    self.assertEqual(expected[0], "ok")
                else:
                    self.assertIn("code", result)
                    if isinstance(dict(forms("1"))[form], str) or dict(forms("1"))[form] is None:
                        self.assertEqual(result["code"], expected[1])
                        self.assertIn(path[-1], result["reason"])
        with self.subTest("Node's writers refuse an *_ns number"):
            self.assertEqual(
                rig.outcomes("recordLine", [[dict(records[1], start_ns=5)], [dict(records[6], finish_ns=5)]])
                + rig.outcomes("lifecycleLine", [[dict(lifecycle[0], at_ns=5)]]),
                [("code", "ns_invalid")] * 3,
            )
        t0 = int(golden["clock"]["t0_ns"])
        start = {
            "schema_version": 1, "type": "start", "t0_ns": str(t0), "term_ns": str(t0 + 4785 * SECOND_NS), "kill_ns": str(t0 + 4800 * SECOND_NS),
            "marker": "0123456789abcdef" * 2, "main_pid": 100, "main_starttime": "12345", "mode": "enabled",
        }
        messages = [("canonical", canonical(start))]
        for member in ("t0_ns", "term_ns", "kill_ns", "main_starttime"):
            for form, new in forms(start[member]):
                messages.append((f"{member} as {form}", mutated(start, (member,), new, None)))
        for label, change in [
            ("mode disabled", {"mode": "disabled"}), ("a short marker", {"marker": "0" * 31}), ("an uppercase marker", {"marker": "A" * 32}),
            ("main_pid zero", {"main_pid": 0}), ("main_pid a string", {"main_pid": "100"}), ("main_pid true", {"main_pid": True}),
            ("schema_version 2", {"schema_version": 2}), ("another type", {"type": "register"}), ("an unknown member", {"token": "x"}),
            ("term at t0", {"term_ns": str(t0)}), ("kill before term", {"kill_ns": str(t0 + 4785 * SECOND_NS - 1)}),
        ]:
            messages.append((label, canonical(dict(start, **change))))
        messages.append(("a missing member", canonical({k: v for k, v in start.items() if k != "marker"})))
        messages.append(("a duplicate member", canonical(start).replace(b'"mode":', b'"mode":"enabled","mode":', 1)))
        results = rig.outcomes("parseStartMessage", [[b64(data)] for _, data in messages], module="watchdog")
        for (label, _), outcome in zip(messages, results):
            with self.subTest(start_message=label):
                self.assertEqual(outcome[0], "ok" if label == "canonical" else "code")
                if label != "canonical":
                    self.assertEqual(outcome, ("code", "start_invalid"))

        with self.subTest("the watchdog process refuses a start message whose t0_ns is a JSON number"):
            parent, child = socket.socketpair()
            self.addCleanup(parent.close)
            message = canonical(dict(start, t0_ns=5, main_pid=os.getpid(), main_starttime=proc_stat(os.getpid())["starttime"])) + b"\n"
            proc = subprocess.Popen(
                [NODE, str(WATCHDOG_MJS)], env={"PATH": os.environ["PATH"]}, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                stderr=subprocess.PIPE, pass_fds=(3,), preexec_fn=lambda: os.dup2(child.fileno(), 3),
            )
            child.close()
            rig.track(proc.pid)
            parent.sendall(message)
            parent.settimeout(20)
            answer = parent.recv(1024)
            if answer:
                proc.kill()
            stdout, _ = proc.communicate(timeout=20)
            self.assertEqual(answer, b"")
            self.assertEqual(proc.returncode, 2)
            lines = [cr.cap_parse_lifecycle_line(line + b"\n") for line in stdout.splitlines()]
            self.assertEqual([(line["kind"], line["writer"], line["reason"]) for line in lines], [("exit", "watchdog", "start_invalid")])

        rig.proof("transport_proof")
        with self.subTest("every *_ns member a real publication writes is a canonical decimal string"):
            run = rig.run({"behaviour": "handoff"}, transport=rig.answers())
            self.assertEqual((run.returncode, run.exit), (0, "published"), run.stderr.decode(errors="replace"))
            members = [(key, value) for item in run.lifecycle + run.records for key, value in item.items() if key.endswith("_ns")]
            self.assertGreater(len(members), 20)
            for key, value in members:
                self.assertRegex(value, r"\A(0|[1-9][0-9]*)\Z", key)
            self.assertEqual({line["writer"] for line in run.lifecycle}, {"node", "watchdog"})
            for line in run.lifecycle:
                self.assertEqual(line["t0_ns"], str(run.t0))
                self.assertGreaterEqual(int(line["at_ns"]), run.t0)
        rig.proof(None)

    def parse_request(self, request, **kwargs):
        return self.cr.cap_parse_capture_request(
            canonical(request).decode(), capture_mode="capacity", pinned_profile_digest=CAPTURE_PROFILE, **{"other_inputs_chars": 0, **kwargs}
        )

    def test_O25_capture_request_variants(self):
        cr = self.cr
        parse = cr.cap_parse_capture_request
        options = {"capture_mode": "capacity", "pinned_profile_digest": CAPTURE_PROFILE, "other_inputs_chars": 0}
        for kind in ("supplementary", "window_b", "fallback_14d", "arrival", "objects"):
            request = capture_request(kind)
            with self.subTest(synthetic_valid=kind):
                parsed, digest = self.parse_request(request)
                self.assertEqual(parsed, request)
                self.assertEqual(digest, cr.cap_h(cr.cap_jcs(request)))
                # The bound counts canonical characters, not UTF-8 octets or incoming whitespace.
                room = 60000 - len(cr.cap_jcs(request).decode())
                self.parse_request(request, other_inputs_chars=room)
                self.assertRefused("capture_request_invalid", self.parse_request, request, other_inputs_chars=room + 1)
            for path, obj in object_paths(request):
                for missing in obj:
                    with self.subTest(kind=kind, path=path, missing=missing):
                        changed = copy.deepcopy(request)
                        del at_path(changed, path)[missing]
                        self.assertRefused("capture_request_invalid", self.parse_request, changed)
                with self.subTest(kind=kind, path=path, extra=True):
                    changed = copy.deepcopy(request)
                    at_path(changed, path)["SENTINEL_TOKEN_VALUE"] = "x" * 2000
                    refusal = self.assertRefused("capture_request_invalid", self.parse_request, changed)
                    self.assertNotIn("SENTINEL", str(refusal))
            with self.subTest(mixed_variant=kind):
                changed = copy.deepcopy(request)
                changed["kind"] = "window_b" if kind != "window_b" else "arrival"
                self.assertRefused("capture_request_invalid", self.parse_request, changed)
        request = capture_request("supplementary")
        text = canonical(request).decode()
        for label, bad in [
            ("absent", None), ("empty", ""), ("whitespace", " "), ("malformed", "{"),
            ("duplicate", text.replace('"schema_version":1', '"schema_version":1,"schema_version":1')),
            ("over incoming bound", text + " " * (65536 - len(text))),
            ("not an object", "[]"), ("float", text.replace('"schema_version":1', '"schema_version":1.0')),
        ]:
            with self.subTest(text=label):
                self.assertRefused("capture_request_invalid", parse, bad, **options)
        with self.subTest("incoming whitespace is allowed through exactly 65535 characters"):
            self.assertEqual(parse(text + " " * (65535 - len(text)), **options)[0], request)
        for key, values in {
            "capture_mode": (None, "", "count"),
            "pinned_profile_digest": (H0, "a" * 64, None),
            "other_inputs_chars": (-1, True, "0"),
        }.items():
            for value in values:
                with self.subTest(argument=key, value=value):
                    self.assertRefused("capture_request_invalid", parse, text, **dict(options, **{key: value}))
        for key, value in [
            ("repository", "other/repository"), ("repository_id", "42"), ("repository_id", 1146927990),
            ("default_branch", "master"), ("query_profile_digest", H0), ("schema_version", 2),
            ("schema_version", True), ("workload_revision", "A" * 40), ("workload_revision", "1" * 39), ("kind", "other"),
        ]:
            with self.subTest(member=key, value=value):
                self.assertRefused("capture_request_invalid", self.parse_request, dict(request, **{key: value}))
        for kind, field in [("supplementary", "start"), ("window_b", "effective_at"), ("fallback_14d", "window_b_end"), ("arrival", "end")]:
            with self.subTest(fractional_time=(kind, field)):
                changed = capture_request(kind)
                changed["selection"][field] = "2026-12-01T00:00:00.1Z"
                self.assertRefused("capture_request_invalid", self.parse_request, changed)
        for kind, field in [("supplementary", "jobs"), ("fallback_14d", "pairs"), ("objects", "wants")]:
            for mutation in ("reverse", "duplicate", "empty"):
                with self.subTest(kind=kind, list_mutation=mutation):
                    changed = capture_request(kind)
                    items = changed["selection"][field]
                    changed["selection"][field] = items[::-1] if mutation == "reverse" else items + items[:1] if mutation == "duplicate" else []
                    if kind == "objects":
                        changed["selection"]["wants_digest"] = cr.cap_h(cr.cap_jcs(changed["selection"]["wants"]))
                    self.assertRefused("capture_request_invalid", self.parse_request, changed)
        for key, value in [("merges", 99), ("merges", True), ("exclude_pr", 0), ("exclude_pr", "123")]:
            changed = capture_request("window_b")
            changed["selection"][key] = value
            with self.subTest(window_b=(key, value)):
                self.assertRefused("capture_request_invalid", self.parse_request, changed)
        with self.subTest("fallback start is derived, including across months"):
            fallback, _ = self.parse_request(capture_request("fallback_14d"))
            self.assertEqual(cr.cap_fallback_span(fallback), ("2026-11-19T00:00:00Z", "2026-12-03T00:00:00Z"))
            fallback["selection"]["start"] = "2026-12-02T00:00:00Z"
            self.assertRefused("capture_request_invalid", self.parse_request, fallback)

        def one_tuple(kind, workflow_path, event):
            """A supplementary or fallback_14d request whose only job tuple is workflow_path and event."""
            changed = capture_request(kind)
            if kind == "supplementary":
                changed["selection"]["jobs"] = [{"workflow_path": workflow_path, "event": event, "job_check_name": "test"}]
            else:
                changed["selection"]["pairs"] = [{"workflow_path": workflow_path, "event": event}]
            return changed

        for kind in ("supplementary", "fallback_14d"):
            for path in (".github/workflows/ci.yaml", ".github/workflows/ci-reading.yml", ".github/workflows/Build_2.release-v1.yaml"):
                with self.subTest(kind=kind, workflow_path=path):
                    self.assertEqual(self.parse_request(one_tuple(kind, path, "push"))[0], one_tuple(kind, path, "push"))
            for event in WORKFLOW_EVENTS:
                with self.subTest(kind=kind, event=event):
                    self.parse_request(one_tuple(kind, ".github/workflows/ci.yaml", event))
            for path in (
                "ci.yaml", ".github/workflows/ci.json", ".github/workflows/ci.YAML", ".github/workflows/sub/ci.yaml",
                "/.github/workflows/ci.yaml", "./.github/workflows/ci.yaml", ".github/workflows/.yaml", ".github/workflows/ci.yaml\n",
                ".github/workflows/c i.yaml", ".github/actions/ci.yaml", ".github/workflows/ci.yaml.bak", DISPATCH_REFERENCE, PRIVATE_LOOKING,
            ):
                with self.subTest(kind=kind, workflow_path_refused=path):
                    refusal = self.assertRefused("capture_request_invalid", self.parse_request, one_tuple(kind, path, "push"))
                    self.assertIn("workflow_path", refusal.reason)
            for event in ("Push", "pull-request", "push ", "workflow", "repository_vulnerability_alert", DISPATCH_REFERENCE, PRIVATE_LOOKING):
                with self.subTest(kind=kind, event_refused=event):
                    refusal = self.assertRefused("capture_request_invalid", self.parse_request, one_tuple(kind, ".github/workflows/ci.yaml", event))
                    self.assertIn("event", refusal.reason)

    def test_O68_arrival_request_and_competitor_reads(self):
        request = capture_request("arrival")
        _, digest = self.parse_request(request)
        for key, value in [
            ("repository", "other/repository"), ("repository_id", "42"), ("role", "replay"), ("extra", "x"),
        ]:
            with self.subTest(competitor_member=key):
                changed = copy.deepcopy(request)
                changed["selection"]["competitor"][key] = value
                self.assertRefused("capture_request_invalid", self.parse_request, changed)
        for changes in [
            {"carry_in_from": "2026-12-01T00:00:01Z"}, {"run_out_to": "2026-12-02T23:59:59Z"},
            {"end": "2026-12-01T00:00:00Z"}, {"end": "2026-11-30T00:00:00Z"},
        ]:
            with self.subTest(bounds=changes):
                changed = copy.deepcopy(request)
                changed["selection"].update(changes)
                self.assertRefused("capture_request_invalid", self.parse_request, changed)
        for changes in [
            {"carry_in_from": request["selection"]["start"], "run_out_to": request["selection"]["end"]},
            {"carry_in_from": "2026-11-29T00:00:00Z", "run_out_to": "2026-12-05T00:00:00Z"},
            # Synthetic union of overlapping fixed spans is still one request with five fields.
            {"start": "2026-11-30T12:00:00Z", "end": "2026-12-03T12:00:00Z"},
        ]:
            with self.subTest(synthetic_fixed_span=changes):
                changed = copy.deepcopy(request)
                changed["selection"].update(changes)
                parsed, changed_digest = self.parse_request(changed)
                self.assertEqual(set(parsed["selection"]), set(request["selection"]))
                self.assertNotEqual(digest, changed_digest)

    def test_O69_supplementary_bindings_and_count_to_capture_chain(self):
        cr = self.cr
        request = capture_request("supplementary")
        parsed, digest = self.parse_request(request)
        mapping = {
            "schema_version": 1, "request_digest": digest, "consumer_scope_id": "b" * 64,
            "a_bundle_digest": parsed["selection"]["a_bundle_digest"], "needs_digest": parsed["selection"]["needs_digest"],
        }
        self.assertIs(cr.cap_check_scope_mapping(mapping, parsed, digest), mapping)
        for key in ("workflow_path", "event", "job_check_name"):
            for value in ("", None, 1):
                with self.subTest(job_member=key, value=value):
                    changed = copy.deepcopy(request)
                    changed["selection"]["jobs"][0][key] = value
                    self.assertRefused("capture_request_invalid", self.parse_request, changed)
        for name in ("build (JDK-17)", "test / unit (ubuntu-latest, 3.13)"):
            with self.subTest(job_check_name=name):
                changed = copy.deepcopy(request)
                changed["selection"]["jobs"][0]["job_check_name"] = name
                self.assertEqual(self.parse_request(changed)[0], changed)
        for name in (DISPATCH_REFERENCE, "build (see dispatch://ACME-7)", "dispatch://"):
            with self.subTest(job_check_name_refused=name):
                changed = copy.deepcopy(request)
                changed["selection"]["jobs"][0]["job_check_name"] = name
                refusal = self.assertRefused("capture_request_invalid", self.parse_request, changed)
                self.assertIn("job_check_name", refusal.reason)
        for key in ("request_digest", "a_bundle_digest", "needs_digest"):
            with self.subTest(mapping_digest=key):
                self.assertRefused("scope_mapping_invalid", cr.cap_check_scope_mapping, dict(mapping, **{key: "sha256:" + "c" * 64}), parsed, digest)
        for key, value in [("consumer_scope_id", H0), ("consumer_scope_id", "B" * 64), ("extra", "x"), ("schema_version", 2)]:
            with self.subTest(mapping_member=key, value=value):
                self.assertRefused("scope_mapping_invalid", cr.cap_check_scope_mapping, dict(mapping, **{key: value}), parsed, digest)
        for key in mapping:
            with self.subTest(mapping_missing=key):
                self.assertRefused("scope_mapping_invalid", cr.cap_check_scope_mapping, {k: v for k, v in mapping.items() if k != key}, parsed, digest)
        other, other_digest = self.parse_request(capture_request("arrival"))
        self.assertRefused("scope_mapping_invalid", cr.cap_check_scope_mapping, mapping, other, other_digest)
        self.assertRefused("scope_mapping_invalid", cr.cap_check_scope_mapping, dict(mapping, request_digest=H0), parsed, H0)
        for path, value in [
            (("selection", "needs_digest"), H0), (("workload_revision",), "2" * 40),
            (("selection", "jobs", 0, "job_check_name"), "another check"),
        ]:
            with self.subTest(new_identity=path):
                changed = copy.deepcopy(request)
                set_path(changed, path, value)
                self.assertNotEqual(self.parse_request(changed)[1], digest)
        with self.subTest("job tuple order is UTF-8, not UTF-16"):
            changed = copy.deepcopy(request)
            changed["selection"]["jobs"] = [
                {"workflow_path": ".github/workflows/ci.yaml", "event": "push", "job_check_name": name} for name in ("\ue000", "\U0001f600")
            ]
            self.parse_request(changed)
            changed["selection"]["jobs"].reverse()
            self.assertRefused("capture_request_invalid", self.parse_request, changed)

    def test_O70_objects_rounds_fetch_bounds_and_verification(self):
        cr = self.cr
        parsed_answers = {}
        for label, oid in GIT_WANTS.items():
            kind = "commit" if label == "absent" else label
            with self.subTest(captured=label):
                self.assertEqual(cr.cap_git_want_request(oid, kind), (GIT_FIXTURES / label / "request.bin").read_bytes())
                answer = cr.cap_parse_upload_pack((GIT_FIXTURES / label / "body").read_bytes())
                self.assertEqual(set(answer), {"shallow", "pack", "progress", "error"})
                parsed_answers[label] = answer
                if label == "absent":
                    self.assertEqual(answer["error"], "upload-pack: not our ref " + oid)
                    self.assertFalse(answer["pack"])
                else:
                    self.assertTrue(answer["pack"].startswith(b"PACK"))
                    self.assertTrue(answer["progress"])
                    self.assertIsNone(answer["error"])
        self.assertEqual(parsed_answers["commit"]["shallow"], ["shallow " + GIT_WANTS["commit"]])
        with self.subTest("captured provenance covers all sixteen original files"):
            provenance_bytes = (GIT_FIXTURES / "provenance.json").read_bytes()
            provenance = cr.cap_strict_loads(provenance_bytes)
            self.assertEqual(cr.cap_jcs(provenance), provenance_bytes)
            self.assertEqual(provenance["label"], "captured")
            self.assertEqual(len(provenance["files"]), 16)
            self.assertEqual({entry["path"] for entry in provenance["files"]}, {
                f"{kind}/{name}" for kind in GIT_WANTS for name in ("request.bin", "headers", "body", "read-at")
            })
            for entry in provenance["files"]:
                data = (GIT_FIXTURES / entry["path"]).read_bytes()
                self.assertEqual((len(data), cr.cap_h(data)), (entry["length"], entry["sha256"]))
            self.assertEqual({entry["oid"] for entry in provenance["wants"]}, set(GIT_WANTS.values()))
        body = (GIT_FIXTURES / "blob" / "body").read_bytes()
        # Derived from blob/body: truncate, append after flush, or replace the pack section's bands.
        derived_streams = {
            "truncated body": body[:-1], "truncated length": b"00", "bad length": b"zzzz", "length below four": b"0003",
            "length above packet maximum": b"ffff", "after final flush": body + b"x",
            "band 3": packet(b"packfile\n") + packet(b"\x03derived failure") + b"0000",
            "unknown band": packet(b"packfile\n") + packet(b"\x04bad") + b"0000",
            "missing band": packet(b"packfile\n") + b"00040000",
            "missing pack": packet(b"packfile\n") + b"0000",
            "unexpected delimiter": packet(b"packfile\n") + b"00010000",
            "unknown section": body.replace(b"packfile\n", b"not-pack\n", 1),
            "bad shallow": packet(b"shallow-info\n") + packet(b"shallow invalid") + b"0001" + body,
            "ERR plus data": (GIT_FIXTURES / "absent" / "body").read_bytes() + b"0000",
            "empty": b"",
        }
        for label, derived in derived_streams.items():
            with self.subTest(derived=label):
                self.assertRefused("upload_pack_invalid", cr.cap_parse_upload_pack, derived)
        with self.subTest("unshallow records and optional line endings are retained"):
            derived = packet(b"shallow-info\n") + packet(("unshallow " + GIT_WANTS["commit"] + "\n").encode()) + b"0001" + body
            self.assertEqual(cr.cap_parse_upload_pack(derived)["shallow"], ["unshallow " + GIT_WANTS["commit"]])
        with tempfile.TemporaryDirectory(dir=os.environ["TMPDIR"]) as tmp:
            verified = {}
            for kind in ("commit", "tree", "blob"):
                with self.subTest(verify_captured=kind):
                    oids = cr.cap_verify_pack(parsed_answers[kind]["pack"], GIT_WANTS[kind], kind, tmp)
                    self.assertEqual(oids, sorted(set(oids)))
                    self.assertIn(GIT_WANTS[kind], oids)
                    self.assertEqual(len(oids), {"commit": 1928, "tree": 2, "blob": 1}[kind])
                    verified[kind] = oids
            # Derived from blob/body: flip one bit inside its compressed object, keeping the trailer.
            corrupt = bytearray(parsed_answers["blob"]["pack"])
            corrupt[2000] ^= 1
            self.assertRefused("pack_unverified", cr.cap_verify_pack, bytes(corrupt), GIT_WANTS["blob"], "blob", tmp)
            tree_entries = plain_pack_entries(parsed_answers["tree"]["pack"])
            blob_entries = plain_pack_entries(parsed_answers["blob"]["pack"])
            # Derived from tree/body: omit the wanted root tree; keep its subtree and recompute the trailer.
            missing = derived_pack([tree_entries[1][0]])
            self.assertRefused("pack_unverified", cr.cap_verify_pack, missing, GIT_WANTS["tree"], "tree", tmp)
            self.assertRefused("pack_unverified", cr.cap_verify_pack, parsed_answers["blob"]["pack"], GIT_WANTS["blob"], "tree", tmp)
            # Derived from tree/body: duplicate its entry under a valid zlib stream and pack checksum.
            duplicate_raw = tree_entries[0][1] * 2
            duplicate_oid = hashlib.sha1(f"tree {len(duplicate_raw)}\0".encode() + duplicate_raw).hexdigest()
            malformed_object = derived_pack([derived_tree(duplicate_raw)])
            self.assertRefused("pack_unverified", cr.cap_verify_pack, malformed_object, duplicate_oid, "tree", tmp)
            # Derived from tree/body + blob/body: their unchanged entries in one pack, with a fresh trailer.
            extra = derived_pack([entry for entry, _ in tree_entries + blob_entries])
            extra_oids = cr.cap_verify_pack(extra, GIT_WANTS["blob"], "blob", tmp)
            self.assertEqual(extra_oids, sorted(verified["tree"] + verified["blob"]))
            wants = capture_request("objects")["selection"]["wants"]
            wants = [{"oid": GIT_WANTS["absent"], "kind": "commit"}] + wants
            selected = [want for want in wants if want["kind"] != "commit"]
            expected = cr.cap_jcs(selected)
            self.assertEqual(cr.cap_verified_wants_bytes(wants, extra_oids), expected)
            self.assertEqual(cr.cap_verified_wants_bytes(wants, extra_oids), expected)
            self.assertEqual(cr.cap_verified_wants_bytes(wants, []), b"[]")
            self.assertEqual(list(Path(tmp).iterdir()), [])
            with self.subTest("git cannot inherit another repository or an object alternate"):
                from unittest.mock import patch
                poison = {"GIT_DIR": "/does/not/exist", "GIT_OBJECT_DIRECTORY": "/does/not/exist", "GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "broken", "GIT_CONFIG_VALUE_0": "x"}
                with patch.dict(os.environ, poison):
                    self.assertEqual(cr.cap_verify_pack(parsed_answers["blob"]["pack"], GIT_WANTS["blob"], "blob", tmp), verified["blob"])
            with self.subTest("each offline git child holds the lifecycle marker and no credential or session value"):
                from unittest.mock import patch
                real_git = shutil.which("git")
                self.assertIsNotNone(real_git)
                with tempfile.TemporaryDirectory(dir=os.environ["TMPDIR"]) as spy:
                    spy = Path(spy)
                    (spy / "bin").mkdir()
                    seen = spy / "env"
                    seen.mkdir()
                    # A git first on PATH that keeps its own environment block, then runs the real git.
                    fake = spy / "bin" / "git"
                    fake.write_text(f'#!/bin/sh\ncat /proc/$$/environ > "{seen}/$$"\nexec "{real_git}" "$@"\n')
                    fake.chmod(0o755)
                    marker = "0123456789abcdef" * 2
                    planted = {
                        "GITHUB_TOKEN": JOB_TOKEN, "GH_TOKEN": JOB_TOKEN, "INPUT_GITHUB-TOKEN": JOB_TOKEN, "ACTIONS_RUNTIME_TOKEN": RUNTIME_SIGNATURE,
                        "ACTIONS_RESULTS_URL": RESULTS_URL, "SSH_AUTH_SOCK": "/run/" + UNRELATED_SENTINEL, "GIT_ASKPASS": "/bin/" + UNRELATED_SENTINEL,
                        "DISPATCH_TOKEN": UNRELATED_SENTINEL, "PATH": f"{spy / 'bin'}:{os.environ['PATH']}",
                    }
                    for label, extra in (("with the marker", {"CI_CAPTURE_LIFECYCLE": marker}), ("without it", {})):
                        for path in seen.iterdir():
                            path.unlink()
                        with patch.dict(os.environ, dict(planted, **extra)):
                            if not extra:
                                os.environ.pop("CI_CAPTURE_LIFECYCLE", None)
                            self.assertEqual(cr.cap_verify_pack(parsed_answers["blob"]["pack"], GIT_WANTS["blob"], "blob", tmp), verified["blob"])
                        blocks = [path.read_bytes() for path in seen.iterdir()]
                        self.assertEqual(len(blocks), 4, label)
                        for block in blocks:
                            entries = block.split(b"\0")
                            markers = [entry for entry in entries if entry.startswith(b"CI_CAPTURE_LIFECYCLE=")]
                            self.assertEqual(markers, [b"CI_CAPTURE_LIFECYCLE=" + marker.encode()] if extra else [], label)
                            for sentinel in SENTINELS:
                                self.assertNotIn(sentinel.encode(), block, label)
                            names = {entry.split(b"=", 1)[0] for entry in entries if entry}
                            self.assertFalse({b"GITHUB_TOKEN", b"GH_TOKEN", b"SSH_AUTH_SOCK", b"GIT_ASKPASS", b"DISPATCH_TOKEN"} & names, label)
                self.assertEqual(list(Path(tmp).iterdir()), [])
            for oid, kind in [("A" * 40, "blob"), (GIT_WANTS["blob"], "tag"), ("short", "commit")]:
                with self.subTest(invalid_want=(oid, kind)):
                    self.assertRefused("git_want_invalid", cr.cap_git_want_request, oid, kind)
                    done = subprocess.run([sys.executable, "-B", str(SCRIPT), "--git-want-request", oid, kind], cwd=tmp, capture_output=True, timeout=30)
                    self.assertEqual((done.returncode, done.stdout), (2, b""))
                    self.assertTrue(done.stderr.startswith(b"ci-reading: git_want_invalid: "))
            done = subprocess.run([sys.executable, "-B", str(SCRIPT), "--git-want-request", GIT_WANTS["commit"], "commit"], cwd=tmp, capture_output=True, timeout=30)
            self.assertEqual((done.returncode, done.stdout, done.stderr), (0, (GIT_FIXTURES / "commit" / "request.bin").read_bytes(), b""))
        request = capture_request("objects")
        self.parse_request(request)
        prior = [
            {"round": 1, "wants_digest": H0, "verified_digest": CAPTURE_PROFILE},
            {"round": 1, "wants_digest": CAPTURE_PROFILE, "verified_digest": H0},
            {"round": 2, "wants_digest": H0, "verified_digest": H0},
        ]
        request["selection"].update(round=3, prior=prior)
        self.parse_request(request)
        for key, value in [
            ("round", 0), ("round", True), ("wants_digest", H0), ("prior", prior[::-1]),
            ("prior", prior + prior[-1:]), ("prior", prior[:2]), ("prior", prior[2:]), ("prior", []),
            ("prior", [dict(prior[0], round=3)]), ("prior", [dict(prior[0], verified_digest="f" * 64)]),
        ]:
            with self.subTest(objects_member=key, value=value):
                changed = copy.deepcopy(request)
                changed["selection"][key] = value
                self.assertRefused("capture_request_invalid", self.parse_request, changed)
        for path, obj in object_paths(request):
            for key in obj:
                with self.subTest(objects_path=path, missing=key):
                    changed = copy.deepcopy(request)
                    del at_path(changed, path)[key]
                    self.assertRefused("capture_request_invalid", self.parse_request, changed)
            with self.subTest(objects_path=path, extra=True):
                changed = copy.deepcopy(request)
                at_path(changed, path)["extra"] = "x"
                self.assertRefused("capture_request_invalid", self.parse_request, changed)
        changed = capture_request("objects")
        changed["selection"]["prior"] = prior[:1]
        self.assertRefused("capture_request_invalid", self.parse_request, changed)
        for key, value in [("oid", "A" * 40), ("oid", "1" * 39), ("kind", "tag")]:
            changed = capture_request("objects")
            changed["selection"]["wants"][0][key] = value
            changed["selection"]["wants_digest"] = cr.cap_h(cr.cap_jcs(changed["selection"]["wants"]))
            self.assertRefused("capture_request_invalid", self.parse_request, changed)
        with self.subTest("a large objects request at exactly 60000 characters passes; 60001 refuses"):
            changed = capture_request("objects")
            wants = [{"oid": f"{n:040x}", "kind": "blob"} for n in range(900)]
            changed["selection"].update(wants=wants, wants_digest=cr.cap_h(cr.cap_jcs(wants)))
            room = 60000 - len(cr.cap_jcs(changed).decode())
            self.assertGreaterEqual(room, 0)
            self.parse_request(changed, other_inputs_chars=room)
            self.assertRefused("capture_request_invalid", self.parse_request, changed, other_inputs_chars=room + 1)

    def test_O73_feasibility_end_and_member_shape(self):
        cr = self.cr
        reasons = ("volume_unknown", "retention_unknown", "schedule_unproved", "source_expired", "listing_capped", "volume_infeasible", "unit_oversized")
        for kind in ("supplementary", "window_b", "fallback_14d", "arrival"):
            for verdict in ("pass", "pending", "refused"):
                with self.subTest(kind=kind, verdict=verdict):
                    member = feasibility_member(verdict)
                    self.assertIs(cr.cap_check_feasibility(member, kind), member)
            self.assertRefused("feasibility_invalid", cr.cap_check_feasibility, None, kind)
        self.assertIsNone(cr.cap_check_feasibility(None, "objects"))
        self.assertRefused("feasibility_invalid", cr.cap_check_feasibility, feasibility_member(), "objects")
        for reason in reasons:
            for source in (None, "workflow/range"):
                with self.subTest(reason=reason, source=source):
                    member = feasibility_member("refused")
                    member["reasons"] = [{"code": reason, "source": source}]
                    cr.cap_check_feasibility(member, "arrival")
        member = feasibility_member("refused")
        for path, obj in object_paths(member):
            for key in obj:
                with self.subTest(path=path, missing=key):
                    changed = copy.deepcopy(member)
                    del at_path(changed, path)[key]
                    self.assertRefused("feasibility_invalid", cr.cap_check_feasibility, changed, "arrival")
            with self.subTest(path=path, extra=True):
                changed = copy.deepcopy(member)
                at_path(changed, path)["extra"] = 0
                self.assertRefused("feasibility_invalid", cr.cap_check_feasibility, changed, "arrival")
        for path, value in [
            (("verdict",), "accepted"), (("reasons", 0, "code"), "other"), (("reasons", 0, "source"), 1),
            (("reasons",), []), (("counts", "runs"), "1"), (("counts", "runs"), -1), (("counts", "runs"), True),
            (("retention", 0, "evidence_seq"), "1"), (("retention", 0, "evidence_seq"), -1),
            (("retention", 0, "retained_until"), "2027-03-01T00:00:00.1Z"),
            (("schedule", "before_earliest_expiry"), 1), (("schedule", "before_earliest_expiry"), "true"),
        ]:
            with self.subTest(refused_path=path, value=value):
                changed = copy.deepcopy(member)
                set_path(changed, path, value)
                self.assertRefused("feasibility_invalid", cr.cap_check_feasibility, changed, "arrival")
        for verdict in ("pass", "pending"):
            changed = feasibility_member(verdict)
            changed["reasons"] = member["reasons"]
            self.assertRefused("feasibility_invalid", cr.cap_check_feasibility, changed, "arrival")
        for path, obj in object_paths(feasibility_member("pending")):
            for key, value in obj.items():
                if type(value) is int or type(value) is bool or cr.cap_utc(value) is not None or key == "evidence_seq":
                    with self.subTest(unknown_path=path + (key,)):
                        changed = feasibility_member("pending")
                        set_path(changed, path + (key,), "unknown")
                        cr.cap_check_feasibility(changed, "arrival")
        for value in (None, "unknown", 0):
            changed = feasibility_member("pending")
            changed["retention"][0]["evidence_seq"] = value
            cr.cap_check_feasibility(changed, "arrival")
        self.assertEqual(set(cr.CAP_PHASES), {"feasibility", "discovery", "attempts", "jobs", "logs", "objects", "finalize", "complete"})
        self.assertEqual(len(set(cr.CAP_STOP_REASONS)), 17)
        self.assertIn("rerun_refused", cr.CAP_STOP_REASONS)
        self.assertIn("feasibility_counted", cr.CAP_STOP_REASONS)
        for reason, phase, bound, verdict in [
            ("feasibility_counted", "discovery", None, "pass"), ("feasibility_refused", "feasibility", None, "refused"),
            *[("stage_bound", "feasibility", bound, "pending") for bound in cr.CAP_STOP_BOUNDS],
            ("stage_bound", "objects", "source_wire", None),
        ]:
            with self.subTest(valid_end=(reason, phase, bound, verdict)):
                cr.cap_feasibility_end(reason, phase, bound, feasibility_member(verdict) if verdict else None)
        for reason, phase, bound, verdict in [
            ("feasibility_counted", "complete", None, "pass"), ("feasibility_counted", "discovery", None, "refused"),
            ("feasibility_refused", "discovery", None, "refused"), ("feasibility_refused", "feasibility", None, "pending"),
            ("stage_bound", "feasibility", None, "pending"), ("stage_bound", "feasibility", "source_time", "pass"),
            ("stage_bound", "feasibility", "other", "pending"), ("complete", "complete", "source_time", "pass"),
            ("feasibility_counted", "discovery", "source_time", "pass"), ("other", "discovery", None, "pass"),
            ("complete", "other", None, "pass"), ("feasibility_counted", "discovery", None, None),
        ]:
            with self.subTest(refused_end=(reason, phase, bound, verdict)):
                self.assertRefused("feasibility_invalid", cr.cap_feasibility_end, reason, phase, bound, feasibility_member(verdict) if verdict else None)

    def test_O61_actuals_reconcile_or_stay_bounded_unknown(self):
        cr = self.cr
        reconcile = cr.cap_reconcile_publication
        # Synthetic golden records and named mutations test accounting, not durability.
        golden = self.records()
        handoff = golden[0]["handoff"]
        job = {"run_id": "456", "run_attempt": 1, "job_id": "789"}
        fields = ("sends", "request_bytes", "response_header_bytes", "response_body_bytes", "core_units", "secondary_points")
        upper = {
            "sends": 5,
            "request_bytes": sum(r["max_request_bytes"] for r in handoff["reservations"]),
            "response_header_bytes": sum(r["max_response_bytes"] for r in handoff["reservations"]),
            "response_body_bytes": sum(r["max_response_bytes"] for r in handoff["reservations"]),
            "core_units": 1, "secondary_points": 1,
        }

        def accounting(records):
            return [canonical({
                "schema_version": 1, "tag": "ci-capture-publication", "line": canonical(record).decode(),
                "job": dict(job), "locator": {"log_member": "logs/capture.txt", "line_number": index},
            }) + b"\n" for index, record in enumerate(records, 1)]

        def observed(records):
            # A start is written before the wire, so it shows a reservation, not a send. Only an
            # end, or an uncertain record that moved bytes, shows a physical send, and only an
            # answered P5 shows its core unit and secondary point.
            sent = [r for r in records if r["kind"] == "end" or (r["kind"] == "uncertain" and any(r[key] for key in fields[1:4]))]
            answered = [r for r in sent if r["kind"] == "end" and r["publication_sequence"] == 5]
            return {
                "sends": len(sent),
                **{key: sum(r[key] for r in sent) for key in fields[1:4]},
                "core_units": len(answered),
                "secondary_points": len(answered),
            }

        complete = [copy.deepcopy(golden[0])]
        for reservation in handoff["reservations"]:
            sequence = reservation["publication_sequence"]
            start = copy.deepcopy(golden[1])
            start.update(
                publication_sequence=sequence, op=reservation["op"], host_class=reservation["host_class"], route_template=ROUTE_TEMPLATES[sequence],
                method=reservation["method"], writer="python" if sequence == 5 else "node",
                reservation={key: reservation[key] for key in golden[1]["reservation"]},
                start_ns=str(int(handoff["clock"]["t0_ns"]) + (4000 + sequence * 2) * SECOND_NS),
            )
            end = copy.deepcopy(golden[2])
            end.update(
                publication_sequence=sequence, op=reservation["op"], writer=start["writer"],
                end_ns=str(int(start["start_ns"]) + SECOND_NS),
                request_bytes=sequence * 100, response_header_bytes=sequence * 10, response_body_bytes=sequence,
            )
            complete.extend((start, end))
        close = copy.deepcopy(golden[-1])
        close.update(
            dispositions={str(n): "completed" for n in range(1, 5)},
            finish_ns=str(int(complete[-1]["end_ns"]) + SECOND_NS),
            retention={"state": "verified", "failure_code": None}, exit_reason="published",
        )
        complete.append(close)
        omitted = [copy.deepcopy(r) for r in complete if r["publication_sequence"] != 5]
        not_sent = dict(golden[5], at_ns=str(int(close["finish_ns"]) - 1), reason="not_admitted")
        omitted.insert(-1, not_sent)
        omitted[-1]["retention"] = {"state": "provisional", "failure_code": "not_admitted"}
        for parent, records in (("golden+complete-all-sends", complete), ("complete+P5-not-sent", omitted)):
            with self.subTest(parent=parent):
                total = observed(records)
                self.assertEqual(reconcile(accounting(records), job), {
                    "state": "exact", "lower": total, "upper": upper, "total": total, "reasons": [],
                })
                self.assertEqual(reconcile(accounting(records + records), job)["total"], total)

        variants = [
            ("golden", golden, "uncertain"),
            ("complete+P5-original-omitted", [r for r in complete if r["publication_sequence"] != 5], "missing_p5"),
            ("complete+P2-end-omitted", [r for r in complete if not (r["kind"] == "end" and r["publication_sequence"] == 2)], "missing_end"),
            ("complete+close-omitted", complete[:-1], "missing_close"),
            ("complete+handoff-omitted", complete[1:], "missing_handoff"),
        ]
        for member, value in (
            ("handoff_id", H0), ("profile_sha256", H0), ("purpose", "capture_proof"),
            ("t0_ns", str(int(handoff["clock"]["t0_ns"]) + 1)),
            ("run_attempt", 2), ("run_id", "457"),
        ):
            changed = copy.deepcopy(complete)
            changed[2][member] = value
            variants.append((f"complete+P1-end-{member}-changed", changed,
                             "job_mismatch" if member in ("run_id", "run_attempt") else "binding_mismatch"))
        for member in golden[1]["reservation"]:
            changed = copy.deepcopy(complete)
            changed[1]["reservation"][member] += 1
            variants.append((f"complete+P1-start-reservation-{member}-changed", changed, "reservation_mismatch"))
        for label, mutate, reason in (
            ("P1-end-before-start", lambda rs: rs[2].update(end_ns=str(int(rs[1]["start_ns"]) - 1)), "record_order"),
            ("P2-start-overlaps-P1", lambda rs: rs[3].update(start_ns=rs[1]["start_ns"]), "record_order"),
            ("close-before-P5-end", lambda rs: rs[-1].update(finish_ns=rs[-2]["end_ns"][:-1]), "record_order"),
            ("close-disposition-disagrees", lambda rs: rs[-1]["dispositions"].update({"1": "not_sent"}), "disposition_mismatch"),
            ("P1-actual-exceeds-reservation", lambda rs: rs[2].update(request_bytes=rs[1]["reservation"]["max_request_bytes"] + 1), "reservation_mismatch"),
            ("P1-combined-response-exceeds-reservation", lambda rs: rs[2].update(
                response_header_bytes=rs[1]["reservation"]["max_response_bytes"], response_body_bytes=1,
            ), "reservation_mismatch"),
            ("P5-both-sent-and-not-sent", lambda rs: rs.insert(-1, copy.deepcopy(not_sent)), "disposition_mismatch"),
            ("P5-sent-but-close-not-checked", lambda rs: rs[-1].update(retention={"state": "not_checked", "failure_code": None}), "disposition_mismatch"),
            ("P1-conflicting-end", lambda rs: rs.append(dict(rs[2], request_bytes=999)), "conflict"),
        ):
            changed = copy.deepcopy(complete)
            mutate(changed)
            variants.append(("complete+" + label, changed, reason))
        for label, records, reason in variants:
            with self.subTest(parent_mutation=label):
                result = reconcile(accounting(records), job)
                self.assertEqual(set(result), {"state", "lower", "upper", "total", "reasons"})
                self.assertEqual(result["state"], "unknown")
                self.assertIsNone(result["total"])
                self.assertIn(reason, result["reasons"])
                self.assertEqual(result["upper"], upper if reason != "missing_handoff" else {
                    "sends": 6, "request_bytes": PUBLICATION_WIRE_BYTES,
                    "response_header_bytes": PUBLICATION_WIRE_BYTES, "response_body_bytes": PUBLICATION_WIRE_BYTES,
                    "core_units": 1, "secondary_points": 1,
                })
                if result["lower"] is not None:
                    self.assertEqual(set(result["lower"]), set(fields))
                    self.assertTrue(all(0 <= result["lower"][key] <= result["upper"][key] for key in fields))
                if label == "golden":
                    self.assertEqual(result["lower"], observed(golden))
                if label.endswith("P1-conflicting-end"):
                    self.assertEqual(result["lower"]["sends"], 5)
                    self.assertEqual(result["lower"]["request_bytes"], observed(complete)["request_bytes"] - complete[2]["request_bytes"])
        with self.subTest("complete+envelope-job-mismatch"):
            lines = accounting(complete)
            envelope = json.loads(lines[2])
            envelope["job"]["job_id"] = "790"
            lines[2] = canonical(envelope) + b"\n"
            self.assertIn("job_mismatch", reconcile(lines, job)["reasons"])
        with self.subTest("no-originals+no-zero-assumption"):
            result = reconcile([], job)
            self.assertIsNone(result["lower"])
            self.assertIsNone(result["total"])
            self.assertIn("missing_handoff", result["reasons"])
        with self.subTest("complete+handoff-omitted-retains-observations"):
            self.assertEqual(reconcile(accounting(complete[1:]), job)["lower"], observed(complete))
        with self.subTest("complete+conflicting-sealed-handoff-reservation"):
            other = copy.deepcopy(complete[0])
            other["handoff"]["reservations"][0]["max_request_bytes"] += 100
            rehash(other["handoff"])
            other["handoff_id"] = other["handoff"]["handoff_id"]
            result = reconcile(accounting(complete + [other]), job)
            self.assertEqual(result["state"], "unknown")
            self.assertIsNone(result["total"])
            self.assertIn("conflict", result["reasons"])
            self.assertEqual(result["upper"], dict(upper, request_bytes=upper["request_bytes"] + 100))
        with self.subTest("complete+fixture-sixth-send"):
            fixture = copy.deepcopy(complete)
            sealed = handoff_for("fixture")
            fixture[0]["handoff"] = sealed
            for record in fixture:
                record.update(purpose="fixture", handoff_id=sealed["handoff_id"])
            start = dict(fixture[1], publication_sequence=6, op="twirp_error", route_template=ROUTE_TEMPLATES[6],
                         start_ns=fixture[-1]["finish_ns"])
            end = dict(fixture[2], publication_sequence=6, op="twirp_error",
                       end_ns=str(int(start["start_ns"]) + SECOND_NS))
            fixture[-1]["dispositions"]["6"] = "completed"
            fixture[-1]["finish_ns"] = str(int(end["end_ns"]) + SECOND_NS)
            fixture[-1:-1] = [start, end]
            result = reconcile(accounting(fixture), job)
            self.assertEqual(result["state"], "exact", result["reasons"])
            self.assertEqual(result["total"], observed(fixture))
            self.assertEqual(result["upper"]["sends"], 6)
            missing_six = [r for r in fixture if r["publication_sequence"] != 6]
            self.assertEqual(reconcile(accounting(missing_six), job)["state"], "unknown")
        with self.subTest("complete+lifecycle-T0-mismatch"):
            line = cr.cap_accounting_line(
                "ci-capture-lifecycle", canonical(dict(self.lifecycle()[0], t0_ns="1")).decode(),
                job, {"log_member": "logs/capture.txt", "line_number": 100},
            )
            self.assertIn("binding_mismatch", reconcile(accounting(complete) + [line], job)["reasons"])

        p1_zero_uncertain = dict(
            golden[4], publication_sequence=1, op="create", end_ns=complete[2]["end_ns"],
            request_bytes=0, response_header_bytes=0, response_body_bytes=0,
        )
        p5_uncertain = dict(
            golden[4], writer="python", publication_sequence=5, op="retention", end_ns=complete[10]["end_ns"],
            request_bytes=complete[10]["request_bytes"], response_header_bytes=0, response_body_bytes=0,
        )
        for label, records in (
            ("golden-handoff+P1-start-only", [golden[0], golden[1]]),
            ("golden-handoff+P5-start-only", [golden[0], complete[9]]),
            ("complete+P2-end-omitted", complete[:4] + complete[5:]),
            ("complete+P5-end-omitted", complete[:10] + complete[11:]),
            ("complete+P5-end-replaced-by-uncertain-with-bytes", complete[:10] + [p5_uncertain] + complete[11:]),
            ("complete+P1-end-replaced-by-zero-byte-uncertain", complete[:2] + [p1_zero_uncertain] + complete[3:]),
        ):
            with self.subTest(lower_bound=label):
                result = reconcile(accounting(records), job)
                self.assertEqual(result["state"], "unknown")
                self.assertIsNone(result["total"])
                expected = observed(records)
                self.assertEqual(result["lower"], expected if expected["sends"] else None)
        with self.subTest(lower_bound="complete+P5-conflicting-end"):
            records = complete + [dict(complete[10], request_bytes=complete[10]["request_bytes"] + 1)]
            result = reconcile(accounting(records), job)
            self.assertIn("conflict", result["reasons"])
            self.assertIsNone(result["total"])
            # Two different answers of P5 prove that it was answered, not what it moved.
            self.assertEqual(result["lower"], {
                key: observed(complete)[key] - (complete[10][key] if key in fields[1:4] else 0) for key in fields
            })

        for tag, original in (
            ("ci-capture-publication", canonical(golden[1]).decode()),
            ("ci-capture-lifecycle", canonical(self.lifecycle()[0]).decode()),
        ):
            with self.subTest(accounting_tag=tag):
                locator = {"log_member": "logs/capture.txt", "line_number": 1}
                envelope = {"schema_version": 1, "tag": tag, "line": original, "job": dict(job), "locator": locator}
                self.assertIs(cr.cap_check_accounting_line(envelope), envelope)
                self.assertEqual(cr.cap_accounting_line(tag, original, job, locator), canonical(envelope) + b"\n")
                for path, value in (
                    (("schema_version",), True), (("tag",), "other"), (("line",), original + " "),
                    (("line",), '{"schema_version":1,"schema_version":1}'), (("line",), "[]"),
                    (("job", "run_id"), 456), (("job", "run_attempt"), 0), (("job", "job_id"), "01"),
                    (("locator", "log_member"), ""), (("locator", "line_number"), False),
                ):
                    invalid = copy.deepcopy(envelope)
                    set_path(invalid, path, value)
                    self.assertRefused("accounting_invalid", cr.cap_check_accounting_line, invalid)
                for path, obj in object_paths(envelope):
                    for member in obj:
                        invalid = copy.deepcopy(envelope)
                        del at_path(invalid, path)[member]
                        self.assertRefused("accounting_invalid", cr.cap_check_accounting_line, invalid)
                    invalid = copy.deepcopy(envelope)
                    at_path(invalid, path)["extra"] = None
                    self.assertRefused("accounting_invalid", cr.cap_check_accounting_line, invalid)

        # Shape checks make no file, identity, durability or evidence-verification claim.
        file_ref = {"path": "evidence.json", "length": 0, "sha256": H0}
        manifest = {
            "schema_version": 1, "proof": "capture", "label": "actual",
            "target": {
                "repository": "cybermonklabs/legion", "repository_id": "1146927990",
                "workflow_path": ".github/workflows/ci-reading.yaml", "run_id": "456", "run_attempt": 1,
                "job_id": "789", "head_sha": "1" * 40, "ref": "legion/ci-reading-proof", "event": "workflow_dispatch",
            },
            "harvest": {
                "run_id": "460", "run_attempt": 1, "artifact_id": "461", "artifact_digest": H0,
                **{key: dict(file_ref) for key in ("report", "accounting", "census")},
            },
            "dispatch_audit": dict(file_ref),
            "readback": {key: dict(file_ref) for key in ("list", "zip", "run", "attempt", "journal")},
            "identity": {
                "daemon_source_revision": "2" * 40, "configuration_revision": "3" * 40,
                "app_role": "tester", "app_id": "123", "app_slug": "example-app",
                "pairs_file": dict(file_ref), "routed_dir": "example-owner", "mint_owner": "example-owner",
                "pinned_installation": None, "serving_daemon": {"project": "example", "process": "worker-1"},
                "readback_started_at": "2026-12-09T19:48:00.000000001Z",
                "readback_ended_at": "2026-12-09T19:49:00.000000001Z",
                "log_query": "example query", "log_read_at": "2026-12-09T20:00:00Z",
                "rate_readings": dict(file_ref),
            },
        }
        for proof in ("transport_proof", "capture", "capture_proof", "job_timeout_proof"):
            variant = copy.deepcopy(manifest)
            variant["proof"] = proof
            if proof == "job_timeout_proof":
                variant.update(readback=None, identity=None)
            with self.subTest(manifest_proof=proof):
                self.assertIs(cr.cap_check_evidence_manifest(variant), variant)
                for key in ("readback", "identity"):
                    invalid = copy.deepcopy(variant)
                    invalid[key] = manifest[key] if proof == "job_timeout_proof" else None
                    self.assertRefused("manifest_invalid", cr.cap_check_evidence_manifest, invalid)
        for path, obj in object_paths(manifest):
            for member in obj:
                invalid = copy.deepcopy(manifest)
                del at_path(invalid, path)[member]
                self.assertRefused("manifest_invalid", cr.cap_check_evidence_manifest, invalid)
            invalid = copy.deepcopy(manifest)
            at_path(invalid, path)["extra"] = None
            self.assertRefused("manifest_invalid", cr.cap_check_evidence_manifest, invalid)
        for path, value in (
            (("schema_version",), True), (("proof",), "fixture"), (("label",), "synthetic"),
            (("target", "run_attempt"), 0), (("target", "repository_id"), 123),
            (("target", "head_sha"), H0), (("target", "repository"), "not-a-repository"),
            (("harvest", "artifact_digest"), "a" * 64), (("dispatch_audit", "length"), -1),
            (("readback", "zip", "sha256"), "a" * 64), (("readback", "zip", "path"), ""),
            (("identity", "app_id"), 123), (("identity", "pinned_installation"), "01"),
            (("identity", "readback_started_at"), "not-time"), (("identity", "serving_daemon", "process"), None),
        ):
            invalid = copy.deepcopy(manifest)
            set_path(invalid, path, value)
            self.assertRefused("manifest_invalid", cr.cap_check_evidence_manifest, invalid)

    def test_O66_readback_trace_sanitizer(self):
        cr = self.cr
        sanitize = cr.cap_sanitize_readback_trace
        fixture_dir = GOLDEN_DIR / "readback-trace"
        names = ("list.verbose", "run.verbose", "attempt.verbose", "zip.verbose")
        provenance_bytes = (fixture_dir / "provenance.json").read_bytes()
        provenance = json.loads(provenance_bytes)
        self.assertEqual(provenance_bytes, canonical(provenance))
        self.assertEqual(provenance["label"], "captured-shape/redacted")
        self.assertEqual(len(provenance["commands"]), 5)
        for ref in provenance["files"]:
            data = (fixture_dir / ref["path"]).read_bytes()
            self.assertEqual(len(data), ref["length"])
            self.assertEqual("sha256:" + hashlib.sha256(data).hexdigest(), ref["sha256"])
        text = "".join((fixture_dir / name).read_text() for name in names)
        journal = sanitize(text)
        self.assertEqual(set(journal), {"schema_version", "complete", "unknown", "calls"})
        self.assertEqual(journal["schema_version"], 1)
        self.assertTrue(journal["complete"], journal["unknown"])
        self.assertEqual(journal["unknown"], [])
        calls = journal["calls"]
        self.assertEqual([c["seq"] for c in calls], [1, 2, 3, 4, 5])
        self.assertEqual([c["host_class"] for c in calls], ["api"] * 4 + ["storage"])
        self.assertEqual([c["status"] for c in calls], [200, 200, 200, 302, 200])
        self.assertEqual([c["redirect_of"] for c in calls], [None, None, None, None, 4])
        self.assertEqual([c["took_ns"] for c in calls], ["294752031", "269406044", "394653762", "394661352", "344053190"])
        self.assertEqual(calls[0]["started_at"], "2026-12-09T19:48:11.625962878Z")
        self.assertEqual(calls[0]["route"], "/repos/cybermonklabs/legion/actions/runs/48367370533/artifacts?name&per_page")
        self.assertEqual(calls[-1]["route"], "<storage>")
        for call, (remaining, used) in zip(calls[:4], ((13926, 1074), (14256, 744), (14255, 745), (13920, 1080))):
            self.assertEqual(call["rate"], {
                "limit": 15000, "remaining": remaining, "used": used, "reset": 1796847902, "resource": "core",
            })
        self.assertIsNone(calls[-1]["rate"])
        for call, length in zip(calls, (None, None, None, 0, 981)):
            self.assertEqual(set(call), {
                "seq", "host_class", "method", "route", "status", "started_at", "took_ns", "request_header_bytes",
                "response_header_bytes", "response_body_bytes", "byte_reasons", "rate", "redirect_of",
            })
            self.assertEqual(call["method"], "GET")
            self.assertIsNone(call["request_header_bytes"])
            self.assertIsNone(call["response_header_bytes"])
            self.assertEqual(call["response_body_bytes"], length)
            self.assertEqual(call["byte_reasons"], {
                **{"request_header_bytes": "not_observed", "response_header_bytes": "not_observed"},
                **({"response_body_bytes": "not_observed"} if length is None else {}),
            })
        # The captured storage request line ends after its redacted path, with no version.
        storage_request = (fixture_dir / "zip.verbose").read_text().split("> GET ")[-1].splitlines()[0]
        self.assertNotIn("HTTP/", storage_request)
        self.assertEqual(calls[-1]["method"], "GET")
        safe_bytes = canonical(journal)
        for forbidden in (b"REDACTED", b"Location", b"Authorization", "█".encode(), b"ci-reader-mode", b"=100"):
            self.assertNotIn(forbidden, safe_bytes)
        # Bodies and every query value are canaries, not evidence retained by the sanitizer.
        planted = text.replace("?REDACTED", "?secret=QUERY_SENTINEL").replace('"total_count":', '"BODY_SENTINEL":')
        self.assertNotIn(b"QUERY_SENTINEL", canonical(sanitize(planted)))
        self.assertNotIn(b"BODY_SENTINEL", canonical(sanitize(planted)))
        blocks = text.split("* Request at ")
        missing_hop = "* Request at ".join(blocks[:-1])
        variants = [
            ("captured+storage-hop-removed", missing_hop, "missing_hop", 4),
            ("captured+api-host-renamed", text.replace("api.github.com", "other.example.invalid"), "unknown_host", 5),
            ("captured+required-rate-header-removed", "\n".join(line for line in text.split("\n") if not line.lower().startswith("< x-ratelimit-reset:")), "rate_headers_missing", 5),
            ("captured+garbage-line-inserted", "GARBAGE_SENTINEL\n" + text, "unparsable_line", 5),
            ("captured+truncated-last-block", text.rsplit("* Request took ", 1)[0], "unparsable_line", 5),
            ("captured+body-garbage-inserted", text.replace('"total_count":', 'GARBAGE_SENTINEL\n"total_count":'), "unparsable_line", 5),
        ]
        for label, variant, reason, count in variants:
            with self.subTest(parent_mutation=label):
                result = sanitize(variant)
                self.assertFalse(result["complete"])
                self.assertIn(reason, [entry["code"] for entry in result["unknown"]])
                self.assertEqual(len(result["calls"]), count)
                self.assertNotIn(b"GARBAGE_SENTINEL", canonical(result))
                if reason == "unparsable_line":
                    self.assertTrue(all(set(entry) == {"code", "line_number"} for entry in result["unknown"] if entry["code"] == reason))
        for duration, ns in (("342µs", "342000"), ("1.2s", "1200000000"), ("1m2.000000003s", "62000000003")):
            with self.subTest(parent_mutation="captured+duration-" + duration):
                changed = text.replace("294.752031ms", duration)
                self.assertEqual(sanitize(changed)["calls"][0]["took_ns"], ns)
        for header in ("remaining", "used"):
            changed = "\n".join(line for line in text.split("\n") if not line.lower().startswith("< x-ratelimit-" + header + ":"))
            result = sanitize(changed)
            self.assertTrue(result["complete"])
            self.assertIsNone(result["calls"][0]["rate"][header])
        with self.subTest("empty-trace-is-not-a-complete-traversal"):
            self.assertFalse(sanitize("")["complete"])

        with tempfile.TemporaryDirectory(dir=os.environ.get("TMPDIR")) as directory:
            raw = Path(directory) / "trace.raw"
            out = Path(directory) / "journal.json"
            for label, variant, expected in (
                ("captured", text, 0), ("captured+storage-hop-removed", missing_hop, 3),
            ):
                with self.subTest(cli=label):
                    raw.write_text(variant)
                    result = subprocess.run(
                        [sys.executable, "-B", str(SCRIPT), "--sanitize-readback-trace", str(raw), "--readback-journal-out", str(out)],
                        capture_output=True, timeout=15, cwd=HERE,
                    )
                    self.assertEqual(result.returncode, expected, result.stderr.decode())
                    self.assertEqual(result.stdout, b"")
                    self.assertEqual(result.stderr, b"")
                    self.assertEqual(out.read_bytes(), canonical(sanitize(variant)) + b"\n")
            for args in (
                ["--sanitize-readback-trace", str(raw)],
                ["--readback-journal-out", str(out)],
                ["--sanitize-readback-trace", str(raw), "--readback-journal-out", str(out), "--proof-control", str(raw)],
                ["--sanitize-readback-trace", str(raw), "--readback-journal-out", str(out), "--other"],
            ):
                result = subprocess.run([sys.executable, "-B", str(SCRIPT), *args], capture_output=True, timeout=15, cwd=HERE)
                self.assertEqual(result.returncode, 2)
                self.assertEqual(result.stdout, b"")
                self.assertIn(b"argv_invalid", result.stderr)


if __name__ == "__main__":
    unittest.main()
