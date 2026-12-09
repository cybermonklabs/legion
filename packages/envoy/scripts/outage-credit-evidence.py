#!/usr/bin/env python3
"""The data-only validator of the two deployment checks of the broker's outage-credit change, which
replaces the broker's recovery lease rewrites with one outage row.

--mode readers (c-readers-deployed, before the writer merges): every active and terminating serving
broker pod, and the selected rollback image, run a build that holds the outage-aware readers (the
renewals merge), the roll is complete, every database-serving home is in the target catalog, and the
broker README records the outage-reader rollback floor.

--mode production (c-production, after the writer deploys): every serving build holds the writer
merge, the <old> of the writer's pin move holds the renewals merge, the floor still stands, and the
Cloud Monitoring samples of the beat-write series for one hour are complete and classify each
natural recovery.

It reads files other systems wrote, and runs `git merge-base --is-ancestor` in the checkout that
holds it; it reads no cluster, database, log or metrics port and calls no other network.
packages/envoy/scripts/README.md, "outage-credit-evidence.py", names each input's source, the
output and the exit codes. The evaluation (`evaluate`) is a function of the parsed inputs
(`read_inputs`) and of a `contains(ancestor, commit)` callable, so its tests run without the
command line or git.
"""
import argparse
import hashlib
import json
import math
import os
import re
import statistics
import subprocess
import sys
from datetime import datetime, timedelta, timezone

SCHEMA = "legion.outage-credit-evidence.v1"
SERVING_SCHEMA = "legion.serving.v1"
DERIVATION_SCHEMA = "legion.serving.derivation.v1"
WIRING_SCHEMA = "agent-infra.broker-wiring.v1"
BROKER_KEY = "broker.prod.server"
REPO = "cybermonklabs/legion"
REPO_URI = "https://github.com/cybermonklabs/legion"
FLOOR_LEAD = "**How far back a rollback may pin.**"
INTERVAL_SECONDS = 3600
# A gap between two points of a series, or at either end of the interval, longer than this many
# times the series' median spacing is a scrape the interval lost.
GAP_FACTOR = 2.5

ROWS = "broker_outage_beat_rows"
START = "broker_outage_beat_start_timestamp_seconds"
END = "broker_outage_beat_end_timestamp_seconds"
LEASE = "broker_outage_beat_lease_seconds"
OBSERVED = "broker_outage_beat_observed"
TABLES = ("broker_outages", "enrollments")
OPERATIONS = ("insert", "update", "delete")


def rows_key(table, operation):
    """The name of one rows series, as the reasons print it."""
    return f'{ROWS}{{table="{table}",operation="{operation}"}}'


ROW_KEYS = tuple(rows_key(table, operation) for table in TABLES for operation in OPERATIONS)
# The ten series each serving process exports.
BEAT_KEYS = ROW_KEYS + (START, END, LEASE, OBSERVED)
BEAT_NAMES = frozenset((ROWS, START, END, LEASE, OBSERVED))
# The writes of one recorded gap: one outage row inserted, and no enrollment row touched (a
# same-value UPDATE counts as an update).
EXPECTED_ROWS = {rows_key(table, operation): 1 if (table, operation) == ("broker_outages", "insert") else 0
                 for table in TABLES for operation in OPERATIONS}

READERS = ("all_digests", "empty_terminating_set", "same_roll", "source_ancestry", "pin_commits_match",
           "selected_rollback", "floor", "all_homes")
PRODUCTION = ("all_digests", "empty_terminating_set", "same_roll", "all_homes", "writer_source",
              "selected_rollback", "pin_commits_match", "floor", "interval", "all_processes",
              "scrape_coverage", "one_recorder", "write_counts", "ordered_gap", "writer_cap", "unobserved")
EXIT = {"pass": 0, "fail": 1, "pending": 3}

SHA_RE = re.compile(r"[0-9a-f]{40}")
DIGEST_RE = re.compile(r"sha256:[0-9a-f]{64}")
IMAGE_RE = re.compile(r"ghcr\.io/cybermonklabs/legion/envoy@(sha256:[0-9a-f]{64})")
TIME_RE = re.compile(r"(\d{4})-(\d\d)-(\d\d)T(\d\d):(\d\d):(\d\d)(?:\.(\d+))?(Z|[+-]\d\d:\d\d)")
LOG_STAMP_RE = re.compile(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z) ")
ANSI_RE = re.compile(r"\x1b\[[0-9;?]*[A-Za-z]")
HEADING_RE = re.compile(r"#{1,6}(?:\s|$)")
HEX_TOKEN_RE = re.compile(r"(?<![0-9A-Za-z])[0-9a-fA-F]{7,40}(?![0-9A-Za-z])")
METRIC_RE = re.compile(r"prometheus\.googleapis\.com/([^/]+)/gauge")
PIN_LINE_RE = re.compile(r"(?:- )?broker/Pulumi\.prod\.yaml: (\S+): (\S+) -> (\S+?)(?: \([^()]*\))?")
KEY_RE = re.compile(r"(\S+?):(?:\s+(.*))?")
CONTROL_RE = re.compile(r"[\x00-\x1f\x7f]")
EPOCH = datetime(1970, 1, 1, tzinfo=timezone.utc)


class UsageError(Exception):
    """A command line the script refuses: it exits 2 and writes no --out."""


class Refusal(Exception):
    """An input without its shape, or a fact a predicate cannot read: the predicate fails with it."""


class AncestryError(Exception):
    """git could not say whether one commit holds another; a predicate that asked fails."""

    def __init__(self, commit):
        super().__init__(f"commit {commit} is not in the checkout's history")
        self.commit = commit


def parse_time(text):
    """An RFC 3339 time as microseconds since the epoch; ValueError for anything else."""
    match = TIME_RE.fullmatch(text) if isinstance(text, str) else None
    if not match:
        raise ValueError(f"{text!r} is no RFC 3339 time")
    year, month, day, hour, minute, second = (int(group) for group in match.groups()[:6])
    fraction, zone = match.group(7) or "", match.group(8)
    offset = timedelta(0)
    if zone != "Z":
        offset = (1 if zone[0] == "+" else -1) * timedelta(hours=int(zone[1:3]), minutes=int(zone[4:6]))
    moment = datetime(year, month, day, hour, minute, second, int((fraction + "000000")[:6]),
                      tzinfo=timezone(offset))
    return (moment - EPOCH) // timedelta(microseconds=1)


def format_time(micros):
    moment = EPOCH + timedelta(microseconds=micros)
    text = moment.strftime("%Y-%m-%dT%H:%M:%S")
    if moment.microsecond:
        text += "." + f"{moment.microsecond:06d}".rstrip("0")
    return text + "Z"


def number(value):
    """A gauge value as the reasons and the evidence print it (JSON holds no NaN)."""
    return str(int(value)) if math.isfinite(value) and value == int(value) else repr(value)


def printable(text):
    """Text from an input with each control character written as \\x<hh>, so none starts a line."""
    return CONTROL_RE.sub(lambda match: f"\\x{ord(match.group()):02x}", text)


def replicaset_of(pod):
    """A pod's ReplicaSet: Kubernetes names a pod <replicaset>-<suffix>."""
    return pod.rsplit("-", 1)[0]


_KINDS = {str: "a string", bool: "a boolean", list: "a list", dict: "an object"}


def _get(obj, key, kind, where):
    if not isinstance(obj, dict) or key not in obj:
        raise Refusal(f"{where} has no {key}")
    value = obj[key]
    if not isinstance(value, kind):
        raise Refusal(f"{where}.{key} is not {_KINDS[kind]}")
    return value


def _time(obj, key, where):
    text = _get(obj, key, str, where)
    try:
        return parse_time(text)
    except ValueError:
        raise Refusal(f"{where}.{key} {text!r} is no RFC 3339 time") from None


