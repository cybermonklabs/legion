#!/usr/bin/env python3
"""Write the two Job manifests for the one authorized protected-cluster run.

One Job per runtime, one pod per Job, no replacement pod. The pod runs the
shipped writer (`legion-harness executor write-termination-evidence`, owned by
RoleHarness.ExecutorPodLead) twice in one container start, so the deleted Pod's
final object has to carry two incarnation lines.

Usage:
  make-jobs.py --image <repo@sha256:...> --out <dir> [--writer <argv0 ...>]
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
echo "probe: start $(date -u +%Y-%m-%dT%H:%M:%SZ)"
id || true
ls -l "$EVIDENCE_PATH" || echo "probe: $EVIDENCE_PATH is absent"
stat -c 'probe: before mode=%a owner=%U:%G size=%s' "$EVIDENCE_PATH" 2>&1 || true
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
    # leg: (runtimeClassName, compute class, sandbox label, memory)
    "gvisor": ("gvisor", "legion", "gvisor", "512Mi"),
    "microvm": ("legion-microvm-roomy", "legion-microvm", "microvm", "1Gi"),
}


def job(leg, run_id, image, writer, inc_a, inc_b):
    runtime_class, compute_class, sandbox, memory = LEGS[leg]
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
                    "containers": [{
                        "name": "probe",
                        "image": image,
                        "command": ["/bin/sh", "-c", SCRIPT],
                        "env": [
                            {"name": "WRITER", "value": writer},
                            {"name": "EVIDENCE_PATH", "value": "/dev/termination-log"},
                            {"name": "INCARNATION_A", "value": inc_a},
                            {"name": "INCARNATION_B", "value": inc_b},
                        ],
                        "terminationMessagePath": "/dev/termination-log",
                        "terminationMessagePolicy": "File",
                        "securityContext": {
                            "allowPrivilegeEscalation": False,
                            "capabilities": {"drop": ["ALL"]},
                            "seccompProfile": {"type": "RuntimeDefault"},
                        },
                        "resources": {
                            "requests": {"cpu": "500m", "memory": memory,
                                         "ephemeral-storage": "1Gi"},
                            "limits": {"cpu": "500m", "memory": memory,
                                       "ephemeral-storage": "1Gi"},
                        },
                    }],
                },
            },
        },
    }


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--image", required=True,
                    help="image holding legion-harness and a POSIX shell")
    ap.add_argument("--writer",
                    default="legion-harness executor write-termination-evidence")
    ap.add_argument("--out", required=True)
    ap.add_argument("--run-id", default=None)
    ap.add_argument("--ids", default=None)
    a = ap.parse_args()

    run_id = a.run_id or os.urandom(3).hex()
    out = pathlib.Path(a.out)
    out.mkdir(parents=True, exist_ok=True)

    if a.ids:
        ids = json.loads(pathlib.Path(a.ids).read_text())
    else:
        ids = {k: str(uuid.uuid4()) for k in ("ga", "gb", "va", "vb")}
    (out / "ids.json").write_text(json.dumps(ids, indent=2) + "\n")
    (out / "run-id.txt").write_text(run_id + "\n")

    for leg, (a_key, b_key) in (("gvisor", ("ga", "gb")), ("microvm", ("va", "vb"))):
        manifest = job(leg, run_id, a.image, a.writer, ids[a_key], ids[b_key])
        (out / f"job-{leg}.json").write_text(json.dumps(manifest, indent=2) + "\n")
        print("wrote", out / f"job-{leg}.json")
    print("run id", run_id)


if __name__ == "__main__":
    main()
