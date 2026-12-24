"""Identify search-copy snapshots and read their worker-side provisioning time."""

import json
import re
import subprocess
from datetime import date, datetime, timedelta, timezone

API_GROUP = "snapshot.storage.k8s.io"
RESOURCE = "volumesnapshots." + API_GROUP
MAX_AGE = timedelta(hours=36)
CLONE_VOLUME = "search-copy"
RECORD = "copy-refresh.json"
UUID = r"[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}"
NAME = re.compile(r"dispatch-eval-copy-(\d{4}-\d{2}-\d{2})-" + UUID)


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


def provision_seconds(namespace, pod, *, run):
    # Events are the CSI driver's start and finish, not queue admission or container startup.
    claim = f"{pod}-{CLONE_VOLUME}"
    events = json.loads(run(["kubectl", "-n", namespace, "get", "events", "--field-selector",
                             f"involvedObject.kind=PersistentVolumeClaim,involvedObject.name={claim}", "-o", "json"],
                            capture_output=True, check=True, text=True, timeout=30).stdout)["items"]
    started, finished = [], []
    for event in events:
        reason = event.get("reason")
        if event.get("involvedObject", {}).get("name") != claim or reason not in ("Provisioning", "ProvisioningSucceeded"):
            continue
        at = event.get("eventTime") or event.get("firstTimestamp")
        if at:
            (started if reason == "Provisioning" else finished).append(timestamp(at))
    if started and finished and min(finished) >= min(started):
        return (min(finished) - min(started)).total_seconds()
    return None
