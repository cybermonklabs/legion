"""Compare Dispatch evidence with the expected subjects and test cases."""

import argparse
from collections import defaultdict
from functools import lru_cache
import json
from pathlib import Path
import re
from string import hexdigits
import subprocess
import sys
from typing import NamedTuple

PATCH_ROLES = {"control", "control_patch"}


class Case(NamedTuple):
    name: str
    role: str
    fault_id: str
    target: str


class CaseMap(NamedTuple):
    cases: dict[str, set[Case]]
    digests: dict[str, set[str]]
    owners: dict[str, set[str]]
    gaps: dict[str, list[str]]
    expects: dict[tuple[str, str], re.Pattern[str] | None]


def load_json(path):
    return json.loads(path.read_text(encoding="utf-8"))


@lru_cache(maxsize=None)
def patch_expect(directory, path):
    relative = Path(path)
    if relative.parts[:3] == ("tests", "census", "infra-3570"):
        relative = Path(*relative.parts[3:])
    file = (directory / relative).resolve()
    if not file.is_relative_to(directory.resolve()) or not file.is_file():
        return None
    with file.open(encoding="utf-8") as stream:
        for line in stream:
            if line.startswith("diff --git "):
                break
            if line.startswith("Expect: ") and line.removeprefix("Expect: ").strip():
                return re.compile(line.removeprefix("Expect: ").strip())
    return None


def read_map(directory):
    cases = defaultdict(set)
    digests = defaultdict(set)
    owners = defaultdict(set)
    gaps = defaultdict(list)
    expects = {}
    header = "check_sha256\trunner\ttarget\ttest\tsubtests\trole\tfault_id\tpatch"
    for path in sorted(directory.iterdir()):
        if path.suffix != ".tsv":
            continue
        for number, line in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
            if not line.strip() or (number == 1 and line == header):
                continue
            columns = line.split("\t")
            if len(columns) != 8:
                raise ValueError(f"{path}:{number}: expected eight tab-separated fields")
            digest, runner, target, test, subtests, role, fault_id, patch = columns
            digests[path.stem].add(digest)
            if runner == "none":
                gaps[path.stem].append(target)
                continue
            if role in PATCH_ROLES:
                role = "control"
                expects[path.stem, fault_id] = patch_expect(directory, patch)
            elif role not in {"treatment", "control_case"}:
                raise ValueError(f"{path}:{number}: unknown case role {role!r}")
            children = [name.strip() for name in subtests.split(",") if name.strip() not in {"", "-"}]
            separator = " > " if "bun_test" in target else "/"
            names = [f"{test}{separator}{subtest}" for subtest in children] or [test]
            if children and separator == "/" and re.match(r"(?:Test|Example|Benchmark|Fuzz)(?:[A-Z0-9_]|$)", test):
                owners[test].add(path.stem)
            for name in names:
                cases[path.stem].add(Case(name, role, fault_id, target))
                owners[name].add(path.stem)
    return CaseMap(cases, digests, owners, gaps, expects)


def load_leg(path):
    leg = load_json(path)
    if "subject" not in leg:
        pr = leg.get("pull_request")
        leg["subject"] = {"repo": leg["repo"], "pr": int(pr) if pr else None, "head": leg["head"]}
    return leg


def subject_key(subject):
    pr = subject.get("pr")
    return subject["repo"], pr, subject["head"], subject.get("branch") if pr is None else None


def basis_key(check, basis):
    return (
        basis.get("repo") or check.get("repo") or "cybermonklabs/legion",
        basis.get("pull_request"),
        basis.get("commit") or basis.get("merge_commit"),
        basis.get("branch") if basis.get("pull_request") is None else None,
    )


def finding(severity, kind, subject, **details):
    return {
        "severity": severity, "kind": kind, "check_id": subject["check_id"],
        "repo": subject["repo"], "pr": subject.get("pr"), "head": subject["head"],
        "branch": subject.get("branch"), **details,
    }


@lru_cache(maxsize=None)
def is_ancestor(git_dir, older, current):
    result = subprocess.run(
        ["git", "--git-dir", str(git_dir), "merge-base", "--is-ancestor", older, current],
        capture_output=True, text=True, check=False,
    )
    if result.returncode not in {0, 1}:
        raise ValueError(result.stderr.strip() or "could not compare Git commit ancestry")
    return result.returncode == 0


