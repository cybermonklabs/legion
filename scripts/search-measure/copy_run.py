#!/usr/bin/env python3
"""Estimate, start and follow a Dispatch search measurement Job."""

import argparse
import base64
import gzip
import json
import math
import os
import re
import signal
import subprocess
import sys
import tempfile
import uuid
from collections.abc import Mapping
from datetime import date
from pathlib import Path, PurePosixPath
from urllib.error import URLError
from urllib.parse import urlsplit

import copy_frames
import copy_rates
from copy_token import DEFAULT_PERIOD
from dispatch_read import DispatchRefused, ReadOnlyDispatch
from quality_dispatch import SetArtifacts
from quality_gate import start_check
from quality_score import ScoreRefused

HERE = Path(__file__).resolve().parent
TREE = HERE.parents[1]
NO_IDENTITY = "build-no-identity"
CONTAINER = "copy-run"
SET_PART_SIZE = 100_000
JOB_ROWS = frozenset("""
    DATABASE_URL DISPATCH_AGENT_TOKEN DISPATCH_PORT DISPATCH_LISTEN_HOST DISPATCH_LISTEN_FD
    DISPATCH_SERVER_URL HOME DISPATCH_NATS_DISABLED DISPATCH_IDENTITY
    DISPATCH_IDENTITY_HEADER_TRUSTED DISPATCH_SIGNING_KEY
""".split())
CREDENTIAL_ROWS = frozenset("""
    DISPATCH_SIGNIN_CLIENT_SECRET NATS_NKEY_SEED NATS_NKEY_SEED_FILE NATS_SERVICE_TOKEN_FILE
    ENVOY_TOKEN ENVOY_ACCOUNT_TOKEN_FILE DISPATCH_APP_PEM_B64
    DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE DISPATCH_AZURE_EMBED_KEY
    DISPATCH_AZURE_EMBED_KEY_FILE DISPATCH_DEV_SIGNIN_SHARED_KEY
""".split())
CREDENTIAL_SUFFIXES = ("_KEY", "_KEY_FILE", "_SECRET", "_PASSWORD", "_PEM_B64", "_TOKEN", "_TOKEN_FILE")
TOKEN_FILES = {
    "DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "{azure_token_file}",
    "DISPATCH_CHAT_TOKEN_FILE": "{gateway_token_file}",
    "DISPATCH_RERANK_CHAT_TOKEN_FILE": "{gateway_token_file}",
}
SUBSTITUTION = re.compile(r"\$\{(profile|env)\.([^{}]+)\}")
SHA = re.compile(r"[0-9a-fA-F]{40}")


class Refused(ValueError):
    """The command cannot start or accept this run."""


class Subprocesses:
    run = staticmethod(subprocess.run)
    popen = staticmethod(subprocess.Popen)


def _json(path):
    with Path(path).open(encoding="utf-8") as stream:
        return json.load(stream)


def _object(value, field, *, required=(), optional=()):
    if not isinstance(value, dict):
        raise Refused(f"{field}: expected an object")
    for key in required:
        if key not in value:
            raise Refused(f"{field}.{key}: required")
    unknown = value.keys() - set(required) - set(optional)
    if unknown:
        raise Refused(f"{field}.{min(unknown)}: unknown field")


def _string(value, field, *, empty=False):
    if not isinstance(value, str) or (not empty and not value.strip()) or "\0" in value:
        raise Refused(f"{field}: expected {'a' if empty else 'a nonempty'} string without NUL")


def _check_profile(value, rule, field):
    # Only the types and constraints used by the profile schema are needed here.
    if rule["type"] == "string":
        _string(value, field, empty="minLength" not in rule)
        if "pattern" in rule and not re.fullmatch(rule["pattern"], value):
            raise Refused(f"{field}: expected an image pinned by sha256 digest")
        return
    properties = rule.get("properties", {})
    if "patternProperties" in rule:
        if not isinstance(value, dict):
            raise Refused(f"{field}: expected an object")
        for key, item in value.items():
            _string(item, f"{field}.{key}", empty=True)
    else:
        _object(value, field, required=rule["required"])
        for key, check in properties.items():
            _check_profile(value[key], check, f"{field}.{key}")


