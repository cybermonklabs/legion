import ctypes.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from urllib.parse import quote


DIRECTORY = Path(__file__).resolve().parent
NAME = "LOOPBACK_DSN_TEST_INPUT"
WHAT = "this test creates its own database"
CANARY = "loopback_guard_CANARY_71d9"
ENCODED_CANARY = "".join(f"%{ord(character):02X}" for character in CANARY)

IMPORT_DRIVER = """
import importlib.util
import json
from pathlib import Path
import sys

spec = importlib.util.spec_from_file_location("loopback_dsn", sys.argv[1])
guard = importlib.util.module_from_spec(spec)
spec.loader.exec_module(guard)
answers = []
for row in json.load(sys.stdin):
    try:
        operation = row["operation"]
        if operation == "library":
            library = guard.libpq()
            answer = {
                "library": library._name,
                "read": guard.parsed(library, b"host=localhost user='a user' password='p\\\\ass'"),
            }
        elif operation == "parse":
            answer = guard.parsed(guard.libpq(), row["dsn"].encode())
        else:
            options = {"reject_sslpassword": True} if row.get("reject") else {}
            host, read = guard.host_and_keywords(row["dsn"], row["what"], **options)
            answer = {"host": host, "read": read}
            if operation == "rewrite":
                rewritten = guard.rewritten(row["dsn"], row["what"], row["database"])
                answer["rewritten"] = guard.parsed(guard.libpq(), rewritten.encode())
        answers.append(answer)
    except guard.Refusal as error:
        answers.append({"refusal": str(error)})
    except Exception as error:
        answers.append({"error": type(error).__name__, "message": str(error)})
json.dump(answers, sys.stdout)
"""

SHELL_DRIVER = """
. "$1"
name=$3
if [ "$2" = env ]; then
  require_loopback_env answer "$name" "$4" "${@:5}"
else
  require_loopback_dsn answer "$name" "${!name}" "$4" "${@:5}"
fi
status=$?
if [ "$status" -eq 0 ]; then
  printf '%s\\n' "$answer"
else
  printf '%s\\n' "$answer" >&2
fi
exit "$status"
"""


class LoopbackDsnTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temporary = tempfile.TemporaryDirectory(prefix="loopback-dsn-test-")
        cls.addClassCleanup(cls.temporary.cleanup)
        cls.environment = dict(os.environ, PYTHONDONTWRITEBYTECODE="1")
        cls.declared_library = None
        pgbin = os.environ.get("PGBIN")
        if pgbin:
            libraries = list((Path(pgbin).resolve().parent / "root/usr/lib").glob("*/libpq.so.5"))
            if len(libraries) != 1 or not libraries[0].is_file():
                raise AssertionError("PGBIN must supply exactly one declared root/usr/lib/*/libpq.so.5")
            cls.declared_library = libraries[0].resolve()
            adapter = Path(cls.temporary.name)
            (adapter / "sitecustomize.py").write_text(
                "import ctypes.util, os\n"
                "_find_library = ctypes.util.find_library\n"
                "def _declared_library(name):\n"
                "    return os.environ['LEGION_TEST_LIBPQ'] if name == 'pq' else _find_library(name)\n"
                "ctypes.util.find_library = _declared_library\n"
            )
            cls.environment["LEGION_TEST_LIBPQ"] = str(cls.declared_library)
            cls.environment["PYTHONPATH"] = os.pathsep.join(
                path for path in (str(adapter), os.environ.get("PYTHONPATH", "")) if path
            )
            cls.environment["LD_LIBRARY_PATH"] = str(cls.declared_library.parent)
        elif os.environ.get("TEST_SRCDIR"):
            raise AssertionError("the sealed guard test requires the declared postgresql tool's PGBIN")
        elif ctypes.util.find_library("pq") is None:
            raise AssertionError("the guard test requires libpq; safety tests must not skip")

    def imported(self, rows):
        result = subprocess.run(
            [sys.executable, "-B", "-c", IMPORT_DRIVER, str(DIRECTORY / "loopback-dsn.py")],
            input=json.dumps(rows),
            text=True,
            capture_output=True,
            env=self.environment,
            timeout=10,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stderr, "")
        return json.loads(result.stdout)

    def cli(self, dsn, *options):
        return subprocess.run(
            [sys.executable, "-B", str(DIRECTORY / "loopback-dsn.py"), NAME, WHAT, *options],
            text=True,
            capture_output=True,
            env=dict(self.environment, **{NAME: dsn}),
            timeout=10,
        )

    def shell(self, dsn, *options, form="env"):
        return subprocess.run(
            ["bash", "-c", SHELL_DRIVER, "-", str(DIRECTORY / "loopback-dsn.sh"), form, NAME, WHAT, *options],
            text=True,
            capture_output=True,
            env=dict(self.environment, **{NAME: dsn}),
            timeout=10,
        )

    def assert_private(self, text):
        self.assertNotIn(CANARY, text)
        self.assertNotIn(ENCODED_CANARY, text)
        self.assertNotIn("Traceback", text)

    def assert_refusal(self, result, reason):
        self.assert_private(result.stdout + result.stderr)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, "")
        self.assertEqual(len(result.stderr.splitlines()), 1, result.stderr)
        self.assertIn(NAME, result.stderr)
        self.assertIn(reason, result.stderr)

    def refusals(self, rows, *, reject=False):
        imported = self.imported([
            {"operation": "host", "dsn": dsn, "what": WHAT, "reject": reject}
            for _, dsn, _ in rows
        ])
        options = ("--reject-sslpassword",) if reject else ()
        for (label, dsn, reason), answer in zip(rows, imported):
            with self.subTest(row=label, surface="import"):
                self.assertIn("refusal", answer)
                self.assert_private(answer["refusal"])
                self.assertEqual(len(answer["refusal"].splitlines()), 1)
                self.assertIn(reason, answer["refusal"])
            for surface, run in (("cli", self.cli), ("shell", self.shell)):
                with self.subTest(row=label, surface=surface):
                    self.assert_refusal(run(dsn, *options), reason)

    def test_declared_libpq_loads_real_parser(self):
        answer, = self.imported([{"operation": "library"}])
        self.assertNotIn("error", answer)
        self.assertNotIn("refusal", answer)
        self.assertEqual(answer["read"], {"host": "localhost", "user": "a user", "password": "pass"})
        if self.declared_library is not None:
            self.assertEqual(Path(answer["library"]).resolve(), self.declared_library)
        else:
            self.assertIn("pq", answer["library"])

    def test_accepted_hosts_are_byte_identical(self):
        rows = [
            ("postgres://u:p@127.0.0.1:5433/db", "127.0.0.1"),
            ("postgresql://localhost/db", "localhost"),
            ("postgres://[::1]:5433/db", "::1"),
            ("host=::1 dbname=db", "::1"),
            ("postgres://localhost/db?%68ost=127.0.0.1", "127.0.0.1"),
            ("postgres://evil.example?x=@localhost/db", "localhost"),
            ("postgres://u@localhost:5432@10.1.2.3/db", "localhost"),
        ]
        imported = self.imported([
            {"operation": "host", "dsn": dsn, "what": WHAT} for dsn, _ in rows
        ])
        for (dsn, host), answer in zip(rows, imported):
            with self.subTest(dsn=dsn, surface="import"):
                self.assertEqual(answer["host"], host)
            for surface, run in (("cli", self.cli), ("shell", self.shell)):
                with self.subTest(dsn=dsn, surface=surface):
                    result = run(dsn)
                    self.assertEqual((result.returncode, result.stdout, result.stderr), (0, host + "\n", ""))

    def test_service_presence_refuses_empty_and_encoded(self):
        self.refusals([
            ("keyword empty", f"host=localhost service='' password={CANARY}", "service"),
            ("URI empty", f"postgres://u:{CANARY}@localhost/db?service=", "service"),
            ("encoded key empty", f"postgres://u:{CANARY}@localhost/db?%73ervice=", "service"),
            ("encoded key and value", f"postgres://localhost/db?%73ervice={ENCODED_CANARY}", "service"),
            ("keyword value", f"host=localhost service={CANARY}", "service"),
        ])

    def test_sslpassword_is_opt_in_and_presence_based(self):
        absent = f"postgres://u:{CANARY}@localhost/db?sslmode=require"
        answer, = self.imported([{"operation": "host", "dsn": absent, "what": WHAT, "reject": True}])
        with self.subTest(row="absent", surface="import"):
            self.assertEqual(answer.get("host"), "localhost", answer)
        for surface, run in (("cli", self.cli), ("shell", self.shell)):
            with self.subTest(row="absent", surface=surface):
                result = run(absent, "--reject-sslpassword")
                self.assertEqual((result.returncode, result.stdout, result.stderr), (0, "localhost\n", ""))
        self.refusals([
            ("keyword empty", f"host=localhost password={CANARY} sslpassword=''", "sslpassword"),
            ("URI empty", f"postgres://u:{CANARY}@localhost/db?sslpassword=", "sslpassword"),
            ("URI value", f"postgres://localhost/db?sslpassword={CANARY}", "sslpassword"),
            ("encoded key empty", f"postgres://u:{CANARY}@localhost/db?%73slpassword=", "sslpassword"),
            ("encoded key and value", f"postgres://localhost/db?%73slpassword={ENCODED_CANARY}", "sslpassword"),
        ], reject=True)

    def test_default_sslpassword_and_other_options_survive_import_and_dbname(self):
        password = "p'ass\\word "
        rows = []
        expected = []
        for key, passphrase in [
            ("sslpassword", "quote'phrase"),
            ("%73slpassword", "back\\slash"),
            ("sslpassword", "trailing  "),
            ("%73slpassword", "long-" + "v" * 8192),
            ("sslpassword", ""),
            ("sslpassword", "--reject-sslpassword"),
        ]:
            dsn = (
                f"postgresql://user%20name:{quote(password, safe='')}@localhost:5433/original"
                f"?sslmode=require&{key}={quote(passphrase, safe='')}"
                "&application_name=guard%20test&options=-c%20work_mem%3D4MB&connect_timeout=7"
            )
            rows.append(dsn)
            expected.append({
                "host": "localhost", "port": "5433", "dbname": "original", "user": "user name",
                "password": password, "sslpassword": passphrase, "sslmode": "require",
                "application_name": "guard test", "options": "-c work_mem=4MB", "connect_timeout": "7",
            })
        imported = self.imported([
            {"operation": "rewrite", "dsn": dsn, "what": WHAT, "database": "owned 'database\\ name"}
            for dsn in rows
        ])
        rewritten_rows = []
        for index, (dsn, want, answer) in enumerate(zip(rows, expected, imported)):
            with self.subTest(row=index, surface="import"):
                self.assertEqual(answer, {
                    "host": "localhost", "read": want,
                    "rewritten": dict(want, dbname="owned 'database\\ name"),
                })
            with self.subTest(row=index, surface="cli"):
                result = self.cli(dsn, "--dbname", "owned 'database\\ name")
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stderr, "")
                rewritten_rows.append({"operation": "parse", "dsn": result.stdout.rstrip("\n")})
        self.assertEqual(self.imported(rewritten_rows), [dict(want, dbname="owned 'database\\ name") for want in expected])

    def test_refusals_do_not_echo_decoded_dsn_values(self):
        self.refusals([
            ("rejected host", f"postgres://u:p@{CANARY}/db", "host"),
            ("decoded host", f"postgres://localhost/db?%68ost={ENCODED_CANARY}", "host"),
            ("hostaddr", f"host=localhost hostaddr={CANARY}", "hostaddr"),
            ("decoded hostaddr", f"postgres://localhost/db?%68ostaddr={ENCODED_CANARY}", "hostaddr"),
            ("host list", f"host=localhost,{CANARY}", "host"),
            ("decoded host list", f"postgres://localhost/db?host=localhost%2C{ENCODED_CANARY}", "host"),
            ("malformed userinfo", f"postgres://u:p@{CANARY}@localhost/db", "host"),
            ("question in userinfo", f"postgres://localhost?x:p@{CANARY}/db", "host"),
            ("missing host", f"user={CANARY} dbname=db", "host"),
        ])

    def test_unparseable_and_control_character_refusals_are_private(self):
        rows = [
            ("unclosed quote", f"host=localhost password='{CANARY}", "parse"),
            ("unknown keyword", f"not_a_libpq_keyword={CANARY}", "parse"),
            ("bad percent escape", f"postgres://u:{CANARY}%ZZ@localhost/db", "parse"),
        ]
        for label, control in (("newline", "\n"), ("escape", "\x1b"), ("DEL", "\x7f"), ("C1", "\x9b"), ("bidi", "\u202e")):
            rows.append((label, f"host=localhost password='{CANARY}{control}'", "print"))
        for keyword in ("host", "hostaddr", "service"):
            for control in ("%0A", "%1B", "%FF"):
                rows.append((f"decoded {keyword} {control}", f"postgres://localhost/db?{keyword}={ENCODED_CANARY}{control}", keyword))
        self.refusals(rows)

    def test_dbname_refuses_unprintable_decoded_keywords(self):
        for keyword in ("password", "sslpassword", "application_name"):
            dsn = f"postgres://localhost/db?{keyword}={ENCODED_CANARY}%0A"
            with self.subTest(keyword=keyword, surface="host"):
                result = self.cli(dsn)
                self.assertEqual((result.returncode, result.stdout, result.stderr), (0, "localhost\n", ""))
            with self.subTest(keyword=keyword, surface="dbname"):
                self.assert_refusal(self.cli(dsn, "--dbname", "owned"), keyword)

    def test_option_is_not_consumed_as_a_database_name_or_dsn(self):
        dsn = f"postgres://u:{CANARY}@localhost/db?application_name=--reject-sslpassword"
        for options in (("--reject-sslpassword",), ("--dbname", "owned", "--reject-sslpassword"), ("--reject-sslpassword", "--dbname", "owned")):
            with self.subTest(options=options):
                result = self.cli(dsn, *options)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stderr, "")
                if "--dbname" in options:
                    answer, = self.imported([{"operation": "parse", "dsn": result.stdout.rstrip("\n")}])
                    self.assertEqual(answer["dbname"], "owned")
                    self.assertEqual(answer["application_name"], "--reject-sslpassword")
                else:
                    self.assertEqual(result.stdout, "localhost\n")
        with self.subTest(row="flag is not a database name"):
            result = self.cli(dsn, "--dbname", "--reject-sslpassword")
            self.assertEqual(result.returncode, 2)
            self.assertEqual(result.stdout, "")
            self.assert_private(result.stderr)
        with self.subTest(row="environment remains the DSN"):
            self.assert_refusal(self.cli("--reject-sslpassword", "--reject-sslpassword"), "parse")
        protected = f"postgres://u:{CANARY}@localhost/db?sslpassword="
        for options in (("--dbname", "owned", "--reject-sslpassword"), ("--reject-sslpassword", "--dbname", "owned")):
            with self.subTest(row="rewrite opts in", options=options):
                self.assert_refusal(self.cli(protected, *options), "sslpassword")

    def test_shell_dsn_form_forwards_policy(self):
        dsn = f"host=localhost password={CANARY} sslpassword=''"
        result = self.shell(dsn, form="dsn")
        self.assertEqual((result.returncode, result.stdout, result.stderr), (0, "localhost\n", ""))
        self.assert_refusal(self.shell(dsn, "--reject-sslpassword", form="dsn"), "sslpassword")


if __name__ == "__main__":
    unittest.main()
