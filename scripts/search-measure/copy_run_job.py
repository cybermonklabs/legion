#!/usr/bin/env python3
"""Run inside the builds Job and write only CRF1 frames to the container log.

The Job restores the export with corpus-copy.sh as the evaluation account.

Guarded frames carry public measurements and positional build names. The
saved_run lines carry private query IDs, request measurements, and ranked item
references for scoring. The items payload carries private passages for seeded
scoring. Public diagnostics never use either payload as display text.
"""

import base64
import fcntl
import gzip
import hashlib
import io
import json
import math
import os
import platform
import re
import select
import secrets
import shutil
import signal
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import zlib
from collections import deque
from contextlib import closing, contextmanager, nullcontext
from datetime import date, datetime, time as clock_time, timezone
from http.client import HTTPConnection, HTTPException, HTTPSConnection
from pathlib import Path
from urllib.parse import quote, urlencode, urlsplit

import copy_cache
import copy_coverage
import copy_token
import quality_run
import quality_score
from copy_frames import FrameWriter, start_heartbeat
from copy_rates import CACHE_PORT, DEADLINE_SECONDS, DEFAULT_AZURE_DEPLOYMENT
from dispatch_read import SEARCH_QUALITY_VERSION, ReadOnlyDispatch
from quality_dispatch import ItemReads, jsonl_object_lines
from quality_output import (OutputRefused, PublicOutput, choice, commit as output_commit, field_map, fields,
                            fingerprint, message, phrase, position, token)
from quality_set import decode_worker_diagnostic, decode_worker_failure, item_key, worker_failure_fields

SCRATCH = Path("/scratch")
PG_BIN = Path("/usr/lib/postgresql/18/bin")


COPY_RUN_PACKAGES = ("postgresql-18", "postgresql-18-pgvector")
CGROUP = Path("/sys/fs/cgroup")
TOOL_TREE = Path(__file__).resolve().parents[2]
PUBLIC_REPOSITORY = "https://github.com/cybermonklabs/legion.git"
PG_PORT = 55432
GATEWAY_FILE = Path("/run/copy-run-gateway/token")
# The degraded mark a search of the present carries while it reads around search indexes still
# being built (Dispatch's contracts.SearchDegradedIndexesBuilding).
INDEXES_BUILDING = "indexes_building"
SET_PART = "DISPATCH_EVAL_SET_PART_"
FILE_PART = "DISPATCH_EVAL_FILE_"
SCRIPT_FILE_LIMIT = 262_144
SCRIPT_FILE_NAME = re.compile(r"[A-Z][A-Z0-9_]*")
INHERITED_JOB_ENV = ("PATH", "LANG", "LC_ALL", "USER", "LOGNAME")
SCRIPT_ENV_ROWS = frozenset((*INHERITED_JOB_ENV, *"""
    HOME TMPDIR GOCACHE GOPATH GOTOOLCHAIN DATABASE_URL FIXTURE_DATABASE_URL
    DISPATCH_BENCH_DATABASE_URL DISPATCH_SIGNING_KEY COPY_RUN_URL COPY_RUN_TOKEN_FILE
    DISPATCH_TOKEN_FILE
""".split()))
PLACEHOLDER = re.compile(
    r"\{(url|database_url|token_file|binary|tree|main_tree|out|gateway_token_file|cache_endpoint|azure_token_file)\}")

RUN_REFUSAL = re.compile(
    rb"query [A-Za-z0-9._-]{1,64}: last try "
    rb"(?:[A-Za-z_][A-Za-z0-9_]*(?: [0-9]{3})?|HTTP status [0-9]{3})")
TABLE_LINES = tuple(line.split() for line in (TOOL_TREE / "packages/envoy/scripts/corpus-copy-tables.txt")
                    .read_text(encoding="ascii").splitlines())
TABLES = tuple(fields[0] for fields in TABLE_LINES)

OPTIONAL_TABLES = frozenset(fields[0] for fields in TABLE_LINES if fields[1:] == ["optional"])
MIGRATIONS_DIR = Path("packages/envoy/internal/dispatch/store/migrations")
MIGRATION_FILE = re.compile(r"([0-9]+)_.+\.up\.sql")
COVERAGE_COUNTS_MIGRATION = 20261124011834
RETIRED_FILL_CREATORS = (
    20261101182501, 20261109120100, 20261117100016, 20261124011834, 20261201082431,
    20261203101734, 20261204124952, 20261205103102, 20261206010102, 20261206095644,
)
REWRITE_SQL = r"""
BEGIN;
SET LOCAL session_replication_role = replica;
SET LOCAL maintenance_work_mem = '20GB';
CREATE TEMP TABLE copy_hnsw ON COMMIT DROP AS
SELECT i.indexrelid::regclass::text AS name, pg_get_indexdef(i.indexrelid) AS definition
FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_am a ON a.oid = c.relam
WHERE i.indrelid = 'public.embeddings'::regclass AND a.amname = 'hnsw';
SELECT 'DROP INDEX ' || name FROM copy_hnsw
\gexec
UPDATE public.embeddings SET model = :'identity'
WHERE embedding IS NOT NULL AND model IS DISTINCT FROM :'identity'
  AND (:'forced'::boolean OR model = (SELECT identity FROM public.embedder_active));
UPDATE public.embedder_active SET identity = :'identity';
TRUNCATE public.search_coverage_counts, public.search_coverage_deltas,
  public.search_coverage_issues;
SELECT definition FROM copy_hnsw
\gexec
COMMIT;
"""

RESTORED_COVERAGE_SQL = """
WITH items AS (
  SELECT e.embedding IS NOT NULL AND e.model = a.identity
      AND e.embedded_hash = encode(sha256(convert_to(t.body, 'UTF8')), 'hex') AS current
  FROM public.issues i
  CROSS JOIN LATERAL (SELECT issue_embedding_text(i.title, issue_embedding_spec(i.key))) t(body)
  LEFT JOIN public.embeddings e ON e.kind = 'issue' AND e.id = i.key
  LEFT JOIN public.embedder_active a ON true
  WHERE t.body ~ '[^[:space:]]'
  UNION ALL
  SELECT e.embedding IS NOT NULL AND e.model = a.identity AND e.embedded_hash = e.content_hash
  FROM public.embeddings e LEFT JOIN public.embedder_active a ON true
  WHERE e.kind IN ('document_block', 'comment_block', 'message_block', 'ask_part')
    AND e.text_snapshot ~ '[^[:space:]]'
)
SELECT json_build_object('items', count(*), 'current', count(*) FILTER (WHERE current),
                         'not_current', count(*) FILTER (WHERE current IS NOT TRUE))
FROM items;
"""
UNFINISHED_FILLS_SQL = """
select (select count(*) from session_titles_backfill)
     + (select count(*) from issue_sessions_fill)
     + case when exists (select from document_search_backfill where done) then 0 else 1 end
     + case when exists (select from embeddings_project_key_backfill where done) then 0 else 1 end
     + case when exists (select from search_items_fill where done) then 0 else 1 end
     + case when exists (select from issue_resolved_fill where done) then 0 else 1 end
     + case when exists (select from priority_members_fill where done) then 0 else 1 end
     + case when exists (select from priority_members_fields_fill where done) then 0 else 1 end
     + case when exists (select from priority_members_order_fill where done) then 0 else 1 end
     + case when exists (select from search_coverage_filled) then 0 else 1 end as unfinished;
"""
# Count the restored keyword rows beside their sources before any build boots. A document
# needs its project, document_search row and the version that row names (store.searchItemSources).
RESTORED_SEARCH_ITEMS_SQL = """
SELECT json_build_object(
  'items', (SELECT coalesce(json_object_agg(kind, n), '{}'::json)
            FROM (SELECT kind, count(*) AS n FROM public.search_items GROUP BY kind) k),
  'sources', json_build_object('issue', (SELECT count(*) FROM public.issues),
                               'document', (SELECT count(*) FROM public.artifacts a
                                            JOIN public.projects p ON p.key = a.project_key
                                            JOIN public.document_search d ON d.artifact_id = a.id
                                            JOIN public.artifact_versions v
                                              ON v.artifact_id = a.id AND v.number = d.number
                                            WHERE a.kind = 'doc'),
                               'comment', (SELECT count(*) FROM public.comments),
                               'message', (SELECT count(*) FROM public.messages),
                               'ask', (SELECT count(*) FROM public.asks)));
"""
TABLE_COUNTS_SQL = """
SELECT table_name, (xpath('/row/n/text()', query_to_xml(
         format('SELECT count(*) AS n FROM public.%I', table_name), false, true, '')))[1]::text
FROM information_schema.tables
WHERE table_schema = 'public' AND table_type = 'BASE TABLE'
ORDER BY table_name;
"""


class JobError(RuntimeError):
    """An operational failure. Guarded output takes its message from public_message."""

    def __init__(self, text="", *, public_message=None, public_fields=None):
        super().__init__(text or public_message or "")
        self.public_message = public_message
        self.public_fields = {} if public_fields is None else public_fields


PUBLIC_KINDS = (
    "answers_indexed", "bucket_objects", "cache", "copy_ready", "coverage", "coverage_ready", "error", "healthz",
    "items", "keyword_hits", "omitted_migration", "planted_orphan", "resources", "restore", "restored_coverage",
    "restored_search_items", "retired_fills", "saved_run", "schema_migrations", "script", "search_fill",
    "search_indexes", "seed_plan", "server_failure", "start", "timing", "token", "versions",
)
PUBLIC_FRAME_FIELDS = (
    "answered_commit", "at", "build", "build_index", "bun", "code", "commit", "counts_after", "counts_before",
    "current", "df", "document_requests", "error", "exit_status", "exp", "go", "id", "identity",
    "identity_matches", "items", "kinds", "log_bytes", "log_fingerprint", "log_lines", "meminfo_peak_bytes",
    "meminfo_peak_source", "memory_peak_bytes", "memory_peak_source", "message", "mode", "newest_embedded_at",
    "not_current", "objects", "outcome", "packages", "path", "pg_textsearch", "phase", "plan", "program",
    "python", "query_hits", "query_upstream", "report", "run_id", "schema_version", "search_failure",
    "search_mode", "seconds", "source", "status", "step", "table", "tool_commit", "total", "version", "versions",
    "build_commit", "completed_at", "degraded", "done", "first", "generation", "indexes_building_answers",
    "last", "main_build", "queries_with_hits", "rows", "runs", "sources",
)
PUBLIC_STEPS = (
    "boot", "bootstrap", "bucket-end", "bucket-start", "build", "bun-fetch", "bun-install", "bun-pin",
    "cache-start", "checkout", "clear-processes", "coverage-after", "coverage-before", "decode-set",
    "dump", "embedding-timestamp", "gateway-token", "healthz", "restore", "restored-coverage",
    "restored-search-items", "retired-fills", "rewrite", "run-plan", "schema-migrations", "script", "search",
    "search-indexes", "keyword-hits", "answers-indexed", "seed", "seed-plan", "seed-postgres",
    "seeded-items", "source", "stop",
)
ITEM_KINDS = quality_run.ITEM_KINDS


