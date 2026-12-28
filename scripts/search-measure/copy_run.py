#!/usr/bin/env python3
"""Estimate, start and follow a Dispatch search measurement Job."""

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
from functools import partial
from pathlib import Path, PurePosixPath
from time import sleep as _sleep
from urllib.error import URLError
from urllib.parse import quote

import copy_cache
import copy_coverage
import copy_frames
import copy_rates
import quality_judge
import quality_run
from copy_run_job import (FILE_PART, PUBLIC_STEPS, RESTORE_KINDS,
                          RESTORE_PARTS as WORKER_RESTORE_PARTS, SCRIPT_ENV_ROWS, SCRIPT_FILE_LIMIT,
                          SCRIPT_FILE_NAME, SET_PART, TABLES, file_part_prefix)
from copy_token import DEFAULT_PERIOD
from dispatch_read import SEARCH_QUALITY_VERSION, DispatchRefused, ReadOnlyDispatch
from quality_dispatch import ItemReads, SetArtifacts, read_seeded_items, require_issue, write_artifact
from quality_gate import aimed_classes, check_step_name, gate_scoring_set, resolve_leave_out, start_check
from quality_output import (TUNING_JUDGMENT_PREFIX, PublicOutput, choice, commit, fields, fingerprint, join, message,
                            model, phrase, position, token, tuning_judgment_line)
from quality_score import TOP, ScoreRefused
from quality_run import bounded_number
from quality_set import (CLASSES, HALF_CHOICES, REFERENCE_SET_ISSUE, Diagnostic, PrivateArgumentParser, SetRefused,
                         decode_worker_failure, format_diagnostic, item_key, select_half, with_diagnostics)

HERE = Path(__file__).resolve().parent
TREE = HERE.parents[1]
CONTAINER = "copy-run"
SET_PART_SIZE = 100_000
RESTORE_PARTS = ("download", "load", "keys", "rewrite", "indexes", "analyze")
WORKER_RECEIPT_KINDS = ("healthz", "coverage", "coverage_ready", "timing", "resources", "script", "cache",
                        "token", "seed_plan", "restored_coverage", "schema_migrations", "planted_orphan",
                        "server_failure", "probe_env", "probe_metadata", "versions", "omitted_migration",
                        "copy_ready", "probe_chunk", "keyword_hits", "search_indexes", "answers_indexed",
                        "restored_search_items", "search_fill", "retired_fills")
WORKER_NUMERICS = ("seconds", "at", "status", "schema_version", "memory_peak_bytes", "meminfo_peak_bytes",
                   "exit_status", "log_lines", "hits", "misses", "version")
LOG_KINDS = (*WORKER_RECEIPT_KINDS, "start", "error", "restore", "saved_run", "items", "bucket_objects")
LOG_STEPS = (*PUBLIC_STEPS, "cleanup", "start", *WORKER_RESTORE_PARTS)
ENVIRONMENT_LIMIT = 1_000_000
GATE_JUDGES = {"judge_model": "claude-opus-5-5", "second_judge": "kimi-k3.1-pro"}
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
DNS_LABEL = r"[a-z0-9](?:[-a-z0-9]*[a-z0-9])?"
ANNOTATION_PREFIX = re.compile(rf"{DNS_LABEL}(?:\.{DNS_LABEL})*")
ANNOTATION_NAME = re.compile(r"[a-z0-9](?:[-a-z0-9_.]{0,61}[a-z0-9])?")
_CLUSTER_NAME_URL = "http://metadata.google.internal/computeMetadata/v1/instance/attributes/cluster-name"


class Refused(ValueError):
    """The command cannot start or accept this run."""


class PublicRefused(Refused):
    def __init__(self, detail):
        super().__init__(PublicOutput().text(detail))
        self.detail = detail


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
        _object(value, field, required=rule["required"])
        for key, check in properties.items():
            _check_profile(value[key], check, f"{field}.{key}")


def _decode_profile(data):
    def unique_fields(pairs):
        fields = {}
        for key, value in pairs:
            if key in fields:
                raise Refused(f"duplicate profile key {key!r}")
            fields[key] = value
        return fields

    return _validate_profile(json.loads(data, object_pairs_hook=unique_fields))


def load_profile(path):
    return _decode_profile(Path(path).read_bytes())


def _validate_profile(profile):
    _check_profile(profile, _json(HERE / "copy_run_profile.schema.json"), "profile")
    key = profile["placement_annotation_key"]
    prefix, slash, name = key.rpartition("/")
    if not ANNOTATION_NAME.fullmatch(name) or (
            slash and (len(prefix) > 253 or not ANNOTATION_PREFIX.fullmatch(prefix))):
        raise Refused("profile.placement_annotation_key: expected a lowercase ASCII Kubernetes annotation key")
    if key == profile["session_title_annotation"]:
        raise Refused("profile.placement_annotation_key: must differ from profile.session_title_annotation")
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
        "rows", "mark", "production_model", "scripts", "cache_upstream"))
    build = {"rows": {}, "mark": False, "production_model": False, "scripts": [], **build}
    name, commit = build["name"], build["commit"]
    _string(name, "build.name")
    _check_commit(commit, f"{name}.commit")
    for field in ("mark", "production_model"):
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
    _object(options, field, required=required, optional=("issue", "main", "change", "steps", "baseline_commit"))
    options = {"issue": record_issue, "main": "main", "change": "change", "steps": {}, **options}
    for key in ("issue", "main", "change"):
        _string(options[key], f"{field}.{key}")
    if "baseline_commit" in options:
        commit = options["baseline_commit"]
        if not isinstance(commit, str) or not SHA.fullmatch(commit):
            raise Refused(f"{field}.baseline_commit: expected a 40-hex SHA")
        options["baseline_commit"] = commit.lower()
    _strings(options["aim"], f"{field}.aim")
    aimed_classes(options["aim"])
    if not isinstance(options["steps"], dict):
        raise Refused(f"{field}.steps: expected a map of step names to build names")
    for row, (step, build) in enumerate(options["steps"].items(), 1):
        try:
            check_step_name(step)
        except quality_run.RunRefused as exc:
            reason = "reserved step name" if step in ("main", "change") else "step name is not filename-safe"
            raise with_diagnostics(Refused(str(exc)), Diagnostic(f"{field}.steps", reason, row=row)) from None
        _string(build, f"{field}.steps row {row} build")
    return options


def load_spec(path, profile, *, env=None):
    return _parse_spec(_json(path), profile, env=env)


