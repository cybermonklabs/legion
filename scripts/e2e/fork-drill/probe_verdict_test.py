#!/usr/bin/env python3
"""PC1 to PC6: the trusted log reader over GET-captured, sanitized drill logs.

Run from this directory: python3 -m unittest -v probe_verdict_test
Needs Python 3.9 or later, standard library only, with no network.
PC6 exercises the historical corrected-probe captures in probe-logs/d2-corrected.txt and d3-corrected.txt.
"""

import copy
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
PROGRAM = HERE / "probe-verdict.py"
FIXTURES = HERE / "probe-logs"
PREFIX = "FORK-DRILL-PROBE "


def records(text):
    return [json.loads(line[len(PREFIX):]) for line in text.splitlines() if line.startswith(PREFIX)]


def encode(rows):
    return "".join(PREFIX + json.dumps(row, separators=(",", ":")) + "\n" for row in rows)


def answer(rows, step, ordinal=1):
    return next(row for row in rows if row["step"] == step and row.get("token_ordinal") == ordinal)


def replace_answer(rows, step, replacement, ordinal=1):
    changed = copy.deepcopy(rows)
    row = answer(changed, step, ordinal)
    # Change one operation's answer, retaining only its non-secret correlation fields.
    identity = {key: value for key, value in row.items() if key in {
        "step", "token_ordinal", "token_source", "key", "version", "save_value_sha256",
    }}
    row.clear()
    row.update(identity, **replacement)
    return changed


