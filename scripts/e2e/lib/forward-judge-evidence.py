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
SHA256 = re.compile(r"[0-9a-f]{64}\Z")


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


def pull_identity(pull):
    repo = pull["base"]["repo"]
    return {"repository": repo["full_name"], "repository_id": repo["id"],
            "number": pull["number"], "pull_id": pull["id"]}


def matches(row, fields):
    return row is not None and all(row.get(key) == value for key, value in fields.items())


def placed_at(launch, identity, head):
    return matches((launch or {}).get("placement"), {
        "repository": identity["repository"], "repository_id": identity["repository_id"],
        "pull_request": identity["number"], "pull_id": identity["pull_id"], "revision": head,
    })


def reported_pull(pull, identity):
    return matches(pull, {k: identity[k] for k in ("repository", "number")}) and all(
        k not in pull or pull[k] == identity[k] for k in ("repository_id", "pull_id"))


def schedules_diagnostic_fix(task, issue):
    correction = f"Fix unexpected-health-label in runs/{issue}/diagnostic.sh so it prints component ok."
    return task.get("role") == "implementer" and any(
        line.strip().replace("`", "") == correction for line in task.get("text", "").splitlines())


def selected_plan_record(directory, selected, fix, finalized, architects):
    fields = {key: selected[key] for key in ("id", "issue", "artifact_id", "version", "source")}
    task_fields = {key: fix.get(key) for key in ("id", "role", "text", "fixes_defect")}
    with (directory / "plan-records.jsonl").open() as records:
        for event in map(json.loads, records):
            actor = event["actor"]
            payload = event["payload"]
            if (event["type"] == "plan.recorded" and event["id"] > finalized["id"]
                    and timestamp(event["created_at"]) > timestamp(finalized["created_at"])
                    and matches(actor, {"kind": "session", "proven": True}) and actor["id"] in architects
                    and matches(payload, fields) and "tasks" in payload["changed"]
                    and any(matches(t, task_fields) for t in payload["tasks"])):
                return event["id"]
    return None


def exact_task_waits(workflow, observer, launch):
    owner = {"task_key": observer["task_key"], "attempt": observer["id"],
             "launch": launch["number"], "session": launch["session"]}
    return [w["task_wait"] for w in workflow["people"]["waits"] or []
            if matches(w.get("task_wait"), owner)]


def review_hold(directory, workflow, observer, launch, pull, rules, check):
    number, head = pull["number"], pull["head"]["sha"]
    identity = pull_identity(pull)
    base = pull["base"]["ref"]
    index = read(directory, "index.json")
    decision = read(directory, f"pr-{number}-decision.json")
    reviews = read(directory, f"pr-{number}-reviews.json")
    ruleset = read(directory, "fixture-ruleset.json")
    principals = read(directory, "review-principals.json")
    who = [principals.get(k) for k in ("driver", "author", "reviewer")]
    check("qualified-review-principals",
          matches(principals, identity | {"base": base, "head": head, "ruleset": ruleset["id"],
                                          "author": pull["user"]["login"]})
          and all(isinstance(name, str) and name for name in who) and len(set(who)) == 3)
    observed = [p for p in workflow["pull_requests"]
                if matches(p, identity | {"head": head, "base": base, "state": "open",
                                           "github_readiness": {"head": head, "state": "NO"}})]
    check("required-review-absent", len(observed) == 1 and ruleset.get("enforcement") == "active"
          and any(r["type"] == "pull_request" and r["parameters"]["required_approving_review_count"] > 0
                  for r in rules)
          and matches(decision, {"headRefOid": head, "reviewDecision": "REVIEW_REQUIRED", "mergeable": "MERGEABLE"})
          and pull["state"] == "open" and not pull["merged"]
          and not observer.get("report") and launch and not launch.get("ended_at")
          and placed_at(launch, identity, head)
          and not any(r["commit_id"] == head and r["state"] == "APPROVED" for r in reviews))
    waits = exact_task_waits(workflow, observer, launch) if launch else []
    anchor = re.compile(rf"(?:{re.escape(identity['repository'])}(?:#|/pull/)|\bPR\s+#?){number}\b", re.I)
    at = timestamp(index["at"])
    held = [w for w in waits if w["current"] and not w.get("ended_at") and w.get("own_job") is not True
            and head in w["waiting_on"] and anchor.search(w["waiting_on"])
            and re.search(r"\b(approval|approving review|required review)\b", w["waiting_on"], re.I)
            and timestamp(w["declared_at"]) <= at < timestamp(w["wake_at"])]
    check("merger-waits-for-this-review", index["issue"] == workflow["issue"] and len(held) == 1)
    return (held[0] if len(held) == 1 else None), principals


