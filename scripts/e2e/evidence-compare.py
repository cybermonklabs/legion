"""Compare Dispatch evidence with the expected subjects and test cases."""

import argparse
from collections import defaultdict
from functools import lru_cache
from hashlib import sha256
import json
from pathlib import Path
import re
from string import hexdigits
import subprocess
import sys
from typing import NamedTuple

PATCH_ROLES = {"control", "control_patch"}
HEAD_DIFFERENCES = {"stale_head", "merged_head_mismatch", "closed_unmerged_subject", "missing_github_head"}
RUN_URL = re.compile(
    r"https://github\.com/(?P<repo>[\w.-]+/[\w.-]+)/actions/runs/(?P<id>[1-9]\d*)"
    r"/attempts/(?P<attempt>[1-9]\d*)/job/(?P<job>[1-9]\d*)(?![\w/-])"
)
BUILD_RUN = re.compile(r"\b\d{8}T\d{6}Z-[0-9a-f]{12}-[0-9a-f]{4}\b")


class Case(NamedTuple):
    name: str
    role: str
    fault_id: str
    target: str


class Patch(NamedTuple):
    path: Path
    digest: str
    expect: re.Pattern[str]


class CaseMap(NamedTuple):
    cases: dict[str, set[Case]]
    digests: dict[str, set[str]]
    owners: dict[str, set[str]]
    gaps: dict[str, list[str]]
    patches: dict[tuple[str, Case], tuple[Patch | None, str | None]]


def load_json(path):
    return json.loads(path.read_text(encoding="utf-8"))


def patch_path(path):
    relative = Path(path)
    if relative.parts[:3] == ("tests", "census", "infra-3570"):
        return Path(*relative.parts[3:])
    return relative


@lru_cache(maxsize=None)
def read_patch(directory, path):
    relative = patch_path(path)
    file = (directory / relative).resolve()
    if not file.is_relative_to(directory.resolve()) or not file.is_file():
        return None, "missing_patch"
    data = file.read_bytes()
    lines = data.decode("utf-8").splitlines()
    if (len(lines) < 3 or not lines[0].startswith("Fault: ") or not lines[0][7:].strip()
            or not lines[1].startswith("Expect: ") or not lines[2].startswith("diff --git ")):
        return None, "invalid_patch_header"
    expect = lines[1][8:].strip()
    literal = expect.replace(r"\.", ".").replace(r"\:", ":")
    if not expect or re.search(r"\.go:\d+", literal):
        return None, "invalid_patch_expect"
    try:
        return Patch(relative, sha256(data).hexdigest(), re.compile(expect)), None
    except re.error:
        return None, "invalid_patch_expect"


def read_map(directory):
    cases = {}
    digests = defaultdict(set)
    owners = defaultdict(set)
    gaps = defaultdict(list)
    patches = {}
    header = "check_sha256\trunner\ttarget\ttest\tsubtests\trole\tfault_id\tpatch"
    for path in sorted(directory.glob("*.tsv")):
        check_id = path.stem
        cases[check_id] = set()
        for number, line in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
            if not line.strip() or (number == 1 and line == header):
                continue
            columns = line.split("\t")
            if len(columns) != 8:
                raise ValueError(f"{path}:{number}: expected eight tab-separated fields")
            digest, runner, target, test, subtests, role, fault_id, patch = columns
            digests[check_id].add(digest)
            if runner == "none":
                gaps[check_id].append(target)
                continue
            if runner not in {"bazel", "bun", "go", "script", "scripts/e2e/composed-workflows.sh"}:
                gaps[check_id].append(f"unknown case runner {runner!r}")
                continue
            if role in PATCH_ROLES:
                role = "control"
            elif role not in {"treatment", "control_case"}:
                raise ValueError(f"{path}:{number}: unknown case role {role!r}")
            separator = " > " if runner == "bun" or "bun_test" in target else "/"
            children = [name.strip() for name in re.split(r",(?!_)" if separator == "/" else r",(?![_ ])", subtests)
                        if name.strip() not in {"", "-"}]
            names = [f"{test}{separator}{subtest}" for subtest in children] or [test]
            if children and separator == "/" and re.match(r"(?:Test|Example|Benchmark|Fuzz)(?:[A-Z0-9_]|$)", test):
                owners[test].add(check_id)
            for name in names:
                case = Case(name, role, fault_id, target)
                cases[check_id].add(case)
                if role == "control":
                    value = read_patch(directory, patch)
                    if patches.get((check_id, case), value) != value:
                        value = None, "conflicting_case_patch"
                    patches[check_id, case] = value
                owners[name].add(check_id)
    return CaseMap(cases, digests, owners, gaps, patches)


