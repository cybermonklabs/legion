#!/usr/bin/env python3
"""Run inside the builds Job and write only CRF1 frames to the container log.

The Job restores the export with corpus-copy.sh as the evaluation account.
A seeded Job that does not call a model service runs as build-no-identity.
"""

import argparse
import base64
import gzip
import hashlib
import io
import json
import os
import platform
import re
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
from contextlib import closing, contextmanager, suppress
from datetime import datetime, timezone
from http.client import HTTPConnection, HTTPException, HTTPSConnection
from pathlib import Path
from urllib.parse import quote, urlencode, urlsplit

import copy_cache
import copy_coverage
import copy_token
import copy_skew
import copy_snapshot
import quality_run
import quality_score
from copy_frames import FrameWriter, start_heartbeat
from copy_rates import CACHE_PORT, DEADLINE_SECONDS, DEFAULT_AZURE_DEPLOYMENT, DEFAULT_SEARCH_ITEMS_VACUUM_TIMEOUT_SECONDS
from dispatch_read import ReadOnlyDispatch
from quality_dispatch import ItemReads, jsonl_object_lines
from quality_set import item_key

SCRATCH = Path("/scratch")
PG_BIN = Path("/usr/lib/postgresql/18/bin")
# The Debian packages whose versions the run record names. The worker image installs them; the
# Job installs nothing. installed_versions reads them.
COPY_RUN_PACKAGES = ("postgresql-18", "postgresql-18-pgvector")
CGROUP = Path("/sys/fs/cgroup")
TOOL_TREE = Path(__file__).resolve().parents[2]
PUBLIC_REPOSITORY = "https://github.com/cybermonklabs/legion.git"
PG_PORT = 55432
PG_COPY_OPTIONS = (f"-h 127.0.0.1 -p {PG_PORT} -c unix_socket_directories= -c dynamic_shared_memory_type=mmap"
                   " -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off")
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
    DISPATCH_TOKEN_FILE COPY_RUN_SKEWED_ITEMS_FILE
