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

    def test_loading_a_document_clears_its_reindex_queues_and_keeps_other_documents_owed(self):
        self.check_queues(True)

    def test_loading_on_a_build_before_the_one_source_queue_still_works(self):
        self.check_queues(False)

    def check_queues(self, one_source):
        document = "5b0c1a3e-8d4f-4c41-9a51-2f6d3c7e9a10"
        other = "5b0c1a3e-8d4f-4c41-9a51-2f6d3c7e9a11"
        queues = ["refs_grammar_owed", "refs_forms_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed",
                  "refs_result_forms_owed", "refs_store_forms_owed", "block_grammar_owed"]
        self.sql("""
            create table artifacts (id uuid, issue_key text, project_key text, slug text, name text, kind text,
                is_primary boolean, created_by jsonb, created_at timestamptz, ref_key text, role text);
            create table document_block_versions (artifact_id uuid primary key, version integer, store_version integer,
                windows_owed_at timestamptz, store_owed_at timestamptz);
            create table document_indexed_versions (artifact_id uuid, version integer, primary key (artifact_id, version));
            create table reference_excerpt_owed (artifact_id uuid);
            create table doc_compaction_owed (artifact_id uuid);
            create table asks (id uuid);
            create table comments (id uuid);
            create table messages (id uuid, issue_key text);
        """ + "".join("create table %s (kind text, id uuid, primary key (kind, id)); "
                      "insert into %s values ('artifact', '%s'), ('artifact', '%s');" % (queue, queue, document, other)
                      for queue in queues))
        if one_source:
            migrations = Path(__file__).resolve().parents[1] / "internal/dispatch/store/migrations"
            self.sql((migrations / "20261224033128_refs_one_source_owed.up.sql").read_text() +
                     (migrations / "20261224033129_refs_forms_one_source_relay_trigger.up.sql").read_text() +
                     "insert into refs_one_source_owed (kind, id) values ('artifact', '%s');" % other)
            queues.append("refs_one_source_owed")
        with tempfile.TemporaryDirectory(dir=os.environ.get("TMPDIR")) as directory:
            corpus = Path(directory)
            item = {"kind": "document", "id": document, "read_at": "2026-12-29T00:00:00Z",
                    "read": {"project": "CARD", "slug": "spec", "ref_key": "dispatch://CARD/artifact/spec"},
                    "text": {"version": 1, "markdown": "A loaded document.", "blocks": []}}
            (corpus / "items.jsonl").write_text(json.dumps(item) + "\n")
            result = subprocess.run(["python3", str(Path(__file__).with_name("card_questions.py")), "load-plan",
                                     "--corpus", str(corpus), "--text-store", "true",
                                     "--one-source-owed", str(one_source).lower()],
                                    text=True, capture_output=True, check=True)
            statements = [step["sql"] for line in result.stdout.splitlines() if "sql" in (step := json.loads(line))]
            self.sql("begin;" + "\n".join("explain (analyze false) " + statement + "\n" + statement
                                         for statement in statements) + "commit;")
        for queue in queues:
            with self.subTest(queue=queue):
                self.assertEqual(self.sql("select id from " + queue), other)
        self.assertEqual(self.sql("select version from document_indexed_versions where artifact_id = '%s'" % document), "1")


if __name__ == "__main__":
    unittest.main()