def load_leg(path):
    leg = load_json(path)
    if "subject" not in leg:
        pr = leg.get("pull_request")
        leg["subject"] = {
            "repo": leg["repo"], "pr": int(pr) if pr else None, "head": leg["head"],
            "branch": leg.get("branch"), "base": leg.get("base"), "tree": leg.get("tree"),
        }
    subject = leg["subject"]
    base = subject.get("base")
    if subject.get("pr") is None and not subject.get("branch") and isinstance(base, str) and base:
        if not re.fullmatch(r"[0-9a-fA-F]{40}|[0-9a-fA-F]{64}", base):
            subject["branch"] = base.removeprefix("refs/heads/")
    return leg


def subject_key(subject):
    pr = subject.get("pr")
    return subject["repo"], pr, subject["head"], subject.get("branch") if pr is None else None


def basis_key(check, basis):
    pr = basis.get("pull_request") if basis["kind"] == "pull_request" else None
    branch = basis.get("branch") if basis["kind"] == "branch" else None
    if not pr and not branch:
        return None
    return (basis.get("repo") or check.get("repo") or "cybermonklabs/legion", pr,
            basis.get("commit") if pr else basis.get("merge_commit"), branch)


def finding(severity, kind, subject, **details):
    return {
        "severity": severity, "kind": kind, "check_id": subject["check_id"],
        "repo": subject["repo"], "pr": subject.get("pr"), "head": subject["head"],
        "branch": subject.get("branch"), **details,
    }


@lru_cache(maxsize=None)
def git_tree(git_dir, head):
    result = subprocess.run(
        ["git", "--git-dir", str(git_dir), "rev-parse", "--verify", "--end-of-options", f"{head}^{{tree}}"],
        capture_output=True, text=True, check=False,
    )
    return result.stdout.strip() if result.returncode == 0 else None


@lru_cache(maxsize=None)
def is_ancestor(git_dir, older, current):
    if older == current or not git_tree(git_dir, older) or not git_tree(git_dir, current):
        return False
    result = subprocess.run(
        ["git", "--git-dir", str(git_dir), "merge-base", "--is-ancestor", older, current],
        capture_output=True, text=True, check=False,
    )
    return result.returncode == 0


def mismatched_subject(leg, expected, subjects_by_head, git_dir):
    actual = {**leg["subject"], "check_id": leg["check_id"]}
    repo, pr, head, _ = subject_key(actual)
    if pr is not None:
        for key, subject in expected.items():
            if key[:2] != (repo, pr):
                continue
            if git_dir:
                earlier = is_ancestor(git_dir, head, subject["head"])
            else:
                earlier = not subjects_by_head.get(head) or (repo, pr) in subjects_by_head[head]
            if earlier:
                return finding("error", "earlier_sha", subject, leg_head=head)
    return finding("error", "wrong_subject", actual)