def load_profile(path):
    profile = _json(path)
    _check_profile(profile, _json(HERE / "copy_run_profile.schema.json"), "profile")
    token_path = PurePosixPath(profile["azure"]["token_path"])
    if not token_path.name or ".." in token_path.parts or token_path.parent == PurePosixPath("/"):
        raise Refused("profile.azure.token_path: expected a file under a token directory")
    return profile


def expand(value, profile, env):
    """Expand only command placeholders in values, leaving Job placeholders alone."""
    if isinstance(value, dict):
        return {key: expand(item, profile, env) for key, item in value.items()}
    if isinstance(value, list):
        return [expand(item, profile, env) for item in value]
    if not isinstance(value, str):
        return value

    def replace(match):
        scope, key = match.groups()
        parts = key.split(".") if scope == "profile" else [key]
        resolved = profile if scope == "profile" else env
        for part in parts:
            if not isinstance(resolved, Mapping) or part not in resolved:
                raise Refused(f"{scope}.{key}: no value for substitution")
            resolved = resolved[part]
        _string(resolved, f"{scope}.{key}", empty=True)
        return resolved

    return SUBSTITUTION.sub(replace, value)


def _int(value, field, *, maximum=None):
    if type(value) is not int or value < 1 or (maximum is not None and value > maximum):
        limit = "a positive integer" if maximum is None else f"an integer from 1 to {maximum}"
        raise Refused(f"{field}: expected {limit}")


def _strings(values, field):
    if not isinstance(values, list):
        raise Refused(f"{field}: expected an array")
    for value in values:
        _string(value, field, empty=True)


def _validate_rows(rows, name, source):
    if not isinstance(rows, dict):
        raise Refused(f"{name}.rows: expected an object")
    for key, value in rows.items():
        _string(value, f"{name}.{key}", empty=True)
        if not key or "=" in key or "\0" in key:
            raise Refused(f"{name}: invalid environment row name")
        if key in JOB_ROWS:
            raise Refused(f"{name}: {key} is owned by the Job")
        if key in TOKEN_FILES:
            if value != TOKEN_FILES[key]:
                raise Refused(f"{name}: {key} must be {TOKEN_FILES[key]}")
        elif key in CREDENTIAL_ROWS or key.endswith(CREDENTIAL_SUFFIXES):
            raise Refused(f"{name}: {key} names a credential")
    kind = rows.get("DISPATCH_EMBEDDER", "").strip()
    dev = rows.get("DISPATCH_DEV_EMBEDDER", "").strip() == "1"
    if kind == "bedrock" or not (kind or dev):
        raise Refused(f"{name}: Bedrock is not supported (DISPATCH_EMBEDDER is unset or bedrock)")
    if dev and source == "export":
        raise Refused(f"{name}: DISPATCH_DEV_EMBEDDER is not allowed on a copy")


def _validate_build(build, source):
    _object(build, "build", required=("name", "commit"), optional=(
        "rows", "mark", "production_model", "scripts", "cache_upstream"))
    build = {"rows": {}, "mark": False, "production_model": False, "scripts": [], **build}
    name, commit = build["name"], build["commit"]
    _string(name, "build.name")
    if not isinstance(commit, str) or not (commit in ("main", "head") or SHA.fullmatch(commit)):
        raise Refused(f"{name}.commit: expected main, head or a 40-hex SHA")
    for field in ("mark", "production_model"):
        if type(build[field]) is not bool:
            raise Refused(f"{name}.{field}: expected a boolean")
    _validate_rows(build["rows"], name, source)
    if not isinstance(build["scripts"], list):
        raise Refused(f"{name}.scripts: expected an array")
    scripts = []
    for script in build["scripts"]:
        _object(script, f"{name}.script", required=("path",), optional=("args", "starts_server"))
        script = {"args": [], "starts_server": False, **script}
        path = script["path"]
        _string(path, f"{name}.script.path")
        if PurePosixPath(path).is_absolute() or any(part in ("", ".", "..") for part in path.split("/")):
            raise Refused(f"{name}.script.path: expected a repository-relative file path")
        _strings(script["args"], f"{name}.script.args")
        if type(script["starts_server"]) is not bool:
            raise Refused(f"{name}.script.starts_server: expected a boolean")
        if script["starts_server"] and build["rows"].get("DISPATCH_DEV_SIGNIN", "").strip() == "1":
            raise Refused(f"{name}: {path} starts a server beside a DISPATCH_DEV_SIGNIN=1 build")
        scripts.append(script)
    return build | {"scripts": scripts}


