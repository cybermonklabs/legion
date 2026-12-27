"""Every single loss that a complete run can have, made one at a time: the comparison names each.

Each way an incomplete run once passed was found by a reader who thought of it. These cases are
made from the run itself instead. A whole run is laid out as Bazel leaves it, with each kind of
target, more than one run number, shards, a retry, a failed test and a skip that another target
of the run answers for. Then each result, each test action, each count and each report of it is
removed or damaged, one at a time: in the run under test, in the reference and in the run the
inventory is made from. Every one must leave the verdict short of a pass and be named in it.

The undamaged runs pass, a damage that takes no end away still passes, and a comparison that took
a lost end for an end is caught by the same cases: without those three a comparison that refuses
everything, or a generator that makes nothing, would pass here.
"""

import collections
import copy
import itertools
import re
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from typing import NamedTuple
from unittest import mock

from inventory import build, compare, evidence, outcomes
from inventory.testrun import Run, bazel_report, case_xml, go_report, run_files, write_run

COMMIT = "c0ffee"
GO, SPLIT = "//p:api_test", "//p:split_test"
# The two Bun targets run one file, each with a name filter of its own.
BUN, REST = "//b:bun_test", "//b:bun_rest_test"
FILTERS = {BUN: "^a", REST: "^(?!a)"}
SHELL, SHARDED, LIVE = "//p:shell_test", "//p:sharded_test", "//p:live_test"
HERE, THERE = "//p:here_test", "//p:there_test"
RUNS = ("under", "reference", "evidence")
# The targets a loss of one can reach: a skip looks to the target its declaration names, and a
# case one filter leaves out to the target that expects it. Each group is judged on its own, so a
# loss costs the reports of its group and not of the whole run.
GROUPS = ((GO,), (SPLIT,), (BUN, REST), (SHELL,), (SHARDED,), (LIVE,), (HERE, THERE))


def bun_report(label):
    """The report of a file of three cases, in which Bun skips those the target's filter leaves."""
    def case(line, name):
        inner = "" if (name == "drops") == (label == REST) else "<skipped/>"
        return f'<testcase name="{name}" file="b/x.test.ts" line="{line}">{inner}</testcase>'
    return ('<?xml version="1.0"?><testsuites name="bun test"><testsuite name="b/x.test.ts">'
            + case(4, "adds") + case(5, "drops") + '<testsuite name="a group">' + case(7, "nested")
            + "</testsuite></testsuite></testsuites>")


# The names of each Go target's tests, by the binary's own listing and the census of its sources.
DECLARED = {GO: ["TestA", "TestB", "TestFails"], SPLIT: ["TestMatrix", "TestOne", "TestTwo"],
            HERE: ["TestAlways", "TestNeeds"], THERE: ["TestNeeds"]}
SKIPS = [{"import_path": "github.com/sjawhar/legion/p", "test": "TestNeeds", "line": 7,
          "runs_when": f"needs NEEDS_X, which {THERE} sets", "configuration": ["NEEDS_X"],
          "runs_in": [THERE]}]


def whole_run(invocation, labels, fails="pass"):
    """A complete run of these targets: each test that is expected of a target ended in each of
    its run numbers. TestFails ends as `fails`: a run under test is complete with a failure in it,
    and a run that is to say which names there are must have passed."""
    run = Run(invocation)

    def add(label, *report, **action):
        if label in labels:
            run.add(label, *report, **action)

    for number in (1, 2):
        add(GO, go_report([("TestA", "pass"), ("TestA/x", "pass"), ("TestA/computed", "pass"),
                               ("TestB", "pass"), ("TestFails", fails)]), run=number, runs=2)
    # Bazel splits this one: each shard runs its own tests and its own cells of TestMatrix. The
    # first attempts of both shards failed, so each shard has a retry that stands.
    for shard, own in ((1, "TestOne"), (2, "TestTwo")):
        for attempt, result in ((1, "fail"), (2, "pass")):
            add(SPLIT, go_report([(own, result), ("TestMatrix", "pass"),
                                  (f"TestMatrix/cell{shard}", "pass")]),
                shard=shard, shards=2, attempt=attempt, attempts=2)
    for label in FILTERS:
        add(label, bun_report(label))
    add(SHELL, bazel_report("p/shell_test"))
    for shard in (1, 2):
        add(SHARDED, bazel_report(f"p/sharded_test_shard_{shard}/2"), shard=shard, shards=2)
    add(LIVE, go_report([("[chromium] a case", "pass"), ("[chromium] another", "pass")]))
    add(HERE, go_report([("TestAlways", "pass"), ("TestNeeds", "skip")]))
    add(THERE, go_report([("TestNeeds", "pass")]))
    return run


