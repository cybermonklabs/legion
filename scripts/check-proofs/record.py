import argparse
from collections import Counter
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys
import tempfile

sys.path.insert(0, str(Path(__file__).resolve().parent))
from check_proofs import case_plan, check_name, read_map, split_list


SHA = re.compile(r"[0-9a-f]{40}\Z")
REPO = re.compile(r"[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+\Z")
WORKFLOW = ".github/workflows/check-proofs.yaml"
WORKFLOW_NAME = "INFRA-3570 check proofs"
MAP = "tests/census/infra-3570"


def read_json(*args):
    return json.loads(subprocess.check_output(args, text=True))


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def case_key(case):
    return tuple(case[key] for key in ("role", "phase", "fault_id", "target", "case"))


def rows_for(args, leg, scratch):
    check = leg["check_id"]
    if args.map:
        return read_map(args.map, check)
    map_head = leg["map_head"]
    require(SHA.fullmatch(map_head), "invalid map commit")
    path = f"{MAP}/{check}.tsv"
    source = subprocess.run(["git", "show", f"{map_head}:{path}"], capture_output=True)
    if source.returncode != 0:
        leaf = scratch / leg["repo"] / map_head
        if not leaf.exists():
            leaf.mkdir(parents=True)
            env = {key: value for key, value in os.environ.items()
                   if key not in {"TMPDIR", "GOTMPDIR", "GIT_NO_LAZY_FETCH"}}
            repository = f"https://github.com/{leg['repo']}.git"
            subprocess.run(["git", "-C", str(leaf), "init", "-q"], check=True, env=env)
            subprocess.run(["git", "-C", str(leaf), "remote", "add", "origin", repository], check=True, env=env)
            subprocess.run(["git", "-C", str(leaf), "sparse-checkout", "set", MAP], check=True, env=env)
            subprocess.run(["git", "-C", str(leaf), "fetch", "--quiet", "--no-tags", "--depth=1",
                            "--filter=blob:none", "origin", map_head], check=True, env=env)
            subprocess.run(["git", "-C", str(leaf), "checkout", "--quiet", "--detach", map_head], check=True, env=env)
        return read_map(leaf / MAP, check)
    maps = scratch / map_head
    maps.mkdir(exist_ok=True)
    (maps / f"{check}.tsv").write_bytes(source.stdout)
    return read_map(maps, check)


def check_evidence(leg, live, rows):
    require(live.get("when") == "before_merge", "Dispatch does not list a before-merge check")
    subjects = live.get("pass_stands", {}).get("subjects", [])
    require(not live.get("ci_check") and not live.get("ci") and not any(subject.get("ci") for subject in subjects),
            "Dispatch already obtains this check from CI")
    require(leg["sha256"] == live.get("sha256") == rows[0].check_sha256, "the check SHA-256 differs from the live check or map")
    require(any(subject["basis"].get("commit") == leg["head"] and
                (subject["basis"].get("repo") or live.get("repo", "")).casefold() == leg["repo"].casefold()
                for subject in subjects), "the tested commit is not a deciding Dispatch head in this repository")
    expected = Counter((row.role, phase, row.fault_id, row.target, name)
                       for row, phase, names in case_plan(rows) for name in names)
    observed = Counter(case_key(case) for case in leg["cases"])
    require(observed == expected, f"the map expects {expected.total()} cases but the job lists {observed.total()} with different names or counts")
    expected_faults = {(row.role, row.fault_id, row.patch or None) for row in rows if row.role != "treatment"}
    observed_faults = {(fault["kind"], fault["id"], fault.get("patch")) for fault in leg["faults"]}
    require(expected_faults and expected_faults == observed_faults and len(expected_faults) == len(leg["faults"]),
            "the job's recorded fault IDs differ from the map")
    require(leg["commands"] and all(command.get("argv") and "exit" in command for command in leg["commands"]),
            "the job recorded no executable test commands")
    require(all(case["end"] in {"pass", "fail", "skip", "absent"} for case in leg["cases"]), "invalid case terminal status")
    if leg["outcome"] == "passed":
        require(all(case["end"] == ("fail" if case["phase"] == "fault" else "pass") for case in leg["cases"]),
                "a passing receipt has an unexpected case outcome")
        require(all(fault["applied"] and (fault["kind"] == "control_case" or fault.get("first_failing_line"))
                    for fault in leg["faults"]), "a passing receipt is missing a fault's assertion")


