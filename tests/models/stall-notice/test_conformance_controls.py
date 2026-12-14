import json
from pathlib import Path
import tempfile
import unittest

import conformance_controls as controls


class ControlVerdictTests(unittest.TestCase):
    name = "TestStallNoticeAgreesWithTheModel"

    def event(self, action, **fields):
        return json.dumps({"Action": action, "Test": self.name, **fields}) + "\n"

    def test_named_model_state_is_required(self):
        output = self.event("output", Output="trace_0.itf.json state 8: model notice differs from code\n")
        output += self.event("fail")
        self.assertEqual(controls.caught(self.name, 1, output), [self.name + ": trace_0.itf.json state 8: model notice differs from code"])

    def test_subtest_path_identifies_the_engine_trace(self):
        trace = self.name + "/stall_notice_conformance/traces/0x6565/trace_0.itf.json"
        output = self.event("output", Test=trace, Output="state 8 (applyRead): notice differs\n")
        output += self.event("fail", Test=trace)
        self.assertEqual(controls.caught(self.name, 1, output), [trace + ": state 8 (applyRead): notice differs"])

    def test_prerequisite_failure_is_not_a_caught_fault(self):
        output = self.event("output", Output="model replay unavailable: pinned quint not on PATH\n")
        output += self.event("fail")
        with self.assertRaisesRegex(ValueError, "numbered model state"):
            controls.caught(self.name, 1, output)

    def test_compile_failure_is_not_a_caught_fault(self):
        output = json.dumps({"Action": "fail", "Package": "workflow", "Output": "build failed"}) + "\n"
        with self.assertRaisesRegex(ValueError, "named test did not fail"):
            controls.caught(self.name, 1, output)

    def test_trace_loading_log_is_not_a_counterexample(self):
        output = self.event("output", Output="read trace_0.itf.json: 101 states\n") + self.event("fail")
        with self.assertRaisesRegex(ValueError, "numbered model state"):
            controls.caught(self.name, 1, output)

    def test_a_passing_mutant_is_missed(self):
        with self.assertRaisesRegex(ValueError, "MISSED"):
            controls.caught(self.name, 0, self.event("pass"))


class MutationTests(unittest.TestCase):
    def test_policy_body_replacement_keeps_api_and_adjacent_function(self):
        source = "func (e *Engine) rule(newArgument int) bool {\n\tif true {\n\t\treturn true\n\t}\n\treturn false\n}\nfunc other() bool { return true }\n"
        changed = controls.with_body(source, "rule", "\n\treturn false\n")
        self.assertEqual(changed, "func (e *Engine) rule(newArgument int) bool {\n\treturn false\n}\nfunc other() bool { return true }\n")

    def test_base_key_changes_both_identity_and_written_mark(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            target = root / controls.NOTICE
            target.parent.mkdir(parents=True)
            target.write_text("state.Head != pr.HeadSHA\nHead: notice.Head, Phase: at\n")
            controls.mutate(root, "notice-keyed-on-base")
            self.assertEqual(target.read_text(), "state.Head != pr.BaseMoved\nHead: pr.BaseMoved, Phase: at\n")

    def test_deferral_fault_replaces_the_function_not_other_returns(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            target = root / controls.CLASSIFY
            target.parent.mkdir(parents=True)
            target.write_text("func ConflictDefersForRound(issue record.Issue) bool {\n\tat := record.StandsAt(issue)\n\treturn at == phase.Testing || at == phase.Reviewing\n}\nfunc other() bool { return true }\n")
            controls.mutate(root, "conflict-defers-false")
            self.assertEqual(target.read_text(), "func ConflictDefersForRound(issue record.Issue) bool {\n\treturn false\n}\nfunc other() bool { return true }\n")

    def test_source_drift_is_not_a_successful_mutation(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            target = root / controls.NOTICE
            target.parent.mkdir(parents=True)
            target.write_text("different source\n")
            with self.assertRaisesRegex(ValueError, "exactly once"):
                controls.mutate(root, "notice-keyed-on-base")


if __name__ == "__main__":
    unittest.main()