def public_frame(kind, **row):
    return PublicOutput().record(fields(kind=choice(kind, PUBLIC_KINDS, "frame kind"))
                                 | field_map(row, PUBLIC_FRAME_FIELDS))


def public_step(step):
    return choice(step, PUBLIC_STEPS, "worker step")


def public_resources(row):
    return fields(step=public_step(row["step"]), df=row["df"], memory_peak_bytes=row["memory_peak_bytes"],
                  memory_peak_source=phrase("cgroup"), meminfo_peak_bytes=row["meminfo_peak_bytes"],
                  meminfo_peak_source=phrase("/proc/meminfo: MemTotal - MemAvailable"))


def public_timestamp(value):
    stamp = datetime.fromisoformat(value)
    if stamp.tzinfo is None:
        raise OutputRefused("worker timestamp needs an offset")
    return token(stamp.isoformat(), "worker timestamp", "timestamp")


def public_run_id(value):
    try:
        return token(value, "run id", "run_id")
    except OutputRefused:
        return fingerprint(value, "run id")


def public_versions(row):
    version_keys = ("python", "bun", "pg_textsearch")
    result = field_map({
        key: phrase("skipped") if key == "pg_textsearch" and value == "skipped" else token(value, key, "version")
        for key in version_keys if (value := row.get(key)) is not None
    }, version_keys)
    if "go" in row:
        match = re.fullmatch(r"go version go([0-9]+\.[0-9]+(?:\.[0-9]+)?) linux/(amd64|arm64)", row["go"])
        go = (message("go version go{} linux/{}", token(match[1], "Go version", "version"),
                      choice(match[2], ("amd64", "arm64"), "Go architecture")) if match else fingerprint(row["go"]))
        result.update(fields(go=go))
    if "packages" in row:
        result.update(fields(packages=field_map({name: fingerprint(row["packages"][name], "package version")
                                                  for name in COPY_RUN_PACKAGES}, COPY_RUN_PACKAGES)))
    return result


def public_counts(row, allowed):
    return field_map({name: row[name] for name in allowed if name in row and type(row[name]) is int}, allowed)


def public_coverage(row, expected_identity):
    result = fields(status=row["status"])
    if "identity" in row:
        value = row["identity"]
        result.update(fields(identity=fingerprint(value, "coverage identity") if value is not None else None,
                             identity_matches=value == expected_identity,
                             total=public_counts(row["total"], copy_coverage.COUNT_FIELDS),
                             kinds=field_map({kind: public_counts(row["kinds"][kind], copy_coverage.COUNT_FIELDS)
                                              for kind in copy_coverage.KINDS if kind in row["kinds"]},
                                             copy_coverage.KINDS)))
    if "code" in row:
        code = row["code"]
        result.update(fields(code=choice(code, copy_coverage.RETRY_CODES, "coverage code") if code else None))
    if "error" in row:
        result.update(fields(error=choice(row["error"], ("ConnectionRefusedError", "RemoteDisconnected",
                                                        "ConnectionResetError", "TimeoutError"), "coverage error")))
    return result


def public_token_row(row):
    result = fields(at=row["at"], outcome=choice(row["outcome"], ("ok", "failed"), "token outcome"))
    result.update(public_counts(row, ("exp",)))
    if "error" in row:
        result.update(fields(error=fingerprint(row["error"], "token exception type")))
    return result


def public_bucket_item(row, prefix):
    name, generation, created = row["name"], row["generation"], row["timeCreated"]
    if not isinstance(name, str) or not isinstance(generation, str) or not re.fullmatch(r"[0-9]+", generation):
        raise OutputRefused("invalid bucket inventory item")
    created = public_timestamp(created)
    stamp = datetime.fromisoformat(created).astimezone(timezone.utc)
    directory = prefix.rstrip("/") + "/"
    expected_prefix = directory + stamp.date().isoformat() + "/"
    file = name.removeprefix(expected_prefix)
    scheduled = (name.startswith(expected_prefix) and file.removesuffix(".sql.gz") in TABLES
                 and file.endswith(".sql.gz") and stamp.time() >= clock_time(2))
    digest = token(hashlib.sha256(name.encode()).hexdigest(), "object name digest", "sha256")
    return fields(name=message("sha256:{}", digest), generation=int(generation), timeCreated=created,
                  scheduled=scheduled)


SEARCH_DELETION_IDS = {
    "issues": ("key", "issue"),
    "artifacts": ("id", "uuid"), "comments": ("id", "uuid"), "messages": ("id", "uuid"), "asks": ("id", "uuid"),
    "document_search": ("artifact_id", "uuid"),
    "document_blocks": ("artifact_id", "uuid"), "document_block_texts": ("artifact_id", "uuid"),
    "comment_blocks": ("comment_id", "uuid"), "comment_block_texts": ("comment_id", "uuid"),
    "message_blocks": ("message_id", "uuid"),
    "ask_blocks": ("ask_id", "uuid"), "ask_block_texts": ("ask_id", "uuid"),
}
RESTORE_PARTS = (
    "start", "download", "read_versions", "migrate", "prepare", "load", "sequences", "keys",
    "labels", "projections", "state",
    "rewrite", "indexes", "analyze", "restart", "textsearch",
)
RESTORE_KINDS = (
    "account", "cascade", "deleted", "file", "ignored", "in_force", "key", "night", "refused",
    "restore_seconds", "textsearch", "timing", "versions",
)


def public_table(value):
    name = value.removeprefix("public.")
    if name in TABLES:
        return choice(name, TABLES, "restore table")
    return fingerprint(value, "restore table")


def public_restore(row):
    kind = choice(row["kind"], RESTORE_KINDS, "restore receipt kind")
    result = fields(kind=kind) | public_counts(row, ("rows", "deleted"))
    result.update(field_map({key: public_table(row[key]) for key in ("table", "parent") if key in row},
                            ("table", "parent")))
    opaque = ("name", "key", "email", "message")
    result.update(field_map({key: fingerprint(row[key], key) for key in opaque if key in row}, opaque))
    if kind == "timing":
        result.update(fields(part=choice(row["part"], RESTORE_PARTS, "restore part"),
                             seconds=row["seconds"], status=row["status"]))
    elif kind == "night":
        night = row["night"]
        result.update(fields(night=phrase("local") if night == "local" else
                             token(date.fromisoformat(night).isoformat(), "export night", "date"),
                             status=choice(row["status"], ("selected", "partial"), "night status")))
        if "missing" in row:
            result.update(fields(missing=[public_table(name) for name in row["missing"]]))
    elif kind == "file":
        created = row["timeCreated"]
        generation = row["generation"]
        result.update(fields(generation=int(generation) if generation is not None else None,
                             timeCreated=public_timestamp(created) if created is not None else None))
    elif kind == "versions":
        if not isinstance(row["versions"], list) or any(type(value) is not int for value in row["versions"]):
            raise OutputRefused("invalid restore migration versions")
        result.update(fields(versions=row["versions"]))
    elif kind == "key":
        result.update(fields(action=choice(row["action"], ("validate", "drop"), "constraint action")))
    elif kind == "restore_seconds":
        result.update(fields(seconds=row["seconds"]))
    elif kind == "textsearch":
        result.update(fields(extension=choice(row["extension"], ("pg_textsearch",), "extension"),
                             version=token(row["version"], "extension version", "version"),
                             index=choice(row["index"], ("copy_run_probe_bm25",), "probe index")))
    if kind == "deleted" and "row_key" in row:
        key = row["row_key"]
        table = row["table"].removeprefix("public.")
        if table in SEARCH_DELETION_IDS:
            column, shape = SEARCH_DELETION_IDS[table]
            row_key = field_map({column: token(key[column], "deleted item identifier", shape)},
                                ("key", "id", "artifact_id", "comment_id", "message_id", "ask_id"))
            if table.endswith(("_blocks", "_block_texts")):
                block = quality_run.block_reference({"block_id": key["block_id"]})
                row_key.update(field_map(block, ("block_sha256",)))
            result.update(fields(row_key=row_key))
        else:
            result.update(fields(row_key_fingerprint=fingerprint(key)))
    return result


def private_saved_run(path, set_path, *, build_commit, mode, label, planned_version):
    """Validate scorer transport. Query IDs and ranked item references stay in its private lines."""
    saved = quality_run.read_saved_run(path, blind_gate=True)
    header = saved.header
    version, queries = quality_run._run_input(set_path)
    if (header.keys() != {"label", "set_version", "mode", "program_version", "started_at", "ended_at",
                          "limit", "pace_s", "commit"}
            or (header["label"], header["set_version"], header["mode"], header["commit"],
                header["program_version"], header["limit"], header["pace_s"])
            != (label, version, mode, build_commit, SEARCH_QUALITY_VERSION, 50, 1.0)
            or (planned_version is not None and (type(planned_version) is not int or version != planned_version))
            or type(header["limit"]) is not int or type(header["pace_s"]) is not float
            or [row["id"] for row in saved.lines] != [query[0] for query in queries]):
        raise OutputRefused("saved answer does not match the worker inputs")
    header = PublicOutput().record(fields(
        label=label, set_version=version, mode=mode, commit=output_commit(build_commit, "saved build commit"),
        program_version=choice(header["program_version"], (SEARCH_QUALITY_VERSION,), "saved program version"),
        started_at=token(header["started_at"], "saved start time", "timestamp"),
        ended_at=token(header["ended_at"], "saved end time", "timestamp"),
        limit=header["limit"], pace_s=header["pace_s"],
    ))
    for row in saved.lines:
        token(row["id"], "saved query id", "query_id")
        if row.keys() != {"id", "requests", "results"} or len(row["results"]) > header["limit"]:
            raise OutputRefused("invalid saved answer")
        for attempt in row["requests"]:
            if attempt.keys() != {"at", "status", "took_ms", "wall_ms", "degraded", "error"}:
                raise OutputRefused("invalid saved request fields")
            public_timestamp(attempt["at"])
            status = attempt["status"]
            if status is not None and (type(status) is not int or not 100 <= status <= 599):
                raise OutputRefused("invalid saved request status")
            for name in ("took_ms", "wall_ms"):
                value = attempt[name]
                if name == "took_ms" and value is None:
                    continue
                if type(value) not in (int, float) or not math.isfinite(value) or value < 0:
                    raise OutputRefused("invalid saved request duration")
            if attempt["degraded"] is not None and type(attempt["degraded"]) is not bool:
                choice(attempt["degraded"], quality_run.DEGRADED_REASONS, "saved degraded status")
            if attempt["error"] is not None:
                if status is not None and attempt["error"] == f"HTTPError {status}":
                    continue
                attempt["error"] = "transport error" if status is None else "HTTP request failed"
        for rank, result in enumerate(row["results"], 1):
            if (result.keys() - {"block_sha256"} != {"kind", "id", "owner", "rank", "score", "block_id"}
                    or type(result["rank"]) is not int or result["rank"] != rank):
                raise OutputRefused("invalid saved ranked item")
            score = result["score"]
            result.update(quality_run.ranking_reference(result))
            if score is not None and (type(score) not in (int, float) or not math.isfinite(score)):
                raise OutputRefused("invalid saved item score")
    return quality_run.SavedRun(header, saved.lines)


