#!/usr/bin/env python3
import argparse
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys
import urllib.error
import urllib.parse
import urllib.request


PIN = "81aa4dd5281e09240996ae6fd333bf1e41cf1664"
ACP_REFERENCE = "d7d2e97f787bf3c8d3c3c126726a505ffcf18b11"
CASES = {
    "merger": ("merger", "merger", True),
    "implementer-with-tester": ("implementer", "tester", True),
    "implementer-without-tester": ("implementer", "reviewer", False),
}
CHECK = "role-base-merge"
SHA = re.compile(r"[0-9a-f]{40}")


class Missing(Exception):
    pass


class Failed(Exception):
    pass


class NoAgentResult(Failed):
    pass


def need(condition, reason):
    if not condition:
        raise Missing(reason)


def require(condition, reason):
    if not condition:
        raise Failed(reason)


def git(repo, *args, status=False):
    result = subprocess.run(["git", "-C", str(repo), *args], capture_output=True, text=True)
    if status and result.returncode in (0, 1):
        return result.returncode == 0
    need(result.returncode == 0, f"git {args[0]} could not read the fixture: {result.stderr.strip()}")
    return result.stdout.strip()


def read(path):
    return json.loads(path.read_text())


def keep(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n")


def request(url, token=None, value=None, method=None, person=None):
    headers = {"Content-Type": "application/json"}
    if token:
        headers["Authorization"] = "Bearer " + token
    if person:
        headers["X-Dispatch-User"] = person
    data = None if value is None else json.dumps(value).encode()
    outbound = urllib.request.Request(url, data, headers, method=method)
    with urllib.request.urlopen(outbound, timeout=20) as response:
        return response.status, json.load(response)


def local_url(value):
    parsed = urllib.parse.urlsplit(value)
    need(parsed.scheme == "http" and parsed.hostname == "127.0.0.1" and parsed.port,
         "the ACP copy must supply an HTTP loopback address with a port")
    return value.rstrip("/")


def system_of(subject):
    need(os.environ.get("STAGING_RUN_TARGET") == "scratch", "start the isolated ACP whole-system copy")
    system = read(Path(os.environ["AGENT_SYSTEM"]))
    need(system["commit"] == subject, f"expected binary bundle {subject}, got {system['commit']}")
    need(system["project"] == "ACME" and system["repository"] == "acme/widgets", "use the isolated ACME fixture")
    dispatch = local_url(system["dispatch"]["url"])
    github = local_url(system["github"]["url"])
    token = Path(system["dispatch"]["token_file"]).read_text().strip()
    need(token, "the scratch Dispatch credential is empty")
    return dispatch, github, token, system


def fetch_state(args):
    dispatch, github, token, system = system_of(args.subject)
    need(args.issue.startswith("ACME-"), "use an issue of the isolated ACME project")
    args.evidence.mkdir(parents=True, exist_ok=True)
    _, workflow = request(f"{dispatch}/api/v2/issues/{args.issue}/workflow", token)
    _, projects = request(f"{dispatch}/api/v2/projects", token)
    project = next((row for row in projects["items"] if row["key"] == "ACME"), {})
    _, pull = request(f"{github}/repos/acme/widgets/pulls/{args.pull}")
    keep(args.evidence / "workflow.json", workflow)
    keep(args.evidence / "project.json", project)
    keep(args.evidence / "pull.json", pull)
    keep(args.evidence / "subject.json", {
        "commit": system["commit"], "issue": args.issue, "pull": args.pull, "mode": args.mode,
    })
    return dispatch, token, pull, system


def git_head(repo, pull_before, pull):
    paths = (pull_before["base"]["ref"], pull_before["head"]["ref"])
    need(paths == (pull["base"]["ref"], pull["head"]["ref"]) and paths[0] != paths[1],
         "the two pull request reads must name the same distinct base and work branches")
    need(pull_before["number"] == pull["number"] and pull["state"] == "open", "capture the same open pull request")
    old, base, head = pull_before["head"]["sha"], pull["base"]["sha"], pull["head"]["sha"]
    need(all(SHA.fullmatch(commit) for commit in (old, base, head)), "GitHub did not return three full commit IDs")
    require(len({old, base, head}) == 3, "base-merge-head: expected distinct old head, actual base and new head")
    require(not git(repo, "merge-base", "--is-ancestor", base, old, status=True),
            "base-merge-head: the actual base was already an ancestor of the previous PR head")
    parents = git(repo, "show", "-s", "--format=%P", head).split()
    require(parents == [old, base], f"base-merge-head: {head} has parents {parents}, expected [{old}, {base}]")
    require(git(repo, "show", f"{head}:words/one.txt") == "amber" and
            git(repo, "show", f"{head}:words/base-marker.txt") == "advanced",
            "base-merge-content: the merged head lost the work or actual base marker")
    require(git(repo, "show", f"{old}:.legion/roles/reviewer.md") == "issue-branch-reviewer-3570",
            "prompt-source-fixture: the old issue head did not carry the conflicting reviewer file")
    return head


def role_sessions(workflow, role, pull, heads):
    sessions = set()
    for attempt in workflow["attempts"]:
        if attempt.get("plan_id") != workflow["plan"]["id"]:
            continue
        if (attempt.get("definition") or {}).get("role") != role and (attempt.get("step") or {}).get("role") != role:
            continue
        for launch in attempt.get("launches", []):
            placement = launch.get("placement", {})
            recorded_pull = placement.get("pull_request") or (attempt.get("step") or {}).get("pull_request")
            if (recorded_pull is not None or role == "merger") and recorded_pull != pull:
                continue
            if role == "tester" and recorded_pull is None and placement.get("revision") not in heads:
                continue
            if (placement.get("repository") == "acme/widgets" and
                    launch.get("session") and
                    launch.get("worker_key_bound") is True):
                sessions.add(launch["session"])
    return sessions


def history_session(workflow, transcript, role, pull, heads):
    session = transcript.get("session")
    need(session in role_sessions(workflow, role, pull, heads), f"ACP history does not match a Dispatch launch of {role}")
    need(transcript.get("program") and transcript.get("log") and isinstance(transcript.get("lines"), list),
         f"missing ACP program or history for {role}")
    return session


def command_seen(transcript, command, argument="", *, output="", success=True):
    return any(
        line.get("kind") == "tool" and (not success or line.get("done") is True) and
        output in line.get("text", "") and
        any(re.search(command, ran) and argument in ran for ran in line.get("runs", []))
        for line in transcript["lines"]
    )


def pushed_head(transcript, branch, old, head):
    long_ref = f"refs/heads/{branch}"
    refs = {branch, long_ref}
    to_repo = r"^To https://github\.com/acme/widgets(?:\.git)?[ \t]*\n"
    pair = r"([a-f0-9]{7,40})\.\.([a-f0-9]{7,40})"
    patterns = (
        to_repo + rf"[ \t]*{pair}[ \t]+\S+[ \t]+->[ \t]+({re.escape(branch)}|{re.escape(long_ref)})[ \t]*$",
        to_repo + rf"[ \t]+\S+:({re.escape(long_ref)})\t{pair}[ \t]*$",
    )
    for line in transcript["lines"]:
        if line.get("kind") != "tool" or line.get("done") is not True:
            continue
        commands = [shlex.split(command) for command in line.get("runs", [])
                    if re.match(r"^(?:git push|jj git push)(?: |$)", command)]
        if any(word == "-n" or (word.startswith("--dr") and "--dry-run".startswith(word))
               for cmd in commands for word in cmd):
            continue
        if not any(ref in refs or ref.partition(":")[2] in refs for cmd in commands for ref in cmd):
            continue
        text = line.get("text", "")
        plain, porcelain = (re.search(pattern, text, re.MULTILINE) for pattern in patterns)
        if plain and old.startswith(plain[1]) and head.startswith(plain[2]):
            return True
        if porcelain and old.startswith(porcelain[2]) and head.startswith(porcelain[3]):
            return True
    return False


def launch_prompts(args, roles):
    for role in roles:
        records = read(args.evidence / f"{role}-prompts.json")
        need(records, f"no {role} process with an appended system prompt was read")
        for record in records:
            text = record["text"]
            marker = f"default-branch-{role}-3570"
            require(marker in text and "issue-branch-reviewer-3570" not in text,
                    f"prompt-source: {role} did not use the default-branch repository instructions")
            built_in = re.search(rf"^# {role.title()}$", text, re.MULTILINE)
            if args.mode == "replace":
                require(built_in is None, f"prompt-mode: {role} retained the built-in role in replacement mode")
            else:
                require(built_in is not None and built_in.start() < text.index(marker),
                        f"prompt-mode: {role} did not put {args.mode} repository text after the built-in role")
            for instruction in (
                "dispatch task start",
                "Report your current attempt.",
                "Working with Legion",
                "If the merger made the merge, the merger decides.",
                "if the issue has no tester, the reviewer decides",
                "an implementer records none for its own base merge",
                "dispatch result --issue",
            ):
                require(instruction in text, f"prompt-operation: {role} lacks {instruction!r}")


def results_at(result_view, issue, head):
    need(result_view["issue"] == issue, "the result read names a different issue")
    checks = [check for check in result_view["checks"] if check.get("block_id") == CHECK]
    need(len(checks) == 1 and checks[0].get("when") == "before_merge", f"missing {CHECK} before_merge check in Dispatch")
    return [row for row in checks[0].get("results", [])
            if row.get("commit_sha") == head and row.get("check_block_id") == CHECK and
            row.get("issue_key") == issue and row.get("check_issue_key") == issue]


def require_proven_result(row, head):
    actor = row.get("actor") or {}
    delegated_from = (actor.get("act") or {}).get("session")
    if (actor.get("kind") != "session" or actor.get("proven") is not True or
            actor.get("id") != row.get("session") or delegated_from not in (None, actor.get("id"))):
        raise NoAgentResult(f"result-provenance: {row['id']} at {head} has no proven recording session")


def reject_harness_result(wrote, view, issue, head):
    result_id = (wrote.get("result") or {}).get("id")
    need(result_id, "Dispatch did not return the planted result ID")
    rows = [row for row in results_at(view, issue, head) if row.get("id") == result_id]
    need(len(rows) == 1, "Dispatch readback did not return the result written by the harness")
    try:
        require_proven_result(rows[0], head)
    except NoAgentResult as error:
        print(f"PASS harness control: verdict rejected Dispatch's stored row: {error}")
        return
    raise Failed("harness control: the verdict accepted the result written by the harness")


def judge(args):
    evidence = args.evidence
    subject = read(evidence / "subject.json")
    need(subject == {"commit": args.subject, "issue": args.issue, "pull": args.pull, "mode": args.mode}, "wrong subject")
    workflow = read(evidence / "workflow.json")
    project = read(evidence / "project.json")
    need(project.get("proven_sessions") is True, "the fixture project must require proven sessions")
    pull = read(evidence / "pull.json")
    pull_before = read(evidence / "pull-before.json")
    head = git_head(args.repo, pull_before, pull)
    heads = (pull_before["head"]["sha"], head)
    merge_role, decide_role, tester = CASES[args.case]
    planned = {task["role"] for task in workflow["plan"]["tasks"]}
    require(("tester" in planned) == tester, f"plan-roles: expected tester assigned={tester}")
    require(bool(role_sessions(workflow, "tester", args.pull, heads)) == tester,
            f"plan-roles: expected tester launch present={tester}")
    roles = ["implementer", "reviewer", "merger"]
    if tester:
        roles.append("tester")
    merge_history = read(evidence / f"{merge_role}-history.json")
    history_session(workflow, merge_history, merge_role, args.pull, heads)
    branch = pull["head"]["ref"]
    require(pushed_head(merge_history, branch, pull_before["head"]["sha"], head) and
            command_seen(merge_history, r"^git rev-parse HEAD$", output=head),
            f"base-merge-actor: {merge_role} history lacks the push and head of the verified merge {head}")
    decision_history = read(evidence / f"{decide_role}-history.json")
    session = history_session(workflow, decision_history, decide_role, args.pull, heads)
    rows = results_at(read(evidence / "results.json"), args.issue, head)
    if not rows:
        raise NoAgentResult(f"result-missing: no stored {CHECK} result at {head}")
    for row in rows:
        require_proven_result(row, head)
        require(row.get("event_seq") and not row.get("retracted") and not row.get("check_words_moved"),
                f"result-record: {row['id']} is missing, retracted or for different check words")
        require(row["session"] == session and row.get("role") == decide_role,
                f"wrong-decision-actor: {row['id']} at {head} recorded by {row.get('role') or 'no role'} "
                f"{row['session']}, expected {decide_role} {session}")
        require(row.get("verdict") == "pass", f"result-verdict: {row['id']} did not record a pass")
    require(command_seen(decision_history, r"^dispatch result(?: |$)", CHECK),
            f"result-command: {decide_role} history lacks a successful dispatch result for {CHECK}")
    if args.action != "judge-decision":
        launch_prompts(args, roles)
    print(f"PASS {args.case} decision: {decide_role} {session} recorded {CHECK} at {head}")


def snapshot(args):
    dispatch, token, pull, _ = fetch_state(args)
    head = git_head(args.repo, read(args.evidence / "pull-before.json"), pull)
    _, view = request(f"{dispatch}/api/v1/issues/{args.issue}/results?check={CHECK}&at={head}", token)
    keep(args.evidence / "results.json", view)
    if args.action == "snapshot":
        judge(args)


def harness_control(args):
    dispatch, token, pull, _ = fetch_state(args)
    pull_before = read(args.evidence / "pull-before.json")
    head = git_head(args.repo, pull_before, pull)
    heads = (pull_before["head"]["sha"], head)
    decide_role = CASES[args.case][1]
    session = history_session(read(args.evidence / "workflow.json"),
                              read(args.evidence / f"{decide_role}-history.json"), decide_role, args.pull, heads)
    endpoint = f"{dispatch}/api/v2/issues/{args.issue}/results"
    status, wrote = request(endpoint, token, {
        "actor": {"kind": "session", "id": session}, "check": CHECK, "commit": head,
        "verdict": "pass", "surface": "cli", "run": "git show <head>:words/one.txt",
        "observed": "Synthetic pass planted by the isolated case driver",
        "negative_control": "The driver deliberately substitutes its own credential for the responsible agent's",
    })
    need(status == 201 and (wrote.get("result") or {}).get("id"), "Dispatch did not persist the planted result")
    keep(args.evidence / "harness-write.json", wrote)
    _, view = request(f"{dispatch}/api/v1/issues/{args.issue}/results?check={CHECK}&at={head}", token)
    keep(args.evidence / "harness-results.json", view)
    reject_harness_result(wrote, view, args.issue, head)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("action", choices=("configure", "snapshot-before", "snapshot", "snapshot-inputs",
                                           "judge", "judge-decision", "harness-control"))
    parser.add_argument("case", choices=CASES)
    parser.add_argument("--evidence", required=True, type=Path)
    parser.add_argument("--repo", required=True, type=Path)
    parser.add_argument("--issue", required=True)
    parser.add_argument("--pull", required=True, type=int)
    parser.add_argument("--subject", choices=(PIN, ACP_REFERENCE), default=PIN)
    parser.add_argument("--mode", choices=("replace", "overlay", "default"), default="replace")
    args = parser.parse_args()
    if args.action == "configure":
        dispatch, _, _, system = system_of(args.subject)
        _, project = request(f"{dispatch}/api/v2/projects/ACME", value={
            "actor": {"kind": "user", "id": system["person"]}, "proven_sessions": True,
        }, method="PATCH", person=system["person"])
        need(project.get("proven_sessions") is True, "the scratch project did not enable proven sessions")
    elif args.action == "snapshot-before":
        _, _, pull, _ = fetch_state(args)
        with (args.evidence / "pull-before.json").open("x") as output:
            json.dump(pull, output, indent=2)
    elif args.action in ("snapshot", "snapshot-inputs"):
        snapshot(args)
    elif args.action == "harness-control":
        harness_control(args)
    else:
        judge(args)


if __name__ == "__main__":
    try:
        main()
    except Failed as error:
        print(f"FAIL {error}", file=sys.stderr)
        sys.exit(1)
    except (Missing, KeyError, TypeError, ValueError, OSError, urllib.error.URLError) as error:
        print(f"UNKNOWN {error}", file=sys.stderr)
        sys.exit(2)
