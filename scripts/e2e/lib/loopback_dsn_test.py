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
from contextlib import nullcontext
import ctypes.util
import importlib.util
import json
import sys
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("loopback_dsn", sys.argv[1])
guard = importlib.util.module_from_spec(spec)
spec.loader.exec_module(guard)
answers = []
for row in json.load(sys.stdin):
    if row.get("no_discovery"):
        discovery = patch.object(
            ctypes.util, "find_library", side_effect=AssertionError("host discovery is forbidden")
        )
    elif "discovered_library" in row:
        discovery = patch.object(ctypes.util, "find_library", return_value=row["discovered_library"])
    else:
        discovery = nullcontext()
    with discovery:
        try:
            operation = row["operation"]
            if operation == "library":
                library = guard.libpq()
                answer = {
                    "library": library._name,
                    "read": guard.parsed(library, b"host=localhost user='a user'"),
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
        cls.environment = dict(os.environ, PYTHONDONTWRITEBYTECODE="1")
        pgbin = os.environ.get("PGBIN")
        if pgbin:
            libraries = list((Path(pgbin).resolve().parent / "root/usr/lib").glob("*/libpq.so.5"))
            if len(libraries) != 1 or not libraries[0].is_file():
                raise AssertionError("PGBIN must supply exactly one declared root/usr/lib/*/libpq.so.5")
            cls.declared_library = libraries[0].resolve()
            cls.environment["LD_LIBRARY_PATH"] = str(cls.declared_library.parent)
        elif os.environ.get("TEST_SRCDIR"):
            raise AssertionError("the sealed guard test requires the declared postgresql tool's PGBIN")
        else:
            selected = cls.environment.get("LOOPBACK_LIBPQ", "")
            if not Path(selected).is_absolute() or not Path(selected).is_file():
                raise AssertionError("set PGBIN or LOOPBACK_LIBPQ to supply an absolute libpq test library")
            cls.declared_library = Path(selected).resolve()
        cls.environment["LOOPBACK_LIBPQ"] = str(cls.declared_library)

    def imported(self, rows, *, environment=None):
        result = subprocess.run(
            [sys.executable, "-B", "-c", IMPORT_DRIVER, str(DIRECTORY / "loopback-dsn.py")],
            input=json.dumps(rows),
            text=True,
            capture_output=True,
            env=self.environment if environment is None else environment,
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
        environment = dict(self.environment)
        environment.pop("LOOPBACK_LIBPQ")
        answer, = self.imported(
            [{"operation": "library", "discovered_library": str(self.declared_library)}],
            environment=environment,
        )
        self.assertNotIn("error", answer)
        self.assertNotIn("refusal", answer)
        self.assertEqual(answer["read"], {"host": "localhost", "user": "a user"})
        self.assertEqual(Path(answer["library"]).resolve(), self.declared_library)

    def test_exact_library_needs_no_host_discovery(self):
        host, library = self.imported([
            {"operation": "host", "dsn": "host=::1", "what": WHAT, "no_discovery": True},
            {"operation": "library", "no_discovery": True},
        ])
        self.assertEqual(host, {"host": "::1", "read": {"host": "::1"}})
        self.assertEqual(library, {
            "library": str(self.declared_library),
            "read": {"host": "localhost", "user": "a user"},
        })

    def test_the_bazel_tool_supplies_the_declared_library(self):
        if not os.environ.get("TEST_SRCDIR"):
            self.skipTest("only the Bazel target names the loopback_libpq tool")
        supplied = Path(os.environ["LOOPBACK_LIBPQ"])
        self.assertTrue(supplied.is_relative_to(os.environ["TEST_SRCDIR"]))
        self.assertEqual(supplied.read_bytes(), self.declared_library.read_bytes())
        # A script gets the tool's variable alone, with no LD_LIBRARY_PATH.
        environment = dict(self.environment, LOOPBACK_LIBPQ=str(supplied))
        environment.pop("LD_LIBRARY_PATH", None)
        answer, = self.imported([{"operation": "library", "no_discovery": True}], environment=environment)
        self.assertEqual(answer.get("library"), str(supplied), answer)

    def test_invalid_explicit_library_never_falls_back(self):
        with tempfile.TemporaryDirectory(prefix="loopback-dsn-test-") as temporary:
            invalid = Path(temporary) / "not-a-library"
            invalid.write_text("not a shared library")
            unnamed, unloadable = "must name an existing absolute libpq file", "does not load as libpq"
            for selected, reason in (
                ("", unnamed), ("libpq.so.5", unnamed), (str(invalid), unloadable),
                (str(invalid.with_name("missing")), unnamed),
            ):
                with self.subTest(selected=selected):
                    answer, = self.imported(
                        [{"operation": "library", "no_discovery": True}],
                        environment=dict(self.environment, LOOPBACK_LIBPQ=selected),
                    )
                    self.assertIn("refusal", answer)
                    self.assertIn(reason, answer["refusal"])

    def test_malformed_connection_values_stay_out_of_helper_errors(self):
        marker = "SYNTHETIC_CONNECTION_MARKER"
        helper = DIRECTORY / "delivery-intents-db.py"
        for dsn, status, reason in (
            (f"host=127.0.0.1password={marker} dbname=x", 1, b"connection input refused"),
            (f"host=127.0.0.1 sslmode=disablepassword={marker} dbname=x", 2, b"connection failed before SQL execution"),
        ):
            with self.subTest(status=status):
                result = subprocess.run(
                    [sys.executable, "-B", str(helper), "env", NAME, "-c", "select 1"],
                    env=dict(self.environment, **{NAME: dsn}),
                    capture_output=True,
                    check=False,
                    timeout=10,
                )
                self.assertEqual(result.returncode, status)
                self.assertIn(reason, result.stderr)
                self.assertNotIn(marker.encode(), result.stdout + result.stderr)

    def test_passfile_warnings_do_not_echo_connection_settings(self):
        marker = "SYNTHETIC_PASSFILE_MARKER"
        helper = DIRECTORY / "delivery-intents-db.py"
        with tempfile.TemporaryDirectory(prefix="loopback-dsn-test-") as temporary:
            passfile = Path(temporary) / marker
            passfile.touch(mode=0o644)
            passfile.chmod(0o644)
            dsn = f"host=127.0.0.1 port=9 dbname=x user=x sslmode=disable connect_timeout=1 passfile={passfile}"
            arguments = [str(helper), "env", NAME, "-c", "select 1"]
            options = dict(
                env=dict(self.environment, **{NAME: dsn}),
                capture_output=True,
                check=False,
                timeout=10,
            )
            without_suppression = (
                "from contextlib import nullcontext\n"
                "import runpy, sys\n"
                "main = runpy.run_path(sys.argv[1])['main']\n"
                "main.__globals__['suppress_libpq_stderr'] = nullcontext\n"
                "sys.exit(main(sys.argv[2:]))"
            )
            control = subprocess.run([sys.executable, "-B", "-c", without_suppression, *arguments], **options)
            self.assertEqual(control.returncode, 2)
            self.assertIn(marker.encode(), control.stderr)
            result = subprocess.run([sys.executable, "-B", *arguments], **options)
            self.assertEqual(result.returncode, 2)
            self.assertNotIn(marker.encode(), result.stdout + result.stderr)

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
            ("keyword empty", f"host=localhost service='' password={CANARY}", "must carry no service"),
            ("URI empty", f"postgres://u:{CANARY}@localhost/db?service=", "must carry no service"),
            ("encoded key empty", f"postgres://u:{CANARY}@localhost/db?%73ervice=", "must carry no service"),
            ("encoded key and value", f"postgres://localhost/db?%73ervice={ENCODED_CANARY}", "must carry no service"),
            ("keyword value", f"host=localhost service={CANARY}", "must carry no service"),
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
            ("rejected host", f"postgres://u:p@{CANARY}/db", "must name 127.0.0.1"),
            ("decoded host", f"postgres://localhost/db?%68ost={ENCODED_CANARY}", "must name 127.0.0.1"),
            ("hostaddr", f"host=localhost hostaddr={CANARY}", "must carry no hostaddr"),
            ("decoded hostaddr", f"postgres://localhost/db?%68ostaddr={ENCODED_CANARY}", "must carry no hostaddr"),
            ("host list", f"host=localhost,{CANARY}", "must name one host"),
            ("decoded host list", f"postgres://localhost/db?host=localhost%2C{ENCODED_CANARY}", "must name one host"),
            ("malformed userinfo", f"postgres://u:p@{CANARY}@localhost/db", "must name 127.0.0.1"),
            ("question in userinfo", f"postgres://localhost?x:p@{CANARY}/db", "must name 127.0.0.1"),
            ("missing host", f"user={CANARY} dbname=db", "names no host"),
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
                rows.append((
                    f"decoded {keyword} {control}", f"postgres://localhost/db?{keyword}={ENCODED_CANARY}{control}",
                    f"gives {keyword} a character that does not print",
                ))
        self.refusals(rows)

    def test_dbname_refuses_unprintable_decoded_keywords(self):
        for keyword in ("password", "sslpassword", "application_name"):
            dsn = f"postgres://localhost/db?{keyword}={ENCODED_CANARY}%0A"
            with self.subTest(keyword=keyword, surface="host"):
                result = self.cli(dsn)
                self.assertEqual((result.returncode, result.stdout, result.stderr), (0, "localhost\n", ""))
            with self.subTest(keyword=keyword, surface="dbname"):
                self.assert_refusal(self.cli(dsn, "--dbname", "owned"), f"gives {keyword} a character that does not print")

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
