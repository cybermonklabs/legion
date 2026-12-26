import ctypes
import importlib.util
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("loopback_dsn", Path(__file__).with_name("loopback-dsn.py"))
loopback = importlib.util.module_from_spec(spec)
spec.loader.exec_module(loopback)


class ConnectionBoundaryTest(unittest.TestCase):
    def test_service_parameters_are_refused_after_decoding(self):
        marker = "SYNTHETIC_SERVICE"
        for dsn in (
            "host=127.0.0.1 service=''",
            f"host=127.0.0.1 service='{marker}'",
            "postgresql://127.0.0.1/db?service=",
            "postgresql://127.0.0.1/db?%73ervice=",
            f"postgresql://127.0.0.1/db?%73ervice={marker}",
        ):
            with self.subTest(dsn=dsn):
                with self.assertRaisesRegex(loopback.Refusal, r"\bservice\b") as refused:
                    loopback.host_and_keywords(dsn, "the test must not connect")
                self.assertNotIn(marker, str(refused.exception))
        host, keywords = loopback.host_and_keywords("host=127.0.0.1 application_name=retained", "test")
        self.assertEqual(host, "127.0.0.1")
        self.assertEqual(keywords["application_name"], "retained")

    def test_sslpassword_presence_is_refused_only_on_opt_in(self):
        for dsn in (
            "host=127.0.0.1 sslpassword=''",
            "postgresql://127.0.0.1/db?%73slpassword=SYNTHETIC_PASSPHRASE",
        ):
            with self.subTest(dsn=dsn):
                self.assertEqual(loopback.host_and_keywords(dsn, "test")[0], "127.0.0.1")
                with self.assertRaisesRegex(loopback.Refusal, r"\bsslpassword\b") as refused:
                    loopback.host_and_keywords(dsn, "test", reject_sslpassword=True)
                self.assertNotIn("SYNTHETIC_PASSPHRASE", str(refused.exception))

    def test_shell_guard_passes_the_credential_opt_in(self):
        shell_guard = Path(__file__).with_name("loopback-dsn.sh")
        marker = "SYNTHETIC_SHELL_PASSPHRASE"
        valid = "host=127.0.0.1"
        protected = f"{valid} sslpassword='{marker}'"
        for dsn, options, outcome in (
            (valid, ["--reject-sslpassword"], "host"),
            (protected, [], "host"),
            (protected, ["--reject-sslpassword"], "refusal"),
            (protected, ["--dbname", "--reject-sslpassword"], "usage"),
        ):
            with self.subTest(options=options, outcome=outcome):
                result = subprocess.run(
                    [
                        "bash", "-c",
                        'source "$1"; status=0; require_loopback_env guard_result TEST_DSN test "${@:2}"'
                        ' || status=$?; printf "%s\\n" "$guard_result"; exit "$status"',
                        "bash", str(shell_guard), *options,
                    ],
                    env=dict(os.environ, TEST_DSN=dsn),
                    capture_output=True,
                    check=False,
                )
                self.assertEqual(result.stderr, b"")
                if outcome == "host":
                    self.assertEqual(result.returncode, 0)
                    self.assertEqual(result.stdout.strip(), b"127.0.0.1")
                else:
                    self.assertEqual(result.returncode, 1)
                    lines = result.stdout.splitlines()
                    credential_refusal = (
                        len(lines) == 1
                        and lines[0].startswith(b"TEST_DSN ")
                        and b"sslpassword" in lines[0]
                    )
                    self.assertEqual(credential_refusal, outcome == "refusal")
                    if outcome == "usage":
                        self.assertIn(b"usage:", result.stdout)
                    self.assertNotIn(marker.encode(), result.stdout)

    def test_database_rewrite_keeps_the_same_credential_opt_in(self):
        script = Path(__file__).with_name("loopback-dsn.py")
        marker = "SYNTHETIC_REWRITE_PASSPHRASE"
        for options, status in (
            (["--dbname", "scratch"], 0),
            (["--dbname", "scratch", "--reject-sslpassword"], 1),
            (["--reject-sslpassword", "--dbname", "scratch"], 1),
        ):
            with self.subTest(options=options):
                result = subprocess.run(
                    [sys.executable, "-B", str(script), "TEST_DSN", "test", *options],
                    env=dict(os.environ, TEST_DSN=f"host=127.0.0.1 dbname=original sslpassword='{marker}'"),
                    capture_output=True,
                    check=False,
                )
                self.assertEqual(result.returncode, status)
                if status == 0:
                    _, settings = loopback.host_and_keywords(result.stdout.decode().strip(), "test")
                    self.assertEqual(settings["dbname"], "scratch")
                    self.assertEqual(settings["sslpassword"], marker)
                else:
                    self.assertFalse(result.stdout)
                    self.assertIn(b"sslpassword", result.stderr)
                    self.assertNotIn(marker.encode(), result.stderr)

    def test_only_option_arguments_can_turn_on_credential_rejection(self):
        script = Path(__file__).with_name("loopback-dsn.py")
        dsn = "host=127.0.0.1 dbname=original application_name='--reject-sslpassword'"
        for arguments, status in (
            (["TEST_DSN", "test", "--reject-sslpassword", "--dbname", "scratch"], 0),
            (["TEST_DSN", "test", "--dbname", "scratch", "--reject-sslpassword"], 0),
            (["TEST_DSN", "test", "--dbname", "--reject-sslpassword"], 2),
            (["--reject-sslpassword", "test"], 2),
            (["TEST_DSN", "--reject-sslpassword"], 2),
        ):
            with self.subTest(arguments=arguments):
                result = subprocess.run(
                    [sys.executable, "-B", str(script), *arguments],
                    env={**os.environ, "TEST_DSN": dsn, "--reject-sslpassword": dsn},
                    capture_output=True,
                    check=False,
                )
                self.assertEqual(result.returncode, status)
                if status == 0:
                    _, settings = loopback.host_and_keywords(result.stdout.decode().strip(), "test")
                    self.assertEqual(settings["dbname"], "scratch")
                    self.assertEqual(settings["application_name"], "--reject-sslpassword")
                else:
                    self.assertFalse(result.stdout)

    def test_non_loopback_is_refused_without_logging_the_host(self):
        for dsn, field, marker in (
            ("postgresql://localhost?sslmode=disable@private-host.invalid/db", "host", "private-host.invalid"),
            ("host=127.0.0.1 hostaddr=192.0.2.44", "hostaddr", "192.0.2.44"),
            ("host=127.0.0.1,private-list-host.invalid", "list", "private-list-host.invalid"),
        ):
            with self.subTest(dsn=dsn):
                with self.assertRaisesRegex(loopback.Refusal, rf"\b{field}\b") as refused:
                    loopback.host_and_keywords(dsn, "the test must not connect")
                self.assertNotIn(marker, str(refused.exception))

    def test_exact_library_needs_no_host_discovery(self):
        with patch.object(ctypes.util, "find_library", side_effect=AssertionError("host discovery is unavailable")):
            self.assertEqual(loopback.host_and_keywords("host=::1", "test")[0], "::1")
            loaded = Path(loopback.libpq()._name)
            self.assertTrue(loaded.is_relative_to(Path(os.environ["TEST_SRCDIR"])))
            self.assertTrue(loaded.samefile(os.environ["LOOPBACK_LIBPQ"]))

    def test_invalid_explicit_library_never_falls_back(self):
        with tempfile.TemporaryDirectory() as temporary:
            invalid = Path(temporary) / "not-a-library"
            invalid.write_text("not a shared library")
            for selected in ("", "libpq.so.5", str(invalid), str(invalid.with_name("missing"))):
                with self.subTest(selected=selected), patch.dict(os.environ, {"LOOPBACK_LIBPQ": selected}), patch.object(
                    ctypes.util, "find_library", side_effect=AssertionError("fallback is forbidden")
                ), self.assertRaises(loopback.Refusal):
                    loopback.libpq()

    def test_malformed_connection_values_stay_out_of_helper_errors(self):
        marker = "SYNTHETIC_CONNECTION_MARKER"
        helper = Path(__file__).with_name("delivery-intents-db.py")
        for dsn, status in (
            (f"host=127.0.0.1password={marker} dbname=x", 1),
            (f"host=127.0.0.1 sslmode=disablepassword={marker} dbname=x", 2),
        ):
            with self.subTest(status=status):
                result = subprocess.run(
                    [sys.executable, "-B", str(helper), "env", "TEST_DSN", "-c", "select 1"],
                    env=dict(os.environ, TEST_DSN=dsn),
                    capture_output=True,
                    check=False,
                )
                self.assertEqual(result.returncode, status)
                self.assertNotIn(marker.encode(), result.stdout + result.stderr)

    def test_passfile_warnings_do_not_echo_connection_settings(self):
        marker = "SYNTHETIC_PASSFILE_MARKER"
        helper = Path(__file__).with_name("delivery-intents-db.py")
        with tempfile.TemporaryDirectory() as temporary:
            passfile = Path(temporary) / marker
            passfile.touch(mode=0o644)
            passfile.chmod(0o644)
            dsn = f"host=127.0.0.1 port=9 dbname=x user=x sslmode=disable connect_timeout=1 passfile={passfile}"
            arguments = [str(helper), "env", "TEST_DSN", "-c", "select 1"]
            options = dict(env=dict(os.environ, TEST_DSN=dsn), capture_output=True, check=False)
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


if __name__ == "__main__":
    unittest.main()
