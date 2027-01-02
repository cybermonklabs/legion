#!/usr/bin/env python3
"""Turn one protected-cluster capture into the gateway's sandbox fixtures.

The capture is the watch stream of `pod-evidence-capture.sh`: one compact JSON
watch event a line. For each runtime leg this reads the object of that leg's
DELETED event, which is the object the daemon's own pod watch records
(recordPodEvent in packages/daemon/internal/agentsession/gateway/podwatch.go),
substitutes every identifier of the cluster that ran it, and writes
packages/daemon/internal/agentsession/gateway/testdata/sandbox-<leg>.json.

It refuses to write a fixture in which any identifier of the run survives, so a
capture can never publish a pod, a node, an address or a run's own UUIDs.

Usage: pod-evidence-fixture.py --capture <dir> [--testdata <dir>]
"""
import argparse
import json
import pathlib
import re
import sys

# The identifiers the fixtures carry instead of the run's. They are this
# package's own test constants, so the fixture drives the existing rig unchanged.
POD_NAMESPACE = "legion"
POD_NAME = "issue-7"
POD_UID = "a1d0f6c8-8f3b-4c56-9f05-3f2e6c9f0f11"
POD_CONTAINER = "executor"
PROBE_CONTAINER = "probe"
TEST_INCARNATIONS = {
    "gvisor": ["11111111-1111-4111-8111-111111111111",
               "22222222-2222-4222-8222-222222222222"],
    "microvm": ["33333333-3333-4333-8333-333333333333",
                "44444444-4444-4444-8444-444444444444"],
}

UUID_RE = re.compile(r"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}")
IPV4_RE = re.compile(r"\b(?:\d{1,3}\.){3}\d{1,3}\b")


def deleted_objects(capture: pathlib.Path):
    """The object of each DELETED event, keyed by the pod's leg label."""
    found = {}
    for line in (capture / "watch.jsonl").read_text().splitlines():
        line = line.strip()
        if not line:
            continue
        event = json.loads(line)
        if event.get("type") != "DELETED":
            continue
        obj = event.get("object") or {}
        leg = ((obj.get("metadata") or {}).get("labels") or {}).get("legion.dev/sandbox")
        if leg:
            found[leg] = obj
    return found


def substitute(obj, leg, run_incarnations):
    """Replace every identifier of the run. The shape the runtime produced stays."""
    pod = json.loads(json.dumps(obj))
    meta = pod.setdefault("metadata", {})
    meta["namespace"] = POD_NAMESPACE
    meta["name"] = POD_NAME
    meta["uid"] = POD_UID
    meta["resourceVersion"] = "7"
    for gone in ("annotations", "labels", "managedFields", "ownerReferences",
                 "generateName", "selfLink", "finalizers"):
        meta.pop(gone, None)

    spec = pod.setdefault("spec", {})
    for gone in ("nodeName", "nodeSelector", "serviceAccountName", "serviceAccount",
                 "volumes", "tolerations", "schedulerName", "priorityClassName",
                 "imagePullSecrets", "hostname", "subdomain"):
        spec.pop(gone, None)
    for container in spec.get("containers", []) + spec.get("initContainers", []):
        container.pop("env", None)
        container.pop("image", None)
        container.pop("command", None)
        container.pop("args", None)
        container.pop("volumeMounts", None)
        if container.get("name") == PROBE_CONTAINER:
            container["name"] = POD_CONTAINER

    status = pod.setdefault("status", {})
    for gone in ("hostIP", "podIP", "podIPs", "hostIPs", "nominatedNodeName"):
        status.pop(gone, None)
    for statuses in ("containerStatuses", "initContainerStatuses"):
        for container in status.get(statuses, []) or []:
            for gone in ("containerID", "imageID", "image"):
                container.pop(gone, None)
            if container.get("name") == PROBE_CONTAINER:
                container["name"] = POD_CONTAINER

    # The two incarnations the writer wrote, in the order the file holds them,
    # become this leg's fixed test UUIDs, in the message and nowhere else.
    body = json.dumps(pod)
    wanted = TEST_INCARNATIONS[leg]
    for original, replacement in zip(run_incarnations, wanted):
        body = body.replace(original, replacement)
    return json.loads(body), wanted


def refuse_surviving_identifiers(body: str, leg: str, run_incarnations, run_id: str):
    """Every UUID and address in the fixture must be one this file chose."""
    allowed = set(TEST_INCARNATIONS[leg]) | {POD_UID}
    for found in set(UUID_RE.findall(body)):
        if found.lower() not in allowed:
            raise SystemExit(f"{leg}: the fixture still holds the identifier {found}")
    if IPV4_RE.search(body):
        raise SystemExit(f"{leg}: the fixture still holds an address")
    for original in run_incarnations:
        if original in body:
            raise SystemExit(f"{leg}: the fixture still holds a run incarnation")
    if run_id and run_id in body:
        raise SystemExit(f"{leg}: the fixture still holds the run id")


def main():
    here = pathlib.Path(__file__).resolve().parents[2]
    ap = argparse.ArgumentParser()
    ap.add_argument("--capture", required=True)
    ap.add_argument("--testdata", default=str(
        here / "packages/daemon/internal/agentsession/gateway/testdata"))
    a = ap.parse_args()

    capture = pathlib.Path(a.capture)
    testdata = pathlib.Path(a.testdata)
    ids = json.loads((capture / "ids.json").read_text())
    run_id = (capture / "run-id.txt").read_text().strip() if (capture / "run-id.txt").exists() else ""
    objects = deleted_objects(capture)

    legs = {"gvisor": ("ga", "gb"), "microvm": ("va", "vb")}
    missing = [leg for leg in legs if leg not in objects]
    if missing:
        # A leg with no DELETED event has no reading. Saying so is the result.
        print(f"UNKNOWN: the capture holds no deleted pod for {', '.join(missing)}", file=sys.stderr)

    for leg, (first, second) in legs.items():
        if leg not in objects:
            continue
        run_incarnations = [ids[first], ids[second]]
        pod, wanted = substitute(objects[leg], leg, run_incarnations)
        fixture = {
            "runtime": leg,
            "container": POD_CONTAINER,
            "incarnations": wanted,
            "pod": pod,
        }
        body = json.dumps(fixture, indent=2, sort_keys=True) + "\n"
        refuse_surviving_identifiers(body, leg, run_incarnations, run_id)
        out = testdata / f"sandbox-{leg}.json"
        out.write_text(body)
        print("wrote", out)

    return 1 if missing else 0


if __name__ == "__main__":
    sys.exit(main())
