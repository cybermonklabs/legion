"""Exercise corpus-copy.sh on PostgreSQL 18.

SEARCH_MEASURE_TEST_DISPATCH_MIGRATE names a built dispatch-migrate, absolute or repository-relative.
PGBIN selects PostgreSQL's programs. Restore tests create their future schema fixtures in scratch,
so they also run before those schemas ship. CorpusServerTest takes no schema fixture: it restores with
this tree's own migrations and starts this tree's server, which SEARCH_MEASURE_TEST_DISPATCH names.
"""

import gzip
import hashlib
import json
import os
import shutil
import socket
import sys
import tempfile
import time
import unittest
from contextlib import contextmanager
from pathlib import Path
from unittest.mock import patch

import copy_run_job as job
from copy_run_job_test import JobFixture

ROOT = job.TOOL_TREE
EXPORT = ROOT / "packages/envoy/scripts/testdata/corpus-copy/pgdump"
MODEL = "dev:stored-model"
OWNER = "00000000-0000-4000-8000-000000000001"
VECTOR = "[" + ",".join(["1", *["0"] * 1535]) + "]"
NULL = r"\N"
VECTOR_COLUMNS = ("kind", "id", "text_snapshot", "content_hash", "embedded_hash", "model", "embedding", "covers",
                  "project_key", "dead", "dead_model")
QUEUE_COLUMNS = ("kind", "id", "text_snapshot", "content_hash", "covers", "project_key", "attempt_count",
                 "confirmed_failures", "next_attempt_at", "dead", "dead_model", "pending_since")
OLDER, NEWER = "The older text of the first window", "The newer text of the first window"
CURL = """
import pathlib, sys, urllib.parse
url = next(argument for argument in sys.argv if argument.startswith("http"))
if url.endswith("/email"):
    print({account!r}, end="")
elif url.endswith("/token"):
    print('{{"access_token": "example"}}')
elif "alt=media" in url:
    name = urllib.parse.unquote(urllib.parse.urlsplit(url).path).rsplit("/", 1)[1]
    output = pathlib.Path(sys.argv[sys.argv.index("--output") + 1])
    output.write_bytes((pathlib.Path({night!r}) / name).read_bytes())
else:
    print({listing!r})
"""

