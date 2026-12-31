
import sys

sys.dont_write_bytecode = True

import json  # noqa: E402
import os  # noqa: E402
import pathlib  # noqa: E402
import subprocess  # noqa: E402
import tempfile  # noqa: E402
import unittest  # noqa: E402
from unittest import mock  # noqa: E402

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import pg  # noqa: E402

STAND_IN = """#!/usr/bin/env python3
import json, os, sys
with open(os.environ["PG_TEST_CALLS"], "a") as calls:
    calls.write(json.dumps({"argv": sys.argv[1:], "PGPASSWORD": os.environ.get("PGPASSWORD"),
                            "PGSERVICE": os.environ.get("PGSERVICE"),
                            "PGSERVICEFILE": os.environ.get("PGSERVICEFILE")}) + "\\n")
if "PG_TEST_STDOUT" in os.environ:
    with open(os.environ["PG_TEST_STDOUT"], "rb") as stdout:
        sys.stdout.buffer.write(stdout.read())
"""


class RunTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        root = pathlib.Path(directory.name)
        psql = root / "psql"
        psql.write_text(STAND_IN)
        psql.chmod(0o755)
        self.calls = root / "calls"
        environment = mock.patch.dict(os.environ, {
            "PATH": f"{root}{os.pathsep}{os.environ['PATH']}",
            "PG_TEST_CALLS": str(self.calls),
            "PGPASSWORD": "the-callers-own-not-a-secret",
            "PGSERVICEFILE": "",
        })
        environment.start()
        os.environ.pop("PGSERVICE", None)
        self.addCleanup(environment.stop)

    def call(self, dsn):
        pg.run(dsn, "-c", "select 1")
        (call,) = [json.loads(line) for line in self.calls.read_text().splitlines()]
        return call

    def test_an_encoded_password_is_in_PGPASSWORD_and_in_no_argument(self):
        call = self.call("postgres://tester:not-a-secret%40can%2Fary@127.0.0.1:5999/postgres?sslmode=disable")
        self.assertEqual(call["argv"], ["postgres://tester@127.0.0.1:5999/postgres?sslmode=disable",
                                        "-v", "ON_ERROR_STOP=1", "-c", "select 1"])
        self.assertEqual(call["PGPASSWORD"], "not-a-secret@can/ary")
        for argument in call["argv"]:
            self.assertNotIn("not-a-secret", argument)

    def test_a_query_string_password_is_taken_out_with_its_ampersand(self):
        call = self.call("postgres://tester@127.0.0.1:5999/postgres?sslmode=disable&pass%77ord=not-a-secret%26x&application_name=a%3Db")
        self.assertEqual(call["argv"][0], "postgres://tester@127.0.0.1:5999/postgres?sslmode=disable&application_name=a%3Db")
        self.assertEqual(call["PGPASSWORD"], "not-a-secret&x")
        for argument in call["argv"]:
            self.assertNotIn("not-a-secret", argument)

    def test_a_DSN_with_no_password_is_passed_whole_and_keeps_the_callers_PGPASSWORD(self):
        for dsn in ("postgres://tester@127.0.0.1:5999/postgres?sslmode=disable",
                    "postgres://127.0.0.1:5999/postgres"):
            self.calls.unlink(missing_ok=True)
            call = self.call(dsn)
            self.assertEqual(call["argv"][0], dsn)
            self.assertEqual(call["PGPASSWORD"], "the-callers-own-not-a-secret")

    def test_a_password_libpq_cannot_decode_is_refused_before_psql_runs(self):
        with self.assertRaises(SystemExit) as refused:
            pg.run("postgres://tester:not-a-secret%zz@127.0.0.1:5999/postgres", "-c", "select 1")
        self.assertEqual(str(refused.exception), "pg: refused a Postgres URL: its password holds a % "
                         "that starts no %XX escape, or %00 (the URL is not printed)")
        self.assertFalse(self.calls.exists())

    def test_removing_the_only_slash_before_a_query_at_sign_is_refused_before_psql(self):
        for key in ("password", " password "):
            with self.subTest(key=key):
                dsn = f"postgres://127.0.0.1?{key}=not-a-secret/a&application_name=x@other.example"
                with self.assertRaises(SystemExit) as refused:
                    pg.run(dsn, "-c", "select 1")
                self.assertIn("removing its password changes its authority", str(refused.exception))
                self.assertNotIn("not-a-secret", str(refused.exception))
                self.assertNotIn("other.example", str(refused.exception))
                self.assertFalse(self.calls.exists())

    def test_a_retained_database_slash_keeps_a_query_at_sign_safe(self):
        call = self.call("postgres://127.0.0.1/postgres?password=not-a-secret/a&application_name=x@other.example")
        self.assertEqual(call["argv"][0],
                         "postgres://127.0.0.1/postgres?application_name=x@other.example")
        self.assertEqual(call["PGPASSWORD"], "not-a-secret/a")

    def test_a_URL_password_and_any_service_key_are_refused_before_psql(self):
        for service in ("service=fixture", " service =fixture", "%73ervice=fixture",
                        "service=", "service=first&service="):
            for dsn in (
                f"postgres://tester:not-a-secret@127.0.0.1/postgres?{service}",
                f"postgres://127.0.0.1/postgres?{service}&password=",
                f"postgres://127.0.0.1/postgres?password=not-a-secret&{service}",
            ):
                with self.subTest(service=service):
                    with self.assertRaises(SystemExit) as refused:
                        pg.run(dsn, "-c", "select 1")
                    self.assertIn("a URL password and a service cannot be used together",
                                  str(refused.exception))
                    self.assertNotIn("not-a-secret", str(refused.exception))
                    self.assertNotIn("fixture", str(refused.exception))
                    self.assertFalse(self.calls.exists())

    def test_an_ambient_selected_service_refuses_a_URL_password_before_psql(self):
        for service in ("not-a-secret-profile", ""):
            for dsn in ("postgres://tester:not-a-secret@127.0.0.1/postgres",
                        "postgres://127.0.0.1/postgres?password="):
                with self.subTest(service=service, password_empty=dsn.endswith("=")):
                    with mock.patch.dict(os.environ, {"PGSERVICE": service,
                                                      "PGSERVICEFILE": "/not-a-secret-service-file"}):
                        with self.assertRaises(SystemExit) as refused:
                            pg.run(dsn, "-c", "select 1")
                    self.assertNotIn("not-a-secret", str(refused.exception))
                    self.assertFalse(self.calls.exists())

    def test_a_service_file_alone_does_not_select_a_service(self):
        with mock.patch.dict(os.environ, {"PGSERVICEFILE": "/fixture-services"}):
            call = self.call("postgres://tester:not-a-secret@127.0.0.1/postgres")
        self.assertEqual(call["PGPASSWORD"], "not-a-secret")
        self.assertIsNone(call["PGSERVICE"])
        self.assertEqual(call["PGSERVICEFILE"], "/fixture-services")

    def test_no_URL_password_preserves_explicit_and_ambient_services(self):
        for dsn in ("postgres://tester@127.0.0.1/postgres?service=fixture",
                    "postgres://tester:@127.0.0.1/postgres"):
            with self.subTest(dsn=dsn):
                self.calls.unlink(missing_ok=True)
                with mock.patch.dict(os.environ, {"PGSERVICE": "ambient-fixture",
                                                  "PGSERVICEFILE": "/fixture-services"}):
                    call = self.call(dsn)
                self.assertEqual(call["argv"][0], dsn)
                self.assertEqual(call["PGPASSWORD"], "the-callers-own-not-a-secret")
                self.assertEqual(call["PGSERVICE"], "ambient-fixture")
                self.assertEqual(call["PGSERVICEFILE"], "/fixture-services")