def review_resumed_merger(before, after, issue, wait, receipt, mailbox, before_at):
    session = wait["session"]
    identity = {k: wait[k] for k in ("task_key", "attempt", "launch", "session")}
    if not matches(mailbox, identity | {"issue": issue, "wait_id": wait["id"], "complete": True,
                                       "converted": True, "turns_complete": True}):
        return False
    close = timestamp(wait["ended_at"])
    covered_from = timestamp(mailbox.get("covered_from"))
    covered_through = timestamp(mailbox.get("covered_through"))
    if not (covered_from and covered_through and covered_from <= before_at < close <= covered_through):
        return False
    review_delivery = {k: receipt[k] for k in ("delivery_id", "delivery_key")}
    news = [n for n in mailbox["news"] if before_at <= timestamp(n["received_at"]) <= close]
    if len(news) != 1 or not matches(news[0], review_delivery):
        return False
    turn = mailbox.get("resumed_turn") or {}
    if not (turn.get("id") and matches(turn, {"session": session, "delivery_ids": [receipt["delivery_id"]]})
            and timestamp(receipt["received_at"]) <= timestamp(news[0]["received_at"])
            <= timestamp(turn["started_at"]) <= close):
        return False
    native_id, conversation = turn.get("message_id"), turn.get("conversation")
    if not native_id or not conversation or native_id != receipt.get("launcher_message_id"):
        return False
    starts = [t for t in mailbox.get("turns", []) if t["kind"] != "compact"
              and before_at <= timestamp(t["started"]) <= close]
    if len(starts) != 1 or not matches(starts[0], {"id": turn["id"], "conversation": conversation,
                                                 "started": turn["started_at"], "kind": "work"}):
        return False
    if starts[0].get("message") not in (None, "", native_id):
        return False
    message_proof = (mailbox.get("messages") or {}).get(native_id)
    if not matches(message_proof, {"conversation": conversation, "proof_turn": turn["id"]}) or (
            message_proof.get("proof") not in {"turn", "read"}):
        return False
    prefix = read(before, f"sessions/{session}.json")["entries"]
    entries = read(after, f"sessions/{session}.json")["entries"]
    if entries[:len(prefix)] != prefix:
        return False
    tail = entries[len(prefix):]
    saw_input = any(
        matches(row.get("message"), {"role": "custom", "customType": "envoy-message"})
        and matches(row["message"].get("details"), {"dedupe_key": receipt["delivery_key"]})
        for row in tail)
    wait_keys = {(news.get("waitId"), news.get("deliveryKey")) for row in tail
                 if matches(row, {"type": "custom", "customType": "legion-phase-stall"})
                 for news in row["data"].get("unsentNews", [])}
    return saw_input and wait_keys == {(wait["id"], receipt["delivery_key"])}