PREPARATION_VERSION = 20261229073104
FIXTURE_PREPARATION = 20991231000000
FIXTURE_SWITCH = 20991231000001
MEMBERSHIP_REPAIR_VERSION = 20261229174720
FIXTURE_REMOVAL = 20991231000002
PREPARATION_SQL = """
CREATE TABLE public.search_upkeep_switched (id boolean PRIMARY KEY DEFAULT true CHECK (id));
CREATE FUNCTION public.search_upkeep_has_switched() RETURNS boolean LANGUAGE sql STABLE
AS 'SELECT EXISTS (SELECT FROM public.search_upkeep_switched)';
CREATE FUNCTION public.search_upkeep_record_switch() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  INSERT INTO public.search_upkeep_switched VALUES (true) ON CONFLICT DO NOTHING;
  RETURN NULL;
END $$;
CREATE TRIGGER search_upkeep_state_switched
AFTER INSERT OR UPDATE OF activated_at ON public.search_upkeep_state
FOR EACH ROW WHEN (new.activated_at IS NOT NULL) EXECUTE FUNCTION public.search_upkeep_record_switch();
INSERT INTO public.search_upkeep_switched SELECT true FROM public.search_upkeep_state WHERE activated_at IS NOT NULL;
"""
SWITCH_SQL = """
CREATE OR REPLACE FUNCTION public.search_upkeep_kept_triggers_stand() RETURNS boolean
LANGUAGE sql STABLE AS $$
  SELECT NOT public.search_upkeep_has_switched() AND EXISTS (
    SELECT FROM pg_catalog.pg_trigger
    WHERE tgrelid = 'public.issues'::regclass AND tgname = 'issues_embeddings_enqueue')
$$;
"""
REMOVAL_SQL = """
DROP TRIGGER issues_embeddings_enqueue ON public.issues;
DROP TRIGGER artifact_versions_issue_embeddings_enqueue ON public.artifact_versions;
DROP TRIGGER search_coverage_issues_rows ON public.issues;
DROP TRIGGER search_coverage_issues_truncate ON public.issues;
DROP TRIGGER search_coverage_artifacts_rows ON public.artifacts;
DROP TRIGGER search_coverage_artifacts_truncate ON public.artifacts;
DROP TRIGGER search_coverage_artifact_versions_rows ON public.artifact_versions;
DROP TRIGGER search_coverage_artifact_versions_insert ON public.artifact_versions;
DROP TRIGGER search_coverage_artifact_versions_delete ON public.artifact_versions;
DROP TRIGGER search_coverage_artifact_versions_truncate ON public.artifact_versions;
DROP TRIGGER search_coverage_embeddings_insert ON public.embeddings;
DROP TRIGGER search_coverage_embeddings_update ON public.embeddings;
DROP TRIGGER search_coverage_embeddings_delete ON public.embeddings;
DROP TRIGGER search_coverage_embeddings_truncate ON public.embeddings;
DROP TRIGGER search_coverage_components_insert ON public.components;
DROP TRIGGER search_coverage_components_delete ON public.components;
DROP TRIGGER search_coverage_components_truncate ON public.components;
DROP TRIGGER search_coverage_check_results_insert ON public.check_results;
DROP TRIGGER search_coverage_check_results_delete ON public.check_results;
DROP TRIGGER search_coverage_check_results_truncate ON public.check_results;
DROP TRIGGER search_coverage_handoffs_insert ON public.handoffs;
DROP TRIGGER search_coverage_handoffs_delete ON public.handoffs;
DROP TRIGGER search_coverage_handoffs_truncate ON public.handoffs;
DROP TRIGGER search_coverage_issue_classes ON public.search_coverage_issues;
DROP TRIGGER server_processes_search_upkeep_off ON public.server_processes;
DROP FUNCTION public.embeddings_enqueue_issue();
DROP FUNCTION public.embeddings_enqueue_issue_spec();
DROP FUNCTION public.embeddings_enqueue(text, text, text);
DROP FUNCTION public.embeddings_enqueue_window(text, text, text, text[]);
DROP FUNCTION public.search_coverage_issues_refresh();
DROP FUNCTION public.search_coverage_artifacts_refresh();
DROP FUNCTION public.search_coverage_artifact_versions_refresh();
DROP FUNCTION public.search_coverage_count_rows();
DROP FUNCTION public.search_coverage_count_embeddings();
DROP FUNCTION public.search_coverage_truncated();
DROP FUNCTION public.search_coverage_issue_classes();
DROP FUNCTION public.search_coverage_issue_refresh(text);
DROP FUNCTION public.search_coverage_issue_inputs(text, timestamptz, text, xid);
DROP FUNCTION public.search_upkeep_off();
DROP TABLE public.search_coverage_counts;
DROP TABLE public.search_coverage_deltas;
DROP TABLE public.search_coverage_issues;
DROP INDEX public.embeddings_pending;
DROP INDEX public.embeddings_window_unembedded_since;
DROP INDEX public.embeddings_window_embedded_since;
DROP INDEX public.embeddings_dead_model;
ALTER TABLE public.embeddings
  DROP COLUMN next_attempt_at,
  DROP COLUMN attempt_count,
  DROP COLUMN confirmed_failures,
  DROP COLUMN dead,
  DROP COLUMN dead_model;
DROP TABLE public.embedding_issue_sources;
"""
DEV_MODEL = "dev:hashed-words-v1"
# The dev embedder gives each word one of 1536 places; these are the places of "issue" and "example".
DEV_VECTOR = "577:0.70710677 674:0.70710677"
# A server that does not finish fails its test, and prints its log, inside the target's 60 seconds.
SERVING_SECONDS = 25
# A waiting row that is not due stays in the queue while a server only removes the older upkeep.
NOT_DUE = "2099-01-01 00:00:00+00"
OLDER_UPKEEP_SQL = """
SELECT 'trigger ' || tgname FROM pg_trigger
WHERE NOT tgisinternal AND (tgname ~ '^search_coverage_' OR tgname IN (
  'issues_embeddings_enqueue', 'artifact_versions_issue_embeddings_enqueue', 'server_processes_search_upkeep_off'))
UNION ALL
SELECT 'function ' || proname FROM pg_proc
WHERE pronamespace = 'public'::regnamespace AND proname ~ '^(search_coverage_|embeddings_enqueue|search_upkeep_off$)'
UNION ALL
SELECT 'relation ' || relname FROM pg_class
WHERE relnamespace = 'public'::regnamespace AND (relname ~ '^search_coverage_' OR relname IN (
  'embedding_issue_sources', 'embeddings_pending', 'embeddings_window_unembedded_since',
  'embeddings_window_embedded_since', 'embeddings_dead_model'))
UNION ALL
SELECT 'column ' || attname FROM pg_attribute
WHERE attrelid = 'public.embeddings'::regclass AND NOT attisdropped
  AND attname IN ('next_attempt_at', 'attempt_count', 'confirmed_failures', 'dead', 'dead_model')
ORDER BY 1;
"""


def digest(text):
    return hashlib.sha256(text.encode()).hexdigest()


def stored(block, text):
    return ["document_block", f"{OWNER}#{block}", text, digest(text), digest(text), MODEL, VECTOR,
            f"{{{block}}}", "ACME", "f", NULL]


def queued(block, text, *, dead=False):
    return ["document_block", f"{OWNER}#{block}", text, digest(text), f"{{{block}}}", "ACME", "2", "1",
            "2026-12-28 10:05:00+00", *(["t", MODEL] if dead else ["f", NULL]), "2026-12-28 10:00:00+00"]


VECTORS = [
    ["issue", "ACME-1", "Example issue", digest("Example issue"), *[NULL] * 4, "ACME", "f", NULL],
    stored("b1", OLDER),
    stored("b2", "The unchanged text of the second window"),
    ["document_block", f"{OWNER}#b5", "A text that no try embeds", digest("A text that no try embeds"),
     *[NULL] * 3, "{b5}", "ACME", "t", MODEL],
]
WAITING = [queued("b1", NEWER), queued("b3", "The text of a new window"),
           queued("b4", "A new text that no try embeds", dead=True)]
CURRENT = "Example issue"
SKEWED = ["issue", "ACME-1", OLDER, digest(OLDER), digest(OLDER), DEV_MODEL, VECTOR, NULL, "ACME", "f", NULL]


def write_dump(night, file, *tables):
    lines = []
    for table, columns, rows in tables:
        lines += [f"COPY public.{table} ({', '.join(columns)}) FROM stdin;", *("\t".join(row) for row in rows), "\\.", ""]
    (night / f"{file}.sql.gz").write_bytes(gzip.compress("\n".join(lines).encode()))


def vectors(rows=VECTORS, columns=VECTOR_COLUMNS):
    return "embeddings", columns, rows


def queue(rows):
    return "embedding_queue", QUEUE_COLUMNS, rows


def record(switched):
    return "search_upkeep_switched", ("id",), [["t"]] if switched else []


