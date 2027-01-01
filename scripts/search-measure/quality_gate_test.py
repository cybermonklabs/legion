"""Guard credential refusals with neutral saved answers and an in-memory Dispatch."""

import io
import os
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from http.server import HTTPServer
from pathlib import Path
from unittest.mock import Mock, patch

from measure_test import FakeClock
from quality_judge_test import IN_PROCESS_RESAMPLES, publish_prompt
from quality_outcome_test import baseline_row
from quality_run import MODES, write_saved_run
from quality_run_test import SearchHandler, write_rows
from quality_score_test import answer
from quality_set import REFERENCE_SET_ISSUE
from quality_set_test import ISSUE, ITEM, agent, context, data, header, sourced
from score_set import main
from stand_in_dispatch import V2Reads, file_path, file_row, serving

CHANGE = "ACME-100"
DRY_ISSUE = "ACME-101"


class DispatchFixture(V2Reads):
    def __init__(self, rows):
        super().__init__()
        self.set_rows(rows)

    def set_rows(self, rows):
        self.routes = {f"/api/v2/issues/{REFERENCE_SET_ISSUE}": {"children": []},
                       f"/api/v2/issues/{CHANGE}": {"key": CHANGE},
                       f"/api/v2/issues/{DRY_ISSUE}": {"key": DRY_ISSUE},
                       f"/api/v2/issues/{ISSUE}": {"key": ISSUE},
                       f"/api/v2/issues/{ISSUE}/artifacts": [
                           file_row(ISSUE, f"set-v{n}-jsonl-gz") for n in (1, 2, 3)]}
        later = {2: lambda row: dict(row, context=context()), 3: sourced}
        for version in (1, 2, 3):
            self.routes[file_path(ISSUE, f"set-v{version}-jsonl-gz")] = data(
                *(later[version](row) if version > 1 else row for row in rows),
                meta=header(version, frozen=version != 3))


class GateRun:
    """A test that runs the gate in process against self.client: each artifact the gate writes is kept
    in self.records, and each bootstrap takes IN_PROCESS_RESAMPLES resamples."""

    def patch_gate(self, enter):
        def write_artifact(issue, name, path, **_):
            self.records.setdefault((issue, name), []).append(Path(path).read_bytes())

        enter(patch("quality_score.BOOTSTRAP_RESAMPLES", IN_PROCESS_RESAMPLES))
        for target in ("score_set.ReadOnlyDispatch", "quality_gate.ReadOnlyDispatch"):
            enter(patch(target, return_value=self.client))
        for target in ("quality_gate.write_artifact", "score_set.write_artifact", "quality_judge.write_artifact"):
            enter(patch(target, side_effect=write_artifact))

    def run_gate(self, commit, *args, status=0):
        argv = ["gate", "--issue", CHANGE, "--commit", commit, "--set-issue", ISSUE,
                "--cache", str(self.root / "cache"), "--model-under-test", "none", "--aim", "short", *args]
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            result = main(argv)
        self.assertEqual(result, status, err.getvalue() + out.getvalue())
        return out.getvalue(), err.getvalue()