def _json(lines, where):
    try:
        return json.loads("".join(lines))
    except ValueError as error:
        raise Refusal(f"{where} is not JSON: {error}") from None


# The inputs.

class _Lines:
    """A file's lines, decoded, with every byte read fed to the file's sha256."""

    def __init__(self, handle, path):
        self.handle = handle
        self.path = path
        self.sha256 = hashlib.sha256()

    def __iter__(self):
        for count, raw in enumerate(self.handle, 1):
            self.sha256.update(raw)
            try:
                yield raw.decode("utf-8")
            except UnicodeDecodeError:
                raise Refusal(f"{self.path}: line {count} is not UTF-8") from None

    def drain(self):
        for raw in self.handle:
            self.sha256.update(raw)


class Inputs:
    """Each input parsed, or the Refusal its file earned, and each file's path and sha256."""

    def __init__(self):
        self.files = {}
        self._values = {}

    def read(self, name, flag, path, parse):
        try:
            with open(path, "rb") as handle:
                lines = _Lines(handle, path)
                try:
                    value = parse(lines, path)
                except Refusal as refusal:
                    value = refusal
                lines.drain()
        except OSError as error:
            raise UsageError(f"{flag} {path}: {error.strerror or error}") from None
        self.files[name] = {"path": path, "sha256": lines.sha256.hexdigest()}
        self._values[name] = value

    def given(self, name):
        return name in self._values

    def need(self, name):
        value = self._values[name]
        if isinstance(value, Refusal):
            raise Refusal(str(value))
        return value


def read_inputs(*, serving, wiring, roll, pulumi_prod, pin_commits, broker_readme,
                rollback_attestation=None, monitoring=None):
    """Read and parse each input file; UsageError when a path cannot be read."""
    inputs = Inputs()
    inputs.read("serving", "--serving", serving, parse_serving)
    inputs.read("wiring", "--wiring", wiring, parse_wiring)
    inputs.read("roll", "--roll", roll, Roll)
    inputs.read("pulumi_prod", "--pulumi-prod", pulumi_prod, parse_pulumi)
    inputs.read("pin_commits", "--pin-commits", pin_commits, parse_pin_commits)
    inputs.read("broker_readme", "--broker-readme", broker_readme, Readme)
    if rollback_attestation is not None:
        inputs.read("rollback_attestation", "--rollback-attestation", rollback_attestation, parse_attestation)
    if monitoring is not None:
        inputs.read("monitoring", "--monitoring", monitoring, parse_monitoring)
    return inputs


def parse_serving(lines, path):
    """The legion.serving.v1 envelope, from its JSON or from the one ```json block of the
    serving-revisions.md form, read a line at a time."""
    where = f"serving {path}"
    form = None
    parts = []
    fence = None
    blocks = 0
    for count, line in enumerate(lines, 1):
        if form is None:
            head = line.lstrip("\ufeff").strip()
            if not head:
                continue
            form = "json" if head.startswith("{") else "markdown"
        if form == "json":
            parts.append(line)
            continue
        bare = line.rstrip("\r\n")
        if fence is None:
            if bare == "```json":
                blocks += 1
                if blocks > 1:
                    raise Refusal(f"{where} opens a second ```json block at line {count}; the form holds one")
                fence = "json"
            elif bare.startswith("```"):
                fence = "other"
        elif bare == "```":
            fence = None
        elif fence == "json":
            parts.append(line)
    if form is None:
        raise Refusal(f"{where} is empty")
    if form == "markdown" and blocks == 0:
        raise Refusal(f"{where} holds no ```json block")
    if fence == "json":
        raise Refusal(f"{where}: its ```json block is not closed")
    return Serving(_json(parts, where), path)


class Derivation:
    """One legion.serving.derivation.v1 record: each of its digests names the same build."""

    def __init__(self, record):
        self.digests = {record.get(key) for key in ("image_digest", "platform_digest", "index_digest")
                        if isinstance(record.get(key), str)}
        self.commit = record.get("commit")
        self.repo = record.get("repo")
        self.valid = (isinstance(self.commit, str) and SHA_RE.fullmatch(self.commit) is not None
                      and self.repo == REPO)


class Serving:
    def __init__(self, envelope, path):
        self.where = where = f"serving {path}"
        if not isinstance(envelope, dict):
            raise Refusal(f"{where} is not a JSON object")
        if envelope.get("schema") != SERVING_SCHEMA:
            raise Refusal(f"{where} has schema {envelope.get('schema')!r}, not {SERVING_SCHEMA}")
        self.envelope = envelope
        rows = [row for row in _get(envelope, "current", list, where)
                if isinstance(row, dict) and row.get("key") == BROKER_KEY]
        if len(rows) != 1:
            raise Refusal(f"{where} holds {len(rows)} current rows of key {BROKER_KEY}, not one")
        self.row = rows[0]
        self.row_where = f"{where} row {BROKER_KEY}"
        self.instances = []
        for index, instance in enumerate(_get(self.row, "instances", list, self.row_where)):
            at = f"{self.row_where} instances[{index}]"
            pod = _get(instance, "pod_name", str, at)
            digest = _get(instance, "image_digest", str, at)
            if not DIGEST_RE.fullmatch(digest):
                raise Refusal(f"{at}.image_digest {digest!r} is no sha256 digest")
            self.instances.append({"pod": pod, "uid": instance.get("pod_uid"), "digest": digest})

    def digests(self):
        """The distinct digests the serving pods run, in the order the row lists them."""
        return list(dict.fromkeys(instance["digest"] for instance in self.instances))

    def time(self, key):
        return _time(self.row, key, self.row_where)

    def membership(self):
        entries = []
        for index, entry in enumerate(_get(self.row, "serving_membership", list, self.row_where)):
            at = f"{self.row_where} serving_membership[{index}]"
            conditions = _get(entry, "conditions", dict, at)
            entries.append({"uid": entry.get("pod_uid"),
                            "terminating": _get(conditions, "terminating", bool, at + ".conditions")})
        return entries

    def derivations(self):
        return [Derivation(record) for record in _get(self.envelope, "derivations", list, self.where)
                if isinstance(record, dict) and record.get("schema") == DERIVATION_SCHEMA]

    def quarantined(self):
        records = {}
        for index, record in enumerate(_get(self.envelope, "quarantined_records", list, self.where)):
            digest = _get(record, "digest", str, f"{self.where} quarantined_records[{index}]")
            records[digest] = record.get("reason") if isinstance(record.get("reason"), str) else ""
        return records

    def broker_target(self):
        """The inventory target of the broker row: (cluster, namespace, workload)."""
        targets = [target for target in _get(self.envelope, "inventory", list, self.where)
                   if isinstance(target, dict) and target.get("key") == BROKER_KEY]
        if len(targets) != 1:
            raise Refusal(f"{self.where} holds {len(targets)} inventory targets of key {BROKER_KEY}, not one")
        return self.target(targets[0], f"{self.where} inventory target {BROKER_KEY}")

    def broker_targets(self):
        """Every inventory target of program broker, as (cluster, namespace, workload)."""
        return {self.target(target, f"{self.where} inventory[{index}]")
                for index, target in enumerate(_get(self.envelope, "inventory", list, self.where))
                if isinstance(target, dict) and target.get("program") == "broker"}

    @staticmethod
    def target(target, at):
        return (_get(target, "cluster", str, at), _get(target, "namespace", str, at),
                _get(target, "workload", str, at))


