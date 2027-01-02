ISSUE = "SNFIXTURE1-1"
HEAD = "a" * 40
MERGE = "b" * 40
CHECK = "gate"
ACCEPTED = "2000-01-01T00:00:01Z"
OBSERVED = "2000-01-01T00:00:02Z"
DELIVERED = "2000-01-01T00:00:03Z"
PLANNED = "2000-01-01T00:00:04Z"


def run(role, verdict="pass", summary="finished"):
    return {
        "id": role,
        "definition": {"role": role, "id": role},
        "started_at": OBSERVED,
        "launches": [{"number": 1, "session": f"session-{role}", "ended_at": DELIVERED}],
        "report": {
            "id": f"receipt-{role}", "issue": ISSUE, "run": role, "launch": 1,
            "session": f"session-{role}", "status": "applied", "commit": HEAD,
            "verdict": verdict, "summary": summary, "received_at": DELIVERED,
        },
    }


def records(case):
    role = "retro" if case == "retro" else "merger"
    marker = "unexpected-health-label"
    defect = {"attempt": role, "receipt": f"receipt-{role}"}
    work = run("work")
    work["definition"]["role"] = "implementer"
    acceptance = run("acceptance")
    acceptance["report"]["received_at"] = ACCEPTED
    finished = run(role, summary=f"Found {marker} for the next change.")
    workflow = {
        "issue": ISSUE,
        "attempts": [work, acceptance, finished],
        "failure_rounds": [],
        "defects": [defect],
        "ci_failures": [],
        "plan": {"tasks": []},
        "checks": [{"current": True, "head": HEAD, "checks": [{"id": "fixture-gate", "state": "yes"}]}],
        "pull_requests": [{"number": 1, "head": HEAD, "protected": False, "state": "open"}],
    }
    github = {"number": 1, "head": {"sha": HEAD}, "base": {"ref": "main"}, "merged": False}
    rules = [{"type": "required_status_checks", "parameters": {"required_status_checks": [{"context": CHECK, "integration_id": 15368}]}}]
    decision = {"reviewDecision": "APPROVED", "headRefOid": HEAD}
    check_runs = {"check_runs": [{"name": CHECK, "head_sha": HEAD, "status": "completed", "conclusion": "success", "app": {"id": 15368}}]}
    evidence = {
        "workflow.json": workflow,
        "comments.json": [],
        "events.json": [],
        "prs.json": [github],
        "default-branch-rules.json": rules,
        "pr-1-decision.json": decision,
        "pr-1-checks.json": check_runs,
        f"role-turns/session-{role}.prompt.json": [{"message": {"role": "user", "content": f"Task report identity: {role} at {HEAD}"}}],
    }
    if case == "review-wait":
        rules.append({"type": "pull_request", "parameters": {"required_approving_review_count": 1}})
        decision["reviewDecision"] = "REVIEW_REQUIRED"
        finished.pop("report")
        finished["launches"][0].pop("ended_at")
        workflow["defects"] = []
        evidence["comments.json"] = [{"id": "comment-1", "issue_key": ISSUE, "body": f"Recorded defect: {marker}",
                                      "author": {"kind": "session", "id": "session-merger"}}]
    elif case == "required-check-refusal":
        marker = "unrelated-help-label"
        workflow["defects"] = []
        workflow["attempts"][-1] = run(role, "fail", f"Required {CHECK} failed and {marker} is a separate defect.")
        check_runs["check_runs"][0]["conclusion"] = "failure"
        workflow["checks"][0]["checks"][0]["state"] = "no"
        workflow["attempts"].append({"id": "returned", "previous_attempt": "work", "fix_check": "fixture-gate", "findings": [f"receipt-{role}"]})
        workflow["failure_rounds"] = [{"id": "round", "failed": ["work"], "reports": [f"receipt-{role}"]}]
        workflow["ci_failures"] = [{"head": HEAD, "check": "fixture-gate", "source": "work", "fix": "returned", "round": "round"}]
    else:
        github.update(merged=True, merge_commit_sha=MERGE, merged_at=DELIVERED)
        workflow["pull_requests"][0].update(protected=True, merge=MERGE, state="merged")
        workflow["plan"]["tasks"] = [{"id": "repair", "role": "implementer", "fixes_defect": defect["receipt"], "text": f"Fix {marker}"}]
        evidence["events.json"] = [
            {"seq": 21, "type": "pull_request.finalized", "created_at": DELIVERED,
             "payload": {"number": 1, "head": HEAD, "merge": MERGE, "protected": True}},
        ]
        evidence["claims.json"] = {"claims": [{"issue": ISSUE, "role": "architect", "session": "session-architect"}]}
        evidence["selected-plan.json"] = {"created_at": PLANNED, "authors": [{"kind": "session", "id": "session-architect"}]}
    return evidence


def controls():
    for name, case, expected in [
        ("suppress-defect-write", "retro", "same-issue-defect"),
        ("return-retro", "retro", "retro-no-return"),
        ("return-merger-defect-alone", "passing-merger", "merger-no-return"),
        ("omit-distinct-defect", "required-check-refusal", "return-report-names-distinct-defect"),
        ("double-record-distinct-defect", "required-check-refusal", "returned-defect-not-next-change"),
    ]:
        cut = records(case)
        source = cut["workflow.json"]
        if name == "suppress-defect-write":
            source["defects"] = []
        elif name in {"return-retro", "return-merger-defect-alone"}:
            source["attempts"].append({"id": "returned", "previous_attempt": "work"})
        elif name == "omit-distinct-defect":
            source["attempts"][2]["report"]["summary"] = f"Required {CHECK} failed."
        elif name == "double-record-distinct-defect":
            source["defects"] = [{"attempt": "merger", "receipt": "receipt-merger"}]
        yield name, case, expected, cut