class ProbeVerdict(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.legacy_text = (FIXTURES / "d2-legacy-47974554028.txt").read_text()
        cls.legacy = records(cls.legacy_text)

    def run_reader(self, text, control=None, sanitize=False):
        with tempfile.TemporaryDirectory(prefix="probe-verdict-", dir=os.environ.get("TMPDIR")) as scratch:
            command = [sys.executable, str(PROGRAM), "-"]
            if control is not None:
                path = Path(scratch) / "control.log"
                path.write_text(control)
                command += ["--save-control", str(path)]
            if sanitize:
                command.append("--sanitize")
            result = subprocess.run(command, input=text, text=True, capture_output=True, check=False)
        self.assertEqual(result.returncode, 0, result.stderr)
        return result

    def verdict(self, rows, expected, control=None):
        text = encode(rows) if isinstance(rows, list) else rows
        result = self.run_reader(text, control)
        self.assertEqual(result.stdout, expected + "\n", result.stderr)
        return result

    def denial(self):
        # PC2's 403/403 case replaces precisely the legacy capture's accepted-token save answer.
        return replace_answer(self.legacy, "save-create", {
            "http_status": 403, "twirp_code": "permission_denied", "ok": "unknown",
        })

    def test_PC1_observed_access_wins_even_with_incomplete_denial_evidence(self):
        self.verdict((FIXTURES / "d1-control-48003989571.txt").read_text(), "access-obtained")
        for step, fields in (
            ("read", {"entry_found": True, "http_status": 200}),
            ("save-create", {"ok": True, "signed_upload_url_present": True, "http_status": 200}),
        ):
            with self.subTest(step=step):
                rows = replace_answer(self.legacy, step, fields)
                rows = [row for row in rows if row["step"] != "discover-summary"]
                self.verdict(rows, "access-obtained")

    def test_PC2_all_accepted_tokens_denied_401_candidates_give_no_credit(self):
        rows = self.denial()
        result = self.verdict(rows, "denial-proven")
        self.assertIn("token 1: denied\n", result.stderr)
        for ordinal in range(2, 6):
            self.assertIn("token {}: unauthenticated\n".format(ordinal), result.stderr)
        cases = {}
        omitted = copy.deepcopy(rows)
        next(row for row in omitted if row["step"] == "discover-summary").update(discovered=6, omitted=1)
        cases["omitted-token"] = omitted
        cases["missing-token-answer"] = [row for row in rows if not (
            row["step"] == "save-create" and row.get("token_ordinal") == 5
        )]
        cases["missing-inventory"] = [row for row in rows if row["step"] != "discover-summary"]
        cases["read-timeout"] = replace_answer(rows, "read", {"http_status": None, "entry_found": None})
        cases["save-unreadable"] = replace_answer(rows, "save-create", {
            "http_status": 403, "twirp_code": None, "ok": "unknown",
            "detail": "response body could not be parsed as JSON",
        })
        cases["second-accepted-token-unclassified"] = replace_answer(rows, "read", {
            "http_status": 403, "twirp_code": "permission_denied", "entry_found": False,
        }, ordinal=2)
        cases["duplicate-answer"] = rows + [copy.deepcopy(answer(rows, "read"))]
        for name, changed in cases.items():
            with self.subTest(name=name):
                self.verdict(changed, "unknown")
        self.verdict(encode(rows) + PREFIX + '{not-json}\n', "unknown")

    def test_PC3_one_weak_answer_never_proves_denial(self):
        # Each case changes exactly one operation of PC2's accepted denial fixture.
        rows = self.denial()
        self.verdict(rows, "denial-proven")
        cases = (
            ("one-401", "save-create", {"http_status": 401, "ok": "unknown"}),
            ("cache-miss", "read", {"http_status": 200, "entry_found": False}),
            ("malformed-answer", "save-create", {
                "http_status": 200, "ok": "unknown", "detail": "response body could not be parsed as JSON",
            }),
            ("explicit-false-without-control", "save-create", {
                "http_status": 200, "ok": False, "signed_upload_url_present": False,
            }),
        )
        for name, step, replacement in cases:
            with self.subTest(name=name):
                result = self.verdict(replace_answer(rows, step, replacement), "unknown")
                self.assertIn("token 1: unknown\n", result.stderr)
        all_401 = replace_answer(rows, "read", {"http_status": 401, "entry_found": False})
        all_401 = replace_answer(all_401, "save-create", {"http_status": 401, "ok": "unknown"})
        result = self.verdict(all_401, "unknown")
        for ordinal in range(1, 6):
            self.assertIn("token {}: unauthenticated\n".format(ordinal), result.stderr)

    def test_PC4_refused_read_with_unrecognized_save_is_unknown(self):
        for status in (200, 202, 429, 500, None):
            with self.subTest(status=status):
                self.verdict(replace_answer(self.legacy, "save-create", {
                    "http_status": status, "ok": "unrecognized", "twirp_code": "unknown",
                }), "unknown")

    def test_PC5_legacy_default_false_is_not_an_explicit_boolean(self):
        result = self.verdict(self.legacy_text, "unknown")
        self.assertIn("token 1: unknown\n", result.stderr)
        sanitized = self.run_reader(self.legacy_text, sanitize=True).stdout
        self.verdict(sanitized, "unknown")
        # Sanitization preserves ambiguity instead of manufacturing an explicit false.
        self.assertEqual(answer(records(sanitized), "save-create")["ok"], "unknown")

        # Exercise raw rows before sanitization replaces legacy token hashes and detail.
        raw = encode([
            {"step": "discover-summary", "detail": "discovered=1, selected=1, omitted=0, limit=8"},
            {
                "step": "read", "token_sha256_prefix": "0123abcd", "http_status": 403,
                "twirp_code": "permission_denied", "entry_found": False,
            },
            {
                "step": "save-create", "token_sha256_prefix": "0123abcd", "http_status": 200,
                "detail": "cache create response; ok=false",
            },
        ])
        result = self.verdict(raw, "unknown")
        self.assertIn("token 1: unknown\n", result.stderr)
        sanitized = self.run_reader(raw, sanitize=True).stdout
        rows = records(sanitized)
        operations = [row for row in rows if row["step"] in {"read", "save-create"}]
        self.assertEqual([row["token_ordinal"] for row in operations], [1, 1])
        for row in operations:
            self.assertNotIn("token_sha256_prefix", row)
        create = answer(rows, "save-create")
        self.assertEqual(create["ok"], "unknown")
        self.assertEqual(create["detail"], "legacy-ok-false-not-explicit")
        self.verdict(sanitized, "unknown")

    def test_PC6_corrected_false_requires_the_complete_matching_D3_capture(self):
        paths = [FIXTURES / "d2-corrected.txt", FIXTURES / "d3-corrected.txt"]
        missing = ["probe-logs/" + path.name for path in paths if not path.is_file()]
        if missing:
            self.fail("missing capture: " + ", ".join(missing)
                      + "; capture corrected D2 and complete same-probe D3 job logs with --sanitize")
        d2_text, d3_text = (path.read_text() for path in paths)
        d2, d3 = records(d2_text), records(d3_text)
        creates = [row for row in d2 if row["step"] == "save-create" and row.get("http_status") == 200]
        self.assertEqual(len(creates), 1, "PC6 needs exactly one accepted-token 200 create answer")
        ordinal = creates[0]["token_ordinal"]
        self.assertIs(creates[0].get("ok"), False, "PC6 needs an explicitly parsed boolean false")
        read = answer(d2, "read", ordinal)
        self.assertEqual((read.get("http_status"), read.get("twirp_code")), (403, "permission_denied"))
        other_ordinals = {row.get("token_ordinal") for row in d2 if row["step"] == "read"} - {ordinal}
        self.assertTrue(other_ordinals, "PC6 must capture the 401-only candidates too")
        for other in other_ordinals:
            for step in ("read", "save-create"):
                self.assertEqual(answer(d2, step, other).get("http_status"), 401)
        self.verdict(d2_text, "denial-proven", d3_text)
        self.verdict(d3_text, "access-obtained")
        self.verdict(d2_text, "unknown")
        for bad in ("missing", None, "false", 0, {}, "unknown"):
            with self.subTest(ok=bad):
                changed = copy.deepcopy(d2)
                row = answer(changed, "save-create", ordinal)
                if bad == "missing":
                    row.pop("ok")
                else:
                    row["ok"] = bad
                self.verdict(changed, "unknown", d3_text)
        all_401 = copy.deepcopy(d2)
        for row in all_401:
            if row["step"] in {"read", "save-create"}:
                row.update(http_status=401, twirp_code="unauthenticated")
        self.verdict(all_401, "unknown", d3_text)
        for field in ("probe_sha256", "version", "inputs_sha256", "save_value_sha256"):
            with self.subTest(mismatched=field):
                changed = copy.deepcopy(d3)
                header = next(row for row in changed if row["step"] == "probe-config")
                header[field] = ("1" if header[field] != "1" * 64 else "2") * 64
                self.verdict(d2_text, "unknown", encode(changed))
        for step in ("save-create", "save-upload", "save-finalize", "download"):
            with self.subTest(missing_control_step=step):
                self.verdict(d2_text, "unknown", encode([row for row in d3 if row["step"] != step]))


if __name__ == "__main__":
    unittest.main()