def patch_control_reason(case, baseline, executions, faults, patch):
    if baseline != {"pass"}:
        return "control_not_shown"
    terminals = {terminal for terminal, _ in executions}
    if terminals.intersection({"pass", "CONTROL_STAYS_GREEN"}):
        return "control_stays_green"
    if terminals not in ({"fail"}, {"CONTROL_FAILED_AS_EXPECTED"}):
        return "control_not_shown"
    for _, execution in executions:
        evidence = [row for row in [execution, *faults] if row.get("patch") or row.get("patch_sha256")]
        if not evidence or any(not row.get("patch") or patch_path(row["patch"]) != patch.path
                               or row.get("patch_sha256") != patch.digest for row in evidence):
            return "control_patch_mismatch"
        if not any(row.get("applied") is True for row in evidence):
            return "control_not_shown"
        lines = {execution.get("first_failing_line")}
        lines.update(row.get("first_failing_line") for row in evidence
                     if (row.get("name") or row.get("case"), row.get("target")) == (case.name, case.target))
        lines.discard(None)
        first = next(iter(lines), "").splitlines()
        if len(lines) != 1 or not first or not patch.expect.search(first[0]):
            return "control_expect_mismatch"
    return None


def compare_leg(leg, subject, case_map, git_dir):
    check_id = subject["check_id"]
    mapped = case_map.cases.get(check_id, set())
    expected_digest = subject["sha256"]
    digest = leg["sha256"]
    if digest != expected_digest:
        prefix = isinstance(digest, str) and len(digest) >= 12 and expected_digest.startswith(digest)
        abbreviated = prefix and all(char in hexdigits for char in digest)
        severity, kind = ("warn", "abbreviated_leg_sha") if abbreviated else ("error", "stale_check_text")
        yield finding(severity, kind, subject, source="leg", expected_sha256=expected_digest, actual_sha256=digest)
    if leg.get("head", subject["head"]) != subject["head"]:
        yield finding("error", "wrong_leg_head", subject, actual_head=leg["head"])
    tree = leg["subject"].get("tree")
    if leg.get("tree", tree) != tree:
        yield finding("error", "conflicting_leg_tree", subject)
    if git_dir:
        verified_tree = git_tree(git_dir, subject["head"])
        if not verified_tree or tree != verified_tree:
            yield finding("error", "wrong_leg_tree", subject, expected_tree=verified_tree, actual_tree=tree)
    targets_by_name = defaultdict(set)
    for case in mapped:
        targets_by_name[case.name].add(case.target)
    observed = defaultdict(set)
    baselines = defaultdict(set)
    executions = defaultdict(list)
    for row in leg["cases"]:
        role = "control" if row["role"] in PATCH_ROLES else row["role"]
        name = row.get("name") or row["case"]
        target = row.get("target")
        if name in targets_by_name and target not in targets_by_name[name]:
            yield finding("error", "wrong_case_target", subject, case=name, target=target,
                          expected_targets=sorted(targets_by_name[name]))
        owners = case_map.owners.get(name, ())
        if owners and check_id not in owners:
            yield finding("error", "swapped_case", subject, case=name, mapped_under=sorted(owners))
        case = Case(name, role, row.get("fault_id") or "-", target or "")
        terminal, end = row.get("terminal"), row.get("end")
        if terminal is not None and end is not None and terminal != end:
            yield finding("error", "conflicting_case_terminal", subject, case=name, terminal=terminal, end=end)
        terminal = terminal or end or "absent"
        if role != "control":
            observed[case].add(terminal)
        elif row.get("phase") == "baseline":
            baselines[case].add(terminal)
        elif row.get("phase") == "fault":
            executions[case].append((terminal, row))
    passed = leg["outcome"] == "passed"
    if passed and not mapped.intersection(observed.keys() | executions.keys()):
        yield finding("error", "unrelated_green", subject)
    faults = defaultdict(list)
    for row in leg["faults"]:
        if row.get("kind") != "control_case":
            faults[row.get("fault_id") or row.get("id")].append(row)
    for case in sorted(mapped):
        terminals = observed.get(case, set())
        if case.role == "control":
            patch, error = case_map.patches[check_id, case]
            if not error and (passed or case in executions or case.fault_id in faults):
                reason = patch_control_reason(case, baselines[case], executions[case], faults[case.fault_id], patch)
                if reason:
                    yield finding("error", "missing_negative", subject, case=case.name, fault_id=case.fault_id, reason=reason)
        elif (passed and terminals != {"pass"}) or terminals.intersection({"skip", "absent"}):
            kind = "missing_negative" if case.role == "control_case" else "missing_named_case"
            yield finding("error", kind, subject, case=case.name, role=case.role, terminals=sorted(terminals))


