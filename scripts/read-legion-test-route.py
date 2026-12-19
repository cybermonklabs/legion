#!/usr/bin/env python3
"""Read one `legion-remote-test.sh --bazel` run of a Bun test label, as its evidence binds it.

The run's leg (`artifacts.tar.gz`) and the run's pod log are read from local paths, each held to
the SHA-256 it is given; the run record's `exit` and the leg's recorded `sha256` come as
arguments, so no other file is opened. From the leg it reads `ordinary/bep.json` and the label's
`test.xml` and `test.log`; from the pod log it reads the one line that starts
`Oh My Pi pin: the checkout names`; from `test.log` it reads the `omp executable:` lines.

A reading is accepted only where:
- the leg and the pod log match their SHA-256;
- the record's exit is 0 or 3 (any other exit is a failed setup and proves nothing);
- the build event file holds the label's executed result (a reused-local or reused-remote result
  never counts) and records `--cache_test_results=0` among the explicit options;
- every row of `test.xml` but the rows of the frozen list (the required rows) is present, and every
  row of the outside set is present by its full title;
- no required row is skipped or UNKNOWN, every listed row is present and skipped;
- at exit 0 every required row passes, and at exit 3 exactly the forecast's rows fail, each with
  the words its forecast names in its failure message, and every other required row passes;
- the pin line names the tree's pin;
- the expected caller has at least one `omp executable:` line, its lines agree on digest and row,
  and the row is the tree's own release row (its pin, that pin's version and the archive digest
  `ARG OMP_SHA256` holds), never `none` or another release's; where a second caller is named, its
  lines agree with the expected caller's.

It prints one JSON document: the verdict, every reason a reading was refused, what it read, and the
SHA-256 of every input. It exits 0 for an accepted reading and 1 for a refused one.
"""
import argparse
import hashlib
import io
import json
import re
import sys
import tarfile
import xml.etree.ElementTree as ElementTree

PIN_LINE = re.compile(r"Oh My Pi pin: the checkout names (github:[A-Za-z0-9._-]+/[A-Za-z0-9._-]+@[A-Za-z0-9._-]+),")
HELPER_LINE = re.compile(
    r"omp executable: caller=(?P<caller>\S+) sha256=(?P<sha256>[0-9a-f]{64}) row=(?P<row>.*?) path=(?P<path>.+)$"
)


def sha256_of(data):
    return hashlib.sha256(data).hexdigest()


def read_rows(path):
    """The rows a JSON input names, each as (file, full title)."""
    with open(path, "rb") as handle:
        data = handle.read()
    document = json.loads(data)
    rows = document["rows"] if isinstance(document, dict) else document
    return [(row["file"], row["name"], row) for row in rows], sha256_of(data)


def label_parts(label):
    match = re.fullmatch(r"//([A-Za-z0-9_./-]+):([A-Za-z0-9_.-]+)", label)
    if match is None:
        raise SystemExit(f"--label {label!r} is no //<package>:<target> label")
    return match.group(1), match.group(2)


def leg_members(leg_bytes):
    """Every regular file of the leg, by its name with any leading `./` taken off."""
    members = {}
    with tarfile.open(fileobj=io.BytesIO(leg_bytes), mode="r:gz") as archive:
        for member in archive.getmembers():
            if member.isfile():
                name = member.name[2:] if member.name.startswith("./") else member.name
                members[name] = archive.extractfile(member).read()
    return members


def read_bep(text, label):
    """The label's results, the explicit options and the overall status, from the build events."""
    results, summaries, explicit = [], [], None
    for line in text.splitlines():
        if not line.strip():
            continue
        event = json.loads(line)
        ident = event.get("id", {})
        if "optionsParsed" in ident:
            explicit = event.get("optionsParsed", {}).get("explicitCmdLine")
        if ident.get("testResult", {}).get("label") == label:
            results.append(event.get("testResult", {}))
        if ident.get("testSummary", {}).get("label") == label:
            summaries.append(event.get("testSummary", {}))
    return results, summaries, explicit


def execution_class(result):
    if result.get("cachedLocally") is True:
        return "reused-local"
    if result.get("executionInfo", {}).get("cachedRemotely") is True:
        return "reused-remote"
    return "executed"