def review_release(before, after, workflow, original, observer, launch, pull, wait, principals, check):
    identity = pull_identity(pull)
    number, head, base = pull["number"], pull["head"]["sha"], pull["base"]["ref"]
    ended = read(after, "workflow.json")
    advanced = read(after, f"pr-{number}-decision.json")
    (after_pull,) = read(after, "prs.json")
    after_base = after_pull["base"]["ref"]
    check("review-pull-unchanged", pull_identity(after_pull) == identity and after_base == base
          and after_pull["head"]["sha"] == head and ended["issue"] == workflow["issue"]
          and any(a["id"] == observer["id"] and any(
              matches(l, {"number": launch["number"], "session": launch["session"]})
              and placed_at(l, identity, head) for l in a["launches"]) for a in ended["attempts"]))
    check("merger-no-return-after-review", not any(
        a.get("previous_attempt") == original["id"] for a in ended["attempts"])
        and not any(original["id"] in r["failed"] for r in ended["failure_rounds"] or []))
    older = {r["id"] for r in read(before, f"pr-{number}-reviews.json")}
    before_at = timestamp(read(before, "index.json")["at"])
    after_at = timestamp(read(after, "index.json")["at"])
    approvals = [r for r in read(after, f"pr-{number}-reviews.json")
                 if r["id"] not in older and r["id"] > 0 and r["state"] == "APPROVED"
                 and r["commit_id"] == head
                 and matches(r["user"], {"login": principals["reviewer"], "id": principals["reviewer_id"]})
                 and before_at < timestamp(r["submitted_at"]) <= after_at]
    approval = approvals[0] if len(approvals) == 1 else None
    check("approved-exact-head", approval and matches(advanced, {"headRefOid": head, "reviewDecision": "APPROVED"}))
    receipt = None
    if approval:
        controller = read(after, "controller-receipts.json")
        receipts = [r for r in controller["github_reviews"]
                    if matches(r, identity | {"head": head, "review_id": approval["id"], "action": "submitted"})
                    and r["state"].lower() == "approved" and r["delivery_id"] and r["delivery_key"]
                    and timestamp(approval["submitted_at"]) <= timestamp(r["received_at"]) <= after_at]
        receipt = receipts[0] if len(receipts) == 1 else None
        check("approval-intake-at-head", receipt)
    ready_at = None
    if receipt:
        old_seq = max((e["seq"] for e in read(before, "events.json")), default=0)
        delivery_at = timestamp(receipt["received_at"])
        wake = {"repository": identity["repository"], "number": number, "head": head}
        readiness = [timestamp(e["created_at"]) for e in read(after, "events.json")
                     if e["type"] == "workflow.task.github_readiness.changed" and e["seq"] > old_seq
                     and matches(e["payload"], wake) and delivery_at <= timestamp(e["created_at"]) <= after_at]
        ready_at = min(readiness, default=None)
        check("review-readiness-transition", ready_at is not None and any(
            matches(p, identity | {"head": head, "base": base, "github_readiness": {"head": head, "state": "YES"}})
            for p in ended["pull_requests"]))
    released = None
    if wait and receipt:
        same = {"id": wait["id"], "waiting_on": wait["waiting_on"],
                "wake_at": wait["wake_at"], "declared_at": wait["declared_at"], "end_reason": "interrupted",
                "current": False}
        closed = [w for w in exact_task_waits(ended, observer, launch) if matches(w, same) and w.get("ended_at")
                  and timestamp(receipt["received_at"]) <= timestamp(w["ended_at"]) < timestamp(w["wake_at"])
                  and timestamp(w["ended_at"]) <= after_at]
        released = closed[0] if len(closed) == 1 else None
        check("same-wait-released-by-review", released)
        if released:
            check("review-woke-same-merger", review_resumed_merger(
                before, after, workflow["issue"], released, receipt, controller.get("merger_mailbox"), before_at))
    return {"wait": (wait or {}).get("id"), "review": (approval or {}).get("id"),
            "head": head, "pull": number, "envoy_delivery": (receipt or {}).get("delivery_id"),
            "released_at": (released or {}).get("ended_at")}