def dispatch_by_subject(check, expected):
    stands = check.get("pass_stands") or {}
    votes = stands.get("subjects") or []
    per_basis = defaultdict(set)
    all_standing_ids = set(stands.get("results") or [])
    for vote in votes:
        if vote["answer"] == "yes":
            ids = vote.get("results") or []
            per_basis[basis_key(check, vote["basis"])].update(ids)
            all_standing_ids.update(ids)
    by_subject = defaultdict(list)
    mismatches = []
    for result in check.get("results") or []:
        if result.get("retracted") or result.get("superseded") or result.get("superseded_by"):
            continue
        position = result.get("commit_stands") or {}
        basis = basis_key(check, position["basis"]) if position.get("basis") else None
        result_id = result.get("id")
        standing = stands.get("answer") == "yes" and (
            result_id in per_basis.get(basis, ()) if votes else result_id in all_standing_ids
        )
        if basis not in expected or result["commit_sha"] != basis[2] or position.get("answer") != "at_basis":
            if result["verdict"] == "pass" and result_id in all_standing_ids:
                kind = "earlier_sha" if basis else "missing_result_basis"
                mismatches.append((kind, result))
            continue
        by_subject[basis].append((result, standing))
    return by_subject, mismatches


def run_key(run, default_repo=None):
    if isinstance(run, str):
        matches = list(RUN_URL.finditer(run))
        builds = set(BUILD_RUN.findall(run))
        if not matches and len(builds) == 1:
            return "build-service", builds.pop()
        run = matches[0].groupdict() if len(matches) == 1 else None
    if not isinstance(run, dict):
        return None
    if run.get("service") == "build":
        build_id = str(run.get("id"))
        return ("build-service", build_id) if BUILD_RUN.fullmatch(build_id) else None
    repo = run.get("repo") or default_repo
    ids = tuple(str(run.get(field)) for field in ("id", "job", "attempt"))
    if not isinstance(repo, str) or not re.fullmatch(r"[\w.-]+/[\w.-]+", repo):
        return None
    if not all(re.fullmatch(r"[1-9]\d*", value) for value in ids):
        return None
    return repo.lower(), *ids


def compare_dispatch(subject, legs, results, publishers):
    outcomes = defaultdict(set)
    for leg in legs:
        run = leg.get("run") or {**leg, "id": leg.get("run_id")}
        identity = run_key(run, subject["repo"])
        if identity is not None:
            outcomes[identity].add(leg["outcome"])
    for run, values in outcomes.items():
        if len(values) > 1:
            yield finding("error", "conflicting_run_outcomes", subject, run=run, outcomes=sorted(values))
    saw_standing = False
    for result, standing in results:
        details = {"result_id": result.get("id"), "result_head": result["commit_sha"]}
        verdict = result["verdict"]
        saw_standing |= standing and verdict == "pass"
        claims_this_check = standing or result.get("check_block_id") == subject["check_id"]
        if claims_this_check and (result.get("check_block_id") != subject["check_id"]
                                  or result.get("check_sha256") != subject["sha256"]):
            older = not standing and result.get("check_block_id") == subject["check_id"]
            yield finding("warn" if older else "error", "older_version_result" if older else "result_check_mismatch",
                          subject, **details)
            continue
        if not claims_this_check:
            continue
        run = run_key(result.get("run"))
        if verdict == "fail" and outcomes.get(run) == {"absent"}:
            yield finding("error", "absent_recorded_as_fail", subject, **details)
        if verdict != "pass" or not standing:
            continue
        if (any(result.get(field) for field in ("failed", "skipped", "excluded", "check_words_moved"))
                or result.get("ran") is False):
            yield finding("error", "ineligible_dispatch_pass", subject, **details)
            continue
        if not result.get("session") or result["session"] not in publishers:
            yield finding("error", "untrusted_publisher", subject, **details)
        if run is None or outcomes.get(run) != {"passed"}:
            yield finding("error", "pass_without_green_leg", subject, **details,
                          reason="missing_or_invalid_run_citation" if run is None else "no_passed_cited_attempt")
    if not saw_standing:
        yield finding("warn", "no_standing_pass", subject)