def plan(labels):
    entries = [{"label": label, "runner": "go", "binary": "//p:inner", "unknown": [],
                "variant": {"Label": label, "Shard": 0, "Shards": 1}} for label in DECLARED]
    entries += [{"label": label, "runner": "bun", "unknown": [],
                 "bun": {"directory": "", "files": ["b/x.test.ts"], "filter": pattern}}
                for label, pattern in FILTERS.items()]
    entries += [{"label": label, "runner": "target", "unknown": [], "shards": shards,
                 "executable": label[2:].replace(":", "/")}
                for label, shards in ((SHELL, 0), (SHARDED, 2), (LIVE, 0))]
    return {"targets": [entry for entry in entries if entry["label"] in labels],
            "commit": COMMIT, "restricted": [], "excluded": [], "unknown": []}


class Files(NamedTuple):
    """What one run left: its events, its reports by path and the run its tree says it is."""

    events: list
    reports: dict
    invocation: str | None


class Loss(NamedTuple):
    """One damage: the kind it is counted under, what the output must name, and the change."""

    kind: str
    named: tuple
    damage: object


def left_by(run):
    return Files(run.events(), dict(run.reports), run.invocation)


# A case of a report, as testrun writes it and as Bun does.
CASE = re.compile(r'<testcase name="([^"]*)".*?</testcase>', re.DOTALL)


def standing(files):
    """The report of each test action, whether no later attempt of its shard was made, and the
    action's event."""
    last = {}
    for event in files.events:
        ids = event["id"].get("testResult")
        if ids:
            where = ids["label"], ids["run"], ids["shard"]
            last[where] = max(last.get(where, 0), ids["attempt"])
    for number, event in enumerate(files.events):
        ids = event["id"].get("testResult")
        if ids:
            uri = event["testResult"]["testActionOutput"][0]["uri"]
            yield (number, ids, uri.partition("/testlogs/")[2],
                   ids["attempt"] == last[ids["label"], ids["run"], ids["shard"]])


def report_change(path, text):
    return lambda files: files.reports.update({path: text})


def left_out(label, case):
    """Whether this is a case that the target's own name filter leaves out."""
    return label in FILTERS and "<skipped" in case.group(0)


def case_losses(label, path, text):
    """Each case of a report left out, ended in nothing, or cut off with all that follow it. A
    case that the target's own filter leaves out has no end to lose, and an end of it says that
    the run did not do what the filter says."""
    cases = [case for case in CASE.finditer(text) if not left_out(label, case)]
    bazels = 'status="run"' in text
    for case in CASE.finditer(text):
        if left_out(label, case):
            yield Loss("filtered case ended", (label, case.group(1)), report_change(
                path, text[:case.start()] + case.group(0).replace("<skipped/>", "")
                + text[case.end():]))
    for place, case in enumerate(cases):
        name = case.group(1)
        head, tail = text[:case.start()], text[case.end():]
        yield Loss("case left out", (label, name), report_change(path, head + tail))
        if place:  # A report cut before its first case holds none, which is a loss of its own.
            yield Loss("report cut before a case",
                       (label, *(later.group(1) for later in cases[place:])),
                       report_change(path, head + CASE.sub("", tail)))
        for state in ("skip", "unfinished", "panic"):
            if state == "skip" and "<skipped" in case.group(0):
                continue  # The case is a skip in the whole run, so nothing is lost.
            again = re.search(r'classname="[^"]*"|file="[^"]*" line="\d+"|status="run"',
                              case.group(0)).group(0)
            changed = case_xml(name, state, again)
            yield Loss(f"case ended as {state}", (label, name),
                       report_change(path, head + changed + tail))
        yield Loss("case with no name", (label,),
                   report_change(path, head + case.group(0).replace("name=", "was=", 1) + tail))
        # Bazel writes one case, so a report with two of them is no longer read as Bazel's.
        yield Loss("case reported twice", (label,) if bazels else (label, name),
                   report_change(path, head + case.group(0) * 2 + tail))


