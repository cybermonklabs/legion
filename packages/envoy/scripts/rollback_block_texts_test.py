import json
import os
from pathlib import Path
import signal
import subprocess
import time
import unittest
import urllib.parse
import uuid


SCRIPTS = Path(__file__).resolve().parent
MIGRATIONS = SCRIPTS.parent / "internal/dispatch/store/migrations"
GUIDE = SCRIPTS.parents[2] / "docs/site/src/content/docs/dispatch/server/past-block-texts.md"
STEMS = ("20261229071433_document_block_texts_kept_text", "20261229071434_document_block_text_ranges",
         "20261229071435_document_block_text_version_key", "20261229071436_document_block_text_validate_key")
DOCUMENT = "5b0c1a3e-8d4f-4c41-9a51-2f6d3c7e9a10"
TEXTS = {"a": "écrit\n" + "First block. " * 400, "b": "二番目\r\n" + "Second block. " * 400}


class RollbackTest(unittest.TestCase):
    def setUp(self):
        url = os.environ.get("LEGION_TEST_PG_DSN") or os.environ.get("DISPATCH_TEST_DATABASE_URL")
        if not url:
            self.fail("LEGION_TEST_PG_DSN must name an isolated test PostgreSQL server")
        parsed = urllib.parse.urlsplit(url)
        self.environment = dict(os.environ, PGHOST=parsed.hostname or "", PGPORT=str(parsed.port or 5432),
                                PGUSER=urllib.parse.unquote(parsed.username or ""),
                                PGPASSWORD=urllib.parse.unquote(parsed.password or ""),
                                PGDATABASE=parsed.path.lstrip("/"), PGOPTIONS="-c search_path=public")
        self.environment.update({"PG" + key.upper(): value for key, value in urllib.parse.parse_qsl(parsed.query)
                                 if key in ("sslmode", "sslrootcert")})
        self.environment.pop("DATABASE_URL", None)
        self.database = "block_rollback_" + uuid.uuid4().hex
        self.sql('create database "' + self.database + '"')
        self.environment["PGDATABASE"] = self.database
        self.addCleanup(self.drop_database)
        self.sql("""
            create table artifacts (id uuid primary key);
            create table artifact_versions (artifact_id uuid references artifacts, number integer, markdown text,
                primary key (artifact_id, number));
            create function artifact_version_text(uuid, integer) returns text language sql stable
                return (select markdown from artifact_versions where artifact_id = $1 and number = $2);
            create table document_block_texts (artifact_id uuid references artifacts, block_id text, version integer,
                text text, primary key (artifact_id, block_id, version));
            create table schema_migrations (version bigint primary key);
        """ + (MIGRATIONS / "20261228084004_document_block_history.up.sql").read_text() +
                 (MIGRATIONS / "20261229010500_document_block_text_store.up.sql").read_text())
        for stem in STEMS:
            self.sql("begin;" + (MIGRATIONS / (stem + ".up.sql")).read_text() +
                     "insert into schema_migrations values (%s); commit;" % stem.split("_")[0])
        self.sql("insert into artifacts values ('%s');" % DOCUMENT)
        for number, (block, text) in enumerate(TEXTS.items(), 1):
            literal = "'" + text.replace("'", "''") + "'"
            self.sql("""
                insert into artifact_versions values ('%s', %d, '前置き\n' || %s || '\nAfter.');
                insert into document_block_texts
                    (artifact_id, block_id, version, kept_text, shortened_offset, shortened_length,
                     shortened_sha256, shortened_opening, shortened_version)
                values ('%s', '%s', %d, null, octet_length('前置き\n') + 1, octet_length(%s),
                        encode(sha256(convert_to(%s, 'UTF8')), 'hex'), left(%s, 300), %d);
            """ % (DOCUMENT, number, literal, DOCUMENT, block, number, literal, literal, literal, number))
        self.sql("insert into document_block_text_store values ('%s', 'gone', 3, null), ('%s', 'small', 3, 'Kept whole.');" %
                 (DOCUMENT, DOCUMENT))

    def sql(self, statement):
        result = subprocess.run(["psql", "-X", "-A", "-t", "-q", "-v", "ON_ERROR_STOP=1"],
                                input=statement, text=True, capture_output=True, env=self.environment, check=True)
        return result.stdout.strip()

    def drop_database(self):
        self.environment["PGDATABASE"] = "postgres"
        self.sql('drop database "' + self.database + '" with (force)')

    def rollback(self, *arguments):
        return subprocess.run(["bash", str(SCRIPTS / "rollback-block-texts.sh"), *arguments],
                              text=True, capture_output=True, env=self.environment)

    def require_restored(self):
        rows = json.loads(self.sql("select json_object_agg(block_id, text) from document_block_texts"))
        self.assertEqual(rows, dict(TEXTS, gone=None, small="Kept whole."))
        self.assertEqual(self.sql("select count(*) from schema_migrations"), "0")
        self.assertEqual(self.sql("select to_regclass('public.document_block_text_compaction') is null"), "t")
        self.assertEqual(self.sql("select count(*) from pg_constraint where conrelid = "
                                  "'public.document_block_texts'::regclass and "
                                  "conname = 'document_block_texts_rollback_whole'"), "0")
        self.sql("insert into document_block_text_store values ('%s', 'after', 4, 'Saved after rollback.');" % DOCUMENT)
        self.assertEqual(self.sql("select text from document_block_history where block_id = 'after'"), "Saved after rollback.")

    def test_rollback_restores_every_byte_and_allows_another_upgrade(self):
        result = self.rollback("--batch-size", "1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.require_restored()
        again = self.rollback("--batch-size", "1")
        self.assertEqual(again.returncode, 0, again.stderr)
        for stem in STEMS:
            self.sql("begin;" + (MIGRATIONS / (stem + ".up.sql")).read_text() + "commit;")
        self.assertEqual(self.sql("select kept_text from document_block_texts where block_id = 'after'"),
                         "Saved after rollback.")

    def test_rollback_after_only_the_rename(self):
        self.sql("update document_block_texts t set kept_text = h.text from document_block_history h "
                 "where (t.artifact_id, t.block_id, t.version) = (h.artifact_id, h.block_id, h.version)")
        for stem in reversed(STEMS[1:]):
            self.sql("begin;" + (MIGRATIONS / (stem + ".down.sql")).read_text() + "commit;")
        self.assertEqual(self.sql("select count(*) from schema_migrations"), "1")
        result = self.rollback()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.require_restored()

    def test_rollback_after_only_the_rename_and_the_ranges(self):
        for stem in reversed(STEMS[2:]):
            self.sql("begin;" + (MIGRATIONS / (stem + ".down.sql")).read_text() + "commit;")
        result = self.rollback("--batch-size", "1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.require_restored()

    def test_rollback_before_the_key_is_validated(self):
        self.sql("begin;" + (MIGRATIONS / (STEMS[3] + ".down.sql")).read_text() + "commit;")
        result = self.rollback("--batch-size", "1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.require_restored()

    def test_giving_up_rollback_starts_a_whole_table_pass_at_once(self):
        instructions = GUIDE.read_text().split("To give up a rollback", 1)[1]
        command = instructions.split("```sh\n", 1)[1].split("```", 1)[0]
        for applied in (4, 3, 2):
            with self.subTest(migrations=applied):
                if applied < 4:
                    self.sql("begin;" + (MIGRATIONS / (STEMS[applied] + ".down.sql")).read_text() + "commit;")
                self.sql("""
                    alter table public.document_block_texts add constraint document_block_texts_rollback_whole
                        check (shortened_version is null) not valid;
                    update public.document_block_text_compaction set whole_due_at = now() + interval '7 days',
                        whole_artifact = '%s', whole_block = 'b', whole_version = 2;
                """ % DOCUMENT)
                result = subprocess.run(["bash"], input=command, text=True, capture_output=True, env=self.environment)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.sql("select num_nonnulls(whole_due_at, whole_artifact, whole_block, whole_version) "
                                          "from public.document_block_text_compaction"), "0")
                self.assertEqual(self.sql("select count(*) from pg_constraint where conrelid = "
                                          "'public.document_block_texts'::regclass and "
                                          "conname = 'document_block_texts_rollback_whole'"), "0")

    def test_a_corrupt_version_refuses_rollback_without_renaming_or_clearing_its_mark(self):
        self.sql("update artifact_versions set markdown = 'Changed text.' where number = 1")
        result = self.rollback("--batch-size", "1")
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("SHA-256 mismatch", result.stderr)
        self.assertEqual(self.sql("select count(*) from document_block_texts where shortened_version is not null"), "2")
        self.assertEqual(self.sql("select count(*) from schema_migrations"), "4")

    def test_a_stopped_rollback_resumes_after_its_committed_batch(self):
        self.sql("""
            create function pause_second_restore() returns trigger language plpgsql as $$
            begin if old.block_id = 'b' then perform pg_sleep(60); end if; return new; end $$;
            create trigger pause_second_restore before update of kept_text on document_block_texts
                for each row execute function pause_second_restore();
        """)
        process = subprocess.Popen(["bash", str(SCRIPTS / "rollback-block-texts.sh"), "--batch-size", "1"],
                                   text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                   env=dict(self.environment, PGAPPNAME=self.database + "_restore"), start_new_session=True)
        try:
            for line in process.stderr:
                if "restored 1 block text" in line:
                    os.killpg(process.pid, signal.SIGTERM)
                    break
            stdout, stderr = process.communicate(timeout=10)
            self.assertNotEqual(process.returncode, 0, stdout + stderr)
        finally:
            if process.poll() is None:
                os.killpg(process.pid, signal.SIGKILL)
                process.communicate()
            self.sql("select pg_terminate_backend(pid) from pg_stat_activity where application_name = '%s_restore'" %
                     self.database)
        self.assertEqual(self.sql("select count(*) from document_block_texts where shortened_version is not null"), "1")
        self.sql("drop trigger pause_second_restore on document_block_texts; drop function pause_second_restore();")
        result = self.rollback("--batch-size", "1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.require_restored()

    def test_rollback_waits_for_a_snapshot_from_before_the_restore(self):
        reader = subprocess.Popen(["psql", "-X", "-A", "-t", "-q", "-v", "ON_ERROR_STOP=1"], text=True, bufsize=1,
                                  stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                  env=dict(self.environment, PGAPPNAME="old_snapshot"))
        self.addCleanup(reader.communicate)
        reader.stdin.write("begin isolation level repeatable read read only;\n"
                           "select pg_backend_pid() from pg_current_snapshot();\n")
        pid = reader.stdout.readline().strip()

        stopped = self.rollback("--batch-size", "1", "--snapshot-wait", "1")
        reader.stdin.write("select coalesce(json_object_agg(block_id, text), '{}') from document_block_history "
                           "where block_id in ('a', 'b') and present;\n")
        self.assertEqual(json.loads(reader.stdout.readline()), TEXTS)
        self.assertNotEqual(stopped.returncode, 0, stopped.stdout)
        self.assertIn("pid %s (%s, old_snapshot)" % (pid, self.database), stopped.stderr)
        self.assertEqual(self.sql("select count(kept_text) from document_block_texts"), "3")
        self.assertEqual(self.sql("select count(*) from schema_migrations"), "4")
        self.assertEqual(self.sql("select count(*) from pg_constraint where conname = 'document_block_texts_rollback_whole'"), "0")

        waiting = subprocess.Popen(["bash", str(SCRIPTS / "rollback-block-texts.sh")], text=True,
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=self.environment)
        self.addCleanup(waiting.communicate)
        while waiting.poll() is None and self.sql(
                "select count(*) from pg_stat_activity where datname = current_database() and state = 'active' "
                "and query like 'select pg_temp.wait_for_older_snapshots%'") == "0":
            time.sleep(0.05)
        self.assertIsNone(waiting.poll(), "the rollback did not wait for the open snapshot")
        reader.communicate("commit;\n")
        _, stderr = waiting.communicate()
        self.assertEqual(waiting.returncode, 0, stderr)
        self.require_restored()

    def test_an_unpaused_pass_refuses_rollback(self):
        self.sql("update document_block_text_compaction set paused = false")
        result = self.rollback()
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("Pause the block-text pass before rollback", result.stderr)
        self.assertEqual(self.sql("select count(*) from document_block_texts where shortened_version is not null"), "2")

    def test_a_number_out_of_range_is_refused_before_connecting(self):
        for option, value in (("--batch-size", "0"), ("--snapshot-wait", "0"), ("--snapshot-wait", "soon")):
            with self.subTest(option=option, value=value):
                result = self.rollback(option, value)
                self.assertEqual(result.returncode, 2, result.stderr)
        self.assertEqual(self.sql("select count(*) from document_block_texts where shortened_version is not null"), "2")


if __name__ == "__main__":
    unittest.main()