def build_migration_versions(tree):
    directory = Path(tree) / MIGRATIONS_DIR
    try:
        entries = list(directory.iterdir())
    except OSError:
        raise JobError(f"Cannot read Dispatch migrations in {tree}") from None
    versions = frozenset(
        int(match[1]) for entry in entries
        if entry.is_file() and (match := MIGRATION_FILE.fullmatch(entry.name)) is not None
    )
    if not versions:
        raise JobError(f"No Dispatch migrations found in {tree}")
    return versions


def missing_retired_fill_creators(build_versions, seed_versions):
    return tuple(version for version in RETIRED_FILL_CREATORS
                 if version in build_versions and version not in seed_versions)


def installed_versions(plan):
    stderr = subprocess.DEVNULL if plan.get("blind_gate") else None
    versions = subprocess.check_output(
        ["dpkg-query", "-W", "-f=${Package}\t${Version}\n", *COPY_RUN_PACKAGES], text=True, stderr=stderr)
    textsearch = "skipped"
    if plan["test"].get("no_textsearch") is not True:
        sharedir = subprocess.check_output([PG_BIN / "pg_config", "--sharedir"], text=True, stderr=stderr).strip()
        control = Path(sharedir, "extension/pg_textsearch.control").read_text(encoding="utf-8")
        match = re.search(r"^default_version\s*=\s*'([^']+)'", control, re.MULTILINE)
        if not match:
            raise JobError("Cannot read the installed pg_textsearch version")
        textsearch = match[1]
    return {"kind": "versions", "packages": dict(line.split("\t", 1) for line in versions.splitlines()),
            "pg_textsearch": textsearch, "python": platform.python_version(),
            "go": subprocess.check_output(["go", "version"], text=True, stderr=stderr).strip()}


def read_search_degraded(url, bearer, timeout):
    """Answer a probe keyword search of the present's status and its degraded mark.

    The mark is "" for a 200 whose body is a JSON object with no degraded value, the value where it
    has one, and None for anything else: no answer, another status, or a body that is not such an
    object, which wait_for_search_indexes never reads as ready."""
    target = urlsplit(url)
    path = "/api/v1/search/results?" + urlencode({"q": "dispatch", "keywords_only": "true", "limit": "1"})
    try:
        with closing(HTTPConnection(target.hostname, target.port, timeout=timeout)) as connection:
            connection.request("GET", path, headers={"Authorization": "Bearer " + bearer})
            with connection.getresponse() as answer:
                status, body = answer.status, answer.read()
    except (OSError, HTTPException):
        return None, None
    if status != 200:
        return status, None
    try:
        answer = json.loads(body)
    except ValueError:
        return status, None
    if not isinstance(answer, dict):
        return status, None
    degraded = answer.get("degraded")
    return status, degraded if isinstance(degraded, str) else ("" if degraded is None else None)


def bun_pin(tool_tree):
    machine = platform.machine()
    row = {"x86_64": "bun-linux-x64", "aarch64": "bun-linux-aarch64"}.get(machine)
    if row is None:
        raise JobError(f"No Bun row for machine {machine}")
    try:
        version = (tool_tree / ".bun-version").read_text(encoding="ascii").strip()
    except (OSError, UnicodeError):
        raise JobError(f"{row}: cannot read .bun-version") from None
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+(?:[-+][A-Za-z0-9.+-]+)?", version):
        raise JobError(f"{row}: invalid .bun-version")
    try:
        manifest = (tool_tree / ".github/ci-tools.yaml").read_text(encoding="utf-8")
    except (OSError, UnicodeError):
        raise JobError(f"{row}: cannot read .github/ci-tools.yaml") from None


    fields = None
    tools = selected = False
    for line in manifest.splitlines():
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        if not line.startswith(" "):
            if tools:
                break
            tools = line == "tools:"
        elif tools and (line == "  -" or line.startswith("  - ")):
            selected = line == f"  - name: {row}"
            if selected:
                if fields is not None:
                    raise JobError(f"{row}: duplicate row in .github/ci-tools.yaml")
                fields = {"name": row}
        elif selected:
            field = re.fullmatch(
                r"""    ([a-z][a-z0-9_]*): (?:"([^"\\]*)"|'([^']*)'|([A-Za-z0-9@/._-][^#]*))""", line)
            if field is None or field[1] in fields:
                raise JobError(f"{row}: cannot read row in .github/ci-tools.yaml")
            fields[field[1]] = next(value for value in field.groups()[1:] if value is not None)
    if fields is None:
        raise JobError(f"{row}: missing row in .github/ci-tools.yaml")
    for key in ("version", "digest", "npm_package", "npm_member"):
        if not fields.get(key):
            raise JobError(f"{row}: missing {key} in .github/ci-tools.yaml")
    if fields["version"] != version:
        raise JobError(f"{row}: version differs from .bun-version")
    if not re.fullmatch(r"[0-9a-f]{64}", fields["digest"]):
        raise JobError(f"{row}: invalid sha256 digest")
    if not re.fullmatch(r"(?:@[a-z0-9._-]+/)?[a-z0-9][a-z0-9._-]*", fields["npm_package"]):
        raise JobError(f"{row}: invalid npm_package")
    return row, version, fields["digest"], fields["npm_package"], fields["npm_member"]


def extract_bun(row, archive, member, candidate, digest):
    sha256 = hashlib.sha256()
    try:

        with tarfile.open(archive, "r|gz") as package:
            for entry in package:
                if entry.name != member:
                    continue
                if not entry.isfile():
                    raise JobError(f"{row}: npm_member is not a regular file")
                with package.extractfile(entry) as source, candidate.open("xb") as out:
                    while chunk := source.read(1024 * 1024):
                        sha256.update(chunk)
                        out.write(chunk)
                break
            else:
                raise JobError(f"{row}: npm_member is missing from the package tarball")
    except (OSError, EOFError, tarfile.TarError):
        raise JobError(f"{row}: cannot extract npm_member from the package tarball") from None
    if sha256.hexdigest() != digest:
        raise JobError(f"{row}: Bun sha256 digest mismatch")


def memory_peak(cgroup=CGROUP):
    for name in ("memory.peak", "memory/memory.max_usage_in_bytes", "memory.max_usage_in_bytes"):
        try:
            return int((cgroup / name).read_text(encoding="ascii"))
        except FileNotFoundError:
            pass
    return None


class MemorySampler:
    def __init__(self, path=Path("/proc/meminfo")):
        self.path = path
        self.peak = None
        self.done = threading.Event()

    def sample(self):
        try:
            values = dict(line.split(":", 1) for line in self.path.read_text().splitlines())
            used = (int(values["MemTotal"].split()[0]) - int(values["MemAvailable"].split()[0])) * 1024
        except (OSError, ValueError, KeyError, IndexError):
            return
        self.peak = max(self.peak or 0, used)

    def run(self):
        while not self.done.wait(2):
            self.sample()

    def __enter__(self):
        self.done.clear()
        self.peak = None
        self.sample()
        self.thread = threading.Thread(target=self.run, daemon=True)
        self.thread.start()
        return self

    def __exit__(self, *_):
        self.done.set()
        self.thread.join()


MEMORY = MemorySampler()



def resources(step, scratch, *, public=False):
    disk = subprocess.check_output(["df", "-Pk", scratch], text=True,
                                   stderr=subprocess.DEVNULL if public else None).strip()
    if public:
        values = re.search(r"\s([0-9]+)\s+([0-9]+)\s+([0-9]+)\s+([0-9]+)%\s", disk.splitlines()[-1])
        if values is None:
            raise OutputRefused("cannot read filesystem measurements")
        total, used, available, percent = map(int, values.groups())
        disk = fields(total_kib=total, used_kib=used, available_kib=available, used_percent=percent)
    return {"kind": "resources", "step": step, "df": disk, "memory_peak_bytes": memory_peak(),
            "memory_peak_source": "cgroup", "meminfo_peak_bytes": MEMORY.peak,
            "meminfo_peak_source": "/proc/meminfo: MemTotal - MemAvailable"}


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

    if len(body) > 16_384:
        raise JobError("Metadata returned an invalid identity token")
    try:
        header, claims = copy_token.decode_jwt(body.strip().decode("ascii"))
    except (UnicodeDecodeError, copy_token.InvalidToken):
        raise JobError("Metadata returned an invalid identity token") from None
    return {"header": {key: type(value).__name__ for key, value in header.items()},
            "claims": {key: type(value).__name__ for key, value in claims.items()}}


def probe_metadata():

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


def local_database(port, name):
    return f"postgresql://postgres@127.0.0.1:{port}/{name}?sslmode=disable"


def job_elapsed():

    if os.getpid() == 1:
        try:
            stats = Path("/proc/self/stat").read_text().rsplit(")", 1)[1].split()
            start = int(stats[19]) / os.sysconf("SC_CLK_TCK")
            return max(0, time.clock_gettime(time.CLOCK_BOOTTIME) - start)
        except (OSError, ValueError, IndexError):
            pass
    return 0


def stop_child(process):
    if process.poll() is None:
        try:
            os.killpg(process.pid, signal.SIGTERM)
            process.wait(timeout=10)
        except ProcessLookupError:
            process.wait()
        except subprocess.TimeoutExpired:
            os.killpg(process.pid, signal.SIGKILL)
            process.wait()


def environment_data(env, prefix, label):
    parts = {name[len(prefix):]: value for name, value in env.items() if name.startswith(prefix)}
    if not parts or set(parts) != {str(n) for n in range(len(parts))}:
        raise JobError(f"{label} parts must be numbered consecutively from zero")
    return base64.b64decode("".join(parts[str(n)] for n in range(len(parts))), validate=True)