def parse_wiring(lines, path):
    where = f"wiring {path}"
    census = _json(lines, where)
    if not isinstance(census, dict):
        raise Refusal(f"{where} is not a JSON object")
    if census.get("schema") != WIRING_SCHEMA:
        raise Refusal(f"{where} has schema {census.get('schema')!r}, not {WIRING_SCHEMA}")
    homes = []
    for index, namespace in enumerate(_get(census, "namespaces", list, where)):
        at = f"{where} namespaces[{index}]"
        home = {"cluster": _get(namespace, "cluster", str, at),
                "namespace": _get(namespace, "namespace", str, at), "deployments": []}
        for deployment_index, deployment in enumerate(_get(namespace, "deployments", list, at)):
            deployment_at = f"{at} deployments[{deployment_index}]"
            candidates = _get(deployment, "candidates", dict, deployment_at)
            pods = []
            for pod_index, pod in enumerate(_get(candidates, "pods", list, deployment_at + ".candidates")):
                pod_at = f"{deployment_at} candidates.pods[{pod_index}]"
                containers = _get(_get(pod, "wiring", dict, pod_at), "containers", list, pod_at + ".wiring")
                pods.append({
                    "name": _get(pod, "name", str, pod_at),
                    "replicaset": _get(pod, "replicaset", str, pod_at),
                    "ending": _get(pod, "ending", bool, pod_at),
                    "serving_endpoint": _get(pod, "serving_endpoint", bool, pod_at),
                    # A container that names a database instance or a database URL reaches a database.
                    "database": any(isinstance(container, dict)
                                    and (container.get("instance_targets") or container.get("database_url"))
                                    for container in containers),
                })
            home["deployments"].append({"name": _get(deployment, "name", str, deployment_at),
                                        "revision": _get(deployment, "revision", str, deployment_at),
                                        "pods": pods})
        homes.append(home)
    return {"path": path, "complete": _get(census, "complete", bool, where), "homes": homes}


class Roll:
    """The old_broker_roll_reads readback of the broker apply, as the job log prints it."""

    LINES = {
        "profiles": (r"profiles-sha256 ([0-9a-f]{64}), revision (\d+), current ReplicaSet (\S+)",
                     "profiles-sha256 <sha256>, revision <n>, current ReplicaSet <name>"),
        "not_ending": (r"pods not ending (\d+): (\d+) in the current ReplicaSet, (\d+) in another",
                       "pods not ending <n>: <a> in the current ReplicaSet, <b> in another"),
        "ending": (r"pods ending \(deletionTimestamp set\) (\d+)", "pods ending (deletionTimestamp set) <n>"),
        "wait_start": (r"start (\S+): (\d+) pods? ending", "start <time>: <n> pods ending"),
        "wait_end": (r"end (\S+): (\d+) pods? ending(?:;.*)?", "end <time>: <n> pods ending; ..."),
    }

    def __init__(self, lines, path):
        self.where = f"roll {path}"
        self.found = {}
        self.commit = None
        self.pods = None
        self.times = []
        after_rev_parse = False
        table = None
        patterns = {name: re.compile(pattern) for name, (pattern, _) in self.LINES.items()}
        for count, raw in enumerate(lines, 1):
            line = ANSI_RE.sub("", raw.rstrip("\r\n"))
            stamp = LOG_STAMP_RE.match(line)
            if stamp:
                self.times.append(self._time(stamp.group(1), count))
                line = line[stamp.end():]
            line = line.strip()
            if after_rev_parse:
                self.commit = line
                after_rev_parse = False
                continue
            if line.startswith("$ "):
                after_rev_parse = line.startswith("$ git rev-parse HEAD")
                table = "header" if line.startswith("$ kubectl ") and " get pods " in line else None
                continue
            if table == "header":
                table = "rows" if line.split() == ["NAME", "REPLICASET", "ENDING", "PHASE"] else None
                if table:
                    if self.pods is not None:
                        raise Refusal(f"{self.where} holds two pods tables")
                    self.pods = []
                continue
            if table == "rows":
                if not line:
                    table = None
                    continue
                cells = line.split()
                if len(cells) != 4:
                    raise Refusal(f"{self.where} line {count}: a pods table row of {len(cells)} cells, not 4")
                self.pods.append(dict(zip(("name", "replicaset", "ending", "phase"), cells)))
                continue
            for name, pattern in patterns.items():
                match = pattern.fullmatch(line)
                if match:
                    if name in self.found:
                        raise Refusal(f"{self.where} holds two lines '{self.LINES[name][1]}'")
                    self.found[name] = match.groups()
                    break
        for name in ("wait_start", "wait_end"):
            if name in self.found:
                self.times.append(self._time(self.found[name][0], name))

    def _time(self, text, at):
        try:
            return parse_time(text)
        except ValueError:
            raise Refusal(f"{self.where} ({at}): {text!r} is no RFC 3339 time") from None

    def need(self, name):
        if name not in self.found:
            raise Refusal(f"{self.where} has no line '{self.LINES[name][1]}': a missing summary line "
                          "is a failure, not a zero")
        return self.found[name]

    def need_pods(self):
        if self.pods is None:
            raise Refusal(f"{self.where} has no pods table (NAME REPLICASET ENDING PHASE)")
        return self.pods


def parse_pulumi(lines, path):
    """The one key under config: that ends in :envoyImage, and the digest it pins."""
    where = f"pulumi-prod {path}"
    in_config = False
    indent = None
    found = []
    for count, raw in enumerate(lines, 1):
        line = raw.rstrip("\r\n")
        bare = line.strip()
        if not bare or bare.startswith("#"):
            continue
        lead = len(line) - len(line.lstrip(" "))
        if lead == 0:
            in_config = bare == "config:"
            indent = None
            continue
        if not in_config:
            continue
        if indent is None:
            indent = lead
        if lead != indent:
            continue
        match = KEY_RE.fullmatch(bare)
        if match and match.group(1).endswith(":envoyImage"):
            found.append((count, match.group(1), match.group(2) or ""))
    if len(found) != 1:
        raise Refusal(f"{where} holds {len(found)} keys under config: that end in :envoyImage, not one")
    count, key, value = found[0]
    value = value.split(" #", 1)[0].strip()
    if len(value) >= 2 and value[0] == value[-1] and value[0] in "'\"":
        value = value[1:-1]
    image = IMAGE_RE.fullmatch(value)
    if not image:
        raise Refusal(f"{where} line {count}: {key} is {value!r}, not "
                      "ghcr.io/cybermonklabs/legion/envoy@sha256:<64 hex>")
    return {"key": key, "digest": image.group(1)}


def parse_pin_commits(lines, path):
    """GitHub's list of the commits of broker/Pulumi.prod.yaml, newest first."""
    where = f"pin-commits {path}"
    data = _json(lines, where)
    if not isinstance(data, list):
        raise Refusal(f"{where} is not a JSON list")
    commits = []
    for index, item in enumerate(data):
        at = f"{where}[{index}]"
        sha = _get(item, "sha", str, at)
        if not SHA_RE.fullmatch(sha):
            raise Refusal(f"{at}.sha {sha!r} is no commit")
        commits.append({"sha": sha, "message": _get(_get(item, "commit", dict, at), "message", str, at + ".commit")})
    return commits


def pin_move(commit, key):
    """(<old> digest, <new> digest) of the commit's pin line for key; None when it carries none."""
    moves = [match for match in (PIN_LINE_RE.fullmatch(line.strip()) for line in commit["message"].splitlines())
             if match and match.group(1) == key]
    if not moves:
        return None
    if len(moves) > 1:
        raise Refusal(f"commit {commit['sha']} carries {len(moves)} pin lines for {key}, not one")
    digests = []
    for image in moves[0].group(2, 3):
        match = IMAGE_RE.fullmatch(image)
        if not match:
            raise Refusal(f"commit {commit['sha']}'s pin line names {image!r}, not a "
                          "ghcr.io/cybermonklabs/legion/envoy digest")
        digests.append(match.group(1))
    return tuple(digests)