def _parse_spec(raw, profile, *, env=None):
    raw = expand(raw, profile, os.environ if env is None else env)
    _object(raw, "spec", required=("source", "record_issue"), optional=(
        "rates_issue", "set", "builds", "cache", "gateway_token", "test", "deadline_seconds", "probe",
        "gate", "dry_run", "models_under_test", *GATE_JUDGES))
    spec = {"rates_issue": None, "set": None, "builds": [], "cache": None, "gateway_token": None,
            "test": {}, "probe": None, "gate": None, "dry_run": None, **raw}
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
    names = [build["name"] for build in spec["builds"]]
    if len(set(names)) != len(names):
        raise Refused("builds: build names must be unique")
    if spec["set"] is not None:
        _object(spec["set"], "set", required=("issue",), optional=("version", "half"))
        if spec["set"].get("half", "all") not in HALF_CHOICES:
            raise PublicRefused(phrase("set.half: expected all or tuning"))
        if spec["set"].get("half") == "tuning":
            if spec["gate"] is not None or spec["dry_run"] is not None:
                raise PublicRefused(phrase("gate and dry_run require the whole set"))
            if any(field not in spec for field in GATE_JUDGES):
                raise PublicRefused(phrase("set.half tuning requires explicit judge_model and second_judge"))
        _string(spec["set"]["issue"], "set.issue")
        if spec["set"].get("version") is not None:
            _int(spec["set"]["version"], "set.version")
        models = spec.get("models_under_test", [])
        _strings(models, "models_under_test")
        try:
            quality_judge.parse_models_under_test(
                models, blind_gate=spec["gate"] is not None or spec["dry_run"] is not None)
        except (ScoreRefused, SetRefused, quality_run.RunRefused, DispatchRefused) as exc:
            raise Refused(format_diagnostic(exc)) from None
    elif "models_under_test" in raw:
        raise Refused("models_under_test requires a set")
    if spec["gate"] is not None:
        spec["gate"] = _comparison(spec["gate"], "gate", spec["record_issue"])
    if spec["dry_run"] is not None:
        gate_issue = spec["gate"]["issue"] if spec["gate"] else spec["record_issue"]
        spec["dry_run"] = _comparison(spec["dry_run"], "dry_run", gate_issue)
    for field in GATE_JUDGES:
        if field in spec:
            if spec["gate"] is None and spec["dry_run"] is None and (spec["set"] or {}).get("half") != "tuning":
                raise Refused(f"{field} requires a gate or dry_run, or set.half tuning")
            _string(spec[field], field)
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


    return _uses_gateway(spec) and not spec["test"].get("token_source")