def mismatched_subject(leg, expected, subjects_by_head, git_dir):
    actual = {**leg["subject"], "check_id": leg["check_id"]}
    repo, pr, head, _ = subject_key(actual)
    earlier = []
    if pr is not None:
        candidates = [subject for subject in expected.values() if subject_key(subject)[:2] == (repo, pr)]
        if git_dir:
            earlier = [subject for subject in candidates if is_ancestor(git_dir, head, subject["head"])]
        elif not subjects_by_head.get(head) or (repo, pr) in subjects_by_head[head]:
            earlier = candidates
    if earlier:
        return finding("error", "earlier_sha", earlier[0], leg_head=head)
    return finding("error", "wrong_subject", actual)


def patch_control_reason(baseline, terminal, fault, expectation):
    if baseline != {"pass"}:
        return "control_not_shown"
    if terminal.intersection({"pass", "CONTROL_STAYS_GREEN"}):
        return "control_stays_green"
    if terminal not in ({"fail"}, {"CONTROL_FAILED_AS_EXPECTED"}) or fault.get("applied") is not True:
        return "control_not_shown"
    if not expectation or not expectation.search(fault.get("first_failing_line") or ""):
        return "control_expect_mismatch"
    return None


def compare_leg_digest(leg, subject, current_digest):
    digest = leg["sha256"]
    if digest != current_digest:
        abbreviated = isinstance(digest, str) and len(digest) >= 12 and current_digest.startswith(digest) and all(
            char in hexdigits for char in digest
        )
        severity, kind = ("warn", "abbreviated_leg_sha") if abbreviated else ("error", "stale_check_text")
        yield finding(severity, kind, subject, source="leg", expected_sha256=current_digest, actual_sha256=digest)


def compare_leg(leg, subject, mapped, owners, expects):
    targets_by_name = defaultdict(set)
    for case in mapped:
        targets_by_name[case.name].add(case.target)
    observed = defaultdict(set)
    baselines = defaultdict(set)
    for row in leg["cases"]:
        role = "control" if row["role"] in PATCH_ROLES else row["role"]
        name = row.get("name") or row["case"]
        targets = targets_by_name[name]
        target = row.get("target")
        if target is None and len(targets) == 1:
            target = next(iter(targets))
        case = Case(name, role, row.get("fault_id") or "-", target or "")
        terminal = row.get("terminal") or row.get("end") or "absent"
        if row.get("phase") == "baseline" or role != "control":
            baselines[case.name, case.target].add(terminal)
        if row.get("phase") != "baseline" or role != "control":
            observed[case].add(terminal)
    names = {case.name for case in observed} | {name for name, _ in baselines}
    passed = leg["outcome"] == "passed"
    if passed and not mapped.intersection(observed):
        yield finding("error", "unrelated_green", subject)
    for name in sorted(names):
        checks = owners.get(name, set())
        if checks and subject["check_id"] not in checks:
            yield finding("error", "swapped_case", subject, case=name, mapped_under=sorted(checks))
    faults = {row.get("fault_id") or row.get("id"): row for row in leg["faults"] if row.get("kind") != "control_case"}
    for case in sorted(mapped):
        terminals = observed.get(case, set())
        if case.role == "control":
            if not (passed or terminals or case.fault_id in faults):
                continue
            expectation = expects.get((subject["check_id"], case.fault_id))
            reason = patch_control_reason(baselines.get((case.name, case.target), set()), terminals,
                                          faults.get(case.fault_id, {}), expectation)
            if reason:
                yield finding("error", "missing_negative", subject, case=case.name, fault_id=case.fault_id, reason=reason)
        elif (passed and terminals != {"pass"}) or terminals.intersection({"skip", "absent"}):
            kind = "missing_negative" if case.role == "control_case" else "missing_named_case"
            yield finding("error", kind, subject, case=case.name, role=case.role)


