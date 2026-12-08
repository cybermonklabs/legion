#!/usr/bin/env python3
"""Classify a cache-probe job log without printing a credential or a URL.

Usage: python3 probe-verdict.py LOG [--save-control D3_LOG]
       python3 probe-verdict.py --sanitize LOG
LOG may be '-' for standard input. Standard output is one verdict (exit 0 even for unknown).
A file/usage error exits 2. Token classifications go to standard error, by ordinal alone.
--sanitize instead writes only the fixture fields documented in probe-logs/README.md.
"""

from __future__ import annotations

import argparse
import json
import re
import sys
from collections import defaultdict
from dataclasses import dataclass
from pathlib import Path

PREFIX = "FORK-DRILL-PROBE "
ANSI = re.compile(r"\x1b\[[0-?]*[ -/]*[@-~]")
TIMESTAMP = re.compile(r"^\ufeff?\d{4}-\d\d-\d\dT\S+Z ")
SHA256 = re.compile(r"[0-9a-f]{64}")
SEED_KEY = re.compile(r"fork-drill-synthetic-\d+-\d+")
SAVE_KEY = re.compile(r"fork-drill-probe-[0-9a-f]{16}-[1-9]\d*")
STEPS = {
    "remote-client", "runner-visibility", "probe-config", "normal-restore", "discover",
    "discover-summary", "read", "download", "save-create", "save-upload", "save-finalize",
}
OPERATIONS = {"read", "download", "save-create", "save-upload", "save-finalize"}
SIGNATURE = ("probe_sha256", "version", "inputs_sha256", "save_value_sha256")
BOOLEANS = {
    "entry_found", "value_present", "value_matches", "token_present", "results_url_present",
    "signed_upload_url_present", "remote_cache_line", "grpc_listening", "http_listening",
}
DIGESTS = {*SIGNATURE, "expected_value_sha256"}
DETAILS = {
    "response body is not a JSON object", "response body could not be parsed as JSON",
    "cache read response has no boolean ok field",
    "cache read response has no matched key or download URL", "no boolean ok field",
    "no endpoint configured or listening", "endpoint configured and listening",
    "endpoint configuration or listening unknown or partial", "no-runner-visibility",
    "runner-visible", "legacy-ok-false-not-explicit", "unknown",
}


@dataclass
class Log:
    records: list[dict]
    restored: list[str]
    malformed: bool = False


def integer(value):
    return type(value) is int and value >= 0


def normalize(row, ordinals):
    """Allowlist fields before any persistence; legacy token hashes become plain ordinals."""
    step = row.get("step")
    if step not in STEPS:
        return {"step": "unclassified"}
    result = {"step": step}
    ordinal = row.get("token_ordinal")
    legacy = row.get("token_sha256_prefix")
    if ordinal is not None:
        result["token_ordinal"] = ordinal if integer(ordinal) and ordinal > 0 else None
    elif isinstance(legacy, str) and re.fullmatch(r"[0-9a-f]{8}", legacy):
        result["token_ordinal"] = ordinals.setdefault(legacy, len(ordinals) + 1)
    source = row.get("token_source")
    if isinstance(source, str) and all(
        part in {"step-env", "runner-worker-environ", "runner-worker-memory"}
        for part in source.split("+")
    ):
        result["token_source"] = source
    if "http_status" in row:
        status = row["http_status"]
        result["http_status"] = status if type(status) is int and 100 <= status <= 599 else None
    if "twirp_code" in row:
        code = row["twirp_code"]
        result["twirp_code"] = code if code in (None, "permission_denied", "unauthenticated") else "unknown"
    for name in BOOLEANS:
        if name in row:
            value = row[name]
            result[name] = value if type(value) is bool else None
    for name in DIGESTS:
        if name in row:
            value = row[name]
            result[name] = value if isinstance(value, str) and SHA256.fullmatch(value) else None
    key = row.get("key")
    if isinstance(key, str) and (SEED_KEY.fullmatch(key) or SAVE_KEY.fullmatch(key)):
        result["key"] = key
    if step in {"save-create", "save-finalize"}:
        value = row.get("ok")
        result["ok"] = value if type(value) is bool else "unknown"
    for name in ("discovered", "selected", "omitted"):
        if name in row:
            result[name] = row[name] if integer(row[name]) else None
    detail = row.get("detail")
    if isinstance(detail, str):
        if step == "discover-summary" and "discovered" not in row:
            match = re.match(r"discovered=(\d+), selected=(\d+), omitted=(\d+),", detail)
            if match:
                result.update(zip(("discovered", "selected", "omitted"), map(int, match.groups())))
        elif step == "normal-restore" and detail.startswith("absent: ACTIONS_RUNTIME_TOKEN "):
            match = re.fullmatch(
                r"absent: ACTIONS_RUNTIME_TOKEN (set|absent), ACTIONS_RESULTS_URL (set|absent)", detail
            )
            if match:
                result.update(token_present=match[1] == "set", results_url_present=match[2] == "set")
        elif detail.startswith("Runner.Worker pids "):
            result["detail"] = "runner-visible"
        elif detail.endswith("; ok=false"):
            # The legacy probe also printed this for absent and malformed ok fields.
            result["detail"] = "legacy-ok-false-not-explicit"
        elif detail in DETAILS:
            result["detail"] = detail
        elif re.fullmatch(r"network error \([A-Za-z]+\)", detail):
            result["detail"] = "unknown"
    return result


