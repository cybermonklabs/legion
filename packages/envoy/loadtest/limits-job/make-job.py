#!/usr/bin/env python3
"""INFRA-7290: write a Job of the builds namespace, for the MultiKueue manager, that runs one of
this directory's scripts as uid 1000 on the golang image (Go 1.27.3, the go.mod of every commit
the run builds), with the PostgreSQL 18 the load-test stack selects (pgdg's postgresql-18 with its
contrib modules, pgvector, and pg_textsearch 1.5.1 built as CI's image builds it) and uv pinned
for the file store.

  make-job.py <name> <script> [script args...] [--env K=V ...] [--deadline s] [--cpu n]
              [--memory Gi] [--storage Gi] [--ephemeral Gi] [--session id] [--timed-label K=V]
              [--label K=V ...] > job.json

The script and the files it reads (JOB_FILES) travel in the Job as one base64 tar.xz (JOB_FILES_BUNDLE),
unpacked into /work/job; the script runs from there with its arguments. Nothing secret goes in: every
submitter of builds reads every Job, pod and log there (theorem-labs/agent-infra
legion/references/heavy-work.md). The output is JSON, which kubectl reads as YAML.
"""
import argparse
import base64
import io
import json
import lzma
import os
import sys
import tarfile

HERE = os.path.dirname(os.path.abspath(__file__))
# The files the Job's script sources or runs, beside it. The issue pod's own helpers (make-job.py,
# stage.sh, cloudlog.sh, await-job.sh) stay out.
JOB_FILES = ["lib.sh", "run.sh", "copy.sh", "capture.sh", "parts.sh", "unmeasured.sh", "kept-settle.sh", "kept-stats.sh",
             "stub-envoy.py", "control-delay.patch", "scope-sources.sql", "compare_carry.py", "compare_physical.py",
             "plan_statements.py", "v1same_pair.py", "relay_follow.py"]

# The compute class, by the skill's rules (running-heavy-jobs, SKILL.md §2 and §3, read with its
# catalog function on 2026-12-03):
#   default: gvisor true, spot false, pool true, at most 43200 s. ... Use this class for a single pod
#   that cannot resume and runs 4 hours or more ...
#   default with no runtimeClassName: at most 86400 s
# The run cannot resume (the template, the two servers' state and the windows are in the pod), and
# builds, seeds, the dry pass, two c-v1-same halves and two 30-minute windows take several hours, so
# the pool's on-demand class; no runtimeClassName (no gVisor), so the timed servers run on the node's
# own kernel, and the deadline may reach the class's no-sandbox ceiling.
CLASS = "default"
CLASS_MAX_SECONDS = 86400

# golang:1.27.3-trixie, the index digest (resolves per node; its linux/amd64 manifest is
# sha256:a5406f41680f17b4aa0b49de641e00f116215f5c8829d548d29cb44c4f85aa4f), through Google's
# mirror of Docker Hub, which answered 200 for it on 2026-12-03 (running-heavy-jobs references/images.md).
IMAGE = "mirror.gcr.io/library/golang@sha256:af1bfc2614ebb1dbd31af514b78740fd678850e76498762b425ecee4c5c6ea80"

# The pod's own setup as root, then the script as uid 1000 (Postgres refuses to run as root).
# PostgreSQL 18 comes from apt.postgresql.org, its signing key checked by sha256 (INFRA-6776's
# make-job.py), with no cluster made or started; pg_textsearch is built at v1.5.1's commit as
# .github/pgvector-textsearch/pgvector-textsearch.Dockerfile builds it, since stack.sh refuses a
# Postgres without it. uv 0.13.5 (the release asset's sha256, checked) runs the pinned file store (uvx).
# zstd compresses and unpacks the copy of the settled template (copy.sh).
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
# The image holds Debian's libpq-dev, older than postgresql-server-dev-18 asks for, so pgdg's takes
# its place as libpq5 does.
printf '%s\n' 'Package: *' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 100' '' \
  'Package: postgresql* libpq5 libpq-dev' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 600' > /etc/apt/preferences.d/pgdg
apt-get update -q > /dev/null
apt-get install -y -q --no-install-recommends postgresql-18 postgresql-18-pgvector postgresql-client-18 \
  postgresql-server-dev-18 libpq-dev build-essential git jq python3 python3-yaml procps util-linux xz-utils zstd > /dev/null
