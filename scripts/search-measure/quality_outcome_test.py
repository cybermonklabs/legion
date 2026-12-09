"""Guard gateway credential refusal and share neutral baseline rows."""

import io
import os
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from unittest.mock import patch

from quality_judge import JudgePrompt
from quality_judge_test import OTHER_MODEL, PROMPT, SET_MODEL
from quality_outcome import REFERENCE_BAR_QUESTION_ID
from quality_run import RunRefused, write_saved_run
from quality_run_test import write_rows
from quality_score_test import FixtureReads, answer
from quality_set import REFERENCE_SET_ISSUE
from quality_set_test import ISSUE, agent, data, header, json_lines, person
from score_set import main

GOOD = "issue:ACME-1"
BAD = ("issue:ACME-2", "issue:ACME-3", "issue:ACME-4")
NOVEL = "issue:ACME-5"
LATE = "doc:parcel-late"
TREE = "issue:ACME-72"
CUT = "2026-11-23T21:57:00+01:00"
BAR = REFERENCE_BAR_QUESTION_ID


def baseline_row(qid, mode, *keys, status=200):
    return {"id": qid, "mode": mode, "ts": CUT, "status": status, "took_ms": 1, "degraded": None,
            "results": [(key, key.split(":", 1)[1] if key.startswith("issue:") else None) for key in keys]}


class ArtifactReads(FixtureReads):
    def get_bytes(self, path):
        return self.get(path)


class OutcomeTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.set_file = self.directory / "set.gz"
        self.sample = self.directory / "sample.jsonl"
        self.sample.write_bytes(json_lines(
            {"pair": f"A052|{GOOD}", "model": OTHER_MODEL, "score": 2},
            {"pair": f"A03|{GOOD}", "model": OTHER_MODEL, "score": 1},
        ))
        self.baseline = self.directory / "baseline.gz"
        self.later = {mode: self.directory / f"{mode}.gz" for mode in MODES}
        self.grades = self.directory / "judgments.jsonl"
        self.abc = ["A052", "A02", "A03"]
        self.people = [BAR, *(f"P{n:02d}" for n in range(1, 9))]
        self.rows = [agent(self.abc[0], pool={GOOD: 2}),
                     agent(self.abc[1], pool={GOOD: 2, **dict.fromkeys(BAD, 0)}),
                     agent(self.abc[2], pool={GOOD: 1}),
                     *(person(qid) for qid in self.people),
                     agent("C01", part="c", pool={GOOD: 2})]
        self.meta = {**header(), "judge_model": SET_MODEL}
        self.set_file.write_bytes(data(*self.rows, meta=self.meta))
        self.base_rows = [baseline_row("A052", "full", status=500), baseline_row("A052", "full_rerun", GOOD),
                          baseline_row("A02", "full", *BAD, GOOD), baseline_row("A03", "full", GOOD),
                          *(baseline_row(qid, "full") for qid in (*self.people, "C01")),
                          *(baseline_row(row["id"], "keywords_only") for row in self.rows)]
        write_rows(self.baseline, *self.base_rows)
        self.clean = [answer("A052", GOOD), answer("A02", GOOD), answer("A03", NOVEL),
                      *(answer(qid, GOOD) for qid in self.people[:5]),
                      *(answer(qid) for qid in self.people[5:]), answer("C01", GOOD)]
        keywords = [answer(row["id"]) for row in self.rows]
        write_saved_run(self.later["keywords_only"], {"mode": "keywords_only", "set_version": 1}, keywords)
        self.grades.write_bytes(json_lines({"query": "A03", "item": NOVEL, "grade": 3, "model": SET_MODEL,
                                            "prompt": JudgePrompt.parse(PROMPT).hash, "at": CUT}))
        self.artifacts = f"/api/v1/issues/{ISSUE}/artifacts"
        self.client = ArtifactReads({
            self.artifacts: [{"kind": "doc", "name": "judge-prompt.md", "id": "rubric"}],
            "/api/v1/artifacts/rubric/text": {"markdown": PROMPT},
            f"/api/v1/issues/{REFERENCE_SET_ISSUE}": {"children": [{"key": "ACME-71"}]},
            "/api/v1/issues/ACME-71": {"children": [{"key": "ACME-72"}]},
            "/api/v1/issues/ACME-72": {"children": []},
            "/api/v1/artifacts/parcel-late": {"issue_key": "ACME-9", "created_at": "2026-11-23T20:57:00.000001Z"},
            **{f"/api/v1/issues/{key.split(':')[1]}": {"created_at": CUT, "status": "todo", "title": key}
               for key in (GOOD, *BAD, NOVEL)},
        })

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