def _validate_round_trip(options):
    _object(options, "source.round_trip", optional=("omit_version", "delete_parents", "prepare_vectors"))
    if "omit_version" in options:
        _int(options["omit_version"], "source.round_trip.omit_version")
    if "prepare_vectors" in options and type(options["prepare_vectors"]) is not bool:
        raise Refused("source.round_trip.prepare_vectors: expected a boolean")
    parents = options.get("delete_parents", [])
    if not isinstance(parents, list):
        raise Refused("source.round_trip.delete_parents: expected an array")
    for row in parents:
        _object(row, "source.round_trip.delete_parents entry", required=("table", "id"))
        if row["table"] not in ("issues", "asks", "comments"):
            raise Refused("source.round_trip.delete_parents.table: expected issues, asks or comments")
        _string(row["id"], "source.round_trip.delete_parents.id")


def load_spec(path, profile, *, env=None):
    raw = expand(_json(path), profile, os.environ if env is None else env)
    _object(raw, "spec", required=("source", "record_issue"), optional=(
        "rates_issue", "set", "builds", "cache", "gateway_token", "test", "deadline_seconds", "probe", "gate"))
    spec = {"rates_issue": None, "set": None, "builds": [], "cache": None, "gateway_token": None,
            "test": {}, "probe": None, "gate": None, **raw}
    source = spec["source"]
    _object(source, "source", required=("kind",),
            optional=("night", "list_only", "scale", "seed_commit", "round_trip", "plan_check"))
    kind = source["kind"]
    if kind == "export":
        _object(source, "source", required=("kind",), optional=("night", "list_only"))
        if "list_only" in source and type(source["list_only"]) is not bool:
            raise Refused("source.list_only: expected a boolean")
        if source.get("list_only") and (spec["builds"] or spec["set"] is not None or spec["gate"] is not None):
            raise Refused("a bucket listing cannot name builds, a set or a gate")
        night = source.get("night")
        if night is not None:
            try:
                if not re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}", night):
                    raise ValueError
                date.fromisoformat(night)
            except (TypeError, ValueError):
                raise Refused("source.night: expected null or a YYYY-MM-DD date") from None
        spec["source"] = source | {"night": night}
        if not source.get("list_only"):
            _string(spec["rates_issue"], "rates_issue")
    elif kind == "seeded":
        _object(source, "source", required=("kind", "scale"), optional=("seed_commit", "round_trip", "plan_check"))
        if "plan_check" in source and type(source["plan_check"]) is not bool:
            raise Refused("source.plan_check: expected a boolean")
        scale = source["scale"]
        if type(scale) not in (float, int) or not math.isfinite(scale) or scale <= 0:
            raise Refused("source.scale: expected a positive finite number")
        if "seed_commit" in source:
            commit = source["seed_commit"]
            if not isinstance(commit, str) or not (commit in ("main", "head") or SHA.fullmatch(commit)):
                raise Refused("source.seed_commit: expected main, head or a 40-hex SHA")
        if "round_trip" in source:
            _validate_round_trip(source["round_trip"])
            if source["round_trip"].get("prepare_vectors") and not spec["builds"]:
                raise Refused("source.round_trip.prepare_vectors needs a build")
    elif kind == "probe":
        _object(source, "source", required=("kind",))
        if spec["builds"] or spec["set"] is not None:
            raise Refused("a probe cannot name builds or a set")
    else:
        raise Refused("source.kind: expected export, seeded or probe")
    if "deadline_seconds" in raw:
        if kind != "probe":
            raise Refused("deadline_seconds is allowed only on a probe run")
        _int(raw["deadline_seconds"], "deadline_seconds", maximum=copy_rates.DEADLINE_SECONDS)
    if spec["probe"] is not None and (kind != "probe" or not isinstance(spec["probe"], dict)):
        raise Refused("probe: expected an object on a probe run only")
    if spec["probe"] and "memory_limit" in spec["probe"]:
        value = spec["probe"]["memory_limit"]
        if not isinstance(value, str) or not re.fullmatch(r"[1-9][0-9]*[MG]i", value):
            raise Refused("probe.memory_limit: expected a positive Mi or Gi quantity")
    _string(spec["record_issue"], "record_issue")
    if spec["rates_issue"] is not None:
        _string(spec["rates_issue"], "rates_issue")
    if not isinstance(spec["test"], dict):
        raise Refused("test: expected an object")
    if kind == "export" and spec["test"]:
        raise Refused(f"test.{min(spec['test'])}: test settings are not allowed on a copy")
    if not isinstance(spec["builds"], list):
        raise Refused("builds: expected an array")
    spec["builds"] = [_validate_build(build, kind) for build in spec["builds"]]
    names = [build["name"] for build in spec["builds"]]
    if len(set(names)) != len(names):
        raise Refused("builds: build names must be unique")
    if spec["set"] is not None:
        _object(spec["set"], "set", required=("issue",), optional=("version",))
        _string(spec["set"]["issue"], "set.issue")
        if spec["set"].get("version") is not None:
            _int(spec["set"]["version"], "set.version")
    if spec["gate"] is not None:
        _object(spec["gate"], "gate", required=("issue", "aim"))
        _string(spec["gate"]["issue"], "gate.issue")
        _strings(spec["gate"]["aim"], "gate.aim")
    if spec["gateway_token"] is not None:
        _object(spec["gateway_token"], "gateway_token", optional=("period_seconds",))
    if _uses_gateway(spec):
        token = {"period_seconds": DEFAULT_PERIOD, **(spec["gateway_token"] or {})}
        _int(token["period_seconds"], "gateway_token.period_seconds")
        spec["gateway_token"] = token
    if spec["cache"] is not None:
        cache = spec["cache"]
        _object(cache, "cache", required=("mode", "upstreams"))
        _strings(cache["upstreams"], "cache.upstreams")
        if cache["mode"] not in ("cache", "passthrough") or not cache["upstreams"]:
            raise Refused("cache: expected mode cache or passthrough and at least one upstream")
        for url in cache["upstreams"]:
            parsed = urlsplit(url)
            if parsed.scheme not in ("http", "https") or not parsed.hostname or "@" in parsed.netloc or "?" in url or "#" in url:
                raise Refused("cache.upstreams: expected an HTTP(S) URL without user info, query or fragment")
    for build in spec["builds"]:
        if "{cache_endpoint}" not in build["rows"].values() and "cache_upstream" not in build:
            continue
        index = build.get("cache_upstream", 0)
        if spec["cache"] is None or type(index) is not int or not 0 <= index < len(spec["cache"]["upstreams"]):
            raise Refused(f"{build['name']}.cache_upstream: expected an index into cache.upstreams")
    return spec


