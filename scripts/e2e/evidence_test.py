"""Exercise the evidence commands with a positive fixture and one change per error."""

import hashlib
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest

SCRIPTS = Path(__file__).resolve().parent
FIXTURE = SCRIPTS / "testdata" / "evidence"
EXAMPLE_HEAD = "a" * 40
SECOND_HEAD = "b" * 40
PREVIOUS_HEAD = "d" * 40
INVENTORY_FIXTURE = SCRIPTS / "testdata" / "evidence-inventory"
REPAIR_HEAD = "c" * 40
COMPARISON_HEAD = "617db7a92a6e37597222da0f251469517f7f6098"
DAEMON = "//packages/daemon/internal/daemon:daemon_test_shard_1"
WORKFLOW = "//packages/envoy/internal/dispatch/api/tests/workflow:workflow_test_shard_1"
DAEMON_REPORT = "run/artifacts/ordinary/testlogs/packages/daemon/internal/daemon/daemon_test_shard_1/test.xml"
FIXTURE_RUN = "20270102T120000Z-cccccccccccc-f1x7"


class EvidenceTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name) / "evidence"
        shutil.copytree(FIXTURE, self.root)

    def command(self, script, *args):
        return subprocess.run(
            [sys.executable, str(SCRIPTS / script), *args],
            capture_output=True,
            text=True,
            check=False,
        )

    def read(self, name):
        return json.loads((self.root / name).read_text())

    def write(self, name, value):
        (self.root / name).write_text(json.dumps(value))

    def edit_example(self, change):
        leg = self.read("legs/example.json")
        change(leg)
        self.write("legs/example.json", leg)

    def compare(self, *args):
        return self.command(
            "evidence-compare.py",
            "--cases", str(self.root / "cases"),
            "--subjects", str(self.root / "subjects.jsonl"),
            "--legs", str(self.root / "legs"),
            "--results", str(self.root / "results.json"),
            "--publisher-session", "fixture-publisher",
            "--publisher-session", "fixture-other-publisher",
            *args,
        )

    def findings(self, command, expected_status):
        self.assertEqual(command.returncode, expected_status, command.stderr or command.stdout)
        return [json.loads(line) for line in command.stdout.splitlines()]

    def assert_comparison(self, *, errors=(), warnings=None, args=()):
        rows = self.findings(self.compare(*args), int(bool(errors)))
        self.assertEqual([row["kind"] for row in rows if row.get("severity") == "error"], list(errors))
        if warnings is not None:
            self.assertCountEqual([row["kind"] for row in rows if row.get("severity") == "warn"], warnings)
        summary = rows[-1]
        self.assertEqual(summary["type"], "summary")
        self.assertEqual(summary["errors"], len(errors))
        self.assertEqual(summary["warnings"], sum(row.get("severity") == "warn" for row in rows))
        for row in rows[:-1]:
            self.assertIn("check_id", row)
            self.assertIn("pr", row)
            self.assertIn("head", row)

    def test_positive_control(self):
        rows = self.findings(self.compare("--require-proved", "v-example", "--require-proved", "v-second"), 0)
        self.assertEqual([(row["check_id"], row["verdict"]) for row in rows if row["type"] == "verdict"],
                         [("v-example", "proved"), ("v-second", "proved")])

    def test_required_verdict_lists_a_check_with_no_leg(self):
        (self.root / "legs" / "second.json").unlink()
        rows = self.findings(self.compare("--require-proved", "v-second"), 1)
        verdict = next(row for row in rows if row.get("type") == "verdict" and row["check_id"] == "v-second")
        self.assertEqual(verdict["verdict"], "not_proved")
        self.assertIn("no_leg", verdict["reasons"])

    def test_required_verdict_rejects_a_nonstanding_pass(self):
        results = self.read("results.json")
        results["checks"][1]["pass_stands"]["answer"] = "no"
        self.write("results.json", results)
        rows = self.findings(self.compare("--require-proved", "v-second"), 1)
        self.assertTrue(any(row.get("kind") == "no_standing_pass" for row in rows))

    def test_head_snapshot_differences_block_proof(self):
        for entry, kind in (
            ({"state": "OPEN", "head": PREVIOUS_HEAD}, "stale_head"),
            ({"state": "MERGED", "head": PREVIOUS_HEAD}, "merged_head_mismatch"),
            (None, "missing_github_head"),
        ):
            with self.subTest(kind=kind):
                heads = self.read("heads.json")
                if entry is None:
                    del heads["cybermonklabs/legion#42"]
                else:
                    heads["cybermonklabs/legion#42"] = entry
                self.write("comparison-heads.json", heads)
                selected = self.subjects("--heads", str(self.root / "comparison-heads.json"))
                self.assertEqual(selected.returncode, 0, selected.stderr)
                (self.root / "subjects.jsonl").write_text(selected.stdout)
                rows = self.findings(self.compare(), 1)
                self.assertTrue(any(row.get("kind") == kind and row["check_id"] == "v-second" for row in rows))

    def test_unlisted_and_missing_publishers_are_errors(self):
        for session in ("unlisted-publisher", None):
            with self.subTest(session=session):
                results = self.read("results.json")
                results["checks"][1]["results"][0]["session"] = session
                self.write("results.json", results)
                rows = self.findings(self.compare(), 1)
                self.assertTrue(any(row.get("kind") == "untrusted_publisher" for row in rows))

    def test_top_level_standing_id_cannot_use_an_earlier_basis(self):
        results = self.read("results.json")
        check = results["checks"][1]
        check["pass_stands"] = {"answer": "yes", "results": ["publisher-pass"]}
        check["results"][0]["commit_stands"]["basis"] = {
            "kind": "pull_request", "pull_request": 42, "commit": PREVIOUS_HEAD,
        }
        self.write("results.json", results)
        rows = self.findings(self.compare(), 1)
        self.assertTrue(any(row.get("kind") == "earlier_sha" and row["check_id"] == "v-second" for row in rows))

    def test_a_citation_must_name_the_exact_repository_run_job_and_attempt(self):
        for citation in (
            "https://github.com/other/legion/actions/runs/1/attempts/1/job/3",
            "https://github.com/cybermonklabs/legion/actions/runs/1",
            "https://github.com/cybermonklabs/legion/actions/runs/7/attempts/1/job/3",
            "workflow with an unparseable citation",
        ):
            with self.subTest(citation=citation):
                results = self.read("results.json")
                results["checks"][1]["results"][0]["run"] = citation
                self.write("results.json", results)
                rows = self.findings(self.compare(), 1)
                self.assertTrue(any(row.get("kind") == "pass_without_green_leg" for row in rows))

    def test_leg_requires_matching_target_and_terminal_fields(self):
        self.edit_example(lambda leg: leg["cases"][0].update(terminal="pass", end="skip"))
        rows = self.findings(self.compare(), 1)
        self.assertTrue(any(row.get("kind") == "conflicting_case_terminal" for row in rows))
        self.edit_example(lambda leg: (leg["cases"][0].pop("target", None), leg["cases"][0].pop("end")))
        rows = self.findings(self.compare(), 1)
        self.assertTrue(any(row.get("kind") == "wrong_case_target" for row in rows))

    def test_patch_without_bound_digest_cannot_back_a_control(self):
        self.edit_example(lambda leg: leg["faults"][0].pop("patch_sha256", None))
        rows = self.findings(self.compare(), 1)
        self.assertTrue(any(row.get("reason") == "control_patch_mismatch" for row in rows))

    def test_patch_expectation_must_omit_source_line_numbers(self):
        patch = self.root / "cases" / "faults" / "v-example" / "1.patch"
        patch.write_text("Fault: fixture\nExpect: example_test.go:12: accepted rejected input\n"
                         "diff --git a/example_test.go b/example_test.go\n")
        rows = self.findings(self.compare(), 1)
        self.assertTrue(any(row.get("kind") == "invalid_patch_expect" for row in rows))

    def test_empty_subject_set_and_empty_scope_are_errors(self):
        (self.root / "subjects.jsonl").write_text("")
        rows = self.findings(self.compare(), 1)
        self.assertTrue(any(row.get("kind") == "empty_subject_set" for row in rows))
        self.write("results.json", {"checks": []})
        rows = self.findings(self.compare(), 1)
        self.assertTrue(any(row.get("kind") == "empty_scope" for row in rows))

    def test_map_only_check_gets_a_verdict(self):
        (self.root / "cases" / "v-map-only.tsv").write_text("")
        rows = self.findings(self.compare("--require-proved", "v-map-only"), 1)
        verdict = next(row for row in rows if row.get("type") == "verdict" and row["check_id"] == "v-map-only")
        self.assertEqual(verdict["verdict"], "not_proved")
        self.assertIn("no_dispatch_check", verdict["reasons"])

    def test_dispatch_pass_requires_its_check_id_digest_and_successful_execution(self):
        for field, value, kind in (
            ("check_block_id", "v-example", "result_check_mismatch"),
            ("check_sha256", "c" * 64, "result_check_mismatch"),
            ("failed", 1, "ineligible_dispatch_pass"),
            ("skipped", 1, "ineligible_dispatch_pass"),
            ("excluded", 1, "ineligible_dispatch_pass"),
            ("ran", False, "ineligible_dispatch_pass"),
        ):
            with self.subTest(field=field):
                results = json.loads((FIXTURE / "results.json").read_text())
                results["checks"][1]["results"][0][field] = value
                self.write("results.json", results)
                self.assert_comparison(errors=[kind], args=("--require-proved", "v-second"))

    def test_a_nonstanding_result_of_an_earlier_check_version_is_a_warning(self):
        results = self.read("results.json")
        earlier = json.loads(json.dumps(results["checks"][1]["results"][0]))
        earlier.update(id="earlier-version-result", check_sha256="c" * 64)
        results["checks"][1]["results"].append(earlier)
        self.write("results.json", results)
        rows = self.findings(self.compare(), 0)
        self.assertTrue(any(row.get("kind") == "older_version_result" and row.get("severity") == "warn"
                            for row in rows))
        self.assertFalse(any(row.get("kind") == "result_check_mismatch" for row in rows))

    def test_a_build_service_citation_names_exactly_one_run(self):
        run_id = "20270102T074120Z-be74f1e40c79-245f"
        leg = self.read("legs/second.json")
        leg["run"] = {"service": "build", "id": run_id}
        self.write("legs/second.json", leg)
        for citation, backed in ((f"build service run {run_id}", True),
                                 (f"{run_id} and control 20270102T073346Z-be74f1e40c79-896d", False)):
            with self.subTest(citation=citation):
                results = self.read("results.json")
                results["checks"][1]["results"][0]["run"] = citation
                self.write("results.json", results)
                rows = self.findings(self.compare(), 0 if backed else 1)
                self.assertEqual(not backed, any(row.get("kind") == "pass_without_green_leg" for row in rows))

    def test_conflicting_results_for_one_attempt_cannot_back_a_pass(self):
        leg = self.read("legs/second.json")
        leg["outcome"] = "failed"
        self.write("legs/conflict.json", leg)
        self.assert_comparison(errors=["conflicting_run_outcomes", "pass_without_green_leg"])

    def test_leg_tree_must_match_the_checked_commit(self):
        git_dir = self.root / "git"
        subprocess.run(["git", "init", "--bare", "-q", str(git_dir)], check=True)
        git = ["git", "--git-dir", str(git_dir)]
        tree = subprocess.check_output([*git, "mktree"], input="", text=True).strip()
        commit = subprocess.check_output(
            [*git, "-c", "user.name=Evidence Fixture", "-c", "user.email=fixture@example.test", "commit-tree", tree],
            input="Fixture commit\n", text=True,
        ).strip()
        results = self.read("results.json")
        subjects = [json.loads(line) for line in (self.root / "subjects.jsonl").read_text().splitlines()]
        for check, subject, name in zip(results["checks"], subjects, ("example.json", "second.json"), strict=True):
            check["compared_with"][0]["commit"] = commit
            check["pass_stands"]["subjects"][0]["basis"]["commit"] = commit
            check["results"][0]["commit_stands"]["basis"]["commit"] = commit
            check["results"][0]["commit_sha"] = commit
            subject.update(head=commit, github_head=commit)
            leg = self.read("legs/" + name)
            leg["subject"].update(head=commit, tree=tree)
            self.write("legs/" + name, leg)
        self.write("results.json", results)
        (self.root / "subjects.jsonl").write_text("\n".join(map(json.dumps, subjects)))
        args = ("--git-dir", str(git_dir), "--require-proved", "v-example")
        self.assert_comparison(args=args, warnings=[])
        self.edit_example(lambda leg: leg["subject"].update(tree="0" * len(tree)))
        self.assert_comparison(args=args, errors=["wrong_leg_tree"])

    def test_fault_phase_baseline_and_diagnostic_belong_to_the_same_case(self):
        for index, change, reason in (
            (1, {"phase": "cleanup"}, "control_not_shown"),
            (3, {"fault_id": "other"}, "control_not_shown"),
            (1, {"first_failing_line": None}, "control_expect_mismatch"),
        ):
            with self.subTest(change=change):
                self.write("legs/example.json", json.loads((FIXTURE / "legs/example.json").read_text()))
                self.edit_example(lambda leg: leg["cases"][index].update(change))
                self.assert_missing_control(reason)

    def test_missing_named_case(self):
        self.edit_example(lambda leg: leg["cases"][0].pop("terminal"))
        self.assert_comparison(errors=["missing_named_case"])

    def test_named_case_with_explicit_absence_or_skip(self):
        for terminal in ("absent", "skip"):
            with self.subTest(terminal=terminal):
                self.edit_example(lambda leg: leg["cases"][0].update(terminal=terminal))
                self.assert_comparison(errors=["missing_named_case"])

    def test_missing_negative(self):
        self.edit_example(lambda leg: leg["cases"].pop(1))
        self.assert_comparison(errors=["missing_negative"])

    def test_wrong_subject(self):
        self.edit_example(lambda leg: leg["subject"].update(head=SECOND_HEAD))
        self.assert_comparison(errors=["wrong_subject", "pass_without_green_leg"])

    def test_earlier_sha(self):
        self.edit_example(lambda leg: leg["subject"].update(head=PREVIOUS_HEAD))
        self.assert_comparison(errors=["earlier_sha", "pass_without_green_leg"])

    def test_swapped_case(self):
        donor = self.read("legs/second.json")
        self.edit_example(lambda leg: leg["cases"].append(donor["cases"].pop(0)))
        self.write("legs/second.json", donor)
        self.assert_comparison(errors=["swapped_case"])

    def test_unrelated_green(self):
        (self.root / "cases" / "v-example.tsv").write_text("")
        self.assert_comparison(errors=["unrelated_green"])

    def test_go_subtest_parent_belongs_to_the_check_that_runs_it(self):
        table = self.root / "cases" / "v-second.tsv"
        digest = self.read("legs/second.json")["sha256"]
        table.write_text(table.read_text() + f"{digest}\tgo\t./second\tTestExample\t-\ttreatment\t-\t-\n")
        second_leg = self.read("legs/second.json")
        second_leg["cases"].append({"name": "TestExample", "target": "./second", "role": "treatment",
                                    "fault_id": "-", "terminal": "pass"})
        self.write("legs/second.json", second_leg)
        self.assert_comparison(warnings=[])

    def test_a_comma_before_an_underscore_belongs_to_the_go_subtest_name(self):
        table = self.root / "cases" / "v-second.tsv"
        digest = self.read("legs/second.json")["sha256"]
        table.write_text(table.read_text() +
                         f"{digest}\tgo\t./second\tTestExample\tstop,_then_a_message,other\ttreatment\t-\t-\n")
        second_leg = self.read("legs/second.json")
        for name in ("TestExample/stop,_then_a_message", "TestExample/other"):
            second_leg["cases"].append({"name": name, "target": "./second", "role": "treatment",
                                        "fault_id": "-", "terminal": "pass"})
        self.write("legs/second.json", second_leg)
        self.assert_comparison(warnings=[])

    def test_a_case_in_one_target_cannot_satisfy_another_target(self):
        table = self.root / "cases" / "v-example.tsv"
        treatment = table.read_text().splitlines()[0]
        table.write_text(table.read_text() + treatment.replace("./example", "./another-package") + "\n")
        self.edit_example(lambda leg: leg["cases"][0].update(target="./example"))
        self.assert_comparison(errors=["missing_named_case"])

    def test_stale_check_text(self):
        self.edit_example(lambda leg: leg.update(sha256="0123456789ab"))
        self.assert_comparison(errors=["stale_check_text"])

    def test_absent_recorded_as_fail(self):
        self.edit_example(lambda leg: leg.update(outcome="absent"))
        results = self.read("results.json")
        results["checks"][0]["results"][0]["verdict"] = "fail"
        self.write("results.json", results)
        self.assert_comparison(errors=["absent_recorded_as_fail"], warnings=["no_passed_leg", "no_standing_pass"])

    def test_pass_without_green_leg(self):
        leg = self.read("legs/second.json")
        leg["outcome"] = "failed"
        self.write("legs/second.json", leg)
        self.assert_comparison(errors=["pass_without_green_leg"])

    def test_a_green_retry_cannot_back_a_pass_for_a_failed_attempt(self):
        leg = self.read("legs/second.json")
        leg["outcome"] = "failed"
        self.write("legs/second.json", leg)
        leg["outcome"] = "passed"
        leg["run"]["attempt"] = 2
        self.write("legs/retry.json", leg)
        results = self.read("results.json")
        results["checks"][1]["results"][0]["run"] = "https://github.com/cybermonklabs/legion/actions/runs/1/attempts/1/job/3"
        self.write("results.json", results)
        self.assert_comparison(errors=["pass_without_green_leg"])

    def test_fresh_dispatch_subject_takes_precedence_over_saved_subject_file(self):
        results = self.read("results.json")
        results["checks"][0]["compared_with"][0]["commit"] = "e" * 40
        self.write("results.json", results)
        rows = self.findings(self.compare(), 1)
        error = next(row for row in rows if row.get("leg_head") == EXAMPLE_HEAD)
        self.assertEqual((error["kind"], error["head"]), ("earlier_sha", "e" * 40))

    def test_stale_map_text(self):
        table = self.root / "cases" / "v-example.tsv"
        case_map = table.read_text()
        digest, rest = case_map.split("\t", 1)
        stale_digest = digest[:-1] + ("f" if digest[-1] != "f" else "a")
        table.write_text(stale_digest + "\t" + rest)
        self.assert_comparison(errors=["stale_check_text"])

    def test_abbreviated_leg_digest_is_a_warning(self):
        self.edit_example(lambda leg: leg.update(sha256=leg["sha256"][:12]))
        self.assert_comparison(warnings=["abbreviated_leg_sha"])

    def test_too_short_leg_digest_is_an_error(self):
        self.edit_example(lambda leg: leg.update(sha256=leg["sha256"][:11]))
        self.assert_comparison(errors=["stale_check_text"])

    def test_census_header_and_documented_gap(self):
        table = self.root / "cases" / "v-example.tsv"
        digest = self.read("legs/example.json")["sha256"]
        header = "check_sha256\trunner\ttarget\ttest\tsubtests\trole\tfault_id\tpatch\n"
        gap = f"{digest}\tnone\tNeeds a running browser\t-\t-\ttreatment\t-\t-\n"
        table.write_text(header + table.read_text() + gap)
        rows = self.findings(self.compare(), 0)
        warnings = [row for row in rows if row.get("severity") == "warn"]
        self.assertEqual([row["kind"] for row in warnings], ["no_test"])
        self.assertEqual(warnings[0]["reason"], "Needs a running browser")

    def test_header_only_map_is_unmapped(self):
        table = self.root / "cases" / "v-example.tsv"
        table.write_text("check_sha256\trunner\ttarget\ttest\tsubtests\trole\tfault_id\tpatch\n")
        self.assert_comparison(errors=["unrelated_green"], warnings=["unmapped_check"])

    def test_unapplied_fault(self):
        self.edit_example(lambda leg: leg["faults"][0].update(applied=False))
        self.assert_comparison(errors=["missing_negative"])

    def test_patch_applied_under_another_fault_id(self):
        self.edit_example(lambda leg: leg["faults"][0].update(fault_id="another-fault"))
        self.assert_missing_control("control_patch_mismatch")

    def test_planted_negative_must_pass_its_assertion(self):
        table = self.root / "cases" / "v-example.tsv"
        digest = self.read("legs/example.json")["sha256"]
        table.write_text(table.read_text() +
                         f"{digest}\tgo\t./example\tTestPlanted\t-\tcontrol_case\tplanted\t-\n")
        planted = {"name": "TestPlanted", "target": "./example", "role": "control_case", "fault_id": "planted",
                   "terminal": "pass"}
        self.edit_example(lambda leg: leg["cases"].append(planted))
        self.assert_comparison(warnings=[])
        self.edit_example(lambda leg: leg["cases"][-1].update(terminal="fail"))
        self.assert_comparison(errors=["missing_negative"])

    def test_failed_treatment_cannot_back_a_green_leg(self):
        self.edit_example(lambda leg: leg["cases"][0].update(terminal="fail"))
        self.assert_comparison(errors=["missing_named_case"])

    def assert_missing_control(self, reason):
        rows = self.findings(self.compare(), 1)
        self.assertEqual([(row["kind"], row.get("reason")) for row in rows if row.get("severity") == "error"],
                         [("missing_negative", reason)])

    def test_patch_control_must_pass_on_the_baseline(self):
        self.edit_example(lambda leg: leg["cases"][3].update(terminal="fail"))
        self.assert_missing_control("control_not_shown")

    def test_patch_that_stays_green_is_not_a_control(self):
        self.edit_example(lambda leg: leg["cases"][1].update(terminal="pass"))
        self.assert_missing_control("control_stays_green")

    def test_patch_control_must_fail_with_the_expected_message(self):
        self.edit_example(lambda leg: leg["cases"][1].update(first_failing_line="unrelated failure"))
        self.assert_missing_control("control_expect_mismatch")

    def test_flat_runner_artifact(self):
        leg = self.read("legs/example.json")
        subject = leg.pop("subject")
        leg.update(repo=subject["repo"], pull_request=str(subject["pr"]), head=subject["head"])
        for case in leg["cases"]:
            case["case"] = case.pop("name")
            case["end"] = case.pop("terminal")
        leg["faults"][0]["id"] = leg["faults"][0].pop("fault_id")
        self.write("legs/example.json", leg)
        (self.root / "legs" / "example.md").write_text("Example report summary.\n")
        self.assert_comparison(warnings=[])

    def test_standing_pass_with_nonbasis_commit(self):
        results = self.read("results.json")
        results["checks"][0]["results"][0]["commit_stands"]["answer"] = "other_commit"
        self.write("results.json", results)
        self.assert_comparison(errors=["earlier_sha"], warnings=["no_standing_pass"])

    def test_a_leg_that_names_another_branch_cannot_back_a_branch_pass(self):
        results = self.read("results.json")
        check = results["checks"][1]
        basis = {"kind": "branch", "branch": "main", "merge_commit": SECOND_HEAD}
        check["compared_with"] = [basis]
        check["pass_stands"]["subjects"][0]["basis"] = basis
        check["results"][0]["commit_stands"]["basis"] = basis
        subjects = [json.loads(line) for line in (self.root / "subjects.jsonl").read_text().splitlines()]
        subjects[1].update(pr=None, branch="main")
        (self.root / "subjects.jsonl").write_text("\n".join(map(json.dumps, subjects)))
        self.write("results.json", results)
        leg = self.read("legs/second.json")
        leg["subject"].update(pr=None, base="release")
        self.write("legs/second.json", leg)
        self.assert_comparison(errors=["wrong_subject", "pass_without_green_leg"], warnings=["no_leg"])

    def test_green_leg_without_a_publication_is_unproved(self):
        results = self.read("results.json")
        results["checks"][1]["results"] = []
        self.write("results.json", results)
        self.assert_comparison(warnings=["no_standing_pass"])

    def test_no_leg(self):
        (self.root / "legs" / "example.json").unlink()
        self.assert_comparison(errors=["pass_without_green_leg"], warnings=["no_leg"])

    def subjects(self, *args):
        return self.command(
            "evidence-subjects.py",
            "--results", str(self.root / "results.json"),
            "--heads", str(self.root / "heads.json"),
            *args,
        )

    def test_stale_and_closed_subjects(self):
        rows = self.findings(self.subjects(), 0)
        subjects = [row for row in rows if row["type"] == "subject"]
        self.assertEqual([(row["pr"], row["head"]) for row in subjects], [(41, EXAMPLE_HEAD), (42, SECOND_HEAD)])
        differences = [row for row in rows if row["type"] == "difference"]
        self.assertEqual([row["kind"] for row in differences], ["stale_head", "closed_unmerged_subject"])
        self.assertEqual(differences[0]["dispatch_head"], EXAMPLE_HEAD)
        self.assertEqual(differences[0]["github_head"], "c" * 40)

    def test_merged_head_mismatch(self):
        heads = self.read("heads.json")
        heads["cybermonklabs/legion#41"]["state"] = "MERGED"
        self.write("heads.json", heads)
        rows = self.findings(self.subjects(), 0)
        self.assertEqual(next(row["kind"] for row in rows if row["type"] == "difference"), "merged_head_mismatch")

    def test_merged_state_from_github_when_dispatch_omits_it(self):
        heads = self.read("heads.json")
        heads["cybermonklabs/legion#41"].update(state="MERGED", head=EXAMPLE_HEAD)
        self.write("heads.json", heads)
        rows = self.findings(self.subjects(), 0)
        subject = next(row for row in rows if row["type"] == "subject")
        self.assertTrue(subject["merged"])
        self.assertNotIn("kind", subject)

    def test_no_subject(self):
        results = self.read("results.json")
        check = results["checks"][0]
        check["compared_with"] = []
        self.write("results.json", results)
        rows = self.findings(self.subjects(), 0)
        difference = next(row for row in rows if row["type"] == "difference")
        self.assertEqual(difference["kind"], "no_subject")
        self.assertEqual(difference["check_id"], "v-example")

    def test_no_subject_reason_is_reported_with_remaining_entries(self):
        results = self.read("results.json")
        results["checks"][0]["pass_stands"]["reason"] = "no_pull_request_on_branches"
        self.write("results.json", results)
        rows = self.findings(self.subjects(), 0)
        self.assertEqual(next(row["kind"] for row in rows if row["type"] == "difference"), "no_subject")

    def test_branch_subject_uses_entry_repository_and_merge_commit(self):
        results = self.read("results.json")
        check = results["checks"][0]
        check["when"] = "after_merge"
        check["compared_with"] = [
            {"kind": "branch", "repo": "theorem-labs/agent-infra", "branch": "main", "merge_commit": EXAMPLE_HEAD}
        ]
        self.write("results.json", results)
        rows = self.findings(self.subjects(), 0)
        subject = next(row for row in rows if row["type"] == "subject")
        self.assertEqual((subject["repo"], subject["pr"], subject["head"], subject["branch"], subject["merged"]),
                         ("theorem-labs/agent-infra", None, EXAMPLE_HEAD, "main", True))

    def test_checks_for_prints_only_matching_check_ids_once(self):
        results = self.read("results.json")
        check = results["checks"][0]
        check["compared_with"] *= 2
        self.write("results.json", results)
        command = self.subjects("--checks-for", EXAMPLE_HEAD)
        self.assertEqual(command.returncode, 0, command.stderr)
        self.assertEqual(command.stdout, "v-example\n")

    def test_unreadable_input(self):
        (self.root / "results.json").unlink()
        command = self.subjects()
        self.assertEqual(command.returncode, 2, command.stderr)
        self.assertIn("results.json", command.stderr)

    def test_heads_must_be_an_object(self):
        self.write("heads.json", [])
        command = self.subjects()
        self.assertEqual(command.returncode, 2, command.stderr)
        self.assertIn("JSON object", command.stderr)


class EvidenceInventoryTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.work = Path(temporary.name)
        self.root = self.work / "evidence-inventory"
        shutil.copytree(INVENTORY_FIXTURE, self.root)

    def record(self):
        return json.loads((self.root / "run" / "run-record.json").read_text())

    def write_record(self, record):
        (self.root / "run" / "run-record.json").write_text(json.dumps(record))

    def events(self):
        path = self.root / "run" / "artifacts" / "ordinary" / "bep.json"
        return [json.loads(line) for line in path.read_text().splitlines()]

    def write_events(self, events):
        path = self.root / "run" / "artifacts" / "ordinary" / "bep.json"
        path.write_text("".join(json.dumps(event) + "\n" for event in events))

    def result_of(self, events, label):
        return next(event for event in events if event["id"].get("testResult", {}).get("label") == label)

    def drop_suite(self, test):
        path = self.root / DAEMON_REPORT
        lines = path.read_text().splitlines(keepends=True)
        start = next(number for number, line in enumerate(lines) if line.strip().endswith(f'.{test}" timestamp="2027-01-02T12:00:00.000Z">'))
        end = next(number for number in range(start, len(lines)) if lines[number].strip() == "</testsuite>")
        path.write_text("".join(lines[:start] + lines[end + 1:]))

    def move_to(self, commit):
        record = self.record()
        record["test_run"]["commit"] = commit
        record["test_run"]["flags"] = [flag.replace(REPAIR_HEAD, commit) for flag in record["test_run"]["flags"]]
        self.write_record(record)
        text = (self.root / "run" / "artifacts" / "ordinary" / "bep.json").read_text()
        (self.root / "run" / "artifacts" / "ordinary" / "bep.json").write_text(text.replace(REPAIR_HEAD, commit))

    def pack(self, name="run"):
        directory = self.work / "runs" / name
        directory.mkdir(parents=True)
        archive = directory / "artifacts.tar.gz"
        with tarfile.open(archive, "w:gz") as tar:
            tar.add(self.root / "run" / "artifacts", arcname=".")
        record = self.record()
        record["test_run"]["evidence"]["sha256"] = hashlib.sha256(archive.read_bytes()).hexdigest()
        (directory / "run-record.json").write_text(json.dumps(record))
        return directory

    def check(self, *runs, revision=REPAIR_HEAD):
        runs = runs or (self.pack(),)
        return subprocess.run(
            [sys.executable, str(SCRIPTS / "evidence-inventory.py"), "--inventory", str(self.root / "inventory.tsv"),
             "--revision", revision, *[argument for run in runs for argument in ("--run", str(run))]],
            capture_output=True,
            text=True,
            check=False,
        )

    def statuses(self, command):
        lines = command.stdout.splitlines()
        self.assertEqual(lines[:1], ["case\ttarget\tpath\tstatus\trun"], command.stdout + command.stderr)
        return {case: (path, status, run) for case, _, path, status, run in (line.split("\t") for line in lines[1:])}

    def assert_case(self, statuses, case, want):
        path, status, run = statuses.get(case, ("?", "ABSENT", "-"))
        self.assertEqual(status, want, f"{case} {path} is {status} in {run}, not {want}")

    def assert_others_pass(self, statuses, *cases):
        for case in statuses:
            if case not in cases:
                self.assert_case(statuses, case, "PASS")

    def test_the_complete_run_at_the_repair_revision_passes(self):
        command = self.check()
        self.assertNotIn("no test result of any run was read", command.stderr, command.stderr)
        statuses = self.statuses(command)
        for case in ("o02.1", "o02.2", "o04.3", "o21.2", "o36.29", "o42.1", "s1.1", "s2.1"):
            self.assert_case(statuses, case, "PASS")
        self.assertEqual({run for _, _, run in statuses.values()}, {FIXTURE_RUN})
        self.assertEqual(command.returncode, 0, command.stdout + command.stderr)
        self.assertIn(f"8 of 8 inventory cases PASS at {REPAIR_HEAD}", command.stderr)

    def test_a_run_without_pause_holds_across_restart_fails_on_that_original(self):
        self.drop_suite("TestPauseHoldsAcrossRestart")
        command = self.check()
        statuses = self.statuses(command)
        self.assert_case(statuses, "o42.1", "MISSING")
        self.assert_others_pass(statuses, "o42.1")
        self.assertEqual(command.returncode, 1, command.stdout + command.stderr)

    def test_a_run_without_the_waiting_child_supplement_fails_on_it(self):
        self.drop_suite("TestAWaitingChildArchitectStartRunsAfterReadmissionWithoutARefRequest")
        command = self.check()
        statuses = self.statuses(command)
        self.assert_case(statuses, "s1.1", "MISSING")
        self.assert_others_pass(statuses, "s1.1")
        self.assertEqual(command.returncode, 1, command.stdout + command.stderr)

    def test_a_run_without_the_grant_supplement_fails_on_it(self):
        self.drop_suite("TestTaskAdmissionGrantWakesCurrentIssueAfterCommit")
        command = self.check()
        statuses = self.statuses(command)
        self.assert_case(statuses, "s2.1", "MISSING")
        self.assert_others_pass(statuses, "s2.1")
        self.assertEqual(command.returncode, 1, command.stdout + command.stderr)

    def test_a_run_of_the_comparison_revision_is_refused_before_any_result_is_counted(self):
        self.move_to(COMPARISON_HEAD)
        command = self.check()
        self.assertEqual(command.stdout, "", "the checker counted results of a run at another revision")
        self.assertIn(f"run {FIXTURE_RUN}: test_run.commit {COMPARISON_HEAD} is not the named revision {REPAIR_HEAD}",
                      command.stderr)
        self.assertIn("no test result of any run was read", command.stderr)
        self.assertEqual(command.returncode, 1, command.stderr)

    def test_the_identity_check_reads_no_test_result(self):
        self.move_to(COMPARISON_HEAD)
        (self.root / DAEMON_REPORT).write_text("<testsuites")
        command = self.check()
        self.assertEqual(command.returncode, 1, command.stderr)
        self.assertIn(f"test_run.commit {COMPARISON_HEAD} is not the named revision", command.stderr)

    def test_a_run_whose_build_events_name_another_commit_is_refused(self):
        text = (self.root / "run" / "artifacts" / "ordinary" / "bep.json").read_text()
        (self.root / "run" / "artifacts" / "ordinary" / "bep.json").write_text(text.replace(REPAIR_HEAD, COMPARISON_HEAD))
        command = self.check()
        self.assertEqual(command.stdout, "")
        self.assertIn(f"names COMMIT_SHA {COMPARISON_HEAD}, not {REPAIR_HEAD}", command.stderr)
        self.assertEqual(command.returncode, 1, command.stderr)

    def test_a_cached_target_is_refused(self):
        events = self.events()
        self.result_of(events, DAEMON)["testResult"]["cachedLocally"] = True
        self.write_events(events)
        command = self.check()
        statuses = self.statuses(command)
        self.assert_case(statuses, "o02.1", "CACHED")
        for case in ("o02.2", "o04.3", "o21.2", "o42.1", "s1.1", "s2.1"):
            self.assert_case(statuses, case, "CACHED")
        self.assert_case(statuses, "o36.29", "PASS")
        self.assertEqual(command.returncode, 1, command.stdout + command.stderr)

    def test_a_remotely_cached_target_is_refused(self):
        events = self.events()
        self.result_of(events, WORKFLOW)["testResult"]["executionInfo"]["cachedRemotely"] = True
        self.write_events(events)
        statuses = self.statuses(self.check())
        self.assert_case(statuses, "o36.29", "CACHED")
        self.assert_others_pass(statuses, "o36.29")

    def test_a_target_bazel_attempted_twice_is_refused(self):
        events = self.events()
        final = self.result_of(events, DAEMON)
        first = json.loads(json.dumps(final))
        first["testResult"]["status"] = "FAILED"
        first["testResult"]["testActionOutput"] = [
            {**output, "uri": output["uri"].replace("/daemon_test_shard_1/", "/daemon_test_shard_1/test_attempts/")
             .replace("/test.xml", "/attempt_1.xml").replace("/test.log", "/attempt_1.log")}
            for output in first["testResult"]["testActionOutput"]
        ]
        final["id"]["testResult"]["attempt"] = 2
        summary = next(event for event in events if event["id"].get("testSummary", {}).get("label") == DAEMON)
        summary["testSummary"].update(overallStatus="FLAKY", attemptCount=2)
        events.insert(events.index(final), first)
        self.write_events(events)
        command = self.check()
        statuses = self.statuses(command)
        self.assert_case(statuses, "o02.1", "RETRIED")
        self.assert_case(statuses, "o42.1", "RETRIED")
        self.assert_case(statuses, "o36.29", "PASS")
        self.assertEqual(command.returncode, 1, command.stdout + command.stderr)

    def test_a_target_in_two_runs_is_not_credited_twice(self):
        first = self.pack("first")
        second = self.pack("second")
        statuses = self.statuses(self.check(first, second))
        self.assert_case(statuses, "o42.1", "RETRIED")
        self.assertEqual(statuses["o42.1"][2], f"{FIXTURE_RUN},{FIXTURE_RUN}")

    def test_a_run_that_could_reuse_results_is_refused(self):
        record = self.record()
        record["test_run"]["flags"].remove("--nocache_test_results")
        self.write_record(record)
        command = self.check()
        self.assertEqual(command.stdout, "")
        self.assertIn("has no --nocache_test_results", command.stderr)
        self.assertEqual(command.returncode, 1, command.stderr)

    def test_artifacts_other_than_the_recorded_ones_are_refused(self):
        run = self.pack()
        record = json.loads((run / "run-record.json").read_text())
        record["test_run"]["evidence"]["sha256"] = "0" * 64
        (run / "run-record.json").write_text(json.dumps(record))
        command = self.check(run)
        self.assertEqual(command.stdout, "")
        self.assertIn(f"and the record names {'0' * 64}", command.stderr)
        self.assertEqual(command.returncode, 1, command.stderr)

    def test_a_failed_or_skipped_subtest_is_not_a_pass(self):
        path = self.root / DAEMON_REPORT
        text = path.read_text()
        text = text.replace('a_linger_that_has_run_out" time="0.120"></testcase>',
                            'a_linger_that_has_run_out" time="0.120"><failure message="Failed"></failure></testcase>')
        text = text.replace('architect_works" time="0.120"></testcase>',
                            'architect_works" time="0.120"><skipped message="Skipped"></skipped></testcase>')
        path.write_text(text)
        statuses = self.statuses(self.check())
        self.assert_case(statuses, "o02.2", "FAIL")
        self.assert_case(statuses, "o04.3", "SKIPPED")
        self.assert_others_pass(statuses, "o02.2", "o04.3")

    def test_a_subtest_whose_name_holds_a_comma_is_one_case(self):
        path = self.root / DAEMON_REPORT
        whole = '<testcase classname="daemon" name="TestARetainedEventKeepsTheSessionFenceOfItsActor/a_retained_event,_applied_from_the_record" time="0.120"></testcase>'
        parts = ('<testcase classname="daemon" name="TestARetainedEventKeepsTheSessionFenceOfItsActor/a_retained_event" time="0.120"></testcase>'
                 '<testcase classname="daemon" name="TestARetainedEventKeepsTheSessionFenceOfItsActor/_applied_from_the_record" time="0.120"></testcase>')
        path.write_text(path.read_text().replace(whole, parts))
        statuses = self.statuses(self.check())
        self.assert_case(statuses, "o21.2", "MISSING")
        self.assert_others_pass(statuses, "o21.2")

    def test_a_target_no_run_holds_is_missing(self):
        self.write_events([event for event in self.events()
                           if WORKFLOW not in json.dumps(event["id"])])
        statuses = self.statuses(self.check())
        self.assertEqual(statuses["o36.29"][1:], ("MISSING", "-"))
        self.assert_others_pass(statuses, "o36.29")

    def test_an_abbreviated_revision_is_refused(self):
        command = self.check(revision=REPAIR_HEAD[:12])
        self.assertEqual(command.returncode, 2, command.stderr)
        self.assertIn("is not a full commit", command.stderr)

    def test_an_inventory_without_its_header_is_refused(self):
        path = self.root / "inventory.tsv"
        path.write_text("\n".join(path.read_text().splitlines()[1:]) + "\n")
        command = self.check()
        self.assertEqual(command.returncode, 2, command.stderr)
        self.assertIn("the header must be case kind target test subtests original", command.stderr)
