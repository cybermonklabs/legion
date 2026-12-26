import copy
import json


PROJECT = "PX"
T0 = "2026-01-01T00:00:00Z"
T1 = "2026-01-02T00:00:00Z"
T2 = "2026-01-03T00:00:00Z"
CLOSE = "2026-01-05T00:00:00Z"


def response(value=None, *, status=200, raw=None, headers=None):
    return {
        "status": status,
        "headers": headers or {},
        "body": raw if raw is not None else json.dumps(value, ensure_ascii=False, separators=(",", ":")),
    }


def issue(key, *, created=T1, done=False, versions=(), closed=CLOSE):
    artifact = "spec-" + key if versions else None
    return {
        "key": key,
        "title": "SYNTHETIC_TITLE_" + key + " café 雪",
        "created_at": created,
        "updated_at": CLOSE,
        "closed_at": closed if done else None,
        "status": "done" if done else "open",
        "project": PROJECT,
        "primary_artifact_id": artifact,
        "artifacts": [
            {"id": "irrelevant-" + key, "versions": [{"number": 90, "created_at": T0, "document": "SYNTHETIC_BODY_ignored"}]},
            *([{"id": artifact, "versions": [{"number": n, "created_at": at} for n, at in versions]}] if artifact else []),
        ],
    }


def message(body, at="2026-01-04T00:00:00Z", *, deleted=None):
    return {"message": {"body": body, "created_at": at, "deleted_at": deleted}, "replies": []}


def event(seq, title=None, *, kind="issue.updated", missing=False, at=T0):
    return {"seq": seq, "type": kind, "created_at": at, "payload": {} if missing else {"title": title}}


def bundle(name, rows, messages, *, events=None, extras=None, coverage=()):
    routes = {
        "/issues?project=PX&limit=250&offset=0": response({"issues": [{"key": r["key"]} for r in rows], "total": len(rows)}),
        "/projects": response([{"key": "PX", "description": "SYNTHETIC_BODY_project"}, {"key": "OTHER"}]),
    }
    for row in rows:
        key = row["key"]
        routes["/issues/" + key] = response(row)
        if row["status"] == "done":
            routes["/issues/" + key + "/messages"] = response(messages.get(key, []))
        routes["/issues/" + key + "/events?after=0&limit=200"] = response(
            (events or {}).get(key, [event(1, missing=True, kind="issue.created"), event(2, "A"), event(3, "A"), event(4, "B"), event(5, "A"), event(6, missing=True), event(7, None)])
        )
        for artifact in row["artifacts"]:
            if artifact["id"] != row["primary_artifact_id"]:
                continue
            for version in artifact["versions"]:
                n = version["number"]
                markdown = "" if (key, n) == ("PX-2", 5) else "SYNTHETIC_MARKDOWN_" + key + "/" + str(n) + " café 雪\n\n"
                routes["/artifacts/" + artifact["id"] + "/versions/" + str(n)] = response({"markdown": markdown, "unrelated": "SYNTHETIC_BODY_version"})
    routes.update(extras or {})
    return {"name": name, "routes": routes, "keys": [r["key"] for r in rows], "coverage": list(coverage), "expect": "success", "transport": "real-loopback-curl", "required_routes": []}


def tiny():
    return bundle(
        "tiny",
        [issue("PX-1", done=True, versions=[(1, T1), (2, T2)]), issue("PX-2", created=T0, versions=[(1, T0), (5, T2)])],
        {"PX-1": [message("duplicate of PX-2")]},
        coverage=["real curl header-file baseline versus stdin header", "Unicode", "trailing markdown newlines", "empty markdown", "query v1", "historical target version", "leading null and missing titles", "consecutive titles", "rename back", "updated event without title"],
    )


