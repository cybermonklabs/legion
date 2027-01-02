#!/usr/bin/env python3
"""Write the two Job manifests for the one authorized protected-cluster run.

One Job per runtime, one pod per Job, no replacement pod. Each pod has one
container per termination-file shape (SHAPES below). Each container runs the
shipped writer (`legion-harness executor write-termination-evidence`, owned by
RoleHarness.ExecutorPodLead) twice in one container start, so the deleted Pod's
final object has to carry two incarnation lines for every container.

The shapes differ only in where the termination file sits. The kubelet's
default path is the baseline. The others put the file under the executor-only
directory that the issue pod's `roles` container uses, once on the container's
own filesystem and once inside each kind of emptyDir, because a runtime mounts a
file inside another mount differently from a file in /dev. One pod per runtime
measures every shape, so the run answers for whichever shape the pod ships.

Usage:
  pod-evidence-jobs.py --image <repo@sha256:...> --out <dir> [--writer <argv>]
                       [--run-id <id>] [--ids <ids.json>]

The image must hold that binary and a POSIX shell. Nothing here invents a
stand-in writer: without --image the script refuses.
"""
import argparse
import json
import os
import pathlib
import uuid

# The probe's container script. It runs the real writer twice, prints what the
# file holds afterwards, and then waits so the pod is deleted while it runs,
# which is the case a stop has to answer. A failed write is reported and the
# container stays up, so one run tells us both whether the write worked and what
# the deletion records.
SCRIPT = r"""set -u
echo "probe: start $(date -u +%Y-%m-%dT%H:%M:%SZ) shape=$SHAPE"
id || true
ls -ld "$(dirname "$EVIDENCE_PATH")" 2>&1 || true
ls -l "$EVIDENCE_PATH" || echo "probe: $EVIDENCE_PATH is absent"
stat -c 'probe: before mode=%a owner=%U:%G size=%s' "$EVIDENCE_PATH" 2>&1 || true
grep -F " $(dirname "$EVIDENCE_PATH")" /proc/self/mounts 2>&1 || true
rc_a=0; rc_b=0
$WRITER --incarnation "$INCARNATION_A" --path "$EVIDENCE_PATH" || rc_a=$?
echo "probe: writer exit for incarnation A: $rc_a"
$WRITER --incarnation "$INCARNATION_B" --path "$EVIDENCE_PATH" || rc_b=$?
echo "probe: writer exit for incarnation B: $rc_b"
echo "probe: the file now reads back as:"
sed -n l "$EVIDENCE_PATH" 2>&1 || true
stat -c 'probe: after mode=%a owner=%U:%G size=%s' "$EVIDENCE_PATH" 2>&1 || true
sync 2>/dev/null || true
trap 'echo "probe: SIGTERM at $(date -u +%Y-%m-%dT%H:%M:%SZ)"; exit 0' TERM
echo "probe: ready $(date -u +%Y-%m-%dT%H:%M:%SZ)"
while true; do sleep 1; done
"""

LEGS = {
    # leg: (runtimeClassName, compute class, sandbox label, cpu and memory per container)
    "gvisor": ("gvisor", "legion", "gvisor", ("125m", "128Mi")),
    "microvm": ("legion-microvm-roomy", "legion-microvm", "microvm", ("250m", "256Mi")),
}

EXECUTOR_DIR = "/run/legion-executor"
NESTED_PATH = EXECUTOR_DIR + "/termination-log"

# shape: (container name, terminationMessagePath, emptyDir of EXECUTOR_DIR or None)
SHAPES = {
    "default": ("executor", "/dev/termination-log", None),
    "run-dir": ("executor-run-dir", NESTED_PATH, None),
    "memory-dir": ("executor-memory-dir", NESTED_PATH, {"medium": "Memory", "sizeLimit": "1Mi"}),
    "disk-dir": ("executor-disk-dir", NESTED_PATH, {"sizeLimit": "16Mi"}),
}


def container(shape, image, writer, incarnations, cpu, memory):
    name, path, empty_dir = SHAPES[shape]
    spec = {
        "name": name,
        "image": image,
        "command": ["/bin/sh", "-c", SCRIPT],
        "env": [
            {"name": "SHAPE", "value": shape},
            {"name": "WRITER", "value": writer},
            {"name": "EVIDENCE_PATH", "value": path},
            {"name": "INCARNATION_A", "value": incarnations[0]},
            {"name": "INCARNATION_B", "value": incarnations[1]},
        ],
        "terminationMessagePath": path,
        "terminationMessagePolicy": "File",
        "securityContext": {
            "allowPrivilegeEscalation": False,
            "capabilities": {"drop": ["ALL"]},
            "seccompProfile": {"type": "RuntimeDefault"},
        },
        "resources": {
            "requests": {"cpu": cpu, "memory": memory, "ephemeral-storage": "256Mi"},
            "limits": {"cpu": cpu, "memory": memory, "ephemeral-storage": "256Mi"},
        },
    }
    if empty_dir is not None:
        spec["volumeMounts"] = [{"name": shape, "mountPath": EXECUTOR_DIR}]
    return spec


