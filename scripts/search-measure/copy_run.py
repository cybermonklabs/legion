#!/usr/bin/env python3
"""Estimate, start and follow a Dispatch search measurement Job."""

import argparse
import base64
import gzip
import hashlib
import json
import math
import os
import re
import signal
import stat
import subprocess
import sys
import tempfile
import uuid
from collections import Counter
from collections.abc import Mapping
from copy import deepcopy
from dataclasses import asdict
from datetime import date, datetime, time, timezone
from pathlib import Path, PurePosixPath
from time import monotonic, sleep as _sleep
from urllib.error import URLError
from urllib.parse import quote

import copy_cache
import copy_frames
import copy_rates
import copy_snapshot
import quality_judge
import quality_run
from copy_run_job import (FILE_PART, SCRIPT_ENV_ROWS, SCRIPT_FILE_LIMIT, SCRIPT_FILE_NAME, SEARCH_ITEMS_REFRESH_ERRORS,
                          SET_PART, TABLES, file_part_prefix)
from copy_token import DEFAULT_PERIOD
from dispatch_read import DispatchRefused, ReadOnlyDispatch
from quality_dispatch import ItemReads, SetArtifacts, read_seeded_items, require_issue, write_artifact
from quality_gate import aimed_classes, check_step_name, start_check
from quality_score import TOP, ScoreRefused
from quality_set import REFERENCE_SET_ISSUE, SetRefused, item_key

HERE = Path(__file__).resolve().parent
TREE = HERE.parents[1]
NO_IDENTITY = "build-no-identity"
CONTAINER = "copy-run"
SET_PART_SIZE = 100_000
ENVIRONMENT_LIMIT = 1_000_000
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
_CLUSTER_NAME_URL = "http://metadata.google.internal/computeMetadata/v1/instance/attributes/cluster-name"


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
        if "maxLength" in rule and len(value) > rule["maxLength"]:
            raise Refused(f"{field}: expected at most {rule['maxLength']} characters")
        if "pattern" in rule and not re.fullmatch(rule["pattern"], value):
            raise Refused(f"{field}: expected {rule['description']}")
        return
    properties = rule.get("properties", {})
    if "patternProperties" in rule:
        if not isinstance(value, dict):
            raise Refused(f"{field}: expected an object")
        for key, item in value.items():
            _string(item, f"{field}.{key}", empty=True)
    else:
        required = rule["required"]
        _object(value, field, required=required, optional=properties.keys() - set(required))
        for key, check in properties.items():
            if key in value:
                _check_profile(value[key], check, f"{field}.{key}")


def load_profile(path):
    return _validate_profile(_json(path))


def _validate_profile(profile):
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


def _check_commit(value, field):
    if not isinstance(value, str) or not (value in ("main", "head") or SHA.fullmatch(value)):
        raise Refused(f"{field}: expected main, head or a 40-hex SHA")


def _validate_row_name(key, field, *, allow_token_files=False):
    if key in JOB_ROWS:
        raise Refused(f"{field}: {key} is owned by the Job")
    if allow_token_files and key in TOKEN_FILES:
        return
    if key in CREDENTIAL_ROWS or key.endswith(CREDENTIAL_SUFFIXES):
        raise Refused(f"{field}: {key} names a credential")


def _validate_rows(rows, name, source):
    if not isinstance(rows, dict):
        raise Refused(f"{name}.rows: expected an object")
    for key, value in rows.items():
        _string(value, f"{name}.{key}", empty=True)
        if not key or "=" in key or "\0" in key:
            raise Refused(f"{name}: invalid environment row name")
        _validate_row_name(key, name, allow_token_files=True)
        if key in TOKEN_FILES and value != TOKEN_FILES[key]:
            raise Refused(f"{name}: {key} must be {TOKEN_FILES[key]}")
    kind = copy_rates.embedder_kind(rows)
    dev = rows.get("DISPATCH_DEV_EMBEDDER", "").strip() == "1"
    if kind == "bedrock":
        raise Refused(f"{name}: Bedrock is not supported (DISPATCH_EMBEDDER is unset or bedrock)")
    if dev and source == "export":
        raise Refused(f"{name}: DISPATCH_DEV_EMBEDDER is not allowed on a copy")


def _read_script_file(path, field):
    _string(path, field)
    not_regular = f"{field}: expected a readable regular file"
    too_large = f"{field}: file exceeds {SCRIPT_FILE_LIMIT:,} bytes"
    try:
        # Opening nonblocking lets us check the opened file type without waiting on a FIFO.
        fd = os.open(path, os.O_RDONLY | os.O_NONBLOCK)
        try:
            info = os.fstat(fd)
            if not stat.S_ISREG(info.st_mode):
                raise Refused(not_regular)
            if info.st_size > SCRIPT_FILE_LIMIT:
                raise Refused(too_large)
            with os.fdopen(fd, "rb", closefd=False) as stream:
                data = stream.read(SCRIPT_FILE_LIMIT + 1)
        finally:
            os.close(fd)
    except (OSError, UnicodeError):
        raise Refused(not_regular) from None
    if len(data) > SCRIPT_FILE_LIMIT:
        raise Refused(too_large)
    return gzip.compress(data, mtime=0), len(data), hashlib.sha256(data).hexdigest()


def _validate_script_files(files, field):
    if not isinstance(files, dict):
        raise Refused(f"{field}: expected an object")
    result = {}
    for key, path in files.items():
        if not SCRIPT_FILE_NAME.fullmatch(key):
            raise Refused(f"{field}: {key!r} is not a valid environment variable name")
        _validate_row_name(key, field)
        if key in SCRIPT_ENV_ROWS:
            raise Refused(f"{field}: {key} is set by the Job for scripts")
        result[key] = _read_script_file(path, f"{field}.{key}")
    return result


def _validate_build(build, source):
    _object(build, "build", required=("name", "commit"), optional=(
        "rows", "mark", "production_model", "scripts", "cache_upstream", "rewrites_search_items"))
    build = {"rows": {}, "mark": False, "production_model": False, "scripts": [], "rewrites_search_items": False, **build}
    name, commit = build["name"], build["commit"]
    _string(name, "build.name")
    _check_commit(commit, f"{name}.commit")
    for field in ("mark", "production_model", "rewrites_search_items"):
        if type(build[field]) is not bool:
            raise Refused(f"{name}.{field}: expected a boolean")
    _validate_rows(build["rows"], name, source)
    if not isinstance(build["scripts"], list):
        raise Refused(f"{name}.scripts: expected an array")
    scripts = []
    for script in build["scripts"]:
        _object(script, f"{name}.script", required=("path",), optional=("args", "starts_server", "files", "snippet_safe"))
        script = {"args": [], "starts_server": False, "snippet_safe": False, **script}
        path = script["path"]
        _string(path, f"{name}.script.path")
        if PurePosixPath(path).is_absolute() or any(part in ("", ".", "..") for part in path.split("/")):
            raise Refused(f"{name}.script.path: expected a repository-relative file path")
        _strings(script["args"], f"{name}.script.args")
        if type(script["starts_server"]) is not bool:
            raise Refused(f"{name}.script.starts_server: expected a boolean")
        if type(script["snippet_safe"]) is not bool:
            raise Refused(f"{name}.script.snippet_safe: expected a boolean")
        if script["starts_server"] and build["rows"].get("DISPATCH_DEV_SIGNIN", "").strip() == "1":
            raise Refused(f"{name}: {path} starts a server beside a DISPATCH_DEV_SIGNIN=1 build")
        if "files" in script:
            script["files"] = _validate_script_files(script["files"], f"{name}: {path}.files")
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