class Readme:
    """The "How far back a rollback may pin" block of broker/README.md, as its paragraphs."""

    def __init__(self, lines, path):
        self.where = f"broker-readme {path}"
        block = None
        fence = False
        for raw in lines:
            line = raw.rstrip("\r\n")
            if block is None:
                if line.startswith(FLOOR_LEAD):
                    block = [line]
                continue
            if line.lstrip().startswith("```"):
                fence = not fence
            elif not fence and HEADING_RE.match(line):
                break
            block.append(line)
        self.paragraphs = None
        if block is not None:
            self.paragraphs = []
            current = []
            for line in block + [""]:
                if line.strip():
                    current.append(line)
                elif current:
                    self.paragraphs.append("\n".join(current))
                    current = []


def parse_attestation(lines, path):
    """`gh attestation verify --format json`: the digests each verified statement names, with the
    source commit its certificate names when that is a commit of cybermonklabs/legion."""
    where = f"rollback-attestation {path}"
    data = _json(lines, where)
    entries = data if isinstance(data, list) else [data]
    if not entries:
        raise Refusal(f"{where} holds no attestation")
    attestation = {"derivations": [], "named": [], "rejected": []}
    for index, entry in enumerate(entries):
        at = f"{where}[{index}]"
        result = _get(entry, "verificationResult", dict, at)
        at += ".verificationResult"
        subjects = _get(_get(result, "statement", dict, at), "subject", list, at + ".statement")
        certificate = _get(_get(result, "signature", dict, at), "certificate", dict, at + ".signature")
        uri = _get(certificate, "sourceRepositoryURI", str, at + ".signature.certificate")
        commit = _get(certificate, "sourceRepositoryDigest", str, at + ".signature.certificate")
        digests = []
        for subject_index, subject in enumerate(subjects):
            subject_at = f"{at}.statement.subject[{subject_index}]"
            sha256 = _get(_get(subject, "digest", dict, subject_at), "sha256", str, subject_at + ".digest")
            if not re.fullmatch(r"[0-9a-f]{64}", sha256):
                raise Refusal(f"{subject_at}.digest.sha256 {sha256!r} is no sha256 digest")
            digests.append("sha256:" + sha256)
        if not digests:
            raise Refusal(f"{at}.statement names no subject")
        attestation["named"].extend(digests)
        if uri != REPO_URI:
            attestation["rejected"].append(f"{at} names source repository {uri!r}, not {REPO_URI}")
        elif not SHA_RE.fullmatch(commit):
            attestation["rejected"].append(f"{at} names source commit {commit!r}, not 40 lower-case hex")
        else:
            attestation["derivations"].extend((digest, commit) for digest in digests)
    return attestation


def _gauge_value(point, at):
    value = _get(point, "value", dict, at).get("doubleValue")
    if isinstance(value, str) and value in ("NaN", "Infinity", "-Infinity"):
        return float(value)
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        raise Refusal(f"{at}.value.doubleValue is {value!r}, not a number")
    return float(value)


def parse_monitoring(lines, path):
    """Cloud Monitoring timeSeries.list pages: each beat series' points, by process and series."""
    where = f"monitoring {path}"
    data = _json(lines, where)
    pages = data if isinstance(data, list) else [data]
    if not pages or not all(isinstance(page, dict) for page in pages):
        raise Refusal(f"{where} is not one timeSeries.list response or a list of them")
    token = pages[-1].get("nextPageToken")
    if token:
        raise Refusal(f"{where}: page {len(pages)} of {len(pages)} carries nextPageToken {token!r} and no "
                      "later page follows it: the pages are incomplete")
    processes = {}
    for page_index, page in enumerate(pages):
        for index, series in enumerate(page.get("timeSeries") or []):
            at = f"{where} page {page_index + 1} timeSeries[{index}]"
            metric = _get(series, "metric", dict, at)
            kind = METRIC_RE.fullmatch(_get(metric, "type", str, at + ".metric"))
            if not kind or kind.group(1) not in BEAT_NAMES:
                continue
            name = kind.group(1)
            labels = _get(metric, "labels", dict, at + ".metric")
            pod = _get(labels, "pod", str, at + ".metric.labels")
            instance = _get(_get(_get(series, "resource", dict, at), "labels", dict, at + ".resource"),
                            "instance", str, at + ".resource.labels")
            key = name
            if name == ROWS:
                table = _get(labels, "table", str, at + ".metric.labels")
                operation = _get(labels, "operation", str, at + ".metric.labels")
                if table not in TABLES or operation not in OPERATIONS:
                    continue
                key = rows_key(table, operation)
            if series.get("metricKind") != "GAUGE" or series.get("valueType") != "DOUBLE":
                raise Refusal(f"{at}: {key} of pod {pod} is {series.get('metricKind')} {series.get('valueType')}, "
                              "not GAUGE DOUBLE")
            points = processes.setdefault((pod, instance), {}).setdefault(key, {})
            for point_index, point in enumerate(_get(series, "points", list, at)):
                point_at = f"{at}.points[{point_index}]"
                moment = _time(_get(point, "interval", dict, point_at), "endTime", point_at + ".interval")
                value = _gauge_value(point, point_at)
                if moment in points and number(points[moment]) != number(value):
                    raise Refusal(f"{at}: {key} of pod {pod} has two values at {format_time(moment)}")
                points[moment] = value
    return {process: {key: sorted(points.items()) for key, points in series.items()}
            for process, series in processes.items()}


# The evaluation.

class Beats:
    """The beat series of one interval: what each serving process lacks, the scrapes it lost, and
    the gaps the processes recorded."""

    def __init__(self, processes, serving_pods, start, end):
        self.processes = processes
        self.missing = {}
        self.lost = []
        self.lost_pods = set()
        for pod in serving_pods:
            mine = [process for process in processes if process[0] == pod]
            if not mine:
                self.missing[pod] = list(BEAT_KEYS)
                self.lost.append(f"pod {pod}: no beat series")
                self.lost_pods.add(pod)
            for process in mine:
                absent = [key for key in BEAT_KEYS if not processes[process].get(key)]
                if absent:
                    self.missing.setdefault(pod, []).extend(absent)
                for key in BEAT_KEYS:
                    gap = self._gap(processes[process].get(key) or [], start, end)
                    if gap:
                        self.lost.append(f"pod {pod} ({process[1]}): {key} {gap}")
                        self.lost_pods.add(pod)
        # A gap one process recorded: the samples where its observed series is 1, grouped by the
        # start and end values at the same moment.
        self.events = {}
        for process, series in processes.items():
            at = {key: dict(points) for key, points in series.items()}
            for moment, observed in series.get(OBSERVED, []):
                if observed == 0:
                    continue
                if observed != 1:
                    self.lost.append(f"pod {process[0]} ({process[1]}): {OBSERVED} is {number(observed)} at "
                                     f"{format_time(moment)}, neither 0 nor 1")
                    self.lost_pods.add(process[0])
                    continue
                absent = [key for key in BEAT_KEYS if moment not in at.get(key, {})]
                if absent:
                    self.lost.append(f"pod {process[0]} ({process[1]}): {', '.join(absent)} has no point at "
                                     f"{format_time(moment)}, where {OBSERVED} is 1")
                    self.lost_pods.add(process[0])
                    continue
                start_value, end_value = at[START][moment], at[END][moment]
                event = self.events.setdefault((process, number(start_value), number(end_value)), {
                    "process": process, "start": start_value, "end": end_value, "samples": []})
                event["samples"].append({"moment": moment, "lease": at[LEASE][moment],
                                         "rows": {key: at[key][moment] for key in ROW_KEYS}})

    @staticmethod
    def _gap(points, start, end):
        """What coverage this series lost in [start, end], or None."""
        moments = [moment for moment, _ in points if start <= moment <= end]
        if len(moments) < 2:
            return f"has {len(moments)} points in the interval"
        median = statistics.median(later - earlier for earlier, later in zip(moments, moments[1:]))
        bound = GAP_FACTOR * median
        spans = [(start, moments[0])] + list(zip(moments, moments[1:])) + [(moments[-1], end)]
        for earlier, later in spans:
            if later - earlier > bound:
                return (f"has no point from {format_time(earlier)} to {format_time(later)} "
                        f"({(later - earlier) / 1e6:g} s, over {GAP_FACTOR:g} times its median spacing "
                        f"of {median / 1e6:g} s)")
        return None

    def describe(self, event):
        pod, instance = event["process"]
        return f"pod {pod} ({instance}), gap {number(event['start'])}..{number(event['end'])}"


