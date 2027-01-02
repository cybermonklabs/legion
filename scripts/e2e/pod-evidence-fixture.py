#!/usr/bin/env python3
"""Turn one protected termination-evidence capture into the gateway's sandbox fixtures.

The capture is the artifact of the staging check termination-evidence: its watch stream (one
compact JSON watch event a line, watch.jsonl) and its reads of the nodes. For each runtime this
reads the object of that Pod's DELETED event, which is the object the daemon's own pod watch
records (recordPodEvent in packages/daemon/internal/agentsession/gateway/podwatch.go),
substitutes every identifier of the cluster that ran it, and writes
packages/daemon/internal/agentsession/gateway/testdata/sandbox-<runtime>.json.

Each probe container names its role, shape, termination path and the two incarnations its writer
wrote in its own environment (scripts/e2e/pod-evidence-pods.py puts them there), so the deleted
object says which line each container wrote. The fixture lists the one release container, the
shipping mount, apart from the diagnostic containers: the release check reads only the release
container.

It refuses to write a fixture in which any identifier of the run survives, so a capture can never
publish a pod, a node, an address or a run's own UUIDs.

Usage: pod-evidence-fixture.py --capture <dir> [--testdata <dir>]
"""
import argparse
import json
import pathlib
import re
import sys

# The identifiers the fixtures carry instead of the run's. They are this package's own test
# constants, so the fixture drives the existing rig unchanged.
POD_NAMESPACE = "legion"
POD_NAME = "issue-7"
POD_UID = "a1d0f6c8-8f3b-4c56-9f05-3f2e6c9f0f11"
LEGS = ("gvisor", "microvm")
CLUSTER_NAMES = ("theorem-us-central1", "theorem-agent-staging", "theorem-agent-infra")

UUID_RE = re.compile(r"[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}")
IPV4_RE = re.compile(r"\b(?:\d{1,3}\.){3}\d{1,3}\b")


def test_incarnation(leg_index, container_index, line):
    """A fixed, readable test UUID for one line of one container of one runtime; the release
    container is index 0."""
    return f"00000000-0000-4000-8000-{leg_index:04d}{container_index:04d}{line:04d}"


def deleted_objects(capture: pathlib.Path):
    """The object of each DELETED event, keyed by the pod's runtime label."""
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
            if leg in found:
                raise SystemExit(f"{leg}: the capture holds two deleted pods for one runtime; "
                                 "the run was not one pod per runtime")
            found[leg] = obj
    return found


def node_names(capture: pathlib.Path):
    names = set()
    for path in capture.glob("nodes*.json"):
        for item in json.loads(path.read_text()).get("items", []):
            names.add((item.get("metadata") or {}).get("name", ""))
    return names - {""}


def probe_containers(pod):
    """Each probe container's role, shape, path and incarnations, from its own environment."""
    out = []
    for container in (pod.get("spec") or {}).get("containers", []):
        env = {e["name"]: e.get("value", "") for e in container.get("env", [])}
        if "PROBE_ROLE" not in env:
            raise SystemExit(f"container {container.get('name')} is no probe container: no PROBE_ROLE")
        out.append({"role": env["PROBE_ROLE"], "shape": env["PROBE_SHAPE"], "name": container["name"],
                    "path": env["EVIDENCE_PATH"],
                    "incarnations": [env["INCARNATION_A"], env["INCARNATION_B"]]})
    return out


def substitute(obj, replacements):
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
                 "imagePullSecrets", "hostname", "subdomain", "affinity"):
        spec.pop(gone, None)
    for container in spec.get("containers", []) + spec.get("initContainers", []):
        for gone in ("env", "image", "command", "args", "volumeMounts"):
            container.pop(gone, None)

    status = pod.setdefault("status", {})
    for gone in ("hostIP", "podIP", "podIPs", "hostIPs", "nominatedNodeName"):
        status.pop(gone, None)
    for statuses in ("containerStatuses", "initContainerStatuses"):
        for container in status.get(statuses, []) or []:
            for gone in ("containerID", "imageID", "image", "volumeMounts"):
                container.pop(gone, None)

    # The incarnations the writers wrote become fixed test UUIDs, in the messages and nowhere else.
    body = json.dumps(pod)
    for original, replacement in replacements.items():
        body = body.replace(original, replacement)
    return json.loads(body)


def refuse_surviving_identifiers(body, leg, allowed, originals, run_id, nodes):
    """Every UUID and address in the fixture must be one this file chose."""
    for found in set(UUID_RE.findall(body)):
        if found.lower() not in allowed:
            raise SystemExit(f"{leg}: the fixture still holds the identifier {found}")
    if IPV4_RE.search(body):
        raise SystemExit(f"{leg}: the fixture still holds an address")
    for original in originals:
        if original in body:
            raise SystemExit(f"{leg}: the fixture still holds a run incarnation")
    if run_id and run_id in body:
        raise SystemExit(f"{leg}: the fixture still holds the run id")
    if "gke-" in body or any(name in body for name in CLUSTER_NAMES):
        raise SystemExit(f"{leg}: the fixture still names the cluster or one of its nodes")
    for node in nodes:
        if node in body:
            raise SystemExit(f"{leg}: the fixture still names a node of the cluster")


def main():
    here = pathlib.Path(__file__).resolve().parents[2]
    ap = argparse.ArgumentParser()
    ap.add_argument("--capture", required=True)
    ap.add_argument("--testdata", default=str(
        here / "packages/daemon/internal/agentsession/gateway/testdata"))
    a = ap.parse_args()

    capture = pathlib.Path(a.capture)
    testdata = pathlib.Path(a.testdata)
    nodes = node_names(capture)
    objects = deleted_objects(capture)

    missing = [leg for leg in LEGS if leg not in objects]
    if missing:
        # A runtime with no DELETED event has no reading. Saying so is the result.
        print(f"UNKNOWN: the capture holds no deleted pod for {', '.join(missing)}", file=sys.stderr)

    for leg_index, leg in enumerate(LEGS, start=1):
        if leg not in objects:
            continue
        obj = objects[leg]
        run_id = ((obj.get("metadata") or {}).get("labels") or {}).get("legion.dev/run", "")
        containers = probe_containers(obj)
        releases = [c for c in containers if c["role"] == "release"]
        if len(releases) != 1 or releases[0]["shape"] != "shipping":
            raise SystemExit(f"{leg}: the pod holds {len(releases)} release containers; it needs exactly "
                             "one, with the shipping mount")
        diagnostics = [c for c in containers if c["role"] == "diagnostic"]
        replacements, entries = {}, []
        for index, c in enumerate(releases + diagnostics):
            wanted = [test_incarnation(leg_index, index, line) for line in (1, 2)]
            replacements.update(zip(c["incarnations"], wanted))
            entries.append({"shape": c["shape"], "name": c["name"], "path": c["path"], "incarnations": wanted})
        pod = substitute(obj, replacements)
        fixture = {"runtime": leg, "release": entries[0], "diagnostics": entries[1:], "pod": pod}
        body = json.dumps(fixture, indent=2, sort_keys=True) + "\n"
        allowed = set(replacements.values()) | {POD_UID}
        originals = list(replacements) + [(obj.get("metadata") or {}).get("uid", "-"),
                                          (obj.get("metadata") or {}).get("name", "-")]
        refuse_surviving_identifiers(body, leg, allowed, originals, run_id, nodes)
        out = testdata / f"sandbox-{leg}.json"
        out.write_text(body)
        print("wrote", out)

    return 1 if missing else 0


if __name__ == "__main__":
    sys.exit(main())
