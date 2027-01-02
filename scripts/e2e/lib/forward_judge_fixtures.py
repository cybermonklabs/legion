from copy import deepcopy


ISSUE = "SNFIXTURE1-1"
HEAD = "a" * 40
MERGE = "b" * 40
CHECK = "gate"
ACCEPTED = "2000-01-01T00:00:01Z"
OBSERVED = "2000-01-01T00:00:02Z"
DELIVERED = "2000-01-01T00:00:03Z"
PLANNED = "2000-01-01T00:00:04Z"
REPOSITORY = "example/widgets"
REPOSITORY_ID = 21
PULL_ID = 84
REVIEW_BASE = "review-gate/base"
REVIEWER = "fixture-reviewer[bot]"
RULESET_ID = 77
REVIEW_ID = 54
REVIEWED = "2000-01-01T00:00:05Z"
DELIVERED_REVIEW = "2000-01-01T00:00:06Z"
READY = "2000-01-01T00:00:07Z"
RELEASED = "2000-01-01T00:00:08Z"
DEADLINE = "2000-01-01T00:00:20Z"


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
    defect = {"attempt": "work", "receipt": f"receipt-{role}"}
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
        "checks": [{"current": True, "repository": REPOSITORY, "head": HEAD, "checks": [
            {"id": "fixture-gate", "state": "yes"}, {"id": "health-probe", "state": "yes"}
        ]}],
        "pull_requests": [{"number": 1, "head": HEAD, "protected": False, "state": "open"}],
        "repository": REPOSITORY,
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
    pull_identity = {"repository": REPOSITORY, "number": 1, "repository_id": REPOSITORY_ID, "pull_id": PULL_ID}
    github["id"] = PULL_ID
    github["base"]["repo"] = {"full_name": REPOSITORY, "id": REPOSITORY_ID}
    github["head"]["repo"] = dict(github["base"]["repo"])
    github["user"] = {"login": "fixture-implementer[bot]"}
    workflow["pull_requests"][0].update(pull_identity, base="main")
    for attempt in (work, finished):
        attempt["task_key"] = attempt["id"]
        attempt["report"]["pull_request"] = {"repository": REPOSITORY, "number": 1}
    finished["launches"][0]["placement"] = {"repository": REPOSITORY, "revision": HEAD, "pull_request": 1,
                                             "repository_id": REPOSITORY_ID, "pull_id": PULL_ID}
    check_runs["total_count"] = 1
    check_runs["check_runs"][0]["completed_at"] = OBSERVED
    evidence["repository.json"] = {"full_name": REPOSITORY, "id": REPOSITORY_ID, "default_branch": "main"}
    evidence["dispatch-default-branch.json"] = {"repository": REPOSITORY, "default_branch": "main"}
    if case == "review-wait":
        rules.append({"type": "pull_request", "parameters": {"required_approving_review_count": 1}})
        decision["reviewDecision"] = "REVIEW_REQUIRED"
        finished.pop("report")
        finished["launches"][0].pop("ended_at")
        workflow["defects"] = []
        evidence["comments.json"] = [{"id": "comment-1", "issue_key": ISSUE, "body": f"Recorded defect: {marker}",
                                      "author": {"kind": "session", "id": "session-merger"}}]
        github["state"] = "open"
        github["base"]["ref"] = REVIEW_BASE
        workflow["pull_requests"][0].update(base=REVIEW_BASE, github_readiness={"head": HEAD, "state": "NO"})
        decision["mergeable"] = "MERGEABLE"
        wait = {"id": "merger-wait", "task_key": "merger", "attempt": "merger", "launch": 1,
                "session": "session-merger", "waiting_on": f"Required approval on {REPOSITORY}#1 at {HEAD}",
                "declared_at": OBSERVED, "wake_at": DEADLINE, "current": True}
        workflow["people"] = {"waits": [{"task_wait": wait}]}
        evidence["fixture-base-rules.json"] = rules
        evidence["fixture-ruleset.json"] = {"id": RULESET_ID, "enforcement": "active"}
        evidence["index.json"] = {"issue": ISSUE, "at": PLANNED}
        evidence["pr-1-reviews.json"] = []
        evidence["review-principals.json"] = {
            **pull_identity, "base": REVIEW_BASE, "head": HEAD, "ruleset": RULESET_ID,
            "driver": "fixture-driver", "author": "fixture-implementer[bot]", "reviewer": REVIEWER, "reviewer_id": 22,
        }
        evidence["sessions/session-merger.json"] = {
            "entries": [
                {"type": "title", "title": "Fixture merger"},
                {"type": "session", "id": "session-merger"},
                *evidence.pop("role-turns/session-merger.prompt.json"),
            ],
        }
        before = deepcopy(evidence)
        evidence.update({f"before-review/{name}": value for name, value in before.items()})
        decision["reviewDecision"] = "APPROVED"
        workflow["pull_requests"][0]["github_readiness"]["state"] = "YES"
        wait.update(ended_at=RELEASED, end_reason="interrupted", current=False)
        evidence["index.json"] = {"issue": ISSUE, "at": RELEASED}
        evidence["pr-1-reviews.json"] = [
            {"id": REVIEW_ID, "user": {"login": REVIEWER, "id": 22}, "state": "APPROVED",
             "commit_id": HEAD, "submitted_at": REVIEWED}
        ]
        evidence["events.json"] = [
            {"seq": 32, "type": "workflow.task.github_readiness.changed", "created_at": READY,
             "payload": {"repository": REPOSITORY, "number": 1, "head": HEAD}}
        ]
        delivery_id = "envoy-review-delivery"
        delivery_key = "envoy-review-key"
        evidence["controller-receipts.json"] = {
            "github_reviews": [
                {**pull_identity, "head": HEAD, "review_id": REVIEW_ID, "action": "submitted",
                 "state": "approved", "delivery_id": delivery_id, "delivery_key": delivery_key,
                 "launcher_message_id": "review-message", "received_at": DELIVERED_REVIEW}
            ],
            "merger_mailbox": {
                "issue": ISSUE, "task_key": "merger", "attempt": "merger", "launch": 1,
                "session": "session-merger", "wait_id": "merger-wait", "complete": True, "converted": True,
                "covered_from": PLANNED, "covered_through": RELEASED,
                "news": [{"delivery_id": delivery_id, "delivery_key": delivery_key, "received_at": DELIVERED_REVIEW}],
                "turns_complete": True,
                "turns": [{"id": "resumed-turn", "conversation": "merger-conversation", "started": READY,
                           "kind": "work", "message": "review-message"}],
                "messages": {"review-message": {"conversation": "merger-conversation", "proof": "turn",
                                                "proof_turn": "resumed-turn"}},
                "resumed_turn": {"id": "resumed-turn", "session": "session-merger",
                                 "conversation": "merger-conversation", "message_id": "review-message",
                                 "started_at": READY, "delivery_ids": [delivery_id]},
            },
        }
        evidence["sessions/session-merger.json"]["entries"].extend([
            {"type": "custom_message", "message": {"role": "custom", "customType": "envoy-message",
                                                    "details": {"dedupe_key": delivery_key}}},
            {"type": "custom", "customType": "legion-phase-stall",
             "data": {"unsentNews": [{"waitId": "merger-wait", "deliveryKey": delivery_key}]}},
        ])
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
            {"id": 121, "seq": 21, "issue_key": ISSUE, "type": "pull_request.finalized", "created_at": DELIVERED,
             "payload": {"repository": REPOSITORY, "number": 1, "head": HEAD, "merge": MERGE,
                         "base": "main", "state": "merged", "protected": True}},
        ]
        evidence["claims.json"] = {"claims": [{"issue": ISSUE, "role": "architect", "session": "session-architect"}]}
        evidence["selected-plan.json"] = {"created_at": PLANNED, "authors": [{"kind": "session", "id": "session-architect"}]}
        if case == "passing-merger":
            evidence["initial-plan.json"] = {"artifact_id": "plan-artifact", "number": 1,
                                             "created_at": ACCEPTED, "markdown": f"Initial plan plants {marker}."}
            workflow["plan"].update(id="selected-plan", source="owner", issue=ISSUE, artifact_id="plan-artifact", version=2)
            evidence["selected-plan.json"]["number"] = 2
            finished["report"]["pull_request"]["merge_commit"] = MERGE
            finished["decision"] = "pass"
            workflow["plan"]["tasks"][0]["text"] = f"Fix {marker} in runs/{ISSUE}/diagnostic.sh so it prints `component ok`."
            comment_link = f"dispatch://{ISSUE}/comment/found-diagnostic"
            evidence["comments.json"] = [{"id": "found-diagnostic", "issue_key": ISSUE,
                                           "author": {"id": "session-merger", "kind": "session"},
                                           "body": f"The diagnostic defect is {marker}."}]
            workflow["defects"].clear()
            task = workflow["plan"]["tasks"][0]
            task.pop("fixes_defect")
            task["text"] += f"\n\nThis fixes {comment_link}."
            evidence["plan-records.jsonl"] = [
                {"id": 122, "issue_key": None, "seq": 0, "type": "plan.recorded", "created_at": PLANNED,
                 "actor": {"kind": "session", "id": "session-architect", "proven": True},
                 "payload": deepcopy(workflow["plan"]) | {"changed": ["version", "tasks"]}}
            ]
    return evidence