class Context:
    def __init__(self, inputs, contains, renewals, writer, interval):
        self.inputs = inputs
        self.contains = contains
        self.renewals = renewals
        self.writer = writer
        self.interval = interval
        self._beats = None

    def serving(self):
        return self.inputs.need("serving")

    def resolve(self, digest):
        """The commit of cybermonklabs/legion that built digest; Refusal when no valid, unquarantined
        and unconflicted derivation names it."""
        serving = self.serving()
        quarantined = serving.quarantined()
        if digest in quarantined:
            raise Refusal(f"digest {digest}'s derivation is quarantined ({quarantined[digest]})")
        found = {}
        rejected = []
        for derivation in serving.derivations():
            if digest in derivation.digests:
                if derivation.valid:
                    found.setdefault(derivation.commit, set()).add("serving.json")
                else:
                    rejected.append(f"commit {derivation.commit!r} of repo {derivation.repo!r}")
        attestation = None
        if self.inputs.given("rollback_attestation"):
            try:
                attestation = self.inputs.need("rollback_attestation")
            except Refusal:
                attestation = None
        if attestation:
            for named, commit in attestation["derivations"]:
                if named == digest:
                    found.setdefault(commit, set()).add("the rollback attestation")
        if len(found) > 1:
            raise Refusal(f"digest {digest} has conflicting derivations: "
                          + ", ".join(f"{commit} ({' and '.join(sorted(sources))})"
                                      for commit, sources in sorted(found.items())))
        if not found:
            text = f"digest {digest} has no valid derivation of {REPO} (no provenance)"
            if rejected:
                text += "; rejected: " + ", ".join(rejected)
            if attestation and digest not in attestation["named"]:
                text += "; the rollback attestation names " + ", ".join(attestation["named"]) + ", not it"
            elif attestation and attestation["rejected"]:
                text += "; " + "; ".join(attestation["rejected"])
            raise Refusal(text)
        return next(iter(found))

    def attestation_refusal(self):
        """Why the rollback attestation given cannot be read, or None."""
        if not self.inputs.given("rollback_attestation"):
            return None
        try:
            self.inputs.need("rollback_attestation")
        except Refusal as refusal:
            return f"the rollback attestation is unreadable: {refusal}"
        return None

    def pin_key(self):
        return self.inputs.need("pulumi_prod")["key"]

    def beats(self):
        if self._beats is None:
            try:
                pods = [instance["pod"] for instance in self.serving().instances]
                self._beats = Beats(self.inputs.need("monitoring"), pods, *self.interval)
            except Refusal as refusal:
                self._beats = refusal
        if isinstance(self._beats, Refusal):
            raise Refusal(str(self._beats))
        return self._beats


def check_all_digests(ctx):
    serving = ctx.serving()
    row = serving.row
    problems = []
    if row.get("state") != "serving":
        problems.append(f"row {BROKER_KEY} has state {row.get('state')!r}, not 'serving'")
    if row.get("complete") is not True:
        problems.append(f"row {BROKER_KEY} is not complete (complete is {row.get('complete')!r})")
    if not serving.instances:
        problems.append(f"row {BROKER_KEY} lists no serving instance")
    commits = {}
    for instance in serving.instances:
        if instance["digest"] in commits:
            continue
        try:
            commits[instance["digest"]] = ctx.resolve(instance["digest"])
        except Refusal as refusal:
            commits[instance["digest"]] = None
            problems.append(f"pod {instance['pod']}: {refusal}")
    evidence = {"pods": {instance["pod"]: instance["digest"] for instance in serving.instances},
                "commits": {digest: commit for digest, commit in commits.items() if commit}}
    if problems:
        return "fail", "; ".join(problems), evidence
    return "pass", (f"row {BROKER_KEY} is serving and complete; its {len(serving.instances)} pods serve "
                    + ", ".join(f"{digest} (commit {commit})" for digest, commit in commits.items())
                    + ", each through one valid derivation"), evidence


def check_empty_terminating_set(ctx):
    problems = []
    evidence = {}
    try:
        roll = ctx.inputs.need("roll")
        ending = int(roll.need("ending")[0])
        total, current, another = (int(value) for value in roll.need("not_ending"))
        end_time, end_count = roll.need("wait_end")[:2]
        pods = roll.need_pods()
        evidence["roll"] = {"ending": ending, "not_ending": total, "in_current": current, "in_another": another,
                            "wait_end": end_time, "wait_end_ending": int(end_count), "pods": pods}
        if ending:
            problems.append(f"roll: pods ending (deletionTimestamp set) {ending}")
        if another:
            others = ""
            if "profiles" in roll.found:
                others = ", ".join(f"{pod['name']} of {pod['replicaset']}" for pod in pods
                                   if pod["replicaset"] != roll.found["profiles"][2])
            problems.append(f"roll: pods not ending {total}: {current} in the current ReplicaSet, {another} in "
                            f"another" + (f" ({others})" if others else ""))
        if int(end_count):
            problems.append(f"roll: the wait ended at {end_time} with {end_count} pods ending")
        problems.extend(f"roll: pod {pod['name']} is ending ({pod['ending']})" for pod in pods
                        if pod["ending"] != "<none>")
    except Refusal as refusal:
        problems.append(str(refusal))
    try:
        serving = ctx.serving()
        names = {instance["uid"]: instance["pod"] for instance in serving.instances}
        terminating = sorted({names.get(entry["uid"], entry["uid"]) for entry in serving.membership()
                              if entry["terminating"]}, key=str)
        problems.extend(f"serving: the endpoint of pod {pod} is terminating" for pod in terminating)
    except Refusal as refusal:
        problems.append(str(refusal))
    try:
        wiring = ctx.inputs.need("wiring")
        problems.extend(f"wiring: pod {pod['name']} of {home['namespace']}/{deployment['name']} is ending"
                        for home in wiring["homes"] for deployment in home["deployments"]
                        for pod in deployment["pods"] if pod["ending"])
    except Refusal as refusal:
        problems.append(str(refusal))
    if problems:
        return "fail", "; ".join(problems), evidence
    return "pass", ("no pod is ending: the roll reads 0 ending and 0 in another ReplicaSet and its wait ended at "
                    "0, no serving endpoint is terminating and no wiring pod is ending"), evidence