def _uses_gateway(spec):
    return spec["gateway_token"] is not None or any(
        "{gateway_token_file}" in build["rows"].values() for build in spec["builds"])


def _uses_azure(spec):
    return any(rows.get("DISPATCH_EMBEDDER", "").strip() == "azure"
               or rows.get("DISPATCH_ANSWERER", "").strip() == "azure"
               or rows.get("DISPATCH_AZURE_FEDERATED_TOKEN_FILE") == "{azure_token_file}"
               for rows in (build["rows"] for build in spec["builds"]))


def _uses_metadata_token(spec):
    # The test setting token_source swaps the metadata server for a fake source, so such a run
    # asks the evaluation account for no token and reaches no gateway.
    return _uses_gateway(spec) and not spec["test"].get("token_source")


def service_account(profile, spec):
    models = _uses_azure(spec) or _uses_metadata_token(spec) or spec["cache"] is not None or any(
        build["rows"].get("DISPATCH_EMBEDDER", "").strip() in ("vertex", "vertex-endpoint")
        for build in spec["builds"])
    if spec["source"]["kind"] == "export" or models:
        name = profile["service_account"]
        if name in (NO_IDENTITY, "default"):
            raise Refused(f"profile.service_account: {name} cannot serve an export or model-service run")
        return name
    return NO_IDENTITY