def set_file(destination, env):
    destination.write_bytes(environment_data(env, SET_PART, "Set"))
    return destination


def file_part_prefix(index):
    return f"{FILE_PART}{index}_PART_"


def script_file(folder, name, entry, env):
    if not SCRIPT_FILE_NAME.fullmatch(name):
        raise JobError("Invalid script file variable name")
    size = entry["size"]
    if type(size) is not int or not 0 <= size <= SCRIPT_FILE_LIMIT:
        raise JobError(f"Script file {name}: invalid planned size")
    try:
        packed = environment_data(env, file_part_prefix(entry["index"]), f"Script file {name}")
        with gzip.GzipFile(fileobj=io.BytesIO(packed)) as stream:
            data = stream.read(size + 1)
    except (ValueError, EOFError, OSError, zlib.error):
        raise JobError(f"Script file {name}: invalid encoded data") from None
    if len(data) != size:
        raise JobError(f"Script file {name}: size mismatch")
    if hashlib.sha256(data).hexdigest() != entry["sha256"]:
        raise JobError(f"Script file {name}: sha256 mismatch")
    path = folder / name
    with os.fdopen(os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "wb") as stream:
        stream.write(data)
    return str(path)


@contextmanager
def staged_script_files(directory, files):
    if not files:
        yield {}
        return
    folder = directory / "files"
    folder.mkdir(mode=0o700)
    try:
        yield {name: script_file(folder, name, entry, os.environ) for name, entry in files.items()}
    finally:
        shutil.rmtree(folder)


def expand_placeholders(value, values):
    def replace(match):
        name = match[1]
        if values.get(name) is None:
            raise JobError(f"Build or script needs {{{name}}}, but the run does not provide it")
        return str(values[name])

    return PLACEHOLDER.sub(replace, value)


def log_summary(path, seeded):
    tail = deque(maxlen=100)
    count = 0
    with path.open(encoding="utf-8", errors="replace") as stream:
        for count, line in enumerate(stream, 1):
            if seeded:
                tail.append(line.rstrip("\n")[:500])
    summary = {"log_lines": count}
    if seeded:
        summary["log_tail"] = list(tail)
    return summary


def private_log_summary(stream):
    """Count and fingerprint bytes without moving the subprocess's write position."""
    digest = hashlib.sha256()
    last = b""
    offset = lines = 0
    size = os.fstat(stream.fileno()).st_size
    while offset < size:
        chunk = os.pread(stream.fileno(), min(65536, size - offset), offset)
        if not chunk:
            break
        digest.update(chunk)
        offset += len(chunk)
        lines += chunk.count(b"\n")
        last = chunk[-1:]
    checksum = token(digest.hexdigest(), "log digest", "sha256")
    return fields(log_lines=lines + int(last not in (b"", b"\n")), log_bytes=offset,
                  log_fingerprint=message("sha256:{}", checksum))


def guarded_builds(builds):
    result = []
    slots = set()
    for order, build in enumerate(builds, 1):
        index = build.get("slot", order)
        if type(index) is not int or not 1 <= index <= len(builds) or index in slots:
            raise JobError(public_message=phrase("expected distinct build slots within the plan"))
        slots.add(index)
        result.append(build | {"name": position("build", index), "slot": index,
                               "commit": output_commit(build["commit"], "build commit")})
    return result


def omit_dump_version(path, version):
    with gzip.open(path, "rb") as stream:
        lines = stream.readlines()
    copying = False
    kept = []
    removed = 0
    for line in lines:
        if line.startswith(b"COPY public.schema_migrations (version"):
            copying = True
        elif line == b"\\.\n":
            copying = False
        elif copying and line.rstrip(b"\n").split(b"\t", 1)[0] == str(version).encode():
            removed += 1
            continue
        kept.append(line)
    if removed != 1:
        raise JobError(f"Expected one schema_migrations row for version {version}, found {removed}")
    with gzip.open(path, "wb") as stream:
        stream.writelines(kept)


def bucket_objects(profile):
    metadata = "/computeMetadata/v1/instance/service-accounts/default/"

    def get(host, path, headers, connection):
        with closing(connection(host, timeout=15)) as client:
            client.request("GET", path, headers=headers)
            with client.getresponse() as response:
                if response.status != 200:
                    raise JobError(f"Bucket inventory GET answered HTTP {response.status}")
                return response.read()

    def metadata_get(path):
        return get("metadata.google.internal", metadata + path, {"Metadata-Flavor": "Google"}, HTTPConnection)

    if metadata_get("email").decode().strip() != profile["google_account"]:
        raise JobError("Bucket inventory requires the profile's Google service account")
    fields = ("name", "generation", "timeCreated")
    params = {"fields": "items(name,generation,timeCreated),nextPageToken"}
    objects = []
    while True:
        token = json.loads(metadata_get("token"))["access_token"]
        path = f"/storage/v1/b/{quote(profile['bucket'], safe='')}/o?{urlencode(params)}"
        page = json.loads(get("storage.googleapis.com", path, {"Authorization": "Bearer " + token}, HTTPSConnection))
        objects.extend({key: item[key] for key in fields} for item in page.get("items", []))
        if not page.get("nextPageToken"):
            return objects
        params["pageToken"] = page["nextPageToken"]


class GatewayWriter:
    def __init__(self, plan, file, emit):
        self.done = threading.Event()
        self.failure = None
        source = plan["test"].get("token_source", "metadata")
        if source == "metadata":
            read = copy_token.metadata_token
        elif source in ("A", "B", "C", "fake-A", "fake-B", "fake-C"):
            read = copy_token.FakeTokenSource(source[-1], file=file)
        else:
            raise JobError("Unknown gateway token source")

        def work():
            try:
                copy_token.run_writer(read, file, plan["profile"]["gateway"]["audience"], emit,
                                      period=plan["gateway_token"]["period_seconds"], clock=self)
            except InterruptedError:
                pass
            except copy_token.TokenUnavailable as error:
                self.failure = str(error)
            except Exception as error:
                self.failure = f"Gateway token writer failed: {type(error).__name__}"

        self.thread = threading.Thread(target=work, daemon=True)
        self.thread.start()

    time = staticmethod(time.time)

    def sleep(self, seconds):
        if self.done.wait(seconds):
            raise InterruptedError

    def close(self):
        self.done.set()
        self.thread.join()


class RunClock:
    def __init__(self, job):
        self.job = job

    monotonic = staticmethod(time.monotonic)
    time = staticmethod(time.time)

    def sleep(self, seconds):
        end = time.monotonic() + seconds
        while (left := end - time.monotonic()) > 0:
            self.job.check_gateway()
            if self.job.server is not None and self.job.server.poll() is not None:
                return
            time.sleep(min(left, 1))