class CorpusFixture(JobFixture):
    def setUp(self):
        migrate = os.environ.get("SEARCH_MEASURE_TEST_DISPATCH_MIGRATE")
        if not migrate:
            missing = "no dispatch-migrate binary: set SEARCH_MEASURE_TEST_DISPATCH_MIGRATE"
            if "TEST_SRCDIR" in os.environ or os.environ.get("GITHUB_ACTIONS") == "true":
                self.fail(missing + "; under Bazel or GITHUB_ACTIONS a test this run cannot serve fails, never skips")
            self.skipTest(missing)
        super().setUp()
        self.migrate = ROOT / migrate
        self.enterContext(patch.object(job, "PG_BIN", Path(os.environ.get("PGBIN", job.PG_BIN))))
        self.prepare_migrations()

    def prepare_migrations(self):
        self.restore_tree = self.scratch / "restore-tree"
        migrations = self.restore_tree / job.MIGRATIONS_DIR
        migrations.mkdir(parents=True)
        for source in (ROOT / job.MIGRATIONS_DIR).iterdir():
            if int(source.name.split("_")[0]) < PREPARATION_VERSION:
                shutil.copyfile(source, migrations / source.name)
        self.versions_before_switch = job.build_migration_versions(self.restore_tree)
        for version, name, text in (
            (FIXTURE_PREPARATION, "corpus_switch_record", PREPARATION_SQL),
            (FIXTURE_SWITCH, "corpus_switch_probe", SWITCH_SQL),
            (FIXTURE_REMOVAL, "corpus_metadata_removal",
             REMOVAL_SQL + "UPDATE public.search_upkeep_state SET marking = true;"),
        ):
            (migrations / f"{version}_{name}.up.sql").write_text(text, encoding="utf-8")
        self.prepared_versions = self.versions_before_switch | {FIXTURE_PREPARATION}
        self.versions = self.prepared_versions | {FIXTURE_SWITCH}
        self.removal_versions = self.versions | {FIXTURE_REMOVAL}

    def night(self, versions, *embeddings_dump):
        night = Path(tempfile.mkdtemp(prefix="night-", dir=self.scratch))
        for dump in EXPORT.iterdir():
            (night / dump.name).write_bytes(dump.read_bytes())
        write_dump(night, "schema_migrations",
                   ("schema_migrations", ("version",), [[str(version)] for version in sorted(versions)]))
        write_dump(night, "embedder_active",
                   ("embedder_active", ("one", "identity", "since"), [["t", MODEL, "2026-12-01 00:00:00+00"]]))
        write_dump(night, "embeddings", *embeddings_dump)
        if FIXTURE_REMOVAL in versions:
            (night / "embedding_issue_sources.sql.gz").unlink()
        return night

    def restore(self, source, rewrite=None):
        run = job.CopyJob(self.plan, self.writer, self.scratch, tool_tree=ROOT)
        self.addCleanup(run.close)
        run.trees[self.commit] = self.restore_tree
        with socket.create_server(("127.0.0.1", 0)) as free:
            port = free.getsockname()[1]
        try:
            run.restore(source, self.migrate, rewrite, port=port)
        except job.JobError as error:
            self.assertFalse((run.work / "restore-pg/postmaster.pid").exists())
            return run, str(error)
        return run, None

    def waiting(self, run):
        rows = run.psql(f"SET TimeZone = 'UTC';\nCOPY (SELECT {', '.join(QUEUE_COLUMNS)} FROM public.embedding_queue"
                        " ORDER BY kind, id) TO STDOUT;")
        return [row.split("\t") for row in rows.splitlines()]

    def coverage(self, run):
        counts = json.loads(run.psql(job.RESTORED_COVERAGE_SQL))
        return counts["items"], counts["current"], counts["not_current"]

    def assert_removed(self, run):
        self.assertEqual(run.psql("""
SELECT name FROM unnest(ARRAY[
  'search_coverage_counts', 'search_coverage_deltas', 'search_coverage_issues', 'embedding_issue_sources',
  'embeddings_pending', 'embeddings_window_unembedded_since', 'embeddings_window_embedded_since',
  'embeddings_dead_model'
]) AS name WHERE to_regclass('public.' || name) IS NOT NULL;
"""), "")
        self.assertEqual(run.psql("""
SELECT attname FROM pg_attribute WHERE attrelid = 'public.embeddings'::regclass AND NOT attisdropped
  AND attname IN ('next_attempt_at', 'attempt_count', 'confirmed_failures', 'dead', 'dead_model');
"""), "")
        self.assertEqual(run.psql("SELECT to_regprocedure('public.embeddings_enqueue(text,text,text)') IS NULL,"
                                  " to_regprocedure('public.search_coverage_count_embeddings()') IS NULL,"
                                  " to_regprocedure('public.search_upkeep_off()') IS NULL;"), "t|t|t")

    def round_trip(self, source, *, columns=VECTOR_COLUMNS, expected=VECTORS, rewrite=None):
        copied = job.CopyJob(self.plan, self.writer, self.scratch, tool_tree=ROOT)
        self.addCleanup(copied.close)
        copied.trees[self.commit] = self.restore_tree
        copied.database = source.database
        with socket.create_server(("127.0.0.1", 0)) as free:
            port = free.getsockname()[1]
        with patch.object(job, "PG_PORT", port - 1):
            copied.round_trip({}, [], self.migrate, rewrite)
        self.assertNotEqual(copied.database, source.database)
        rows = copied.psql(f"COPY (SELECT {', '.join(columns)} FROM public.embeddings"
                           " ORDER BY kind, id) TO STDOUT;")
        self.assertEqual([row.split("\t") for row in rows.splitlines()],
                         sorted(expected, key=lambda row: (row[0], row[1])))
        return copied


