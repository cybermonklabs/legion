#!/usr/bin/env python3
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().with_name("legacy-subjects-purge.sh")


class OperatorTargetTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.calls = self.root / "calls"
        kubectl = self.root / "kubectl"
        kubectl.write_text('#!/bin/sh\nprintf "%s\\n" "$*" >> "$CALLS"\necho "fixture denied the deployment read" >&2\nexit 1\n')
        kubectl.chmod(0o755)
        self.record = self.root / "reading.json"
        self.record.write_text(json.dumps({
            "gate": "legacy-subjects-gate", "version": 3, "context": "example-context",
            "namespace": "example-bus", "listener_deployment": "example-listener",
            "compared_with": "first.json", "stream": {"id": "example-stream"},
            "facts": {"a1": "true", "a2": "true", "a3": "true", "b": "true"},
        }))
        self.env = {"PATH": f"{self.root}:{os.environ['PATH']}", "HOME": str(self.root),
                    "TMPDIR": str(self.root), "CALLS": str(self.calls),
                    "LEGACY_SUBJECTS_NAMESPACE": "example-bus",
                    "LEGACY_SUBJECTS_LISTENER_DEPLOYMENT": "example-listener"}

    def invoke(self):
        return subprocess.run(["bash", SCRIPT, "--context", "example-context", "--reading", self.record],
                              env=self.env, capture_output=True, text=True, timeout=10)

    def test_invalid_or_missing_target_reads_no_cluster(self):
        for name, value in (("LEGACY_SUBJECTS_NAMESPACE", ""), ("LEGACY_SUBJECTS_NAMESPACE", "Other"),
                            ("LEGACY_SUBJECTS_LISTENER_DEPLOYMENT", ""),
                            ("LEGACY_SUBJECTS_LISTENER_DEPLOYMENT", "../another")):
            with self.subTest(name=name, value=value):
                old = self.env[name]
                self.env[name] = value
                result = self.invoke()
                self.env[name] = old
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertIn(name, result.stderr)
                self.assertFalse(self.calls.exists())

    def test_reading_from_another_target_refuses_before_any_cluster_call(self):
        for key, value in (("namespace", "another-bus"), ("listener_deployment", "another-listener"),
                           ("namespace", None), ("listener_deployment", None)):
            with self.subTest(key=key, value=value):
                original = self.record.read_text()
                record = json.loads(original)
                if value is None:
                    record.pop(key)
                else:
                    record[key] = value
                self.record.write_text(json.dumps(record))
                result = self.invoke()
                self.record.write_text(original)
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertIn("REFUSED", result.stdout)
                self.assertFalse(self.calls.exists())

    def test_configured_target_is_read_and_denial_stays_unknown(self):
        result = self.invoke()
        self.assertEqual(result.returncode, 3, result.stdout + result.stderr)
        self.assertEqual(self.calls.read_text().strip(),
                         "--context example-context --request-timeout=60s -n example-bus get deployment example-listener -o json")
        self.assertIn("fixture denied the deployment read", result.stdout)
        self.assertEqual(result.stdout.splitlines()[-1], "UNKNOWN")


if __name__ == "__main__":
    unittest.main()