def _git(runner, tree, *args, check=True):
    return runner.run(["git", *args], cwd=tree, capture_output=True, text=True, check=check)


def resolve_commits(spec, tree, runner):
    if _git(runner, tree, "status", "--porcelain", "--untracked-files=all").stdout:
        raise Refused("working copy is dirty; run from a clean, pushed tool commit")
    tool_commit = _git(runner, tree, "rev-parse", "HEAD").stdout.strip()
    remote = _git(runner, tree, "ls-remote", "--heads", "origin").stdout
    heads = {ref: sha for sha, ref in (line.split() for line in remote.splitlines())
             if ref.startswith("refs/heads/")}
    if tool_commit not in heads.values():
        raise Refused(f"tool commit {tool_commit} is not the head of a branch on origin")
    if "refs/heads/main" not in heads:
        raise Refused("origin does not advertise refs/heads/main")
    main_commit = heads["refs/heads/main"]
    builds = []
    for build in spec["builds"]:
        commit = {"main": main_commit, "head": tool_commit}.get(build["commit"], build["commit"].lower())
        for script in build["scripts"]:
            path = script["path"]
            if _git(runner, tree, "cat-file", "-e", f"{commit}:{path}", check=False).returncode:
                raise Refused(f"{build['name']}: {path} is absent from build commit {commit}")
        builds.append(build | {"commit": commit})
    return tool_commit, main_commit, builds


def order_builds(builds, main_commit):
    """Put production's builds first and keep every other vector set consecutive."""
    production, other = [], {}
    invalid = []
    for build in builds:
        try:
            key = copy_rates.vector_set(build["rows"])
        except ValueError:
            # The estimator prints the identity refusal with the rest of the estimate.
            invalid.append(build)
            continue
        if build["production_model"]:
            production.append(build)
        else:
            other.setdefault(key, []).append(build)
    production.sort(key=lambda build: build["commit"] != main_commit)
    return production + [build for group in other.values() for build in group] + invalid


def _azure_path(profile):
    return PurePosixPath("/var/run/secrets/azure/tokens") / profile["azure"]["token_path"]


def build_run_plan(profile, spec, builds, estimate, *, tool_commit, main_commit, session_id, run_id):
    plan_builds = []
    for index, (build, charge) in enumerate(zip(builds, estimate.builds, strict=True), 1):
        plan_builds.append(build | {"identity": charge.identity, "vector_set": list(charge.vector_set),
                                   "sentinel_identity": f"copy-run:forced:{index}" if build["mark"] else None})
    job_profile = {key: profile[key] for key in ("bucket", "export_prefix", "google_account", "gateway", "azure")}
    job_profile["azure"] = profile["azure"] | {"token_path": str(_azure_path(profile))}
    source = spec["source"].copy()
    if "seed_commit" in source:
        commit = source["seed_commit"]
        source["seed_commit"] = {"main": main_commit, "head": tool_commit}.get(commit, commit.lower())
    return {key: spec[key] for key in ("set", "record_issue", "cache", "gateway_token", "test", "probe")} | {
        "builds": plan_builds, "profile": job_profile, "tool_commit": tool_commit, "main_commit": main_commit,
        "session_id": session_id, "run_id": run_id, "source": source,
    }