git init -q /tmp/pg_textsearch
git -C /tmp/pg_textsearch fetch -q --depth 1 https://github.com/timescale/pg_textsearch.git fa142d049d08eac45a263f5abc250c8877ae076e
git -C /tmp/pg_textsearch checkout -q --detach FETCH_HEAD
make -s -C /tmp/pg_textsearch PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no > /dev/null
make -s -C /tmp/pg_textsearch PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no install > /dev/null
grep -Eq "^default_version[[:space:]]*=[[:space:]]*'1[.]5[.]1'[[:space:]]*$" /usr/share/postgresql/18/extension/pg_textsearch.control
curl -fsSL --retry 5 --retry-all-errors -o /tmp/uv.tar.gz https://github.com/astral-sh/uv/releases/download/0.13.5/uv-x86_64-unknown-linux-gnu.tar.gz
echo "f68d291c75783122dad58ab77def0e13f3233f358731db5d6d7e8715603b928f  /tmp/uv.tar.gz" | sha256sum --check --strict
tar -xzf /tmp/uv.tar.gz -C /usr/local/bin --strip-components=1 uv-x86_64-unknown-linux-gnu/uv uv-x86_64-unknown-linux-gnu/uvx
groupadd --gid 1000 runner && useradd --uid 1000 --gid 1000 --home-dir /work/home --no-create-home --shell /bin/bash runner
install -d -o runner -g runner /work/home /work/tmp /work/job
chown runner:runner /work
base64 -d <<< "$JOB_FILES_BUNDLE" | tar -xJf - -C /work/job
chown -R runner:runner /work/job
mapfile -t args <<< "$RUN_ARGS"
[ -n "${args[0]:-}" ] || args=()
exec setpriv --reuid=1000 --regid=1000 --init-groups env HOME=/work/home USER=runner PATH="$PATH" bash "/work/job/$RUN_SCRIPT" "${args[@]}"
"""

# The session the Job's failures report to (running-heavy-jobs SKILL.md, "Name your session"). In a
# Legion pod PI_SESSION_ID names the subagent that runs this, which ends before the Job does, so the
# default is the session that asked for the run.
PARENT_SESSION = "01a23a5b-1079-749e-84dd-507769c2eaed"

parser = argparse.ArgumentParser()
parser.add_argument("name")
parser.add_argument("script")
parser.add_argument("args", nargs="*")
parser.add_argument("--env", action="append", default=[])
# The longest run fits the class's ceiling. Measured: pod setup 157 s, builds 215 s, template
# 6,795 s and writes up to the drain 5,754 s (the freeze Jobs of 2026-12-19); the template's drain
# bound, 46,000 s (run.sh, TEMPLATE_READINESS_SECONDS); run 44's phases after the drain, 9,546 s.
# That is 68,467 s. At a head with the backlink count, the fill window and the control's fill wait
# add at most 7,200 s each, 82,867 s in all, 3,533 s under 86,400 s. A failed Job does not retry;
# another attempt requires an explicit new run.
parser.add_argument("--deadline", type=int, default=CLASS_MAX_SECONDS)
# [placeholder] sizes: no run of this kind is measured (build-kind-sizes holds no row for it). The
# CPU is held as request = limit (a timed run); Dispatch's GOMAXPROCS follows it (lib.sh).
parser.add_argument("--cpu", type=int, default=16)
parser.add_argument("--memory", type=int, default=64, help="GiB")
# The claim holds the template database and its clone (stack.sh reset copies it), the Go caches
# and the stack. The census's bytes_total (610,853 versions; Markdown 69.7 GB, every other byte
# in the file store, where only the served versions get bytes) puts even uncompressed filler
# under 2 x 70 GB + 30 GiB of caches; README.txt says how to size it from the seed's measurement.
parser.add_argument("--storage", type=int, default=200, help="GiB of build-scratch claim at /work")
parser.add_argument("--ephemeral", type=int, default=10, help="GiB of the container's own disk")
parser.add_argument("--session", default=os.environ.get("OMP_SESSION_ID") or PARENT_SESSION)
parser.add_argument("--kind", default="dispatch-issue-reads-load")
# A label of timed Jobs that keep off each other's nodes (a freeze's rule): each pod template takes
# KEY=VALUE as a label and a required pod anti-affinity on it, by kubernetes.io/hostname.
parser.add_argument("--timed-label", default="")
# Labels of the Job and its pod, KEY=VALUE each (a copy-building run's not-a-reading, say).
parser.add_argument("--label", action="append", default=[])
options = parser.parse_args()

if not 0 < options.deadline <= CLASS_MAX_SECONDS:
    sys.exit(f"--deadline {options.deadline}: class {CLASS} with no runtimeClassName admits 1 to {CLASS_MAX_SECONDS} s")
timed_labels = {}
if options.timed_label:
    key, sep, value = options.timed_label.partition("=")
    if not sep or not key or not value:
        sys.exit(f"--timed-label {options.timed_label!r}: want KEY=VALUE")
    timed_labels = {key: value}
extra_labels = {}
for pair in options.label:
    key, sep, value = pair.partition("=")
    if not sep or not key or not value:
        sys.exit(f"--label {pair!r}: want KEY=VALUE")
    extra_labels[key] = value
script = os.path.basename(options.script)
if os.path.abspath(options.script) != os.path.join(HERE, script):
    sys.exit(f"{options.script}: the script must be one of this directory's files ({HERE})")
files = sorted(set(JOB_FILES + [script]))

# xz, whose format carries no time, and a tar of mtime 0: the bundle's bytes, whose sha256 a copy's
# meta.json records, follow from the files alone, so the same commit makes the same bundle; xz keeps
# the bundle under one variable's limit where gzip did not.
bundle = io.BytesIO()
with lzma.open(bundle, "wb", preset=9 | lzma.PRESET_EXTREME) as xz, tarfile.open(fileobj=xz, mode="w") as tar:
    for name in files:
        info = tar.gettarinfo(os.path.join(HERE, name), arcname=name)
        info.uid = info.gid = 0
        info.uname = info.gname = ""
        info.mtime = 0
        with open(os.path.join(HERE, name), "rb") as f:
            tar.addfile(info, f)
payload = base64.b64encode(bundle.getvalue()).decode()
# The kernel holds one environment string, its NAME=value and NUL, to 128 KiB (MAX_ARG_STRLEN, 131,072
# bytes): JOB_FILES_BUNDLE= and 127 KiB of base64 leave it 1,006 bytes.
if len(payload) > 127 * 1024:
    sys.exit(f"the job files make {len(payload)} bytes of base64, over the 127 KiB one variable takes")

env = [
    {"name": "RUN_SCRIPT", "value": script},
    {"name": "RUN_ARGS", "value": "\n".join(options.args)},
    {"name": "JOB_FILES_BUNDLE", "value": payload},
    {"name": "POD_NAME", "valueFrom": {"fieldRef": {"fieldPath": "metadata.name"}}},
    {"name": "LANG", "value": "C.UTF-8"},
    # The image the pod runs, which a copy's meta.json records (copy.sh).
    {"name": "JOB_IMAGE", "value": IMAGE},
]
for pair in options.env:
    key, sep, value = pair.partition("=")
    if not sep or not key:
        sys.exit(f"--env {pair!r}: want K=V")
    env.append({"name": key, "value": value})

title = "INFRA-7290 issue reads load run: " + options.name
labels = {"owner": "sjawhar", "project": "infra", "theorem.dev/omp-session": options.session, **extra_labels}
cpu = str(options.cpu)
memory = f"{options.memory}Gi"
ephemeral = f"{options.ephemeral}Gi"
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
        # A failed run must not start itself again; another attempt is an explicit new run.
        "backoffLimit": 0,
        "podReplacementPolicy": "Failed",
        "ttlSecondsAfterFinished": 86400,
        "activeDeadlineSeconds": options.deadline,
        "template": {
            "metadata": {
                "labels": dict(labels, **{
                    "theorem.dev/kind": options.kind,
                    # A timed run: request = limit, which build-cpu-burst would otherwise lower
                    # (references/timing.md).
                    "theorem.dev/cpu-qos": "guaranteed",
                }, **timed_labels),
                "annotations": {
                    "theorem.dev/omp-session-title": title,
                    # No run of this kind has been measured yet (build-kind-sizes holds no row).
                    "size.theorem.dev/source": "placeholder",
                },
            },
            "spec": {
                "restartPolicy": "Never",
                "automountServiceAccountToken": False,
                "securityContext": {"fsGroup": 1000},
                "activeDeadlineSeconds": options.deadline,
                "terminationGracePeriodSeconds": 60,
                "nodeSelector": {"cloud.google.com/compute-class": CLASS},
                **({"affinity": {"podAntiAffinity": {"requiredDuringSchedulingIgnoredDuringExecution": [{
                    "labelSelector": {"matchLabels": timed_labels},
                    "topologyKey": "kubernetes.io/hostname",
                }]}}} if timed_labels else {}),
                "volumes": [{
                    "name": "work",
                    "ephemeral": {"volumeClaimTemplate": {"spec": {
                        "accessModes": ["ReadWriteOnce"],
                        "storageClassName": "build-scratch",
                        "resources": {"requests": {"storage": f"{options.storage}Gi"}},
                    }}},
                }, {
                    # Postgres's dynamic shared memory (a parallel vacuum's or query's segments)
                    # lives in /dev/shm, which a container gets at 64 MiB: run 12's seed-finish
                    # vacuum analyze failed there ("could not resize shared memory segment").
                    # A memory-backed emptyDir counts toward the container's memory limit.
                    "name": "shm",
                    "emptyDir": {"medium": "Memory", "sizeLimit": "8Gi"},
                }],
                "containers": [{
                    "name": "run",
                    "image": IMAGE,
                    "env": env,
                    "command": ["/bin/bash", "-c", ROOT],
                    "volumeMounts": [{"name": "work", "mountPath": "/work"}, {"name": "shm", "mountPath": "/dev/shm"}],
                    "resources": {
                        "requests": {"cpu": cpu, "memory": memory, "ephemeral-storage": ephemeral},
                        "limits": {"cpu": cpu, "memory": memory, "ephemeral-storage": ephemeral},
                    },
                }],
            },
        },
    },
}
print(json.dumps(job, indent=1))