def check_same_roll(ctx):
    problems = []
    roll = ctx.inputs.need("roll")
    _, revision, current = roll.need("profiles")
    evidence = {"applied_commit": roll.commit, "revision": revision, "current_replicaset": current}
    serving = ctx.serving()
    problems.extend(f"serving pod {instance['pod']} is of ReplicaSet {replicaset_of(instance['pod'])}, not the "
                    f"roll's current ReplicaSet {current}" for instance in serving.instances
                    if replicaset_of(instance["pod"]) != current)
    wiring = ctx.inputs.need("wiring")
    cluster, namespace, workload = serving.broker_target()
    deployments = [deployment for home in wiring["homes"]
                   if (home["cluster"], home["namespace"]) == (cluster, namespace)
                   for deployment in home["deployments"] if deployment["name"] == workload]
    if len(deployments) != 1:
        problems.append(f"the wiring census holds {len(deployments)} deployments {namespace}/{workload}, not one")
    else:
        deployment = deployments[0]
        evidence["wiring_revision"] = deployment["revision"]
        if deployment["revision"] != revision:
            problems.append(f"wiring deployment {namespace}/{workload} is at revision {deployment['revision']}, not "
                            f"the roll's revision {revision}")
        problems.extend(f"wiring pod {pod['name']} serves from ReplicaSet {pod['replicaset']}, not the roll's "
                        f"current ReplicaSet {current}" for pod in deployment["pods"]
                        if pod["serving_endpoint"] and pod["replicaset"] != current)
    observed = serving.time("observed_at")
    if not roll.times:
        problems.append(f"{roll.where} names no time it was read")
    else:
        read_by = max(roll.times)
        evidence["roll_read_by"] = format_time(read_by)
        evidence["serving_observed_at"] = format_time(observed)
        if read_by >= observed:
            problems.append(f"the roll was read by {format_time(read_by)}, not before the serving read at "
                            f"{format_time(observed)}")
    if problems:
        return "fail", "; ".join(problems), evidence
    return "pass", (f"every serving pod and every serving wiring pod is of the roll's current ReplicaSet {current}, "
                    f"the wiring deployment is at the roll's revision {revision}, and the roll was read by "
                    f"{evidence['roll_read_by']}, before the serving read at "
                    f"{evidence['serving_observed_at']}"), evidence


def _serving_holds(ctx, merge, what):
    problems = []
    commits = {}
    for digest in ctx.serving().digests():
        try:
            commit = commits[digest] = ctx.resolve(digest)
            if not ctx.contains(merge, commit):
                problems.append(f"digest {digest} (commit {commit}) does not contain the {what} merge {merge}")
        except (Refusal, AncestryError) as error:
            problems.append(str(error))
    evidence = {"merge": merge, "commits": commits}
    if problems:
        return "fail", "; ".join(problems), evidence
    return "pass", ("every serving digest contains the " + what + " merge " + merge + ": "
                    + ", ".join(f"{digest} (commit {commit})" for digest, commit in commits.items())), evidence


def check_source_ancestry(ctx):
    return _serving_holds(ctx, ctx.renewals, "renewals")


def check_writer_source(ctx):
    return _serving_holds(ctx, ctx.writer, "writer")


def _newest_move(ctx):
    commits = ctx.inputs.need("pin_commits")
    if not commits:
        raise Refusal("pin-commits lists no commit of broker/Pulumi.prod.yaml")
    key = ctx.pin_key()
    move = pin_move(commits[0], key)
    if move is None:
        raise Refusal(f"the newest commit {commits[0]['sha']} of broker/Pulumi.prod.yaml carries no pin line for "
                      f"{key}: it may be a manual pin")
    return commits[0]["sha"], move


def check_pin_commits_match(ctx):
    sha, (old, new) = _newest_move(ctx)
    pin = ctx.inputs.need("pulumi_prod")
    evidence = {"commit": sha, "old": old, "new": new, "pin_file": pin["digest"]}
    problems = []
    if new != pin["digest"]:
        problems.append(f"the newest pin {sha}'s <new> {new} is not the pin file's {pin['key']} {pin['digest']}")
    problems.extend(f"pod {instance['pod']} serves {instance['digest']}, not the newest pin {sha}'s <new> {new}"
                    for instance in ctx.serving().instances if instance["digest"] != new)
    if problems:
        return "fail", "; ".join(problems), evidence
    return "pass", (f"the newest pin {sha} moved {pin['key']} {old} -> {new}, the digest the pin file names and every "
                    "serving pod runs"), evidence


def check_readers_selected_rollback(ctx):
    problems = []
    evidence = {}
    refusal = ctx.attestation_refusal()
    if refusal:
        problems.append(refusal)
    sha, (_, selected) = _newest_move(ctx)
    evidence.update(commit=sha, selected=selected)
    problems.extend(f"pod {instance['pod']} serves {instance['digest']}, not the selected rollback image {selected} "
                    f"(the applied pin {sha}'s <new>)" for instance in ctx.serving().instances
                    if instance["digest"] != selected)
    try:
        commit = evidence["selected_commit"] = ctx.resolve(selected)
        if not ctx.contains(ctx.renewals, commit):
            problems.append(f"the selected rollback image {selected} (commit {commit}) does not contain the renewals "
                            f"merge {ctx.renewals}: it is a pre-reader build")
    except (Refusal, AncestryError) as error:
        problems.append(f"the selected rollback image {selected}: {error}")
    if problems:
        return "fail", "; ".join(problems), evidence
    return "pass", (f"the selected rollback image is the applied pin {sha}'s <new> {selected}, which every serving "
                    f"pod runs; its commit {evidence['selected_commit']} contains the renewals merge "
                    f"{ctx.renewals}"), evidence


def check_production_selected_rollback(ctx):
    refusal = ctx.attestation_refusal()
    if refusal:
        return "fail", refusal, {}
    commits = ctx.inputs.need("pin_commits")
    key = ctx.pin_key()
    walked = []
    match = None
    for index, commit in enumerate(commits):
        move = pin_move(commit, key)
        if move is None:
            return "fail", (f"commit {commit['sha']} ({index + 1} of {len(commits)}, newest first) carries no pin line "
                            f"for {key}, before the writer's pin move: it may be a manual pin"), {"walked": walked}
        old, new = move
        try:
            new_commit = ctx.resolve(new)
            holds = ctx.contains(ctx.writer, new_commit)
        except (Refusal, AncestryError) as error:
            return "fail", f"pin commit {commit['sha']}'s <new> {new}: {error}", {"walked": walked}
        walked.append({"commit": commit["sha"], "new": new, "new_commit": new_commit, "contains_writer": holds})
        if holds:
            match = (commit["sha"], old, new)
            break
    if match is None:
        return "fail", (f"no pin move of the {len(commits)} commits of pin-commits brings in the writer merge "
                        f"{ctx.writer}: the list does not reach the writer's pin move"), {"walked": walked}
    sha, old, new = match
    evidence = {"commit": sha, "old": old, "new": new, "walked": walked}
    try:
        old_commit = evidence["old_commit"] = ctx.resolve(old)
        if not ctx.contains(ctx.renewals, old_commit):
            return "fail", (f"the selected rollback image {old}, the <old> of the writer's pin move {sha}, is commit "
                            f"{old_commit}, which does not contain the renewals merge {ctx.renewals}: it is a "
                            "pre-reader build"), evidence
    except (Refusal, AncestryError) as error:
        return "fail", f"the selected rollback image {old}, the <old> of the writer's pin move {sha}: {error}", evidence
    return "pass", (f"the writer's pin move {sha} moved {old} -> {new}; the selected rollback image {old} is commit "
                    f"{old_commit}, which contains the renewals merge {ctx.renewals}"), evidence


def check_floor(ctx):
    readme = ctx.inputs.need("broker_readme")
    renewals = ctx.renewals
    if readme.paragraphs is None:
        return "fail", f"{readme.where} has no \"{FLOOR_LEAD}\" block", {}
    for index, paragraph in enumerate(readme.paragraphs):
        for token in HEX_TOKEN_RE.findall(paragraph):
            if renewals.startswith(token.lower()):
                return "pass", (f"paragraph {index + 1} of the \"How far back a rollback may pin\" block of "
                                f"{readme.where} names the renewals merge as {token}"), {
                                    "paragraph": index + 1, "names": token}
    return "fail", (f"the \"How far back a rollback may pin\" block of {readme.where} holds no paragraph that "
                    f"names the renewals merge {renewals[:7]} ({renewals}): the outage-reader floor is not "
                    "recorded"), {"paragraphs": len(readme.paragraphs)}