class CopyJob:
    def __init__(self, plan, writer, scratch, *, tool_tree=TOOL_TREE):
        self.plan, self.writer = plan, writer
        self.public = bool(plan.get("blind_gate"))
        self.active_build = self.failed_build = None
        if self.public:
            self.plan = plan | {"builds": guarded_builds(plan["builds"])}
        self.work = Path(tempfile.mkdtemp(prefix="copy-run-", dir=scratch))
        self.tool_tree = tool_tree
        self.source = plan["source"]
        self.seeded = self.source["kind"] == "seeded"
        self.test = plan["test"]
        self.deadline = time.monotonic() + DEADLINE_SECONDS - job_elapsed()
        self.step = self.failed_step = "source"
        self.server = self.gateway = self.cache = self.roots = None
        self.gateway_file = None
        self.pg_data = []
        self.trees = {plan["tool_commit"]: tool_tree}
        self.binaries = {}
        self.initial_inventory = []
        self.measured_files = []
        self.marker_generation = None
        self.bun = None
        self.bearer, self.signing_key = secrets.token_hex(32), secrets.token_hex(32)
        self.token_file = self.work / "bearer"
        self.token_file.write_text(self.bearer + "\n", encoding="ascii")
        self.env = {key: os.environ[key] for key in INHERITED_JOB_ENV if key in os.environ}
        self.env.update(HOME=str(tool_tree.parent / "home"), TMPDIR=str(self.work),
                        GOCACHE=str(scratch / "go-cache"), GOPATH=str(scratch / "go"), GOTOOLCHAIN="auto")
        self.log = self.work / "commands.log"

    def emit(self, kind, **row):
        if kind == "items" and not self.seeded:
            raise JobError("Item text can be framed only on a seeded run")
        if self.public:
            self.writer.write(public_frame(kind, **row))
        else:
            self.writer.write({"kind": kind, **row})

    @contextmanager
    def stage(self, step, **fields):
        previous, self.step = self.step, step
        if self.public and self.active_build is not None:
            fields.setdefault("build", self.active_build)
        started = time.monotonic()
        status = "ok"
        try:
            yield
        except BaseException:
            if self.failed_step == "source":
                self.failed_step = step
                self.failed_build = fields.get("build", self.active_build)
            status = "failed"
            raise
        finally:
            self.step = previous
            if self.public:
                self.emit("timing", step=public_step(step), seconds=time.monotonic() - started,
                          status=choice(status, ("ok", "failed"), "timing status"), **fields)
                self.emit("resources", **(public_resources(resources(step, self.work, public=True)) | fields))
            else:
                self.emit("timing", step=step, seconds=time.monotonic() - started, status=status, **fields)
                self.writer.write(resources(step, self.work) | fields)

    def check_gateway(self):
        if self.gateway is not None and self.gateway.failure is not None:
            raise JobError(self.gateway.failure)

    def check(self):
        self.check_gateway()
        if time.monotonic() >= self.deadline:
            note = message("run deadline spent during {}", public_step(self.step)) if self.public else None
            raise JobError(f"Run deadline spent during {self.step}", public_message=note)
        if self.server is not None and self.server.poll() is not None:
            status = self.server.returncode
            note = (message("build exited during {} (status {})", public_step(self.step), status)
                    if self.public else None)
            raise JobError(f"Build exited during {self.step} (status {status})", public_message=note,
                           public_fields=fields(exit_status=status))

    def _write_diagnostics(self, process, log):
        """Drain structured stderr without waiting for unrelated descriptors to close."""
        pending = b""
        last = None
        public = PublicOutput(lambda line: log.write((line + "\n").encode("ascii")))
        with process.stderr as stream:
            while True:
                self.check()
                stopped = process.poll() is not None
                ready, _, _ = select.select([stream], [], [], 0 if stopped else 1)
                if not ready:
                    if stopped:
                        break
                    continue
                size = fcntl.fcntl(stream.fileno(), fcntl.F_GETPIPE_SZ) if stopped else 65536
                chunk = os.read(stream.fileno(), size)
                if not chunk:
                    break
                *lines, pending = (pending + chunk).split(b"\n")
                for line in lines:
                    detail = decode_worker_diagnostic(line)
                    if detail is not None:
                        public.line(detail.render())
                        last = detail
                if stopped:
                    break
        return last

    def command(self, args, *, cwd=None, env=None, sql=None, capture=False, output=None, check=True,
                error_log=None, blind_stderr=False):
        log_file = (nullcontext(None) if self.public and not blind_stderr
                    else (error_log or self.log).open("wb" if blind_stderr else "ab"))
        with (log_file as log, tempfile.TemporaryFile(dir=self.work) as out,
              tempfile.TemporaryFile(dir=self.work) as stdin):
            if sql is not None:
                stdin.write(sql.encode())
                stdin.seek(0)
            self.check()
            stdout = out if capture else output
            if stdout is None:
                stdout = subprocess.DEVNULL if self.public else log
            stderr = (subprocess.PIPE if blind_stderr else subprocess.STDOUT if output is not None
                      else subprocess.DEVNULL if self.public else log)
            process = subprocess.Popen(args, cwd=cwd, env=self.env if env is None else env,
                                       stdin=stdin, stdout=stdout, stderr=stderr, start_new_session=True)
            try:
                if blind_stderr:
                    self._search_diagnostic = self._write_diagnostics(process, log)
                while True:
                    self.check()
                    try:
                        status = process.wait(timeout=1)
                        break
                    except subprocess.TimeoutExpired:
                        pass
                self.check()
            finally:
                stop_child(process)
            if status and check:
                raise JobError(f"{Path(args[0]).name} failed (status {status})",
                               public_message=message("subprocess failed (status {})", status),
                               public_fields=fields(exit_status=status))
            out.seek(0)
            return status, out.read().decode("utf-8", errors="replace") if capture else ""

    def prepare_scripts(self):
        if not any(build["scripts"] for build in self.plan["builds"]):
            return None
        with self.stage("bun-pin"):
            row, version, digest, package, member = bun_pin(self.tool_tree)
        basename = package.rsplit("/", 1)[-1]
        url = f"https://registry.npmjs.org/{package}/-/{basename}-{version}.tgz"
        with tempfile.TemporaryDirectory(dir=self.work) as scratch:
            archive = Path(scratch) / "package.tgz"
            candidate = Path(scratch) / "bun"
            with self.stage("bun-fetch"):
                try:
                    status, _ = self.command(
                        ["curl", "--disable", "--fail", "--silent", "--show-error", "--location",
                         "--proto", "=https", "--proto-redir", "=https", "--max-time", "60",
                         "--output", archive, url], check=False)
                except (JobError, OSError):
                    raise JobError(f"{row}: npm package fetch failed") from None
                if status:
                    raise JobError(f"{row}: npm package fetch failed (curl status {status})")
            with self.stage("bun-install"):
                extract_bun(row, archive, member, candidate, digest)
                candidate.chmod(0o755)
                status, output = self.command([candidate, "--version"], capture=True, check=False)
                installed_version = output.strip()
                if status or installed_version != version:
                    raise JobError(f"{row}: bun --version did not report the pinned version")
                destination = self.work / "bin" / "bun"
                destination.parent.mkdir(exist_ok=True)
                candidate.rename(destination)
                self.bun = destination
        return installed_version

    def checkout(self, commit):
        if commit not in self.trees:
            if not re.fullmatch(r"[0-9a-f]{40}", commit):
                raise JobError("Expected a resolved commit SHA")
            measured_commit = output_commit(commit, "checkout commit") if self.public else commit
            with self.stage("checkout", commit=measured_commit):
                tree = self.work / commit
                self.command(["git", "fetch", "--depth=1", "--no-tags", PUBLIC_REPOSITORY, commit], cwd=self.tool_tree)
                self.command(["git", "worktree", "add", "--detach", tree, commit], cwd=self.tool_tree)
                self.trees[commit] = tree
        return self.trees[commit]

    def build(self, commit, program, filename=None):
        key = (commit, program)
        if key not in self.binaries:
            tree = self.checkout(commit)
            target = self.work / "bin" / commit / (filename or program)
            target.parent.mkdir(parents=True, exist_ok=True)
            measured_commit = output_commit(commit, "build commit") if self.public else commit
            measured_program = (choice(program, ("dispatch", "dispatch-migrate", "dispatch-seed"), "build program")
                                if self.public else program)
            with self.stage("build", commit=measured_commit, program=measured_program):


                stamp = ["-ldflags", f"-X main.buildCommit={commit}"] if program == "dispatch" else []
                self.command(["go", "build", *stamp, "-o", target, f"./cmd/{program}"], cwd=tree / "packages/envoy")
            self.binaries[key] = target
        return self.binaries[key]

    def psql(self, sql, **variables):
        flags = [f"--set={key}={value}" for key, value in variables.items()]
        return self.command([PG_BIN / "psql", "-XqAt", "--no-password", "--set=ON_ERROR_STOP=1",
                             self.database, *flags], env=self.env | {"PGOPTIONS": "-c statement_timeout=0"},
                            sql=sql, capture=True)[1].strip()

    def table_counts(self):

        rows = self.psql(TABLE_COUNTS_SQL)
        return {name: int(count) for name, count in (line.split("|") for line in rows.splitlines())}

    def seed(self, binary, migrate):
        data = self.work / "seed-pg"
        self.pg_data.append(data)
        self.database = local_database(PG_PORT, "dispatch_seed")
        options = (f"-h 127.0.0.1 -p {PG_PORT} -c unix_socket_directories= -c dynamic_shared_memory_type=mmap"
                   " -c fsync=off -c full_page_writes=off -c wal_level=minimal -c max_wal_senders=0")
        if not self.test.get("no_textsearch"):
            options += " -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off"
        with self.stage("seed-postgres"):
            self.command([PG_BIN / "initdb", "-D", data, "-U", "postgres", "--auth=trust", "--encoding=UTF8", "--no-locale"])
            pg_log = os.devnull if self.public else data / "postgres.log"
            self.command([PG_BIN / "pg_ctl", "-D", data, "-l", pg_log, "-o", options, "-w", "start"])
            self.command([PG_BIN / "createdb", f"--maintenance-db={local_database(PG_PORT, 'postgres')}", "dispatch_seed"])
        scale = str(self.source["scale"])
        if self.source.get("plan_check"):

            with self.stage("seed-plan"):
                self.command([migrate, "--database-url", self.database])
                before = self.table_counts()
                plan = json.loads(self.command([binary, "--plan", "--scale", scale], capture=True)[1])
                after = self.table_counts()
                if self.public:
                    plan = fields(scale=plan["scale"], kinds=public_counts(plan["kinds"], copy_coverage.KINDS),
                                  total=plan["total"])
                    before, after = public_counts(before, TABLES), public_counts(after, TABLES)
                self.emit("seed_plan", plan=plan, counts_before=before, counts_after=after)
        with self.stage("seed"):
            self.command([binary, "--database-url", self.database, "--scale", scale])

    def runs_retired_fills(self, build):
        tree = self.trees[build["commit"]]
        store = tree / MIGRATIONS_DIR.parent
        return (store / "document_search_fill.go").is_file() or (store / "embedding_project_key_fill.go").is_file()

    def requires_search_fill(self):
        if self.source["kind"] != "export":
            return False
        if self.plan.get("set") is not None or self.plan.get("record_issue") == "INFRA-5540":
            return True
        for build in self.plan["builds"]:
            if self.runs_retired_fills(build):
                return True
            for script in build["scripts"]:
                path = script["path"]
                if path.startswith("scripts/search-measure/") or path in (
                        "packages/envoy/scripts/search-reads-compare.sh", "packages/envoy/scripts/search-latency-compare.sh"):
                    return True
        return False

    def restore(self, source, migrate, rewrite, *, port=PG_PORT):
        profile = self.plan["profile"]
        data = self.work / "restore-pg"
        report = self.work / "restore.jsonl"
        self.pg_data.append(data)
        main = self.checkout(self.plan["main_commit"])
        args = ["bash", self.tool_tree / "packages/envoy/scripts/corpus-copy.sh",
                "--source", source, "--pg-data", data, "--port", str(port), "--pg-bin", PG_BIN,
                "--dispatch-migrate", migrate, "--migrations-dir",
                main / MIGRATIONS_DIR, "--report", report]
        if not self.seeded:
            args += ["--account", profile["google_account"]]
            if self.requires_search_fill():
                args.append("--require-search-fill")
            if self.source.get("night"):
                args += ["--night", self.source["night"]]
        if rewrite:
            args += ["--rewrite-identity", rewrite]
        if self.test.get("omit_table"):
            args += ["--omit-table", self.test["omit_table"]]
        if self.test.get("no_textsearch"):
            args.append("--no-textsearch")
        log = self.work / "restore.log"
        with self.stage("restore"):
            refusal = night = None
            files = []
            try:
                status, output = self.command(args, capture=True, check=False, error_log=log)
            finally:
                if report.exists():
                    with report.open(encoding="utf-8") as lines:
                        for row in lines:
                            record = json.loads(row)
                            self.emit("restore", report=public_restore(record) if self.public else record)
                            if record["kind"] == "refused":
                                refusal = record["message"]
                            elif record["kind"] == "night" and record["status"] == "selected":
                                night = record["night"]
                            elif record["kind"] == "file":
                                files.append(record)
            if status:
                if refusal is not None and not self.public:
                    raise JobError(refusal)
                raise JobError(f"corpus-copy.sh failed (status {status})",
                               public_message=message("corpus-copy.sh failed (status {})", status),
                               public_fields=fields(exit_status=status))
            expected = local_database(port, "dispatch_corpus")
            if output.splitlines()[-1:] != [f"DATABASE_URL={expected}"]:
                raise JobError("Restore did not return its loopback database URL")
            if self.requires_search_fill() and str(source).startswith("gs://"):
                if not night or self.source.get("night") not in (None, night):
                    raise JobError("Missing or wrong measurement night")
                prefix = profile["export_prefix"].rstrip("/") + "/" + night + "/"
                names = {row["name"] for row in files}
                marker = prefix + "search_items_fill.sql.gz"
                if (len(names) != len(files) or any(not name.startswith(prefix) for name in names)
                        or not {prefix + "schema_migrations.sql.gz", prefix + "search_items.sql.gz", marker} <= names):
                    raise JobError("The measurement lacks its same-night ledger, search_items or search_items_fill")
                self.measured_files = files
                self.check_generations(self.initial_inventory)
                self.marker_generation = next(row["generation"] for row in files if row["name"] == marker)
            self.database = expected
            self.emit("copy_ready", seconds=job_elapsed())

    def round_trip(self, options, builds, migrate, rewrite):
        if options.get("prepare_vectors"):
            self.serve(0, builds[0], None, prepare_only=True)
        with self.stage("dump"):
            for parent in options.get("delete_parents", []):
                table = parent["table"]
                column = {"issues": "key", "asks": "id", "comments": "id"}[table]
                deleted = self.psql(f"SET session_replication_role = replica;\n"
                                    f"DELETE FROM public.{table} WHERE {column} = :'id' RETURNING {column};",
                                    id=parent["id"])
                if not deleted:
                    raise JobError(f"No {table} parent to remove: {parent['id']}")
                if self.public:
                    self.emit("planted_orphan", table=choice(table, ("issues", "asks", "comments"), "table"),
                              id=token(deleted, "deleted item identifier", "issue" if table == "issues" else "uuid"))
                else:
                    self.emit("planted_orphan", table=table, id=deleted)
            dump = self.work / "dump"
            dump.mkdir()
            for table in TABLES:


                if table in OPTIONAL_TABLES and self.psql("SELECT to_regclass(:'name') IS NULL;",
                                                          name=f"public.{table}") == "t":
                    continue
                self.command([PG_BIN / "pg_dump", "--dbname", self.database, f"--table=public.{table}",
                              "--no-owner", "--no-privileges", "--compress=gzip", "--file", dump / f"{table}.sql.gz"])
            if "omit_version" in options:
                omit_dump_version(dump / "schema_migrations.sql.gz", options["omit_version"])
                self.emit("omitted_migration", version=options["omit_version"])
        self.restore(dump, migrate, rewrite, port=PG_PORT + 1)
        self.migration_versions("restored")

    def migration_versions(self, phase, **fields):
        versions = self.psql("SELECT version FROM public.schema_migrations ORDER BY version;")
        if self.public:
            phase = choice(phase, ("booted", "restored"), "migration phase")
        self.emit("schema_migrations", phase=phase, versions=[int(n) for n in versions.splitlines()], **fields)

    def read_schema_migrations(self):
        raw = self.psql("SELECT version FROM public.schema_migrations ORDER BY version;")
        versions = []
        for line in raw.splitlines():
            if not re.fullmatch(r"[1-9][0-9]*", line):
                raise JobError("Cannot read a valid schema_migrations ledger from the seeded database")
            versions.append(int(line))
        if not versions:
            raise JobError("Seeded database returned an empty schema_migrations ledger")
        return frozenset(versions)

    def check_seeded_migrations(self, builds):
        if not builds:
            return
        seed_versions = self.read_schema_migrations()
        for build in builds:
            commit = build["commit"]
            missing = missing_retired_fill_creators(build_migration_versions(self.trees[commit]), seed_versions)
            if missing:
                versions = ", ".join(str(version) for version in missing)
                raise JobError(
                    f"{build['name']}: seeded database lacks retired-fill creating migration(s) {versions} "
                    f"held by build {commit}; omit source.seed_commit or use head, main or a commit that holds them"
                )

    def check_generations(self, objects):
        if not self.measured_files:
            return
        expected = {row["name"]: (row["generation"], row["timeCreated"]) for row in self.measured_files}
        listed = [row for row in objects if row["name"] in expected]
        actual = {row["name"]: (row["generation"], row["timeCreated"]) for row in listed}
        if len(listed) != len(expected) or actual != expected or any(not generation for generation, _ in actual.values()):
            raise JobError("A restored file is missing, repeated or changed generation during the measurement")

    def inventory(self, phase):
        with self.stage(f"bucket-{phase}"):
            profile = self.plan["profile"]
            objects = bucket_objects(profile)
            if phase == "start":
                self.initial_inventory = objects
            else:
                self.check_generations(objects)
            if self.public:
                phase = choice(phase, ("start", "end"), "inventory phase")
                objects = [public_bucket_item(row, profile["export_prefix"]) for row in objects]
            self.emit("bucket_objects", phase=phase, objects=objects)

    def start_services(self):
        if self.plan["gateway_token"] is not None:
            with self.stage("gateway-token"):
                self.gateway_file = GATEWAY_FILE
                self.gateway = GatewayWriter(self.plan, self.gateway_file, lambda row: self.emit(
                    "token", **(public_token_row(row) if self.public else row)))
                try:
                    copy_token.wait_for_first_token(self.gateway_file, clock=RunClock(self))
                except copy_token.TokenUnavailable as error:
                    raise JobError(str(error)) from None
                self.check()
        if (cache := self.plan["cache"]) is not None:
            with self.stage("cache-start"):
                directory = self.work / "tls"
                self.roots = copy_cache.make_tls(directory)
                self.cache = copy_cache.CacheServer(cache["upstreams"], directory, port=CACHE_PORT, mode=cache["mode"])
                self.cache_thread = threading.Thread(target=self.cache.serve_forever, daemon=True)
                self.cache_thread.start()

    def placeholders(self, build, tree, binary, out, url):
        endpoint = None
        if self.cache:
            deployment = build["rows"].get("DISPATCH_AZURE_EMBED_DEPLOYMENT", "").strip() or DEFAULT_AZURE_DEPLOYMENT
            endpoint = f"https://127.0.0.1:{CACHE_PORT}/u/{build.get('cache_upstream', 0)}/{quote(deployment, safe='')}"
        return {"url": url, "database_url": self.database, "token_file": self.token_file,
                "binary": binary, "tree": tree, "out": out, "gateway_token_file": self.gateway_file,
                "main_tree": self.trees.get(self.plan["main_commit"]),
                "azure_token_file": self.plan["profile"]["azure"]["token_path"], "cache_endpoint": endpoint}

    def prepare_identity(self, build, previous):
        force = build["sentinel_identity"]
        rewrite = force or (build["identity"] if not self.seeded and build["production_model"]
                            and previous != build["identity"] else None)
        if rewrite is not None:
            identity = fingerprint(rewrite, "embedding identity") if self.public else rewrite
            with self.stage("rewrite", build=build["name"], identity=identity):
                self.psql(REWRITE_SQL, identity=rewrite, forced="true" if force else "false")

    def boot(self, build, directory, tree, binary, log):
        home = directory / "home"
        home.mkdir()
        port_file = directory / "port"
        url = "http://127.0.0.1:{port}"
        values = self.placeholders(build, tree, binary, directory, url)
        rows = build["rows"]
        cookie = rows.get("DISPATCH_DEV_SIGNIN") == "1"
        env = self.env | {"HOME": str(home), "DATABASE_URL": self.database, "DISPATCH_AGENT_TOKEN": self.bearer,
                          "DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_NATS_DISABLED": "1",
                          "DISPATCH_IDENTITY": "cookie" if cookie else "header:X-Dispatch-User"}
        if not cookie:
            env.update(DISPATCH_IDENTITY_HEADER_TRUSTED="1", DISPATCH_SIGNING_KEY=self.signing_key)
        port_rows = {"DISPATCH_PORT": "{port}", "DISPATCH_SERVER_URL": url}
        for key, value in rows.items():
            expanded = expand_placeholders(value, values)
            (port_rows if "{url}" in value else env)[key] = expanded
        if self.roots:
            env["SSL_CERT_FILE"] = str(self.roots)
        args = [sys.executable, self.tool_tree / "scripts/e2e/lib/held-port.py", "exec",
                "--port-file", port_file, "--fd-env", "DISPATCH_LISTEN_FD"]
        for key, value in port_rows.items():
            args += ["--env", f"{key}={value}"]
        with (nullcontext(log) if self.public else log.open("wb")) as stream:
            self.server = subprocess.Popen([*args, "--", binary], cwd=tree, env=env,
                                           stdout=stream, stderr=subprocess.STDOUT, start_new_session=True)
        while not port_file.exists():
            self.check()
            time.sleep(0.05)
        return f"http://127.0.0.1:{int(port_file.read_text())}"

    def healthz(self, build, url):
        name, commit = build["name"], build["commit"]
        target = urlsplit(url)
        with self.stage("healthz", build=name):
            try:
                with closing(HTTPConnection(target.hostname, target.port, timeout=30)) as connection:
                    connection.request("GET", "/healthz")
                    with connection.getresponse() as response:
                        status = response.status
                        try:
                            body = json.loads(response.read(65_536))
                        except (OSError, HTTPException, ValueError, RecursionError):
                            body = {}
            except (OSError, HTTPException):
                self.check()
                note = (message("{} /healthz expected commit {}, but got no HTTP response", name, commit)
                        if self.public else None)
                raise JobError(f"{name} /healthz expected commit {commit}, but got no HTTP response",
                               public_message=note) from None
            if not isinstance(body, dict):
                body = {}
            claimed = body.get("commit")

            answered_commit = claimed if isinstance(claimed, str) and re.fullmatch(r"[0-9a-fA-F]{40}", claimed) else None
            if self.public and answered_commit is not None:
                answered_commit = output_commit(answered_commit, "answered commit")
            schema_version = body.get("schema_version")
            self.emit("healthz", build=name, commit=commit, status=status, answered_commit=answered_commit,
                      schema_version=schema_version if type(schema_version) is int else None)
            if status != 200 or answered_commit != commit:
                answered = answered_commit or ("null" if claimed is None else "an invalid commit")
                detail = None
                if self.public:
                    actual = answered_commit or (phrase("null") if claimed is None else phrase("an invalid commit"))
                    detail = message("{} /healthz expected commit {}, answered {} (HTTP {})",
                                     name, commit, actual, status)
                raise JobError(f"{name} /healthz expected commit {commit}, answered {answered} (HTTP {status})",
                               public_message=detail)

    def coverage(self, build, url, log, phase):
        tree = self.trees[build["commit"]]
        counted = (lambda: copy_coverage.counts_ended(log)) if COVERAGE_COUNTS_MIGRATION in build_migration_versions(tree) else None
        identity = build["identity"]
        wire_phase = choice(phase, ("before", "after"), "coverage phase") if self.public else phase
        with self.stage(f"coverage-{phase}", build=build["name"]):
            try:
                answer = copy_coverage.wait_for_coverage(
                    lambda timeout: copy_coverage.read_coverage(url, self.bearer, timeout),
                    identity, self.server.poll,
                    lambda row: self.emit("coverage", build=build["name"], phase=wire_phase, at=time.time(),
                                          **(public_coverage(row, identity) if self.public else row)),
                    self.deadline, counted=counted, clock=RunClock(self))
            except copy_coverage.CoverageError as error:
                raise JobError(str(error)) from None
            self.check()
            return answer

    def wait_for_search_indexes(self, build, url, *, read=None, interval=30):
        # On a copy of production's size the server builds search_items' search indexes in the
        # background after boot, which can take over an hour, and meanwhile answers each search of
        # the present marked degraded=indexes_building, reading around the indexes not built yet:
        # its keywords may miss items and its ranking across kinds differs. A gate scored on such
        # answers measures that path, not the build. So the Job answers only once a probe keyword
        # search answers 200 with a JSON object that carries no degraded mark: the server checks its
        # whole index list for every search of the present (searchIndexesMissing), whatever the
        # mode, so a keyword-only probe sees any index still missing. Anything else, an answer it
        # cannot read included, is not ready. Each probe is framed with its time, so the record
        # shows how long the indexes took.
        read = read or (lambda: read_search_degraded(url, self.bearer, timeout=60))
        with self.stage("search-indexes", build=build["name"]):
            while True:
                status, degraded = read()
                if self.public and degraded is not None:
                    degraded = (choice(degraded, quality_run.DEGRADED_REASONS) if degraded in quality_run.DEGRADED_REASONS
                                else phrase("unknown"))
                self.emit("search_indexes", build=build["name"], status=status, degraded=degraded, at=time.time())
                if status == 200 and degraded == "":
                    return
                self.check()
                time.sleep(interval)

    def run_mode(self, build, url, directory, set_path, mode):
        path = directory / f"{mode}.jsonl.gz"
        error_log = directory / f"{mode}.stderr.log"
        build_index = None
        if self.public:
            build_index = build["slot"] if "slot" in build else int(directory.name.removeprefix("build-"))
            mode = choice(mode, quality_run.MODES, "search mode")
            label = message("{}-{}", position("build", build_index, separator="-"), mode)
        else:
            label = f"{self.plan['run_id']}-{directory.name}-{mode}"
        args = [sys.executable, self.tool_tree / "scripts/search-measure/score_set.py", "run",
                "--set", set_path, "--url", url, "--bearer-file", self.token_file,
                "--mode", mode, "--pace", "1", "--label", label, "--out", path, "--commit", build["commit"]]
        if self.public:
            args.append("--worker-diagnostics")
        else:
            args.extend(("--settings", json.dumps(build["rows"])))
        status, _ = self.command(args, capture=True, check=False, error_log=error_log, blind_stderr=self.public)
        if status:
            if self.public:
                detail = worker_failure_fields(self._search_diagnostic)
                build_label = position("build", build_index)
                if detail is not None:
                    source = message("{} {} search", build_label, mode)
                    diagnostic = decode_worker_failure(detail, source=source)
                    raise JobError(public_message=diagnostic.render(),
                                   public_fields=fields(build_index=build_index, search_mode=mode,
                                                        search_failure=detail))
                raise JobError(public_message=message("{} {} search failed (exit {})", build_label, mode, status),
                               public_fields=fields(build_index=build_index, search_mode=mode, exit_status=status))
            with error_log.open("rb") as stream:
                tail = deque(stream, maxlen=1)
            last_line = tail[0].removesuffix(b"\r\n").removesuffix(b"\n") if tail else b""
            name = build["name"]
            if RUN_REFUSAL.fullmatch(last_line):
                raise JobError(f"{name} {mode}: {last_line.decode('ascii')}")
            raise JobError(f"score_set.py run failed for {name} {mode} (status {status})")
        if self.public:
            saved = private_saved_run(path, set_path, build_commit=build["commit"], mode=mode, label=label,
                                      planned_version=self.plan["set"].get("version"))
            public = public_frame("saved_run", build=position("build", build_index), mode=mode)
            self.writer.write(public | {"lines": [{"saved_run": saved.header}, *saved.lines]})
        else:
            saved = quality_run.read_saved_run(path)
            if saved.header["set_version"] >= 3:
                for row in saved.lines:
                    token(row["id"], "saved query id", "query_id")
                    for result in row["results"]:
                        result.update(quality_run.ranking_reference(result))
            self.emit("saved_run", build=build["name"], mode=mode, lines=[{"saved_run": saved.header}, *saved.lines])
        return saved

    def run_script(self, script, build, directory, tree, binary, url):
        path = tree / script["path"]
        values = self.placeholders(build, tree, binary, directory, url)
        env = self.env | {"DATABASE_URL": self.database, "FIXTURE_DATABASE_URL": self.database,
                          "DISPATCH_BENCH_DATABASE_URL": self.database,
                          "DISPATCH_SIGNING_KEY": self.signing_key, "COPY_RUN_URL": url,
                          "COPY_RUN_TOKEN_FILE": str(self.token_file), "DISPATCH_TOKEN_FILE": str(self.token_file)}
        if self.bun is not None:
            env["PATH"] = os.pathsep.join((str(self.bun.parent), env.get("PATH", os.defpath)))
        args = [path, *(expand_placeholders(arg, values) for arg in script["args"])]
        if not os.access(path, os.X_OK):
            interpreter = {".sh": "bash", ".py": sys.executable}.get(path.suffix)
            if interpreter:
                args.insert(0, interpreter)
        script_log = directory / "script.log"
        if self.public:
            status = None
            with (staged_script_files(directory, script.get("files", {})) as inputs,
                  tempfile.TemporaryFile(dir=self.work) as stream):
                try:
                    status, _ = self.command(args, cwd=tree, env=env | inputs, output=stream, check=False)
                finally:
                    self.emit("script", build=build["name"], commit=build["commit"],
                              path=fingerprint(script["path"], "script path"), exit_status=status,
                              **private_log_summary(stream))
            return
        with staged_script_files(directory, script.get("files", {})) as inputs:
            status = None
            try:
                with script_log.open("wb") as stream:
                    status, _ = self.command(args, cwd=tree, env=env | inputs, output=stream, check=False)
            finally:

                # A script's output goes in a frame every build submitter can read. On a run of a
                # copy of production, only a script marked snippet_safe (it runs with --no-snippets,
                # so it prints result identifiers and no item text) may put its output there; any
                # other script reports only its exit status and its line count: no digest either,
                # since a digest of a short output lets a reader confirm a guessed title. A
                # seeded run holds only synthetic text, so it reports the output.
                text = script_log.read_text(encoding="utf-8", errors="replace")
                frame = {"build": build["name"], "commit": build["commit"], "path": script["path"],
                         "exit_status": status}
                if self.seeded or script.get("snippet_safe"):
                    self.emit("script", **frame, output=text)
                else:
                    self.emit("script", **frame, lines=text.count("\n"), redacted=True)

    def seeded_items(self, set_path, runs, url):
        if not self.seeded:
            raise JobError("Item text can be read only on a seeded run")
        with gzip.open(set_path, "rt", encoding="utf-8") as stream:
            rows = iter(jsonl_object_lines(stream, "set", JobError))
            next(rows)
            pooled = {key for _, row in rows for key in row.get("pool", [])}
        blocks = {key: set() for key in pooled}
        for saved in runs:
            for row in saved.lines:
                for result in row["results"]:
                    if result["rank"] > quality_score.TOP:
                        continue
                    key = item_key(result["kind"], result["id"])
                    digests = blocks.setdefault(key, set())
                    if result["kind"] == "document":
                        digest = quality_run.block_reference(result).get("block_sha256")
                        if digest:
                            digests.add(digest)
        reader = ItemReads(ReadOnlyDispatch(base=url, token=self.bearer), self.work / "item-reads")
        items = []
        for key, digests in sorted(blocks.items()):
            self.check()
            prefix, identifier = key.split(":", 1)
            owner = reader.owner(key)
            text = reader.text(key)
            if not owner or text is None:
                raise JobError(f"Seeded item {key} has no owner or text in the read API")
            kind = "document" if prefix == "doc" else prefix
            if self.public:
                choice(kind, ITEM_KINDS, "seeded item kind")
                if not isinstance(owner, str) or not isinstance(text, str) or key != item_key(kind, identifier):
                    raise OutputRefused("invalid seeded item")
                token(identifier, "seeded item identifier", "issue" if kind == "issue" else "uuid")
            item = {"item": key, "kind": kind, "id": identifier, "owner": owner, "text": text}
            if digests:
                item["excerpts"] = {digest: excerpt for digest in sorted(digests)
                                    if (excerpt := reader.text(key, block_sha256=digest)) is not None}
            items.append(item)
        if self.public:
            public = public_frame("items", build=self.active_build) if self.active_build else public_frame("items")
            self.writer.write(public | {"items": items})
        else:
            self.emit("items", items=items)

    def serve(self, index, build, set_path, *, runs=None, last=False, prepare_only=False):
        name, commit = build["name"], build["commit"]
        tree, binary = self.trees[commit], self.binaries[(commit, "dispatch")]
        if self.seeded:
            self.check_seeded_migrations([build])
        if self.public:
            index = build["slot"]
        directory = self.work / ("prepare" if prepare_only else f"build-{index}")
        directory.mkdir()
        log_file = (tempfile.TemporaryFile(dir=self.work) if self.public
                    else nullcontext(directory / "server.log"))
        boot_at = time.monotonic()
        with log_file as log:
            # A path of the unlinked log opens it with a read position of its own.
            counts_log = Path(f"/proc/self/fd/{log.fileno()}") if self.public else log
            try:
                with self.stage("boot", build=name):
                    url = self.boot(build, directory, tree, binary, log)
                if not self.seeded and self.runs_retired_fills(build):
                    with self.stage("retired-fills", build=name):
                        first = None
                        while True:
                            count = self.psql(UNFINISHED_FILLS_SQL)
                            if not count.isdecimal():
                                raise JobError("Cannot read the unfinished fill count")
                            remaining = int(count)
                            if first is None:
                                first = remaining
                            if remaining == 0:
                                break
                            self.check()
                            time.sleep(1)
                        self.emit("retired_fills", build=name, first=first, last=remaining)
                self.coverage(build, url, counts_log, "before")
                seconds = time.monotonic() - boot_at
                self.healthz(build, url)
                with self.stage("embedding-timestamp", build=name):
                    newest = self.psql("SELECT max(embedded_at) FROM public.embeddings;") or None
                    if self.public and newest is not None:
                        newest = public_timestamp(newest)
                self.emit("coverage_ready", build=name, seconds=seconds, newest_embedded_at=newest)
                if not prepare_only:
                    if not self.seeded and (set_path is not None or build["scripts"]):
                        self.wait_for_search_indexes(build, url)
                    self.answer(build, directory, tree, binary, url, counts_log, set_path, runs, last)
            except BaseException:
                if self.server is not None:
                    step = public_step(self.failed_step) if self.public else self.failed_step
                    summary = private_log_summary(log) if self.public else log_summary(log, self.seeded)
                    self.emit("server_failure", build=name, step=step, exit_status=self.server.poll(), **summary)
                raise
            finally:
                if self.server is not None:
                    with self.stage("stop", build=name):
                        stop_child(self.server)
                        self.server = None
        with self.stage("clear-processes", build=name):
            self.psql("DELETE FROM public.server_processes;")
        if self.cache:
            counts = self.cache.counts()
            if self.public:
                counts = public_counts(counts, ("query_upstream", "query_hits", "document_requests"))
            self.emit("cache", build=name, **counts)

    def answer(self, build, directory, tree, binary, url, counts_log, set_path, runs, last):
        name = build["name"]
        if "round_trip" in self.source:
            with self.stage("schema-migrations", build=name):
                self.migration_versions("booted", build=name)
        if set_path is not None:
            for mode in quality_run.MODES:
                if self.public:
                    mode = choice(mode, quality_run.MODES, "search mode")
                with self.stage("search", build=name, mode=mode):
                    runs.append(self.run_mode(build, url, directory, set_path, mode))
        for script in build["scripts"]:
            path = fingerprint(script["path"], "script path") if self.public else script["path"]
            with self.stage("script", build=name, path=path):
                self.run_script(script, build, directory, tree, binary, url)
        self.coverage(build, url, counts_log, "after")
        if last and self.seeded and set_path is not None:
            with self.stage("seeded-items", build=name):
                self.seeded_items(set_path, runs, url)

    def run(self):
        if not self.seeded:
            self.inventory("start")
            if self.source.get("list_only"):
                return
        builds = self.plan["builds"]
        tool, main = self.plan["tool_commit"], self.plan["main_commit"]
        commits = {}
        for build in builds:
            commits.setdefault(build["commit"], build["name"])
        for commit in sorted(commits, key=lambda commit: commit != main):
            if self.public:
                self.active_build = commits[commit]
            self.build(commit, "dispatch", "envoy-dispatch")
        self.active_build = None
        if any("{main_tree}" in arg for build in builds for script in build["scripts"] for arg in script["args"]):
            self.checkout(main)
        # The restore applies main's migration files, and only main's runner reads their format
        # (baselines, replaces lines) as main's server will.
        migrate = self.build(main, "dispatch-migrate")
        restore_identity = next((build["identity"] for build in builds
                                 if build["production_model"] and not build["mark"]), None)
        if self.seeded:
            seed = self.build(self.source.get("seed_commit", tool), "dispatch-seed")
            self.seed(seed, migrate)
            self.check_seeded_migrations(builds)
        else:
            profile = self.plan["profile"]
            self.restore(f"gs://{profile['bucket']}/{profile['export_prefix']}", migrate, restore_identity)
            with self.stage("restored-coverage"):
                counts = json.loads(self.psql(RESTORED_COVERAGE_SQL))
                if self.public:
                    counts = public_counts(counts, ("items", "current", "not_current"))
                self.emit("restored_coverage", **counts)
            self.restored_search_items()
        self.start_services()
        if "round_trip" in self.source:
            self.round_trip(self.source["round_trip"], builds, migrate, restore_identity)
        set_path = None
        if self.plan["set"] is not None:
            with self.stage("decode-set"):
                set_path = set_file(self.work / "set.jsonl.gz", os.environ)
        previous, runs = restore_identity, []
        for index, build in enumerate(builds, 1):
            if self.public:
                self.active_build = build["name"]
            self.prepare_identity(build, previous)
            self.serve(index, build, set_path, runs=runs, last=index == len(builds))
            previous = build["identity"]
        self.active_build = None
        if not self.seeded:
            if set_path is not None:
                self.answers_read_built_indexes(runs)
                self.keyword_hits_present(runs)
            self.inventory("end")
        self.check()

    def restored_search_items(self):
        with self.stage("restored-search-items"):
            restored = json.loads(self.psql(RESTORED_SEARCH_ITEMS_SQL))
            if self.requires_search_fill():
                marker = json.loads(self.psql(
                    "SELECT json_build_object('rows', count(*), 'done', bool_and(done), "
                    "'completed_at', max(completed_at)) FROM public.search_items_fill;"))
                generation = self.marker_generation
                if self.public:
                    generation = int(generation) if generation is not None else None
                    if marker["completed_at"] is not None:
                        marker["completed_at"] = public_timestamp(marker["completed_at"])
                self.emit("search_fill", generation=generation, **marker)
                if marker["rows"] != 1 or marker["done"] is not True:
                    raise JobError("search_items_fill must hold one completed row for this copy")
            counts = {key: public_counts(restored[key], ITEM_KINDS) for key in ("items", "sources")} if self.public else restored
            self.emit("restored_search_items", **counts)
            if not any(restored["items"].values()):
                raise JobError("search_items holds no row: every keyword query of the copy would find "
                               "nothing, whatever its source tables hold")
            empty = sorted(kind for kind, rows in restored["sources"].items()
                           if rows and not restored["items"].get(kind))
            if empty:
                raise JobError(f"search_items holds no row of {', '.join(empty)}, whose source tables "
                               "hold rows: the keyword half would miss them")

    def keyword_hits_present(self, runs):
        # An issue key can return an issue without reading search_items.
        with self.stage("keyword-hits"):
            keyword = [run for run in runs if run.mode == "keywords_only"]
            name = self.plan["main_build"]
            builds = self.plan["builds"]
            probe = name if name is not None else builds[0]["name"]
            place = next((index for index, build in enumerate(builds, 1) if build["name"] == probe), None)
            if self.public and place is not None:
                label = f"build-{builds[place - 1]['slot']}-keywords_only"
            else:
                label = f"{self.plan['run_id']}-build-{place}-keywords_only"
            main = next((run for run in keyword if run.header.get("label") == label), None)
            hits = 0 if main is None else sum(
                1 for line in main.lines if any(result["kind"] != "issue" for result in line["results"]))
            commit = builds[place - 1]["commit"] if place is not None else None
            if self.public:
                name = token(name, "baseline build", "build") if name is not None else None
                commit = output_commit(commit, "baseline commit") if commit is not None else None
            self.emit("keyword_hits", runs=len(keyword), main_build=name, build_commit=commit,
                      queries_with_hits=hits)
            if hits == 0 and self.plan.get("require_keyword_hits", True):
                raise JobError("keyword-only answers on the restored copy hold no hit but issues: "
                               "the run did not exercise restored keyword results",
                               public_message=phrase("keyword-only answers hold no non-issue hit"))

    def answers_read_built_indexes(self, runs):
        # The wait before answering (wait_for_search_indexes) can pass, then an index be dropped and
        # rebuilt, or a later build's server need an index the first did not build. So the run is
        # held to the answers it kept that carry the mark: one answered while the server read
        # around an unbuilt index (degraded=indexes_building) measured that path. A full-mode answer
        # the meaning half already marked carries that mark instead (search.go), so this sees
        # keyword-only answers and unmarked full ones; the wait before each build covers the rest.
        with self.stage("answers-indexed"):
            marked = sum(1 for run in runs for line in run.lines for request in line["requests"]
                         if request.get("degraded") == INDEXES_BUILDING)
            self.emit("answers_indexed", runs=len(runs), indexes_building_answers=marked)
            if marked:
                raise JobError(f"{marked} answers were read around search indexes still being built "
                               f"(degraded={INDEXES_BUILDING})")

    def close(self):
        if self.gateway is not None:
            self.gateway.close()
        if self.cache is not None:
            self.cache.shutdown()
            self.cache.server_close()
            self.cache_thread.join()
        for data in reversed(self.pg_data):
            if (data / "postmaster.pid").exists():
                with (nullcontext(subprocess.DEVNULL) if self.public else self.log.open("ab")) as log:
                    subprocess.run([PG_BIN / "pg_ctl", "-D", data, "-m", "fast", "-w", "stop"],
                                   stdout=log, stderr=log, env=self.env, timeout=20, check=False)


