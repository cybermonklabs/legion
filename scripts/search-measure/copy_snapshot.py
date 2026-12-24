"""Identify search-copy snapshots and read their worker-side provisioning time."""

import json
import math
import re
import subprocess
from datetime import date, datetime, timedelta, timezone
from pathlib import Path

API_GROUP = "snapshot.storage.k8s.io"
RESOURCE = "volumesnapshots." + API_GROUP
MAX_AGE = timedelta(hours=36)
CLONE_VOLUME = "search-copy"
RECORD = "copy-refresh.json"
UUID = r"[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}"
NAME = re.compile(r"dispatch-eval-copy-(\d{4}-\d{2}-\d{2})-" + UUID)
ISSUE_KEY = r"[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*"
KINDS = frozenset(("issue", "document", "comment", "ask", "message"))
TABLES = tuple((Path(__file__).resolve().parents[2] / "packages/envoy/scripts/corpus-copy-tables.txt")
               .read_text(encoding="ascii").split())
_TIMINGS = frozenset(("start", "download", "read_versions", "migrate", "prepare", "load", "sequences",
                      "keys", "state", "rewrite", "indexes", "analyze", "restart", "textsearch"))
_DELETED = {
    "issues": {"key": ISSUE_KEY},
    **{table: {"id": UUID} for table in ("artifacts", "comments", "asks", "messages")},
    "document_search": {"artifact_id": UUID},
    **{table: {owner: UUID, "block_id": r"[A-Za-z0-9._:-]{1,128}"}
       for kind, owner in (("document", "artifact_id"), ("comment", "comment_id"),
                           ("message", "message_id"), ("ask", "ask_id"))
       for table in (f"{kind}_blocks", f"{kind}_block_texts") if table in TABLES},
}


def _match(pattern, value):
    return isinstance(value, str) and re.fullmatch(pattern, value) is not None


def _fields(value, *wanted):
    if not isinstance(value, dict) or value.keys() != set(wanted):
        raise ValueError


def _count(value):
    return type(value) is int and value >= 0


def _seconds(value):
    return type(value) in (int, float) and value >= 0 and math.isfinite(value)


def restore_summary(rows):
    """Keep the subset of restore output that a later copy uses."""
    summary = []
    for row in rows:
        kind = row["kind"]
        if kind == "night" and row["status"] == "selected":
            summary.append({key: row[key] for key in ("kind", "status", "night")})
        elif kind == "timing":
            summary.append({key: row[key] for key in ("kind", "part", "seconds", "status")})
        elif kind == "deleted":
            table = row["table"].removeprefix("public.")
            if "row_key" not in row:
                summary.append({"kind": kind, "table": table, "rows": row["rows"], "deleted": row["deleted"]})
            elif table in _DELETED and (table != "artifacts" or row["row_key"].get("kind") == "doc"):
                summary.append({"kind": kind, "table": table,
                                "row_key": {field: row["row_key"][field] for field in _DELETED[table]}})
    return summary


def validate_record(record, *, snapshot=None, night=None):
    """The disk and the Job log are both untrusted inputs to a copy record."""
    try:
        _fields(record, "version", "snapshot", "export_night", "main_commit", "restore_seconds",
                "restore", "restored_coverage", "restored_search_items", "skewed_items")
        name = record["snapshot"]
        day = export_night(name) if isinstance(name, str) else None
        if (type(record["version"]) is not int or record["version"] != 1 or day is None
                or day != record["export_night"] or snapshot not in (None, name) or night not in (None, day)
                or not _match(r"[0-9a-f]{40}", record["main_commit"]) or not _seconds(record["restore_seconds"])):
            raise ValueError
        coverage = record["restored_coverage"]
        _fields(coverage, "items", "current", "not_current")
        if not all(map(_count, coverage.values())) or coverage["current"] + coverage["not_current"] != coverage["items"]:
            raise ValueError
        counts = record["restored_search_items"]
        _fields(counts, "fill", "items", "sources")
        fill, items, sources = counts["fill"], counts["items"], counts["sources"]
        _fields(sources, *KINDS)
        if (not isinstance(fill, list) or len(fill) != 1 or fill[0] is not True
                or not isinstance(items, dict) or not items.keys() <= KINDS
                or not all(map(_count, items.values())) or not all(map(_count, sources.values()))
                or any(n and not items.get(kind) for kind, n in sources.items())):
            raise ValueError
        skew = record["skewed_items"]
        _fields(skew, "items", "count", "window_start")
        start = datetime.fromisoformat(day).replace(tzinfo=timezone.utc) - timedelta(hours=1)
        keys = skew["items"]
        if (skew["window_start"] != start.isoformat() or not isinstance(keys, list)
                or not _count(skew["count"]) or skew["count"] != len(keys)
                or any(not _match(rf"(?:issue:{ISSUE_KEY}|(?:doc|comment|ask|message):{UUID})", key) for key in keys)
                or sorted(set(keys)) != keys):
            raise ValueError
        if not isinstance(record["restore"], list):
            raise ValueError
        nights = []
        for row in record["restore"]:
            kind = row["kind"]
            if kind == "night":
                _fields(row, "kind", "status", "night")
                if row["status"] != "selected":
                    raise ValueError
                nights.append(row["night"])
            elif kind == "timing":
                _fields(row, "kind", "part", "seconds", "status")
                if row["part"] not in _TIMINGS or not _seconds(row["seconds"]) or type(row["status"]) is not int or row["status"] != 0:
                    raise ValueError
            elif kind == "deleted" and "row_key" in row:
                _fields(row, "kind", "table", "row_key")
                fields = _DELETED[row["table"]]
                _fields(row["row_key"], *fields)
                if any(not _match(pattern, row["row_key"][key]) for key, pattern in fields.items()):
                    raise ValueError
            elif kind == "deleted":
                _fields(row, "kind", "table", "rows", "deleted")
                if row["table"] not in TABLES or not all(map(_count, (row["rows"], row["deleted"]))) or row["deleted"] > row["rows"]:
                    raise ValueError
            else:
                raise ValueError
        if nights != [day]:
            raise ValueError
    except (OverflowError, ValueError, TypeError, KeyError):
        raise ValueError("Invalid snapshot refresh record") from None
    return record


