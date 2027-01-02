#!/usr/bin/env python3
"""Derive the probe Pods for the protected termination-evidence run from the shipping render.

The release check has to read the termination file exactly where the issue pod ships it. So this
script does not describe that container: it takes the pod template the daemon's own renderer
emits (packages/daemon/internal/runtime/sandbox, podTemplate) for each runtime and copies, from
the shipping container, every field that decides where the file lands and who writes it:

  - terminationMessagePath and terminationMessagePolicy
  - the container and pod securityContext
  - every volumeMount whose path holds the termination file's directory, and its volume, which
    must be an emptyDir (a Secret or a claim would need objects the run does not have)
  - runtimeClassName, mapped only through --runtime-class for a cluster that names the same
    handler differently
  - terminationGracePeriodSeconds, because the daemon's delete uses the pod's own grace period
  - io.katacontainers.* annotations, which shape the microVM

Everything else is replaced or dropped, and derivation.json lists each change, so a reviewer can
read the whole difference between the shipping pod and the probe. The image becomes the published
worker image by digest, and the command runs the shipped writer twice and then waits to be
deleted.

Other placements of the termination file may ride in the same Pod as diagnostic containers, one
each, with the release container's image and securityContext. They are diagnostics: the release
check reads only the shipping container, and no diagnostic can stand in for it.

The containers carry PROBE_ROLE, PROBE_SHAPE and the incarnations their writer writes
(INCARNATIONS, space-separated) in their environment, so the deleted Pod's own object tells the
fixture script which lines each container wrote.

Usage:
  pod-evidence-pods.py --render gvisor=<file> --render microvm=<file>
                       --image <repo@sha256:...> --out <dir>
                       [--container roles] [--namespace default]
                       [--runtime-class legion-microvm-roomy=microvm]
                       [--no-diagnostics] [--run-id <id>]

A render file may hold a Pod, a pod template ({"metadata", "spec"}) or a Sandbox whose
spec.podTemplate holds one.
"""
import argparse
import copy
import json
import os
import pathlib
import posixpath
import sys
import uuid

WRITER = "/opt/legion/bin/legion-harness executor write-termination-evidence"
ACTIVE_DEADLINE_SECONDS = 1800
# The issue pod's executor is a child of the launcher in the roles container, so one termination file
# collects every executor incarnation of that container's life, and the kubelet reports it only when
# the container ends. The writer takes at most 26 incarnations in one file; the release container
# writes all 26, so the run reads the largest file a shipping container can hold.
RELEASE_INCARNATIONS = 26
DIAGNOSTIC_INCARNATIONS = 2

# The probe's container script. It runs the real writer once for each incarnation, in order, as the
# executors of one container's life do; prints what the file holds afterwards; and then waits so the
# pod is deleted while it runs, which is the case a stop has to answer. A failed write is reported
# and the container stays up, so one run tells both whether the writes worked and what the deletion
# records.
SCRIPT = r"""set -u
echo "probe: start $(date -u +%Y-%m-%dT%H:%M:%SZ) role=$PROBE_ROLE shape=$PROBE_SHAPE"
id || true
# The API reports no runsc or Kata version, so the sandbox names itself: gVisor prints its banner
# in dmesg, and a microVM reports its guest kernel.
echo "probe: runtime uname=$(uname -r) version=$(cat /proc/version 2>&1)"
dmesg 2>&1 | head -8 | sed 's/^/probe: dmesg: /' || true
ls -ld "$(dirname "$EVIDENCE_PATH")" 2>&1 || true
ls -l "$EVIDENCE_PATH" || echo "probe: $EVIDENCE_PATH is absent"
grep -F " $(dirname "$EVIDENCE_PATH")" /proc/self/mounts 2>&1 || true
for inc in $INCARNATIONS; do
  rc=0
  $WRITER --incarnation "$inc" --path "$EVIDENCE_PATH" || rc=$?
  echo "probe: writer exit for incarnation $inc: $rc"
done
echo "probe: the file now reads back as:"
sed -n l "$EVIDENCE_PATH" 2>&1 || true
stat -c 'probe: after mode=%a owner=%U:%G size=%s' "$EVIDENCE_PATH" 2>&1 || true
trap 'echo "probe: SIGTERM at $(date -u +%Y-%m-%dT%H:%M:%SZ)"; exit 0' TERM
echo "probe: ready $(date -u +%Y-%m-%dT%H:%M:%SZ)"
while true; do sleep 1; done
"""

RESOURCES = {"requests": {"cpu": "100m", "memory": "128Mi", "ephemeral-storage": "64Mi"},
             "limits": {"cpu": "100m", "memory": "128Mi", "ephemeral-storage": "64Mi"}}