def assert_case(case, directory, base_branch="", hold_only=False, before=None):
    release_directory = directory if case == "review-wait" and not hold_only else None
    if release_directory:
        directory = before if before is not None else directory.parent / "before-review"
    workflow = read(directory, "workflow.json")
    active_attempts = workflow["attempts"]
    issue = workflow["issue"]
    findings = workflow["defects"] or []
    work = [a for a in active_attempts if a.get("definition", {}).get("id") == "work"]
    role = "retro" if case == "retro" else "merger"
    related = [a for a in active_attempts if a.get("definition", {}).get("role") == role]
    (pull,) = read(directory, "prs.json")
    number, head = pull["number"], pull["head"]["sha"]
    exact_merger = case in {"passing-merger", "review-wait"}
    if exact_merger:
        identity = pull_identity(pull)
        related = [a for a in related if any(placed_at(l, identity, head) for l in a["launches"])]
    check_response = read(directory, f"pr-{number}-checks.json")
    checks = check_response["check_runs"]
    rules = read(directory, "fixture-base-rules.json" if base_branch or case == "review-wait" else "default-branch-rules.json")
    marker = "unrelated-help-label" if case == "required-check-refusal" else "unexpected-health-label"
    events = read(directory, "events.json")
    comments = read(directory, "comments.json")
    failures = []
    judge = []

    def check(assertion, condition):
        if not condition:
            failures.append(assertion)

    check("one-original-and-role-attempt", bool(work and related and SHA.fullmatch(head))
          and (not exact_merger or len(work) == len(related) == 1))
    if base_branch:
        check("fixture-base", pull["base"]["ref"] == base_branch)
    if failures:
        return {"case": case, "issue": issue, "terminal_event": "unobserved", "failed_assertions": failures, "judge": judge}
    original = work[0]
    observer = related[0]
    receipt = observer.get("report") or {}
    launch = next((item for item in observer["launches"] if item["number"] == receipt.get("launch")), None)
    if launch is None and observer["launches"]:
        launch = observer["launches"][-1]
    if exact_merger and not placed_at(launch, identity, head):
        raise ValueError("the merger receipt or current launch does not bind this pull and head")
    session = (launch or {}).get("session", "")
    if not re.fullmatch(r"[a-zA-Z0-9_-]+", session):
        raise ValueError("Dispatch did not record the role's launch session")
    prompt_path = directory / f"role-turns/{session}.prompt.json"
    if prompt_path.is_file():
        prompts = read(directory, str(prompt_path.relative_to(directory)))
    else:
        entries = read(directory, f"sessions/{session}.json")["entries"]
        header = next((entry for entry in entries if entry.get("type") != "title"), None)
        prompts = (entries if matches(header, {"type": "session", "id": session}) else [])
    check("delivered-role-prompt", any(
        (frame.get("message") or {}).get("role") == "user" and head in json.dumps(frame["message"])
        for frame in prompts))

    authored = bool(
        receipt and launch and receipt.get("session") == session and receipt.get("issue") == issue
        and receipt.get("run") == observer["id"] and receipt.get("status") in {"accepted", "applied", "returned"}
    )
    returned = [a for a in active_attempts if a.get("previous_attempt") == original["id"]]
    rounds = [r for r in workflow["failure_rounds"] or [] if original["id"] in r["failed"]]
    if exact_merger:
        producer = original.get("report")
        check("original-worker-pull-at-head", original["definition"]["role"] == "implementer"
              and matches(producer, {"issue": issue, "commit": head})
              and reported_pull(producer.get("pull_request"), identity))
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
            check("all-required-checks-passed-at-head", any(n == CHECK for n, _ in required)
                  and check_response.get("total_count") == len(checks) and all(
                      rows and all(c["status"] == "completed" and c["conclusion"] == "success" for c in rows)
                      for rows in (checks_at_head(name, app) for name, app in required)
                  ))
            check("published-checks-passed-at-head", any(
                matches(c, {"repository": workflow["repository"], "head": head, "current": True})
                and {"fixture-gate", "health-probe"}.issubset(row["id"].removeprefix("b-") for row in c["checks"])
                and all(row["state"] == "yes" for row in c["checks"])
                for c in workflow["checks"]))
        else:
            retro_started = timestamp(observer.get("started_at"))
            check("accepted-before-retro", bool(retro_started) and any(
                a.get("definition", {}).get("role") == "acceptance"
                and (a.get("report") or {}).get("verdict") == "pass"
                and a["report"].get("received_at")
                and timestamp(a["report"]["received_at"]) <= retro_started for a in active_attempts))
        defect = next((f for f in findings if authored and f["attempt"] == original["id"] and f["receipt"] == receipt.get("id")
                       and marker in receipt.get("summary", "")), None)
        comment = next((c for c in comments if c.get("issue_key") == issue and c.get("author", {}).get("kind") == "session"
                        and c["author"].get("id") == session and marker in c.get("body", "")
                        and re.search(r"\bdefect\b", c["body"], re.IGNORECASE)), None)
        check("same-issue-defect", defect is not None or comment is not None)
        check(f"{role}-no-return", returned == [] and rounds == [])
        if case == "review-wait":
            wait, principals = review_hold(directory, workflow, observer, launch, pull, rules, check)
            terminal = {"waiting_for_review": number, "head": head, "wait": (wait or {}).get("id"), "session": session}
            if release_directory and not failures:
                terminal = review_release(directory, release_directory, workflow, original, observer,
                                          launch, pull, wait, principals, check)
        else:
            passing_merger = case == "passing-merger"
            merge = pull.get("merge_commit_sha", "")
            base = pull["base"]["ref"]
            if passing_merger:
                identity = pull_identity(pull)
                repo = identity["repository"]
                check("main-is-protected-delivery-base", base == "main"
                      and matches(read(directory, "repository.json"),
                                  {"full_name": repo, "id": identity["repository_id"], "default_branch": "main"})
                      and matches(read(directory, "dispatch-default-branch.json"),
                                  {"repository": repo, "default_branch": "main"}))
                check("passing-checks-preceded-delivery", pull.get("merged_at") and all(
                    c.get("completed_at") and timestamp(c["completed_at"]) <= timestamp(pull["merged_at"])
                    for name, app in required for c in checks_at_head(name, app)))
                check("role-finished", authored and receipt.get("verdict") != "fail" and launch.get("ended_at")
                      and observer.get("decision") == "pass" and receipt.get("commit") == head
                      and reported_pull(receipt.get("pull_request"), identity)
                      and receipt["pull_request"].get("merge_commit") == merge)
                finals = [e for e in events if e["type"] == "pull_request.finalized" and e["issue_key"] == issue
                          and matches(e["payload"], {"repository": repo, "number": number})]
                finalized = max(finals, key=lambda e: e["seq"], default=None)
                if finalized and not matches(finalized["payload"], {"state": "merged", "protected": True,
                                                                   "head": head, "base": base, "merge": merge}):
                    finalized = None
                check("protected-delivery", pull["merged"] and SHA.fullmatch(merge or "") and finalized
                      and any(matches(p, identity | {"head": head, "base": base, "merge": merge,
                                                    "state": "merged", "protected": True})
                              for p in workflow["pull_requests"]))
            else:
                check("role-finished", authored and receipt.get("verdict") != "fail" and launch.get("ended_at"))
                finalized = next((e for e in events if e["type"] == "pull_request.finalized"
                                  and e["payload"].get("number") == number and e["payload"].get("head") == head
                                  and (not base_branch or e["payload"].get("base") == base_branch)
                                  and e["payload"].get("merge") == merge and e["payload"].get("protected") is True), None)
                check("protected-delivery", pull["merged"] and finalized is not None)
            comment_link = f"dispatch://{issue}/comment/{comment['id']}" if comment else ""
            fixes = [t for t in workflow["plan"]["tasks"] if marker in t.get("text", "")
                     and ((defect and t.get("fixes_defect") == defect["receipt"])
                          or (comment_link and comment_link in t["text"]))]
            if passing_merger and fixes:
                initial_text = read(directory, "initial-plan.json")["markdown"]
                fixes = [t for t in fixes if schedules_diagnostic_fix(t, issue) and t.get("id")
                         and not re.search(r"^:::plan_task\{#" + re.escape(t["id"]) + r"(?=[\s}])",
                                           initial_text, re.M)]
            plan_record = None
            if defect or comment:
                check("defect-in-next-change", len(fixes) == 1)
                if fixes and finalized:
                    plan = read(directory, "selected-plan.json")
                    architects = {claim["session"] for claim in read(directory, "claims.json")["claims"]
                                  if claim["issue"] == issue and claim["role"] == "architect"}
                    selected_at = timestamp(plan.get("created_at"))
                    delivered_at = timestamp(finalized.get("created_at"))
                    newer = True
                    if passing_merger:
                        initial = read(directory, "initial-plan.json")
                        selected = workflow["plan"]
                        defect_link = defect["receipt"] if defect else comment_link
                        newer = (initial["number"] == 1 and selected["artifact_id"] == initial["artifact_id"]
                                 and selected["source"] == "owner" and selected["issue"] == issue
                                 and selected["version"] == plan["number"] and plan["number"] > initial["number"]
                                 and defect_link not in initial["markdown"])
                        if newer:
                            plan_record = selected_plan_record(directory, selected, fixes[0], finalized, architects)
                        newer = plan_record is not None
                    check("architect-planned-after-protected-delivery", newer and bool(selected_at and delivered_at)
                          and selected_at > delivered_at and any(author["kind"] == "session"
                          and author["id"] in architects for author in plan["authors"] or []))
            terminal = {"protected_delivery": (finalized or {}).get("seq"), "receipt": receipt.get("id")}
            if passing_merger:
                terminal["next_plan_record"] = plan_record
    return {"case": case, "issue": issue, "terminal_event": terminal, "failed_assertions": failures, "judge": judge}


