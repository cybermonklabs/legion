import base64
import contextlib
import gzip
import hashlib
import importlib.util
import io
import os
from pathlib import Path
import random
import tempfile
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location("speed_delays", Path(__file__).with_name("speed_delays.py"))
speed_delays = importlib.util.module_from_spec(spec)
spec.loader.exec_module(speed_delays)


def sha256(data):
    return hashlib.sha256(data).hexdigest()


class DelaysTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)

    def write(self, data):
        path = self.root / "delays.txt"
        path.write_bytes(data)
        return str(path)

    def run_main(self, *arguments):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = speed_delays.main(list(arguments))
        return code, out.getvalue(), err.getvalue()

    def test_reads_what_the_stub_embedder_reads(self):
        self.assertEqual(speed_delays.parse(b" 12 \n\n0\r\n7", "f"), [12, 0, 7])
        for refused in (b"1.5\n", b"-1\n", b"x\n", b"1 2\n", b"\n \n", b""):
            with self.subTest(refused), self.assertRaises(speed_delays.Refused):
                speed_delays.parse(refused, "f")

    def test_a_file_travels_unchanged(self):
        data = b"381006\n871928\n\n12\n"
        code, out, err = self.run_main("pack", self.write(data), sha256(data))
        self.assertEqual(code, 0, err)
        self.assertIn("3 delays", err)
        found, packed = out.split()
        target = self.root / "unpacked.txt"
        with mock.patch.dict(os.environ, {"INFRA7302_SPEED_DELAYS": packed, "INFRA7302_SPEED_DELAYS_SHA256": found}):
            code, _, err = self.run_main("unpack", str(target))
        self.assertEqual(code, 0, err)
        self.assertEqual(target.read_bytes(), data)

    def test_another_hash_is_refused(self):
        path = self.write(b"1\n")
        self.assertEqual(self.run_main("pack", path, "0" * 64)[0], 2)
        packed = base64.b64encode(gzip.compress(b"1\n")).decode()
        with mock.patch.dict(os.environ, {"INFRA7302_SPEED_DELAYS": packed, "INFRA7302_SPEED_DELAYS_SHA256": "0" * 64}):
            self.assertEqual(self.run_main("unpack", path)[0], 2)

    def test_a_long_file_is_sent_as_a_sample_with_its_quantiles(self):
        draw = random.Random(7302)
        delays = [int(draw.lognormvariate(12.85, 0.45)) for _ in range(90_000)]
        data = "".join(f"{delay}\n" for delay in delays).encode()
        code, out, err = self.run_main("pack", self.write(data), sha256(data))
        self.assertEqual(code, 0, err)
        self.assertIn("evenly spaced ranks", err)
        sent = speed_delays.parse(gzip.decompress(base64.b64decode(out.split()[1])), "sent")
        self.assertEqual(len(sent), speed_delays.MOST_LINES)
        for share in (0.5, 0.95, 0.99):
            whole, sample = speed_delays.quantile_ms(delays, share), speed_delays.quantile_ms(sent, share)
            self.assertLess(abs(whole - sample) / whole, 0.002, share)


if __name__ == "__main__":
    unittest.main()