class CorpusCopyTest(CorpusFixture):
    def test_a_switched_night_keeps_its_waiting_text_and_its_switch_record_through_a_reset(self):
        run, refusal = self.restore(self.night(self.versions, vectors(), queue(WAITING), record(True)))
        self.assertIsNone(refusal)
        self.assertEqual(self.waiting(run), WAITING)
        switched = "SELECT public.search_upkeep_has_switched(), public.search_upkeep_kept_triggers_stand();"
        self.assertEqual(run.psql(switched), "t|f")
        self.assertEqual(self.coverage(run), (6, 1, 5))

        run.psql("""
BEGIN;
SET LOCAL session_replication_role = replica;
INSERT INTO public.search_coverage_counts VALUES ('issue', 'old', false, false, 1) ON CONFLICT DO NOTHING;
INSERT INTO public.search_coverage_deltas (kind, model, matched, dead, items)
  VALUES ('issue', 'old', false, false, 1);
INSERT INTO public.search_coverage_issues VALUES ('ACME-1', true, false, 'old', false, now(), 'old')
  ON CONFLICT DO NOTHING;
COMMIT;
""")
        run.psql("UPDATE public.search_upkeep_state"
                 " SET marking = true, activated_at = now(), ages_filled_at = now(),"
                 " ages_cursor = ARRAY['document_block', 'old'];")
        marked = self.build("marked", mark=True)
        run.prepare_identity(marked, None)
        self.assertEqual(run.psql("SELECT DISTINCT model FROM public.embeddings WHERE embedding IS NOT NULL;"),
                         marked["sentinel_identity"])
        self.assertEqual(run.psql("SELECT activated_at IS NULL, ages_filled_at IS NULL, marking"
                                  " FROM public.search_upkeep_state;"), "t|t|t")
        self.assertEqual(run.psql(switched), "t|f")
        self.assertEqual(self.waiting(run), WAITING)
        self.assertEqual(run.psql("SELECT ages_cursor IS NULL FROM public.search_upkeep_state;"), "t")
        self.assertEqual(run.psql("SELECT (SELECT count(*) FROM public.search_coverage_counts),"
                                  " (SELECT count(*) FROM public.search_coverage_deltas),"
                                  " (SELECT count(*) FROM public.search_coverage_issues);"), "0|0|0")

    def test_a_night_with_an_empty_switch_record_restores_as_not_switched(self):
        run, refusal = self.restore(self.night(self.versions, vectors(), queue(WAITING[:1]), record(False)))
        self.assertIsNone(refusal)
        self.assertEqual(run.psql("SELECT public.search_upkeep_has_switched(),"
                                  " public.search_upkeep_kept_triggers_stand();"), "f|t")
        self.assertEqual(self.waiting(run), WAITING[:1])
        self.assertEqual(self.coverage(run), (4, 2, 2))

    def test_a_night_from_before_the_switch_record_keeps_its_waiting_and_dead_text_in_embeddings(self):
        run, refusal = self.restore(self.night(self.versions_before_switch, vectors()))
        self.assertIsNone(refusal)
        self.assertEqual(run.psql("SELECT to_regclass('public.search_upkeep_switched') IS NULL,"
                                  " public.search_upkeep_kept_triggers_stand();"), "t|t")
        self.assertEqual(run.psql("SELECT id, content_hash, dead, dead_model FROM public.embeddings"
                                  " WHERE embedded_hash IS DISTINCT FROM content_hash ORDER BY kind, id;").splitlines(),
                         [f"{OWNER}#b5|{digest('A text that no try embeds')}|t|{MODEL}",
                          f"ACME-1|{digest('Example issue')}|f|"])
        self.assertEqual(self.coverage(run), (4, 2, 2))
        report = [json.loads(line) for line in (run.work / "restore.jsonl").read_text(encoding="utf-8").splitlines()]
        self.assertEqual([row["part"] for row in map(job.public_restore, report) if row["kind"] == "timing"],
                         list(job.RESTORE_PARTS))

    def test_a_prepared_night_with_a_permanent_record_still_counts_the_legacy_shape(self):
        run, refusal = self.restore(self.night(self.prepared_versions, vectors(), queue(WAITING), record(True)))
        self.assertIsNone(refusal)
        self.assertEqual(run.psql("SELECT public.search_upkeep_has_switched(),"
                                  " public.search_upkeep_kept_triggers_stand();"), "t|t")
        self.assertEqual(self.waiting(run), WAITING)
        self.assertEqual(self.coverage(run), (4, 2, 2))

    def test_a_later_schema_without_the_legacy_issue_trigger_keeps_the_waiting_text(self):
        waiting = [*WAITING, queued("b5", "A text that no try embeds", dead=True)]
        run, refusal = self.restore(self.night(
            self.removal_versions, vectors([row[:-2] for row in VECTORS], VECTOR_COLUMNS[:-2]),
            queue(waiting), record(True)), rewrite="dev:restored-removal")
        self.assertIsNone(refusal)
        self.assertEqual(run.psql("SELECT EXISTS (SELECT FROM pg_trigger WHERE tgrelid = 'public.issues'::regclass"
                                  " AND tgname = 'issues_embeddings_enqueue'),"
                                  " public.search_upkeep_kept_triggers_stand();"), "f|f")
        self.assert_removed(run)
        self.assertEqual(self.waiting(run), waiting)
        self.assertEqual(run.psql("SELECT identity FROM public.embedder_active;"), "dev:restored-removal")
        self.assertEqual(run.psql("SELECT DISTINCT model FROM public.embeddings WHERE embedding IS NOT NULL;"),
                         "dev:restored-removal")
        self.assertEqual(run.psql("SELECT count(*) FROM public.search_upkeep_switched WHERE id;"), "1")
        self.assertEqual(run.psql("SELECT marking FROM public.search_upkeep_state;"), "t")
        self.assertEqual(self.coverage(run), (6, 1, 5))
        self.assertEqual(run.psql("SELECT count(*) FROM public.search_upkeep_window_slots;"), "65536")
        self.assertEqual(run.psql("COPY (SELECT kind, id, text_snapshot, content_hash, embedded_hash, covers, project_key"
                                  " FROM public.embeddings ORDER BY kind, id) TO STDOUT;").splitlines(),
                         ["\t".join(row[:5] + row[7:9]) for row in sorted(VECTORS, key=lambda row: (row[0], row[1]))])

    def test_a_missing_issue_sources_dump_requires_the_complete_removal_shape(self):
        removed = vectors([row[:-2] for row in VECTORS], VECTOR_COLUMNS[:-2])
        shapes = []
        for column, value in (("next_attempt_at", "2026-12-28 10:05:00+00"), ("attempt_count", "2"),
                              ("confirmed_failures", "1"), ("dead", "f"), ("dead_model", NULL)):
            held = vectors([row[:-2] + [value] for row in VECTORS], (*VECTOR_COLUMNS[:-2], column))
            shapes.append((column, self.versions, [held, queue(WAITING), record(True)]))
        partial = vectors([row[:-1] for row in VECTORS], VECTOR_COLUMNS[:-1])
        shapes += [
            ("legacy", self.versions_before_switch, [vectors()]),
            ("prepared", self.prepared_versions, [vectors(), queue(WAITING), record(True)]),
            ("switched_old_columns", self.versions, [vectors(), queue(WAITING), record(True)]),
            ("partly_removed_columns", self.versions, [partial, queue(WAITING), record(True)]),
            ("empty_record", self.versions, [removed, queue(WAITING), record(False)]),
            ("missing_queue", self.versions, [removed, record(True)]),
            ("missing_record", self.versions, [removed, queue(WAITING)]),
            ("split_dump", self.versions, [removed]),
            ("incomplete_record", self.versions, [removed, queue(WAITING), record(True)]),
            ("missing_projects", self.versions, [removed, queue(WAITING), record(True)]),
        ]
        source = self.scratch / "partial-nights"
        source.mkdir()
        for number, (name, versions, held) in enumerate(shapes, 1):
            night = self.night(versions, *held)
            (night / "embedding_issue_sources.sql.gz").unlink()
            if name == "split_dump":
                write_dump(night, "embedding_queue", queue(WAITING))
                write_dump(night, "search_upkeep_switched", record(True))
            elif name == "incomplete_record":
                dump = night / "embeddings.sql.gz"
                dump.write_bytes(gzip.compress(gzip.decompress(dump.read_bytes())[:-3]))
            if name == "missing_projects":
                (night / "projects.sql.gz").unlink()
            night.rename(source / f"2026-12-{number:02}")
        run, refusal = self.restore(source)
        self.assertRegex(refusal or "", "^no whole night in the source")
        report = [json.loads(line) for line in (run.work / "restore.jsonl").read_text(encoding="utf-8").splitlines()]
        partials = {row["night"]: row for row in report if row["kind"] == "night"}
        self.assertEqual(len(partials), len(shapes))
        for number, (name, _, _) in enumerate(shapes, 1):
            with self.subTest(shape=name):
                result = partials[f"2026-12-{number:02}"]
                self.assertEqual(result["status"], "partial")
                self.assertIn("embedding_issue_sources", result["missing"])
                if name == "missing_projects":
                    self.assertIn("projects", result["missing"])

    def test_a_night_whose_schema_records_a_switch_is_refused_without_both_tables(self):
        for held, lacking in (([record(True)], ["embedding_queue"]),
                              ([queue(WAITING)], ["search_upkeep_switched"]),
                              ([], ["embedding_queue", "search_upkeep_switched"])):
            with self.subTest(lacking=lacking):
                _, refusal = self.restore(self.night(self.versions, vectors(), *held))
                self.assertRegex(refusal or "", rf"^embeddings\.sql\.gz: lacks {' '.join(lacking)}:")

    def test_a_vector_stored_between_two_dump_runs_never_comes_back_as_its_older_text(self):
        split = self.night(self.versions, vectors([stored("b1", OLDER)]))
        write_dump(split, "embedding_queue", queue([]))
        write_dump(split, "search_upkeep_switched", record(True))
        _, refusal = self.restore(split)
        self.assertRegex(refusal or "", r"^embeddings\.sql\.gz: lacks embedding_queue search_upkeep_switched:")

        run, refusal = self.restore(self.night(self.versions, vectors([stored("b1", NEWER)]), queue([]), record(True)))
        self.assertIsNone(refusal)
        self.assertEqual(run.psql("SELECT embedded_hash FROM public.embeddings;"), digest(NEWER))
        self.assertEqual(self.coverage(run), (2, 1, 1))

    def test_a_bucket_night_from_before_the_switch_record_needs_a_ledger_dumped_after_embeddings(self):
        self.plan["source"] = {"kind": "export", "night": "2026-12-28"}
        night = self.night(self.versions_before_switch, vectors())
        bin_directory = self.scratch / "bin"
        bin_directory.mkdir()
        curl = bin_directory / "curl"
        self.enterContext(patch.dict(os.environ, PATH=f"{bin_directory}:{os.environ['PATH']}"))
        for ledger, refused in (("2026-12-28T02:40:00.000Z", False), ("2026-12-28T02:00:00.000Z", True)):
            with self.subTest(ledger=ledger):
                listing = {"items": [
                    {"name": f"dump/2026-12-28/{file.name}", "generation": "1",
                     "timeCreated": ledger if file.name == "schema_migrations.sql.gz" else "2026-12-28T02:20:00.000Z"}
                    for file in sorted(night.iterdir())]}
                curl.write_text(f"#!{sys.executable}\n" + CURL.format(
                    account=self.profile["google_account"], night=str(night), listing=json.dumps(listing)), encoding="utf-8")
                curl.chmod(0o700)
                _, refusal = self.restore("gs://example-bucket/dump")
                if refused:
                    self.assertRegex(refusal or "", r"^schema_migrations\.sql\.gz is older than embeddings\.sql\.gz")
                else:
                    self.assertIsNone(refusal)

    def test_a_round_trip_preserves_switched_waiting_text_dead_retries_and_permanent_record(self):
        source, refusal = self.restore(self.night(self.versions, vectors(), queue(WAITING), record(True)))
        self.assertIsNone(refusal)
        copied = self.round_trip(source)
        self.assertEqual(self.waiting(copied), WAITING)
        self.assertEqual(copied.psql("SELECT public.search_upkeep_has_switched(),"
                                     " public.search_upkeep_kept_triggers_stand();"), "t|f")
        self.assertEqual(self.coverage(copied), (6, 1, 5))

    def test_a_removed_live_schema_keeps_queued_work_through_a_later_identity_reset_and_round_trip(self):
        self.plan["source"] = {"kind": "export"}
        waiting = [*WAITING, queued("b5", "A text that no try embeds", dead=True)]
        source, refusal = self.restore(self.night(self.versions, vectors(), queue(waiting), record(True)))
        self.assertIsNone(refusal)
        source.psql("BEGIN;\n" + REMOVAL_SQL + """
UPDATE public.search_upkeep_state
  SET marking = true, activated_at = now(), ages_filled_at = now(), ages_cursor = ARRAY['document_block', 'old'];
COMMIT;
""")
        self.assert_removed(source)
        before = source.psql("COPY (SELECT kind, id, text_snapshot, content_hash, embedded_hash, embedding, covers,"
                             " project_key, pending_since FROM public.embeddings ORDER BY kind, id) TO STDOUT;")
        later = self.build("later", production=True)
        source.prepare_identity(later, MODEL)
        self.assert_removed(source)
        self.assertEqual(source.psql("SELECT identity FROM public.embedder_active;"), later["identity"])
        self.assertEqual(source.psql("SELECT DISTINCT model FROM public.embeddings WHERE embedding IS NOT NULL;"),
                         later["identity"])
        self.assertEqual(source.psql("COPY (SELECT kind, id, text_snapshot, content_hash, embedded_hash, embedding,"
                                     " covers, project_key, pending_since FROM public.embeddings"
                                     " ORDER BY kind, id) TO STDOUT;"), before)
        self.assertEqual(source.psql("SELECT marking, activated_at IS NULL, ages_filled_at IS NULL, ages_cursor IS NULL"
                                     " FROM public.search_upkeep_state;"), "t|t|t|t")
        self.assertEqual(source.psql("SELECT count(*) FROM public.search_upkeep_switched WHERE id;"), "1")
        self.assertEqual(self.waiting(source), waiting)
        self.assertEqual(self.coverage(source), (6, 1, 5))

        expected = [row[:-2] for row in VECTORS]
        for row in expected:
            if row[6] != NULL:
                row[5] = "dev:round-trip-removal"
        copied = self.round_trip(source, columns=VECTOR_COLUMNS[:-2], expected=expected,
                                 rewrite="dev:round-trip-removal")
        self.assertEqual(copied.psql("SELECT count(*) FROM public.embedding_issue_sources;"), "0")
        self.assertEqual(copied.psql("SELECT count(*) FROM pg_class WHERE oid IN ("
                                     " 'public.search_coverage_counts'::regclass,"
                                     " 'public.search_coverage_deltas'::regclass,"
                                     " 'public.search_coverage_issues'::regclass);"), "3")
        self.assertEqual(self.waiting(copied), waiting)
        self.assertEqual(copied.psql("SELECT public.search_upkeep_has_switched(),"
                                     " public.search_upkeep_kept_triggers_stand();"), "t|f")
        self.assertEqual(copied.psql("SELECT identity FROM public.embedder_active;"), "dev:round-trip-removal")
        self.assertEqual(self.coverage(copied), (6, 1, 5))

    def test_a_legacy_round_trip_preserves_optional_form_rows(self):
        source, refusal = self.restore(self.night(self.versions_before_switch, vectors()))
        self.assertIsNone(refusal)
        source.psql("INSERT INTO public.artifact_version_forms (version_id, schema_version)"
                    " VALUES (:'version'::uuid, 3);", version=OWNER)
        copied = self.round_trip(source)
        self.assertEqual(copied.psql("SELECT version_id, schema_version FROM public.artifact_version_forms;"),
                         f"{OWNER}|3")
        self.assertEqual(copied.psql("SELECT to_regclass('public.search_upkeep_switched') IS NULL,"
                                     " public.search_upkeep_kept_triggers_stand();"), "t|t")
        self.assertEqual(self.waiting(copied), [])
        self.assertEqual(self.coverage(copied), (4, 2, 2))

    def test_a_legacy_round_trip_accepts_a_schema_without_the_optional_forms_table(self):
        source, refusal = self.restore(self.night(self.versions_before_switch, vectors()))
        self.assertIsNone(refusal)
        source.psql("DROP TABLE public.artifact_version_forms;")
        copied = self.round_trip(source)
        self.assertEqual(copied.psql("SELECT count(*) FROM public.artifact_version_forms;"), "0")
        self.assertEqual(copied.psql("SELECT to_regclass('public.search_upkeep_switched') IS NULL,"
                                     " public.search_upkeep_kept_triggers_stand();"), "t|t")
        self.assertEqual(self.waiting(copied), [])
        self.assertEqual(self.coverage(copied), (4, 2, 2))