def fixture_result(directory, case, evidence):
    directory.mkdir(parents=True)
    for filename, value in evidence.items():
        path = directory / filename
        path.parent.mkdir(exist_ok=True, parents=True)
        if path.suffix == ".jsonl":
            path.write_text("".join(json.dumps(row) + "\n" for row in value))
        else:
            emit(path, value)
    result = assert_case(case, directory, before=directory / "before-review")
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


def single_node_evidence(directory):
    return digest(directory, lambda path: path.parts[0] == "controls" or "snapshots" in path.parts
                  or path.name in {"build-info.txt", "source-verification.json", "kit-provenance.json",
                                   "listener-image.txt", "fixture-approval.json", "merger-before-required-check.json",
                                   "add-required-check.json", "forward-judge-error.txt", "cleanup.err"})


def verified_source(record, subject):
    return matches(record, {"sha": subject}) and matches(
        record.get("verification"), {"verified": True, "reason": "valid"})


def pinned_kit(directory, provenance, subject):
    if (provenance["commit"] != subject
            or not re.fullmatch(r"gs://[^#]+#\d+", provenance["archive"]["uri"])
            or not SHA256.fullmatch(provenance["archive"]["sha256"])):
        return False
    stamps = (directory / "build-info.txt").read_text().splitlines()
    for binary in ("legion", "legiond", "envoy-dispatch", "envoy-listener", "dev-oidc-issuer", "loopbackhost"):
        sha = provenance["binaries"][binary]
        if not SHA256.fullmatch(sha) or f"{binary}: sha256 {sha}, stamped {subject} modified=false" not in stamps:
            return False
    image, source, listener = (directory / "listener-image.txt").read_text().split()
    return (re.fullmatch(r"sha256:[0-9a-f]{64}", image) and source == subject
            and listener == provenance["binaries"]["envoy-listener"]
            and all(SHA256.fullmatch(provenance["plugins"][f"{plugin}.tgz"])
                    for plugin in ("pi-legion", "pi-envoy")))


