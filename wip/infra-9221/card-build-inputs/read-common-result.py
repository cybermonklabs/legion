#!/usr/bin/env python3
import argparse
import json
import re
import tarfile


EXPECTED_COUNTS = {"saved": 66, "keys": 4, "card": 98}
EXPECTED_BROWSER = {"requests": 1, "hosts": 1, "replay": 30}
REQUIRED_STATUS = {"read-control", "types", "saved", "keys", "card", "server", "web", *EXPECTED_BROWSER}


def members(suites):
    for suite in suites:
        for spec in suite.get("specs", []):
            for test in spec.get("tests", []):
                yield spec, test
        yield from members(suite.get("suites", []))


def summarize(archive, directory, expected_commit):
    with tarfile.open(archive, "r:gz") as data:
        def content(name):
            try:
                member = data.getmember(f"{directory}/{name}")
            except KeyError:
                return None
            with data.extractfile(member) as opened:
                return opened.read().decode("utf-8", errors="replace")

        source = content("source.txt") or content("next-source.txt")
        if source is None:
            print("UNKNOWN: no source receipt")
            return False
        print(source, end="")
        bound = re.findall(r"(?m)^commit=([0-9a-f]{40}) tree=([0-9a-f]{40})", source)
        if not bound or bound[-1][0] != expected_commit:
            print(f"UNKNOWN: source receipt does not identify candidate {expected_commit}")
            return False
        if "common-repair" in directory:
            pres = ["14b44515353f74129cdf5a0de2011add01e215a8", "a6073e0c046dd61476de78362e0de831ac331987"]
            if [commit for commit, _ in bound[:-1]] != pres:
                print("UNKNOWN: missing the two frozen preimage receipts")
                return False

        status = content("status.txt") or ""
        clauses = re.findall(r"(?m)^RESULT ([a-z-]+) exit=([0-9]+)$", status)
        outcomes = dict(clauses)
        if set(outcomes) != REQUIRED_STATUS or len(clauses) != len(outcomes):
            print(f"UNKNOWN: expected one receipt for every check, got {sorted(clauses)}")
            return False
        print(status, end="")
        ok = all(int(code) == (1 if label == "read-control" else 0) for label, code in clauses)
        before = content("recordings-before.txt") or content("before.txt")
        after = content("recordings-after.txt") or content("after.txt")
        intact = before == after and before is not None and len(before.splitlines()) == 60
        print(f"recording manifest: {'60 identical entries' if intact else 'UNKNOWN or changed'}")
        ok = ok and intact
        red = content("read-control.log") or ""
        actual_red = all(msg in red for msg in ("Expected number of calls: 0", "Received number of calls: 1", "Ran 1 test across 1 file."))
        print(f"saved-answer preimage: {'reproduced the named fault' if actual_red else 'UNKNOWN'}")
        ok = ok and actual_red

        for label, expected in EXPECTED_COUNTS.items():
            text = content(f"{label}.log") or ""
            passed = re.findall(r"(?m)^\s*(\d+) pass$", text)
            failed = re.findall(r"(?m)^\s*(\d+) fail$", text)
            print(f"{label}: passed={passed or 'UNKNOWN'} failed={failed or 'UNKNOWN'} expected={expected}")
            ok = ok and passed == [str(expected)] and failed == ["0"]

        for label, expected in EXPECTED_BROWSER.items():
            text = content(f"{label}.json")
            if text is None:
                print(f"{label}: UNKNOWN, no Playwright JSON")
                ok = False
                continue
            report = json.loads(text)
            rows = list(members(report["suites"]))
            stats = report["stats"]
            print(f"{label}: enumerated={len(rows)} expected={expected} stats={json.dumps(stats)}")
            if len(rows) != expected or stats["expected"] != expected or any(stats[key] for key in ("unexpected", "skipped", "flaky")) or report["errors"]:
                ok = False
            for spec, test in rows:
                if test["status"] == "expected":
                    continue
                print(f"  {test['projectName']} | {spec['title']} | {test['status']}")
                for result in test["results"]:
                    for error in result.get("errors", []):
                        print(re.sub(r"\x1b\[[0-9;]*m", "", error.get("message", "")).strip())

        for line in (content("requests.log") or "").splitlines():
            if line.startswith("CARD_DETAIL_READS "):
                print(line)
        return ok


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("archive")
    parser.add_argument("directory")
    parser.add_argument("expected_commit")
    args = parser.parse_args()
    raise SystemExit(0 if summarize(args.archive, args.directory, args.expected_commit) else 1)


if __name__ == "__main__":
    main()