def _comparison(options, field, record_issue):
    required = ("issue", "aim") if field == "gate" else ("aim",)
    _object(options, field, required=required, optional=("issue", "main", "change", "steps"))
    options = {"issue": record_issue, "main": "main", "change": "change", "steps": {}, **options}
    for key in ("issue", "main", "change"):
        _string(options[key], f"{field}.{key}")
    _strings(options["aim"], f"{field}.aim")
    if field == "dry_run":
        aimed_classes(options["aim"])
    if not isinstance(options["steps"], dict):
        raise Refused(f"{field}.steps: expected a map of step names to build names")
    for step, build in options["steps"].items():
        try:
            check_step_name(step)
        except quality_run.RunRefused as exc:
            raise Refused(str(exc)) from None
        _string(build, f"{field}.steps.{step}")
    return options


def load_spec(path, profile, *, env=None):
    raw = expand(_json(path), profile, os.environ if env is None else env)
    _object(raw, "spec", required=("source", "record_issue"), optional=(
        "rates_issue", "set", "builds", "cache", "gateway_token", "test", "deadline_seconds", "probe",
        "gate", "dry_run", "models_under_test", "search_items_refresh_timeout_seconds",
        "search_items_vacuum_timeout_seconds"))
    spec = {"rates_issue": None, "set": None, "builds": [], "cache": None, "gateway_token": None,
            "test": {}, "probe": None, "gate": None, "dry_run": None,
            "search_items_refresh_timeout_seconds": copy_rates.DEFAULT_SEARCH_ITEMS_REFRESH_TIMEOUT_SECONDS,
            "search_items_vacuum_timeout_seconds": copy_rates.DEFAULT_SEARCH_ITEMS_VACUUM_TIMEOUT_SECONDS, **raw}
    source = spec["source"]
    _object(source, "source", required=("kind",),
            optional=("night", "list_only", "scale", "seed_commit", "round_trip", "plan_check"))
    kind = source["kind"]
    if kind == "export":
        _object(source, "source", required=("kind",), optional=("night", "list_only"))
        if "list_only" in source and type(source["list_only"]) is not bool:
            raise Refused("source.list_only: expected a boolean")
        if source.get("list_only") and (spec["builds"] or spec["set"] is not None
                                       or spec["gate"] is not None or spec["dry_run"] is not None):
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
            _check_commit(source["seed_commit"], "source.seed_commit")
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
    if spec["probe"]:
        if spec["probe"].get("action", "check") not in ("check", "oom", "deadline"):
            raise Refused("probe.action: expected check, oom or deadline")
        if "memory_limit" in spec["probe"]:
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
    rewrite_count = sum(build["rewrites_search_items"] for build in spec["builds"])
    if rewrite_count > 1:
        raise Refused("at most one build can set rewrites_search_items")
    if rewrite_count and len(spec["builds"]) == 1 and source.get("round_trip", {}).get("prepare_vectors"):
        raise Refused("the rewrite build cannot also boot to prepare vectors before the round-trip restore")
    for field in ("search_items_refresh_timeout_seconds", "search_items_vacuum_timeout_seconds"):
        _int(spec[field], field, maximum=copy_rates.DEADLINE_SECONDS)
    names = [build["name"] for build in spec["builds"]]
    if len(set(names)) != len(names):
        raise Refused("builds: build names must be unique")
    if spec["set"] is not None:
        _object(spec["set"], "set", required=("issue",), optional=("version",))
        _string(spec["set"]["issue"], "set.issue")
        if spec["set"].get("version") is not None:
            _int(spec["set"]["version"], "set.version")
        models = spec.get("models_under_test", [])
        _strings(models, "models_under_test")
        try:
            quality_judge.parse_models_under_test(models)
        except (ScoreRefused, SetRefused, quality_run.RunRefused, DispatchRefused) as exc:
            raise Refused(str(exc)) from None
    elif "models_under_test" in raw:
        raise Refused("models_under_test requires a set")
    if spec["gate"] is not None:
        spec["gate"] = _comparison(spec["gate"], "gate", spec["record_issue"])
    if spec["dry_run"] is not None:
        gate_issue = spec["gate"]["issue"] if spec["gate"] else spec["record_issue"]
        spec["dry_run"] = _comparison(spec["dry_run"], "dry_run", gate_issue)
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
            try:
                copy_cache._upstream(url)
            except ValueError:
                raise Refused("cache.upstreams: expected an HTTP(S) URL without user info, query or fragment") from None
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
    return any(copy_rates.embedder_kind(rows) == "azure"
               or rows.get("DISPATCH_ANSWERER", "").strip() == "azure"
               or rows.get("DISPATCH_AZURE_FEDERATED_TOKEN_FILE") == "{azure_token_file}"
               for rows in (build["rows"] for build in spec["builds"]))


def _uses_metadata_token(spec):
    # The test setting token_source swaps the metadata server for a fake source, so such a run
    # asks the evaluation account for no token and reaches no gateway.
    return _uses_gateway(spec) and not spec["test"].get("token_source")


def service_account(profile, spec):
    models = _uses_azure(spec) or _uses_metadata_token(spec) or spec["cache"] is not None or any(
        copy_rates.embedder_kind(build["rows"]) in ("vertex", "vertex-endpoint")
        for build in spec["builds"])
    if spec["source"]["kind"] == "export" or models:
        name = profile["service_account"]
        if name in (NO_IDENTITY, "default"):
            raise Refused(f"profile.service_account: {name} cannot serve an export or model-service run")
        return name
    return NO_IDENTITY


def _git(runner, tree, *args, check=True):
    return runner.run(["git", *args], cwd=tree, capture_output=True, text=True, check=check)


def _resolve_commit(commit, main, tool):
    return {"main": main, "head": tool}.get(commit, commit.lower())


def _holds_commit(runner, tree, commit):
    return not _git(runner, tree, "cat-file", "-e", f"{commit}^{{commit}}", check=False).returncode