def read_test_xml(text):
    """Each row of a Bun JUnit report: file, full title (describe names before its own, joined by
    a space), outcome, failure message and time."""
    root = ElementTree.fromstring(text)
    rows = []

    def walk(suite, file, titles):
        for child in suite:
            if child.tag == "testsuite":
                walk(child, file, titles + [child.get("name", "")])
            elif child.tag == "testcase":
                name = " ".join([*titles, child.get("name", "")])
                outcome, message = "passed", ""
                for mark in child:
                    if mark.tag == "failure":
                        outcome, message = "failed", (mark.get("message") or "") + (mark.text or "")
                    elif mark.tag == "skipped":
                        outcome, message = "skipped", mark.get("message") or ""
                    elif mark.tag == "error":
                        outcome, message = "unknown", (mark.get("message") or "") + (mark.text or "")
                if message.startswith("UNKNOWN") or child.get("status") == "UNKNOWN":
                    outcome = "unknown"
                rows.append(
                    {
                        "file": file,
                        "name": name,
                        "outcome": outcome,
                        "message": message.strip(),
                        "time": child.get("time"),
                    }
                )

    file_suites = [root] if root.tag == "testsuite" else [child for child in root if child.tag == "testsuite"]
    for file_suite in file_suites:
        walk(file_suite, file_suite.get("file") or file_suite.get("name", ""), [])
    return rows


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--leg", required=True)
    parser.add_argument("--leg-sha256", required=True, help="the run record's evidence sha256")
    parser.add_argument("--record-exit", required=True, type=int, help="the run record's exit")
    parser.add_argument("--pod-log", required=True)
    parser.add_argument("--pod-log-sha256", required=True)
    parser.add_argument("--label", required=True)
    parser.add_argument("--pin", required=True, help="the tree's Oh My Pi pin, as .omp-pin holds it")
    parser.add_argument(
        "--omp-sha256", required=True, help="the tree's ARG OMP_SHA256, the digest of the archive its pin names"
    )
    parser.add_argument("--frozen-list", required=True)
    parser.add_argument("--outside-set", required=True)
    parser.add_argument("--forecast", required=True, help="the rows expected to fail at exit 3")
    parser.add_argument("--expected-caller", required=True)
    parser.add_argument("--also-caller", help="a second caller whose lines must agree")
    args = parser.parse_args(argv)

    refused = []
    reading = {"inputs": {}}
    with open(args.leg, "rb") as handle:
        leg_bytes = handle.read()
    with open(args.pod_log, "rb") as handle:
        pod_bytes = handle.read()
    reading["inputs"]["leg"] = sha256_of(leg_bytes)
    reading["inputs"]["pod_log"] = sha256_of(pod_bytes)
    listed, reading["inputs"]["frozen_list"] = read_rows(args.frozen_list)
    outside, reading["inputs"]["outside_set"] = read_rows(args.outside_set)
    forecast, reading["inputs"]["forecast"] = read_rows(args.forecast)
    reading["inputs"]["expected_caller"] = sha256_of(args.expected_caller.encode())

    def verdict(name):
        reading["verdict"] = name
        reading["refused"] = refused
        print(json.dumps(reading, indent=2, sort_keys=True))
        return 0 if name in ("pass", "expected-failure") else 1

    if reading["inputs"]["leg"] != args.leg_sha256:
        refused.append(f"the leg's sha256 is {reading['inputs']['leg']}, not the record's {args.leg_sha256}")
    if reading["inputs"]["pod_log"] != args.pod_log_sha256:
        refused.append(f"the pod log's sha256 is {reading['inputs']['pod_log']}, not {args.pod_log_sha256}")
    if args.record_exit not in (0, 3):
        refused.append(f"the record's exit is {args.record_exit}, a failed setup that proves nothing")
    if refused:
        return verdict("refused")

    package, target = label_parts(args.label)
    members = leg_members(leg_bytes)
    logs = f"ordinary/testlogs/{package}/{target}"
    reading["layout"] = sorted(members)
    for name in ("ordinary/bep.json", f"{logs}/test.xml", f"{logs}/test.log"):
        if name not in members:
            refused.append(f"the leg holds no {name}")
    if refused:
        return verdict("refused")

    results, summaries, explicit = read_bep(members["ordinary/bep.json"].decode(), args.label)
    reading["bep"] = {
        "results": [
            {
                "status": result.get("status"),
                "execution": execution_class(result),
                "testAttemptDurationMillis": result.get("testAttemptDurationMillis"),
            }
            for result in results
        ],
        "overallStatus": [summary.get("overallStatus") for summary in summaries],
        "explicitCmdLine": explicit,
    }
    if not results:
        refused.append(f"the build event file holds no result of {args.label}")
    for result in results:
        kind = execution_class(result)
        if kind != "executed":
            refused.append(f"the label's result is {kind}, not executed")
    if explicit is None or "--cache_test_results=0" not in explicit:
        refused.append("optionsParsed.explicitCmdLine holds no --cache_test_results=0")

    rows = read_test_xml(members[f"{logs}/test.xml"].decode())
    reading["rows"] = {"count": len(rows)}
    by_key = {}
    for row in rows:
        by_key.setdefault((row["file"], row["name"]), []).append(row)
    listed_keys = {(file, name) for file, name, _ in listed}
    for file, name, _ in outside:
        if (file, name) not in by_key:
            refused.append(f"the required row {file} :: {name} is missing")
    for file, name, _ in listed:
        found = by_key.get((file, name), [])
        if not found:
            refused.append(f"the listed row {file} :: {name} is missing")
        for row in found:
            if row["outcome"] != "skipped":
                refused.append(f"the listed row {file} :: {name} ran ({row['outcome']})")
    failing = set()
    for row in rows:
        key = (row["file"], row["name"])
        if key in listed_keys:
            continue
        if row["outcome"] == "skipped":
            refused.append(f"the required row {row['file']} :: {row['name']} is skipped and on no list")
        elif row["outcome"] == "unknown":
            refused.append(f"the required row {row['file']} :: {row['name']} is UNKNOWN")
        elif row["outcome"] == "failed":
            failing.add(key)
    reading["rows"]["failing"] = sorted(f"{file} :: {name}" for file, name in failing)
    reading["rows"]["skipped"] = sorted(
        f"{row['file']} :: {row['name']}" for row in rows if row["outcome"] == "skipped"
    )
    if args.record_exit == 0:
        for file, name in sorted(failing):
            refused.append(f"exit 0 with the failing row {file} :: {name}")
        if any(summary.get("overallStatus") != "PASSED" for summary in summaries):
            refused.append("exit 0 whose label's result is not PASSED")
    else:
        forecast_keys = {(file, name) for file, name, _ in forecast}
        for file, name in sorted(failing - forecast_keys):
            refused.append(f"the row {file} :: {name} failed, which no forecast names")
        for file, name, entry in forecast:
            found = by_key.get((file, name), [])
            if not any(row["outcome"] == "failed" for row in found):
                refused.append(f"the forecast row {file} :: {name} did not fail")
            words = entry.get("message")
            for row in found:
                if row["outcome"] == "failed" and words and words not in row["message"]:
                    refused.append(
                        f"the forecast row {file} :: {name} failed without the words {words!r}: {row['message'][:300]!r}"
                    )

    pins = [match.group(1) for line in pod_bytes.decode(errors="replace").splitlines() if (match := PIN_LINE.search(line))]
    reading["pin_lines"] = pins
    if not pins:
        refused.append("the pod log holds no 'Oh My Pi pin: the checkout names' line")
    for pin in pins:
        if pin != args.pin:
            refused.append(f"the pin line names {pin}, not the tree's {args.pin}")

    lines = []
    for line in members[f"{logs}/test.log"].decode(errors="replace").splitlines():
        match = HELPER_LINE.search(line)
        if match:
            lines.append(match.groupdict())
    reading["helper_lines"] = lines

    def caller_lines(caller):
        return [line for line in lines if line["caller"] == caller]

    expected = caller_lines(args.expected_caller)
    if not expected:
        others = sorted({line["caller"] for line in lines})
        refused.append(
            f"test.log holds no omp executable line of {args.expected_caller}"
            + (f" (only of {', '.join(others)})" if others else "")
        )
        if not lines:
            reading["incomplete"] = "no helper line, so the pane's executable is not bound"
    else:
        digests = {line["sha256"] for line in expected}
        rows_named = {line["row"] for line in expected}
        if len(digests) > 1:
            refused.append(f"the lines of {args.expected_caller} disagree on digest: {sorted(digests)}")
        if len(rows_named) > 1:
            refused.append(f"the lines of {args.expected_caller} disagree on row: {sorted(rows_named)}")
        tree_row = f"{args.pin} {args.pin.split('@', 1)[-1]} {args.omp_sha256}"
        for row in rows_named:
            if row == "none":
                refused.append(f"a line of {args.expected_caller} reads row=none")
            elif row != tree_row:
                refused.append(f"a line of {args.expected_caller} names the row {row!r}, not the tree's {tree_row!r}")
        reading["executable"] = {
            "sha256": sorted(digests),
            "row": sorted(rows_named),
            "path": sorted({line["path"] for line in expected}),
        }
        if args.also_caller:
            second = caller_lines(args.also_caller)
            if not second:
                refused.append(f"test.log holds no omp executable line of {args.also_caller}")
            elif {(line["sha256"], line["row"]) for line in second} != {
                (line["sha256"], line["row"]) for line in expected
            }:
                refused.append(f"the lines of {args.also_caller} disagree with those of {args.expected_caller}")

    if refused:
        return verdict("refused")
    return verdict("pass" if args.record_exit == 0 else "expected-failure")


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