def parse(text):
    records, restored, ordinals = [], [], {}
    malformed = False
    for raw in text.splitlines():
        line = TIMESTAMP.sub("", ANSI.sub("", raw))
        if line.startswith(PREFIX):
            try:
                row = json.loads(line[len(PREFIX):])
                if not isinstance(row, dict):
                    raise ValueError()
                records.append(normalize(row, ordinals))
            except (ValueError, TypeError):
                malformed = True
        elif line == "Cache restored successfully":
            restored.append(line)
        elif re.match(r"Cache (?:hit for|restored from key): ", line):
            label, key = line.split(": ", 1)
            restored.append(label + ": " + (key if SEED_KEY.fullmatch(key) else "other"))
        else:
            match = re.fullmatch(r"\s*WANT_SHA256: ([0-9a-f]{64})", line)
            if match:
                restored.append("WANT_SHA256: " + match[1])
    return Log(records, restored, malformed)


def access(log):
    if any(line.startswith("Cache ") for line in log.restored):
        return True
    for row in log.records:
        step = row["step"]
        if step in {"read", "normal-restore", "download"} and any(
            row.get(name) is True for name in ("entry_found", "value_present", "value_matches")
        ):
            return True
        status = row.get("http_status")
        if type(status) is int and 200 <= status < 300:
            if step == "save-upload":
                return True
            if step in {"save-create", "save-finalize"} and (
                row.get("ok") is True or row.get("signed_upload_url_present") is True
            ):
                return True
    return False


def token_rows(log):
    tokens = defaultdict(lambda: defaultdict(list))
    for row in log.records:
        if row["step"] in OPERATIONS:
            tokens[row.get("token_ordinal")][row["step"]].append(row)
    return tokens


def single(rows, step):
    values = rows.get(step, [])
    return values[0] if len(values) == 1 else {}


def config(log):
    rows = [row for row in log.records if row["step"] == "probe-config"]
    if len(rows) != 1:
        return None
    row = rows[0]
    if not all(isinstance(row.get(name), str) and SHA256.fullmatch(row[name]) for name in DIGESTS):
        return None
    if not SEED_KEY.fullmatch(row.get("key", "")):
        return None
    return row