def validate_evidence(evidence):
    try:
        _fields(evidence, "restore_size", "ready_at", "deleted")
        if (not _match(r"[1-9][0-9]*(?:[KMGTPE]i?)?", evidence["restore_size"])
                or not _match(r"[0-9T:.+-]+Z?", evidence["ready_at"])
                or not isinstance(evidence["deleted"], list)
                or any(not isinstance(name, str) or export_night(name) is None for name in evidence["deleted"])):
            raise ValueError
        timestamp(evidence["ready_at"])
    except (TypeError, ValueError):
        raise ValueError("Invalid snapshot refresh evidence") from None
    return evidence


def timestamp(value):
    stamp = datetime.fromisoformat(value)
    if stamp.tzinfo is None:
        raise ValueError("Kubernetes timestamp lacks a time zone")
    return stamp.astimezone(timezone.utc)


def export_night(name):
    if match := NAME.fullmatch(name):
        try:
            return date.fromisoformat(match[1]).isoformat()
        except ValueError:
            pass
    return None


def snapshots(namespace, *, run=subprocess.run):
    return json.loads(run(["kubectl", "-n", namespace, "get", RESOURCE, "-o", "json"],
                          capture_output=True, check=True, timeout=30, text=True).stdout)["items"]


def newest(rows, snapshot_class, requested, *, now):
    eligible = []
    for row in rows:
        meta = row["metadata"]
        name = meta["name"]
        night = export_night(name)
        if (night is None or (requested is not None and night != requested) or meta.get("deletionTimestamp")
                or row["spec"].get("volumeSnapshotClassName") != snapshot_class
                or row.get("status", {}).get("readyToUse") is not True):
            continue
        created = timestamp(meta["creationTimestamp"])
        if timedelta(0) <= now - created < MAX_AGE:
            eligible.append((night, created, name))
    return max(eligible)[2] if eligible else None


def _claim_events(namespace, pod, run):
    claim = f"{pod}-{CLONE_VOLUME}"
    events = json.loads(run(["kubectl", "-n", namespace, "get", "events", "--field-selector",
                             f"involvedObject.kind=PersistentVolumeClaim,involvedObject.name={claim}", "-o", "json"],
                            capture_output=True, check=True, text=True, timeout=30).stdout)["items"]
    return [event for event in events if event.get("involvedObject", {}).get("name") == claim]


def lost_snapshot(namespace, pod, snapshot, *, run):
    for event in _claim_events(namespace, pod, run):
        if event.get("reason") != "ProvisioningFailed":
            continue
        message = event.get("message", "")
        if snapshot in message:
            if re.search(r"not found|does not exist|delet(?:ed|ing|ion)", message, re.I):
                return f"snapshot {snapshot} disappeared before its disk could be provisioned"
            if re.search(r"snapshot.{0,100}(?:not ready|error state|failed)", message, re.I):
                return f"snapshot {snapshot} could not provision a disk"
    return None


def provision_seconds(namespace, pod, *, run):
    # Events are the CSI driver's start and finish, not queue admission or container startup.
    events = _claim_events(namespace, pod, run)
    started, finished = [], []
    for event in events:
        reason = event.get("reason")
        if reason not in ("Provisioning", "ProvisioningSucceeded"):
            continue
        at = event.get("eventTime") or event.get("firstTimestamp")
        if at:
            (started if reason == "Provisioning" else finished).append(timestamp(at))
    if started and finished and min(finished) >= min(started):
        return (min(finished) - min(started)).total_seconds()
    return None