def _ensure_commit(runner, tree, commit):
    """Whether the tool tree holds the commit, fetching it from origin first when it does not."""
    if _holds_commit(runner, tree, commit):
        return True
    # A clone of one branch lacks the other build commits, main's head among them, and the
    # per-path check would then call every script of such a commit absent.
    _git(runner, tree, "fetch", "--no-tags", "--quiet", "origin", commit, check=False)
    return _holds_commit(runner, tree, commit)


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
    builds = [build | {"commit": _resolve_commit(build["commit"], main_commit, tool_commit)}
              for build in spec["builds"]]
    held = set()
    for build in builds:
        commit = build["commit"]
        if not build["scripts"] or commit in held:
            continue
        if not _ensure_commit(runner, tree, commit):
            raise Refused(f"{build['name']}: build commit {commit} is not in the tool tree, and origin did not give it")
        held.add(commit)
    for build in builds:
        for script in build["scripts"]:
            path = script["path"]
            if _git(runner, tree, "cat-file", "-e", f"{build['commit']}:{path}", check=False).returncode:
                raise Refused(f"{build['name']}: {path} is absent from build commit {build['commit']}")
    return tool_commit, main_commit, builds


def order_builds(builds, main_commit):
    """Order production and shared-vector builds first, before a search-items rewrite."""
    production, other = [], {}
    invalid, rewrite = [], None
    keys = set()
    for build in builds:
        if build.get("rewrites_search_items"):
            rewrite = build
            continue
        try:
            key = copy_rates.vector_set(build["rows"])
        except ValueError:
            # The estimator prints the identity refusal with the rest of the estimate.
            invalid.append(build)
            continue
        keys.add(key)
        if build["production_model"]:
            production.append(build)
        else:
            other.setdefault(key, []).append(build)
    production.sort(key=lambda build: build["commit"] != main_commit)
    ordered = production + [build for group in other.values() for build in group] + invalid
    if rewrite is not None:
        if not rewrite["mark"]:
            try:
                different = bool(keys - {copy_rates.vector_set(rewrite["rows"])})
            except ValueError:
                different = False
            if different:
                raise Refused(f"{rewrite['name']}: rewrites_search_items after a different embedder requires mark=true")
        ordered.append(rewrite)
    return ordered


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
        source["seed_commit"] = _resolve_commit(source["seed_commit"], main_commit, tool_commit)
    return {key: spec[key] for key in ("set", "record_issue", "cache", "gateway_token", "test", "probe",
                                       "search_items_refresh_timeout_seconds", "search_items_vacuum_timeout_seconds")} | {
        "builds": plan_builds, "profile": job_profile, "tool_commit": tool_commit, "main_commit": main_commit,
        "main_build": main_build(spec, builds, main_commit), "session_id": session_id, "run_id": run_id,
        "source": source,
    }


def main_build(spec, builds, main_commit):
    """The build whose answers stand for main: the comparison's main where the spec names one, else
    the build named main at main's commit, else the first build at main's commit, else None. The
    Job's keyword-hits check and the record's keyword control both read this one build, so a build
    at main's commit that is not main - a change with other rows, listed first - is never read."""
    comparison = spec["gate"] or spec["dry_run"]
    if comparison:
        return comparison["main"]
    candidates = [build["name"] for build in builds if build["commit"] == main_commit]
    return "main" if "main" in candidates else next(iter(candidates), None)


def encode_run_plan(plan):
    return base64.b64encode(copy_frames.pack(plan)).decode("ascii")


def decode_run_plan(argument):
    plan = json.loads(gzip.decompress(base64.b64decode(argument, validate=True)))
    if not isinstance(plan, dict):
        raise Refused("run plan must be an object")
    return plan


def strip_set(query_set, *, seeded):
    """Keep only the runner's inputs and, on seeded runs, the pooled item keys.

    Each query must be one the Job's runner replays (quality_run.check_search_query), so a query
    that would stop the run part way - after the restore and the index build - is refused here,
    before any Job. On a copy of the export a search at a cut is refused too: the server builds the
    keyword table's history from the event log (textversions), which the export does not carry, so
    the copy answers such a search 409 AS_OF_SEARCH_NOT_FILLED or from a history that holds
    nothing - either way not the search the person made. A seeded database holds the events its
    seed wrote, so its history is its own."""
    lines = [json.dumps({"meta": {"version": query_set.version}})]
    for query in query_set.queries:
        try:
            quality_run.check_search_query(query.id, query.text, query.filters)
        except quality_run.RunRefused as error:
            raise Refused(str(error)) from None
        if not seeded and query.filters.get("as_of") is not None:
            raise Refused(f"query {query.id}: a search at a cut (as_of) reads keyword history, which a copy "
                          "of the export does not carry (no event log)")
        row = {"id": query.id, "text": query.text, "filters": query.filters}
        if seeded:
            row["pool"] = list(query.pool)
        lines.append(json.dumps(row))
    return gzip.compress(("\n".join(lines) + "\n").encode(), mtime=0)


def environment_parts(data, prefix=SET_PART):
    packed = base64.b64encode(data).decode("ascii")
    return [{"name": f"{prefix}{index}", "value": packed[start:start + SET_PART_SIZE]}
            for index, start in enumerate(range(0, len(packed), SET_PART_SIZE))]


def pack_script_files(builds, environment):
    plan_builds = []
    index = 0
    for build in builds:
        scripts = []
        for script in build["scripts"]:
            files = {}
            for name, (packed, size, digest) in script.get("files", {}).items():
                environment.extend(environment_parts(packed, file_part_prefix(index)))
                files[name] = {"index": index, "size": size, "sha256": digest}
                index += 1
            scripts.append(script | {"files": files} if files else script)
        plan_builds.append(build | {"scripts": scripts})
    return plan_builds


