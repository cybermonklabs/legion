#!/usr/bin/env python3
"""INFRA-7290's count Jobs (INFRA-6776's make-job.py, carried): write a Job of the builds namespace,
for the MultiKueue manager, that runs one run script (make-run.sh) as uid 1000 on the golang image,
beside the PostgreSQL 18 that CI's image holds (pgdg's postgresql-18 with pgvector, and
pg_textsearch 1.5.1 built as .github/pgvector-textsearch/pgvector-textsearch.Dockerfile builds it:
main's migration 20261208053027 creates the extension), as a timed run (CPU request = limit with
the cpu-qos label; running-heavy-jobs timing.md), on the pool's class with no runtimeClassName, so
the timed servers run on the node's own kernel.

  make-job.py <name> <run script> <source commit> [--overlay <tar.gz>] [--env K=V ...]
              [--deadline s] [--cpu n] [--memory Gi] [--storage Gi] [--session id] > job.json

Nothing secret goes in: every submitter of builds reads every Job, pod and log there
(theorem-labs/agent-infra legion/references/heavy-work.md). The output is JSON, which kubectl reads.
"""
import argparse
import base64
import gzip
import json
import os
import sys

CLASS = "default"
CLASS_MAX_SECONDS = 86400
# golang:1.27.3-trixie, the index digest INFRA-6776's Jobs ran, through Google's mirror of Docker Hub.
IMAGE = "mirror.gcr.io/library/golang@sha256:af1bfc2614ebb1dbd31af514b78740fd678850e76498762b425ecee4c5c6ea80"
# The session the Job's failures report to (running-heavy-jobs SKILL.md, "Name your session"): the
# issue's session, since a subagent that submits ends before its Job does.
PARENT_SESSION = "01a23a5b-1079-749e-84dd-507769c2eaed"

ROOT = r"""set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
printf '#!/bin/sh\nexit 101\n' > /usr/sbin/policy-rc.d && chmod 0755 /usr/sbin/policy-rc.d
mkdir -p /etc/postgresql-common/createcluster.d
echo 'create_main_cluster = false' > /etc/postgresql-common/createcluster.d/no-main-cluster.conf
apt-get update -q > /dev/null
apt-get install -y -q --no-install-recommends ca-certificates curl > /dev/null
install -d -m 0755 /etc/apt/keyrings
curl -fsSL --retry 5 --retry-all-errors -o /etc/apt/keyrings/pgdg.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc
echo "0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76  /etc/apt/keyrings/pgdg.asc" | sha256sum --check --strict
codename=$(. /etc/os-release && echo "$VERSION_CODENAME")
echo "deb [signed-by=/etc/apt/keyrings/pgdg.asc] https://apt.postgresql.org/pub/repos/apt $codename-pgdg main" > /etc/apt/sources.list.d/pgdg.list
printf '%s\n' 'Package: *' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 100' '' \
  'Package: postgresql* libpq5 libpq-dev' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 600' > /etc/apt/preferences.d/pgdg
apt-get update -q > /dev/null
apt-get install -y -q --no-install-recommends postgresql-18 postgresql-18-pgvector postgresql-client-18 postgresql-server-dev-18 \
  libpq-dev build-essential git python3 python3-yaml jq procps util-linux > /dev/null
git init -q /tmp/pg_textsearch
git -C /tmp/pg_textsearch fetch -q --depth 1 https://github.com/timescale/pg_textsearch.git fa142d049d08eac45a263f5abc250c8877ae076e
git -C /tmp/pg_textsearch checkout -q --detach FETCH_HEAD
make -s -C /tmp/pg_textsearch PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no > /tmp/pg_textsearch.log 2>&1 &&
  make -s -C /tmp/pg_textsearch PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no install >> /tmp/pg_textsearch.log 2>&1 ||
  { tail -n 60 /tmp/pg_textsearch.log; exit 1; }
grep -Eq "^default_version[[:space:]]*=[[:space:]]*'1[.]5[.]1'" /usr/share/postgresql/18/extension/pg_textsearch.control
groupadd --gid 1000 runner && useradd --uid 1000 --gid 1000 --home-dir /work/home --no-create-home --shell /bin/bash runner
install -d -o runner -g runner /work/home /work/tmp
chown runner:runner /work
printf '%s' "$RUN_SCRIPT_GZ" | base64 -d | gunzip > /work/run.sh && chmod 0755 /work/run.sh
exec setpriv --reuid=1000 --regid=1000 --init-groups env HOME=/work/home USER=runner PATH="$PATH" bash /work/run.sh
"""