def encode_run_plan(plan):
    return base64.b64encode(gzip.compress(json.dumps(plan, separators=(",", ":")).encode(), mtime=0)).decode("ascii")


def decode_run_plan(argument):
    plan = json.loads(gzip.decompress(base64.b64decode(argument, validate=True)))
    if not isinstance(plan, dict):
        raise Refused("run plan must be an object")
    return plan


def strip_set(artifacts, version, *, seeded):
    """Keep only the runner's inputs and, on seeded runs, the pooled item keys."""
    query_set = artifacts.read(version)
    lines = [json.dumps({"meta": {"version": query_set.version}})]
    for query in query_set.queries:
        if query.filters.keys() - {"project"}:
            raise Refused(f"query {query.id}: the runner only accepts a project filter")
        row = {"id": query.id, "text": query.text, "filters": query.filters}
        if seeded:
            row["pool"] = list(query.pool)
        lines.append(json.dumps(row))
    return gzip.compress(("\n".join(lines) + "\n").encode(), mtime=0)


def set_environment(data):
    if data is None:
        return []
    packed = base64.b64encode(data).decode("ascii")
    return [{"name": f"DISPATCH_EVAL_SET_PART_{index}", "value": packed[start:start + SET_PART_SIZE]}
            for index, start in enumerate(range(0, len(packed), SET_PART_SIZE))]


def build_manifest(profile, spec, plan, estimate, *, set_data=None, entry_script, title):
    export = spec["source"]["kind"] == "export"
    account = service_account(profile, spec)
    gateway = _uses_gateway(spec)
    class_name = profile["classes"]["long_ondemand" if estimate.whole_embedding_seconds_above_zero else "long"]
    deadline = spec.get("deadline_seconds", copy_rates.DEADLINE_SECONDS)
    annotations = {profile["session_title_annotation"]: title}

    def labels(values):
        return {name: plan["session_id"] if value == "{session}" else value for name, value in values.items()}

    volumes = [{"name": "scratch", "ephemeral": {"volumeClaimTemplate": {"spec": {
        "accessModes": ["ReadWriteOnce"], "storageClassName": profile["storage_class"],
        "resources": {"requests": {"storage": "500Gi" if export else "50Gi"}},
    }}}}]
    mounts = [{"name": "scratch", "mountPath": "/scratch"}]
    pod_labels = labels(profile["pod_labels"])
    if gateway:
        if _uses_metadata_token(spec):
            pod_labels.update(labels(profile["gateway"]["pod_labels"]))
        volumes.append({"name": "gateway-token", "emptyDir": {"medium": "Memory", "sizeLimit": "1Mi"}})
        mounts.append({"name": "gateway-token", "mountPath": "/run/copy-run-gateway"})
    if _uses_azure(spec):
        path = _azure_path(profile)
        volumes.append({"name": "azure-token", "projected": {"sources": [{"serviceAccountToken": {
            "audience": profile["azure"]["token_audience"], "expirationSeconds": 3600, "path": path.name,
        }}]}})
        mounts.append({"name": "azure-token", "mountPath": str(path.parent), "readOnly": True})
    request_mem, limit_mem = ("64Gi", "128Gi") if export else ("16Gi", "32Gi")
    probe_memory = (spec["probe"] or {}).get("memory_limit")
    if probe_memory:
        request_mem = limit_mem = probe_memory
    argument = encode_run_plan(plan)
    if len(argument) >= 131_072:
        raise Refused("encoded run plan is too large for one container argument")
    container = {
        "name": CONTAINER, "image": profile["image"],
        # Kubernetes consumes the first dollar of each pair, leaving shell expansion to bash.
        "command": ["/bin/bash", "-c", entry_script.replace("$", "$$"), CONTAINER],
        "args": [argument], "env": set_environment(set_data), "volumeMounts": mounts,
        "resources": {"requests": {"cpu": "8" if export else "4", "memory": request_mem},
                      "limits": {"cpu": "16" if export else "8", "memory": limit_mem}},
    }
    return {"apiVersion": "batch/v1", "kind": "Job", "metadata": {
        "namespace": profile["namespace"], "generateName": profile["job_name_prefix"],
        "labels": labels(profile["labels"]), "annotations": annotations,
    }, "spec": {
        "activeDeadlineSeconds": deadline, "backoffLimit": 0, "podReplacementPolicy": "Failed",
        "ttlSecondsAfterFinished": 3600,
        "template": {"metadata": {"labels": pod_labels, "annotations": annotations}, "spec": {
            "restartPolicy": "Never", "serviceAccountName": account, "automountServiceAccountToken": False,
            "enableServiceLinks": False, "securityContext": {"fsGroup": 1000},
            "activeDeadlineSeconds": deadline, "runtimeClassName": profile["runtime_class"],
            "nodeSelector": {profile["class_selector_key"]: class_name}, "volumes": volumes,
            "containers": [container],
        }},
    }}