def job(leg, run_id, image, writer, ids):
    runtime_class, compute_class, sandbox, (cpu, memory) = LEGS[leg]
    labels = {
        "app.kubernetes.io/name": "stop-evidence-probe",
        "legion.dev/probe": "stop-evidence",
        "legion.dev/sandbox": sandbox,
        "legion.dev/run": run_id,
        # Required by agent-sessions-pod-security for the microVM runtime
        # classes, and harmless under gVisor: the namespace's NetworkPolicy
        # refuses the pod the node's metadata server.
        "theorem.dev/metadata": "denied",
    }
    volumes = [{"name": shape, "emptyDir": empty_dir}
               for shape, (_, _, empty_dir) in SHAPES.items() if empty_dir is not None]
    return {
        "apiVersion": "batch/v1",
        "kind": "Job",
        "metadata": {
            "name": f"stop-evidence-{leg}-{run_id}",
            "namespace": "agent-sessions",
            "labels": labels,
        },
        "spec": {
            "completions": 1,
            "parallelism": 1,
            # One pod, ever. backoffLimit 0 fails the Job on the first pod
            # failure instead of making another, and podReplacementPolicy
            # Failed keeps the controller from making one while the first pod
            # is still terminating.
            "backoffLimit": 0,
            "podReplacementPolicy": "Failed",
            "activeDeadlineSeconds": 1800,
            "ttlSecondsAfterFinished": 900,
            "template": {
                "metadata": {
                    "labels": labels,
                    "annotations": {
                        "cluster-autoscaler.kubernetes.io/safe-to-evict": "false",
                    },
                },
                "spec": {
                    "serviceAccountName": "agent-session",
                    "automountServiceAccountToken": False,
                    "restartPolicy": "Never",
                    "runtimeClassName": runtime_class,
                    "terminationGracePeriodSeconds": 30,
                    "nodeSelector": {
                        "cloud.google.com/compute-class": compute_class,
                        "sandbox.gke.io/runtime": sandbox,
                    },
                    "tolerations": [
                        {"key": "sandbox.gke.io/runtime", "operator": "Equal",
                         "value": sandbox, "effect": "NoSchedule"},
                        {"key": "cloud.google.com/compute-class", "operator": "Equal",
                         "value": compute_class, "effect": "NoSchedule"},
                    ],
                    "securityContext": {
                        "runAsNonRoot": True, "runAsUser": 1000, "runAsGroup": 1000,
                        "seccompProfile": {"type": "RuntimeDefault"},
                    },
                    "volumes": volumes,
                    "containers": [container(shape, image, writer, ids[leg][shape], cpu, memory)
                                   for shape in SHAPES],
                },
            },
        },
    }


def fresh_ids():
    return {leg: {shape: [str(uuid.uuid4()), str(uuid.uuid4())] for shape in SHAPES}
            for leg in LEGS}


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--image", required=True,
                    help="image holding legion-harness and a POSIX shell")
    # The worker image installs the harness here (packages/daemon/docker/worker.Dockerfile,
    # stage runtime), and the issue pod's roles container runs it from the same path.
    ap.add_argument("--writer",
                    default="/opt/legion/bin/legion-harness executor write-termination-evidence")
    ap.add_argument("--out", required=True)
    ap.add_argument("--run-id", default=None)
    ap.add_argument("--ids", default=None)
    a = ap.parse_args()

    run_id = a.run_id or os.urandom(3).hex()
    out = pathlib.Path(a.out)
    out.mkdir(parents=True, exist_ok=True)

    ids = json.loads(pathlib.Path(a.ids).read_text()) if a.ids else fresh_ids()
    for leg in LEGS:
        for shape in SHAPES:
            if len(ids.get(leg, {}).get(shape, [])) != 2:
                raise SystemExit(f"ids: {leg}/{shape} needs two incarnations")
    (out / "ids.json").write_text(json.dumps(ids, indent=2) + "\n")
    (out / "shapes.json").write_text(json.dumps(
        {shape: {"container": name, "path": path, "emptyDir": empty_dir}
         for shape, (name, path, empty_dir) in SHAPES.items()}, indent=2) + "\n")
    (out / "run-id.txt").write_text(run_id + "\n")

    for leg in LEGS:
        manifest = job(leg, run_id, a.image, a.writer, ids)
        (out / f"job-{leg}.json").write_text(json.dumps(manifest, indent=2) + "\n")
        print("wrote", out / f"job-{leg}.json")
    print("run id", run_id)


if __name__ == "__main__":
    main()