DIAGNOSTIC_DIR = "/run/legion-executor"
# shape: (terminationMessagePath, emptyDir for its directory or None)
DIAGNOSTICS = {
    "default": ("/dev/termination-log", None),
    "run-dir": (DIAGNOSTIC_DIR + "/termination-log", None),
    "memory-dir": (DIAGNOSTIC_DIR + "/termination-log", {"medium": "Memory", "sizeLimit": "1Mi"}),
    "disk-dir": (DIAGNOSTIC_DIR + "/termination-log", {"sizeLimit": "16Mi"}),
}


def pod_template(render):
    """The {"metadata", "spec"} of a Pod, a pod template or a Sandbox."""
    if render.get("kind") == "Sandbox":
        render = (render.get("spec") or {}).get("podTemplate") or {}
    spec = render.get("spec") or {}
    if "containers" not in spec:
        raise SystemExit("the render holds no pod spec with containers")
    return render.get("metadata") or {}, spec


def holds(mount_path, directory):
    """Whether a mount at mount_path holds directory, so it decides where a file in it lands."""
    mount_path, directory = posixpath.normpath(mount_path), posixpath.normpath(directory)
    return directory == mount_path or directory.startswith(mount_path.rstrip("/") + "/")


def probe_env(role, shape, path, incarnations):
    return [
        {"name": "PROBE_ROLE", "value": role},
        {"name": "PROBE_SHAPE", "value": shape},
        {"name": "WRITER", "value": WRITER},
        {"name": "EVIDENCE_PATH", "value": path},
        {"name": "INCARNATIONS", "value": " ".join(incarnations)},
    ]