class RowsTest(unittest.TestCase):

    setUp = RunTest.setUp

    def test_a_row_holding_U2028_U2029_or_U0085_raw_is_read_as_one_row(self):



        printed = ['{"v":"a\u2028b"}', '{"v":"c\u2029d"}', '{"v":"e\u0085f"}']
        stdout = self.calls.parent / "stdout"
        stdout.write_bytes("".join(line + "\n" for line in printed).encode())
        with mock.patch.dict(os.environ, {"PG_TEST_STDOUT": str(stdout)}):
            read = pg.rows("postgres://tester@127.0.0.1:5999/postgres", "select 1")
        self.assertEqual(read, [{"v": "a\u2028b"}, {"v": "c\u2029d"}, {"v": "e\u0085f"}])




CORPUS = pathlib.Path(__file__).resolve().parents[2] / "packages/envoy/scripts/fixtures/pg-url.json"


class CorpusTest(unittest.TestCase):
    call = RunTest.call

    def setUp(self):
        self.corpus = json.loads(CORPUS.read_text())
        RunTest.setUp(self)

    def test_the_corpus_has_accepted_and_refused_cases(self):
        self.assertTrue(self.corpus["accepted"])
        self.assertTrue(self.corpus["refused"])

    def test_each_accepted_case_splits_as_libpq_does(self):
        for case in self.corpus["accepted"]:
            with self.subTest(url=case["bare"]):
                self.assertEqual(pg.split_dsn(case["url"]), (case["bare"], case["password"]))
                self.calls.unlink(missing_ok=True)
                call = self.call(case["url"])
                self.assertEqual(call["argv"][0], case["bare"])
                self.assertEqual(call["PGPASSWORD"],
                                 case["password"] if case["password"] is not None
                                 else "the-callers-own-not-a-secret")

    def test_each_refused_case_is_refused_naming_its_fault(self):
        for case in self.corpus["refused"]:
            with self.subTest(fault=case["fault"]):
                with self.assertRaises(SystemExit) as refused:
                    pg.split_dsn(case["url"])
                self.assertEqual(str(refused.exception),
                                 f"pg: refused a Postgres URL: {case['fault']} (the URL is not printed)")
                with self.assertRaises(SystemExit) as run_refused:
                    pg.run(case["url"], "-c", "select 1")
                self.assertEqual(str(run_refused.exception), str(refused.exception))
                self.assertFalse(self.calls.exists())

    def test_each_refused_case_is_refused_without_disclosing_the_URL(self):
        for case in self.corpus["refused"]:
            with self.subTest(fault=case["fault"]):
                with self.assertRaises(SystemExit) as refused:
                    pg.split_dsn(case["url"])
                self.assertNotIn(case["url"], str(refused.exception))
                self.assertNotIn("not-a-secret", str(refused.exception))
                with self.assertRaises(SystemExit):
                    pg.run(case["url"], "-c", "select 1")
                self.assertFalse(self.calls.exists())