class EarlyRefusalTest(unittest.TestCase):
    def test_bad_inputs_refuse_before_search_item_reads_or_writes(self):
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        server = serving(self, HTTPServer(("127.0.0.1", 0), SearchHandler))
        url = f"http://127.0.0.1:{server.server_port}"

        qid = "A001"
        rows = [agent(qid, pool={ITEM: 3})]
        set_file = root / "set.gz"
        set_file.write_bytes(data(*rows))
        baseline = root / "baseline.gz"
        write_rows(baseline, *(baseline_row(qid, mode, ITEM) for mode in MODES))
        missing = root / "missing"
        bearer = root / "bearer"
        bearer.write_text("fixture-token\n", encoding="utf-8")
        empty = root / "empty-bearer"
        empty.write_text(" \n", encoding="utf-8")
        multiline = root / "multiline-bearer"
        multiline.write_text("fixture-token\nsecond-line\n", encoding="utf-8")
        gateway_token = root / "gateway-token"
        gateway_token.write_text("fixture-key\n", encoding="utf-8")
        out = root / "run-output.gz"
        cache = root / "cache"
        item = "doc:parcel-extra"
        saved_line = answer(qid, ITEM, item)

        def saved(name, mode="full"):
            path = root / f"{name}.gz"
            write_saved_run(path, {"mode": mode, "set_version": 2}, (saved_line,))
            return path

        full, keywords = saved("full"), saved("keywords", mode="keywords_only")
        set_index = f"/api/v2/issues/{ISSUE}/artifacts"
        item_path = "/api/v2/artifacts/parcel-extra"
        env = {"DISPATCH_URL": url, "DISPATCH_TOKEN_FILE": str(bearer), "ANTHROPIC_BASE_URL": url,
               "NO_PROXY": "127.0.0.1", "no_proxy": "127.0.0.1"}
        scoring = {"--model-under-test": "none", "--set-issue": ISSUE, "--cache": cache,
                   "--gateway-token-file": gateway_token}
        gate = scoring | {"--issue": CHANGE, "--commit": "a" * 40, "--aim": "short",
                          "--main-full": full, "--main-keywords": keywords,
                          "--change-full": full, "--change-keywords": keywords}
        defaults = {
            "score": scoring | {"--run": f"trial={full}"},
            "outcome": scoring | {"--later-full": full, "--later-keywords": keywords, "--baseline": baseline},
            "production": scoring | {"--baseline": baseline},
            "gate": gate,
            "gate dry run": gate | {"--dry-run": True, "--record-issue": DRY_ISSUE},
            "run": {"--set": set_file, "--url": url, "--bearer-file": bearer, "--mode": "full",
                    "--pace": "0", "--label": "trial", "--out": out},
        }

        cases = []

        def case(command, bad_input, message, options=None, *, variables=None, status=1):
            cases.append((command, bad_input, message, options or {}, variables or {}, status))

        for command in ("score", "outcome", "production", "gate", "gate dry run"):
            for name, path in (("unreadable", missing), ("empty", empty), ("invalid", multiline)):
                case(command, f"{name} gateway token file", "--gateway-token-file", {"--gateway-token-file": path})
        case("production", "missing DISPATCH_TOKEN_FILE", "DISPATCH_TOKEN_FILE",
             variables={"DISPATCH_TOKEN_FILE": "", "DISPATCH_PROXY_SOCKET": ""})
        for name, path in (("unreadable", missing), ("empty", empty), ("invalid", multiline)):
            case("production", f"{name} bearer file", "DISPATCH_TOKEN_FILE", variables={"DISPATCH_TOKEN_FILE": str(path)})
        case("run", "no bearer file outside dispatch proxy", "--bearer-file", {"--bearer-file": None},
             variables={"DISPATCH_PROXY_SOCKET": ""})
        for name, path in (("unreadable", missing), ("empty", empty), ("invalid", multiline)):
            case("run", f"{name} bearer file", "bearer file", {"--bearer-file": path})

        for index, (command, bad_input, message, options, variables, status) in enumerate(cases):
            with self.subTest(command=command, bad_input=bad_input):
                client = DispatchFixture(rows)
                client.routes[item_path] = {"project": "ACME", "name": "Parcel label",
                                            "created_at": "2026-11-01T00:00:00Z", "markdown": "A parcel label"}
                item_issue = f"/api/v2/issues/{ITEM.split(':', 1)[1]}"
                client.routes[item_issue] = {"status": "todo", "title": "Parcel label",
                                             "created_at": "2026-11-01T00:00:00Z"}
                publish_prompt(client.routes, client.routes[set_index])

                argv = [command.split()[0]]
                case_cache = cache / str(index)
                case_out = out.with_name(f"run-output-{index}.gz")
                flags = defaults[command] | options
                if flags.get("--cache") == cache:
                    flags["--cache"] = case_cache
                if flags.get("--out") == out:
                    flags["--out"] = case_out
                for flag, value in flags.items():
                    if value is not None:
                        argv.append(flag)
                        if value is not True:
                            argv.append(str(value))
                stdout, stderr = io.StringIO(), io.StringIO()
                server.requests = []
                server.answers = [(200, {"items": []})] * 2
                upload = Mock()
                with (redirect_stdout(stdout), redirect_stderr(stderr),
                      patch.dict(os.environ, env | variables),
                      patch("quality_dispatch.ReadOnlyDispatch", return_value=client),
                      patch("score_set.ReadOnlyDispatch", return_value=client),
                      patch("score_set.write_artifact", upload), patch("quality_gate.write_artifact", upload),
                      patch("quality_judge.write_artifact", upload),
                      patch("quality_judge._gateway_grade", return_value=({"grade": 2}, 1)) as judge_call,
                      patch("quality_run.time", FakeClock()), patch("score_set.time", FakeClock())):
                    try:
                        result = main(argv)
                    except SystemExit as error:
                        result = error.code
                owner_root = f"/api/v2/issues/{REFERENCE_SET_ISSUE}"
                self.assertEqual((result, message in stderr.getvalue(), server.requests, upload.call_count,
                                  judge_call.call_count, stdout.getvalue(), case_out.exists()),
                                 (status, True, [], 0, 0, "", False), stderr.getvalue())
                item_reads = [path for path in client.reads
                              if path.startswith(item_path) or path in (item_issue, owner_root)]
                self.assertEqual(item_reads, [])
                self.assertFalse(case_cache.exists())


    def test_scorer_commands_refuse_invalid_args_without_echo_or_effects(self):
        hidden = "synthetic private command value"
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        output = root / "answers"
        commands = (
            ("run", "--set", str(root / "set"), "--url", "http://example.invalid", "--bearer-file",
             str(root / "token"), "--mode", "full", "--label", "trial", "--out", str(output), "--pace"),
            ("score", "--seed"),
            ("outcome", "--later-full", "full.gz", "--later-keywords", "keywords.gz", "--seed"),
            ("production", "--pace"),
        )
        for args in commands:
            with self.subTest(command=args[0]), patch("score_set.ReadOnlyDispatch") as dispatch:
                for flags in ((*args, hidden), (*args[:-1], args[-1], "1", "--" + hidden)):
                    out, err = io.StringIO(), io.StringIO()
                    with redirect_stdout(out), redirect_stderr(err), self.assertRaises(SystemExit) as refused:
                        main(flags)
                    self.assertEqual(refused.exception.code, 2)
                    self.assertEqual(out.getvalue(), "")
                    self.assertIn("invalid", err.getvalue())
                    self.assertNotIn(hidden, out.getvalue() + err.getvalue())
                dispatch.assert_not_called()
                self.assertEqual(list(root.iterdir()), [])

if __name__ == "__main__":
    unittest.main()