""".split()))
PLACEHOLDER = re.compile(
    r"\{(url|database_url|token_file|binary|tree|main_tree|out|gateway_token_file|cache_endpoint|azure_token_file)\}")
# Every submitter in builds can read these frames. Only frame the runner's query ID and failure label.
RUN_REFUSAL = re.compile(
    rb"query [A-Za-z0-9._-]{1,64}: last try "
    rb"(?:[A-Za-z_][A-Za-z0-9_]*(?: [0-9]{3})?|HTTP status [0-9]{3})")
TABLES = tuple((TOOL_TREE / "packages/envoy/scripts/corpus-copy-tables.txt").read_text(encoding="ascii").split())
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
  public.search_coverage_issues, public.search_coverage_filled;
SELECT definition FROM copy_hnsw
\gexec
COMMIT;
"""
# Issue text may have changed between the exports of issues and embeddings.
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
# A search of the present reads search_items alone for its keywords, and refuses with 503 until
# search_items_fill records the fill done. The copy carries both tables from the export night, so
# the Job reads them back after the restore: the fill's rows, and search_items' rows per kind beside
# the rows each of its five kinds is made from (store.searchItemSources): a document is an artifact
# of kind doc with a project, a document_search row and the version that row names.
RESTORED_SEARCH_ITEMS_SQL = """
SELECT json_build_object(
  'fill', (SELECT coalesce(json_agg(done), '[]'::json) FROM public.search_items_fill),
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
    """A failure whose message can go in the container log."""


SEARCH_ITEMS_REFRESH_ERRORS = {
    "search-items-refresh-missing": "public.search_items_refresh does not exist",
    "search-items-refresh-timeout": "search_items_refresh did not finish within the wait limit",
    "search-items-refresh-read": "could not read search_items_refresh",
    "search-items-vacuum-failed": "VACUUM (FULL, ANALYZE) on search_items failed",
    "search-items-vacuum-timeout": "VACUUM (FULL, ANALYZE) on search_items did not finish within its budget",
}


class SearchItemsRefreshError(JobError):
    def __init__(self, build, code):
        self.build, self.code = build, code
        super().__init__(f"{build}: {code}: {SEARCH_ITEMS_REFRESH_ERRORS[code]}")


@contextmanager
def cleanup_preserving_refusal(writer, step):
    refusal = sys.exception()
    try:
        yield
    except (JobError, OSError, subprocess.SubprocessError) as error:
        if not isinstance(refusal, SearchItemsRefreshError):
            raise
        writer.write({"kind": "cleanup_failure", "step": step,
                      "reason": "timeout" if isinstance(error, subprocess.TimeoutExpired) else "failed"})


def installed_versions(plan):
    versions = subprocess.check_output(
        ["dpkg-query", "-W", "-f=${Package}\t${Version}\n", *COPY_RUN_PACKAGES], text=True)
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

    # The tools list uses flat rows. Read only this row, not the manifest as general YAML.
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
        # Stream only the selected regular file; tar member names never become output paths.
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



def resources(step, scratch):
    disk = subprocess.check_output(["df", "-Pk", scratch], text=True).strip()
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
    # Report member names and types. Never frame a value, the signature, or a parse error.
    if len(body) > 16_384:
        raise JobError("Metadata returned an invalid identity token")
    try:
        header, claims = copy_token.decode_jwt(body.strip().decode("ascii"))
    except (UnicodeDecodeError, copy_token.InvalidToken):
        raise JobError("Metadata returned an invalid identity token") from None
    return {"header": {key: type(value).__name__ for key, value in header.items()},
            "claims": {key: type(value).__name__ for key, value in claims.items()}}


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


def local_database(port, name):
    return f"postgresql://postgres@127.0.0.1:{port}/{name}?sslmode=disable"


def job_elapsed():
    # Entry uses exec, so PID 1's start includes package install and the tool checkout.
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
    def __init__(self, plan, writer, scratch, *, tool_tree=TOOL_TREE, work_root=None):
        self.plan, self.writer = plan, writer
        self.work = Path(tempfile.mkdtemp(prefix="copy-run-", dir=work_root or scratch))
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
        self.bun = None
        self.bearer, self.signing_key = secrets.token_hex(32), secrets.token_hex(32)
        self.token_file = self.work / "bearer"
        self.token_file.write_text(self.bearer + "\n", encoding="ascii")
        cache_root = work_root or scratch
        self.env = {key: os.environ[key] for key in INHERITED_JOB_ENV if key in os.environ}
        self.env.update(HOME=str(tool_tree.parent / "home"), TMPDIR=str(self.work),
                        GOCACHE=str(cache_root / "go-cache"), GOPATH=str(cache_root / "go"), GOTOOLCHAIN="auto")
        self.scratch = scratch
        self.skew_file = None
        self.log = self.work / "commands.log"

    def emit(self, kind, **fields):
        if kind == "items" and not self.seeded:
            raise JobError("Item text can be framed only on a seeded run")
        self.writer.write({"kind": kind, **fields})

    @contextmanager
    def stage(self, step, **fields):
        previous, self.step = self.step, step
        started = time.monotonic()
        status = "ok"
        try:
            yield
        except BaseException:
            if self.failed_step == "source":
                self.failed_step = step
            status = "failed"
            raise
        finally:
            self.step = previous
            self.emit("timing", step=step, seconds=time.monotonic() - started, status=status, **fields)
            self.writer.write(resources(step, self.work) | fields)

    def check_gateway(self):
        if self.gateway is not None and self.gateway.failure is not None:
            raise JobError(self.gateway.failure)

    def check(self):
        self.check_gateway()
        if time.monotonic() >= self.deadline:
            raise JobError(f"Run deadline spent during {self.step}")
        if self.server is not None and self.server.poll() is not None:
            raise JobError(f"Build exited during {self.step} (status {self.server.returncode})")

    def command(self, args, *, cwd=None, env=None, sql=None, capture=False, output=None, check=True, error_log=None,
                deadline=None):
        with ((error_log or self.log).open("ab") as log, tempfile.TemporaryFile(dir=self.work) as out,
              tempfile.TemporaryFile(dir=self.work) as stdin):
            if sql is not None:
                stdin.write(sql.encode())
                stdin.seek(0)
            self.check()
            process = subprocess.Popen(args, cwd=cwd, env=self.env if env is None else env,
                                       stdin=stdin, stdout=out if capture else output or log,
                                       stderr=log if output is None else subprocess.STDOUT, start_new_session=True)
            try:
                while True:
                    wait = 1
                    if deadline is not None:
                        wait = min(wait, deadline - time.monotonic())
                        if wait <= 0:
                            raise subprocess.TimeoutExpired(args, 0)
                    self.check()
                    try:
                        status = process.wait(timeout=wait)
                        break
                    except subprocess.TimeoutExpired:
                        pass
                self.check()
            finally:
                stop_child(process)
            if status and check:
                raise JobError(f"{Path(args[0]).name} failed (status {status})")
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
            with self.stage("checkout", commit=commit):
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
            with self.stage("build", commit=commit, program=program):
                # A Dispatch server names the commit it serves on /healthz, as the image build stamps
                # it (packages/envoy/cmd/dispatch/main.go, buildCommit); checkout holds commit to a SHA.
                stamp = ["-ldflags", f"-X main.buildCommit={commit}"] if program == "dispatch" else []
                self.command(["go", "build", *stamp, "-o", target, f"./cmd/{program}"], cwd=tree / "packages/envoy")
            self.binaries[key] = target
        return self.binaries[key]

    def psql(self, sql, *, deadline=None, **variables):
        flags = [f"--set={key}={value}" for key, value in variables.items()]
        return self.command([PG_BIN / "psql", "-XqAt", "--no-password", "--set=ON_ERROR_STOP=1",
                             self.database, *flags], sql=sql, capture=True, deadline=deadline)[1].strip()

    def table_counts(self):
        # Every table of the public schema, the rows migrations write included.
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
            self.command([PG_BIN / "pg_ctl", "-D", data, "-l", data / "postgres.log", "-o", options, "-w", "start"])
            self.command([PG_BIN / "createdb", f"--maintenance-db={local_database(PG_PORT, 'postgres')}", "dispatch_seed"])
        scale = str(self.source["scale"])
        if self.source.get("plan_check"):
            # cp-seed-plan: --plan beside an empty migrated database writes nothing to it.
            with self.stage("seed-plan"):
                self.command([migrate, "--database-url", self.database])
                before = self.table_counts()
                plan = json.loads(self.command([binary, "--plan", "--scale", scale], capture=True)[1])
                self.emit("seed_plan", plan=plan, counts_before=before, counts_after=self.table_counts())
        with self.stage("seed"):
            self.command([binary, "--database-url", self.database, "--scale", scale])

    def restore(self, source, migrate, rewrite, *, port=PG_PORT, data=None):
        profile = self.plan["profile"]
        data = self.work / "restore-pg" if data is None else data
        report = self.work / "restore.jsonl"
        self.pg_data.append(data)
        main = self.checkout(self.plan["main_commit"])
        args = ["bash", self.tool_tree / "packages/envoy/scripts/corpus-copy.sh",
                "--source", source, "--pg-data", data, "--port", str(port), "--pg-bin", PG_BIN,
                "--dispatch-migrate", migrate, "--migrations-dir",
                main / "packages/envoy/internal/dispatch/store/migrations", "--report", report]
        if data.parent != self.work:
            args += ["--pg-log", self.work / "postgres.log"]
        if not self.seeded:
            args += ["--account", profile["google_account"]]
            if self.source.get("night"):
                args += ["--night", self.source["night"]]
        if rewrite:
            args += ["--rewrite-identity", rewrite]
        if self.test.get("omit_table"):
            args += ["--omit-table", self.test["omit_table"]]
        if self.test.get("no_textsearch"):
            args.append("--no-textsearch")
        log = self.work / "restore.log"
        reports = []
        with self.stage("restore"):
            refusal = None
            try:
                status, output = self.command(args, capture=True, check=False, error_log=log)
            finally:
                if report.exists():
                    with report.open(encoding="utf-8") as lines:
                        for row in lines:
                            record = json.loads(row)
                            reports.append(record)
                            self.emit("restore", report=record)
                            if record["kind"] == "refused":
                                refusal = record["message"]
            if status:
                if refusal is not None:
                    raise JobError(refusal)
                raise JobError(f"corpus-copy.sh failed (status {status})")
            expected = local_database(port, "dispatch_corpus")
            if output.splitlines()[-1:] != [f"DATABASE_URL={expected}"]:
                raise JobError("Restore did not return its loopback database URL")
            self.database = expected
            self.emit("copy_ready", seconds=job_elapsed())
        return reports

    def write_skew(self, skew):
        self.skew_file = self.work / "skewed-items.json"
        self.skew_file.write_text(json.dumps(skew) + "\n", encoding="utf-8")
        self.emit("skewed_items", **skew)

    def restore_export(self, migrate, rewrite, *, data=None):
        profile = self.plan["profile"]
        restore = self.restore(f"gs://{profile['bucket']}/{profile['export_prefix']}", migrate, rewrite, data=data)
        night = next(row["night"] for row in restore if row["kind"] == "night" and row["status"] == "selected")
        with self.stage("restored-coverage"):
            coverage = json.loads(self.psql(RESTORED_COVERAGE_SQL))
            self.emit("restored_coverage", **coverage)
        counts = self.restored_search_items()
        with self.stage("skewed-items"):
            skew = copy_skew.collect(self.psql, night, restore)
            self.write_skew(skew)
        return {"version": 1, "export_night": night, "main_commit": self.plan["main_commit"],
                "restore": restore, "restored_coverage": coverage, "restored_search_items": counts,
                "restore_seconds": next(row["seconds"] for row in restore if row["kind"] == "restore_seconds"),
                "skewed_items": skew}

    def start_snapshot(self, disk):
        snapshot = self.source["snapshot"]
        try:
            record = copy_snapshot.validate_record(json.loads((disk / copy_snapshot.RECORD).read_bytes()),
                                                   snapshot=snapshot, night=self.source.get("night"))
        except (OSError, ValueError):
            raise JobError("Missing or invalid snapshot refresh record") from None
        data = disk / "pg"
        self.pg_data.append(data)
        self.database = local_database(PG_PORT, "dispatch_corpus")
        with self.stage("snapshot-postgres"):
            self.command([PG_BIN / "pg_ctl", "-D", data, "-l", self.work / "postgres.log",
                          "-o", PG_COPY_OPTIONS, "-w", "start"])
        with self.stage("restored-coverage"):
            self.emit("restored_coverage", **json.loads(self.psql(RESTORED_COVERAGE_SQL)))
        self.restored_search_items()
        for row in record["restore"]:
            self.emit("restore", report=row)
        self.write_skew(record["skewed_items"])
        self.emit("snapshot_record", record=record)

    def snapshot_disk(self, data, record, pod, snapshot_class, namespace):
        self.command([PG_BIN / "pg_ctl", "-D", data, "-m", "fast", "-w", "stop"])
        snapshot = record["snapshot"]
        record = copy_snapshot.validate_record(record)
        with (data.parent / copy_snapshot.RECORD).open("x", encoding="utf-8") as file:
            json.dump(record, file, allow_nan=False)
            file.flush()
            os.fsync(file.fileno())
        directory = os.open(data.parent, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(directory)
        finally:
            os.close(directory)
        manifest = {"apiVersion": copy_snapshot.API_GROUP + "/v1", "kind": "VolumeSnapshot",
                    "metadata": {"name": snapshot}, "spec": {"volumeSnapshotClassName": snapshot_class,
                                                           "source": {"persistentVolumeClaimName": pod + "-scratch"}}}
        kubectl = ["kubectl", "-n", namespace]

        def read_snapshot(*, allow_absent=False):
            command = kubectl + ["get", copy_snapshot.RESOURCE, snapshot, "-o", "json"]
            if allow_absent:
                command.append("--ignore-not-found")
            result = subprocess.run(command, text=True, capture_output=True, check=True, timeout=30)
            return json.loads(result.stdout) if result.stdout.strip() else None

        created = False
        replacement = None
        try:
            try:
                subprocess.run(kubectl + ["create", "-f", "-"], input=json.dumps(manifest), text=True,
                               capture_output=True, check=True, timeout=30)
                created = True
            except subprocess.TimeoutExpired:
                replacement = read_snapshot(allow_absent=True)
                if replacement is None:
                    raise
                if replacement.get("spec") != manifest["spec"]:
                    raise JobError("Timed-out snapshot create found another source for the same name") from None
                created = True
            while True:
                self.check()
                if replacement is None:
                    replacement = read_snapshot()
                status = replacement.get("status", {})
                if status.get("readyToUse") is True:
                    evidence = {"restore_size": status.get("restoreSize"),
                                "ready_at": datetime.now(timezone.utc).isoformat(), "deleted": []}
                    copy_snapshot.validate_evidence(evidence)
                    break
                if status.get("error"):
                    raise JobError(f"Snapshot controller could not prepare {snapshot}")
                replacement = None
                time.sleep(5)
        except BaseException:
            if not created:
                raise
            with suppress(OSError, subprocess.SubprocessError):
                subprocess.run(kubectl + ["delete", copy_snapshot.RESOURCE, snapshot,
                                          "--ignore-not-found", "--wait=false"],
                               capture_output=True, check=False, timeout=30)
            raise
        evidence["deleted"] = self.prune_snapshots(namespace, replacement=replacement)
        if evidence["deleted"]:
            self.emit("snapshot_rotation", deleted=evidence["deleted"], observed_at=datetime.now(timezone.utc).isoformat())
        self.emit("snapshot_record", record=record, evidence=evidence)

    @staticmethod
    def prune_snapshots(namespace, *, replacement=None):
        now = datetime.now(timezone.utc)
        removed = []
        if replacement is not None:
            keep = replacement["metadata"]["name"]
            keep_night = copy_snapshot.export_night(keep)
            keep_at = copy_snapshot.timestamp(replacement["metadata"]["creationTimestamp"])
        for row in copy_snapshot.snapshots(namespace, run=subprocess.run):
            meta = row["metadata"]
            name = meta["name"]
            night = copy_snapshot.export_night(name)
            if night is None or meta.get("deletionTimestamp"):
                continue
            at = copy_snapshot.timestamp(meta["creationTimestamp"])
            if replacement is None:
                remove = now - at >= copy_snapshot.MAX_AGE
            else:
                remove = (name != keep and night <= keep_night and at <= keep_at
                          and (night, at, name) < (keep_night, keep_at, keep)
                          and row.get("status", {}).get("readyToUse") is True)
            if remove:
                subprocess.run(["kubectl", "-n", namespace, "delete", copy_snapshot.RESOURCE, name,
                                "--ignore-not-found", "--timeout=5m"], capture_output=True, check=True, timeout=310)
                removed.append(name)
        return sorted(removed)

    def refresh(self, name, pod, snapshot_class, namespace):
        ready = copy_snapshot.newest(copy_snapshot.snapshots(namespace, run=subprocess.run), snapshot_class, None,
                                     now=datetime.now(timezone.utc))
        if ready is not None and copy_snapshot.export_night(ready) > self.source["night"]:
            raise JobError("A newer export night already has a ready snapshot")
        commit = self.plan["main_commit"]
        home = self.work / "home"
        home.mkdir()
        self.env.update(HOME=str(home), GOPATH=str(self.work / "go"), GOCACHE=str(self.work / "go-cache"))
        binary = self.build(commit, "dispatch", "envoy-dispatch")
        data = self.scratch / "pg"
        record = self.restore_export(self.build(commit, "dispatch-migrate"), None, data=data) | {"snapshot": name}
        record["restore"] = copy_snapshot.restore_summary(record["restore"])
        build = {"name": "main", "commit": commit,
                 "rows": {"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_EMBEDDER_OFF": "1"}}
        directory = self.work / "index"
        directory.mkdir()
        self.emit("refresh_main_boot", started_at=datetime.now(timezone.utc).isoformat())
        try:
            url = self.boot(build, directory, self.trees[commit], binary, directory / "server.log")
            self.wait_for_search_indexes(build, url)
            self.healthz(build, url)
        finally:
            if self.server is not None:
                stop_child(self.server)
                self.server = None
        self.psql("DELETE FROM public.server_processes;")
        self.snapshot_disk(data, record, pod, snapshot_class, namespace)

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
                self.emit("planted_orphan", table=table, id=deleted)
            dump = self.work / "dump"
            dump.mkdir()
            for table in TABLES:
                self.command([PG_BIN / "pg_dump", "--dbname", self.database, f"--table=public.{table}",
                              "--no-owner", "--no-privileges", "--compress=gzip", "--file", dump / f"{table}.sql.gz"])
            if "omit_version" in options:
                omit_dump_version(dump / "schema_migrations.sql.gz", options["omit_version"])
                self.emit("omitted_migration", version=options["omit_version"])
        self.restore(dump, migrate, rewrite, port=PG_PORT + 1)
        self.migration_versions("restored")

    def migration_versions(self, phase, **fields):
        versions = self.psql("SELECT version FROM public.schema_migrations ORDER BY version;")
        self.emit("schema_migrations", phase=phase, versions=[int(n) for n in versions.splitlines()], **fields)

    def inventory(self, phase):
        with self.stage(f"bucket-{phase}"):
            self.emit("bucket_objects", phase=phase, objects=bucket_objects(self.plan["profile"]))

    def start_services(self):
        if self.plan["gateway_token"] is not None:
            with self.stage("gateway-token"):
                self.gateway_file = GATEWAY_FILE
                self.gateway = GatewayWriter(self.plan, self.gateway_file, lambda row: self.emit("token", **row))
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
            with self.stage("rewrite", build=build["name"], identity=rewrite):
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
        with log.open("wb") as stream:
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
                raise JobError(f"{name} /healthz expected commit {commit}, but got no HTTP response") from None
            if not isinstance(body, dict):
                body = {}
            claimed = body.get("commit")
            # Keep only a commit SHA and a migration number from the response.
            answered_commit = claimed if isinstance(claimed, str) and re.fullmatch(r"[0-9a-fA-F]{40}", claimed) else None
            schema_version = body.get("schema_version")
            self.emit("healthz", build=name, commit=commit, status=status, answered_commit=answered_commit,
                      schema_version=schema_version if type(schema_version) is int else None)
            if status != 200 or answered_commit != commit:
                answered = answered_commit or ("null" if claimed is None else "an invalid commit")
                raise JobError(f"{name} /healthz expected commit {commit}, answered {answered} (HTTP {status})")

    def coverage(self, build, url, phase):
        with self.stage(f"coverage-{phase}", build=build["name"]):
            try:
                answer = copy_coverage.wait_for_coverage(
                    lambda timeout: copy_coverage.read_coverage(url, self.bearer, timeout),
                    build["identity"], self.server.poll,
                    lambda row: self.emit("coverage", build=build["name"], phase=phase, at=time.time(), **row),
                    self.deadline, clock=RunClock(self))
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
                self.emit("search_indexes", build=build["name"], status=status, degraded=degraded, at=time.time())
                if status == 200 and degraded == "":
                    return
                self.check()
                time.sleep(interval)

    def run_mode(self, build, url, directory, set_path, mode):
        path = directory / f"{mode}.jsonl.gz"
        error_log = directory / f"{mode}.stderr.log"
        label = f"{self.plan['run_id']}-{directory.name}-{mode}"
        status, _ = self.command([sys.executable, self.tool_tree / "scripts/search-measure/score_set.py", "run",
                                  "--set", set_path, "--url", url, "--bearer-file", self.token_file,
                                  "--mode", mode, "--pace", "1", "--label", label, "--out", path,
                                  "--commit", build["commit"], "--settings", json.dumps(build["rows"])],
                                 capture=True, check=False, error_log=error_log)
        if status:
            with error_log.open("rb") as stream:
                tail = deque(stream, maxlen=1)
            last_line = tail[0].removesuffix(b"\r\n").removesuffix(b"\n") if tail else b""
            name = build["name"]
            if RUN_REFUSAL.fullmatch(last_line):
                raise JobError(f"{name} {mode}: {last_line.decode('ascii')}")
            raise JobError(f"score_set.py run failed for {name} {mode} (status {status})")
        saved = quality_run.read_saved_run(path)
        self.emit("saved_run", build=build["name"], mode=mode, lines=[{"saved_run": saved.header}, *saved.lines])
        return saved

    def run_script(self, script, build, directory, tree, binary, url):
        path = tree / script["path"]
        values = self.placeholders(build, tree, binary, directory, url)
        env = self.env | {"DATABASE_URL": self.database, "FIXTURE_DATABASE_URL": self.database,
                          "DISPATCH_BENCH_DATABASE_URL": self.database,
                          "DISPATCH_SIGNING_KEY": self.signing_key, "COPY_RUN_URL": url,
                          "COPY_RUN_TOKEN_FILE": str(self.token_file), "DISPATCH_TOKEN_FILE": str(self.token_file)}
        if self.skew_file is not None:
            env["COPY_RUN_SKEWED_ITEMS_FILE"] = str(self.skew_file)
        if self.bun is not None:
            env["PATH"] = os.pathsep.join((str(self.bun.parent), env.get("PATH", os.defpath)))
        args = [path, *(expand_placeholders(arg, values) for arg in script["args"])]
        if not os.access(path, os.X_OK):
            interpreter = {".sh": "bash", ".py": sys.executable}.get(path.suffix)
            if interpreter:
                args.insert(0, interpreter)
        script_log = directory / "script.log"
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
        returned = set()
        top = {}
        for saved in runs:
            for row in saved.lines:
                for result in row["results"]:
                    key = item_key(result["kind"], result["id"])
                    returned.add(key)
                    if result["rank"] <= quality_score.TOP:
                        top.setdefault(key, result)
        reader = ItemReads(ReadOnlyDispatch(base=url, token=self.bearer), self.work / "item-reads")
        items = []
        for key in sorted(top.keys() | (pooled - returned)):
            self.check()
            prefix, identifier = key.split(":", 1)
            hit = top.get(key, {})
            owner = hit.get("owner") or reader.owner(key)
            text = reader.text(key, block_id=hit.get("block_id"))
            if not owner or text is None:
                raise JobError(f"Seeded item {key} has no owner or text in the read API")
            items.append({"item": key, "kind": "document" if prefix == "doc" else prefix,
                          "id": identifier, "owner": owner, "text": text})
        self.emit("items", items=items)

    # Both steps must leave time to stop psql, Dispatch and PostgreSQL and frame a refusal.
    SEARCH_ITEMS_CLEANUP_RESERVE_SECONDS = 60

    def refresh_search_items(self, build, *, interval=30):
        name = build["name"]
        now = time.monotonic()
        deadline = min(now + self.plan["search_items_refresh_timeout_seconds"],
                       self.deadline - self.SEARCH_ITEMS_CLEANUP_RESERVE_SECONDS)
        with self.stage("search-items-refresh", build=name):
            if deadline <= now:
                raise SearchItemsRefreshError(name, "search-items-refresh-timeout")
            try:
                exists = self.psql("SELECT to_regclass('public.search_items_refresh') IS NOT NULL;",
                                   deadline=deadline)
                if exists != "t":
                    if exists == "f":
                        raise SearchItemsRefreshError(name, "search-items-refresh-missing")
                    raise SearchItemsRefreshError(name, "search-items-refresh-read")
                while True:
                    if time.monotonic() >= deadline:
                        raise SearchItemsRefreshError(name, "search-items-refresh-timeout")
                    done = self.psql("SELECT coalesce(bool_and(done), false) FROM public.search_items_refresh;",
                                     deadline=deadline)
                    if time.monotonic() >= deadline:
                        raise SearchItemsRefreshError(name, "search-items-refresh-timeout")
                    if done == "t":
                        break
                    if done != "f":
                        raise SearchItemsRefreshError(name, "search-items-refresh-read")
                    time.sleep(min(interval, max(0, deadline - time.monotonic())))
            except SearchItemsRefreshError:
                raise
            except subprocess.TimeoutExpired:
                raise SearchItemsRefreshError(name, "search-items-refresh-timeout") from None
            except JobError:
                if time.monotonic() >= deadline:
                    raise SearchItemsRefreshError(name, "search-items-refresh-timeout") from None
                raise SearchItemsRefreshError(name, "search-items-refresh-read") from None
        with self.stage("search-items-vacuum", build=name):
            budget = self.plan.get("search_items_vacuum_timeout_seconds", DEFAULT_SEARCH_ITEMS_VACUUM_TIMEOUT_SECONDS)
            now = time.monotonic()
            deadline = min(now + budget, self.deadline - self.SEARCH_ITEMS_CLEANUP_RESERVE_SECONDS)
            if deadline <= now:
                raise SearchItemsRefreshError(name, "search-items-vacuum-timeout")
            timeout_ms = int((deadline - now) * 1000) + 1
            try:
                # pg_textsearch 1.5.1 can misbuild partial indexes with parallel maintenance.
                self.psql("SET max_parallel_maintenance_workers = 0;\n"
                          f"SET statement_timeout = {timeout_ms};\n"
                          "VACUUM (FULL, ANALYZE) public.search_items;", deadline=deadline)
            except subprocess.TimeoutExpired:
                raise SearchItemsRefreshError(name, "search-items-vacuum-timeout") from None
            except JobError:
                code = "search-items-vacuum-timeout" if time.monotonic() >= deadline else "search-items-vacuum-failed"
                raise SearchItemsRefreshError(name, code) from None
            else:
                if time.monotonic() >= deadline:
                    raise SearchItemsRefreshError(name, "search-items-vacuum-timeout")

    def serve(self, index, build, set_path, *, runs=None, last=False, prepare_only=False):
        name, commit = build["name"], build["commit"]
        tree, binary = self.trees[commit], self.binaries[(commit, "dispatch")]
        directory = self.work / ("prepare" if prepare_only else f"build-{index}")
        directory.mkdir()
        log = directory / "server.log"
        boot_at = time.monotonic()
        try:
            with self.stage("boot", build=name):
                url = self.boot(build, directory, tree, binary, log)
            self.coverage(build, url, "before")
            seconds = time.monotonic() - boot_at
            # Boot returns when the port file exists. Coverage waits until Dispatch serves.
            self.healthz(build, url)
            with self.stage("embedding-timestamp", build=name):
                newest = self.psql("SELECT max(embedded_at) FROM public.embeddings;") or None
            self.emit("coverage_ready", build=name, seconds=seconds, newest_embedded_at=newest)
            if not prepare_only:
                if build.get("rewrites_search_items"):
                    self.refresh_search_items(build)
                # Only a build that answers the set or runs a script searches; the others skip the wait.
                if not self.seeded and (set_path is not None or build["scripts"]):
                    self.wait_for_search_indexes(build, url)
                self.answer(build, directory, tree, binary, url, set_path, runs, last)
        except BaseException:
            if self.server is not None:
                self.emit("server_failure", build=name, step=self.failed_step, exit_status=self.server.poll(),
                          **log_summary(log, self.seeded))
            raise
        finally:
            if self.server is not None:
                with cleanup_preserving_refusal(self.writer, "stop"):
                    with self.stage("stop", build=name):
                        stop_child(self.server)
                self.server = None
        with self.stage("clear-processes", build=name):
            self.psql("DELETE FROM public.server_processes;")
        if self.cache:
            self.emit("cache", build=name, **self.cache.counts())

    def answer(self, build, directory, tree, binary, url, set_path, runs, last):
        name = build["name"]
        if "round_trip" in self.source:
            with self.stage("schema-migrations", build=name):
                self.migration_versions("booted", build=name)
        if set_path is not None:
            for mode in quality_run.MODES:
                with self.stage("search", build=name, mode=mode):
                    runs.append(self.run_mode(build, url, directory, set_path, mode))
        for script in build["scripts"]:
            with self.stage("script", build=name, path=script["path"]):
                self.run_script(script, build, directory, tree, binary, url)
        self.coverage(build, url, "after")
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
        commits = dict.fromkeys(build["commit"] for build in builds)
        for commit in sorted(commits, key=lambda commit: commit != main):
            self.build(commit, "dispatch", "envoy-dispatch")
        if any("{main_tree}" in arg for build in builds for script in build["scripts"] for arg in script["args"]):
            self.checkout(main)
        restore_identity = next((build["identity"] for build in builds
                                 if build["production_model"] and not build["mark"]), None)
        if self.source.get("snapshot"):
            self.start_snapshot(self.scratch)
            restore_identity = None
        else:
            migrate = self.build(main, "dispatch-migrate")
            if self.seeded:
                seed = self.build(self.source.get("seed_commit", tool), "dispatch-seed")
                self.seed(seed, migrate)
            else:
                self.restore_export(migrate, restore_identity)
        self.start_services()
        if "round_trip" in self.source:
            self.round_trip(self.source["round_trip"], builds, migrate, restore_identity)
        set_path = None
        if self.plan["set"] is not None:
            with self.stage("decode-set"):
                set_path = set_file(self.work / "set.jsonl.gz", os.environ)
        previous, runs = restore_identity, []
        for index, build in enumerate(builds, 1):
            self.prepare_identity(build, previous)
            self.serve(index, build, set_path, runs=runs, last=index == len(builds))
            previous = build["identity"]
        if not self.seeded:
            if set_path is not None:
                self.answers_read_built_indexes(runs)
                self.keyword_hits_present(runs)
            self.inventory("end")
        self.check()

    def restored_search_items(self):
        # The copy is searchable only if it carried production's search_items and a fill recorded
        # done: an empty or partial search_items answers every keyword query with less than
        # production holds, and a fill not done answers every search with 503. Refuse before any
        # build boots, so the run spends no index build or embedding on such a copy.
        with self.stage("restored-search-items"):
            restored = json.loads(self.psql(RESTORED_SEARCH_ITEMS_SQL))
            self.emit("restored_search_items", **restored)
            self.check_restored_search_items(restored)
            return restored

    @staticmethod
    def check_restored_search_items(restored):
        fill = restored["fill"]
        if not isinstance(fill, list) or len(fill) != 1 or fill[0] is not True:
            raise JobError("search_items_fill holds no single row with done: every search of the copy would refuse with 503")
        if any(type(n) is not int or n < 0 for counts in (restored["items"], restored["sources"])
               for n in counts.values()):
            raise JobError("restored_search_items contains an invalid count")
        if set(restored["sources"]) != set(quality_run.SEARCH_KINDS):
            raise JobError("restored_search_items lacks source counts for a search kind")
        empty = sorted(kind for kind, rows in restored["sources"].items()
                       if rows and not restored["items"].get(kind))
        if empty:
            raise JobError(f"search_items holds no row of {', '.join(empty)}, whose source tables "
                           "hold rows: the keyword half would miss them")

    def keyword_hits_present(self, runs):
        # The keyword half of the comparison must have found something on the restored copy, or it
        # measured nothing and a worse build shows no loss. The hits counted are main's build's
        # keyword-only hits of any kind but issue: those come only through search_items, while an
        # issue hit can come from the named-key arm, which reads issues directly and answers a
        # query that is only a key (the set's key class) even with search_items empty. Main's
        # build is the plan's (copy_run.main_build), the one the run record's keyword control reads,
        # found by its place in the plan, which its runs' labels carry (run_mode).
        with self.stage("keyword-hits"):
            keyword = [run for run in runs if run.mode == "keywords_only"]
            name = self.plan["main_build"]
            place = next((index for index, build in enumerate(self.plan["builds"], 1) if build["name"] == name), None)
            label = f"{self.plan['run_id']}-build-{place}-keywords_only"
            main = next((run for run in keyword if run.header.get("label") == label), None)
            hits = 0 if main is None else sum(
                1 for line in main.lines if any(result["kind"] != "issue" for result in line["results"]))
            commit = self.plan["builds"][place - 1]["commit"] if place else None
            self.emit("keyword_hits", runs=len(keyword), main_build=name, build_commit=commit,
                      queries_with_hits=hits)
            if hits == 0:
                raise JobError("main's keyword-only answers on the restored copy hold no hit but issues: "
                               "search_items is empty or unread")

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
                with self.log.open("ab") as log:
                    subprocess.run([PG_BIN / "pg_ctl", "-D", data, "-m", "fast", "-w", "stop"],
                                   stdout=log, stderr=log, env=self.env, timeout=20, check=False)


def refresh_plan(argv, tool_tree, *, on_namespace=lambda _: None):
    from copy_run import load_profile

    parser = argparse.ArgumentParser(prog="copy_run_job.py refresh")
    parser.add_argument("--profile", required=True, type=Path)
    parser.add_argument("--night", required=True)
    args = parser.parse_args(argv)
    profile = load_profile(args.profile)
    on_namespace(profile["namespace"])
    if "snapshot_class" not in profile:
        raise JobError("profile.snapshot_class is required for refresh")
    pod = os.environ.get("POD_NAME", "")
    name = f"dispatch-eval-copy-{args.night}-{os.environ.get('POD_UID', '')}"
    if not re.fullmatch(r"[a-z0-9](?:[a-z0-9-]*[a-z0-9])?", pod) or copy_snapshot.export_night(name) != args.night:
        raise JobError("refresh requires a dated export and the Pod's name and UID")
    tool = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=tool_tree, text=True, timeout=5).strip()
    try:
        main, ref = subprocess.check_output(["git", "ls-remote", "--exit-code", PUBLIC_REPOSITORY, "refs/heads/main"],
                                            cwd=tool_tree, text=True, timeout=30).split()
    except subprocess.TimeoutExpired:
        raise JobError("Timed out looking up main for the refresh") from None
    if ref != "refs/heads/main" or not all(re.fullmatch(r"[0-9a-f]{40}", sha) for sha in (tool, main)):
        raise JobError("refresh could not resolve the tool commit and main")
    plan = {"tool_commit": tool, "main_commit": main, "run_id": name, "profile": profile,
            "source": {"kind": "export", "night": args.night}, "test": {}}
    return plan, (name, pod, profile["snapshot_class"], profile["namespace"])


def main(argv=None, *, out=None, scratch=SCRATCH):
    with MEMORY:
        return _main(argv, out=out, scratch=scratch)


def _main(argv=None, *, out=None, scratch=SCRATCH):
    argv = sys.argv[1:] if argv is None else argv
    writer = FrameWriter(sys.stdout if out is None else out)
    stop_heartbeat = None
    job = None
    step = "run-plan"
    refresh_namespace = None
    status = 0

    def remember_namespace(namespace):
        nonlocal refresh_namespace
        refresh_namespace = namespace

    try:
        refresh = None
        if argv[:1] == ["refresh"]:
            plan, refresh = refresh_plan(argv[1:], TOOL_TREE, on_namespace=remember_namespace)
        else:
            from copy_run import decode_run_plan

            if len(argv) != 1:
                raise JobError("The copy Job needs one encoded run plan argument")
            plan = decode_run_plan(argv[0])
        stop_heartbeat = start_heartbeat(writer)
        kind = plan["source"]["kind"]
        writer.write({"kind": "start", "tool_commit": plan["tool_commit"],
                      "run_id": plan["run_id"], "source": "refresh" if refresh else kind})
        step = "bootstrap"
        versions = installed_versions(plan)
        if kind != "probe":
            step = "source"
            work_root = Path("/work") if refresh else None
            if work_root is not None and (work_root.stat().st_dev == scratch.stat().st_dev
                                          or TOOL_TREE.is_relative_to(scratch.resolve())):
                raise JobError("Refresh work storage and tool checkout must be separate from the snapshot claim")
            job = CopyJob(plan, writer, scratch, work_root=work_root)
        try:
            if job is not None and refresh is None:
                bun = job.prepare_scripts()
                if bun is not None:
                    versions["bun"] = bun
            writer.write(versions)
            writer.write(resources("bootstrap", scratch))
            if job is None:
                step = "probe"
                run_probe(plan, writer, scratch)
            elif refresh is not None:
                job.refresh(*refresh)
            else:
                job.run()
        finally:
            if job is not None:
                with cleanup_preserving_refusal(writer, "job-close"):
                    job.close()
    except SearchItemsRefreshError as error:
        writer.write({"kind": "build_refused", "build": error.build, "code": error.code})
        status = 1
    except JobError as error:
        writer.error(str(error), step=job.failed_step if job else step)
        status = 1
    except (Exception, KeyboardInterrupt) as error:
        writer.error(type(error).__name__, step=job.failed_step if job else step)
        status = 1
    finally:
        if refresh_namespace is not None:
            try:
                CopyJob.prune_snapshots(refresh_namespace)
            except (OSError, ValueError, KeyError, subprocess.SubprocessError):
                writer.error("Could not sweep expired snapshots", step="snapshot-expiry")
                status = 1
        if stop_heartbeat is not None:
            stop_heartbeat()
        writer.end()
    return status


def interrupt(_signal, _frame):
    raise KeyboardInterrupt


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, interrupt)
    # Save stdout for FrameWriter. Send other Python and child output to the bootstrap log.
    with os.fdopen(os.dup(1), "w", encoding="utf-8") as frames:
        os.dup2(2, 1)
        sys.exit(main(out=frames))