def report_losses(label, path, text):
    """A whole report that is not there, or that no reader can read."""
    yield Loss("report gone", (label, path), lambda files: files.reports.pop(path))
    yield Loss("report empty", (label, path), report_change(path, ""))
    yield Loss("report cut in half", (label, path), report_change(path, text[:len(text) // 2]))
    yield Loss("report with no case", (label, path), report_change(path, CASE.sub("", text)))


def replaced_reports(label, path, text):
    """The report Bazel writes where the test wrote none, in place of the report of a run."""
    names = [case.group(1) for case in CASE.finditer(text) if not left_out(label, case)]
    bazels = 'status="run"' in text
    name = names[0] if bazels else label[2:].replace(":", "/")
    yield Loss("report Bazel wrote for a failure", (label, *names),
               report_change(path, bazel_report(name, code=142)))
    if not bazels:
        yield Loss("report Bazel wrote for a pass", (label, *names),
                   report_change(path, bazel_report(name)))


def without(number):
    return lambda files: files.events.pop(number)


def event_change(number, change):
    return lambda files: change(files.events[number])


def stopped(number, ids):
    """One test action that ended in no pass and no failure, whatever its report holds."""
    for status in ("TIMEOUT", "INCOMPLETE", "REMOTE_FAILURE", "NO_STATUS", None):
        yield Loss("action stopped", (ids["label"], "run {run} shard {shard}".format(**ids)),
                   event_change(number, lambda event, status=status:
                                event["testResult"].update(status=status)))


def action_losses(number, ids):
    """One test action lost, misnumbered or with no report of its own."""
    label = ids["label"]
    action = "run {run} shard {shard}".format(**ids)
    yield Loss("action gone", (label,), without(number))
    yield Loss("action with no report", (label, action),
               event_change(number, lambda event: event["testResult"].update(testActionOutput=[])))
    for part in ("run", "shard", "attempt"):
        for other in (ids[part] - 1, ids[part] + 1):
            yield Loss(f"{part} number changed", (label,),
                       event_change(number, lambda event, part=part, other=other:
                                    event["id"]["testResult"].update({part: other})))


def summary_losses(number, event):
    """Bazel's own count of a target's results, gone or wrong in one of its numbers."""
    label = event["id"]["testSummary"]["label"]
    yield Loss("summary gone", (label,), without(number))
    for count in ("runCount", "shardCount", "attemptCount", "totalRunCount"):
        held = event["testSummary"].get(count, 1)
        if count in event["testSummary"]:
            yield Loss(f"{count} gone", (label,), event_change(
                number, lambda event, count=count: event["testSummary"].pop(count)))
        for other in (held - 1, held + 1):
            if count == "shardCount" and other == 0:
                continue  # Bazel writes no count for a target it does not split, which 0 is.
            yield Loss(f"{count} changed", (label,), event_change(
                number, lambda event, count=count, other=other:
                event["testSummary"].update({count: other})))


def target_losses(files):
    """A target with no event of its own at all, and no report."""
    def gone(label):
        def damage(files):
            files.events[:] = [event for event in files.events
                               if label not in (event["id"].get(kind, {}).get("label")
                                                for kind in ("testResult", "testSummary"))]
            for path in [path for path in files.reports
                         if path.startswith(label[2:].replace(":", "/") + "/")]:
                del files.reports[path]
        return damage
    for label in sorted({ids["label"] for _, ids, _, _ in standing(files)}):
        yield Loss("target gone", (label,), gone(label))


def failures(label, path, text):
    """Each case that ran, ended as a failure. In a run that says which names there are, a test
    that failed can have stopped before it named them all."""
    for case in CASE.finditer(text):
        if not left_out(label, case) and "<skipped" not in case.group(0):
            again = re.search(r'classname="[^"]*"|file="[^"]*" line="\d+"|status="run"',
                              case.group(0)).group(0)
            changed = case_xml(case.group(1), "fail", again)
            yield Loss("case ended as fail", (label, case.group(1)),
                       report_change(path, text[:case.start()] + changed + text[case.end():]))


def early_failure(label, parent, *, fails):
    """The damage of a test that lost its subtests: where it `fails`, it stopped before it named
    one of them, and otherwise the run says nothing of why they are not there."""
    def damage(files):
        for path, text in files.reports.items():
            if not path.startswith(label[2:].replace(":", "/") + "/"):
                continue
            kept = CASE.sub(lambda case: "" if case.group(1).startswith(parent + "/") else
                            case_xml(parent, "fail", 'classname="pkg"')
                            if fails and case.group(1) == parent else case.group(0), text)
            files.reports[path] = kept
    return Loss("early failure", (label, parent), damage)


def losses(files, proof):
    """Each single loss of this run. An attempt that a later one replaced ended nothing, so only
    the attempts that stand lose an end here; a report or a result of any attempt that is not
    there is unread. A failed test is a loss of a run that is `proof` of the names alone."""
    yield from target_losses(files)
    for number, ids, path, stands in standing(files):
        yield from action_losses(number, ids)
        text = files.reports[path]
        yield from report_losses(ids["label"], path, text)
        if stands:
            yield from stopped(number, ids)
            yield from replaced_reports(ids["label"], path, text)
            yield from case_losses(ids["label"], path, text)
            if proof:
                yield from failures(ids["label"], path, text)
    for number, event in enumerate(files.events):
        if "testSummary" in event["id"]:
            yield from summary_losses(number, event)


def superseded(files):
    """The same damages to an attempt that a later attempt of its shard replaced. The later one
    ended each test, so nothing is lost: this is why a flaky target is run again. Nor is anything
    lost with a case that the target's own name filter leaves out."""
    for number, ids, path, stands in standing(files):
        for case in CASE.finditer(files.reports[path]):
            if left_out(ids["label"], case):
                text = files.reports[path]
                yield Loss("filtered case left out", (ids["label"], case.group(1)),
                           report_change(path, text[:case.start()] + text[case.end():]))
        if not stands:
            yield from stopped(number, ids)
            yield from (loss for loss in replaced_reports(ids["label"], path, files.reports[path])
                        if loss.kind == "report Bazel wrote for a failure")
            yield from (loss for loss in case_losses(ids["label"], path, files.reports[path])
                        if loss.kind not in ("case with no name", "case reported twice"))


class Scene:
    """The three runs of a comparison of some targets and the documents of each. A damage changes
    one run, so the documents of the others are made once."""

    def __init__(self, root, labels):
        self.root, self.written, self.labels = root, {}, labels
        self.lists = root / "lists"
        self.lists.mkdir(parents=True)
        self.declared = {label: names for label, names in DECLARED.items() if label in labels}
        for label, names in self.declared.items():
            (self.lists / f"{evidence.mangle(label)}.txt").write_text("\n".join(names) + "\n")
        self.files = {name: left_by(whole_run(f"{name}-invocation", labels,
                                              "fail" if name == "under" else "pass"))
                      for name in RUNS}
        self.documents = {name: self.document(name, files) for name, files in self.files.items()}

    def laid_out(self, name, files):
        """The directory of a run, in which only what differs from its last state is written: a
        file operation is the dearest step of a loss, and a loss changes one file or two."""
        root, now = self.root / name, run_files(*files)
        if name not in self.written:
            write_run(root, *files)
        held = self.written.get(name, now)
        for path in held.keys() - now.keys():
            (root / path).unlink()
        for path in now:
            if held.get(path) != now[path]:
                (root / path).write_text(now[path])
        self.written[name] = now
        return root

    def document(self, name, files):
        """The inventory of the evidence run, or the observations of one of the other two."""
        root = self.laid_out(name, files)
        if name == "evidence":
            return build.build(
                plan(self.labels), commit=COMMIT, bep=root / "bep.json",
                testlogs_dir=root / "testlogs",
                census=[{"Label": label, "Names": names, "Absent": []}
                        for label, names in self.declared.items()],
                cases=[{"Label": label, "Files": ["p/a_test.go"], "Subtests": [
                    {"Name": "TestA/x", "Test": "TestA", "File": "p/a_test.go"}]
                    if label == GO else []} for label in self.declared],
                bun_rows={"b/x.test.ts": {"staticRows": [["b/x.test.ts", "adds"]]}},
                lists_dir=self.lists, shard_lists_dir=None, run_lists_dir=None, skips=SKIPS,
                skips_path="skips.sh", hand=[], unreadable=[])
        return evidence.observe(
            root / "bep.json", root / "testlogs", commit=COMMIT, unreadable=[],
            configuration="bazel test --config=ci --nocache_test_results", run_id=name,
            bun_directories=dict.fromkeys(FILTERS, ""),
            role="reference" if name == "reference" else "under-test")

    def verdict(self, **damaged):
        """The verdict where each run named here has the loss given for it."""
        documents = dict(self.documents)
        for name, loss in damaged.items():
            files = copy.deepcopy(self.files[name])
            loss.damage(files)
            documents[name] = self.document(name, files)
        return compare.compare(documents["evidence"], [documents["under"]],
                               references=[documents["reference"]], require_uncached=True)

    def missed(self, made, damaged=RUNS):
        """Each loss that the verdict passes or does not name, as its run, its kind and what went
        wrong, with every loss made counted in `made`."""
        for name in damaged:
            for loss in losses(self.files[name], proof=name != "under"):
                made[name, loss.kind] += 1
                verdict = self.verdict(**{name: loss})
                said = "\n".join(f"{row['label']}: {row['detail']}" for row in verdict["findings"])
                if verdict["verdict"] == "pass":
                    yield name, loss.kind, f"{loss.named}: passes"
                    continue
                # A reference or an evidence run that reports no test of a target is said once, of
                # the target; the run under test is said to lack each of its names.
                once = name != "under" and loss.kind.startswith("report Bazel")
                named = loss.named[:1] if once else loss.named
                unnamed = [word for word in named if word not in said]
                if unnamed:
                    yield name, loss.kind, f"{unnamed} of {named} not named in\n{said}"


class LossesTests(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)

    def scenes(self):
        return [Scene(self.root / str(number), labels) for number, labels in enumerate(GROUPS)]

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

    def test_every_single_loss_is_named_and_none_passes(self):
        made = collections.Counter()
        missed = [wrong for scene in self.scenes() for wrong in scene.missed(made)]
        by_run = collections.Counter()
        for (name, _), count in made.items():
            by_run[name] += count
        kinds = collections.Counter()
        for (_, kind), count in made.items():
            kinds[kind] += count
        print(f"losses made: {made.total()}, {dict(by_run)}, by kind {dict(sorted(kinds.items()))}")
        self.assertEqual(missed, [])
        # A generator that made nothing would find nothing. Each run has a loss of every kind, but
        # for the failed test, which is no loss of the run under test.
        self.assertEqual({name for name, count in by_run.items() if count}, set(RUNS))
        self.assertEqual({(name, kind) for name in RUNS for kind in kinds}
                         - {("under", "case ended as fail")}, set(made))
        self.assertGreater(made.total(), 1000)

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
