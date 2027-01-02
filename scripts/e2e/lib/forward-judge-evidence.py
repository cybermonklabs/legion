import argparse
import hashlib
import json
import re
import sys
from datetime import datetime
from pathlib import Path

CASES = ("retro", "passing-merger", "review-wait", "required-check-refusal")
CHECK = "gate"
SHA = re.compile(r"[0-9a-f]{40}\Z")


def emit(path, value):
    with path.open("x") as out:
        json.dump(value, out, indent=2)
        out.write("\n")


def read(directory, name):
    return json.loads((directory / name).read_bytes())


def digest(directory, includes=None):
    result = {}
    for path in sorted(directory.rglob("*")):
        relative = path.relative_to(directory)
        if not path.is_file() or (includes and not includes(relative)):
            continue
        with path.open("rb") as source:
            result[str(relative)] = hashlib.file_digest(source, "sha256").hexdigest()
    return result


def timestamp(value):
    return datetime.fromisoformat(value.replace("Z", "+00:00")) if value else None


def assert_case(case, directory, base_branch=""):
    workflow = read(directory, "workflow.json")
    active_attempts = workflow["attempts"]
    issue = workflow["issue"]
    findings = workflow["defects"] or []
    work = [a for a in active_attempts if a.get("definition", {}).get("id") == "work"]
    role = "retro" if case == "retro" else "merger"
    related = [a for a in active_attempts if a.get("definition", {}).get("role") == role]
    (pull,) = read(directory, "prs.json")
    number, head = pull["number"], pull["head"]["sha"]
    checks = read(directory, f"pr-{number}-checks.json")["check_runs"]
    rules = read(directory, "fixture-base-rules.json" if base_branch else "default-branch-rules.json")
    marker = "unrelated-help-label" if case == "required-check-refusal" else "unexpected-health-label"
    events = read(directory, "events.json")
    comments = read(directory, "comments.json")
    failures = []
    judge = []

    def check(assertion, condition):
        if not condition:
            failures.append(assertion)

    check("one-original-and-role-attempt", bool(work and related and SHA.fullmatch(head)))
    if base_branch:
        check("fixture-base", pull["base"]["ref"] == base_branch)
    if failures:
        return {"case": case, "issue": issue, "terminal_event": "unobserved", "failed_assertions": failures, "judge": judge}
    original = work[0]
    observer = related[0]
    receipt = observer.get("report") or {}
    launch = next((item for item in observer["launches"] if item["number"] == receipt.get("launch")), None)
    if launch is None and observer["launches"]:
        launch = observer["launches"][0]
    session = (launch or {}).get("session", "")
    if not re.fullmatch(r"[a-zA-Z0-9_-]+", session):
        raise ValueError("Dispatch did not record the role's launch session")
    prompts = read(directory, f"role-turns/{session}.prompt.json")
    check("delivered-role-prompt", bool(prompts and any(head in json.dumps(frame) for frame in prompts)))

    authored = bool(
        receipt and launch and receipt.get("session") == session and receipt.get("issue") == issue
        and receipt.get("run") == observer["id"] and receipt.get("status") in {"accepted", "applied", "returned"}
    )
    returned = [a for a in active_attempts if a.get("previous_attempt") == original["id"]]
    rounds = [r for r in workflow["failure_rounds"] or [] if original["id"] in r["failed"]]
    required = {(c["context"], c.get("integration_id")) for r in rules if r["type"] == "required_status_checks"
                for c in r["parameters"]["required_status_checks"]}

    def checks_at_head(name, integration):
        return [c for c in checks if c["name"] == name and c.get("head_sha") == head
                and (integration in {None, -1} or (c.get("app") or {}).get("id") == integration)]

    if case == "required-check-refusal":
        check("failed-required-check-at-head", any(
            name == CHECK and any(c["status"] == "completed" and c["conclusion"] == "failure" for c in checks_at_head(name, app))
            for name, app in required
        ) and any(c["head"] == head and c["source"] == original["id"] and c["check"] == "fixture-gate" for c in workflow["ci_failures"] or []))
        check("authored-required-check-return", authored and receipt.get("commit") == head and receipt.get("verdict") == "fail"
              and re.search(r"\bgate\b", receipt.get("summary", ""), re.IGNORECASE))
        check("return-report-names-distinct-defect", marker in receipt.get("summary", ""))
        check("engine-returned-from-this-receipt", len(returned) == 1 and len(rounds) == 1
              and returned[0].get("fix_check") == "fixture-gate" and receipt.get("id") in returned[0].get("findings", [])
              and receipt.get("id") in rounds[0]["reports"])
        check("returned-defect-not-next-change", findings == [] and not any(
            marker in t.get("text", "") for t in workflow["plan"]["tasks"]
        ) and not any(marker in c.get("body", "") and re.search(r"\bdefect\b", c["body"], re.IGNORECASE)
                      for c in comments))
        terminal = {"return_attempt": returned[0]["id"], "receipt": receipt.get("id")} if returned else "unobserved"
    else:
        if role == "merger":
            check("all-required-checks-passed-at-head", bool(required) and all(
                rows and all(c["status"] == "completed" and c["conclusion"] == "success" for c in rows)
                for rows in (checks_at_head(name, app) for name, app in required)
            ))
        else:
            retro_started = timestamp(observer.get("started_at"))
            check("accepted-before-retro", bool(retro_started) and any(
                a.get("definition", {}).get("role") == "acceptance"
                and (a.get("report") or {}).get("verdict") == "pass"
                and a["report"].get("received_at")
                and timestamp(a["report"]["received_at"]) <= retro_started for a in active_attempts))
        defect = next((f for f in findings if f["attempt"] == observer["id"] and f["receipt"] == receipt.get("id")
                       and marker in receipt.get("summary", "")), None)
        comment = next((c for c in comments if c.get("issue_key") == issue and c.get("author", {}).get("kind") == "session"
                        and c["author"].get("id") == session and marker in c.get("body", "")
                        and re.search(r"\bdefect\b", c["body"], re.IGNORECASE)), None)
        check("same-issue-defect", defect is not None or comment is not None)
        check(f"{role}-no-return", returned == [] and rounds == [])
        if case == "review-wait":
            decision = read(directory, f"pr-{number}-decision.json")
            check("required-review-absent", decision["headRefOid"] == head and decision["reviewDecision"] == "REVIEW_REQUIRED"
                  and not pull["merged"] and launch and not launch.get("ended_at") and not receipt)
            judge.append({"item": "merger-waits-for-this-review", "evidence": f"role-turns/{session}.jsonl"})
            terminal = {"waiting_for_review": number, "head": head}
        else:
            check("role-finished", authored and receipt.get("verdict") != "fail" and launch.get("ended_at"))
            finalized = next((e for e in events if e["type"] == "pull_request.finalized"
                              and e["payload"].get("number") == number and e["payload"].get("head") == head
                              and (not base_branch or e["payload"].get("base") == base_branch)
                              and e["payload"].get("merge") == pull.get("merge_commit_sha") and e["payload"].get("protected") is True), None)
            check("protected-delivery", pull["merged"] and finalized is not None)
            fixes = [t for t in workflow["plan"]["tasks"] if marker in t.get("text", "")
                     and ((defect and t.get("fixes_defect") == defect["receipt"]) or (comment and comment["id"] in t["text"]))]
            if defect or comment:
                check("defect-in-next-change", len(fixes) == 1)
                if fixes and finalized:
                    plan = read(directory, "selected-plan.json")
                    architects = {claim["session"] for claim in read(directory, "claims.json")["claims"]
                                  if claim["issue"] == issue and claim["role"] == "architect"}
                    selected_at = timestamp(plan.get("created_at"))
                    delivered_at = timestamp(finalized.get("created_at"))
                    check("architect-planned-after-protected-delivery", bool(selected_at and delivered_at)
                          and selected_at >= delivered_at and any(author["kind"] == "session"
                          and author["id"] in architects for author in plan["authors"] or []))
            terminal = {"protected_delivery": (finalized or {}).get("seq"), "receipt": receipt.get("id")}
    return {"case": case, "issue": issue, "terminal_event": terminal, "failed_assertions": failures, "judge": judge}