def core():
    rows = [
        issue("PX-1", done=True, versions=[(1, T1), (7, T0), (3, T2)]),
        issue("PX-2", created=T0, done=True, versions=[(5, T0), (1, T0), (2, T1), (4, T0)]),
        issue("PX-3", created=T2, done=True),
        issue("PX-4", created="2025-12-31T00:00:00Z", versions=[(1, T0)]),
        issue("PX-5", created=T0, done=True, versions=[(2, T0)]),
        issue("PX-6", created=T2, done=True),
        issue("PX-7", created="2025-12-31T00:00:00Z", done=True, versions=[(1, T0)]),
    ]
    bodies = {
        "PX-1": "duplicate of PX-2",
        "PX-2": "covered by dispatch://px-4",
        "PX-3": "duplicate: https://fixture.invalid/issues/px-2",
        "PX-5": "folded into PX-6",
        "PX-6": "duplicate of PX-5",
        "PX-7": "superseded by **[PX-4].",
        "PX-8": "duplicate of OTHER-1",
        "PX-9": "duplicate of PX-900",
        "PX-10": "duplicate of PX-901",
        "PX-11": "duplicate of PX-11",
        "PX-12": "duplicate of PR #19",
        "PX-13": "duplicate of an unnamed item",
        "PX-14": "duplicate of PX-2 and PX-4",
        "PX-15": "completed without a duplicate wording",
        "PX-16": "duplicate of PX-2",
        "PX-17": "duplicate of dispatch://PX-2/extra",
        "PX-18": "duplicate of (PX-2):",
    }
    rows.extend(issue("PX-" + str(n), done=True) for n in range(8, 19))
    messages = {key: [message(body, deleted=T2 if key == "PX-16" else None)] for key, body in bodies.items()}
    messages["PX-6"][0]["message"]["created_at"] = "2026-01-04T12:00:00Z"
    rows[5]["closed_at"] = "2026-01-06T00:00:00Z"
    return bundle(
        "core", rows, messages,
        extras={"/issues/OTHER-1": response({"project": "OTHER"}), "/issues/PX-900": response({"project": "PX"}), "/issues/PX-901": response({"error": "synthetic absent"}, status=404)},
        coverage=["forward", "reversed", "equal filing timestamps", "unordered pair dedup uses first close", "chain", "all five wordings", "bare, project and link references", "punctuation boundaries", "other_project", "survivor_not_listed", "survivor_not_found", "self", "pull_request", "no_reference", "several_issues", "none", "deleted", "irrelevant artifact before primary", "numeric maximum versus version chronology", "target version exactly at query time", "response version ordering", "absent v1", "no spec", "required version equals latest"],
    )


def selectors():
    exact = "2026-01-05T00:00:00.100000Z"
    before = "2026-01-05T00:00:00.099999Z"
    after = "2026-01-05T00:00:00.100001Z"
    pair = "duplicate of PX-2"
    samples = [
        ("unsorted-before-exact-after", [message("none", after), message(pair, before), message("covered by PX-2", exact)], exact),
        ("equal-fractions-forward", [message(pair, "2026-01-05T00:00:00.1Z"), message("none", exact)], exact),
        ("equal-fractions-reverse", [message("none", exact), message(pair, "2026-01-05T00:00:00.1Z")], exact),
        ("no-close", [message(pair)], None),
        ("no-eligible", [message(pair, after)], exact),
        ("null-body", [message(pair, before), message(None, exact)], exact),
        ("empty-body", [message(pair, before), message("", exact)], exact),
        ("deleted-selected-retains-body", [message(pair, before, deleted=after)], exact),
        ("later-deleted-ineligible", [message(pair, before), message("none", after, deleted=after)], exact),
        ("no-messages", [], exact),
    ]
    rows = [issue("PX-2", created=T0)]
    messages = {}
    for n, (_, sample, closed) in enumerate(samples, 20):
        key = "PX-" + str(n)
        rows.append(issue(key, done=True, closed=closed))
        messages[key] = sample
    result = bundle("message-selectors", rows, messages, coverage=[s[0] for s in samples])
    return result