def build_manifest(profile, spec, plan, estimate, *, environment, entry_script, title):
    total = sum(len(row["value"]) for row in environment)
    if total > ENVIRONMENT_LIMIT:
        raise Refused(f"Job environment values total {total:,} characters. The limit is {ENVIRONMENT_LIMIT:,}.")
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
    if snapshot := plan["source"].get("snapshot"):
        volumes[0]["name"] = copy_snapshot.CLONE_VOLUME
        volumes[0]["ephemeral"]["volumeClaimTemplate"]["spec"]["dataSource"] = {
            "apiGroup": copy_snapshot.API_GROUP, "kind": "VolumeSnapshot", "name": snapshot,
        }
    mounts = [{"name": volumes[0]["name"], "mountPath": "/scratch"}]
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
        "args": [argument], "env": environment, "volumeMounts": mounts,
        "securityContext": {"allowPrivilegeEscalation": False, "capabilities": {"drop": ["ALL"]}},
        "resources": {"requests": {"cpu": "8" if export else "4", "memory": request_mem},
                      "limits": {"cpu": "16" if export else "8", "memory": limit_mem}},
    }
    return {"apiVersion": "batch/v1", "kind": "Job", "metadata": {
        "namespace": profile["namespace"], "generateName": profile["job_name_prefix"],
        "labels": labels(profile["labels"]), "annotations": annotations,
    }, "spec": {
        "activeDeadlineSeconds": deadline, "backoffLimit": 0, "podReplacementPolicy": "Failed",
        "ttlSecondsAfterFinished": 3600,
        "template": {"metadata": {
            "labels": pod_labels, "annotations": annotations | {"theorem.dev/cluster": profile["cluster"]},
        }, "spec": {
            "restartPolicy": "Never", "serviceAccountName": account, "automountServiceAccountToken": False,
            "enableServiceLinks": False,
            "securityContext": {"fsGroup": 1000, "runAsNonRoot": True, "runAsUser": 1000, "runAsGroup": 1000,
                                "seccompProfile": {"type": "RuntimeDefault"}},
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
    artifacts = SetArtifacts(spec["rates_issue"], client=client()) if spec["rates_issue"] else None
    restore = (copy_rates.restore_seconds(artifacts, snapshot=bool(source.get("snapshot")))
               if artifacts else copy_rates.DEFAULT_RESTORE_SECONDS)
    return copy_rates.estimate(builds, "copy" if kind == "export" else "seeded", items=items,
                               restore_seconds=restore if kind != "probe" else 0, test=spec["test"],
                               rates=lambda: copy_rates.read_rate_record(artifacts) if artifacts else None,
                               search_items_refresh_timeout_seconds=spec["search_items_refresh_timeout_seconds"],
                               search_items_vacuum_timeout_seconds=spec["search_items_vacuum_timeout_seconds"])


def _local_cluster(run):
    try:
        cluster = run(["curl", "--disable", "--silent", "--fail", "--max-time", "5", "--noproxy", "*",
                       "-H", "Metadata-Flavor: Google", _CLUSTER_NAME_URL],
                      capture_output=True, text=True, check=True, timeout=10).stdout.strip()
    except (OSError, subprocess.SubprocessError):
        raise Refused("could not read this pod's worker name from the metadata server") from None
    if not cluster:
        raise Refused("the metadata server returned an empty worker name")
    return cluster


def select_snapshot(profile, source, runner):
    if (source["kind"] != "export" or source.get("list_only")
            or not (snapshot_class := profile.get("snapshot_class"))):
        return None
    local = _local_cluster(runner.run)
    if local != profile["cluster"]:
        raise Refused(f"cannot read snapshots on {local}: profile worker is {profile['cluster']}")
    try:
        rows = copy_snapshot.snapshots(profile["namespace"], run=runner.run)
    except (OSError, subprocess.SubprocessError):
        raise Refused(f"could not list copy snapshots in {profile['namespace']} on {local}") from None
    return copy_snapshot.newest(rows, snapshot_class, source.get("night"), now=datetime.now(timezone.utc))


def _last_stderr_line(stderr):
    if isinstance(stderr, str) and (stderr := stderr.strip()):
        return stderr.splitlines()[-1].strip()[:300]
    return ""


def run_job(profile, manifest, runner, *, manager_kubeconfig, out=print, started=lambda job: None,
            placed=lambda placement: None, sleep=_sleep, snapshot=None):
    namespace = profile["namespace"]
    manager = ["kubectl", "--kubeconfig", manager_kubeconfig, "-n", namespace]
    payload = json.dumps(manifest)
    tmpdir = os.environ.get("TMPDIR")
    if not tmpdir:
        raise Refused("set TMPDIR before starting a Job")
    with tempfile.NamedTemporaryFile(prefix="copy-run-", suffix=".log", dir=tmpdir, delete=False) as log:
        raw_log = Path(log.name)
    out(f"Raw log: {raw_log}")
    runner.run(manager + ["create", "--dry-run=server", "-f", "-"], input=payload, text=True,
               stdout=subprocess.DEVNULL, check=True)
    created = runner.run(manager + ["create", "-f", "-", "-o", "jsonpath={.metadata.name} {.metadata.uid}"],
                         input=payload, text=True, stdout=subprocess.PIPE, check=True).stdout.split()
    if not created:
        raise Refused("kubectl create did not return a Job name")
    job = created[0]

    def read_manager(description, *operation):
        argv = [*manager, *operation]
        max_attempts = 6
        for failures in range(1, max_attempts + 1):
            try:
                return runner.run(argv, capture_output=True, text=True, check=True, timeout=65).stdout
            except (subprocess.CalledProcessError, subprocess.TimeoutExpired) as exc:
                if failures == max_attempts:
                    stderr = exc.stderr
                    # TimeoutExpired can hold bytes even with text=True.
                    if isinstance(stderr, bytes):
                        stderr = stderr.decode(errors="replace")
                    line = _last_stderr_line(stderr) or "none"
                    raise Refused(f"could not read the {description} for Job {job} "
                                  f"after {failures} failed reads: {line}") from None
            sleep(2 ** failures)

    def job_conditions():
        output = read_manager("conditions", "get", "job", job, "--ignore-not-found", "-o", "json")
        if not output.strip():
            return None
        return [condition for condition in json.loads(output).get("status", {}).get("conditions", [])
                if condition.get("status") == "True"]

    def job_finished():
        conditions = job_conditions()
        return conditions is None or any(condition.get("type") in (
            "Failed", "FailureTarget", "Complete", "SuccessCriteriaMet") for condition in conditions)

    def job_failure():
        failed = [condition.get("reason") for condition in job_conditions() or ()
                  if condition.get("type") in ("Failed", "FailureTarget") and condition.get("reason")]
        return failed[0] if failed else None

    placement = None

    def job_placed():
        nonlocal placement
        output = read_manager("Workload", "get", "workloads.kueue.x-k8s.io", "-l",
                              f"kueue.x-k8s.io/job-uid={uid}", "-o", "json")
        for workload in json.loads(output)["items"]:
            cluster = (workload.get("status") or {}).get("clusterName")
            if not cluster:
                continue
            if cluster != profile["cluster"]:
                raise Refused(f"Job {job} was placed on {cluster}, not the profile's worker {profile['cluster']}")
            if placement is None:
                local_cluster = _local_cluster(runner.run)
                if cluster != local_cluster:
                    raise Refused(f"Job {job} was placed on {cluster}, not this pod's worker {local_cluster}")
                name = workload["metadata"]["name"]
                placement = {"workload": name, "cluster": cluster}
                out(f"Worker: {cluster} (Workload {name})")
                placed(placement)
        return placement is not None

    seconds = None
    next_event_read = 0

    def check_pending_disk(pod):
        nonlocal next_event_read
        now = monotonic()
        if now < next_event_read:
            return
        next_event_read = now + 5
        try:
            lost = copy_snapshot.lost_snapshot(namespace, pod, snapshot, run=runner.run)
        except (OSError, subprocess.SubprocessError, KeyError, ValueError):
            return
        if lost:
            raise Refused(lost)

    def read_provision_time(pod):
        nonlocal seconds
        try:
            seconds = copy_snapshot.provision_seconds(namespace, pod, run=runner.run)
        except (OSError, subprocess.SubprocessError, KeyError, ValueError):
            out(f"No snapshot provisioning time: could not read disk events for {pod}")

    try:
        if len(created) != 2:
            raise Refused(f"kubectl create did not return a UID for Job {job}")
        uid = created[1]
        out(f"Job: {job}")
        started(job)
        records = copy_frames.follow(namespace, job, CONTAINER,
                                     raw_log, profile["cloud_logging_project"], run=runner.run,
                                     popen=runner.popen, job_finished=job_finished, job_failure=job_failure,
                                     job_placed=job_placed, worker_cluster=profile["cluster"],
                                     pod_started=read_provision_time if snapshot else None,
                                     pod_pending=check_pending_disk if snapshot else None)
        if snapshot and seconds is not None:
            records.append({"kind": "snapshot_provision", "seconds": seconds})
        if any(record["kind"] == "error" for record in records):
            details = []
            for record in records:
                if record["kind"] == "error":
                    details.append(f"{record['step']}: {record['message']}")
                elif record["kind"] == "server_failure":
                    details.append(f"{record['build']} at {record['step']}: "
                                   f"exit status {record['exit_status']}, {record['log_lines']} log lines")
            raise Refused(f"Job {job} reported an error: {'; '.join(details)}; see {raw_log}")
        return records
    finally:
        failed = sys.exc_info()[0] is not None
        try:
            runner.run(manager + ["delete", "job", job, "--ignore-not-found"], check=True, timeout=65)
        except (OSError, subprocess.SubprocessError):
            message = f"could not delete Job {job} in namespace {namespace}"
            if not failed:
                raise Refused(message) from None
            print(message, file=sys.stderr)


def select_set(spec, builds, main_commit, read_dispatch):
    comparisons = [spec[field] for field in ("gate", "dry_run") if spec[field] is not None]
    selection = spec["set"]
    if selection is None:
        if comparisons:
            raise Refused("gate and dry_run require a set")
        return None
    if not builds:
        raise Refused("a set requires at least one build")
    if spec["gate"] is not None and selection["issue"] != REFERENCE_SET_ISSUE:
        raise Refused(f"a gate run requires the newest frozen set on {REFERENCE_SET_ISSUE}")
    by_name = {build["name"]: build for build in builds}
    for comparison in comparisons:
        names = [comparison["main"], comparison["change"], *comparison["steps"].values()]
        for name in names:
            if name not in by_name:
                raise Refused(f"comparison names an unknown build: {name}")
        if len(set(names)) != len(names):
            raise Refused("main, change and steps must name distinct builds")
        if by_name[comparison["main"]]["commit"] != main_commit:
            raise Refused(f"comparison build {comparison['main']} must serve the main commit")
    artifacts = SetArtifacts(selection["issue"], client=read_dispatch())
    version = selection.get("version")
    # The scorer's gate command always reads the newest frozen set.
    query_set = artifacts.read(None if comparisons else version)
    if comparisons and version is not None and version != query_set.version:
        raise Refused(f"gate or dry run requires the newest frozen set (version {query_set.version})")
    try:
        quality_judge.check_judging(
            query_set, artifacts, models_under_test=quality_judge.parse_models_under_test(spec["models_under_test"]))
    except (ScoreRefused, SetRefused, quality_run.RunRefused, DispatchRefused) as exc:
        raise Refused(str(exc)) from None
    return query_set


def rebuild_saved_runs(records, builds, query_set, scratch):
    """Recover saved run files, refusing a missing mode or missing, duplicate or foreign query IDs."""
    expected = {(build["name"], mode): (index, build) for index, build in enumerate(builds, 1)
                for mode in quality_run.MODES} if query_set is not None else {}
    query_ids = {query.id for query in query_set.queries} if query_set is not None else set()
    paths = {}
    for record in records:
        if record["kind"] != "saved_run":
            continue
        key = record["build"], record["mode"]
        if key not in expected or key in paths:
            raise Refused(f"unexpected or duplicate saved run: {key[0]} {key[1]}")
        index, build = expected[key]
        rows = record["lines"]
        if not rows or not isinstance(rows[0].get("saved_run"), dict):
            raise Refused(f"{key[0]} {key[1]}: missing saved run header")
        header, *answers = rows
        if len(answers) != len(query_ids) or {row.get("id") for row in answers} != query_ids:
            raise Refused(f"{key[0]} {key[1]}: saved run must answer all {len(query_ids)} set queries")
        meta = header["saved_run"]
        if (meta.get("mode") != key[1] or meta.get("set_version") != query_set.version
                or meta.get("commit") != build["commit"]):
            raise Refused(f"{key[0]} {key[1]}: saved run mode, set version or commit does not match the plan")
        path = scratch / f"build-{index}-{key[1]}.jsonl.gz"
        quality_run.write_saved_run(path, meta, answers)
        paths[key] = path
    for name, mode in expected.keys() - paths.keys():
        raise Refused(f"missing saved run: {name} {mode}")
    return paths


def write_seeded_items(records, path, *, seeded):
    rows = [record["items"] for record in records if record["kind"] == "items"]
    if not seeded:
        if rows:
            raise Refused("item text is not allowed on a copy run")
        return None
    with path.open("w", encoding="utf-8") as stream:
        for batch in rows:
            for row in batch:
                stream.write(json.dumps(row) + "\n")
    read_seeded_items(path)
    return path


def _score(argv, runner, out):
    result = runner.run([sys.executable, str(HERE / "score_set.py"), *argv],
                        stdout=subprocess.PIPE, text=True)
    stdout = (result.stdout or "").rstrip()
    if stdout:
        out(stdout)
    if result.returncode == 0:
        return 0
    # A recorded negative verdict is not a scorer error. A dry run in the same Job
    # must still run after that verdict has been recorded.
    verdict = "Dry run" if "--dry-run" in argv else "Gate"
    if (argv[0] == "gate" and result.returncode == 1
            and stdout.splitlines()[-1:] == [f"{verdict} verdict: fail"]):
        return 1
    raise Refused(f"score_set.py {argv[0]} failed (exit {result.returncode})")


def _score_runs(spec, builds, query_set, paths, items, runner, out):
    if not paths:
        return 0
    by_name = {build["name"]: build for build in builds}
    shared = ["--set-issue", spec["set"]["issue"]]
    for model in spec["models_under_test"]:
        shared += ["--model-under-test", model]
    if items is not None:
        shared += ["--items", str(items)]
    status = 0
    for field in ("gate", "dry_run"):
        comparison = spec[field]
        if comparison is None:
            continue
        argv = ["gate", *shared, "--issue", comparison["issue"],
                "--commit", by_name[comparison["change"]]["commit"]]
        for aim in comparison["aim"]:
            argv += ["--aim", aim]
        for side in ("main", "change"):
            name = comparison[side]
            argv += [f"--{side}-full", str(paths[name, "full"]),
                     f"--{side}-keywords", str(paths[name, "keywords_only"])]
        for step, name in comparison["steps"].items():
            argv += ["--step", f"{step}={paths[name, 'full']},{paths[name, 'keywords_only']}"]
        if field == "dry_run":
            argv += ["--dry-run", "--record-issue", spec["record_issue"]]
        status = max(status, _score(argv, runner, out))
    if spec["gate"] is None and spec["dry_run"] is None:
        for index, build in enumerate(builds, 1):
            name = build["name"]
            out(f"Scores for {name}:")
            argv = ["score", *shared, "--no-save", "--set-version", str(query_set.version)]
            for mode in quality_run.MODES:
                argv += ["--run", f"build-{index}-{mode}={paths[name, mode]}"]
            _score(argv, runner, out)
    return status


def _timestamp(value):
    stamp = datetime.fromisoformat(value)
    if stamp.tzinfo is None:
        raise Refused(f"timestamp requires a UTC offset: {value}")
    return stamp.astimezone(timezone.utc)


def _export_hour(night):
    return datetime.combine(date.fromisoformat(night), time(2), timezone.utc)


def bucket_report(records, prefix):
    inventories = {row["phase"]: row["objects"] for row in records if row["kind"] == "bucket_objects"}
    report = {"inventories": inventories, "unexpected": None}
    if "start" not in inventories or "end" not in inventories:
        return report
    prefix = prefix.rstrip("/") + "/"
    export = re.compile(re.escape(prefix) + r"(\d{4}-\d{2}-\d{2})/([a-z_]+)\.sql\.gz")

    def scheduled(row):
        match = export.fullmatch(row["name"])
        if not match or match[2] not in TABLES:
            return False
        created = _timestamp(row["timeCreated"])
        # An older folder is not the export of the day this object was created.
        return match[1] == created.date().isoformat() and created >= _export_hour(match[1])

    start = {(row["name"], row["generation"]) for row in inventories["start"]}
    report["unexpected"] = [row for row in inventories["end"]
                            if (row["name"], row["generation"]) not in start and not scheduled(row)]
    return report


def _record_manifest(manifest, job):
    kept = deepcopy(manifest)
    kept["metadata"]["name"] = job
    for container in kept["spec"]["template"]["spec"]["containers"]:
        for variable in container["env"]:
            if variable["name"].startswith((SET_PART, FILE_PART)):
                variable["value"] = "sha256:" + hashlib.sha256(variable["value"].encode()).hexdigest()
    return kept


def _write_json(publish, issue, name, row, scratch):
    path = scratch / name
    path.write_text(json.dumps(row, indent=2, allow_nan=False) + "\n", encoding="utf-8")
    publish(issue, name, path)


def record_restore_time(spec, record, scratch, publish):
    if spec["source"]["kind"] != "export" or spec["source"].get("list_only"):
        return
    if spec["source"].get("snapshot"):
        samples = record.get("snapshot_provision", ())
        if samples:
            value = {"version": 1, "snapshot_seconds": samples[0]["seconds"], "snapshot": record["snapshot"],
                     "export_night": record["export_night"], "job": record["job"],
                     "tool_commit": record["tool_commit"], "measured_at": record["finished_at"]}
            _write_json(publish, spec["rates_issue"], "copy-run-times.json", value, scratch)
        return
    restore = record["restore"]
    totals = [row["seconds"] for row in record.get("copy_ready", ())]
    parts = {row["part"]: row["seconds"] for row in restore
             if row["kind"] == "timing" and row["status"] == 0}
    required = ("download", "load", "keys", "rewrite", "indexes", "analyze")
    if len(totals) != 1 or not record["export_night"] or not all(part in parts for part in required):
        raise Refused("copy restore report lacks its selected night or restore timings")
    value = {"version": 1, "restore_seconds": totals[0], "parts": {part: parts[part] for part in required},
             "export_night": record["export_night"], "job": record["job"], "tool_commit": record["tool_commit"],
             "measured_at": record["finished_at"]}
    _write_json(publish, spec["rates_issue"], "copy-run-times.json", value, scratch)


def _run_record(spec, plan, estimate, profile_source, manifest, job, records, paths, *, placement):
    builds = {build["name"]: {key: build[key] for key in (
        "commit", "rows", "mark", "production_model", "identity", "sentinel_identity", "vector_set", "rewrites_search_items")}
        for build in plan["builds"]}
    snapshot = spec["source"].get("snapshot")
    refresh = None
    if snapshot:
        refresh = _refresh_frame(records, snapshot=snapshot)["record"]
        restore = refresh["restore"]
        night = refresh["export_night"]
    else:
        restore = [row["report"] for row in records if row["kind"] == "restore"]
        night = next((row["night"] for row in restore if row["kind"] == "night" and row["status"] == "selected"), None)
    record = {"version": 1, "job": job, "placement": placement, "manifest": _record_manifest(manifest, job),
              "profile": profile_source, "source": spec["source"]["kind"], "estimate": asdict(estimate),
              "tool_commit": plan["tool_commit"], "main_commit": plan["main_commit"], "finished_at": quality_run._now(),
              "set": plan["set"], "gate": spec["gate"], "dry_run": spec["dry_run"], "builds": builds,
              "restore": restore, "export_night": night,
              "bucket": bucket_report(records, plan["profile"]["export_prefix"])}
    record["script_files"] = [
        {"build": build["name"], "script": script["path"], "variable": name,
         "size": entry["size"], "sha256": entry["sha256"]}
        for build in plan["builds"] for script in build["scripts"]
        for name, entry in script.get("files", {}).items()
    ]
    kinds = {"healthz", "coverage", "coverage_ready", "timing", "resources", "script", "cache", "token",
             "seed_plan", "restored_coverage", "schema_migrations", "planted_orphan", "server_failure",
             "probe_env", "probe_metadata", "versions", "omitted_migration", "copy_ready", "keyword_hits",
             "search_indexes", "answers_indexed", "restored_search_items", "snapshot_provision", "skewed_items",
             "build_refused", "cleanup_failure"}
    for row in records:
        kind = row["kind"]
        if kind == "probe_chunk":
            record.setdefault(kind, []).append({"kind": kind, "length": len(base64.b64decode(row["data"]))})
        if kind in kinds:
            target = builds[row["build"]] if row.get("build") in builds else record
            target.setdefault(kind, []).append(row)
    if snapshot:
        record["snapshot"] = snapshot
        record["refresh"] = refresh
        record["skewed_items"] = [{"kind": "skewed_items", **refresh["skewed_items"]}]
    if spec["source"]["kind"] == "export" and paths:
        main = plan["main_build"]
        if (main, "keywords_only") in paths:
            saved = quality_run.read_saved_run(paths[main, "keywords_only"])
            record["keyword_control"] = {"build": main, "set_version": saved.header["set_version"], "queries": [
                {"id": line["id"], "answered": quality_run.standing_request(line) is not None,
                 "results": [{field: row.get(field) for field in ("kind", "id", "block_id")}
                             for row in line["results"][:TOP]]}
                for line in saved.lines]}
    return record


def _answer_artifact(plan, path):
    return f"answers-{plan['run_id']}-{path.name}"


def _finish_run(spec, plan, estimate, profile_source, manifest, job, records, query_set, runner, publish, out, *,
                placement):
    with tempfile.TemporaryDirectory(prefix="copy-run-scoring-", dir=os.environ["TMPDIR"]) as directory:
        scratch = Path(directory)
        builds = plan["builds"]
        refusals = [row for row in records if row["kind"] == "build_refused"]
        if refusals:
            failure = refusals[0]
            if (len(refusals) != 1 or not builds or not builds[-1].get("rewrites_search_items")
                    or failure.keys() != {"kind", "build", "code"} or failure["build"] != builds[-1]["name"]
                    or not isinstance(failure["code"], str) or failure["code"] not in SEARCH_ITEMS_REFRESH_ERRORS):
                raise Refused("invalid search-items rewrite refusal in Job log")
            builds = builds[:-1]
        paths = rebuild_saved_runs(records, builds, query_set, scratch)
        items = write_seeded_items(records, scratch / "seeded-items.jsonl",
                                   seeded=query_set is not None and spec["source"]["kind"] == "seeded")
        record = _run_record(spec, plan, estimate, profile_source, manifest, job, records, paths, placement=placement)
        for (build, mode), path in paths.items():
            artifact = _answer_artifact(plan, path)
            record["builds"][build].setdefault("answers", {})[mode] = artifact
            record.setdefault("answer_sha256", {})[artifact] = hashlib.sha256(path.read_bytes()).hexdigest()
        name = f"copy-run-{plan['run_id']}.json"
        _write_json(publish, spec["record_issue"], name, record, scratch)
        out(f"Run record: {spec['record_issue']} / {name}")
        record_restore_time(spec, record, scratch, publish)
        if record.get("refresh"):
            _write_json(publish, REFERENCE_SET_ISSUE, f"copy-refresh-{record['snapshot']}.json",
                        record["refresh"], scratch)
        for path in paths.values():
            publish(spec["set"]["issue"], _answer_artifact(plan, path), path)
        if refusals:
            code = failure["code"]
            out(f"{failure['build']}: {code}: {SEARCH_ITEMS_REFRESH_ERRORS[code]}")
            return 1
        return _score_runs(spec, plan["builds"], query_set, paths, items, runner, out)


def _refresh_frame(records, *, snapshot=None):
    frames = [row for row in records if row["kind"] == "snapshot_record"]
    if len(frames) != 1:
        raise Refused("Expected exactly one snapshot refresh record")
    copy_snapshot.validate_record(frames[0].get("record"), snapshot=snapshot)
    return frames[0]


def publish_refresh(log, issue, *, publish=write_artifact, out=print):
    if not re.fullmatch(copy_snapshot.ISSUE_KEY, issue):
        raise Refused("Expected an issue key for the refresh record")
    records = copy_frames.check_log(log)
    if ([row.get("source") for row in records if row["kind"] == "start"] != ["refresh"]
            or any(row["kind"] == "error" for row in records)):
        raise Refused("Expected a successful refresh Job log")
    frame = _refresh_frame(records)
    evidence = copy_snapshot.validate_evidence(frame.get("evidence"))
    record = frame["record"]
    artifact = f"copy-refresh-{record['snapshot']}.json"
    with tempfile.TemporaryDirectory(prefix="copy-refresh-", dir=os.environ["TMPDIR"]) as directory:
        _write_json(publish, issue, artifact, record | {"snapshot_evidence": evidence}, Path(directory))
    out(f"Refresh record: {issue} / {artifact}")
    return 0


_SEARCH_ROWS = {"issue": ("issues", "key"), "document": ("artifacts", "id"),
                "comment": ("comments", "id"), "message": ("messages", "id"), "ask": ("asks", "id")}
_SEARCH_BLOCKS = {"document_blocks": ("document", "artifact_id"),
                  "document_block_texts": ("document", "artifact_id"),
                  "comment_blocks": ("comment", "comment_id"),
                  "comment_block_texts": ("comment", "comment_id"),
                  "message_blocks": ("message", "message_id"),
                  "ask_blocks": ("ask", "ask_id"), "ask_block_texts": ("ask", "ask_id")}


def _deleted_hits(restore):
    whole_tables = {table: (kind, column) for kind, (table, column) in _SEARCH_ROWS.items()}
    whole_tables["document_search"] = "document", "artifact_id"
    items, blocks = set(), set()
    for row in restore:
        if row["kind"] != "deleted" or "row_key" not in row:
            continue
        table = row["table"].removeprefix("public.")
        key = row["row_key"]
        if table in whole_tables:
            kind, column = whole_tables[table]
            items.add(item_key(kind, key[column]))
        elif table in _SEARCH_BLOCKS:
            kind, column = _SEARCH_BLOCKS[table]
            blocks.add((item_key(kind, key[column]), key["block_id"]))
    return items, blocks


def _changed_at(client, kind, identifier):
    table, _ = _SEARCH_ROWS[kind]
    try:
        row = client.get(f"/api/v1/{table}/{quote(identifier, safe='')}")
    except DispatchRefused as exc:
        if exc.status in (403, 404, 410):
            return None
        raise
    if kind in ("comment", "ask", "message"):
        row = ItemReads.record(row, kind, identifier)
    stamps = [row["created_at"], row.get("updated_at"), row.get("edited_at"), row.get("deleted_at")]
    if kind == "document":
        stamps.extend(version["created_at"] for version in row["versions"] or ())
    elif kind == "ask":
        stamps.extend((row.get(field) or {}).get("at") for field in ("answer", "resolution"))
    return max(_timestamp(stamp) for stamp in stamps if stamp is not None)


def keyword_agreement(record, production, client):
    if record["source"] != "export" or not record.get("keyword_control") or not record.get("export_night"):
        raise Refused("keyword agreement requires an export record with main's keywords-only answers")
    control = record["keyword_control"]
    if production.mode != "keywords_only" or production.header["set_version"] != control["set_version"]:
        raise Refused("production run must be keywords_only on the same set version")
    actual = {line["id"]: line for line in production.lines}
    expected = {line["id"]: line for line in control["queries"]}
    if actual.keys() != expected.keys() or not expected or len(expected) != len(control["queries"]):
        raise Refused("copy and production must answer the same nonempty set of query IDs")
    cutoff = min(_export_hour(record["export_night"]), _timestamp(production.header["started_at"]))
    deleted_items, deleted_blocks = _deleted_hits(record["restore"])
    counts = {"matched": 0, "queries": len(expected), "failed_queries": 0, "deleted": 0, "changed": 0}
    times = {}

    def kept(results):
        keys = set()
        for hit in results[:TOP]:
            kind, identifier = hit["kind"], hit["id"]
            key = item_key(kind, identifier)
            if key in deleted_items or (key, hit.get("block_id")) in deleted_blocks:
                counts["deleted"] += 1
                continue
            if key not in times:
                times[key] = _changed_at(client, kind, identifier)
            if times[key] is not None and times[key] > cutoff:
                counts["changed"] += 1
                continue
            keys.add(key)
        return keys

    for qid, copy in expected.items():
        live = actual[qid]
        answered = copy["answered"] and quality_run.standing_request(live) is not None
        if not answered:
            counts["failed_queries"] += 1
        if kept(copy["results"]) == kept(live["results"]) and answered:
            counts["matched"] += 1
    return counts | {"share": counts["matched"] / counts["queries"],
                     "unread_items": sum(at is None for at in times.values()), "cutoff": cutoff.isoformat()}


def _profile_input(args, read_dispatch):
    if args.profile is not None:
        path = Path(args.profile)
        data = path.read_bytes()
        source = {"path": str(path.resolve()), "sha256": hashlib.sha256(data).hexdigest()}
    else:
        match = re.fullmatch(r"([A-Za-z0-9-]+)/([a-z0-9-]+)@v([1-9][0-9]*)", args.profile_artifact)
        if match is None:
            raise Refused("--profile-artifact requires ISSUE/SLUG@vNUMBER")
        issue, slug, version = match.groups()
        data = read_dispatch().get_bytes(f"/api/v1/issues/{issue}/artifacts/{slug}/versions/{version}")
        source = {"issue": issue, "artifact": slug, "version": int(version)}
    return _validate_profile(json.loads(data)), source


def run_command(args, *, tree=TREE, runner=None, client=None, env=None, out=print, entry_path=None,
                publish=write_artifact):
    """Run one Job, then score and publish its verified records from this process."""
    if not args.estimate:
        if args.manager_kubeconfig is None:
            raise Refused("--manager-kubeconfig is required to start a Job")
        if not Path(args.manager_kubeconfig).is_file() or not os.access(args.manager_kubeconfig, os.R_OK):
            raise Refused("--manager-kubeconfig must name a readable file")
    runner = Subprocesses() if runner is None else runner
    env = os.environ if env is None else env

    def read_dispatch():
        nonlocal client
        if client is None:
            client = ReadOnlyDispatch()
        return client

    profile, profile_source = _profile_input(args, read_dispatch)
    spec = load_spec(args.spec, profile, env=env)
    service_account(profile, spec)
    tool, main, builds = resolve_commits(spec, tree, runner)
    builds = order_builds(builds, main)

    try:
        require_issue(read_dispatch(), spec["record_issue"])
        if spec["rates_issue"] is not None:
            require_issue(read_dispatch(), spec["rates_issue"])
    except (SetRefused, DispatchRefused) as exc:
        raise Refused(str(exc)) from None

    if snapshot := select_snapshot(profile, spec["source"], runner):
        spec["source"]["snapshot"] = snapshot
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
    query_set = select_set(spec, builds, main, read_dispatch)
    environment = []
    if query_set is not None:
        spec["set"]["version"] = query_set.version
        environment = environment_parts(strip_set(query_set, seeded=spec["source"]["kind"] == "seeded"))
    plan = build_run_plan(profile, spec, pack_script_files(builds, environment), estimate,
                          tool_commit=tool, main_commit=main,
                          session_id=session, run_id=uuid.uuid4().hex)
    entry = Path(entry_path or HERE / "copy_run_entry.sh").read_text(encoding="utf-8")
    manifest = build_manifest(profile, spec, plan, estimate, environment=environment, entry_script=entry,
                              title=args.title or "Dispatch search copy run")
    jobs = []
    placement = None

    def remember_placement(observed):
        nonlocal placement
        placement = observed

    records = run_job(profile, manifest, runner, manager_kubeconfig=args.manager_kubeconfig,
                      out=out, started=jobs.append, placed=remember_placement,
                      snapshot=plan["source"].get("snapshot"))
    return _finish_run(spec, plan, estimate, profile_source, manifest, jobs[0], records,
                       query_set, runner, publish, out, placement=placement)


def main(argv=None, **options):
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    run = commands.add_parser(
        "run", help="estimate or start a copy run",
        epilog='A broker-token session runs this command under '
               '`dispatch proxy --socket "$(mktemp -d)/socket" -- <command>`.')
    profile = run.add_mutually_exclusive_group(required=True)
    profile.add_argument("--profile")
    profile.add_argument("--profile-artifact", metavar="ISSUE/SLUG@vNUMBER")
    run.add_argument("--spec", required=True)
    run.add_argument("--estimate", action="store_true")
    run.add_argument("--manager-kubeconfig", metavar="PATH", help="build manager kubeconfig (required to start a Job)")
    run.add_argument("--session")
    run.add_argument("--title")
    check = commands.add_parser("check-log", help="verify a raw log's frames")
    check.add_argument("--log", required=True)
    refresh = commands.add_parser("publish-refresh", help="publish a successful nightly refresh log")
    refresh.add_argument("--log", required=True, type=Path)
    refresh.add_argument("--record-issue", required=True)
    keywords = commands.add_parser("keyword-agreement", help="compare copy and production keyword-only top 10")
    keywords.add_argument("--record", type=Path, required=True)
    keywords.add_argument("--production-run", type=Path, required=True)
    args = parser.parse_args(argv)
    try:
        if args.command == "publish-refresh":
            return publish_refresh(args.log, args.record_issue, publish=options.get("publish", write_artifact),
                                   out=options.get("out", print))
        if args.command == "check-log":
            records = copy_frames.check_log(args.log)
            out = options.get("out", print)
            out(f"Verified {len(records)} records")
            # A probe's log holds thousands of chunk records: count each kind, and print each error.
            for kind, count in Counter(record["kind"] for record in records).items():
                out(f"{kind}: {count}")
            for record in records:
                if record["kind"] == "error":
                    out(f"error at {record.get('step')}: {record['message']}")
            return 0
        if args.command == "keyword-agreement":
            result = keyword_agreement(_json(args.record), quality_run.read_saved_run(args.production_run),
                                       options.get("client") or ReadOnlyDispatch())
            out = options.get("out", print)
            out(f"Keyword agreement: {result['matched']}/{result['queries']} ({result['share']:.1%})")
            out(f"Left out: {result['deleted']} deleted and {result['changed']} created or changed hits "
                f"(cutoff {result['cutoff']})")
            out(f"Queries without both answers: {result['failed_queries']}; "
                f"items without readable times: {result['unread_items']}")
            return 0
        return run_command(args, **options)
    except KeyboardInterrupt:
        print("copy_run: interrupted", file=sys.stderr)
        return 130
    except subprocess.CalledProcessError as exc:
        # Never print the command's input or environment, which can contain run data.
        tool = " ".join(exc.cmd[:2]) if exc.cmd[0] != "kubectl" else "kubectl"
        message = f"copy_run: {tool} failed (exit {exc.returncode})"
        if tool == "kubectl" and (line := _last_stderr_line(exc.stderr)):
            message += f": {line}"
        print(message, file=sys.stderr)
        return 1
    except (ValueError, OSError, KeyError, RuntimeError, URLError, DispatchRefused, copy_frames.FollowError,
            subprocess.TimeoutExpired) as exc:
        print(f"copy_run: {exc}", file=sys.stderr)
        return 1


def _interrupt(_signal, _frame):
    raise KeyboardInterrupt


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, _interrupt)
    raise SystemExit(main())