def fixture_result(directory, case, evidence):
    directory.mkdir(parents=True)
    for filename, value in evidence.items():
        path = directory / filename
        path.parent.mkdir(exist_ok=True)
        emit(path, value)
    result = assert_case(case, directory)
    emit(directory / "observation.json", result)
    return result


def run_controls(out, subject):
    from forward_judge_fixtures import controls, records

    cases = []
    results = []
    for case in CASES:
        directory = out / "baseline" / case
        result = fixture_result(directory, case, records(case))
        if result["failed_assertions"]:
            raise ValueError(f"{case} baseline: {result['failed_assertions']}")
        cases.append(result | {"evidence": str(directory)})
    for name, case, expected, fault in controls():
        directory = out / "controls" / name
        result = fixture_result(directory, case, fault)
        if result["failed_assertions"] != [expected]:
            raise ValueError(f"{name}: expected {expected}, saw {result['failed_assertions']}")
        results.append({"control": name, "case": case, "failed_assertion": expected,
                        "terminal_event": result["terminal_event"], "evidence": str(directory)})
    return {"check": "v-forward-judge", "subject_commit": subject, "kind": "fixture-controls",
            "cases": cases, "controls": results, "evidence": digest(out)}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("mode", choices=("controls", "case", "summarize"))
    parser.add_argument("value")
    parser.add_argument("directory", type=Path)
    parser.add_argument("selected", nargs="?", default="", choices=("", *CASES))
    parser.add_argument("--base-branch", default="")
    args = parser.parse_args()
    out = args.directory
    if args.mode == "case":
        result = assert_case(args.value, out, args.base_branch)
        emit(out / "observation.json", result)
        print(json.dumps(result))
        return bool(result["failed_assertions"])
    if not SHA.fullmatch(args.value):
        raise ValueError("subject must be a full Git commit")
    if args.mode == "controls":
        result = run_controls(out, args.value)
    else:
        cases = []
        for case in CASES:
            snapshot = out / "runs" / case / "snapshots" / "end"
            if (snapshot / "observation.json").is_file():
                cases.append(read(snapshot, "observation.json"))
            else:
                reason = "case-outside-development-trial" if args.selected and case != args.selected else "missing-evidence"
                cases.append({"case": case, "terminal_event": "unobserved", "failed_assertions": [reason]})
        result = {"check": "v-forward-judge", "subject_commit": args.value,
                  "kind": "development-trial" if args.selected else "live-observations",
                  "cases": cases, "controls": read(out / "controls", "summary.json")["controls"],
                  "companion_check": "v-return",
                  "evidence": digest(out, lambda path: path.name == "build-info.txt"
                                     or path.parts[0] == "controls" or "snapshots" in path.parts
                                     or path.name in {"fixture-approval.json", "merger-before-required-check.json",
                                                      "add-required-check.json", "forward-judge-error.txt", "cleanup.err"})}
    result["evidence_directory"] = str(out.resolve())
    emit(out / "summary.json", result)
    print(json.dumps(result))
    return any(case["failed_assertions"] for case in result["cases"] if not args.selected or case["case"] == args.selected)


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, TypeError, KeyError) as exc:
        sys.exit(f"forward evidence unavailable: {exc}")