class CorpusMembershipRepairTest(CorpusFixture):
    def prepare_migrations(self):
        super().prepare_migrations()
        migrations = self.restore_tree / job.MIGRATIONS_DIR
        source = ROOT / job.MIGRATIONS_DIR / f"{MEMBERSHIP_REPAIR_VERSION}_embedding_window_membership_repair.up.sql"
        shutil.copyfile(source, migrations / source.name)
        self.versions |= {MEMBERSHIP_REPAIR_VERSION}

    def test_a_copy_restarts_database_local_membership_repair_after_loading_owners(self):
        self.assertNotIn("embedding_window_membership_repair", job.TABLES)
        self.assertNotIn("embedding_window_membership_owed", job.TABLES)
        night = self.night(self.versions, vectors(), queue(WAITING), record(True))
        write_dump(night, "artifacts",
                   ("artifacts", ("id", "issue_key", "slug", "name", "kind", "created_by", "project_key"),
                    [[OWNER, "ACME-1", "repair-owner", "Repair owner", "doc", "{}", "ACME"]]))
        source, refusal = self.restore(night)
        self.assertIsNone(refusal)
        fresh = ("SELECT writers_drained_at IS NULL, seed_kind = 0, after_id IS NULL, completed_at IS NULL,"
                 " NOT EXISTS (SELECT FROM public.embedding_window_membership_owed)"
                 " FROM public.embedding_window_membership_repair WHERE id;")
        self.assertEqual(source.psql(fresh), "t|t|t|t|t")
        self.assertEqual(source.psql("SELECT count(*) FROM public.artifacts WHERE id = :'owner'::uuid;",
                                    owner=OWNER), "1")
        source.psql("UPDATE public.embedding_window_membership_repair"
                    " SET writers_drained_at = now(), seed_kind = 4, completed_at = now() WHERE id;")
        copied = self.round_trip(source)
        self.assertEqual(copied.psql(fresh), "t|t|t|t|t")
        self.assertEqual(copied.psql("SELECT count(*) FROM public.artifacts WHERE id = :'owner'::uuid;",
                                    owner=OWNER), "1")
        self.assertEqual(self.waiting(copied), WAITING)
        self.assertEqual(copied.psql("SELECT completed_at IS NOT NULL"
                                    " FROM public.embedding_window_membership_repair WHERE id;"), "f")