parser = argparse.ArgumentParser()
parser.add_argument("name")
parser.add_argument("script")
parser.add_argument("source")
parser.add_argument("--overlay")
parser.add_argument("--env", action="append", default=[])
parser.add_argument("--kind", default="dispatch-backlink-count-check")
parser.add_argument("--deadline", type=int, default=14400)
parser.add_argument("--cpu", type=int, default=8)
parser.add_argument("--memory", type=int, default=32, help="GiB")
parser.add_argument("--storage", type=int, default=100, help="GiB of build-scratch claim at /work")
parser.add_argument("--session", default=os.environ.get("OMP_SESSION_ID") or PARENT_SESSION)
# KEY=VALUE: a pod label every timed Job of one set carries, with a required pod anti-affinity on it
# by node, so no two of the set share a node (the freeze's infra-7290-freeze=timed).
parser.add_argument("--exclusive-label")
options = parser.parse_args()
exclusive = {}
if options.exclusive_label:
    key, sep, value = options.exclusive_label.partition("=")
    if not sep or not key or not value:
        sys.exit(f"--exclusive-label {options.exclusive_label!r}: want KEY=VALUE")
    exclusive = {key: value}
if not 0 < options.deadline <= CLASS_MAX_SECONDS:
    sys.exit(f"--deadline {options.deadline}: class {CLASS} with no runtimeClassName admits 1 to {CLASS_MAX_SECONDS} s")
if len(options.source) != 40:
    sys.exit(f"{options.source}: the source commit must be a full 40-hex id")

env = [
    {"name": "SOURCE", "value": options.source},
    # Gzipped and base64-encoded: one environment string is held to 128 KiB (MAX_ARG_STRLEN).
    {"name": "RUN_SCRIPT_GZ", "value": base64.b64encode(gzip.compress(open(options.script, "rb").read())).decode()},
    {"name": "POD_NAME", "valueFrom": {"fieldRef": {"fieldPath": "metadata.name"}}},
    {"name": "NODE_NAME", "valueFrom": {"fieldRef": {"fieldPath": "spec.nodeName"}}},
    {"name": "LANG", "value": "C.UTF-8"},
]
if options.overlay:
    env.append({"name": "OVERLAY", "value": base64.b64encode(open(options.overlay, "rb").read()).decode()})
for pair in options.env:
    key, sep, value = pair.partition("=")
    if not sep or not key:
        sys.exit(f"--env {pair!r}: want K=V")
    env.append({"name": key, "value": value})
for item in env:
    if len(item.get("value", "")) > 120 * 1024:
        sys.exit(f"{item['name']}: {len(item['value'])} bytes, over one variable's 128 KiB")

title = "INFRA-7290 backlink count: " + options.name
labels = {"owner": "sjawhar", "project": "infra", "theorem.dev/omp-session": options.session}
cpu = str(options.cpu)
memory = f"{options.memory}Gi"
job = {
    "apiVersion": "batch/v1",
    "kind": "Job",
    "metadata": {
        "generateName": "infra-7290-" + options.name + "-",
        "namespace": "builds",
        "labels": labels,
        "annotations": {"theorem.dev/omp-session-title": title},
    },
    "spec": {
        # A disruption may start the run once more; the run's own failure ends the Job.
        "backoffLimit": 1,
        "podFailurePolicy": {"rules": [
            {"action": "Count", "onPodConditions": [{"type": "DisruptionTarget", "status": "True"}]},
            {"action": "FailJob", "onExitCodes": {"containerName": "run", "operator": "NotIn", "values": [0]}},
        ]},
        "ttlSecondsAfterFinished": 86400,
        "activeDeadlineSeconds": options.deadline,
        "template": {
            "metadata": {
                # A timed run: request = limit, which the CPU-burst policy would otherwise lower.
                "labels": dict(labels, **{"theorem.dev/kind": options.kind, "theorem.dev/cpu-qos": "guaranteed"}, **exclusive),
                "annotations": {"theorem.dev/omp-session-title": title, "size.theorem.dev/source": "placeholder"},
            },
            "spec": {
                "restartPolicy": "Never",
                "automountServiceAccountToken": False,
                "securityContext": {"fsGroup": 1000},
                "activeDeadlineSeconds": options.deadline,
                "terminationGracePeriodSeconds": 60,
                "nodeSelector": {"cloud.google.com/compute-class": CLASS},
                **({"affinity": {"podAntiAffinity": {"requiredDuringSchedulingIgnoredDuringExecution": [{
                    "labelSelector": {"matchLabels": exclusive},
                    "topologyKey": "kubernetes.io/hostname",
                }]}}} if exclusive else {}),
                "volumes": [{
                    "name": "work",
                    "ephemeral": {"volumeClaimTemplate": {"spec": {
                        "accessModes": ["ReadWriteOnce"],
                        "storageClassName": "build-scratch",
                        "resources": {"requests": {"storage": f"{options.storage}Gi"}},
                    }}},
                }],
                "containers": [{
                    "name": "run",
                    "image": IMAGE,
                    "env": env,
                    "command": ["/bin/bash", "-c", ROOT],
                    "volumeMounts": [{"name": "work", "mountPath": "/work"}],
                    "resources": {
                        "requests": {"cpu": cpu, "memory": memory, "ephemeral-storage": "10Gi"},
                        "limits": {"cpu": cpu, "memory": memory, "ephemeral-storage": "10Gi"},
                    },
                }],
            },
        },
    },
}
print(json.dumps(job, indent=1))
