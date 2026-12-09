"""Guard gateway credential refusal and share neutral baseline rows."""

import io
import os
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from unittest.mock import patch

from quality_judge_test import PROMPT
from quality_run import RunRefused
from quality_score_test import FixtureReads
from quality_set_test import ISSUE, agent, data
from score_set import main

CUT = "2026-11-23T21:57:00+01:00"


def baseline_row(qid, mode, *keys, status=200):
    return {"id": qid, "mode": mode, "ts": CUT, "status": status, "took_ms": 1, "degraded": None,
            "results": [(key, key.split(":", 1)[1] if key.startswith("issue:") else None) for key in keys]}


class OutcomeTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.set_file = self.directory / "set.gz"
        self.set_file.write_bytes(data(agent()))
        self.artifacts = f"/api/v1/issues/{ISSUE}/artifacts"
        self.client = FixtureReads({})

    def invoke(self, args, expected=0):
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            status = main(args)
        self.assertEqual(status, expected, err.getvalue())
        return out.getvalue(), err.getvalue()

    def test_production_refuses_bad_gateway_settings_before_search_or_write(self):
        slug = "set-v1-jsonl-gz"
        self.client.routes.update({
            self.artifacts: [
                {"kind": "file", "slug": slug, "versions": [{"number": 1}]},
                {"kind": "doc", "name": "judge-prompt.md", "id": "rubric"},
            ],
            f"{self.artifacts}/{slug}/versions/1": self.set_file.read_bytes(),
            "/api/v1/artifacts/rubric/text": {"markdown": PROMPT},
        })
        bearer = self.directory / "bearer"
        bearer.write_text("stand-in-token\n", encoding="utf-8")
        for gateway_env, message in (
            ({"ANTHROPIC_BASE_URL": "https://example.invalid"},
             "set the gateway key environment variable PARCEL_KEY"),
        ):
            env = dict(gateway_env, DISPATCH_URL="https://example.invalid",
                       DISPATCH_TOKEN_FILE=str(bearer))
            with (self.subTest(gateway_env=tuple(gateway_env)), patch.dict(os.environ, env, clear=True),
                  patch("score_set.ReadOnlyDispatch", return_value=self.client),
                  patch("score_set.run_set", side_effect=RunRefused("unexpected search")) as search,
                  patch("score_set.write_artifact") as write):
                out, err = self.invoke(["production", "--set-issue", ISSUE, "--model-under-test", "none",
                                        "--gateway-key-env", "PARCEL_KEY"], expected=1)
                search.assert_not_called()
                write.assert_not_called()
                self.assertEqual(out, "")
                self.assertEqual(err, message + "\n")

