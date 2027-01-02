import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
import urllib.parse
import uuid


class LoadPlanTest(unittest.TestCase):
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
        self.database = "card_questions_" + uuid.uuid4().hex
        self.sql('create database "' + self.database + '"')
        self.environment["PGDATABASE"] = self.database
        self.addCleanup(self.drop_database)

    def drop_database(self):
        self.environment["PGDATABASE"] = "postgres"
        self.sql('drop database "' + self.database + '" with (force)')

    def sql(self, statement):
        result = subprocess.run(["psql", "-X", "-A", "-t", "-q", "-v", "ON_ERROR_STOP=1"],
                                input=statement, text=True, capture_output=True, env=self.environment, check=True)
        return result.stdout.strip()

    def test_loading_a_document_clears_its_reindex_queue_and_keeps_other_documents_owed(self):
        self.check_load(old_queues=False, text_store=True)

    def test_loading_on_a_build_with_the_old_queues_clears_them_too(self):
        self.check_load(old_queues=True, text_store=True)

    def test_loading_on_a_build_before_the_block_text_view_writes_the_table(self):
        self.check_load(old_queues=True, text_store=False)

    def check_load(self, old_queues, text_store):
        document = "5b0c1a3e-8d4f-4c41-9a51-2f6d3c7e9a10"
        other = "5b0c1a3e-8d4f-4c41-9a51-2f6d3c7e9a11"
        cursor = "refs_one_source_seed_cursor"
        queues = ["refs_forms_owed"]
        if old_queues:
            queues += ["refs_grammar_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed",
                       "refs_result_forms_owed", "refs_store_forms_owed", "block_grammar_owed",
                       "refs_one_source_owed", "refs_one_source_seed_owed"]
        self.sql("""
            create table artifacts (id uuid, issue_key text, project_key text, slug text, name text, kind text,
                is_primary boolean, created_by jsonb, created_at timestamptz, ref_key text, role text);
            create table document_block_versions (artifact_id uuid primary key, version integer, store_version integer,
                windows_owed_at timestamptz, store_owed_at timestamptz);
            create table document_indexed_versions (artifact_id uuid, version integer, primary key (artifact_id, version));
            create table document_blocks (artifact_id uuid, block_id text, node_id text, type text, text_sha256 text,
                excerpt text, changed_version integer, changed_at timestamptz);
            create table reference_excerpt_owed (artifact_id uuid);
            create table doc_compaction_owed (artifact_id uuid);
            create table asks (id uuid);
            create table comments (id uuid);
            create table messages (id uuid, issue_key text);
        """ + "".join("create table %s (kind text, id uuid, primary key (kind, id)); "
                      "insert into %s values ('artifact', '%s'), ('artifact', '%s');" % (queue, queue, document, other)
                      for queue in queues))
        texts, column = ("document_block_text_store", "kept_text") if text_store else ("document_block_texts", "text")
        self.sql("create table %s (artifact_id uuid, block_id text, version integer, %s text)" % (texts, column))
        if old_queues:
            self.sql("""
                create table refs_one_source_seed_cursor (kind text primary key, done_at timestamptz);
                insert into refs_one_source_seed_cursor (kind) values ('artifact'), ('ask');
                create function relay() returns trigger language plpgsql as $$ begin
                    insert into refs_one_source_owed select gone.kind, gone.id from gone
                    on conflict do nothing; return null; end $$;
                create trigger relay after delete on refs_forms_owed referencing old table as gone
                    for each statement execute function relay();
            """)
        with tempfile.TemporaryDirectory(dir=os.environ.get("TMPDIR")) as directory:
            corpus = Path(directory)
            item = {"kind": "document", "id": document, "read_at": "2026-12-29T00:00:00Z",
                    "read": {"project": "CARD", "slug": "spec", "ref_key": "dispatch://CARD/artifact/spec"},
                    "text": {"version": 1, "markdown": "écrit\n\nA loaded block.",
                             "blocks": [{"id": "b1", "type": "paragraph", "from": 8, "to": 23}]}}
            (corpus / "items.jsonl").write_text(json.dumps(item) + "\n")
            result = subprocess.run(["python3", str(Path(__file__).with_name("card_questions.py")), "load-plan",
                                     "--corpus", str(corpus), "--text-store", str(text_store).lower(),
                                     "--old-queues", *(queues[1:] + [cursor] if old_queues else [])],
                                    text=True, capture_output=True, check=True)
            statements = [step["sql"] for line in result.stdout.splitlines() if "sql" in (step := json.loads(line))]
            self.sql("begin;" + "\n".join("explain (analyze false) " + statement + "\n" + statement
                                         for statement in statements) + "commit;")
        for queue in queues:
            with self.subTest(queue=queue):
                self.assertEqual(self.sql("select id from " + queue), other)
        if old_queues:
            self.assertEqual(self.sql("select kind from %s where done_at is not null" % cursor), "artifact")
        self.assertEqual(self.sql("select version from document_indexed_versions where artifact_id = '%s'" % document), "1")
        self.assertEqual(self.sql("select artifact_id, block_id, version, %s from %s" % (column, texts)),
                         document + "|b1|1|A loaded block.")


if __name__ == "__main__":
    unittest.main()
