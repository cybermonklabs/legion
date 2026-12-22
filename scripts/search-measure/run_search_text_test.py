"""run_search.py's read of a case's document version from a fixture database, against a real server.

A fixture whose schema stores older versions as deltas holds such a version's text only through
`artifact_version_text`, and a fixture of an older schema has no such function. The server is
SEARCH_MEASURE_TEST_PG_DSN, else LEGION_TEST_PG_DSN. With neither set the tests skip, and under
GITHUB_ACTIONS they fail, since the CI target starts a Postgres and sets LEGION_TEST_PG_DSN. Each
test reads a database of its own, named afresh, and drops it after.
"""

import sys

sys.dont_write_bytecode = True

import os  # noqa: E402
import pathlib  # noqa: E402
import unittest  # noqa: E402
import uuid  # noqa: E402

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import load_fixture  # noqa: E402
import run_search  # noqa: E402
from case_text import digest  # noqa: E402

ARTIFACT = "00000000-0000-4000-8000-000000000001"
OLDER = "The retries go through the durable queue."
NEWEST = "The retries go through the simple queue."
VERSIONS = """
    create table artifact_versions (
      id uuid primary key default gen_random_uuid(),
      artifact_id uuid not null,
      number integer not null,
      markdown text
    )"""


def case(case_id, version, text):
    return {"case_id": case_id, "kind": "document", "sha256": digest(text),
            "source": {"kind": "document", "artifact_id": ARTIFACT, "version": version,
                       "offset": 0, "length": len(text)}}


CASES = [case("older", 1, OLDER), case("newest", 2, NEWEST)]


class FixtureVersionTextTest(unittest.TestCase):
    def setUp(self):
        server = os.environ.get("SEARCH_MEASURE_TEST_PG_DSN") or os.environ.get("LEGION_TEST_PG_DSN")
        if not server:
            missing = "no Postgres server: set SEARCH_MEASURE_TEST_PG_DSN or LEGION_TEST_PG_DSN"
            if os.environ.get("GITHUB_ACTIONS") == "true":
                self.fail(missing + "; under GITHUB_ACTIONS a test this run cannot serve fails, never skips")
            self.skipTest(missing)
        database = f"search_measure_text_{uuid.uuid4().hex}"
        load_fixture.psql(server, f'create database "{database}"')
        self.addCleanup(load_fixture.psql, server, f'drop database if exists "{database}"')
        self.dsn = load_fixture.replace_database(server, database)
        load_fixture.psql(self.dsn, VERSIONS)

    def test_a_delta_row_reads_its_whole_text_through_the_function(self):
        # The stand-in answers only the delta row's text, so a whole row read through it, rather
        # than through its markdown, would be refused.
        load_fixture.psql(self.dsn, f"""
            create table delta_texts (artifact_id uuid, number integer, text text);
            insert into delta_texts values ('{ARTIFACT}', 1, '{OLDER}');
            create function artifact_version_text(p_artifact uuid, p_number integer) returns text
              language sql stable strict
              as $$ select text from delta_texts where artifact_id = p_artifact and number = p_number $$;
            insert into artifact_versions (artifact_id, number, markdown)
              values ('{ARTIFACT}', 1, null), ('{ARTIFACT}', 2, '{NEWEST}')""")
        queries, refused = run_search.resolve(CASES, self.dsn)
        self.assertEqual(refused, [])
        self.assertEqual(queries, {"older": OLDER, "newest": NEWEST})

    def test_a_database_without_the_function_reads_markdown(self):
        load_fixture.psql(self.dsn, f"""
            insert into artifact_versions (artifact_id, number, markdown)
              values ('{ARTIFACT}', 1, '{OLDER}'), ('{ARTIFACT}', 2, '{NEWEST}')""")
        queries, refused = run_search.resolve(CASES, self.dsn)
        self.assertEqual(refused, [])
        self.assertEqual(queries, {"older": OLDER, "newest": NEWEST})


if __name__ == "__main__":
    unittest.main()