def main(argv=None, *, out=None, scratch=SCRATCH):
    with MEMORY:
        return _main(argv, out=out, scratch=scratch)


def _main(argv=None, *, out=None, scratch=SCRATCH):
    argv = sys.argv[1:] if argv is None else argv
    writer = FrameWriter(sys.stdout if out is None else out)
    stop_heartbeat = None
    job = None
    step = "run-plan"
    public = False
    try:
        from copy_run import decode_run_plan

        if len(argv) != 1:
            raise JobError("The copy Job needs one encoded run plan argument")
        plan = decode_run_plan(argv[0])
        public = bool(plan.get("blind_gate"))
        kind = plan["source"]["kind"]
        if public:
            writer.write(public_frame("start", tool_commit=output_commit(plan["tool_commit"], "tool commit"),
                                      run_id=public_run_id(plan["run_id"]),
                                      source=choice(kind, ("seeded", "export"), "comparison source")))
        else:
            writer.write({"kind": "start", "tool_commit": plan["tool_commit"], "run_id": plan["run_id"],
                          "source": kind})
        stop_heartbeat = start_heartbeat(writer, public=public)
        step = "bootstrap"
        versions = installed_versions(plan)
        if kind != "probe":
            step = "source"
            job = CopyJob(plan, writer, scratch)
        try:
            if job is not None:
                bun = job.prepare_scripts()
                if bun is not None:
                    versions["bun"] = bun
            if public:
                writer.write(public_frame("versions", **public_versions(versions)))
                writer.write(public_frame("resources", **public_resources(resources("bootstrap", scratch, public=True))))
            else:
                writer.write(versions)
                writer.write(resources("bootstrap", scratch))
            if job is None:
                step = "probe"
                run_probe(plan, writer, scratch)
            else:
                job.run()
        finally:
            if job is not None:
                job.close()
    except (Exception, KeyboardInterrupt) as error:
        failed_step = job.failed_step if job else step
        if public:
            detail = {"step": public_step(failed_step)}
            if job is not None and (build := job.failed_build or job.active_build) is not None:
                detail["build"] = build
            if isinstance(error, JobError) and error.public_message is not None:
                detail.update(error.public_fields)
                note = error.public_message
            else:
                note = phrase("worker operation failed")
            writer.write(public_frame("error", message=note, **detail))
        else:
            writer.error(str(error) if isinstance(error, JobError) else type(error).__name__, step=failed_step)
        return 1
    finally:
        if stop_heartbeat is not None:
            stop_heartbeat()
        writer.end()
    return 0


def interrupt(_signal, _frame):
    raise KeyboardInterrupt


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, interrupt)

    with os.fdopen(os.dup(1), "w", encoding="utf-8") as frames:
        os.dup2(2, 1)
        sys.exit(main(out=frames))