def dispatch_by_subject(check, expected):
    by_head = defaultdict(list)
    by_pr = defaultdict(list)
    for key in expected:
        by_head[key[2]].append(key)
        if key[1] is not None:
            by_pr[key[:2]].append(key)

    stands = check.get("pass_stands") or {}
    standing = defaultdict(set)
    for row in stands.get("subjects") or []:
        if row["answer"] != "yes":
            continue
        key = basis_key(check, row["basis"])
        matches = [key] if key in expected else by_pr.get(key[:2], [])
        for match in matches:
            standing[match].update(row.get("results") or [])

    by_subject = defaultdict(list)
    for result in check.get("results") or []:
        if result.get("retracted"):
            continue
        position = result.get("commit_stands") or {}
        basis = basis_key(check, position["basis"]) if position.get("basis") else None
        exact = by_head.get(result["commit_sha"], [])
        selected = [key for key, ids in standing.items() if result.get("id") in ids]
        if selected:
            matches = selected
        elif basis in expected:
            matches = [basis]
        elif basis is not None and basis[1] is not None:
            matches = by_pr.get(basis[:2], [])
        elif exact:
            matches = exact
        elif result.get("currency") == "current" and result["verdict"] == "pass" and len(expected) == 1:
            matches = [next(iter(expected))]
        else:
            matches = []
        for key in matches:
            stands_here = key in selected or (
                result.get("currency") == "current" and (
                    (key in standing and not standing[key])
                    or (not stands.get("subjects") and stands.get("answer") == "yes")
                )
            )
            by_subject[key].append((result, stands_here))
    return by_subject


def cited_outcomes(run, legs, outcomes):
    if isinstance(run, str):
        match = re.search(r"https://github\.com/[^/\s]+/[^/\s]+/actions/runs/(?P<id>\d+)"
                          r"(?:/attempts/(?P<attempt>\d+))?(?:/job/(?P<job>\d+))?", run)
        run = match.groupdict() if match else None
    if not isinstance(run, dict) or not run.get("id"):
        return outcomes
    matched = set()
    for leg in legs:
        actual = leg.get("run") or {"id": leg.get("run_id"), "job": leg.get("job"), "attempt": leg.get("attempt")}
        if all(run.get(field) is None or str(run[field]) == str(actual.get(field))
               for field in ("id", "job", "attempt")):
            matched.add(leg["outcome"])
    return matched


def compare_dispatch(subject, legs, results, publishers, closed):
    head = subject["head"]
    outcomes = {leg["outcome"] for leg in legs}
    green = not closed and "passed" in outcomes
    current_pass = False
    for result, standing in results:
        current = result.get("currency") == "current"
        at_head = result["commit_sha"] == head
        at_basis = (result.get("commit_stands") or {}).get("answer") == "at_basis"
        details = {"result_id": result.get("id"), "result_head": result["commit_sha"]}
        cited = cited_outcomes(result.get("run"), legs, outcomes)
        if result["verdict"] == "pass":
            if standing and not (at_head and at_basis):
                yield finding("error", "earlier_sha", subject, **details)
                continue
            if not at_head or not (current or standing):
                continue
            current_pass |= current and at_basis
            if (closed or "passed" not in cited) and result.get("session") in publishers:
                yield finding("error", "pass_without_green_leg", subject, **details)
            elif not green and standing:
                yield finding("warn", "unbacked_manual_pass", subject, **details)
        elif result["verdict"] == "fail" and at_head and current and cited == {"absent"}:
            yield finding("error", "absent_recorded_as_fail", subject, **details)
    if green and not current_pass:
        yield finding("warn", "unpublished_green", subject)