def check_all_homes(ctx):
    wiring = ctx.inputs.need("wiring")
    if not wiring["complete"]:
        return "fail", f"the wiring census {wiring['path']} is not complete", {}
    targets = ctx.serving().broker_targets()
    homes = [(home["cluster"], home["namespace"], deployment["name"]) for home in wiring["homes"]
             for deployment in home["deployments"] if any(pod["database"] for pod in deployment["pods"])]
    evidence = {"homes": [f"{cluster} {namespace}/{name}" for cluster, namespace, name in homes],
                "targets": sorted(f"{cluster} {namespace}/{workload}" for cluster, namespace, workload in targets)}
    if not homes:
        return "fail", f"the wiring census {wiring['path']} holds no database-serving home", evidence
    absent = [home for home in homes if home not in targets]
    if absent:
        return "pending", "; ".join(f"serving home {namespace}/{name} is absent from the target catalog; report it "
                                    "to the architect" for _, namespace, name in absent), evidence
    return "pass", ("the census is complete, and each database-serving home is a broker target of the catalog: "
                    + ", ".join(f"{namespace}/{name}" for _, namespace, name in homes)), evidence


def check_interval(ctx):
    start, end = ctx.interval
    problems = []
    if end - start != INTERVAL_SECONDS * 1_000_000:
        problems.append(f"the interval {format_time(start)}..{format_time(end)} is {(end - start) / 1e6:g} s, not "
                        f"{INTERVAL_SECONDS} s")
    serving = ctx.serving()
    key = "episode_first_seen_at" if serving.row.get("episode_first_seen_at") is not None else "first_seen_at"
    episode = serving.time(key)
    if start < episode:
        problems.append(f"the interval starts at {format_time(start)}, before the serving episode's start "
                        f"({key} {format_time(episode)})")
    try:
        beats = ctx.beats()
        outside = [f"{key_} of pod {process[0]} at {format_time(moment)}"
                   for process, series in beats.processes.items() for key_, points in series.items()
                   for moment, _ in points if not start <= moment <= end]
        if outside:
            problems.append("points outside the interval: " + ", ".join(outside))
    except Refusal as refusal:
        problems.append(str(refusal))
    evidence = {"from": format_time(start), "to": format_time(end), key: format_time(episode)}
    if problems:
        return "fail", "; ".join(problems), evidence
    return "pass", (f"the interval {format_time(start)}..{format_time(end)} is {INTERVAL_SECONDS} s, starts after the "
                    f"serving episode's start ({format_time(episode)}), and holds every beat point"), evidence


def check_all_processes(ctx):
    beats = ctx.beats()
    pods = [instance["pod"] for instance in ctx.serving().instances]
    if beats.missing:
        return "fail", "; ".join(
            f"pod {pod} has none of the ten beat series" if len(keys) == len(BEAT_KEYS) and not
            any(process[0] == pod for process in beats.processes) else f"pod {pod} lacks {', '.join(keys)}"
            for pod, keys in beats.missing.items()) + " (the series surface did not deploy)", {
                "missing": beats.missing}
    return "pass", f"each serving pod ({', '.join(pods)}) exports all ten beat series", {"pods": pods}


def check_scrape_coverage(ctx):
    beats = ctx.beats()
    if beats.lost:
        return "fail", ("; ".join(beats.lost) + ": the interval is not complete, so read a later complete interval; "
                        "that process's recovery is unobserved"), {"lost": beats.lost}
    return "pass", (f"every beat series of each serving pod covers the interval with no gap over {GAP_FACTOR:g} "
                    "times its median spacing"), {}


def _recorders(beats):
    gaps = {}
    for event in beats.events.values():
        gaps.setdefault((number(event["start"]), number(event["end"])), []).append(event["process"])
    return gaps


def one_recorder_problems(beats):
    return [f"gap {start}..{end} is recorded by {len(processes)} processes: "
            + ", ".join(f"pod {pod} ({instance})" for pod, instance in processes)
            for (start, end), processes in _recorders(beats).items() if len(processes) > 1]


def write_counts_problems(beats):
    return [f"{beats.describe(event)} at {format_time(sample['moment'])}: {key} is {number(sample['rows'][key])}, "
            f"not {expected}"
            for event in beats.events.values() for sample in event["samples"]
            for key, expected in EXPECTED_ROWS.items() if sample["rows"][key] != expected]


def ordered_gap_problems(beats):
    return [f"{beats.describe(event)}: its start {number(event['start'])} is not before its end "
            f"{number(event['end'])}, both finite"
            for event in beats.events.values()
            if not (math.isfinite(event["start"]) and math.isfinite(event["end"]) and event["start"] < event["end"])]


def writer_cap_problems(beats):
    problems = []
    for event in beats.events.values():
        leases = sorted({number(sample["lease"]) for sample in event["samples"]})
        lease = event["samples"][0]["lease"]
        if len(leases) > 1:
            problems.append(f"{beats.describe(event)}: its lease differs between points ({', '.join(leases)})")
        elif not (math.isfinite(lease) and lease > 0):
            problems.append(f"{beats.describe(event)}: its lease {number(lease)} is not finite and above 0")
    return problems


EVENT_CHECKS = (("one_recorder", one_recorder_problems), ("write_counts", write_counts_problems),
                ("ordered_gap", ordered_gap_problems), ("writer_cap", writer_cap_problems))


def _event_check(problems_of, what):
    def check(ctx):
        beats = ctx.beats()
        problems = problems_of(beats)
        if problems:
            return "fail", "; ".join(problems), {}
        if not beats.events:
            return "pass", "no process recorded a gap in the interval", {}
        return "pass", (f"each recorded gap {what}: "
                        + ", ".join(beats.describe(event) for event in beats.events.values())), {}
    return check


def recovery(ctx):
    """(the recovery the interval shows, the unobserved predicate's result, its reason), decided in this
    order: a recorded gap that fails a check is failed, a recorded gap is observed, lost coverage is
    unobserved, and a complete interval with no gap is no-outage-observed, which passes the deployment
    but is no evidence of one-row behavior."""
    try:
        beats = ctx.beats()
    except Refusal as refusal:
        return "unobserved", "fail", str(refusal)
    failures = [f"{name}: {problem}" for name, problems_of in EVENT_CHECKS for problem in problems_of(beats)]
    if failures:
        return "failed", "fail", "recovery failed: " + "; ".join(failures)
    if beats.events:
        return "observed", "pass", "recovery observed: recorded " + ", ".join(
            beats.describe(event) for event in beats.events.values())
    if beats.lost or beats.missing:
        pods = sorted(beats.lost_pods | set(beats.missing))
        return "unobserved", "pending", (f"recovery unobserved: coverage lost a scrape of pod {', '.join(pods)}, "
                                         "which may hold a recovery")
    start, end = ctx.interval
    return "no-outage-observed", "pass", (
        f"no-outage-observed: no process recorded a recovery in {format_time(start)}..{format_time(end)}; "
        "recovery is unexercised and is no evidence of one-row behavior (its proof is the candidate-head CI "
        "and real-process evidence)")


def check_unobserved(ctx):
    state, result, reason = recovery(ctx)
    return result, reason, {"recovery": state}