def service_account(profile, spec):
    no_identity = profile["no_identity_service_account"]
    if no_identity == "default":
        raise Refused("profile.no_identity_service_account: cannot use the default account")
    evaluation = profile["service_account"]
    models = _uses_azure(spec) or _uses_metadata_token(spec) or spec["cache"] is not None or any(
        copy_rates.embedder_kind(build["rows"]) in ("vertex", "vertex-endpoint")
        for build in spec["builds"])
    if spec["source"]["kind"] == "export" or models:
        if evaluation in (no_identity, "default"):
            raise Refused("profile.service_account: cannot use the no-identity or default account "
                          "for an export or model-service run")
        return evaluation
    if no_identity == evaluation:
        raise Refused("profile.no_identity_service_account: must differ from profile.service_account")
    return no_identity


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
    baselines = {comparison["baseline_commit"] for field in ("gate", "dry_run")
                 if (comparison := spec[field]) is not None and "baseline_commit" in comparison}
    held = set()
    for build in builds:
        commit = build["commit"]
        if commit in held or not (build["scripts"] or commit in baselines):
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
    """Put production's builds first and keep every other vector set consecutive."""
    production, other = [], {}
    invalid = []
    for build in builds:
        try:
            key = copy_rates.vector_set(build["rows"])
        except ValueError:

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
        source["seed_commit"] = _resolve_commit(source["seed_commit"], main_commit, tool_commit)
    return {key: spec[key] for key in ("set", "record_issue", "cache", "gateway_token", "test", "probe")} | {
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


def strip_set(query_set, *, seeded, blind_gate=False):
    """Keep only the runner's inputs and, on seeded runs, the pooled item keys."""
    lines = [json.dumps({"meta": {"version": query_set.version}})]
    for number, query in enumerate(query_set.queries, 2):
        if query_set.version >= 3:
            token(query.id, "saved query id", "query_id")
        if blind_gate and query.filters.keys() - {"project"}:
            identifier = "<held-out>" if blind_gate and query.held_out else query.id
            problem = "the runner only accepts a project filter"
            raise with_diagnostics(Refused(f"query {identifier}: {problem}"),
                                   Diagnostic("frozen set", problem, row=number, query_id=query.id),
                                   blind=blind_gate, query_ids={query.id})
        try:
            quality_run.check_search_query(query.id, query.text, query.filters)
        except quality_run.RunRefused as error:
            if not blind_gate:
                raise Refused(str(error)) from None
            identifier = "<held-out>" if query.held_out else query.id
            problem = "the runner cannot replay the query's filters"
            raise with_diagnostics(Refused(f"query {identifier}: {problem}"),
                                   Diagnostic("frozen set", problem, row=number, query_id=query.id),
                                   blind=True, query_ids={query.id}) from None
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
            "labels": pod_labels,
            "annotations": annotations | {profile["placement_annotation_key"]: profile["cluster"]},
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


def estimate_run(spec, builds, tree, runner, client, *, blind_gate=False):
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
    restore = copy_rates.restore_seconds(artifacts) if artifacts else copy_rates.DEFAULT_RESTORE_SECONDS
    return copy_rates.estimate(builds, "copy" if kind == "export" else "seeded", items=items,
                               restore_seconds=restore if kind != "probe" else 0, test=spec["test"],
                               rates=lambda: copy_rates.read_rate_record(artifacts) if artifacts else None,
                               blind_gate=blind_gate)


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


def _last_stderr_line(stderr):
    if isinstance(stderr, str) and (stderr := stderr.strip()):
        return stderr.splitlines()[-1].strip()[:300]
    return ""


def _worker_diagnostic(record):
    mode, index = record.get("search_mode"), record.get("build_index")
    if mode in quality_run.MODES and type(index) is int and index > 0:
        return decode_worker_failure(record.get("search_failure"), source=f"build {index} {mode} search")
    return None


def run_job(profile, manifest, runner, *, manager_kubeconfig, out=print, started=lambda job: None,
            placed=lambda placement: None, sleep=_sleep, public=None):
    namespace = profile["namespace"]
    manager = ["kubectl", "--kubeconfig", manager_kubeconfig, "-n", namespace]
    payload = json.dumps(manifest)
    tmpdir = os.environ.get("TMPDIR")
    if not tmpdir:
        raise Refused("set TMPDIR before starting a Job")
    with tempfile.NamedTemporaryFile(prefix="copy-run-", suffix=".log", dir=tmpdir, delete=False) as log:
        raw_log = Path(log.name)
    if public is None:
        out(f"Raw log: {raw_log}")
    else:
        public.line(message("Raw log: {}", token(raw_log.name, "raw log", "raw_log")))
    job_stderr = {"stderr": subprocess.PIPE, "errors": "replace"} if public is not None else {}
    runner.run(manager + ["create", "--dry-run=server", "-f", "-"], input=payload, text=True, **job_stderr,
               stdout=subprocess.DEVNULL, check=True)
    created = runner.run(manager + ["create", "-f", "-", "-o", "jsonpath={.metadata.name} {.metadata.uid}"],
                         input=payload, text=True, stdout=subprocess.PIPE, check=True, **job_stderr).stdout.split()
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
                    if public is not None:
                        raise PublicRefused(message("Job {} could not be read after {} attempts",
                                                    fingerprint(job, "Job name"), failures)) from None
                    stderr = exc.stderr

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
                if public is not None:
                    raise PublicRefused(phrase("Job placement did not match the worker in the profile"))
                raise Refused(f"Job {job} was placed on {cluster}, not the profile's worker {profile['cluster']}")
            if placement is None:
                local_cluster = _local_cluster(runner.run)
                if cluster != local_cluster:
                    if public is not None:
                        raise PublicRefused(phrase("Job placement did not match this pod's worker"))
                    raise Refused(f"Job {job} was placed on {cluster}, not this pod's worker {local_cluster}")
                name = workload["metadata"]["name"]
                placement = {"workload": name, "cluster": cluster}
                if public is None:
                    out(f"Worker: {cluster} (Workload {name})")
                else:
                    public.line(message("Worker: {} (Workload {})", fingerprint(cluster, "worker"),
                                        fingerprint(name, "Workload name")))
                placed(placement)
        return placement is not None

    try:
        if len(created) != 2:
            raise Refused(f"kubectl create did not return a UID for Job {job}")
        uid = created[1]
        if public is None:
            out(f"Job: {job}")
        else:
            public.line(message("Job: {}", fingerprint(job, "Job name")))
        started(job)
        records = copy_frames.follow(namespace, job, CONTAINER,
                                     raw_log, profile["cloud_logging_project"], run=runner.run,
                                     popen=runner.popen, job_finished=job_finished, job_failure=job_failure,
                                     job_placed=job_placed, worker_cluster=profile["cluster"])
        if any(record["kind"] == "error" for record in records):
            if public is not None:
                errors = [row for row in records if row["kind"] == "error"]
                details = [detail.render() for row in errors if (detail := _worker_diagnostic(row)) is not None]
                details.append(message("copy job: {} worker error records. Please see raw log {}",
                                       len(errors), token(raw_log.name, "raw log", "raw_log")))
                raise PublicRefused(join(details, sep="\n"))
            details = []
            diagnostics = []
            for record in records:
                if record["kind"] == "error":
                    details.append(f"{record['step']}: {record['message']}")
                    if (diagnostic := _worker_diagnostic(record)) is not None:
                        diagnostics.append(diagnostic)
                elif record["kind"] == "server_failure":
                    details.append(f"{record['build']} at {record['step']}: "
                                   f"exit status {record['exit_status']}, {record['log_lines']} log lines")
            if diagnostics:
                diagnostics.append(Diagnostic("copy job", f"see raw log {raw_log.name}"))
            error = Refused(f"Job {job} reported an error: {'; '.join(details)}; see {raw_log}")
            raise with_diagnostics(error, *diagnostics)
        return records
    finally:
        failed = sys.exc_info()[0] is not None
        try:
            delete_io = {"capture_output": True} if public is not None else {}
            runner.run(manager + ["delete", "job", job, "--ignore-not-found"], check=True, timeout=65, **delete_io)
        except (OSError, subprocess.SubprocessError):
            if public is not None:
                detail = message("could not delete Job {}", fingerprint(job, "Job name"))
                if not failed:
                    raise PublicRefused(detail) from None
                PublicOutput(lambda line: print(line, file=sys.stderr)).line(detail)
            else:
                detail = f"could not delete Job {job} in namespace {namespace}"
                if not failed:
                    raise Refused(detail) from None
                print(detail, file=sys.stderr)


def select_set(spec, builds, main_commit, read_dispatch):
    comparisons = [spec[field] for field in ("gate", "dry_run") if spec[field] is not None]
    selection = spec["set"]
    if selection is None:
        if comparisons:
            reason = "gate and dry_run require a set"
            raise with_diagnostics(Refused(reason), Diagnostic("comparison", reason))
        return None
    if not builds:
        reason = "a set requires at least one build"
        raise with_diagnostics(Refused(reason), Diagnostic("set", reason))
    if spec["gate"] is not None and selection["issue"] != REFERENCE_SET_ISSUE:
        reason = f"a gate run requires the newest frozen set on {REFERENCE_SET_ISSUE}"
        raise with_diagnostics(Refused(reason), Diagnostic("set", reason))
    by_name = {build["name"]: build for build in builds}
    for comparison in comparisons:
        roles = [("main", comparison["main"]), ("change", comparison["change"])]
        roles.extend(("steps", name) for name in comparison["steps"].values())
        for index, (role, name) in enumerate(roles):
            if name not in by_name:
                row = index - 1 if role == "steps" else None
                raise with_diagnostics(Refused(f"comparison names an unknown build: {name}"),
                                       Diagnostic(f"comparison.{role}", "unknown build", row=row))
        if len({name for _, name in roles}) != len(roles):
            reason = "main, change and steps must name distinct builds"
            raise with_diagnostics(Refused(reason), Diagnostic("comparison", reason))
        expected = comparison.get("baseline_commit", main_commit)
        if by_name[comparison["main"]]["commit"] != expected:
            source = "explicit baseline commit" if "baseline_commit" in comparison else "main commit"
            raise with_diagnostics(Refused(f"comparison build {comparison['main']} must serve the {source}"),
                                   Diagnostic("comparison.main", f"baseline build must serve the {source}"))
    artifacts = SetArtifacts(selection["issue"], client=read_dispatch())
    version = selection.get("version")

    query_set = artifacts.read(None if comparisons else version, blind_gate=bool(comparisons))
    if comparisons and version is not None and version != query_set.version:
        reason = f"gate or dry run requires the newest frozen set (version {query_set.version})"
        raise with_diagnostics(Refused(reason), Diagnostic("set", reason))
    blind_gate = bool(comparisons) and query_set.version >= 3
    query_set = select_half(query_set, selection.get("half", "all"))
    try:
        models_under_test = quality_judge.parse_models_under_test(spec["models_under_test"])
        judges = {field: spec[field] for field in GATE_JUDGES if field in spec}
        scoring_set = query_set
        if blind_gate:
            left_out, _ = resolve_leave_out(query_set, artifacts)
            scoring_set = gate_scoring_set(query_set, left_out)
            # INFRA-5540 RE7 chooses a judge from another family than the declared reranker.
            has_claude = any(quality_judge.model_family(model) == "anthropic" for model in models_under_test)
            expected = (GATE_JUDGES | {"judge_model": "openai/gpt-6.2-sol"}) if has_claude else GATE_JUDGES
            if judges != expected:
                models = " and ".join(f"{field}={model}" for field, model in expected.items())
                reason = f"set version {query_set.version} requires explicit {models}"
                raise with_diagnostics(ScoreRefused(reason), Diagnostic("judge preflight", reason))
        quality_judge.check_judging(
            scoring_set, artifacts, models_under_test=models_under_test,
            blind_gate=blind_gate, **judges)
    except Exception as exc:
        if not blind_gate and not isinstance(exc, (ScoreRefused, SetRefused, quality_run.RunRefused, DispatchRefused)):
            raise
        details = getattr(exc, "safe_diagnostics", (Diagnostic("judge preflight", "cannot validate judge settings"),))
        raise with_diagnostics(Refused(str(exc)), *details, blind=blind_gate,
                               query_ids={query.id for query in query_set.queries} if blind_gate else ()) from None
    return query_set


def _validated_timestamp(value):
    checked = token(value, "timestamp", "timestamp")
    _timestamp(checked)
    return checked


def _public_saved_header(meta, build, mode, query_set, index):
    header = fields(label=message("{}-{}", position("build", index, separator="-"),
                                  choice(mode, quality_run.MODES)),
                    mode=choice(mode, quality_run.MODES), set_version=query_set.version,
                    commit=commit(build["commit"], "build commit"))
    if type(limit := meta.get("limit")) is int and 1 <= limit <= 50:
        header.update(fields(limit=limit))
    pace = bounded_number(meta.get("pace_s"))
    if pace is not None and pace >= 0:
        header.update(fields(pace_s=pace))
    if meta.get("started_at") is not None:
        header.update(fields(started_at=_validated_timestamp(meta["started_at"])))
    if meta.get("ended_at") is not None:
        header.update(fields(ended_at=_validated_timestamp(meta["ended_at"])))
    if "program_version" in meta:
        header.update(fields(program_version=choice(meta["program_version"], (SEARCH_QUALITY_VERSION,),
                                                   "search quality program version")))
    return PublicOutput().record(header)


def _evaluation_result(row, rank):
    if type(row.get("rank")) is not int or row["rank"] != rank:
        raise PublicRefused(phrase("saved run results must be in rank order"))
    return quality_run.ranking_reference(row, framed=True) | {
        "rank": rank, "score": bounded_number(row.get("score"))}


def _evaluation_answer(answer):
    requests, results = answer.get("requests"), answer.get("results")
    if (not isinstance(requests, list) or not 1 <= len(requests) <= 2 or not isinstance(results, list)
            or any(not isinstance(row, dict) or "status" not in row for row in requests)
            or any(not isinstance(row, dict) for row in results)):
        raise PublicRefused(phrase("saved run contains invalid request or ranking records"))
    kept_requests = []
    for request in requests:
        status = request["status"]
        if status is not None and (type(status) is not int or not 100 <= status <= 599):
            raise PublicRefused(phrase("saved run contains an invalid HTTP status"))
        kept = {"status": status}
        if request.get("at") is not None:
            kept["at"] = _validated_timestamp(request["at"])
        for field in ("took_ms", "wall_ms"):
            if field in request:
                kept[field] = bounded_number(request[field])
        if (degraded := request.get("degraded")) is not None:
            kept["degraded"] = degraded if type(degraded) is bool else choice(
                degraded, quality_run.DEGRADED_REASONS, "saved degradation reason")
        kept_requests.append(kept)
    return {"id": token(answer["id"], "saved query id", "query_id"), "requests": kept_requests,
            "results": [_evaluation_result(row, rank) for rank, row in enumerate(results, 1)]}


def rebuild_saved_runs(records, builds, query_set, scratch, *, blind_gate=False):
    """Recover saved run files, refusing a missing mode or missing, duplicate or foreign query IDs."""
    expected = {(build["name"], mode): (build["slot"] if blind_gate else index, build)
                for index, build in enumerate(builds, 1)
                for mode in quality_run.MODES} if query_set is not None else {}
    query_ids = {query.id for query in query_set.queries} if query_set is not None else set()
    paths = {}
    for record in records:
        if record["kind"] != "saved_run":
            continue
        key = record["build"], record["mode"]
        if key not in expected or key in paths:
            if blind_gate:
                raise PublicRefused(phrase("unexpected or duplicate saved run"))
            raise Refused(f"unexpected or duplicate saved run: {key[0]} {key[1]}")
        index, build = expected[key]
        if blind_gate:
            label = message("{} {}", position("build", index), choice(key[1], quality_run.MODES))
        rows = record["lines"]
        if not rows or not isinstance(rows[0].get("saved_run"), dict):
            if blind_gate:
                raise PublicRefused(message("{}: missing saved run header", label))
            raise Refused(f"{key[0]} {key[1]}: missing saved run header")
        header, *answers = rows
        if len(answers) != len(query_ids) or {row.get("id") for row in answers} != query_ids:
            if blind_gate:
                raise PublicRefused(message("{}: saved run must answer all {} set queries", label, len(query_ids)))
            raise Refused(f"{key[0]} {key[1]}: saved run must answer all {len(query_ids)} set queries")
        meta = header["saved_run"]
        if (meta.get("mode") != key[1] or meta.get("set_version") != query_set.version
                or meta.get("commit") != build["commit"]):
            if blind_gate:
                raise PublicRefused(message("{}: saved run mode, set version or commit does not match the plan", label))
            raise Refused(f"{key[0]} {key[1]}: saved run mode, set version or commit does not match the plan")
        path = scratch / f"build-{index}-{key[1]}.jsonl.gz"
        if blind_gate or query_set.version >= 3:
            meta = _public_saved_header(meta, build, key[1], query_set, index)
            answers = [_evaluation_answer(answer) for answer in answers]
        quality_run.write_saved_run(path, meta, answers)
        if blind_gate:
            quality_run.read_saved_run(path, blind_gate=True)
        paths[key] = path
    for name, mode in expected.keys() - paths.keys():
        if blind_gate:
            raise PublicRefused(message("missing saved run: {} {}", token(name, "build", "build"),
                                        choice(mode, quality_run.MODES)))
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


def _copy_tuning_judgments(lines, tuning_ids):
    judgments = []
    for line in lines:
        if not line.startswith(TUNING_JUDGMENT_PREFIX):
            continue
        try:
            row = json.loads(line.removeprefix(TUNING_JUDGMENT_PREFIX))
            checked = tuning_judgment_line(**row)
        except (TypeError, ValueError, RecursionError):
            raise PublicRefused(phrase("invalid tuning judgment from scorer")) from None
        if row["query_id"] not in tuning_ids:
            raise PublicRefused(phrase("scorer judgment does not name a tuning query"))
        judgments.append(checked)
    return judgments


def _score(argv, runner, out, *, public=None, tuning_ids=()):
    private_io = {"stderr": subprocess.PIPE, "errors": "replace"} if public is not None else {}
    if public is not None:
        argv = [argv[0], "--copy-tuning-judgments", *argv[1:]]
    result = runner.run([sys.executable, str(HERE / "score_set.py"), *argv],
                        stdout=subprocess.PIPE, text=True, **private_io)
    stdout = (result.stdout or "").rstrip()
    lines = stdout.splitlines()
    verdict = "Dry run" if "--dry-run" in argv else "Gate"
    failed = result.returncode == 1 and lines[-1:] == [f"{verdict} verdict: fail"]
    passed = result.returncode == 0 and lines[-1:] == [f"{verdict} verdict: pass"]
    if argv[0] == "gate" and result.returncode == 0 and not passed:
        raise PublicRefused(phrase("score_set.py completed without its terminal verdict"))
    if public is not None:
        if passed or failed:
            for judgment in _copy_tuning_judgments(lines, tuning_ids):
                public.line(judgment)
            public.line(message("{} verdict: {}", choice(verdict, ("Dry run", "Gate")),
                                phrase("fail") if failed else phrase("pass")))
            return result.returncode
        raise PublicRefused(message("score_set.py gate failed (exit {})", result.returncode))
    if stdout:
        out(stdout)
    if result.returncode == 0:
        return 0


    if argv[0] == "gate" and failed:
        return 1
    raise Refused(f"score_set.py {argv[0]} failed (exit {result.returncode})")


def _score_runs(spec, builds, query_set, paths, items, runner, out, *, public=None):
    if not paths:
        return 0
    tuning_ids = {query.id for query in query_set.queries if not query.held_out} if public is not None else ()
    by_name = {build["name"]: build for build in builds}
    shared = ["--set-issue", spec["set"]["issue"]]
    for model in spec["models_under_test"]:
        shared += ["--model-under-test", model]
    for field in GATE_JUDGES:
        if field in spec:
            shared += [f"--{field.replace('_', '-')}", spec[field]]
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
        status = max(status, _score(argv, runner, out, public=public, tuning_ids=tuning_ids))
    if spec["gate"] is None and spec["dry_run"] is None:
        for index, build in enumerate(builds, 1):
            name = build["name"]
            out(f"Scores for {name}:")
            argv = ["score", *shared, "--no-save", "--set-version", str(query_set.version)]
            if query_set.half == "tuning":
                argv += ["--half", "tuning"]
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


def bucket_report(records, prefix, *, blind_gate=False):
    inventories = {row["phase"]: row["objects"] for row in records if row["kind"] == "bucket_objects"}
    report = {"inventories": inventories, "unexpected": None}
    if "start" not in inventories or "end" not in inventories:
        return report
    prefix = prefix.rstrip("/") + "/"
    export = re.compile(re.escape(prefix) + r"(\d{4}-\d{2}-\d{2})/([a-z_]+)\.sql\.gz")

    def scheduled(row):
        if blind_gate:
            if type(row.get("scheduled")) is not bool:
                raise PublicRefused(phrase("bucket inventory lacks its scheduled export classification"))
            return row["scheduled"]
        match = export.fullmatch(row["name"])
        if not match or match[2] not in TABLES:
            return False
        created = _timestamp(row["timeCreated"])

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


def record_restore_time(spec, record, scratch, publish, *, public=None):
    if spec["source"]["kind"] != "export" or spec["source"].get("list_only"):
        return
    restore = record["restore"]
    totals = [row["seconds"] for row in record.get("copy_ready", ())]
    parts = {row["part"]: row["seconds"] for row in restore
             if row["kind"] == "timing" and row["status"] == 0}
    required = RESTORE_PARTS
    if len(totals) != 1 or not record["export_night"] or not all(part in parts for part in required):
        raise Refused("copy restore report lacks its selected night or restore timings")
    if public is not None:
        if totals[0] is None or any(parts[part] is None for part in required):
            raise PublicRefused(phrase("copy restore report has invalid timings"))
        value = fields(version=1, restore_seconds=totals[0],
                       parts={choice(part, required, "restore part"): parts[part] for part in required},
                       export_night=record["export_night"], job=record["job"], tool_commit=record["tool_commit"],
                       measured_at=record["finished_at"])
        _write_json(publish, _issue(spec["rates_issue"]), phrase("copy-run-times.json"), public.record(value), scratch)
        return
    value = {"version": 1, "restore_seconds": totals[0], "parts": {part: parts[part] for part in required},
             "export_night": record["export_night"], "job": record["job"], "tool_commit": record["tool_commit"],
             "measured_at": record["finished_at"]}
    _write_json(publish, spec["rates_issue"], "copy-run-times.json", value, scratch)


def _keyword_control(build, saved):
    return {"build": build, "set_version": saved.header["set_version"], "queries": [
        {"id": line["id"], "answered": quality_run.standing_request(line) is not None,
         "results": [{field: row.get(field) for field in ("kind", "id", "block_id")} |
                     ({"block_sha256": row["block_sha256"]} if "block_sha256" in row else {})
                     for row in line["results"][:TOP]]}
        for line in saved.lines]}


def _run_record(spec, plan, estimate, profile_source, manifest, job, records, paths, *, placement):
    builds = {build["name"]: {key: build[key] for key in (
        "commit", "rows", "mark", "production_model", "identity", "sentinel_identity", "vector_set")}
        for build in plan["builds"]}
    restore = [row["report"] for row in records if row["kind"] == "restore"]
    night = next((row["night"] for row in restore if row["kind"] == "night" and row["status"] == "selected"), None)
    record = {"version": 1, "job": job, "placement": placement, "manifest": _record_manifest(manifest, job),
              "profile": profile_source, "source": spec["source"]["kind"], "estimate": asdict(estimate),
              "tool_commit": plan["tool_commit"], "main_commit": plan["main_commit"], "finished_at": quality_run._now(),
              "set": plan["set"], "gate": spec["gate"], "dry_run": spec["dry_run"], "builds": builds,
              "restore": restore, "export_night": night,
              "bucket": bucket_report(records, plan["profile"]["export_prefix"])}
    record.update((field, spec[field]) for field in GATE_JUDGES if field in spec)
    record["script_files"] = [
        {"build": build["name"], "script": script["path"], "variable": name,
         "size": entry["size"], "sha256": entry["sha256"]}
        for build in plan["builds"] for script in build["scripts"]
        for name, entry in script.get("files", {}).items()
    ]
    kinds = {"healthz", "coverage", "coverage_ready", "timing", "resources", "script", "cache", "token",
             "seed_plan", "restored_coverage", "schema_migrations", "planted_orphan", "server_failure",
             "probe_env", "probe_metadata", "versions", "omitted_migration", "copy_ready", "keyword_hits",
             "search_indexes", "answers_indexed", "restored_search_items", "search_fill", "retired_fills"}
    for row in records:
        kind = row["kind"]
        if kind == "probe_chunk":
            record.setdefault(kind, []).append({"kind": kind, "length": len(base64.b64decode(row["data"]))})
        if kind in kinds:
            target = builds[row["build"]] if row.get("build") in builds else record
            target.setdefault(kind, []).append(row)
    if spec["source"]["kind"] == "export" and paths:
        main = plan["main_build"]
        if main is not None and plan.get("require_keyword_hits", True):
            saved = quality_run.read_saved_run(paths[main, "keywords_only"])
            record["keyword_control"] = _keyword_control(main, saved)
    return record


def _issue(value):
    return token(value, "issue key", "issue")


def _public_comparison(comparison):
    if comparison is None:
        return None
    result = fields(issue=_issue(comparison["issue"]), aim=[choice(name, CLASSES) for name in comparison["aim"]],
                    main=token(comparison["main"], "baseline build", "build"),
                    change=token(comparison["change"], "change build", "build"),
                    steps={token(step, "comparison step", "step"): token(build, "step build", "build")
                           for step, build in comparison["steps"].items()})
    if "baseline_commit" in comparison:
        result.update(fields(baseline_commit=commit(comparison["baseline_commit"], "baseline commit")))
    return result


def _public_manifest(manifest, job):
    spec = manifest["spec"]
    template = spec["template"]
    pod = template["spec"]
    container, = pod["containers"]
    annotations = template["metadata"]["annotations"]
    placement_keys = annotations.keys() - manifest["metadata"]["annotations"].keys()
    if len(placement_keys) != 1:
        raise PublicRefused(phrase("expected one pod-only placement annotation"))
    placement = fingerprint(annotations[placement_keys.pop()], "requested worker")
    public_container = fields(name=phrase("copy-run"), image=fingerprint(container["image"]),
                              environment_parts=len(container["env"]), volumes=len(pod["volumes"]))
    public_pod = fields(automountServiceAccountToken=pod["automountServiceAccountToken"],
                        serviceAccountName=fingerprint(pod["serviceAccountName"]),
                        runtimeClassName=fingerprint(pod["runtimeClassName"]),
                        nodeSelector=fingerprint(pod["nodeSelector"]), containers=[public_container])
    public_template = fields(metadata=fields(annotations=fields(requested_worker=placement)), spec=public_pod)
    return fields(fingerprint=fingerprint(manifest, "Job manifest"),
                  metadata=fields(name=job, namespace=fingerprint(manifest["metadata"]["namespace"])),
                  spec=fields(activeDeadlineSeconds=spec["activeDeadlineSeconds"], backoffLimit=spec["backoffLimit"],
                              template=public_template))


def _public_settings(rows):
    switches = ("DISPATCH_DEV_EMBEDDER", "DISPATCH_DEV_SIGNIN", "DISPATCH_TEST_HOOKS")
    flags = {choice(key, switches): rows[key] == "1" for key in switches if rows.get(key) in ("0", "1")}
    return fields(count=len(rows), fingerprint=fingerprint(rows, "build environment settings"), switches=flags)


def _public_restore(report):
    kinds = RESTORE_KINDS
    kind = report.get("kind")
    value = fields(kind=choice(kind, kinds) if kind in kinds else phrase("other"),
                   fingerprint=fingerprint(report, "restore record"))
    if kind == "night":
        state = report.get("status")
        night = report["night"]
        value.update(fields(night=phrase("local") if night == "local" else token(night, "export night", "date"),
                            status=choice(state, ("selected", "partial"))
                            if state in ("selected", "partial") else phrase("other")))
    elif kind == "timing":
        part = report.get("part")
        value.update(fields(part=choice(part, WORKER_RESTORE_PARTS) if part in WORKER_RESTORE_PARTS else phrase("other"),
                            seconds=bounded_number(report.get("seconds")), status=bounded_number(report.get("status"))))
    elif kind == "restore_seconds":
        value.update(fields(seconds=bounded_number(report.get("seconds"))))
    for key in ("rows", "deleted"):
        if type(report.get(key)) is int:
            value[choice(key, ("rows", "deleted"))] = report[key]
    return value


def _public_counts(row, allowed):
    return {choice(key, allowed): row[key] for key in allowed if type(row.get(key)) is int and row[key] >= 0}


def _public_worker_record(row, kind, build):
    value = fields(kind=kind, fingerprint=fingerprint(row, "worker record"))
    for key in WORKER_NUMERICS:
        if (number := bounded_number(row.get(key))) is not None:
            value[choice(key, WORKER_NUMERICS)] = number
    if build is not None:
        value.update(fields(build=build))
    if kind == "healthz":
        value.update(fields(commit=commit(row["commit"], "health check build commit"),
                            answered_commit=commit(row["answered_commit"], "health check response commit")
                            if row.get("answered_commit") is not None else None))
    if kind == "timing" or kind == "resources":
        step = row.get("step")
        value.update(fields(step=choice(step, LOG_STEPS) if step in LOG_STEPS else fingerprint(step, "worker step")))
        if kind == "timing" and row.get("status") in ("ok", "failed"):
            value.update(fields(status=choice(row["status"], ("ok", "failed"))))
        if kind == "resources" and isinstance(disk := row.get("df"), dict):
            value.update(fields(df=_public_counts(disk, ("total_kib", "used_kib", "available_kib", "used_percent"))))
    if kind == "coverage":
        if row.get("phase") in ("before", "after"):
            value.update(fields(phase=choice(row["phase"], ("before", "after"))))
        if type(row.get("identity_matches")) is bool:
            value.update(fields(identity_matches=row["identity_matches"]))
        if isinstance(total := row.get("total"), dict):
            value.update(fields(total=_public_counts(total, copy_coverage.COUNT_FIELDS)))
        if isinstance(kinds := row.get("kinds"), dict):
            value.update(fields(kinds={choice(key, copy_coverage.KINDS): _public_counts(kinds[key],
                                                                                      copy_coverage.COUNT_FIELDS)
                                       for key in copy_coverage.KINDS if isinstance(kinds.get(key), dict)}))
    if kind == "schema_migrations":
        if row.get("phase") in ("booted", "restored"):
            value.update(fields(phase=choice(row["phase"], ("booted", "restored"))))
        if isinstance(versions := row.get("versions"), list) and all(type(version) is int for version in versions):
            value.update(fields(versions=versions))
    if kind == "retired_fills":
        value.update(_public_counts(row, ("first", "last")))
    elif kind == "search_fill":
        value.update(_public_counts(row, ("rows", "generation")))
        if type(row.get("done")) is bool:
            value.update(fields(done=row["done"]))
        if row.get("completed_at") is not None:
            value.update(fields(completed_at=_validated_timestamp(row["completed_at"])))
    elif kind == "restored_search_items":
        value.update(fields(items=_public_counts(row["items"], quality_run.ITEM_KINDS),
                            sources=_public_counts(row["sources"], quality_run.ITEM_KINDS)))
    elif kind == "search_indexes":
        degraded = row.get("degraded")
        if degraded in (*quality_run.DEGRADED_REASONS, "unknown"):
            value.update(fields(degraded=choice(degraded, (*quality_run.DEGRADED_REASONS, "unknown"))))
    elif kind == "answers_indexed":
        value.update(_public_counts(row, ("runs", "indexes_building_answers")))
    elif kind == "keyword_hits":
        value.update(_public_counts(row, ("runs", "queries_with_hits")))
        if row.get("main_build") is not None:
            value.update(fields(main_build=token(row["main_build"], "baseline build", "build"),
                                build_commit=commit(row["build_commit"], "baseline commit")))
    return value


def _public_run_record(spec, plan, estimate, profile_source, manifest, job, records, paths, *, placement):
    job = fingerprint(job, "Job name")
    profile = (fields(path=fingerprint(profile_source["path"], "profile path"),
                      sha256=token(profile_source["sha256"], "profile digest", "sha256")) if "path" in profile_source
               else fields(issue=_issue(profile_source["issue"]), artifact=fingerprint(profile_source["artifact"]),
                           version=profile_source["version"]))
    placement_record = (fields(workload=fingerprint(placement["workload"]), cluster=fingerprint(placement["cluster"]),
                               matches_profile=True, matches_local_worker=True) if placement is not None else None)
    reports = [row["report"] for row in records if row["kind"] == "restore"]
    restore = [_public_restore(report) for report in reports]
    night = next((row["night"] for row in restore if row["kind"] == "night" and row["status"] == "selected"), None)
    bucket = bucket_report(records, plan["profile"]["export_prefix"], blind_gate=True)
    inventories = bucket["inventories"]
    bucket_summary = fields(inventories={choice(phase, ("start", "end")): fields(count=len(inventories[phase]),
                                                                                fingerprint=fingerprint(inventories[phase]))
                                         for phase in ("start", "end") if phase in inventories},
                            unexpected=len(bucket["unexpected"]) if bucket["unexpected"] is not None else None)
    builds = {}
    script_files = []
    for build in sorted(plan["builds"], key=lambda item: item["slot"]):
        name = position("build", build["slot"])
        answers = {choice(mode, quality_run.MODES): token(_answer_artifact(plan, paths[name, mode]),
                                                         "answer artifact", "artifact")
                   for mode in quality_run.MODES}
        builds[name] = fields(commit=commit(build["commit"], "build commit"), mark=build["mark"],
                              production_model=build["production_model"], rows=_public_settings(build["rows"]),
                              identity=copy_rates.public_identity(build["identity"]),
                              vector_set=copy_rates.public_vector_set(build["vector_set"]),
                              sentinel_identity=fingerprint(build["sentinel_identity"]) if build["mark"] else None,
                              answers=answers)
        script_files.extend(fields(build=name, script=fingerprint(script["path"]), variable=fingerprint(variable),
                                   size=entry["size"], sha256=token(entry["sha256"], "script file digest", "sha256"))
                            for script in build["scripts"] for variable, entry in script.get("files", {}).items())
    record = fields(version=1, job=job, placement=placement_record, manifest=_public_manifest(manifest, job),
                    profile=profile, source=choice(spec["source"]["kind"], ("export", "seeded")),
                    estimate=copy_rates.public_estimate(estimate, plan["builds"]),
                    tool_commit=commit(plan["tool_commit"], "tool commit"), main_commit=commit(plan["main_commit"]),
                    finished_at=_validated_timestamp(quality_run._now()), export_night=night,
                    set=fields(issue=_issue(plan["set"]["issue"]), version=plan["set"]["version"]),
                    gate=_public_comparison(spec["gate"]), dry_run=_public_comparison(spec["dry_run"]),
                    builds=builds, restore=restore, bucket=bucket_summary, script_files=script_files,
                    judge_model=model(spec["judge_model"]), second_judge=model(spec["second_judge"], "--second-judge"))
    for row in records:
        if row["kind"] not in WORKER_RECEIPT_KINDS:
            continue
        kind = choice(row["kind"], WORKER_RECEIPT_KINDS)
        name = row.get("build")
        build = token(name, "worker build", "build") if name in builds else None
        target = builds[build] if build is not None else record
        target.setdefault(kind, []).append(_public_worker_record(row, kind, build))
    if spec["source"]["kind"] == "export":
        main = (spec["gate"] or spec["dry_run"])["main"]
        saved = quality_run.read_saved_run(paths[main, "keywords_only"])
        evidence = _keyword_evidence_sha256(night, _keyword_control(main, saved), reports)
        record.update(fields(keyword_control=fields(build=token(main, "baseline build", "build"),
                                                    set_version=saved.header["set_version"], queries=len(saved.lines),
                                                    answered=sum(quality_run.standing_request(line) is not None
                                                                 for line in saved.lines),
                                                    evidence_sha256=token(evidence, "keyword evidence digest", "sha256"))))
    return record


def _answer_artifact(plan, path):
    return f"answers-{plan['run_id']}-{path.name}"


def _finish_run(spec, plan, estimate, profile_source, manifest, job, records, query_set, runner, publish, out, *,
                placement, public=None):
    with tempfile.TemporaryDirectory(prefix="copy-run-scoring-", dir=os.environ["TMPDIR"]) as directory:
        scratch = Path(directory)
        paths = rebuild_saved_runs(records, plan["builds"], query_set, scratch, blind_gate=public is not None)
        items = write_seeded_items(records, scratch / "seeded-items.jsonl",
                                   seeded=query_set is not None and spec["source"]["kind"] == "seeded")
        name = f"copy-run-{plan['run_id']}.json"
        if public is not None:
            issue = _issue(spec["record_issue"])
            name = token(name, "run artifact", "artifact")
            record = _public_run_record(spec, plan, estimate, profile_source, manifest, job, records, paths,
                                        placement=placement)
            _write_json(publish, issue, name, public.record(record), scratch)
            public.line(message("Run record: {} / {}", issue, name))
        else:
            record = _run_record(spec, plan, estimate, profile_source, manifest, job, records, paths, placement=placement)
            for (build, mode), path in paths.items():
                record["builds"][build].setdefault("answers", {})[mode] = _answer_artifact(plan, path)
            _write_json(publish, spec["record_issue"], name, record, scratch)
            out(f"Run record: {spec['record_issue']} / {name}")
        record_restore_time(spec, record, scratch, publish, public=public)
        for path in paths.values():
            name = _answer_artifact(plan, path)
            if public is not None:
                name = token(name, "answer artifact", "artifact")
            publish(_issue(spec["set"]["issue"]) if public is not None else spec["set"]["issue"], name, path)
        return _score_runs(spec, plan["builds"], query_set, paths, items, runner, out, public=public)


_SEARCH_ROWS = {"issue": ("issues", "key"), "document": ("artifacts", "id"),
                "comment": ("comments", "id"), "message": ("messages", "id"), "ask": ("asks", "id")}
_SEARCH_BLOCKS = {"document_blocks": ("document", "artifact_id"),
                  "document_block_texts": ("document", "artifact_id"),
                  "comment_blocks": ("comment", "comment_id"),
                  "comment_block_texts": ("comment", "comment_id"),
                  "message_blocks": ("message", "message_id"),
                  "ask_blocks": ("ask", "ask_id"), "ask_block_texts": ("ask", "ask_id")}


def _deleted_hits(restore, *, required_keys=False):
    whole_tables = {table: (kind, column) for kind, (table, column) in _SEARCH_ROWS.items()}
    whole_tables["document_search"] = "document", "artifact_id"
    items, blocks = set(), set()
    for row in restore:
        if row["kind"] != "deleted":
            continue
        table = row["table"].removeprefix("public.")
        if table not in whole_tables and table not in _SEARCH_BLOCKS:
            continue
        if "row_key" not in row:
            if required_keys:
                raise PublicRefused(phrase("copy log lacks complete restore deletion references"))
            continue
        key = row["row_key"]
        if table in whole_tables:
            kind, column = whole_tables[table]
            items.add(item_key(kind, key[column]))
        elif table in _SEARCH_BLOCKS:
            kind, column = _SEARCH_BLOCKS[table]
            block = quality_run.block_reference(key)
            if not block:
                raise PublicRefused(phrase("missing restore deletion block reference"))
            blocks.add((item_key(kind, key[column]), block["block_sha256"]))
    return items, blocks


def _keyword_evidence_sha256(night, control, restore):
    items, blocks = _deleted_hits(restore, required_keys=True)
    evidence = [night, control, sorted(items), sorted(blocks)]
    return hashlib.sha256(json.dumps(evidence, sort_keys=True, separators=(",", ":")).encode()).hexdigest()


def _keyword_record_from_log(record, path):
    """Reconstruct the checked keyword comparison input in the trusted submitter."""
    summary = record.get("keyword_control") or {}
    if not summary.get("evidence_sha256"):
        raise PublicRefused(phrase("copy receipt has no keyword evidence digest"))
    try:
        descriptor = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(descriptor, encoding="utf-8", errors="replace", newline="\n") as stream:
            info = os.fstat(stream.fileno())
            if not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o077:
                raise PublicRefused(phrase("copy log must be a private regular file owned by this user"))
            records = copy_frames.read_frames(stream)
        if any(row["kind"] == "error" for row in records):
            raise PublicRefused(phrase("copy log records a failed Job"))
        build = summary["build"]
        [start] = [row for row in records if row["kind"] == "start"]
        run_id = token(start["run_id"], "copy log run ID", "run_id")
        baseline = record["builds"][build]
        expected = f"answers-{run_id}-{build.replace(' ', '-')}-keywords_only.jsonl.gz"
        if baseline["answers"]["keywords_only"] != expected:
            raise PublicRefused(phrase("copy log does not match the receipt's run ID"))
        [saved] = [row for row in records if row["kind"] == "saved_run" and row["mode"] == "keywords_only"
                   and row["build"] == build]
        first, *answers = saved["lines"]
        header = first["saved_run"]
        if (header["mode"], header["set_version"], header["commit"]) != (
                "keywords_only", summary["set_version"], baseline["commit"]):
            raise PublicRefused(phrase("copy log does not match the receipt's baseline run"))
        restore = [row["report"] for row in records if row["kind"] == "restore"]
        [night] = [row["night"] for row in restore if row["kind"] == "night" and row["status"] == "selected"]
        control = _keyword_control(build, quality_run.SavedRun(header, [_evaluation_answer(row) for row in answers]))
        digest = _keyword_evidence_sha256(night, control, restore)
    except PublicRefused:
        raise
    except (OSError, TypeError, ValueError, KeyError, AttributeError, RecursionError):
        raise PublicRefused(phrase("invalid private keyword evidence")) from None
    if night != record["export_night"] or digest != summary["evidence_sha256"]:
        raise PublicRefused(phrase("copy log does not match the receipt's keyword evidence"))
    return record | {"keyword_control": control, "restore": restore}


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
    if not isinstance(control.get("queries"), list):
        raise PublicRefused(phrase("keyword agreement on a projected receipt requires --copy-log"))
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
            block = quality_run.block_reference(hit).get("block_sha256")
            if key in deleted_items or (key, block) in deleted_blocks:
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
    return _decode_profile(data), source


def run_command(args, *, tree=TREE, runner=None, client=None, env=None, out=print, entry_path=None,
                publish=write_artifact):
    """Run one Job, then score and publish its verified records from this process."""
    args.blind_gate = True
    try:
        raw = _json(args.spec)
    except (ValueError, OSError) as error:
        raise with_diagnostics(Refused(str(error)), Diagnostic("--spec", "cannot read run specification")) from None
    # Keep ordinary non-comparison diagnostics after the spec's purpose is known.
    args.blind_gate = not isinstance(raw, dict) or any(raw.get(field) is not None for field in ("gate", "dry_run"))
    if not args.estimate:
        if args.manager_kubeconfig is None:
            reason = "--manager-kubeconfig is required to start a Job"
            raise with_diagnostics(Refused(reason), Diagnostic("run", reason))
        if not Path(args.manager_kubeconfig).is_file() or not os.access(args.manager_kubeconfig, os.R_OK):
            reason = "--manager-kubeconfig must name a readable file"
            raise with_diagnostics(Refused(reason), Diagnostic("run", reason))
    runner = Subprocesses() if runner is None else runner
    env = os.environ if env is None else env

    def read_dispatch():
        nonlocal client
        if client is None:
            client = ReadOnlyDispatch()
        return client

    profile, profile_source = _profile_input(args, read_dispatch)
    spec = _parse_spec(raw, profile, env=env)
    service_account(profile, spec)
    tool, main, builds = resolve_commits(spec, tree, runner)
    if args.blind_gate:
        builds = [build | {"slot": slot} for slot, build in enumerate(builds, 1)]
    builds = order_builds(builds, main)

    try:
        require_issue(read_dispatch(), spec["record_issue"])
        if spec["rates_issue"] is not None:
            require_issue(read_dispatch(), spec["rates_issue"])
    except (SetRefused, DispatchRefused) as exc:
        raise Refused(str(exc)) from None

    estimate = estimate_run(spec, builds, tree, runner, read_dispatch, blind_gate=args.blind_gate)
    if args.blind_gate:
        PublicOutput(out).line(copy_rates.format_public_estimate(estimate, builds))
    else:
        out(copy_rates.format_estimate(estimate))
    if estimate.answer == "refused":
        return 1
    if args.estimate:
        return 0
    if spec["gate"] is not None:
        start_check(spec["gate"]["issue"], spec["gate"]["aim"], out=out)
    session = args.session or env.get("PI_SESSION_ID") or env.get("DISPATCH_SESSION_ID")
    if not session:
        raise Refused("set --session, PI_SESSION_ID or DISPATCH_SESSION_ID before starting a Job")
    query_set = select_set(spec, builds, main, read_dispatch)
    environment = []
    blind_gate = (query_set is not None and query_set.version >= 3
                  and (spec["gate"] is not None or spec["dry_run"] is not None))
    args.blind_gate = blind_gate
    public = PublicOutput(out) if blind_gate else None
    if blind_gate:
        labels = {build["name"]: position("build", build["slot"]) for build in builds}
        for field in ("gate", "dry_run"):
            if (comparison := spec[field]) is not None:
                comparison["main"] = labels[comparison["main"]]
                comparison["change"] = labels[comparison["change"]]
                comparison["steps"] = {position("step", row, separator="-"): labels[build]
                                       for row, build in enumerate(comparison["steps"].values(), 1)}
        builds = [build | {"name": labels[build["name"]]} for build in builds]
        if publish is write_artifact:
            publish = partial(write_artifact, quiet=True)
    else:
        for build in builds:
            build.pop("slot", None)
    if query_set is not None:
        spec["set"]["version"] = query_set.version
        environment = environment_parts(strip_set(
            query_set, seeded=spec["source"]["kind"] == "seeded", blind_gate=blind_gate))
    plan = build_run_plan(profile, spec, pack_script_files(builds, environment), estimate,
                          tool_commit=tool, main_commit=main,
                          session_id=session, run_id=uuid.uuid4().hex)
    if query_set is not None and spec["source"]["kind"] == "export":
        plan["require_keyword_hits"] = blind_gate or any(
            set(query.filters.get("kinds") or ()) != {"issue"} for query in query_set.queries)
    if blind_gate:
        plan["blind_gate"] = True
    entry = Path(entry_path or HERE / "copy_run_entry.sh").read_text(encoding="utf-8")
    manifest = build_manifest(profile, spec, plan, estimate, environment=environment, entry_script=entry,
                              title=args.title or "Dispatch search copy run")
    jobs = []
    placement = None

    def remember_placement(observed):
        nonlocal placement
        placement = observed

    records = run_job(profile, manifest, runner, manager_kubeconfig=args.manager_kubeconfig,
                      out=out, started=jobs.append, placed=remember_placement, public=public)
    return _finish_run(spec, plan, estimate, profile_source, manifest, jobs[0], records,
                       query_set, runner, publish, out, placement=placement, public=public)


def main(argv=None, **options):
    argv = sys.argv[1:] if argv is None else argv
    parser = PrivateArgumentParser(description=__doc__, private_errors=True)
    parser.set_defaults(blind_gate=True)
    commands = parser.add_subparsers(dest="command", required=True)
    run = commands.add_parser(
        "run", help="estimate or start a copy run",
        private_errors=True,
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
    check = commands.add_parser("check-log", help="verify a raw log's frames", private_errors=True)
    check.add_argument("--log", required=True)
    keywords = commands.add_parser("keyword-agreement", help="compare copy and production keyword-only top 10",
                                   private_errors=True)
    keywords.add_argument("--record", type=Path, required=True)
    keywords.add_argument("--copy-log", type=Path, help="read protected evidence from this run's private log")
    keywords.add_argument("--production-run", type=Path, required=True)
    args = parser.parse_args(argv)
    public = PublicOutput(options.get("out", print))
    errors = PublicOutput(lambda line: print(line, file=sys.stderr))
    try:
        if args.command == "check-log":
            try:
                records = copy_frames.check_log(args.log)
            except copy_frames.FrameError as exc:
                raise PublicRefused(message("invalid saved log at line {}", exc.line_number)) from None
            public.line(message("Verified {} records", len(records)))
            counts = Counter(row["kind"] if row["kind"] in LOG_KINDS else "other" for row in records)
            for kind, count in counts.items():
                public.line(message("{}: {}", choice(kind, (*LOG_KINDS, "other")), count))
            for record in records:
                if record["kind"] != "error":
                    continue
                if (diagnostic := _worker_diagnostic(record)) is not None:
                    public.line(diagnostic.render())
                elif record.get("step") in LOG_STEPS:
                    public.line(message("Worker error at {}", choice(record["step"], LOG_STEPS)))
            return 0
        if args.command == "keyword-agreement":
            record = _json(args.record)
            if args.copy_log is not None:
                record = _keyword_record_from_log(record, args.copy_log)
            result = keyword_agreement(record, quality_run.read_saved_run(args.production_run, blind_gate=True),
                                       options.get("client") or ReadOnlyDispatch())
            public.line(message("Keyword agreement: {}/{} ({:.1%})", result["matched"], result["queries"],
                                result["share"]))
            public.line(message("Left out: {} deleted and {} created or changed hits (cutoff {})",
                                result["deleted"], result["changed"], _validated_timestamp(result["cutoff"])))
            public.line(message("Queries without both answers: {}; items without readable times: {}",
                                result["failed_queries"], result["unread_items"]))
            if args.copy_log is not None and result["matched"] * 10 < result["queries"] * 9:
                return 1
            return 0
        return run_command(args, **options)
    except KeyboardInterrupt:
        errors.line(phrase("copy_run: interrupted"))
        return 130
    except PublicRefused as exc:
        errors.line(message("copy_run: {}", exc.detail))
        return 1
    except Exception as exc:
        blind_gate = getattr(args, "blind_gate", False)
        if blind_gate or getattr(exc, "blind_diagnostic", False):
            errors.line(message("copy_run: {}", format_diagnostic(exc, blind=blind_gate, source="copy comparison")))
            return 1
        if isinstance(exc, subprocess.CalledProcessError):
            tool = " ".join(exc.cmd[:2]) if exc.cmd[0] != "kubectl" else "kubectl"
            detail = f"copy_run: {tool} failed (exit {exc.returncode})"
            if tool == "kubectl" and (line := _last_stderr_line(exc.stderr)):
                detail += f": {line}"
            print(detail, file=sys.stderr)
            return 1
        if isinstance(exc, (ValueError, OSError, KeyError, RuntimeError, URLError, DispatchRefused,
                            copy_frames.FollowError, subprocess.TimeoutExpired)):
            print(f"copy_run: {format_diagnostic(exc)}", file=sys.stderr)
            return 1
        raise


def _interrupt(_signal, _frame):
    raise KeyboardInterrupt


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, _interrupt)
    raise SystemExit(main())