def compare(checks, subject_rows, legs, case_map, publishers, git_dir):
    mapped, digests, owners, gaps, expects = case_map
    expected = defaultdict(dict)
    subjects_by_head = defaultdict(set)
    closed = set()
    selected = {(row["check_id"], subject_key(row)): row for row in subject_rows if row["type"] == "subject"}
    for check_id, check in checks.items():
        for basis in check.get("compared_with") or []:
            if basis["kind"] not in {"pull_request", "branch"}:
                continue
            key = basis_key(check, basis)
            repo, pr, head, branch = key
            expected[check_id][key] = selected.get((check_id, key), {
                "check_id": check_id, "repo": repo, "pr": pr, "head": head, "branch": branch,
            })
            subjects_by_head[head].add(key[:2])
    for row in subject_rows:
        if row.get("kind") == "closed_unmerged_subject":
            closed.add((row["check_id"], subject_key(row)))

    legs_by_subject = defaultdict(list)
    for leg in legs:
        check_id = leg["check_id"]
        key = subject_key(leg["subject"])
        check_subjects = expected.get(check_id, {})
        if key[1] is None and key[3] is None:
            candidates = [subject for subject in check_subjects if subject[:3] == key[:3]]
            base = leg["subject"].get("base")
            if len(candidates) == 1:
                key = candidates[0]
            elif (*key[:3], base) in candidates:
                key = (*key[:3], base)
        if key not in check_subjects:
            location = mismatched_subject(leg, check_subjects, subjects_by_head, git_dir)
            yield location
        else:
            location = check_subjects[key]
            legs_by_subject[check_id, key].append(leg)
        if check_id in checks:
            yield from compare_leg_digest(leg, location, checks[check_id]["sha256"])

    for check_id, check in checks.items():
        check_subjects = expected.get(check_id, {})
        results = dispatch_by_subject(check, check_subjects)
        current_digest = check["sha256"]
        old_digests = digests[check_id] - {current_digest}
        check_location = {"check_id": check_id, "repo": check.get("repo"), "pr": None, "head": None}
        for reason in gaps[check_id]:
            yield finding("warn", "no_test", check_location, reason=reason)
        if old_digests and not check_subjects:
            yield finding("error", "stale_check_text", check_location, source="case_map",
                          expected_sha256=current_digest, actual_sha256=sorted(old_digests))
        for key, subject in check_subjects.items():
            if not mapped[check_id]:
                yield finding("warn", "unmapped_check", subject)
            if old_digests:
                yield finding("error", "stale_check_text", subject, source="case_map",
                              expected_sha256=current_digest, actual_sha256=sorted(old_digests))
            matching = legs_by_subject[check_id, key]
            if not matching:
                yield finding("warn", "no_leg", subject)
            for leg in matching:
                yield from compare_leg(leg, subject, mapped[check_id], owners, expects)
            yield from compare_dispatch(subject, matching, results[key], publishers, (check_id, key) in closed)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cases", type=Path, required=True, help="directory of check case maps")
    parser.add_argument("--subjects", type=Path, required=True, help="subject selector output (JSON lines)")
    parser.add_argument("--legs", type=Path, required=True, help="directory of leg artifacts")
    parser.add_argument("--results", type=Path, required=True, help="Dispatch results JSON file")
    parser.add_argument("--publisher-session", action="append", default=[], metavar="ID",
                        help="identify a publisher session (repeatable)")
    parser.add_argument("--git-dir", type=Path, help="Git directory for checking mismatched pull request head ancestry")
    args = parser.parse_args()
    try:
        if not args.legs.is_dir():
            raise ValueError(f"{args.legs}: expected a leg artifact directory")
        case_map = read_map(args.cases)
        subjects = [json.loads(line) for line in args.subjects.read_text(encoding="utf-8").splitlines() if line.strip()]
        legs = [load_leg(path) for path in sorted(args.legs.rglob("*")) if path.is_file() and path.suffix != ".md"]
        checks = {row["block_id"]: row for row in load_json(args.results)["checks"]}
        for row in subjects:
            if row["check_id"] not in checks:
                raise ValueError(f"subject file names an unknown Dispatch check {row['check_id']!r}")
        findings = list(compare(checks, subjects, legs, case_map, set(args.publisher_session), args.git_dir))
    except (OSError, KeyError, TypeError, ValueError, re.error) as exc:
        print(f"{parser.prog}: {exc}", file=sys.stderr)
        return 2

    for row in findings:
        print(json.dumps(row))
    errors = sum(row["severity"] == "error" for row in findings)
    planted = {
        (check_id, case.name if case.fault_id == "-" else case.fault_id)
        for check_id, cases in case_map.cases.items()
        for case in cases
        if case.role == "control_case"
    }
    print(json.dumps({"type": "summary", "errors": errors, "warnings": len(findings) - errors,
                      "mapped_planted_faults": len(planted)}))
    return int(errors > 0)


if __name__ == "__main__":
    sys.exit(main())
