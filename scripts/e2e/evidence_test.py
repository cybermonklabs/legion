"""Exercise the evidence commands with a positive fixture and one change per error."""

import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

SCRIPTS = Path(__file__).resolve().parent
FIXTURE = SCRIPTS / "testdata" / "evidence"
EXAMPLE_HEAD = "a" * 40
SECOND_HEAD = "b" * 40
PREVIOUS_HEAD = "d" * 40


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
