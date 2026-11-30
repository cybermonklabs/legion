#!/usr/bin/env python3
"""Run inside the copy Job and write only CRF1 frames to the container log."""

import base64
import json
import os
import platform
import re
import subprocess
import sys
import time
import traceback
from contextlib import closing
from http.client import HTTPConnection
from pathlib import Path

from copy_frames import FrameWriter, start_heartbeat

SCRATCH = Path("/scratch")
PG_BIN = Path("/usr/lib/postgresql/18/bin")
CGROUP = Path("/sys/fs/cgroup")
PACKAGES = ("postgresql-18", "postgresql-18-pgvector", "postgresql-server-dev-18",
            "python3", "openssl", "jq", "curl", "git", "util-linux", "build-essential", "ca-certificates")


class JobError(RuntimeError):
    """A failure whose message can go in the container log."""


def installed_versions(plan):
    versions = subprocess.check_output(
        ["dpkg-query", "-W", "-f=${Package}\t${Version}\n", *PACKAGES], text=True)
    textsearch = "skipped"
    if plan["test"].get("no_textsearch") is not True:
        sharedir = subprocess.check_output([PG_BIN / "pg_config", "--sharedir"], text=True).strip()
        control = Path(sharedir, "extension/pg_textsearch.control").read_text(encoding="utf-8")
        match = re.search(r"^default_version\s*=\s*'([^']+)'", control, re.MULTILINE)
        if not match:
            raise JobError("Cannot read the installed pg_textsearch version")
        textsearch = match[1]
    return {"kind": "versions", "packages": dict(line.split("\t", 1) for line in versions.splitlines()),
            "pg_textsearch": textsearch, "python": platform.python_version(),
            "go": subprocess.check_output(["go", "version"], text=True).strip()}


def memory_peak(cgroup=CGROUP):
    for name in ("memory.peak", "memory/memory.max_usage_in_bytes", "memory.max_usage_in_bytes"):
        try:
            return int((cgroup / name).read_text(encoding="ascii"))
        except FileNotFoundError:
            pass
    return None


def resources(step, scratch):
    disk = subprocess.check_output(["df", "-Pk", scratch], text=True).strip()
    return {"kind": "resources", "step": step, "df": disk, "memory_peak_bytes": memory_peak()}


def probe_chunk():
    return {"kind": "probe_chunk", "data": base64.b64encode(os.urandom(50_000)).decode("ascii")}


def probe_env():
    name = "COPY_RUN_PROBE_VALUE"
    length = 100_000
    try:
        read = int(subprocess.check_output(
            [sys.executable, "-c", "import os, sys; print(len(os.environ[sys.argv[1]]))", name],
            env={**os.environ, name: "x" * length}, text=True))
    except OSError as error:
        return {"kind": "probe_env", "sent_length": length, "read_length": None, "whole": False,
                "errno": error.errno}
    return {"kind": "probe_env", "sent_length": length, "read_length": read, "whole": read == length}


def jwt_shape(body):
    # Report member names and types. Never frame a value, the signature, or a parse error.
    try:
        parts = re.fullmatch(rb"([A-Za-z0-9_-]+)\.([A-Za-z0-9_-]+)\.[A-Za-z0-9_-]+", body.strip())
        if parts and len(body) <= 16_384:
            header, claims = (json.loads(base64.urlsafe_b64decode(part + b"=" * (-len(part) % 4)))
                              for part in parts.groups())
            if isinstance(header, dict) and isinstance(claims, dict):
                return {"header": {key: type(value).__name__ for key, value in header.items()},
                        "claims": {key: type(value).__name__ for key, value in claims.items()}}
    except (ValueError, RecursionError):
        pass
    raise JobError("Metadata returned an invalid identity token")


def probe_metadata():
    # Connect directly. Do not send this request through a proxy or follow redirects.
    path = "/computeMetadata/v1/instance/service-accounts/default/identity?audience=example.invalid&format=full"
    with closing(HTTPConnection("metadata.google.internal", timeout=5)) as connection:
        connection.request("GET", path, headers={"Metadata-Flavor": "Google"})
        with connection.getresponse() as answer:
            record = {"kind": "probe_metadata", "status": answer.status,
                      "expected_denial": answer.status in (403, 404)}
            if answer.status == 200:
                record.update(jwt_shape(answer.read(16_385)))
            return record


def allocate_past_limit(limit):
    match = re.fullmatch(r"([1-9][0-9]*)([MG])i", limit or "")
    if not match:
        raise JobError("The OOM probe needs probe.memory_limit in Mi or Gi")
    limit_bytes = int(match[1]) << (20 if match[2] == "M" else 30)
    chunk = 8 << 20
    # Writing nonzero bytes commits memory. Keep each allocation until the cgroup kills the process.
    blocks = []
    for _ in range(limit_bytes // chunk + 1):
        blocks.append(b"x" * chunk)
    raise JobError("The OOM probe exceeded its requested limit without being killed")


def run_probe(plan, writer, scratch):
    probe = plan["probe"] or {}
    action = probe.get("action", "check")
    if action == "check":
        for read in (probe_chunk, probe_env, probe_metadata):
            record = read()
            writer.write(record)
            writer.write(resources(record["kind"], scratch))
    elif action == "oom":
        limit = probe.get("memory_limit")
        writer.write({"kind": "probe_oom", "memory_limit": limit})
        writer.write(resources("probe_oom", scratch))
        allocate_past_limit(limit)
    elif action == "deadline":
        seconds = 180
        writer.write({"kind": "probe_deadline", "sleep_seconds": seconds})
        writer.write(resources("probe_deadline", scratch))
        time.sleep(seconds)
        raise JobError("The deadline probe finished sleeping without being stopped")
    else:
        raise JobError("Unknown probe action")


def main(argv=None, *, out=None, scratch=SCRATCH):
    argv = sys.argv[1:] if argv is None else argv
    writer = FrameWriter(sys.stdout if out is None else out)
    stop_heartbeat = None
    step = "run-plan"
    try:
        from copy_run import decode_run_plan

        if len(argv) != 1:
            raise JobError("The copy Job needs one encoded run plan argument")
        plan = decode_run_plan(argv[0])
        stop_heartbeat = start_heartbeat(writer)
        kind = plan["source"]["kind"]
        writer.write({"kind": "start", "tool_commit": plan["tool_commit"],
                      "run_id": plan["run_id"], "source": kind})
        step = "bootstrap"
        writer.write(installed_versions(plan))
        writer.write(resources(step, scratch))
        step = "source"
        if kind != "probe":
            raise JobError("Only a probe source can run in this harness")
        step = "probe"
        run_probe(plan, writer, scratch)
    except JobError as error:
        writer.error(str(error), step=step)
        return 1
    except (Exception, KeyboardInterrupt) as error:
        traceback.print_exc(file=sys.stderr)
        writer.error(type(error).__name__, step=step)
        return 1
    finally:
        if stop_heartbeat is not None:
            stop_heartbeat()
        writer.end()
    return 0


if __name__ == "__main__":
    # Save stdout for FrameWriter. Send other Python and child output to the bootstrap log.
    with os.fdopen(os.dup(1), "w", encoding="utf-8") as frames:
        os.dup2(2, 1)
        sys.exit(main(out=frames))
