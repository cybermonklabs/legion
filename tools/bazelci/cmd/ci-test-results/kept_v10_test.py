"""The pinned comparator version 10 (pinned/kept-v10.py), run as the slices run it.

Each case writes go test -json reports for a base and a head into a directory of its own, runs the
reader over them, and reads its lines and its exit status. Version 9 (pinned/kept-v9.py) runs over
the same reports as the control of each case: it is the reader these cases are about, so a case
that version 10 passes and version 9 also passes would show nothing.
"""

import json
import pathlib
import subprocess
import sys
import tempfile
import unittest

PINNED = pathlib.Path(__file__).resolve().parent / "pinned"
PACKAGE = "internal/dispatch/api"
MODULE = "github.com/sjawhar/envoy/" + PACKAGE
# The name of one subtest of TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead, whose cases
# are named by the URL they send: the run's own `as_of` time, percent-encoded, is in the name.
ENCODED = "TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead//api/v1/search/results?as_of={}&q=quillwortage"
PLAIN = "TestAReadAtACut/cut_{}"


def report(path, names):
    """Writes one report: each name of names runs and passes, under its top-level test."""
    with open(path, "w") as out:
        for name in names:
            for action in ("run", "pass"):
                out.write(json.dumps({"Action": action, "Package": MODULE, "Test": name}) + "\n")


def run(reader, base, head):
    """Runs the reader over the two reports and answers its exit status and its lines."""
    done = subprocess.run(
        [sys.executable, str(PINNED / reader), "--packages", PACKAGE, "--base", str(base), "--head", str(head)],
        capture_output=True,
        text=True,
        check=False,
    )
    return done.returncode, done.stdout.splitlines()


class KeptVersionTenReadsAnEncodedTime(unittest.TestCase):
    def sides(self, base_names, head_names):
        """Writes the two reports in a directory of this test's own."""
        held = tempfile.TemporaryDirectory(prefix="kept-v10-")
        self.addCleanup(held.cleanup)
        directory = pathlib.Path(held.name)
        base, head = directory / "base.jsonl", directory / "head.jsonl"
        report(base, base_names)
        report(head, head_names)
        return base, head

    def test_a_subtest_named_by_an_encoded_time_is_kept(self):
        """The one case version 10 is for: two runs of one subtest, each named by its own time."""
        top = "TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead"
        base, head = self.sides(
            [top, ENCODED.format("2026-12-17T06%3A26%3A57.829017Z")],
            [top, ENCODED.format("2026-12-17T07%3A01%3A48.095406Z")],
        )

        status, lines = run("kept-v10.py", base, head)
        self.assertEqual(lines[-1], "KEPT base_top=1 head_top=1 lost_top=0 lost_sub=0 gone=0 unknown=0")
        self.assertEqual(status, 0, "\n".join(lines))

        # The control: version 9 reads the same two reports and loses the subtest, so this case
        # measures the change and not a reader that was never blind.
        status, lines = run("kept-v9.py", base, head)
        self.assertEqual(status, 1, "\n".join(lines))
        self.assertIn("LOST " + PACKAGE + " " + ENCODED.format("2026-12-17T06%3A26%3A57.829017Z") + " head=absent", lines)
        self.assertEqual(lines[-1], "KEPT base_top=1 head_top=1 lost_top=0 lost_sub=1 gone=0 unknown=0")

    def test_a_removed_subtest_is_still_lost(self):
        """A subtest the head does not run is lost under version 10 as under version 9, whether
        its name holds an encoded time or no time at all."""
        top = "TestNoSearchAnswersAnItemOfAProjectItsCallerMayNotRead"
        removed_encoded = ENCODED.format("2026-12-17T06%3A26%3A57.829017Z").replace("quillwortage", "removed")
        base, head = self.sides(
            [top, ENCODED.format("2026-12-17T06%3A26%3A57.829017Z"), removed_encoded, top + "/plain_case"],
            [top, ENCODED.format("2026-12-17T07%3A01%3A48.095406Z")],
        )

        # A LOST line names the test as the reader normalized it, so version 10 names the removed
        # subtest with its time read as TIME and version 9 with the time the run wrote.
        for reader, removed, lost in (
            ("kept-v10.py", ENCODED.format("TIME").replace("quillwortage", "removed"), 2),
            ("kept-v9.py", removed_encoded, 3),
        ):
            with self.subTest(reader=reader):
                status, lines = run(reader, base, head)
                self.assertEqual(status, 1, "\n".join(lines))
                self.assertIn("LOST " + PACKAGE + " " + removed + " head=absent", lines)
                self.assertIn("LOST " + PACKAGE + " " + top + "/plain_case head=absent", lines)
                self.assertEqual(
                    lines[-1],
                    f"KEPT base_top=1 head_top=1 lost_top=0 lost_sub={lost} gone=0 unknown=0",
                )

    def test_a_plain_time_is_read_as_before(self):
        """Version 10 keeps version 9's reading of a plain time: both pass this one."""
        base, head = self.sides(
            ["TestAReadAtACut", PLAIN.format("2026-11-29T16:55:06Z")],
            ["TestAReadAtACut", PLAIN.format("2026-12-17T07:01:48Z")],
        )
        for reader in ("kept-v10.py", "kept-v9.py"):
            with self.subTest(reader=reader):
                status, lines = run(reader, base, head)
                self.assertEqual(status, 0, "\n".join(lines))
                self.assertEqual(lines[-1], "KEPT base_top=1 head_top=1 lost_top=0 lost_sub=0 gone=0 unknown=0")


if __name__ == "__main__":
    unittest.main()