def stored_jobs(repo, run_id, attempt):
    statement = """SELECT job_id, argMax(name, action_rank) AS name, argMax(status, action_rank) AS status,
                          argMax(conclusion, action_rank) AS conclusion, argMax(head_sha, action_rank) AS head_sha
                   FROM events.ci_jobs_public
                   WHERE repository={repo:String} AND run_id={run:UInt64} AND run_attempt={attempt:UInt64}
                     AND workflow_name={workflow:String}
                   GROUP BY job_id"""
    try:
        result = subprocess.check_output(
            ["tq", "sql", "--format", "JSONEachRow", "--param", f"repo={repo}", "--param", f"run={run_id}",
             "--param", f"attempt={attempt}", "--param", f"workflow={WORKFLOW_NAME}", statement],
            text=True, stderr=subprocess.DEVNULL,
        )
        return [json.loads(line) for line in result.splitlines()]
    except (OSError, ValueError, subprocess.CalledProcessError):
        return []


def job_url(leg, jobs):
    repo, run_id, attempt = leg["repo"], leg["run_id"], leg["attempt"]
    key = repo, run_id, attempt
    if key not in jobs:
        jobs[key] = stored_jobs(*key)

    def completed():
        return [job for job in jobs[key] if job["name"] == leg["job"] and job["status"] == "completed"]

    matches = completed()
    if not matches and ("github", *key) not in jobs:
        path = f"repos/{repo}/actions/runs/{run_id}/attempts/{attempt}/jobs?per_page=100"
        pages = read_json("gh", "api", "--paginate", "--slurp", path)
        jobs[key] = [job | {"job_id": job["id"]} for page in pages for job in page["jobs"]]
        jobs["github", *key] = True
        matches = completed()
    require(len(matches) == 1, "GitHub has no single completed job with this proof name and attempt")
    job, = matches
    expected = {"passed": "success", "failed": "failure"}[leg["outcome"]]
    require(job["conclusion"] == expected, f"job concluded {job['conclusion']}, expected {expected}")
    if leg["event"] == "pull_request":
        require(job["head_sha"] == leg["head"], "GitHub's pull request head differs from the tested commit")
    return f"https://github.com/{repo}/actions/runs/{run_id}/job/{job['job_id']}"


def result_command(issue, leg, live, marker, url):
    commands = "\n".join(shlex.join(command["argv"]) for command in leg["commands"])
    cases = Counter(case["end"] for case in leg["cases"])
    failed = sum(case["end"] == ("pass" if case["phase"] == "fault" else "fail") for case in leg["cases"])
    observed = (f"{marker}\n{url}\n"
                f"Cases: {cases['pass']} passed, {cases['fail']} failed, {cases['skip']} skipped, "
                f"{cases['absent']} absent. {failed} had an unexpected outcome.")
    if reason := leg.get("reason"):
        observed += f"\nProof outcome: {reason}."
    faults = []
    for fault in leg["faults"]:
        if fault["kind"] == "control_case":
            note = "in-test control passed" if fault["applied"] else "in-test control did not pass"
        elif not fault["applied"]:
            note = "patch did not apply"
        else:
            note = fault.get("first_failing_line") or "patch applied; no named assertion failed"
        faults.append(f"{fault['id']}: {note.splitlines()[0][:240]}")
    return ["dispatch", "result", "--issue", issue, "--check", live.get("ref") or leg["check_id"],
            "--verdict", {"passed": "pass", "failed": "fail"}[leg["outcome"]], "--commit", leg["head"],
            "--run", commands, "--observed", observed, "--negative-control", "\n".join(faults),
            "--failed", str(failed), "--skipped", str(cases["skip"]), "--excluded", str(cases["absent"])]