def compare(checks, subject_rows, legs, case_map, publishers, git_dir):
    expected = defaultdict(dict)
    subjects_by_head = defaultdict(set)
    differences = defaultdict(set)
    selected = {(row["check_id"], subject_key(row)): row for row in subject_rows if row["type"] == "subject"}
    for row in subject_rows:
        if row.get("kind") in HEAD_DIFFERENCES | {"no_subject"}:
            key = None if row["kind"] == "no_subject" else subject_key(row)
            differences[row["check_id"], key].add(row["kind"])
    for check_id, check in checks.items():
        for basis in check.get("compared_with") or []:
            key = basis_key(check, basis)
            if key is None or not key[2]:
                continue
            repo, pr, head, branch = key
            expected[check_id][key] = {"check_id": check_id, "repo": repo, "pr": pr, "head": head,
                                       "branch": branch, "sha256": check["sha256"]}
            subjects_by_head[head].add(key[:2])
    empty_location = {"check_id": None, "repo": None, "head": None}
    if not checks:
        yield finding("error", "empty_scope", empty_location)
    elif not selected:
        yield finding("error", "empty_subject_set", empty_location)
    legs_by_subject = defaultdict(list)
    for leg in legs:
        check_id = leg["check_id"]
        key = subject_key(leg["subject"])
        check_subjects = expected.get(check_id, {})
        if key not in check_subjects:
            yield mismatched_subject(leg, check_subjects, subjects_by_head, git_dir)
        else:
            legs_by_subject[check_id, key].append(leg)
    for check_id in sorted(checks.keys() | case_map.cases.keys()):
        check = checks.get(check_id, {})
        check_subjects = expected[check_id]
        digest = check.get("sha256")
        location = {"check_id": check_id, "repo": check.get("repo"), "head": None}
        if not check:
            yield finding("warn", "no_dispatch_check", location)
        if not check_subjects or "no_subject" in differences[check_id, None]:
            yield finding("warn", "no_subject", location)
        if not check_subjects:
            yield finding("warn", "no_leg", location)
        if not case_map.cases.get(check_id):
            yield finding("warn", "unmapped_check", location)
        for reason in case_map.gaps.get(check_id, ()):
            yield finding("warn", "no_test", location, reason=reason)
        old_digests = case_map.digests.get(check_id, set()) - {digest}
        if digest and old_digests:
            yield finding("error", "stale_check_text", location, source="case_map",
                          expected_sha256=digest, actual_sha256=sorted(old_digests))
        for case in sorted(case_map.cases.get(check_id, ())):
            if case.role == "control":
                _, error = case_map.patches[check_id, case]
                if error:
                    yield finding("error", error, location, case=case.name, fault_id=case.fault_id)
        results, mismatches = dispatch_by_subject(check, check_subjects)
        for kind, result in mismatches:
            yield finding("error", kind, location, result_id=result.get("id"), result_head=result["commit_sha"])
        for key, subject in check_subjects.items():
            observed = selected.get((check_id, key))
            kinds = differences[check_id, key]
            if observed is None:
                kinds.add("missing_selected_subject")
            elif observed.get("sha256") != digest:
                kinds.add("stale_selected_subject")
            elif observed.get("github_state") == "CLOSED":
                kinds.add("closed_unmerged_subject")
            elif not kinds and observed.get("github_head") != subject["head"]:
                kinds.add("stale_head" if observed.get("github_head") else "head_unverified")
            for kind in sorted(kinds):
                yield finding("warn" if kind == "head_unverified" else "error", kind, subject)
            matching = legs_by_subject[check_id, key]
            if not matching:
                yield finding("warn", "no_leg", subject)
            elif not any(leg["outcome"] == "passed" for leg in matching):
                yield finding("warn", "no_passed_leg", subject)
            for leg in matching:
                yield from compare_leg(leg, subject, case_map, git_dir)
            yield from compare_dispatch(subject, matching, results[key], publishers)


