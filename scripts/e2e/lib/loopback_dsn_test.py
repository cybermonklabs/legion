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
    @classmethod
    def setUpClass(cls):
        cls.library = next(Path(os.environ["PGBIN"]).parent.glob("root/usr/lib/*/libpq.so.5")).resolve()

    def test_service_parameters_are_refused_after_decoding(self):
        with patch.dict(os.environ, {"LOOPBACK_LIBPQ": str(self.library)}):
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

    def test_exact_library_needs_no_host_discovery(self):
        with patch.dict(os.environ, {"LOOPBACK_LIBPQ": str(self.library)}), patch.object(
            ctypes.util, "find_library", side_effect=AssertionError("host discovery is unavailable")
        ):
            self.assertEqual(loopback.host_and_keywords("host=::1", "test")[0], "::1")
            self.assertEqual(Path(loopback.libpq()._name), self.library)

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
                    env=dict(os.environ, LOOPBACK_LIBPQ=str(self.library), TEST_DSN=dsn),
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
                env=dict(os.environ, LOOPBACK_LIBPQ=str(self.library), TEST_DSN=dsn),
                capture_output=True,
                check=False,
            )
            self.assertEqual(result.returncode, 2)
            self.assertNotIn(marker.encode(), result.stdout + result.stderr)


if __name__ == "__main__":
    unittest.main()