def receipt_dir(args, scratch):
    source = Path(args.source)
    if source.is_dir():
        return source
    require(args.source.isdigit(), "give a GitHub Actions run ID or a receipt directory")
    repo = args.repo or read_json("gh", "repo", "view", "--json", "nameWithOwner")["nameWithOwner"]
    require(REPO.fullmatch(repo), "invalid repository name")
    run = read_json("gh", "api", f"repos/{repo}/actions/runs/{args.source}")
    require(run["path"] == WORKFLOW, "that run is not a check-proofs workflow")
    pattern = [item for check in sorted(split_list(args.checks)) for item in ("--pattern", f"check-proofs-*-{check}")]
    subprocess.run(["gh", "run", "download", args.source, "--repo", repo, *pattern,
                    "--dir", str(scratch)], check=True)
    return scratch


def record(args, scratch):
    wanted = {check_name(item) for item in split_list(args.checks)}
    require(wanted, "give at least one manually recorded check ID")
    directory = receipt_dir(args, scratch / "receipts")
    receipts = []
    for check in sorted(wanted):
        for path in sorted(directory.rglob(f"{check}.json")):
            leg = json.loads(path.read_text(encoding="utf-8"))
            require(leg["check_id"] == check, "a receipt names a check other than its file")
            receipts.append(leg)
    require(receipts, "none of the requested checks has a receipt")
    pending, jobs = {}, {}
    for leg in receipts:
        check = leg["check_id"]
        if leg.get("counts") is False or leg.get("job") == f"rows of {check}":
            print(f"{check}: rows-only proof")
            continue
        if leg["outcome"] == "absent":
            print(f"{leg['check_id']}: absent ({leg.get('reason')})")
            continue
        names = {"pull_request": f"infra-3570/{check}", "workflow_dispatch": f"manual: infra-3570/{check}"}
        require(leg["mode"] == "proof" and leg["job"] == names.get(leg["event"]), f"{check}: expected a named proof receipt")
        require(leg["outcome"] in {"passed", "failed"}, f"{check}: invalid proof outcome")
        require(REPO.fullmatch(leg["repo"]) and SHA.fullmatch(leg["head"]) and
                str(leg["run_id"]).isdigit() and str(leg["attempt"]).isdigit(), f"{check}: invalid tested commit or GitHub run")
        require(not args.source.isdigit() or str(leg["run_id"]) == args.source, f"{check}: receipt belongs to another run")
        identity = leg["repo"], leg["run_id"], check, leg["head"]
        previous = pending.get(identity)
        if previous and str(previous["attempt"]) == str(leg["attempt"]):
            require(previous == leg, f"{check}: conflicting receipts for the same attempt")
        if previous is None or int(leg["attempt"]) > int(previous["attempt"]):
            pending[identity] = leg
    if not pending:
        return 0
    checks = read_json("dispatch", "results", "--issue", args.issue, "--json")["checks"]
    status = 0
    for (repo, run_id, check, head), leg in pending.items():
        try:
            live, = [entry for entry in checks if entry["block_id"] == check]
            marker = f"Check proof run {repo}/{run_id}"
            if any(result.get("commit_sha") == head and (result.get("observed") or "").startswith(marker + "\n")
                   for result in live.get("results", [])):
                print(f"{check}: already recorded from run {run_id}")
                continue
            rows = rows_for(args, leg, scratch)
            check_evidence(leg, live, rows)
            command = result_command(args.issue, leg, live, marker, job_url(leg, jobs))
            if args.dry_run:
                print(shlex.join(command))
            else:
                subprocess.run(command, check=True)
        except (ValueError, OSError, KeyError, TypeError, subprocess.CalledProcessError) as error:
            print(f"{check}: {error}", file=sys.stderr)
            status = 1
    return status


def main():
    parser = argparse.ArgumentParser(description="Record observed check proofs for checks without ci_check.")
    parser.add_argument("source", help="GitHub Actions run ID or path to a directory of receipts")
    parser.add_argument("--issue", required=True)
    parser.add_argument("--checks", required=True, help="comma-separated check IDs")
    parser.add_argument("--repo", help="GitHub repository when downloading a run")
    parser.add_argument("--map", type=Path, help="read a local copy of the checked-in map instead of the receipt's map commit")
    parser.add_argument("--dry-run", action="store_true")
    args = parser.parse_args()
    try:
        with tempfile.TemporaryDirectory(prefix="record-check-proofs-") as directory:
            return record(args, Path(directory))
    except (ValueError, OSError, KeyError, TypeError, subprocess.CalledProcessError) as error:
        print(error, file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