def derive(leg, render, image, container_name, namespace, class_map, diagnostics, run_id):
    changes = []
    meta, spec = pod_template(render)
    shipping = next((c for c in spec["containers"] if c.get("name") == container_name), None)
    if shipping is None:
        raise SystemExit(f"{leg}: the render has no container {container_name!r}")
    path = shipping.get("terminationMessagePath")
    if not path:
        raise SystemExit(f"{leg}: the shipping container sets no terminationMessagePath; "
                         "the render is not the one that ships the executor's evidence")
    if shipping.get("terminationMessagePolicy") != "File":
        raise SystemExit(f"{leg}: the shipping container's terminationMessagePolicy is "
                         f"{shipping.get('terminationMessagePolicy')!r}, not File")
    directory = posixpath.dirname(path)
    volumes = {v["name"]: v for v in spec.get("volumes", [])}

    mounts, kept_volumes = [], []
    for mount in shipping.get("volumeMounts", []):
        if not holds(mount["mountPath"], directory):
            changes.append(f"container {container_name}: dropped volumeMount {mount['mountPath']}, "
                           "which does not hold the termination file's directory")
            continue
        volume = volumes.get(mount["name"])
        if volume is None or set(volume) - {"name"} != {"emptyDir"}:
            raise SystemExit(f"{leg}: the mount {mount['mountPath']} that holds {directory} is not an "
                             f"emptyDir ({volume}); the run cannot make its source")
        mounts.append(copy.deepcopy(mount))
        kept_volumes.append(copy.deepcopy(volume))

    incarnations = [str(uuid.uuid4()) for _ in range(RELEASE_INCARNATIONS)]
    release = {
        "name": container_name,
        "image": image,
        "command": ["/bin/sh", "-c", SCRIPT],
        "env": probe_env("release", "shipping", path, incarnations),
        "terminationMessagePath": path,
        "terminationMessagePolicy": "File",
        "resources": copy.deepcopy(RESOURCES),
    }
    if "securityContext" in shipping:
        release["securityContext"] = copy.deepcopy(shipping["securityContext"])
    if mounts:
        release["volumeMounts"] = mounts
    for field in sorted(set(shipping) - set(release) - {"volumeMounts"}):
        changes.append(f"container {container_name}: dropped {field}")
    for field in ("image", "command", "env", "resources"):
        changes.append(f"container {container_name}: replaced {field}")
    if "args" in shipping:
        changes.append(f"container {container_name}: dropped args")
    for other in spec["containers"]:
        if other.get("name") != container_name:
            changes.append(f"dropped container {other.get('name')}")
    for init in spec.get("initContainers", []):
        changes.append(f"dropped init container {init.get('name')}")

    ids = {"release": {"shape": "shipping", "container": container_name, "path": path,
                       "incarnations": incarnations}, "diagnostics": []}
    containers = [release]
    if diagnostics:
        for shape, (diag_path, empty_dir) in DIAGNOSTICS.items():
            name = f"diag-{shape}"
            diag_ids = [str(uuid.uuid4()) for _ in range(DIAGNOSTIC_INCARNATIONS)]
            diag = {
                "name": name,
                "image": image,
                "command": ["/bin/sh", "-c", SCRIPT],
                "env": probe_env("diagnostic", shape, diag_path, diag_ids),
                "terminationMessagePath": diag_path,
                "terminationMessagePolicy": "File",
                "resources": copy.deepcopy(RESOURCES),
            }
            if "securityContext" in shipping:
                diag["securityContext"] = copy.deepcopy(shipping["securityContext"])
            if empty_dir is not None:
                diag["volumeMounts"] = [{"name": name, "mountPath": DIAGNOSTIC_DIR}]
                kept_volumes.append({"name": name, "emptyDir": empty_dir})
            containers.append(diag)
            ids["diagnostics"].append({"shape": shape, "container": name, "path": diag_path,
                                       "incarnations": diag_ids})
        changes.append(f"added diagnostic containers {', '.join('diag-' + s for s in DIAGNOSTICS)}")

    runtime_class = spec.get("runtimeClassName")
    if runtime_class in class_map:
        changes.append(f"runtimeClassName {runtime_class} -> {class_map[runtime_class]}: "
                       "the target cluster names the same handler so")
        runtime_class = class_map[runtime_class]
    if not runtime_class:
        raise SystemExit(f"{leg}: the render names no runtimeClassName")

    labels = {"legion.dev/probe": "stop-evidence", "legion.dev/sandbox": leg, "legion.dev/run": run_id}
    annotations = {k: v for k, v in (meta.get("annotations") or {}).items() if k.startswith("io.katacontainers.")}
    for key in sorted(set(meta.get("annotations") or {}) - set(annotations)):
        changes.append(f"dropped annotation {key}")
    for key in sorted(set(meta.get("labels") or {})):
        changes.append(f"dropped label {key}")

    pod_spec = {
        "restartPolicy": "Never",
        "automountServiceAccountToken": False,
        "runtimeClassName": runtime_class,
        "activeDeadlineSeconds": ACTIVE_DEADLINE_SECONDS,
        "containers": containers,
    }
    if "terminationGracePeriodSeconds" in spec:
        pod_spec["terminationGracePeriodSeconds"] = spec["terminationGracePeriodSeconds"]
    if "securityContext" in spec:
        pod_spec["securityContext"] = copy.deepcopy(spec["securityContext"])
    if kept_volumes:
        pod_spec["volumes"] = kept_volumes
    for field in sorted(set(spec) - set(pod_spec) - {"initContainers", "volumes"}):
        changes.append(f"pod: dropped {field}")
    if spec.get("restartPolicy", "Always") != "Never":
        changes.append(f"pod: restartPolicy {spec.get('restartPolicy', 'Always')} -> Never")
    changes.append(f"pod: added activeDeadlineSeconds {ACTIVE_DEADLINE_SECONDS}")

    pod = {"apiVersion": "v1", "kind": "Pod",
           "metadata": {"name": f"stop-evidence-{leg}-{run_id}", "namespace": namespace, "labels": labels},
           "spec": pod_spec}
    if annotations:
        pod["metadata"]["annotations"] = annotations
    return pod, ids, changes


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--render", action="append", required=True, help="<runtime>=<render file>")
    ap.add_argument("--image", required=True, help="the published worker image, by digest")
    ap.add_argument("--out", required=True)
    ap.add_argument("--container", default="roles")
    ap.add_argument("--namespace", default="default")
    ap.add_argument("--runtime-class", action="append", default=[], help="<shipping name>=<target name>")
    ap.add_argument("--no-diagnostics", action="store_true")
    ap.add_argument("--run-id", default=None)
    a = ap.parse_args()

    if "@sha256:" not in a.image:
        raise SystemExit("--image must name the image by digest")
    renders = dict(item.split("=", 1) for item in a.render)
    if sorted(renders) != ["gvisor", "microvm"]:
        raise SystemExit("give one --render for gvisor and one for microvm")
    class_map = dict(item.split("=", 1) for item in a.runtime_class)
    run_id = a.run_id or os.urandom(3).hex()
    out = pathlib.Path(a.out)
    out.mkdir(parents=True, exist_ok=True)

    all_ids, derivation = {}, {"image": a.image, "container": a.container, "namespace": a.namespace,
                               "run_id": run_id, "changes": {}}
    for leg in ("gvisor", "microvm"):
        render = json.loads(pathlib.Path(renders[leg]).read_text())
        pod, ids, changes = derive(leg, render, a.image, a.container, a.namespace, class_map,
                                   not a.no_diagnostics, run_id)
        (out / f"pod-{leg}.json").write_text(json.dumps(pod, indent=2) + "\n")
        all_ids[leg] = ids
        derivation["changes"][leg] = changes
        print("wrote", out / f"pod-{leg}.json")
    (out / "ids.json").write_text(json.dumps(all_ids, indent=2) + "\n")
    (out / "derivation.json").write_text(json.dumps(derivation, indent=2) + "\n")
    print("wrote", out / "derivation.json", "run id", run_id)
    return 0


if __name__ == "__main__":
    sys.exit(main())