def estimate_run(spec, builds, tree, runner, client):
    source = spec["source"]
    kind = source["kind"]
    if source.get("list_only"):
        return copy_rates.estimate([], "copy", items=0, restore_seconds=0, rates=None, test=spec["test"])
    if kind == "export":
        items = copy_rates.copy_items(client().get("/api/v1/search/coverage"))
    elif kind == "seeded":
        items = copy_rates.seeded_items(copy_rates.run_seed_plan(tree, source["scale"], run=runner.run))
    else:
        items = 0
    issue = spec["rates_issue"]
    restore = (copy_rates.restore_seconds(issue, client()) if issue else copy_rates.DEFAULT_RESTORE_SECONDS)
    return copy_rates.estimate(builds, "copy" if kind == "export" else "seeded", items=items,
                               restore_seconds=restore if kind != "probe" else 0, test=spec["test"],
                               rates=lambda: copy_rates.read_rate_record(issue, client()) if issue else None)


def run_job(profile, manifest, runner, *, out=print):
    namespace = profile["namespace"]
    cmd = ["kubectl", "-n", namespace]
    payload = json.dumps(manifest)
    tmpdir = os.environ.get("TMPDIR")
    if not tmpdir:
        raise Refused("set TMPDIR before starting a Job")
    with tempfile.NamedTemporaryFile(prefix="copy-run-", suffix=".log", dir=tmpdir, delete=False) as log:
        raw_log = Path(log.name)
    out(f"Raw log: {raw_log}")
    runner.run(cmd + ["create", "--dry-run=server", "-f", "-"], input=payload, text=True,
               stdout=subprocess.DEVNULL, check=True)
    job = runner.run(cmd + ["create", "-f", "-", "-o", "jsonpath={.metadata.name}"],
                     input=payload, text=True, stdout=subprocess.PIPE, check=True).stdout.strip()
    if not job:
        raise Refused("kubectl create did not return a Job name")

    def job_conditions():
        result = runner.run(cmd + ["get", "job", job, "--ignore-not-found", "-o", "json"],
                            capture_output=True, text=True, check=True, timeout=65)
        if not result.stdout.strip():
            return None
        return [condition for condition in json.loads(result.stdout).get("status", {}).get("conditions", [])
                if condition.get("status") == "True"]

    def job_finished():
        conditions = job_conditions()
        return conditions is None or any(condition.get("type") in (
            "Failed", "FailureTarget", "Complete", "SuccessCriteriaMet") for condition in conditions)

    def job_failure():
        failed = [condition.get("reason") for condition in job_conditions() or ()
                  if condition.get("type") in ("Failed", "FailureTarget") and condition.get("reason")]
        return failed[0] if failed else None

    try:
        out(f"Job: {job}")
        records = copy_frames.follow(namespace, f"batch.kubernetes.io/job-name={job}", CONTAINER,
                                     raw_log, profile["cloud_logging_project"], run=runner.run,
                                     popen=runner.popen, job_finished=job_finished, job_failure=job_failure)
        if any(record.get("kind") == "error" for record in records):
            raise Refused(f"Job {job} reported an error; see {raw_log}")
        return records
    finally:
        failed = sys.exc_info()[0] is not None
        try:
            runner.run(cmd + ["delete", "job", job, "--ignore-not-found"], check=True, timeout=65)
        except (OSError, subprocess.SubprocessError):
            message = f"could not delete Job {job} in namespace {namespace}"
            if not failed:
                raise Refused(message) from None
            print(message, file=sys.stderr)


