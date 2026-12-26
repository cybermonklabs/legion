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
        for dsn in (
            "host=127.0.0.1 service=''",
            "host=127.0.0.1 service=x",
            "postgresql://127.0.0.1/db?service=",
            "postgresql://127.0.0.1/db?%73ervice=",
        ):
            with self.subTest(dsn=dsn), self.assertRaises(loopback.Refusal):
                loopback.host_and_keywords(dsn, "the test must not connect")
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
                with self.assertRaises(loopback.Refusal) as refused:
                    loopback.host_and_keywords(dsn, "test", reject_sslpassword=True)
                self.assertNotIn("SYNTHETIC_PASSPHRASE", str(refused.exception))

    def test_shell_guard_passes_the_credential_opt_in(self):
        shell_guard = Path(__file__).with_name("loopback-dsn.sh")
        for dsn, options, status in (
            ("host=127.0.0.1", ["--reject-sslpassword"], 0),
            ("host=127.0.0.1 sslpassword=''", [], 0),
            ("host=127.0.0.1 sslpassword=''", ["--reject-sslpassword"], 1),
        ):
            with self.subTest(dsn=dsn, options=options):
                result = subprocess.run(
                    [
                        "bash", "-c",
                        'source "$1"; require_loopback_env guard_result TEST_DSN test "${@:2}"',
                        "bash", str(shell_guard), *options,
                    ],
                    env=dict(os.environ, TEST_DSN=dsn),
                    capture_output=True,
                    check=False,
                )
                self.assertEqual(result.returncode, status)

    def test_database_rewrite_keeps_the_same_credential_opt_in(self):
        script = Path(__file__).with_name("loopback-dsn.py")
        for options, status in (
            (["--dbname", "scratch"], 0),
            (["--dbname", "scratch", "--reject-sslpassword"], 1),
        ):
            with self.subTest(options=options):
                result = subprocess.run(
                    [sys.executable, "-B", str(script), "TEST_DSN", "test", *options],
                    env=dict(os.environ, TEST_DSN="host=127.0.0.1 dbname=original sslpassword=''"),
                    capture_output=True,
                    check=False,
                )
                self.assertEqual(result.returncode, status)
                if status == 0:
                    _, settings = loopback.host_and_keywords(result.stdout.decode().strip(), "test")
                    self.assertEqual(settings["dbname"], "scratch")
                    self.assertEqual(settings["sslpassword"], "")
                else:
                    self.assertFalse(result.stdout)

    def test_credential_flag_is_not_a_database_name_or_part_of_the_dsn(self):
        script = Path(__file__).with_name("loopback-dsn.py")
        dsn = "host=127.0.0.1 dbname=original application_name='--reject-sslpassword'"
        for options, status in (
            (["--reject-sslpassword", "--dbname", "scratch"], 0),
            (["--dbname", "scratch", "--reject-sslpassword"], 0),
            (["--dbname", "--reject-sslpassword"], 2),
        ):
            with self.subTest(options=options):
                result = subprocess.run(
                    [sys.executable, "-B", str(script), "TEST_DSN", "test", *options],
                    env=dict(os.environ, TEST_DSN=dsn),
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
        dsn = "postgresql://localhost?sslmode=disable@private-host.invalid/db"
        with self.assertRaises(loopback.Refusal) as refused:
            loopback.host_and_keywords(dsn, "the test must not connect")
        self.assertNotIn("private-host.invalid", str(refused.exception))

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
            result = subprocess.run(
                [sys.executable, "-B", str(helper), "env", "TEST_DSN", "-c", "select 1"],
                env=dict(os.environ, TEST_DSN=dsn),
                capture_output=True,
                check=False,
            )
            self.assertEqual(result.returncode, 2)
            self.assertNotIn(marker.encode(), result.stdout + result.stderr)


if __name__ == "__main__":
    unittest.main()
