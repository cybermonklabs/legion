import ast
import json
from pathlib import Path
import unittest


class OutputWriterTest(unittest.TestCase):
    def test_refuses_raw_text_in_lines_and_nested_records(self):
        from quality_output import OutputRefused, PublicOutput, fields, message

        emitted = []
        output = PublicOutput(emitted.append)
        caller = "synthetic private fixture value"
        for write in (lambda: output.line(caller), lambda: message("Value {}", caller),
                      lambda: output.record(fields(nested=[fields(value=caller)])),
                      lambda: output.record({caller: 1})):
            with self.subTest(write=write), self.assertRaises(OutputRefused) as refused:
                write()
            self.assertNotIn(caller, str(refused.exception))
        self.assertEqual(emitted, [])

    def test_writes_checked_coordinates_and_metadata(self):
        from quality_output import PublicOutput, commit, fields, message, model, position, prompt_hash
        from quality_set import diagnostic_id

        emitted = []
        output = PublicOutput(emitted.append)
        sha = "a" * 40
        label = position("run", 2)
        output.line(message("{}: HTTP {}", label, 403))
        bad = "synthetic private fixture"
        record = output.record(fields(run=label, commit=commit(sha), judge=model("claude-opus-5-5"),
                                      prompt=prompt_hash("0123456789ab"), http_status=403,
                                      query=diagnostic_id(bad, blind_gate=True, query_ids={bad})))
        self.assertEqual(emitted, ["run 2: HTTP 403"])
        self.assertEqual(json.loads(json.dumps(record)), {
            "run": "run 2", "commit": sha, "judge": "claude-opus-5-5", "prompt": "0123456789ab",
            "http_status": 403, "query": "<invalid query ID>",
        })

    def test_refuses_fake_model_hash_nonfinite_count_and_unknown_token_shape(self):
        from quality_output import OutputRefused, PublicOutput, commit, model, prompt_hash, token

        caller = "synthetic-private-fixture"
        output = PublicOutput(lambda _: self.fail("unsafe output reached the sink"))
        for validate in (lambda: commit(caller), lambda: model(f"openai/{caller}"),
                         lambda: prompt_hash(caller), lambda: output.line(float("nan")),
                         lambda: token(caller, "label", "unknown")):
            with self.subTest(validate=validate), self.assertRaises(OutputRefused) as refused:
                validate()
            self.assertNotIn(caller, str(refused.exception))

    def test_diagnostics_refuse_an_unrecognized_source_or_description(self):
        from quality_set import Diagnostic, format_diagnostic, with_diagnostics

        caller = "synthetic private fixture value"
        for detail in (Diagnostic(caller, "missing answer"), Diagnostic("saved run", caller)):
            error = with_diagnostics(ValueError(caller), detail)
            self.assertEqual(format_diagnostic(error, blind=True, source="gate"), "gate: operation failed")

    def test_report_templates_and_fixed_field_names_are_source_literals(self):
        folder = Path(__file__).parent
        files = ("quality_dispatch.py", "quality_gate.py", "quality_judge.py", "quality_outcome.py", "quality_run.py",
                 "quality_score.py", "quality_set.py", "score_set.py")
        calls = 0
        for name in files:
            tree = ast.parse((folder / name).read_text(encoding="utf-8"))
            local_names = {entry.asname or entry.name: entry.name for node in ast.walk(tree)
                           if isinstance(node, ast.ImportFrom) and node.module == "quality_output"
                           for entry in node.names if entry.name in {"phrase", "message", "fields"}}
            for node in ast.walk(tree):
                if not isinstance(node, ast.Call) or not isinstance(node.func, ast.Name):
                    continue
                if node.func.id not in local_names:
                    continue
                calls += 1
                with self.subTest(name=name, line=node.lineno):
                    if local_names[node.func.id] == "fields":
                        self.assertTrue(all(keyword.arg is not None for keyword in node.keywords))
                    else:
                        self.assertTrue(node.args and isinstance(node.args[0], ast.Constant)
                                        and isinstance(node.args[0].value, str))
        self.assertGreater(calls, 0)