def run_command(args, *, tree=TREE, runner=None, client=None, env=None, out=print, entry_path=None):
    runner = Subprocesses() if runner is None else runner
    env = os.environ if env is None else env
    profile = load_profile(args.profile)
    spec = load_spec(args.spec, profile, env=env)
    service_account(profile, spec)
    tool, main, builds = resolve_commits(spec, tree, runner)
    builds = order_builds(builds, main)

    def read_dispatch():
        nonlocal client
        if client is None:
            client = ReadOnlyDispatch()
        return client

    estimate = estimate_run(spec, builds, tree, runner, read_dispatch)
    out(copy_rates.format_estimate(estimate))
    if estimate.answer == "refused":
        return 1
    if args.estimate:
        return 0
    if spec["gate"] is not None:
        start_check(spec["gate"]["issue"], spec["gate"]["aim"])
    session = args.session or env.get("PI_SESSION_ID") or env.get("DISPATCH_SESSION_ID")
    if not session:
        raise Refused("set --session, PI_SESSION_ID or DISPATCH_SESSION_ID before starting a Job")
    set_data = None
    if spec["set"] is not None:
        selection = spec["set"]
        set_data = strip_set(SetArtifacts(selection["issue"], client=read_dispatch()), selection.get("version"),
                             seeded=spec["source"]["kind"] == "seeded")
    plan = build_run_plan(profile, spec, builds, estimate, tool_commit=tool, main_commit=main,
                          session_id=session, run_id=uuid.uuid4().hex)
    entry = Path(entry_path or HERE / "copy_run_entry.sh").read_text(encoding="utf-8")
    manifest = build_manifest(profile, spec, plan, estimate, set_data=set_data, entry_script=entry,
                              title=args.title or "Dispatch search copy run")
    run_job(profile, manifest, runner, out=out)
    return 0


def main(argv=None, **options):
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    run = commands.add_parser("run", help="estimate or start a copy run")
    run.add_argument("--profile", required=True)
    run.add_argument("--spec", required=True)
    run.add_argument("--estimate", action="store_true")
    run.add_argument("--session")
    run.add_argument("--title")
    check = commands.add_parser("check-log", help="verify a raw log's frames")
    check.add_argument("--log", required=True)
    args = parser.parse_args(argv)
    try:
        if args.command == "check-log":
            records = copy_frames.check_log(args.log)
            options.get("out", print)(f"Verified {len(records)} records")
            return 0
        return run_command(args, **options)
    except KeyboardInterrupt:
        print("copy_run: interrupted", file=sys.stderr)
        return 130
    except subprocess.CalledProcessError as exc:
        # Never print the command's input or environment, which can contain run data.
        tool = " ".join(exc.cmd[:2]) if exc.cmd[0] != "kubectl" else "kubectl"
        print(f"copy_run: {tool} failed (exit {exc.returncode})", file=sys.stderr)
        return 1
    except (ValueError, OSError, KeyError, URLError, DispatchRefused, ScoreRefused, copy_frames.FollowError,
            subprocess.TimeoutExpired) as exc:
        print(f"copy_run: {exc}", file=sys.stderr)
        return 1


def _interrupt(_signal, _frame):
    raise KeyboardInterrupt


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, _interrupt)
    raise SystemExit(main())
