#!/usr/bin/env python3
"""Turn one termination-evidence capture into the gateway's sandbox fixtures.

The capture is the artifact of one run of the Pods scripts/e2e/pod-evidence-pods.py writes: its
watch stream (one compact JSON watch event a line, watch.jsonl) and its reads of the nodes
(nodes*.json). For each runtime this reads the object of that Pod's DELETED event, which is the
object the daemon's own pod watch records (recordPodEvent in
packages/daemon/internal/agentsession/gateway/podwatch.go), substitutes every identifier of the
cluster that ran it, and writes packages/daemon/internal/agentsession/gateway/testdata/sandbox-<runtime>.json.

Each probe container names its role, shape, termination path and the incarnations its writer
wrote in its own environment (scripts/e2e/pod-evidence-pods.py puts them there), so the deleted
object says which line each container wrote. The fixture lists the one release container, the
shipping mount, apart from the diagnostic containers: the release check reads only the release
container.

Each fixture names its venue, read from the node the pod ran on: the project in the node's
providerID and the prefix of its name. Only "production", the cluster theorem-us-central1, counts
for c-stop. A staging run is a rehearsal: its fixture says "staging", and the gateway test judges
it and still fails. A node the reads do not hold gives "unknown", which counts for nothing.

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
# The project of each venue's nodes, read from their providerID. The project decides the venue: GKE
# cuts the cluster name in a node's name to 16 characters, so theorem-us-central1 and
# theorem-us-central1-stg both give gke-theorem-us-centr- (gk3- on provisioned pools), and the name
# only confirms the cluster.
VENUE_PROJECTS = {"theorem-agent-infra": "production", "theorem-agent-staging": "staging"}
NODE_NAME_RE = re.compile(r"gk[e3]-theorem-us-centr-.+")
PROVIDER_RE = re.compile(r"gce://([^/]+)/[^/]+/[^/]+")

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


def nodes_by_name(capture: pathlib.Path):
    nodes = {}
    for path in capture.glob("nodes*.json"):
        for item in json.loads(path.read_text()).get("items", []):
            name = (item.get("metadata") or {}).get("name", "")
            if name:
                nodes[name] = item
    return nodes


def venue_of(obj, nodes):
    """The venue of the node the pod ran on, and why, in words that name no node."""
    node = (obj.get("spec") or {}).get("nodeName", "")
    item = nodes.get(node)
    if not node or item is None:
        return "unknown", "the capture's node reads do not hold the node the pod ran on"
    match = PROVIDER_RE.fullmatch((item.get("spec") or {}).get("providerID", ""))
    project = match.group(1) if match else ""
    venue = VENUE_PROJECTS.get(project)
    if venue is None or not NODE_NAME_RE.fullmatch(node):
        return "unknown", f"its node's project ({project or 'none'}) and name match no venue"
    return venue, f"its node runs in project {project}, in a cluster named theorem-us-central1"


def probe_containers(pod):
    """Each probe container's role, shape, path and incarnations, from its own environment."""
    out = []
    for container in (pod.get("spec") or {}).get("containers", []):
        env = {e["name"]: e.get("value", "") for e in container.get("env", [])}
        if "PROBE_ROLE" not in env:
            raise SystemExit(f"container {container.get('name')} is no probe container: no PROBE_ROLE")
        out.append({"role": env["PROBE_ROLE"], "shape": env["PROBE_SHAPE"], "name": container["name"],
                    "path": env["EVIDENCE_PATH"],
                    "incarnations": env["INCARNATIONS"].split()})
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
    # A node's providerID names its project, zone and instance: none of it may reach a fixture.
    if "gce://" in body or re.search(r"gk[e3]-", body) or any(name in body for name in CLUSTER_NAMES + ("theorem-us-centr",)):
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
    nodes = nodes_by_name(capture)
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
            wanted = [test_incarnation(leg_index, index, line) for line in range(1, len(c["incarnations"]) + 1)]
            replacements.update(zip(c["incarnations"], wanted))
            entries.append({"shape": c["shape"], "name": c["name"], "path": c["path"], "incarnations": wanted})
        pod = substitute(obj, replacements)
        venue, why = venue_of(obj, nodes)
        fixture = {"runtime": leg, "venue": venue, "release": entries[0], "diagnostics": entries[1:], "pod": pod}
        body = json.dumps(fixture, indent=2, sort_keys=True) + "\n"
        allowed = set(replacements.values()) | {POD_UID}
        originals = list(replacements) + [(obj.get("metadata") or {}).get("uid", "-"),
                                          (obj.get("metadata") or {}).get("name", "-")]
        refuse_surviving_identifiers(body, leg, allowed, originals, run_id, set(nodes))
        out = testdata / f"sandbox-{leg}.json"
        out.write_text(body)
        print("wrote", out)
        print(f"{leg}: venue {venue}: {why}", file=sys.stderr)
        if venue != "production":
            print(f"{leg}: this capture qualifies nothing for c-stop, which counts only a run on the "
                  "production cluster; the gateway test will judge it and fail", file=sys.stderr)

    return 1 if missing else 0


if __name__ == "__main__":
    sys.exit(main())
