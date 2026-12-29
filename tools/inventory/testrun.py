"""One run as `collect.sh` leaves it, for the tests of this directory: the build event file Bazel
writes, the reports of the run's test actions where Bazel lays them out, and beside them the
invocation of the run that wrote them.

The tests hold the readers to this shape, so it says all a real run says: the command line in both
its forms, one result for each test action, and one summary for each target with the counts of its
runs, its shards, its attempts and its results. In the 563 targets with a summary among the runs
saved on 2026-12-27 those counts agree with the results in every run Bazel ended.
"""

import json

# What the gathering run of collect.sh parses: the CI configuration, uncached.
GATHERED_WITH = ("--config=ci", "--cache_test_results=0", "--run_under=//bazel/sh:test_path_ci")


def go_report(cases):
    """A rules_go report of (name, result) pairs, each result as rules_go 0.65.0 writes it."""
    return ('<?xml version="1.0"?><testsuites><testsuite name="pkg.Test">'
            + "".join(case_xml(name, result, 'classname="pkg"') for name, result in cases)
            + "</testsuite></testsuites>")


def case_xml(name, result, more=""):
    """One case of a report. `unfinished` is a test the binary ended inside, and `panic` one that
    panicked, which the converter calls failed."""
    inner = {
        "pass": "",
        "skip": '<skipped message="Skipped"/>',
        "fail": f'<failure message="Failed">    a_test.go:7: no&#10;--- FAIL: {name} (0.00s)&#10;</failure>',
        "panic": f'<failure message="Failed">--- FAIL: {name} (0.00s)&#10;panic: broken&#10;</failure>',
        "unfinished": '<error message="No pass/skip/fail event found for test"/>',
    }[result]
    quoted = name.replace("&", "&amp;").replace('"', "&quot;").replace("<", "&lt;")
    return f'<testcase name="{quoted}" {more}>{inner}</testcase>'


def bazel_report(name, code=0, seconds=0):
    """The report Bazel writes for a test that wrote none: one case, named after the file Bazel
    ran, which holds the exit status where that is not zero."""
    error = f'<error message="exited with error code {code}"></error>' if code else ""
    return f"""<?xml version="1.0" encoding="UTF-8"?>
<testsuites>
  <testsuite name="{name}" tests="1" failures="0" errors="{int(bool(code))}">
    <testcase name="{name}" status="run" duration="{seconds}" time="{seconds}">{error}</testcase>
      <system-out>
Generated test.log (if the file is not UTF-8, then this may be unreadable):
<![CDATA[Executing tests from //p:shell_test
]]>
      </system-out>
  </testsuite>
</testsuites>
"""


class Run:
    """The events and the reports of one run, to be written under one directory."""

    def __init__(self, invocation, words=GATHERED_WITH):
        self.invocation, self.words = invocation, words
        self.reports, self.results, self.grids = {}, [], {}

    def add(self, label, report, *, run=1, runs=1, shard=1, shards=1, attempt=1, attempts=1,
            status=None, cached=False):
        """One test action of a target and the report it left. The action failed where its report
        holds a case that did not pass or skip, unless `status` says how it ended."""
        package, _, name = label[2:].partition(":")
        parts = [package, name]
        split = [f"shard_{shard}_of_{shards}"] if shards > 1 else []
        split += [f"run_{run}_of_{runs}"] if runs > 1 else []
        if split:
            parts.append("_".join(split))
        parts.append("test.xml" if attempt == attempts else f"test_attempts/attempt_{attempt}.xml")
        path = "/".join(parts)
        self.reports[path] = report
        failed = "<failure" in report or "<error" in report
        self.results.append({
            "id": {"testResult": {"label": label, "run": run, "shard": shard, "attempt": attempt}},
            "testResult": {"status": status or ("FAILED" if failed else "PASSED"),
                           "cachedLocally": cached,
                           "testActionOutput": [{"name": "test.xml",
                                                 "uri": f"file:///out/testlogs/{path}"}]}})
        grid = self.grids.setdefault(label, {"runs": runs, "shards": shards, "attempts": {}})
        held = grid["attempts"]
        held[run, shard] = max(held.get((run, shard), 1), attempts)
        return self

    def events(self):
        """The events in the order Bazel writes them. A shard whose result no test gave is still
        in the counts of its target's summary, as it is where Bazel lost the result."""
        words = list(self.words)
        summaries = []
        for label, grid in sorted(self.grids.items()):
            attempts = [grid["attempts"].get((run, shard), 1)
                        for run in range(1, grid["runs"] + 1)
                        for shard in range(1, grid["shards"] + 1)]
            summaries.append({"id": {"testSummary": {"label": label}}, "testSummary": {
                "overallStatus": "PASSED", "runCount": grid["runs"],
                "attemptCount": max(attempts), "totalRunCount": sum(attempts),
                **({"shardCount": grid["shards"]} if grid["shards"] > 1 else {})}})
        return [
            {"id": {"started": {}}, "started": {"uuid": self.invocation}},
            {"id": {"optionsParsed": {}}, "optionsParsed": {"cmdLine": words}},
            {"id": {"structuredCommandLine": {"commandLineLabel": "canonical"}},
             "structuredCommandLine": {"commandLineLabel": "canonical", "sections": [
                 {"sectionLabel": "command options", "optionList": {"option": [
                     {"combinedForm": word} for word in words]}}]}},
            *self.results, *summaries]

    def write(self, root):
        """The run under `root`, as `bep.json` and `testlogs`."""
        write_run(root, self.events(), self.reports, self.invocation)


def run_files(events, reports, invocation):
    """What a run leaves under one directory, as {path: text}."""
    files = {"bep.json": "".join(json.dumps(event) + "\n" for event in events)}
    if invocation is not None:
        files["testlogs/INVOCATION"] = invocation + "\n"
    files.update((f"testlogs/{path}", text) for path, text in reports.items())
    return files


def write_run(root, events, reports, invocation):
    for path, text in run_files(events, reports, invocation).items():
        (root / path).parent.mkdir(parents=True, exist_ok=True)
        (root / path).write_text(text)