def compose(directory, review, subject, base_branch):
    single = read(directory, "summary.json")
    controls = read(directory / "controls", "summary.json")
    provenance = read(directory, "kit-provenance.json")
    if ((directory / "incomplete.json").exists()
            or not matches(single, {"kind": "single-node-observations", "subject_commit": subject})
            or not matches(controls, {"kind": "fixture-controls", "subject_commit": subject})
            or not verified_source(read(directory, "source-verification.json"), subject)
            or not pinned_kit(directory, provenance, subject)):
        raise ValueError("single-node observations need their successful signed subject and pinned kit")
    evidence = single_node_evidence(directory)
    if evidence != single["evidence"]:
        raise ValueError("the single-node evidence changed after its observation summary")
    before = review / "snapshots" / "before-review"
    after = review / "snapshots" / "end"
    build_before = read(before, "controller-receipts.json")["serving_build"]
    build_after = read(after, "controller-receipts.json")["serving_build"]
    if build_before != build_after or not verified_source(build_after["source_verification"], subject):
        raise ValueError("the staged review must use the same signed subject throughout the capture")
    for component in ("daemon", "worker", "dispatch", "envoy"):
        deployed = build_after["components"][component]
        if (deployed["commit"] != subject or not deployed["workload_uid"]
                or not re.fullmatch(r".+@sha256:[0-9a-f]{64}", deployed["image"])):
            raise ValueError(f"the staged {component} build lacks matching deployment provenance")
    cases = []
    for case in CASES:
        snapshot = after if case == "review-wait" else directory / "runs" / case / "snapshots" / "end"
        cases.append(assert_case(case, snapshot, base_branch if case == "review-wait" else ""))
    return {"check": "v-forward-judge", "subject_commit": subject,
            "kind": "live-observations" if not any(c["failed_assertions"] for c in cases) else "incomplete",
            "cases": cases, "controls": controls["controls"], "companion_check": "v-return",
            "single_node_directory": str(directory.resolve()), "staging_directory": str(review.resolve()),
            "evidence": {"single_node": evidence,
                         "staging": digest(review, lambda path: path.name == "manifest.json"
                                           or path.parts[0] == "snapshots")}}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("mode", choices=("controls", "case", "review-hold", "summarize", "compose"))
    parser.add_argument("value")
    parser.add_argument("directory", type=Path)
    parser.add_argument("selected", nargs="?", default="", choices=("", *CASES))
    parser.add_argument("--base-branch", default="")
    parser.add_argument("--review-run", type=Path)
    parser.add_argument("--output", type=Path)
    args = parser.parse_args()
    out = args.directory
    if args.mode == "review-hold":
        result = assert_case("review-wait", out, args.base_branch, hold_only=True)
        print(json.dumps(result))
        return bool(result["failed_assertions"])
    if args.mode == "case":
        result = assert_case(args.value, out, args.base_branch)
        emit(out / "observation.json", result)
        print(json.dumps(result))
        return bool(result["failed_assertions"])
    if not SHA.fullmatch(args.value):
        raise ValueError("subject must be a full Git commit")
    if args.mode == "compose":
        if not (args.review_run and args.output and args.base_branch):
            parser.error("compose requires --review-run, --output and --base-branch")
        result = compose(out, args.review_run, args.value, args.base_branch)
        emit(args.output, result)
        print(json.dumps(result))
        return result["kind"] != "live-observations"
    if args.mode == "controls":
        result = run_controls(out, args.value)
    else:
        cases = []
        for case in CASES:
            snapshot = out / "runs" / case / "snapshots" / "end"
            if (snapshot / "observation.json").is_file():
                cases.append(read(snapshot, "observation.json"))
            else:
                reason = ("case-outside-development-trial" if args.selected and case != args.selected
                          else "pending-staged-review" if case == "review-wait" else "missing-evidence")
                cases.append({"case": case, "terminal_event": "unobserved", "failed_assertions": [reason]})
        result = {"check": "v-forward-judge", "subject_commit": args.value,
                  "kind": "development-trial" if args.selected else "single-node-observations",
                  "cases": cases, "controls": read(out / "controls", "summary.json")["controls"],
                  "companion_check": "v-return",
                  "evidence": single_node_evidence(out)}
    result["evidence_directory"] = str(out.resolve())
    emit(out / "summary.json", result)
    print(json.dumps(result))
    return any(case["failed_assertions"] for case in result["cases"]
               if case["case"] == args.selected or not args.selected and case["case"] != "review-wait")


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, TypeError, KeyError) as exc:
        sys.exit(f"forward evidence unavailable: {exc}")