CHECKS = {
    "all_digests": check_all_digests,
    "empty_terminating_set": check_empty_terminating_set,
    "same_roll": check_same_roll,
    "source_ancestry": check_source_ancestry,
    "pin_commits_match": check_pin_commits_match,
    "floor": check_floor,
    "all_homes": check_all_homes,
    "writer_source": check_writer_source,
    "interval": check_interval,
    "all_processes": check_all_processes,
    "scrape_coverage": check_scrape_coverage,
    "one_recorder": _event_check(one_recorder_problems, "has one recorder"),
    "write_counts": _event_check(write_counts_problems, "wrote one outage row and no enrollment"),
    "ordered_gap": _event_check(ordered_gap_problems, "starts before it ends"),
    "writer_cap": _event_check(writer_cap_problems, "keeps one finite lease above 0"),
    "unobserved": check_unobserved,
}


def evaluate(mode, inputs, contains, *, renewals, writer=None, from_time=None, to_time=None):
    """The --out document of one mode over parsed inputs. contains(ancestor, commit) answers whether
    a commit holds another and raises AncestryError when it cannot say. Every predicate is evaluated,
    whatever another answered."""
    interval = None
    if mode == "production":
        interval = (parse_time(from_time), parse_time(to_time))
    ctx = Context(inputs, contains, renewals, writer, interval)
    checks = dict(CHECKS, selected_rollback=check_readers_selected_rollback if mode == "readers"
                  else check_production_selected_rollback)
    predicates = []
    for name in READERS if mode == "readers" else PRODUCTION:
        check = checks[name]
        try:
            result, reason, evidence = check(ctx)
        except (Refusal, AncestryError) as error:
            result, reason, evidence = "fail", str(error), {}
        predicates.append({"name": name, "result": result, "reason": reason, "evidence": evidence})
    results = {predicate["result"] for predicate in predicates}
    verdict = "fail" if "fail" in results else "pending" if "pending" in results else "pass"
    document = {"schema": SCHEMA, "mode": mode, "verdict": verdict, "predicates": predicates, "inputs": inputs.files}
    if mode == "production":
        document["recovery"] = recovery(ctx)[0]
    return document


# The command line.

# The variables that move git off the repository it is told to read.
GIT_LOCATION = ("GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
                "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE")


def _git(root, *args):
    env = {key: value for key, value in os.environ.items() if key not in GIT_LOCATION}
    return subprocess.run(["git", "-C", root, *args], capture_output=True, text=True, env=env, check=False)


def checkout_root():
    """The top of the git checkout that holds this script, or None."""
    try:
        result = _git(os.path.dirname(os.path.realpath(__file__)), "rev-parse", "--show-toplevel")
    except OSError:
        return None
    root = result.stdout.strip()
    return root if result.returncode == 0 and root else None


def git_contains(root):
    """contains(ancestor, commit) by `git merge-base --is-ancestor` in root: exit 0 is True, exit 1
    False, and anything else (an unknown commit, no repository) AncestryError, never an answer."""
    def contains(ancestor, commit):
        if root is None:
            raise AncestryError(ancestor)
        try:
            result = _git(root, "merge-base", "--is-ancestor", ancestor, commit)
        except OSError:
            raise AncestryError(ancestor) from None
        if result.returncode in (0, 1):
            return result.returncode == 0
        for sha in (ancestor, commit):
            try:
                if _git(root, "cat-file", "-e", f"{sha}^{{commit}}").returncode != 0:
                    raise AncestryError(sha)
            except OSError:
                raise AncestryError(sha) from None
        raise AncestryError(commit)
    return contains


def _parser():
    parser = argparse.ArgumentParser(
        prog="outage-credit-evidence.py",
        formatter_class=argparse.RawDescriptionHelpFormatter,
        description="Judge c-readers-deployed (--mode readers) or c-production (--mode production) of the\n"
                    "broker's outage-credit change from files other systems wrote.",
        epilog="It prints one line per predicate, '<name>: <pass|fail|pending>: <reason>', then the verdict, and\n"
               "writes the same as JSON to --out. Exit 0: pass; 1: a predicate failed; 3: none failed and one is\n"
               "pending; 2: a usage error (no --out written). packages/envoy/scripts/README.md has the inputs.")
    parser.add_argument("--mode", required=True, choices=("readers", "production"))
    parser.add_argument("--serving", required=True, metavar="FILE",
                        help="the legion.serving.v1 envelope, or the serving-revisions.md that holds it")
    parser.add_argument("--wiring", required=True, metavar="FILE", help="the agent-infra.broker-wiring.v1 census")
    parser.add_argument("--roll", required=True, metavar="FILE", help="the broker apply's old_broker_roll_reads log")
    parser.add_argument("--pulumi-prod", required=True, metavar="FILE", help="the deployment's broker/Pulumi.prod.yaml")
    parser.add_argument("--pin-commits", required=True, metavar="FILE",
                        help="GitHub's list of the commits of broker/Pulumi.prod.yaml, newest first")
    parser.add_argument("--broker-readme", required=True, metavar="FILE", help="the deployment's broker/README.md")
    parser.add_argument("--renewals-merge", required=True, metavar="SHA", help="the merge of the outage-aware readers")
    parser.add_argument("--out", required=True, metavar="FILE", help="where the JSON result goes")
    parser.add_argument("--rollback-attestation", metavar="FILE",
                        help="gh attestation verify --format json of a rollback digest serving.json does not derive")
    parser.add_argument("--writer-merge", metavar="SHA", help="production: the merge of the outage writer")
    parser.add_argument("--monitoring", metavar="FILE",
                        help="production: the Cloud Monitoring timeSeries.list pages of the beat series")
    parser.add_argument("--from", dest="from_time", metavar="RFC3339", help="production: the interval's start")
    parser.add_argument("--to", dest="to_time", metavar="RFC3339", help="production: the interval's end")
    return parser


def main(argv=None):
    args = _parser().parse_args(argv)
    production = {"--writer-merge": args.writer_merge, "--monitoring": args.monitoring,
                  "--from": args.from_time, "--to": args.to_time}
    try:
        if args.mode == "readers":
            given = [flag for flag, value in production.items() if value is not None]
            if given:
                raise UsageError(f"{', '.join(given)} belong to --mode production")
        else:
            absent = [flag for flag, value in production.items() if value is None]
            if absent:
                raise UsageError(f"--mode production requires {', '.join(absent)}")
        for flag, sha in (("--renewals-merge", args.renewals_merge), ("--writer-merge", args.writer_merge)):
            if sha is not None and not SHA_RE.fullmatch(sha):
                raise UsageError(f"{flag} {sha!r} is not a full 40-hex lower-case commit")
        for flag, text in (("--from", args.from_time), ("--to", args.to_time)):
            if text is not None:
                try:
                    parse_time(text)
                except ValueError:
                    raise UsageError(f"{flag} {text!r} is no RFC 3339 time") from None
        if not os.path.isdir(os.path.dirname(os.path.abspath(args.out))):
            raise UsageError(f"--out {args.out}: its directory does not exist")
        inputs = read_inputs(serving=args.serving, wiring=args.wiring, roll=args.roll, pulumi_prod=args.pulumi_prod,
                             pin_commits=args.pin_commits, broker_readme=args.broker_readme,
                             rollback_attestation=args.rollback_attestation, monitoring=args.monitoring)
    except UsageError as error:
        print(f"outage-credit-evidence.py: {error}", file=sys.stderr)
        return 2
    document = evaluate(args.mode, inputs, git_contains(checkout_root()), renewals=args.renewals_merge,
                        writer=args.writer_merge, from_time=args.from_time, to_time=args.to_time)
    with open(args.out, "w", encoding="utf-8") as out:
        json.dump(document, out, indent=2)
        out.write("\n")
    for predicate in document["predicates"]:
        print(f"{predicate['name']}: {predicate['result']}: {printable(predicate['reason'])}")
    print(f"verdict: {document['verdict']}")
    return EXIT[document["verdict"]]


if __name__ == "__main__":
    sys.exit(main())