class CorpusServerTest(CorpusFixture):
    def setUp(self):
        self.assertTrue(os.environ.get("SEARCH_MEASURE_TEST_DISPATCH_MIGRATE"),
                        "set SEARCH_MEASURE_TEST_DISPATCH_MIGRATE to this tree's dispatch-migrate")
        super().setUp()
        self.enterContext(patch.object(job.copy_coverage, "RETRY_SECONDS", 1 / 8))
        self.served = self.build("server", mark=True)
        self.served.update(identity=DEV_MODEL, rows={"DISPATCH_DEV_SIGNIN": "1", "DISPATCH_DEV_EMBEDDER": "1"})

    def prepare_migrations(self):
        binary = os.environ.get("SEARCH_MEASURE_TEST_DISPATCH")
        self.assertTrue(binary, "set SEARCH_MEASURE_TEST_DISPATCH to this tree's envoy-dispatch")
        self.server_binary = (ROOT / binary).resolve()
        self.assertTrue(self.server_binary.is_file(), str(self.server_binary))
        self.restore_tree = ROOT
        self.versions = job.build_migration_versions(ROOT)

    def restore_skewed(self, *, due="2026-12-28 10:05:00+00"):
        pending = ["issue", "ACME-1", CURRENT, digest(CURRENT), NULL, "ACME", "2", "1", due, "f", NULL,
                   "2026-12-28 10:00:00+00"]
        night = self.night(self.versions, vectors([SKEWED]), queue([pending]), record(True))
        write_dump(night, "embedder_active",
                   ("embedder_active", ("one", "identity", "since"),
                    [["t", DEV_MODEL, "2026-12-01 00:00:00+00"]]))
        run, refusal = self.restore(night)
        self.assertIsNone(refusal)
        self.assertEqual(run.psql("SELECT public.search_upkeep_has_switched(),"
                                  " public.search_upkeep_kept_triggers_stand();"), "t|f")
        self.assertEqual(self.waiting(run), [pending])
        self.assertEqual(self.coverage(run), (1, 0, 1))
        run.psql("UPDATE public.search_upkeep_state SET marking = true, activated_at = now(), ages_filled_at = now();")
        return run, pending

    def reset_identity(self, run, pending):
        run.prepare_identity(self.served, None)
        sentinel = self.served["sentinel_identity"]
        self.assertEqual(run.psql("SELECT identity FROM public.embedder_active;"), sentinel)
        self.assertEqual(run.psql("SELECT text_snapshot, embedded_hash, model FROM public.embeddings;"),
                         f"{OLDER}|{digest(OLDER)}|{sentinel}")
        self.assertEqual(run.psql("SELECT marking, activated_at IS NULL, public.search_upkeep_has_switched()"
                                  " FROM public.search_upkeep_state WHERE id;"), "t|t|t")
        self.assertEqual(self.waiting(run), [pending])
        self.assertEqual(self.coverage(run), (1, 0, 1))

    @contextmanager
    def serving(self, run):
        directory = Path(tempfile.mkdtemp(prefix="server-", dir=run.work))
        log = directory / "server.log"
        deadline, run.deadline = run.deadline, time.monotonic() + SERVING_SECONDS
        try:
            yield run.boot(self.served, directory, self.restore_tree, self.server_binary, log), log
        except BaseException:
            if log.exists():
                print(log.read_text(encoding="utf-8", errors="replace")[-20_000:], file=sys.stderr)
            raise
        finally:
            if run.server is not None:
                job.stop_child(run.server)
                run.server = None
            run.deadline = deadline

    def assert_covered(self, run, url, log, phase):
        answer = run.coverage(self.served, url, log, phase)
        self.assertEqual(answer["identity"], DEV_MODEL)
        embedded = {"items": 1, "current": 1, "lacking": 0, "failed": 0}
        self.assertEqual(answer["total"], embedded)
        self.assertEqual(answer["kinds"]["issue"], embedded)
        self.assertEqual(run.psql("SELECT kind, id, text_snapshot, content_hash, embedded_hash, model"
                                  " FROM public.embeddings;"),
                         f"issue|ACME-1|{CURRENT}|{digest(CURRENT)}|{digest(CURRENT)}|{DEV_MODEL}")
        self.assertEqual(run.psql("SELECT string_agg(place || ':' || value, ' ' ORDER BY place) FROM public.embeddings,"
                                  " unnest(embedding::real[]) WITH ORDINALITY AS part(value, place) WHERE value <> 0;"),
                         DEV_VECTOR)
        self.assertEqual(self.waiting(run), [])
        self.assertEqual(self.coverage(run), (1, 1, 0))
        self.assertEqual(run.psql(job.UPKEEP_COVERAGE_READY_SQL), "t")

    def older_upkeep(self, run):
        return run.psql(OLDER_UPKEEP_SQL).splitlines()

    def wait_for_removal(self, run):
        with run.stage("removal"):
            while self.older_upkeep(run):
                run.check()
                time.sleep(1 / 8)

    def remove_older_upkeep(self):
        # restore_skewed leaves the database activated. A server that still had to activate would remove
        # nothing at its first try, and its next try comes a minute later.
        run, pending = self.restore_skewed(due=NOT_DUE)
        self.assertNotEqual(self.older_upkeep(run), [])
        with self.serving(run):
            self.wait_for_removal(run)
        self.assertEqual(self.waiting(run), [pending])
        self.assertEqual(run.psql("SELECT text_snapshot, embedded_hash, model FROM public.embeddings;"),
                         f"{OLDER}|{digest(OLDER)}|{DEV_MODEL}")
        self.assertEqual(run.psql("SELECT marking, activated_at IS NOT NULL, public.search_upkeep_has_switched(),"
                                  " public.search_upkeep_kept_triggers_stand()"
                                  " FROM public.search_upkeep_state WHERE id;"), "t|t|t|f")
        return run, pending

    def test_a_real_switched_server_embeds_restored_waiting_text_and_finishes_the_copy_coverage_stage(self):
        run, pending = self.restore_skewed()
        self.reset_identity(run, pending)
        with self.serving(run) as (url, log):
            self.assert_covered(run, url, log, "before")
            self.assertFalse(job.copy_coverage.counts_ended(log))
            reads = []
            with self.assertRaisesRegex(job.copy_coverage.CoverageError, "deadline spent during the coverage wait"):
                job.copy_coverage.wait_for_coverage(
                    lambda timeout: reads.append(job.copy_coverage.read_coverage(url, run.bearer, timeout)),
                    DEV_MODEL, run.server.poll, lambda _: None, time.monotonic() + 0.25,
                    counted=lambda: job.copy_coverage.counts_ended(log))
            self.assertEqual(reads, [])
            self.assert_covered(run, url, log, "after")

    def test_a_later_identity_reset_keeps_the_waiting_text_after_a_real_server_removed_the_older_upkeep(self):
        run, pending = self.remove_older_upkeep()
        with self.assertRaisesRegex(job.JobError, "^psql failed"):
            run.psql("TRUNCATE public.search_coverage_counts, public.search_coverage_deltas,"
                     " public.search_coverage_issues;")
        self.assertIn('relation "public.search_coverage_counts" does not exist', run.log.read_text(encoding="utf-8"))
        self.reset_identity(run, pending)
        run.psql("UPDATE public.embedding_queue SET next_attempt_at = now();")
        self.assertEqual(self.older_upkeep(run), [])
        with self.serving(run) as (url, log):
            self.assert_covered(run, url, log, "before")
        self.assertEqual(self.older_upkeep(run), [])

    def test_a_dump_taken_after_a_real_server_removed_the_older_upkeep_restores_and_is_covered(self):
        source, pending = self.remove_older_upkeep()
        with self.assertRaisesRegex(job.JobError, "^pg_dump failed"):
            source.command([job.PG_BIN / "pg_dump", "--dbname", source.database, "--strict-names",
                            "--table=public.embedding_issue_sources", "--file", os.devnull])
        copied = self.round_trip(source, columns=VECTOR_COLUMNS[:-2], expected=[SKEWED[:-2]])
        self.assertEqual({dump.name for dump in (copied.work / "dump").iterdir()},
                         {f"{table}.sql.gz" for table in job.TABLES} - {"embedding_issue_sources.sql.gz"})
        # The restore replays each migration, so the copy holds the older upkeep until a server removes it.
        self.assertNotEqual(self.older_upkeep(copied), [])
        self.reset_identity(copied, pending)
        copied.psql("UPDATE public.embedding_queue SET next_attempt_at = now();")
        with self.serving(copied) as (url, log):
            self.assert_covered(copied, url, log, "before")
        with self.serving(copied) as (url, log):
            self.wait_for_removal(copied)
            self.assert_covered(copied, url, log, "after")
        self.assertEqual(copied.psql("SELECT public.search_upkeep_has_switched(),"
                                     " public.search_upkeep_kept_triggers_stand();"), "t|f")


if __name__ == "__main__":
    unittest.main()