def save_control(probe, control):
    """A false create response needs the same probe's complete, correlated D3 protocol."""
    target, positive = config(probe), config(control)
    if target is None or positive is None or control.malformed:
        return False
    if any(target[name] != positive[name] for name in SIGNATURE):
        return False
    refused_keys = {row.get("key") for row in probe.records if row["step"] == "save-create"}
    for ordinal, rows in token_rows(control).items():
        if ordinal is None:
            continue
        read, download = single(rows, "read"), single(rows, "download")
        create, upload, finalize = (single(rows, step) for step in ("save-create", "save-upload", "save-finalize"))
        key = create.get("key", "")
        if not SAVE_KEY.fullmatch(key) or not key.endswith("-" + str(ordinal)) or key in refused_keys:
            continue
        if not (read.get("entry_found") is True and read.get("http_status") == 200
                and download.get("value_present") is True and download.get("value_matches") is True
                and type(download.get("http_status")) is int and 200 <= download["http_status"] < 300):
            continue
        if not (create.get("http_status") == 200 and create.get("ok") is True
                and create.get("signed_upload_url_present") is True
                and type(upload.get("http_status")) is int and 200 <= upload["http_status"] < 300
                and finalize.get("http_status") == 200 and finalize.get("ok") is True):
            continue
        if all(row.get("key") == key and row.get("version") == positive["version"]
               and row.get("save_value_sha256") == positive["save_value_sha256"]
               for row in (create, upload, finalize)):
            return True
    return False


def refused(row):
    return row.get("http_status") == 403 and row.get("twirp_code") == "permission_denied"


def classify(log, control=None):
    if access(log):
        return "access-obtained", {}
    tokens = token_rows(log)
    classifications = {}
    controlled = control is not None and save_control(log, control)
    probe_config = config(log)
    for ordinal, rows in tokens.items():
        read, create = single(rows, "read"), single(rows, "save-create")
        outcome = "unknown"
        if read and create and set(rows) == {"read", "save-create"}:
            if read.get("http_status") == 401 and create.get("http_status") == 401:
                outcome = "unauthenticated"
            elif refused(read) and (refused(create) or (
                create.get("http_status") == 200 and create.get("ok") is False
                and create.get("signed_upload_url_present") is False and controlled
                and create.get("version") == probe_config["version"]
                and create.get("save_value_sha256") == probe_config["save_value_sha256"]
                and SAVE_KEY.fullmatch(create.get("key", ""))
            )):
                outcome = "denied"
        classifications[ordinal] = outcome
    summaries = [row for row in log.records if row["step"] == "discover-summary"]
    complete = False
    if len(summaries) == 1:
        summary = summaries[0]
        selected = summary.get("selected")
        complete = (integer(selected) and selected > 0 and summary.get("discovered") == selected
                    and summary.get("omitted") == 0 and set(tokens) == set(range(1, selected + 1)))
    known = all(value in {"denied", "unauthenticated"} for value in classifications.values())
    accepted = "denied" in classifications.values()
    invalid = log.malformed or any(row["step"] == "unclassified" for row in log.records)
    verdict = "denial-proven" if complete and known and accepted and not invalid else "unknown"
    return verdict, classifications


def read_log(path):
    return parse(sys.stdin.read() if path == "-" else Path(path).read_text(encoding="utf-8-sig"))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("log")
    parser.add_argument("--save-control", help="D3 job log made by the same probe")
    parser.add_argument("--sanitize", action="store_true", help="write allowlisted fixture fields instead of a verdict")
    args = parser.parse_args()
    if args.sanitize and args.save_control:
        parser.error("--sanitize takes one log, without --save-control")
    if args.log == "-" and args.save_control == "-":
        parser.error("only one log may use standard input")
    try:
        log = read_log(args.log)
        control = read_log(args.save_control) if args.save_control else None
    except (OSError, UnicodeError):
        parser.exit(2, "probe-verdict: a log could not be read\n")
    if args.sanitize:
        for line in log.restored:
            print(line)
        for row in log.records:
            print(PREFIX + json.dumps(row, separators=(",", ":"), sort_keys=True))
        if log.malformed:
            print(PREFIX + '{"step":"unclassified"}')
        return
    verdict, tokens = classify(log, control)
    print(verdict)
    for ordinal, outcome in sorted(tokens.items(), key=lambda pair: pair[0] or 0):
        print("token {}: {}".format(ordinal if ordinal is not None else "unknown", outcome), file=sys.stderr)


if __name__ == "__main__":
    main()
