#!/usr/bin/env python3
import argparse
import json
import tarfile


def read_replay(archive, directory, head):
    with tarfile.open(archive, "r:gz") as data:
        def read(name):
            with data.extractfile(data.getmember(f"{directory}/{name}")) as opened:
                return opened.read()

        if directory == "task67":
            source = read("next-source.txt")
            before, after = read("before.txt"), read("after.txt")
        else:
            source = read("source.txt")
            before, after = read("recordings-before.txt"), read("recordings-after.txt")
        commit_lines = [line for line in source.splitlines() if line.startswith(b"commit=")]
        assert commit_lines and commit_lines[-1].split()[0] == f"commit={head}".encode(), source
        report = json.loads(read("replay.json"))
    assert not report["errors"], report["errors"]
    checked = before.decode().splitlines()
    assert before == after and len(checked) == len(set(checked)) == 60
    assert all(line.endswith(": OK") for line in checked)
    return report, sorted(checked)


def collect(suites, ancestry=()):
    for suite in suites:
        path = (*ancestry, suite["title"])
        for spec in suite.get("specs", []):
            for test in spec["tests"]:
                yield (test["projectName"], spec["file"], spec["line"], path, spec["title"]), test["status"]
        yield from collect(suite.get("suites", []), path)


def require_same(expected, actual):
    assert actual.keys() == expected.keys(), (sorted(expected.keys() - actual.keys()), sorted(actual.keys() - expected.keys()))


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("original")
    parser.add_argument("first_repair")
    parser.add_argument("second_repair")
    args = parser.parse_args()
    sources = (
        (args.original, "task67", "a6073e0c046dd61476de78362e0de831ac331987", 21),
        (args.first_repair, "task67-common-repair", "d21da12162e8af829c45bfbf68071434bbfe39bc", 23),
        (args.second_repair, "task67-common-repair", "b10c3caa6fdb9af4c3b6c5154cb943fdeee94427", 25),
    )
    all_cases = []
    manifests = []
    for archive, directory, head, passed in sources:
        report, manifest = read_replay(archive, directory, head)
        rows = list(collect(report["suites"]))
        cases = dict(rows)
        assert len(rows) == len(cases) == 30, (head, len(rows), len(cases))
        expected = {"expected": passed, "unexpected": 30 - passed, "skipped": 0, "flaky": 0}
        assert {key: report["stats"][key] for key in expected} == expected, report["stats"]
        assert set(cases.values()) == {"expected", "unexpected"}
        all_cases.append(cases)
        manifests.append(manifest)
    original, first_repair, second_repair = all_cases
    missing = dict(second_repair)
    missing.pop(next(iter(missing)))
    try:
        require_same(original, missing)
    except AssertionError:
        print("Control rejected a missing replay case")
    else:
        raise AssertionError("Comparison accepted the missing replay case")
    for cases in (first_repair, second_repair):
        require_same(original, cases)
    assert manifests[0] == manifests[1] == manifests[2], "Recording manifests differ across runs"
    print("All three archives contain the same 30 case identities and 60 successful checksum checks")
    for (_, _, head, passed) in sources:
        print(f"{head} {passed}/30 passed, zero skipped or flaky")
    print("a6073e0c | d21da121 | b10c3caa")
    for key in original:
        flags = [cases[key] for cases in all_cases]
        if flags != ["expected"] * len(all_cases):
            project, _, line, _, title = key
            print(f"{' | '.join(flags)} | {project}:{line} | {title}")


if __name__ == "__main__":
    main()