class RunSearchTest(unittest.TestCase):

    setUp = RunTest.setUp

    def run_search(self, *arguments, fixture_url=None):
        directory = pathlib.Path(self.calls).parent
        cases = directory / "cases.json"
        cases.write_text(json.dumps([{"case_id": "ask-1", "kind": 1, "sha256": "",
                                      "source": {"kind": "ask", "ask_id": "00000000-0000-0000-0000-000000000001",
                                                 "offset": 0, "length": 1}}]))
        environment = {key: value for key, value in os.environ.items() if key != "FIXTURE_DATABASE_URL"}
        if fixture_url is not None:
            environment["FIXTURE_DATABASE_URL"] = fixture_url
        return subprocess.run(
            [sys.executable, "-B", str(pathlib.Path(__file__).resolve().parent / "run_search.py"),
             "--cases", str(cases), "--url", "http://127.0.0.1:9", "--token", "fixture-token",
             "--out", str(directory / "out.jsonl"), *arguments],
            env=environment, capture_output=True, text=True, timeout=60)

    def test_the_fixture_url_comes_from_FIXTURE_DATABASE_URL_and_its_password_reaches_psql_alone(self):
        url = "postgres://tester:not-a-secret%40fix@127.0.0.1:5999/searchfix?sslmode=disable"
        result = self.run_search(fixture_url=url)
        self.assertEqual(result.returncode, 0, result.stderr)
        (call,) = [json.loads(line) for line in self.calls.read_text().splitlines()]
        self.assertEqual(call["argv"][0], "postgres://tester@127.0.0.1:5999/searchfix?sslmode=disable")
        self.assertEqual(call["PGPASSWORD"], "not-a-secret@fix")
        for argument in call["argv"]:
            self.assertNotIn("not-a-secret", argument)

    def test_fixture_dsn_is_not_a_recognized_argument(self):
        option = self.run_search("--fixture-dsn", "postgres://h/searchfix",
                                 fixture_url="postgres://h/searchfix")
        self.assertEqual(option.returncode, 2)
        self.assertIn("unrecognized arguments: --fixture-dsn", option.stderr)
        self.assertFalse(self.calls.exists())


if __name__ == "__main__":
    unittest.main()