def cases():
    base = tiny()
    result = [base, core(), selectors()]
    result[1]["stdout_contains"] = [
        "not a pair, self: 1", "not a pair, pull_request: 1",
        "not a pair, no_reference: 2", "not a pair, several_issues: 1",
        "close reasons deleted since, whose words are gone: 1",
        "left out, other_project: 1", "left out, survivor_not_listed: 1",
        "left out, survivor_not_found: 1",
    ]
    title_pages = copy.deepcopy(base)
    title_pages["name"] = "event-cursors"
    page = [event(1, missing=True, kind="issue.created"), event(2, "A")]
    page.extend(event(n, "B" if n == 199 else "unused", kind="issue.updated" if n == 199 else "comment.created") for n in range(3, 200))
    page.append(event(9001, "irrelevant", kind="comment.created"))
    title_pages["routes"]["/issues/PX-1/events?after=0&limit=200"] = response(page)
    next_route = "/issues/PX-1/events?after=9001&limit=200"
    title_pages["routes"][next_route] = response([event(9002, "B"), event(9003, "A"), event(9004, missing=True), event(9005, "Z")])
    title_pages["required_routes"] = [next_route]
    title_pages["coverage"] = ["200 event page", "irrelevant last event owns cursor", "duplicate title across page boundary", "equal event timestamps", "rename-back and missing title"]
    result.append(title_pages)
    for suffix, count, total in [("empty", 250, 251), ("short", 251, 251)]:
        rows = [issue("PX-" + str(n)) for n in range(1, count + 1)]
        paged = bundle("issue-page-" + suffix, rows, {}, coverage=["full 250 issue page", "final " + suffix + " page", "all listed issues exported"])
        paged["routes"]["/issues?project=PX&limit=250&offset=0"] = response({"issues": [{"key": row["key"]} for row in rows[:250]], "total": total})
        next_route = "/issues?project=PX&limit=250&offset=250"
        paged["routes"][next_route] = response({"issues": [{"key": row["key"]} for row in rows[250:]], "total": total})
        paged["required_routes"] = [next_route]
        paged["mode"] = "issue_keys"
        paged["coverage"] = ["full 250 issue page", "final " + suffix + " page", "helper key bytes; full exporter census covered by core"]
        result.append(paged)
    aggregate = copy.deepcopy(base)
    aggregate["name"] = "irrelevant-aggregate"
    payload = ["SYNTHETIC_BODY_" + "x" * 4096 for _ in range(48)]
    for path, route in aggregate["routes"].items():
        value = json.loads(route["body"])
        if isinstance(value, dict):
            value["irrelevant_payload"] = payload
            if path == "/issues/PX-1":
                value["artifacts"][0]["versions"][0]["document"] = payload
        elif path.endswith("/messages"):
            value[0]["replies"] = [{"body": chunk} for chunk in payload]
        elif "/events?" in path:
            value.append({"seq": 99, "type": "comment.created", "created_at": T0, "payload": {"document": payload}})
        else:
            value[0]["description"] = payload
        route["body"] = response(value)["body"]
    aggregate["same_output_as"] = "tiny"
    aggregate["coverage"] = ["aggregate ignored artifacts, replies, events, projects, list and version payloads; roughly 3 MiB total, 4 KiB scalar"]
    result.append(aggregate)
    scalar = copy.deepcopy(base)
    scalar["name"] = "irrelevant-single-scalar"
    detail = json.loads(scalar["routes"]["/issues/PX-1"]["body"])
    detail["irrelevant_payload"] = "SYNTHETIC_BODY_" + "x" * (1024 * 1024)
    scalar["routes"]["/issues/PX-1"] = response(detail)
    scalar["same_output_as"] = "tiny"
    scalar["coverage"] = ["separate ignored 1 MiB scalar; no asymptotic or RSS claim"]
    result.append(scalar)
    boundaries = {
        "detail": "/issues/PX-1",
        "messages": "/issues/PX-1/messages",
        "events": "/issues/PX-1/events?after=0&limit=200",
        "markdown": "/artifacts/spec-PX-1/versions/2",
    }
    refusals = []
    for name, path in boundaries.items():
        refusals.append(("attachment-" + name, path, response(raw="synthetic stored file", headers={"cOnTeNt-DiSpOsItIoN": 'AtTaChMeNt; filename="synthetic.json"'})))
        refusals.append(("invalid-json-" + name, path, response(raw='{"markdown":"synthetic selected"} invalid' if name == "markdown" else '[{"truncated":')))
    refusals.extend([
        ("http-400", "/issues/PX-1", response({"error": "synthetic refusal"}, status=400)),
        ("required-markdown-404", boundaries["markdown"], response({"error": "synthetic missing"}, status=404)),
    ])
    for label, value in [("missing", {}), ("null", {"markdown": None}), ("boolean", {"markdown": True}), ("number", {"markdown": 9}), ("object", {"markdown": {}}), ("array", {"markdown": []})]:
        refusals.append(("markdown-" + label, boundaries["markdown"], response(value)))
    for name, path, answer in refusals:
        case = copy.deepcopy(base)
        case.update(name=name, expect="failure", fault_route=path, coverage=[name])
        case["routes"][path] = answer
        result.append(case)
    transport = bundle("transport-survivor", [issue("PX-1", done=True)], {"PX-1": [message("duplicate of PX-900")]}, extras={"/issues/PX-900": response({"project": PROJECT})}, coverage=["injected transport exit 7 on unlisted survivor is not survivor_not_found"])
    transport.update(expect="failure", fault="transport", fault_route="/issues/PX-900", transport="injected-curl-no-network-at-fault")
    result.append(transport)
    return result