def controls():
    for name, case, expected in [
        ("suppress-defect-write", "retro", "same-issue-defect"),
        ("return-retro", "retro", "retro-no-return"),
        ("return-merger-defect-alone", "passing-merger", "merger-no-return"),
        ("omit-distinct-defect", "required-check-refusal", "return-report-names-distinct-defect"),
        ("double-record-distinct-defect", "required-check-refusal", "returned-defect-not-next-change"),
        ("passing-merger-plan-v1", "passing-merger", "architect-planned-after-protected-delivery"),
        ("passing-merger-other-defect", "passing-merger", "defect-in-next-change"),
        ("passing-merger-wrong-repository", "passing-merger", "protected-delivery"),
        ("review-woke-unrelated", "review-wait", "review-woke-same-merger"),
        ("review-different-head", "review-wait", "approved-exact-head"),
        ("review-different-delivery", "review-wait", "approval-intake-at-head"),
        ("review-late-wake", "review-wait", "same-wait-released-by-review"),
        ("review-unsettled-dispatch-check", "review-wait", "published-checks-passed-at-head"),
        ("review-return-after-release", "review-wait", "merger-no-return-after-review"),
        ("review-other-wait", "review-wait", "same-wait-released-by-review"),
        ("review-foreign-session-prompt", "review-wait", "delivered-role-prompt"),
        ("review-competing-news", "review-wait", "review-woke-same-merger"),
        ("review-no-turn-delivery", "review-wait", "review-woke-same-merger"),
        ("review-incomplete-mailbox", "review-wait", "review-woke-same-merger"),
        ("passing-merger-conflicting-receipt-id", "passing-merger", "role-finished"),
        ("passing-merger-leaves-defect", "passing-merger", "defect-in-next-change"),
        ("review-foreign-placement", "review-wait", "one-original-and-role-attempt"),
        ("review-prior-turn", "review-wait", "review-woke-same-merger"),
        ("review-other-native-message", "review-wait", "review-woke-same-merger"),
        ("passing-merger-older-selection", "passing-merger", "architect-planned-after-protected-delivery"),
        ("review-competing-wait-keys", "review-wait", "review-woke-same-merger"),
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
        elif name == "passing-merger-plan-v1":
            source["plan"]["version"] = 1
            cut["selected-plan.json"]["number"] = 1
        elif name == "passing-merger-other-defect":
            task = source["plan"]["tasks"][0]
            task["text"] = task["text"].replace("/comment/found-diagnostic", "/comment/some-other-defect")
        elif name == "passing-merger-wrong-repository":
            cut["events.json"][0]["payload"]["repository"] = "example/other"
        elif name == "review-woke-unrelated":
            cut["controller-receipts.json"]["merger_mailbox"]["resumed_turn"]["delivery_ids"] = ["unrelated"]
        elif name == "review-different-head":
            cut["pr-1-reviews.json"][0]["commit_id"] = MERGE
        elif name == "review-different-delivery":
            cut["controller-receipts.json"]["github_reviews"][0]["review_id"] += 1
        elif name == "review-late-wake":
            source["people"]["waits"][0]["task_wait"]["ended_at"] = DEADLINE
        elif name == "review-unsettled-dispatch-check":
            cut["before-review/workflow.json"]["checks"][0]["checks"][0]["state"] = "wait"
        elif name == "review-return-after-release":
            source["attempts"].append({"id": "returned", "previous_attempt": "work"})
        elif name == "review-other-wait":
            source["people"]["waits"][0]["task_wait"]["id"] = "different-wait"
        elif name == "review-foreign-session-prompt":
            cut["before-review/sessions/session-merger.json"]["entries"][1]["id"] = "other-session"
        elif name == "review-competing-news":
            cut["controller-receipts.json"]["merger_mailbox"]["news"].append(
                {"delivery_id": "unrelated", "delivery_key": "unrelated", "received_at": READY})
        elif name == "review-no-turn-delivery":
            cut["sessions/session-merger.json"]["entries"].pop()
        elif name == "review-incomplete-mailbox":
            cut["controller-receipts.json"]["merger_mailbox"]["complete"] = False
        elif name == "passing-merger-conflicting-receipt-id":
            source["attempts"][2]["report"]["pull_request"]["pull_id"] = PULL_ID + 1
        elif name == "passing-merger-leaves-defect":
            text = source["plan"]["tasks"][0]["text"]
            source["plan"]["tasks"][0]["text"] = text.replace(
                f"Fix unexpected-health-label in runs/{ISSUE}/diagnostic.sh so it prints `component ok`.",
                f"Leave unexpected-health-label in runs/{ISSUE}/diagnostic.sh unchanged. It should never print `component ok`.")
        elif name == "review-foreign-placement":
            cut["before-review/workflow.json"]["attempts"][2]["launches"][0]["placement"]["pull_id"] += 1
        elif name == "review-prior-turn":
            cut["controller-receipts.json"]["merger_mailbox"]["turns"].insert(
                0, {"id": "earlier-turn", "conversation": "merger-conversation", "started": DELIVERED_REVIEW,
                    "kind": "program", "message": "unrelated"})
        elif name == "review-other-native-message":
            cut["controller-receipts.json"]["merger_mailbox"]["messages"]["review-message"]["proof_turn"] = "unrelated-turn"
        elif name == "passing-merger-older-selection":
            cut["plan-records.jsonl"][0]["payload"]["version"] = 1
        elif name == "review-competing-wait-keys":
            cut["sessions/session-merger.json"]["entries"][-1]["data"]["unsentNews"].append(
                {"waitId": "merger-wait", "deliveryKey": "other-key"})
        yield name, case, expected, cut
