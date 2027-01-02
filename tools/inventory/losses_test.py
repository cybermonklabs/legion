"""The controls of the generated losses, and the losses that are of more than one run."""

import collections
import itertools
import unittest
from unittest import mock

from inventory import compare, outcomes
from inventory.losses import (
    FILTERS, GO, GROUPS, HERE, LIVE, RUNS, SHARDED, SHELL, SPLIT, Scene, Scenes, THERE,
    early_failure, failures, standing, superseded)


class LossesTests(Scenes):
    def test_the_whole_runs_pass(self):
        every = [label for labels in GROUPS for label in labels]
        self.assertEqual(sorted(every), sorted({GO, SPLIT, *FILTERS, SHELL, SHARDED, LIVE, HERE,
                                                THERE}))
        for scene in self.scenes():
            self.assertEqual(scene.verdict()["findings"], [], scene.labels)
        verdict = Scene(self.root / "whole", every).verdict()
        self.assertEqual(verdict["findings"], [])
        self.assertEqual((verdict["verdict"], compare.code(verdict["verdict"])), ("pass", 0))
        self.assertEqual([row["ended_in"] for row in verdict["skips"]], [THERE])
        self.assertEqual(verdict["summary"]["failed"], 1)

    def test_names_lost_at_one_place_in_every_run_are_named(self):
        """The run of the inventory and the reference failed before a test named its subtests, and
        the run under test lacks them too. No two of the three disagree, so only that a failed run
        proves no list tells it from a complete run."""
        for scene in self.scenes():
            for label, parent in ((GO, "TestA"), (SPLIT, "TestMatrix")):
                if label not in scene.labels:
                    continue
                with self.subTest(label=label):
                    failed = early_failure(label, parent, fails=True)
                    verdict = scene.verdict(evidence=failed, reference=failed,
                                            under=early_failure(label, parent, fails=False))
                    self.assertNotEqual(verdict["verdict"], "pass")
                    said = " ".join(row["detail"] for row in verdict["findings"])
                    self.assertIn(f"({parent})", said)

    def test_a_failed_test_is_no_loss_of_the_run_under_test(self):
        """It ran and it says how it ended, so the run is complete, and not green."""
        made = 0
        for scene in self.scenes():
            for _, ids, path, stands in standing(scene.files["under"]):
                text = scene.files["under"].reports[path]
                if not stands or 'status="run"' in text:
                    continue  # Bazel's one failed case is no word of the test's own.
                for loss in failures(ids["label"], path, text):
                    made += 1
                    with self.subTest(named=loss.named):
                        lines = [row for row in scene.verdict(under=loss)["findings"]
                                 if "skip" not in row["kind"]]
                        self.assertEqual(lines, [])
        self.assertGreater(made, 0)

    def test_a_result_that_a_later_attempt_replaced_is_no_loss(self):
        made = 0
        for scene, name in itertools.product(self.scenes(), RUNS):
            for loss in superseded(scene.files[name]):
                if name == "evidence" and loss.kind == "filtered case left out":
                    continue  # The list then does not hold the case, which the other run reports.
                made += 1
                with self.subTest(run=name, named=loss.named):
                    self.assertEqual(scene.verdict(**{name: loss})["findings"], [])
        self.assertGreater(made, 0)

    def test_the_cases_catch_a_comparison_that_takes_a_lost_end_for_an_end(self):
        """The control of the generator: it finds what it is there to find. Where a skip is an
        end, the whole run is refused as well, for the cases its Bun filters leave out."""
        scenes = self.scenes()
        with mock.patch.object(outcomes, "ENDED", ("pass", "fail", outcomes.UNFINISHED)):
            self.assertEqual({scene.verdict()["verdict"] for scene in scenes}, {"pass"})
            missed = [wrong for scene in scenes
                      for wrong in scene.missed(collections.Counter(), damaged=("under",))]
        self.assertTrue([wrong for _, kind, wrong in missed
                         if kind == "case ended as unfinished" and wrong.endswith("passes")])
        with mock.patch.object(outcomes, "ENDED", ("pass", "fail", outcomes.SKIPPED)):
            self.assertEqual({row["kind"] for scene in scenes
                              for row in scene.verdict()["findings"]}, {"inventory-trimmed"})


if __name__ == "__main__":
    unittest.main()