def verdicts(check_ids, findings):
    by_check = defaultdict(set)
    for row in findings:
        by_check[row["check_id"]].add(row["kind"])
        if row["kind"] in {"missing_negative", "pass_without_green_leg"} and row.get("reason"):
            by_check[row["check_id"]].add(row["reason"])
    for check_id in sorted(check_ids):
        reasons = sorted(by_check[check_id] | by_check[None])
        yield {"type": "verdict", "check_id": check_id, "pr": None, "head": None,
               "verdict": "not_proved" if reasons else "proved", "reasons": reasons}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cases", type=Path, required=True, help="directory of check case maps")
    parser.add_argument("--subjects", type=Path, required=True, help="subject selector output (JSON lines)")
    parser.add_argument("--legs", type=Path, required=True, help="directory of leg artifacts")
    parser.add_argument("--results", type=Path, required=True, help="Dispatch results JSON file")
    parser.add_argument("--publisher-session", action="append", default=[], metavar="ID",
                        help="identify a trusted publisher session (repeatable)")
    parser.add_argument("--git-dir", type=Path, help="Git directory for verifying leg trees and commit ancestry")
    parser.add_argument("--require-proved", action="append", default=[], metavar="CHECK",
                        help="require a check to be proved (repeatable)")
    args = parser.parse_args()
    try:
        for directory in (args.cases, args.legs):
            if not directory.is_dir():
                raise ValueError(f"{directory}: expected a directory")
        case_map = read_map(args.cases)
        subjects = [json.loads(line) for line in args.subjects.read_text(encoding="utf-8").splitlines() if line.strip()]
        legs = [load_leg(path) for path in sorted(args.legs.rglob("*")) if path.is_file() and path.suffix != ".md"]
        checks = {row["block_id"]: row for row in load_json(args.results)["checks"]}
        check_ids = checks.keys() | case_map.cases.keys()
        for row in subjects:
            if row["check_id"] not in check_ids:
                raise ValueError(f"subject file names an unknown check {row['check_id']!r}")
        findings = list(compare(checks, subjects, legs, case_map, set(args.publisher_session), args.git_dir))
        required = set(args.require_proved)
        for check_id in sorted(required - check_ids):
            findings.append(finding("error", "unknown_required_check", {"check_id": check_id, "repo": None, "head": None}))
        decisions = list(verdicts(check_ids | required, findings))
    except (OSError, KeyError, TypeError, ValueError, re.error) as exc:
        print(f"{parser.prog}: {exc}", file=sys.stderr)
        return 2
    for row in [*findings, *decisions]:
        print(json.dumps(row))
    errors = sum(row["severity"] == "error" for row in findings)
    planted = {
        (check_id, case.name if case.fault_id == "-" else case.fault_id)
        for check_id, cases in case_map.cases.items()
        for case in cases
        if case.role == "control_case"
    }
    proved = {row["check_id"] for row in decisions if row["verdict"] == "proved"}
    print(json.dumps({"type": "summary", "errors": errors, "warnings": len(findings) - errors,
                      "mapped_planted_faults": len(planted), "proved": len(proved),
                      "not_proved": len(decisions) - len(proved)}))
    return int(errors > 0 or not required <= proved)


if __name__ == "__main__":
    sys.exit(main())
