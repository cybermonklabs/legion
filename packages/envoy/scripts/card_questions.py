"""The measuring half of card-questions.sh: read, load-plan, plan-sql, verify, ask, grade-file and score.

card-questions.sh starts and stops the servers; this module reads production, writes the plan that
loads the corpus, asks the questions and grades the answers (packages/envoy/scripts/README.md,
"Measuring the card on a fixed set of questions")."""

import argparse
import datetime
import hashlib
import json
import math
import os
import random
import re
import secrets
import shlex
import statistics
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request

# --binary and --server can name any build, so the server's log is read in either form through the
# repository's shared reader; no __pycache__ is written beside it, in the checkout or a test's
# runfiles.
sys.dont_write_bytecode = True
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "..", "scripts", "e2e", "lib"))
from dispatch_log_line import line_fields  # noqa: E402

RECORD = "dispatch: model aid run"
STEPS = "going: the short answer's steps"
SEED = "dispatch going: the frozen seed"
# The two ready-made non-answers the card's rules gave the model before INFRA-1588's S3.
READY_MADE = re.compile(r"holds no answer|needs the full answer", re.IGNORECASE)
GRADES = ("answers", "points", "nothing")
# A read of production's search that answers degraded is read again this many times in all before
# its question's corpus is UNKNOWN.
SEARCH_TRIES = 3
# NO_READER is why a hit of a kind the card reads no body of has no item: such a hit is no gap in
# the corpus, since the card's own read (goingItemText) answers nothing for it either.
NO_READER = "no reader for this kind"

# The eleven controls grade-file mixes in, each a question, the answer's text as the stream carries
# it and the items it links. The first seven are the production answers of the investigation of
# the card (dispatch://INFRA-1588/artifact/short-answer-production-investigation-md, section 1a):
# three runs that failed with no answer, three that said Dispatch holds no answer and one that sent
# the person to the full answer. Each must grade `nothing`. The eighth's words only list two items
# and say nothing of what they hold, and must grade `nothing` too, so a grader that counts links as
# an answer fails it. The last three state the fact asked for, escaped as the stream escapes an
# answer, and link the item that holds it, and must grade `answers`.
CONTROLS = [
    ("Which pull request added the per-route JavaScript byte budgets to the Dispatch web build?", "", [], "nothing"),
    ("What is the status of INFRA-1588?", "", [], "nothing"),
    ("Who is working on INFRA-1588?", "", [], "nothing"),
    ("Which pull request added the per-route JavaScript byte budgets to the Dispatch web build?",
     "Dispatch holds no answer to the question\\.", [], "nothing"),
    ("How many open issues does INFRA-8370 have as children?", "Dispatch holds no answer to the question\\.", [], "nothing"),
    ("What is the command bar's short answer?", "Dispatch holds no answer to the question\\.", [], "nothing"),
    ("How many open issues does INFRA-8370 have as children?",
     "The question needs the full answer\\, which reads it\\.", [], "nothing"),
    ("Who is working on DEMO-31?", "See DEMO\\-31 and DEMO\\-32\\.",
     [{"kind": "issue", "id": "DEMO-31", "title": "Count the herons", "href": "/issues/DEMO-31"},
      {"kind": "issue", "id": "DEMO-32", "title": "The heron log", "href": "/issues/DEMO-32"}], "nothing"),
    ("What is the status of the pager handover issue?", "The pager handover issue\\, DEMO\\-12\\, is in review\\.",
     [{"kind": "issue", "id": "DEMO-12", "title": "The pager handover", "href": "/issues/DEMO-12"}], "answers"),
    ("Who is working on DEMO-31?", "Ada Park holds the claim on DEMO\\-31 and is working on it\\.",
     [{"kind": "issue", "id": "DEMO-31", "title": "Count the herons", "href": "/issues/DEMO-31"}], "answers"),
    ("How many open child issues does DEMO-40 have?", "DEMO\\-40 has 4 open child issues\\.",
     [{"kind": "issue", "id": "DEMO-40", "title": "The spring count", "href": "/issues/DEMO-40"}], "answers"),
]

# A backslash before ASCII punctuation is markdown's escape, which the stream puts before every
# such character of an answer and the bar's renderer takes away (CommonMark, "Backslash escapes").
MARKDOWN_ESCAPE = re.compile(r"\\([!-/:-@\[-`{-~])")


def shown(text, cited):
    """An answer as the bar shows it: its text rendered, then the items it links, which the bar
    lists under the answer, each a link."""
    body = MARKDOWN_ESCAPE.sub(r"\1", text or "")
    if cited:
        body += "\n\nLinked items: " + "; ".join(
            "%s (%s, %s)" % (item.get("title") or item.get("id"), item.get("kind"), item.get("href")) for item in cited)
    return body


def unknown(reason):
    print("UNKNOWN: " + reason)
    sys.exit(2)


def now():
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ")


def percentile(values, share):
    ordered = sorted(values)
    return ordered[max(0, math.ceil(share * len(ordered)) - 1)]


def questions_of(path):
    """The questions of a set: each row past the header is kind, project, words and where. A row with
    any other count of columns is UNKNOWN, since a question cut short is not the question asked."""
    found = []
    with open(path, encoding="utf-8") as rows:
        for number, row in enumerate(rows, 1):
            row = row.rstrip("\n")
            if not row.strip():
                continue
            cells = row.split("\t")
            if cells[0] == "kind":
                continue
            if len(cells) != 4 or not cells[2].strip():
                unknown("row %d of %s has %d columns, want kind, project, words and where" % (number, path, len(cells)))
            found.append({"kind": cells[0], "project": cells[1], "words": cells[2], "where": cells[3]})
    return found


def bare(href):
    return (href or "").split("?")[0].split("#")[0]


def jsonl(path):
    with open(path, encoding="utf-8") as lines:
        return [json.loads(line) for line in lines if line.strip()]


# --- read: production's slice, through Dispatch's API -------------------------------------------


class Reader:
    """Reads Dispatch's API through the operator's own command (`dispatch api --path`, or the one
    CARD_QUESTIONS_API names), so the reads carry this box's own credential and no token passes
    through this program."""

    def __init__(self):
        self.command = shlex.split(os.environ.get("CARD_QUESTIONS_API", "dispatch api --path"))

    def get(self, path):
        done = subprocess.run(self.command + [path], capture_output=True, text=True, timeout=180)
        if done.returncode != 0:
            return None, (done.stderr or done.stdout).strip()[:500]
        try:
            return json.loads(done.stdout), None
        except ValueError:
            return None, "the answer is not JSON: " + done.stdout[:200]


def search_path(words, project, keywords_only):
    query = {"q": words, "limit": "20", "keywords_only": "true" if keywords_only else "false"}
    if project:
        query["project"] = project
    return "/api/v1/search/results?" + urllib.parse.urlencode(query)


def where_items(where):
    """The items the answer's holder names: an issue, and a document of it by slug."""
    match = re.match(r"dispatch://([A-Z][A-Z0-9]*-\d+)(?:/artifact/([a-z0-9-]+))?", where or "")
    if not match:
        return []
    return [("issue", match.group(1), match.group(2))]


def read_corpus(args):
    args.out = args.out or tempfile.mkdtemp(prefix="card-questions.")
    os.makedirs(args.out, exist_ok=True)
    reader = Reader()
    questions = questions_of(args.questions)
    if not questions:
        unknown("no question read from %s" % args.questions)
    started = now()
    problems = []
    wanted, slugs = [], []
    with open(os.path.join(args.out, "frozen-search.jsonl"), "w", encoding="utf-8") as frozen:
        for question in questions:
            reads = []
            for number in range(1, args.reads + 1):
                answer, error = None, None
                for _ in range(SEARCH_TRIES):
                    read_at = now()
                    answer, error = reader.get(search_path(question["words"], question["project"], False))
                    if answer is not None and not answer.get("degraded"):
                        break
                if answer is None:
                    problems.append("read %d of %r failed: %s" % (number, question["words"], error))
                    continue
                if answer.get("degraded"):
                    problems.append("read %d of %r stayed degraded (%s) over %d tries"
                                    % (number, question["words"], answer["degraded"], SEARCH_TRIES))
                    continue
                reads.append({"read_at": read_at, "answer": answer})
                wanted += [(hit.get("kind"), hit.get("id")) for hit in answer.get("results", [])]
            for item in where_items(question["where"]):
                wanted.append(item[:2])
                if item[2]:
                    slugs.append(item)
            frozen.write(json.dumps({"kind": question["kind"], "project": question["project"],
                                     "words": question["words"], "where": question["where"], "reads": reads}) + "\n")
    control = meaning_control(reader, args)
    with open(os.path.join(args.out, "meaning-control.json"), "w", encoding="utf-8") as kept:
        json.dump(control, kept, indent=1)
    if not control["passed"]:
        problems.append("the meaning control failed: %s" % control["why"])
    items, missing = read_items(reader, wanted, slugs)
    unread = [item for item in missing if item["why"] != NO_READER]
    if unread:
        problems.append("%d items the hits or where name could not be read (first: %s %s, %s)"
                        % (len(unread), unread[0]["kind"], unread[0]["id"], unread[0]["why"]))
    projects = sorted({item["read"].get("project") or item["read"].get("project_key")
                       for item in items if item["kind"] in ("issue", "document")} - {None})
    listed, error = reader.get("/api/v1/projects") if projects else ([], None)
    if listed is None:
        problems.append("the projects could not be read: %s" % error)
        listed = []
    for key in projects:
        read = next((project for project in listed if project.get("key") == key), None)
        if read is None:
            problems.append("project %s is not in the project list" % key)
            continue
        items.append({"kind": "project", "id": key, "read_at": now(), "read": read})
    with open(os.path.join(args.out, "items.jsonl"), "w", encoding="utf-8") as kept:
        for item in items:
            kept.write(json.dumps(item) + "\n")
    counts = {}
    for item in items:
        counts[item["kind"]] = counts.get(item["kind"], 0) + 1
    manifest = {"read_started": started, "read_ended": now(), "questions": len(questions),
                "reads_per_question": args.reads, "projects": projects, "items": counts,
                "missing": missing, "problems": problems}
    with open(os.path.join(args.out, "manifest.json"), "w", encoding="utf-8") as kept:
        json.dump(manifest, kept, indent=1)
    print("corpus: %s" % args.out)
    print("read %s to %s: %d questions, %d reads each; projects %s; items %s; missing %d"
          % (started, manifest["read_ended"], len(questions), args.reads, ", ".join(projects) or "none",
             json.dumps(counts, sort_keys=True), len(missing)))
    if problems:
        unknown("the corpus is not whole: " + "; ".join(problems))


def meaning_control(reader, args):
    found = {}
    for keywords_only in (False, True):
        answer, error = reader.get(search_path(args.meaning_query, args.meaning_project, keywords_only))
        if answer is None:
            return {"passed": False, "why": "its search failed: %s" % error}
        found[keywords_only] = bare(args.meaning_hit) in [bare(hit.get("href")) for hit in answer.get("results", [])]
    control = {"query": args.meaning_query, "project": args.meaning_project, "hit": args.meaning_hit,
               "read_at": now(), "found_with_meaning": found[False], "found_by_keywords": found[True]}
    control["passed"] = found[False] and not found[True]
    control["why"] = "" if control["passed"] else (
        "the hit is not in the full search" if not found[False] else "keyword search finds the hit too")
    return control


def read_items(reader, wanted, slugs):
    """Every item the hits and the answers' holders name, as goingItemText reads it for its kind,
    and what those reads name in turn: an issue's primary document, a document's, comment's, ask's
    or message's issue, and the documents a comment or an ask is on."""
    done, items, missing = set(), [], []
    queue = [(kind, ident) for kind, ident in wanted if kind and ident]
    while queue:
        kind, ident = queue.pop(0)
        if (kind, ident) in done:
            continue
        done.add((kind, ident))
        quoted = urllib.parse.quote(ident)
        if kind == "issue":
            read, error = reader.get("/api/v1/issues/" + quoted)
        elif kind == "document":
            read, error = reader.get("/api/v1/artifacts/" + quoted)
        elif kind in ("comment", "ask", "message"):
            read, error = reader.get("/api/v1/%ss/%s" % (kind, quoted))
        else:
            missing.append({"kind": kind, "id": ident, "why": NO_READER})
            continue
        if read is None:
            missing.append({"kind": kind, "id": ident, "why": error})
            continue
        item = {"kind": kind, "id": ident, "read_at": now(), "read": read}
        if kind == "issue":
            if read.get("primary_artifact_id"):
                queue.append(("document", read["primary_artifact_id"]))
            for _, key, slug in [s for s in slugs if s[1] == ident]:
                for artifact in read.get("artifacts") or []:
                    if artifact.get("slug") == slug:
                        queue.append(("document", artifact["id"]))
        elif kind == "document":
            text, error = reader.get("/api/v1/artifacts/%s/text?blocks=true" % quoted)
            if text is None:
                missing.append({"kind": kind, "id": ident, "why": "its text: %s" % error})
                continue
            item["text"] = text
            if read.get("issue_key"):
                queue.append(("issue", read["issue_key"]))
        else:
            body = read.get(kind) or {}
            if body.get("issue_key"):
                queue.append(("issue", body["issue_key"]))
            for field in ("artifact_id", "block_artifact_id"):
                if body.get(field):
                    queue.append(("document", body[field]))
        items.append(item)
    return items, missing


# --- load-plan: the corpus as the steps that load it into a migrated local database -------------


def lit(value):
    if value is None:
        return "null"
    if isinstance(value, bool):
        return "true" if value else "false"
    if isinstance(value, (int, float)):
        return str(value)
    return "'" + str(value).replace("\x00", "").replace("'", "''") + "'"


def jsonb(value):
    return "null" if value is None else lit(json.dumps(value)) + "::jsonb"


def load_plan(args):
    """The plan that loads the corpus in one transaction: one JSON object a line, a statement
    ({"sql": ...}) or a document version ({"version": ...}). `envoy-dispatch load-card-corpus`
    writes it where the database has the version accessor, each version through it; plan-sql
    turns it into SQL for a database that has none."""
    items = jsonl(os.path.join(args.corpus, "items.jsonl"))
    by_kind = {}
    for item in items:
        by_kind.setdefault(item["kind"], {})[item["id"]] = item
    issues = by_kind.get("issue", {})
    documents = by_kind.get("document", {})
    out = []
    for key, item in sorted(by_kind.get("project", {}).items()):
        read = item["read"]
        # The project list answers no default assignee, which the card never reads; the column
        # refuses an empty one, so the harness's own reader stands in.
        out.append("insert into projects (key, name, default_assignee, visibility) values (%s, %s, %s, %s) on conflict (key) do nothing;"
                   % (lit(key), lit(read.get("name") or key), lit(read.get("default_assignee") or "card-questions@example.test"),
                      lit(read.get("visibility") or "public")))
    rows = {}
    for key, item in issues.items():
        read = item["read"]
        rows[key] = {"key": key, "project": read.get("project") or key.rsplit("-", 1)[0], "title": read.get("title") or key,
                     "status": read.get("status"), "parent": read.get("parent"), "created_by": read.get("created_by"),
                     "created_at": read.get("created_at"), "updated_at": read.get("updated_at"),
                     "closed_at": read.get("closed_at"), "rank": read.get("rank") or "0|a", "assignee": read.get("assignee"),
                     "claim": read.get("claim"), "labels": read.get("labels") or []}
        for child in read.get("children") or []:
            if child.get("key") and child["key"] not in issues and child["key"] not in rows:
                rows[child["key"]] = {"key": child["key"], "project": child["key"].rsplit("-", 1)[0],
                                      "title": child.get("title") or child["key"], "status": child.get("status"),
                                      "parent": key, "created_by": read.get("created_by"),
                                      "created_at": child.get("active_at") or read.get("created_at"),
                                      "updated_at": child.get("active_at"), "closed_at": None, "rank": "0|a",
                                      "assignee": None, "claim": None, "labels": []}
    for row in sorted(rows.values(), key=lambda row: row["key"]):
        claim = row["claim"] or {}
        out.append(
            "insert into issues (key, project_key, number, title, status, created_by, created_at, updated_at, closed_at, rank, "
            "assignee, claimed_by, claimed_at, labels) values (%s, %s, %d, %s, %s, %s, coalesce(%s::timestamptz, now()), "
            "coalesce(%s::timestamptz, now()), %s::timestamptz, %s, %s, %s, %s::timestamptz, %s::text[]);"
            % (lit(row["key"]), lit(row["project"]), int(row["key"].rsplit("-", 1)[1]), lit(row["title"]), lit(row["status"]),
               jsonb(row["created_by"] or {"kind": "user", "id": "card-questions"}), lit(row["created_at"]),
               lit(row["updated_at"]), lit(row["closed_at"]), lit(row["rank"]), lit(row["assignee"]),
               jsonb(claim.get("actor")), lit(claim.get("at")),
               "array[" + ", ".join(lit(label) for label in row["labels"]) + "]"))
    for row in rows.values():
        if row["parent"] and row["parent"] in rows:
            out.append("update issues set parent_key = %s where key = %s;" % (lit(row["parent"]), lit(row["key"])))
    stated = []
    for ident, item in sorted(documents.items()):
        read, text = item["read"], item["text"]
        if read.get("issue_key") and read["issue_key"] not in rows:
            continue
        version = int(text.get("version") or 1)
        markdown = text.get("markdown") or ""
        out.append("insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by, created_at, ref_key, role) "
                   "values (%s, %s, %s, %s, %s, %s, %s, %s, coalesce(%s::timestamptz, now()), %s, %s);"
                   % (lit(ident), lit(read.get("issue_key")), lit(read.get("project")), lit(read.get("slug")),
                      lit(read.get("name") or read.get("slug")), lit(read.get("kind") or "doc"), lit(bool(read.get("primary"))),
                      jsonb(read.get("created_by") or {"kind": "user", "id": "card-questions"}), lit(read.get("created_at")),
                      lit(read.get("ref_key")), lit(read.get("role"))))
        out.append({"version": {"artifact_id": ident, "number": version, "markdown": markdown.replace("\x00", ""),
                                "created_at": item["read_at"]}})
        # The blocks the hits name are production's, with production's ids: each block's text is
        # the markdown between its from and to, and the version is marked indexed so the server
        # cuts no blocks of its own over them.
        # Each block's from and to are a byte range of the markdown's UTF-8 (model.ArtifactBlock),
        # which a character index into a str would miss after the first non-ASCII character.
        raw = markdown.encode("utf-8")
        for block in text.get("blocks") or []:
            piece = raw[block.get("from", 0):block.get("to", 0)]
            body = piece.decode("utf-8")
            node = (read.get("ref_key") or ident) + "#" + block["id"]
            out.append("insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at) "
                       "values (%s, %s, %s, %s, %s, %s, %d, %s::timestamptz) on conflict do nothing;"
                       % (lit(ident), lit(block["id"]), lit(node), lit(block.get("type") or "paragraph"),
                          lit(hashlib.sha256(piece).hexdigest()), lit(body[:200]), version, lit(item["read_at"])))
            out.append("insert into document_block_texts (artifact_id, block_id, version, text) values (%s, %s, %d, %s) on conflict do nothing;"
                       % (lit(ident), lit(block["id"]), version, lit(body)))
        stated.append("insert into document_block_versions (artifact_id, version, store_version) values (%s, %d, %d) "
                      "on conflict (artifact_id) do update set version = excluded.version, store_version = excluded.store_version, "
                      "windows_owed_at = null, store_owed_at = null;" % (lit(ident), version, version))
        stated.append("insert into document_indexed_versions (artifact_id, version) values (%s, %d) on conflict do nothing;"
                      % (lit(ident), version))
    loaded_documents = {ident for ident, item in documents.items()
                        if not item["read"].get("issue_key") or item["read"]["issue_key"] in rows}

    def document_or_null(ident):
        return lit(ident) if ident in loaded_documents else "null"

    for ident, item in sorted(by_kind.get("comment", {}).items()):
        body = item["read"].get("comment") or {}
        on_issue = body.get("issue_key") in rows
        if not on_issue and not (body.get("issue_key") is None and body.get("artifact_id") in loaded_documents):
            continue
        out.append("insert into comments (id, issue_key, author, body, created_at, artifact_id, resolved, edited_at, deleted_at) "
                   "values (%s, %s, %s, %s, coalesce(%s::timestamptz, now()), %s, %s, %s::timestamptz, %s::timestamptz);"
                   % (lit(ident), lit(body.get("issue_key")), jsonb(body.get("author") or {}), lit(body.get("body") or ""),
                      lit(body.get("created_at")), document_or_null(body.get("artifact_id")), lit(bool(body.get("resolved"))),
                      lit(body.get("edited_at")), lit(body.get("deleted_at"))))
    for ident, item in sorted(by_kind.get("ask", {}).items()):
        body = item["read"].get("ask") or {}
        # An ask has one owner, its issue or a document; the card reads its question, options and
        # answer, and never its kind, so an approval ask, whose approval the read does not answer,
        # is written as a question.
        on_issue = body.get("issue_key") in rows
        if not on_issue and not (body.get("issue_key") is None and body.get("artifact_id") in loaded_documents):
            continue
        out.append("insert into asks (id, issue_key, author, question, options, multiple, urgency, state, answer, resolution, "
                   "created_at, kind, artifact_id, block_id, block_artifact_id) values (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s, "
                   "coalesce(%s::timestamptz, now()), 'question', %s, %s, %s);"
                   % (lit(ident), lit(body["issue_key"] if on_issue else None), jsonb(body.get("author") or {}),
                      lit(body.get("question") or ""), jsonb(body.get("options") or []), lit(bool(body.get("multiple"))),
                      lit(body.get("urgency")), lit(body.get("state")), jsonb(body.get("answer")), jsonb(body.get("resolution")),
                      lit(body.get("created_at")), "null" if on_issue else document_or_null(body.get("artifact_id")),
                      lit(body.get("block_id")), document_or_null(body.get("block_artifact_id"))))
    for ident, item in sorted(by_kind.get("message", {}).items()):
        body = item["read"].get("message") or {}
        if body.get("issue_key") not in rows:
            continue
        out.append("insert into messages (id, issue_key, author, body, created_at, target, edited_at, deleted_at) "
                   "values (%s, %s, %s, %s, coalesce(%s::timestamptz, now()), %s, %s::timestamptz, %s::timestamptz);"
                   % (lit(ident), lit(body["issue_key"]), jsonb(body.get("author") or {}), lit(body.get("body") or ""),
                      lit(body.get("created_at")), lit(body.get("target")), lit(body.get("edited_at")), lit(body.get("deleted_at"))))
    # Each version's insert queues its document for the block index and the references
    # (artifact_versions' triggers, and the forms queues each references pass feeds), and a version
    # no row records as indexed is indexed by the server's reconciliation. Each of those passes cuts
    # the document's blocks again from its markdown or the document service's tree, which gives an
    # unnamed block an id of its own, and writes each production block as deleted. The loaded
    # documents' rows of every such queue go, and each document is recorded as indexed and stated
    # at its version, so the server keeps production's blocks; the card reads no reference.
    if loaded_documents:
        ids = "array[" + ", ".join(lit(ident) for ident in sorted(loaded_documents)) + "]::uuid[]"
        for queue in ("refs_grammar_owed", "refs_forms_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed",
                      "refs_result_forms_owed", "refs_store_forms_owed", "block_grammar_owed"):
            out.append("delete from %s where id = any(%s);" % (queue, ids))
        for queue in ("reference_excerpt_owed", "doc_compaction_owed"):
            out.append("delete from %s where artifact_id = any(%s);" % (queue, ids))
    out += stated
    for step in out:
        sys.stdout.write(json.dumps(step if isinstance(step, dict) else {"sql": step}) + "\n")


def plan_sql(args):
    """The plan as one SQL transaction, for a database an older build migrated, which has no version
    accessor (no artifact_version_text) and stores every version whole: each version step is a whole
    row, as such a build's own writers store one."""
    out = ["begin;"]
    for step in jsonl(args.plan):
        if "sql" in step:
            out.append(step["sql"])
            continue
        version = step["version"]
        out.append("insert into artifact_versions (artifact_id, number, markdown, created_at) values (%s, %d, %s, %s::timestamptz);"
                   % (lit(version["artifact_id"]), version["number"], lit(version["markdown"]), lit(version["created_at"])))
    out.append("commit;")
    sys.stdout.write("\n".join(out) + "\n")


# --- verify: the loaded corpus read back through the local server -------------------------------


def request(method, url, person, body=None, timeout=60):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(url, data=data, method=method)
    req.add_header("X-Dispatch-User", person)
    if data is not None:
        req.add_header("Content-Type", "application/json")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as answer:
            return answer.status, json.loads(answer.read() or b"null")
    except urllib.error.HTTPError as refused:
        try:
            return refused.code, json.loads(refused.read() or b"null")
        except ValueError:
            return refused.code, None


def block_texts(text):
    """Each block of a document's text read (`/text?blocks=true`) by its id, as the text its byte
    range cuts from the markdown's UTF-8."""
    raw = (text.get("markdown") or "").encode("utf-8")
    return {block["id"]: raw[block.get("from", 0):block.get("to", 0)].decode("utf-8", "replace")
            for block in text.get("blocks") or []}


def verify(args):
    """With --base, reads back through the local server every item production answered, and holds
    what the card reads of it to production's read: an issue's status, assignee, claim holder and
    children's statuses; the stored markdown of a document's version, which the card's body is cut
    from; and a comment's and a message's body. With --blocks, holds each block's stored text
    (document_block_texts), which the card reads a hit's passage by, to production's, from the
    database's own rows as the server left them: no route serves those rows, and the text route
    renders the document service's tree, which a slice of production does not hold."""
    items = jsonl(os.path.join(args.corpus, "items.jsonl"))
    problems, checked, unread = [], {}, 0
    stored = None
    if args.blocks:
        stored = {}
        with open(args.blocks, encoding="utf-8") as rows:
            for row in json.load(rows) or []:
                stored.setdefault(row["a"], {})[row["b"]] = row["t"]

    def read_back(path):
        status, local = request("GET", args.base + path, args.person)
        if status != 200:
            problems.append("%s answered %d" % (path, status))
            return None
        return local

    for item in items:
        kind, ident, read = item["kind"], item["id"], item["read"]
        quoted = urllib.parse.quote(ident)
        if kind == "document" and stored is not None:
            theirs, ours = block_texts(item["text"]), stored.get(ident, {})
            differ = [block for block, text in theirs.items() if ours.get(block) != text]
            if differ:
                problems.append("document %s: %d of its %d stored blocks differ from production's (first: %s)"
                                % (ident, len(differ), len(theirs), differ[0]))
            checked["block"] = checked.get("block", 0) + len(theirs) - len(differ)
        if not args.base:
            continue
        if kind == "issue":
            local = read_back("/api/v1/issues/" + quoted)
            if local is None:
                continue
            for field, of in (("status", lambda r: r.get("status")), ("assignee", lambda r: r.get("assignee")),
                              ("claim holder", lambda r: ((r.get("claim") or {}).get("actor") or {}).get("id")),
                              ("children", lambda r: sorted((c.get("key"), c.get("status")) for c in r.get("children") or []))):
                if of(local) != of(read):
                    problems.append("issue %s: %s is %r locally and %r in production" % (ident, field, of(local), of(read)))
        elif kind == "document":
            local = read_back("/api/v1/artifacts/%s/versions/%d" % (quoted, int(item["text"].get("version") or 1)))
            if local is None:
                continue
            if local.get("markdown") != item["text"].get("markdown"):
                problems.append("document %s: its stored markdown differs from production's" % ident)
        elif kind in ("comment", "message"):
            local = read_back("/api/v1/%ss/%s" % (kind, quoted))
            if local is None:
                continue
            if (local.get(kind) or {}).get("body") != (read.get(kind) or {}).get("body"):
                problems.append("%s %s: its body differs from production's" % (kind, ident))
        elif kind == "ask":
            # The ask read loads the ask's history of events, which the slice does not hold; the
            # card reads an ask's question, options and answer from its row alone.
            unread += 1
            continue
        else:
            continue
        checked[kind] = checked.get(kind, 0) + 1
    print("read back: %s; %d differ; %d asks not read back (their read needs their events)"
          % (json.dumps(checked, sort_keys=True), len(problems), unread))
    for problem in problems[:40]:
        print("  " + problem)
    if problems or not checked:
        unknown("the loaded corpus does not read back as production answered it" if problems
                else "no item was read back")


# --- ask: the card's runs ------------------------------------------------------------------------


def number(fields, key):
    """The whole number fields' key holds, a JSON line's integer or a text line's decimal digits;
    None for any other value, a JSON true or 1.9 among them."""
    value = fields.get(key) if fields else None
    if isinstance(value, int) and not isinstance(value, bool):
        return value
    if isinstance(value, str) and value.isascii() and value.isdigit():
        return int(value)
    return None


def read_stream(args, run, started):
    """The run's frames, read as a page reads them; times are ms from just before the POST."""
    if args.delay_first_text:
        time.sleep(args.delay_first_text / 1000)
    req = urllib.request.Request(args.base + "/api/v2/going-requests/%s/stream" % run)
    req.add_header("X-Dispatch-User", args.person)
    req.add_header("Accept", "text/event-stream")
    seen = {"first_text_ms": None, "end_ms": None, "texts": [], "cited": [], "terminal": None, "code": None}
    event, data = "", []
    with urllib.request.urlopen(req, timeout=args.window_ms / 1000 + 60) as stream:
        for raw in stream:
            line = raw.decode("utf-8").rstrip("\r\n")
            if line.startswith("event:"):
                event = line[len("event:"):].strip()
                continue
            if line.startswith("data:"):
                data.append(line[len("data:"):].strip())
                continue
            if line or not event:
                continue
            elapsed = int((time.monotonic() - started) * 1000)
            payload = json.loads("\n".join(data) or "{}")
            if event == "replace":
                seen["first_text_ms"], seen["texts"], seen["cited"] = None, [], []
            elif event == "text":
                if seen["first_text_ms"] is None:
                    seen["first_text_ms"] = elapsed
                seen["texts"].append(payload.get("text", ""))
            elif event == "item":
                seen["cited"].append({key: payload.get(key) for key in ("kind", "id", "title", "href")})
            elif event in ("end", "error"):
                seen["terminal"], seen["end_ms"] = event, elapsed
                seen["code"] = payload.get("code")
                break
            event, data = "", []
    return seen


def log_lines(path, offset, run, wait_seconds=10):
    """The run's record, the steps line logged before it, and the frozen seed the server logged it
    served the run, read from offset on."""
    deadline = time.monotonic() + wait_seconds
    while True:
        record, steps, seed = None, None, None
        if os.path.exists(path):
            with open(path, encoding="utf-8", errors="replace") as log:
                log.seek(offset)
                for line in log:
                    fields = line_fields(line.rstrip("\n")) or {}
                    message = fields.get("message")
                    if message == STEPS:
                        steps = fields
                    elif message == SEED and fields.get("run") == run:
                        seed = fields
                    elif message == RECORD and fields.get("run") == run:
                        record = fields
                        break
        if record is not None or time.monotonic() > deadline:
            return record, steps, seed
        time.sleep(0.2)


def observations(record, steps):
    """What the run's record and its steps line say, a field the build does not log being null."""
    names = [step.strip().split(" ")[0] for step in (steps or {}).get("steps", "").split(";") if step.strip()]
    logged = record or {}
    return {
        "build": logged.get("build") or None,
        "server_first_text_ms": number(record, "first_text_ms"),
        "server_whole_ms": number(record, "whole_ms"),
        "input_tokens": number(record, "input_tokens"),
        "output_tokens": number(record, "output_tokens"),
        "cache_read_tokens": number(record, "cache_read_tokens"),
        "cache_write_tokens": number(record, "cache_write_tokens"),
        "thinking_tokens": number(record, "thinking_tokens"),
        "first_call_input_tokens": number(record, "first_call_input_tokens"),
        "first_call_cache_read_tokens": number(record, "first_call_cache_read_tokens"),
        "first_call_cache_write_tokens": number(record, "first_call_cache_write_tokens"),
        "seed_body_chars": [int(size) for size in logged["seed_body_chars"].split(",") if size]
        if "seed_body_chars" in logged else None,
        "model_calls": number(record, "model_calls") if "model_calls" in logged else number(steps, "calls"),
        "searches": number(record, "searches") if "searches" in logged
        else (sum(1 for name in names if name.startswith("search")) if steps else None),
        "observed_from": "record" if "model_calls" in logged else ("steps log" if steps else None),
        "steps": (steps or {}).get("steps"),
    }


def run_line(args, question, attempt):
    frozen = args.frozen[(question["project"], question["words"])]
    line = {"kind": question["kind"], "project": question["project"], "words": question["words"], "try": attempt,
            "build": args.build or None, "run": None, "outcome": "failed", "code": None, "text": "",
            "first_text_ms": None, "end_ms": None, "cited": [], "where": frozen.get("where"),
            "seed_read": None, "seed_read_at": None, "seed_took_ms": None, "seed_hits": None}
    offset = os.path.getsize(args.server_log) if os.path.exists(args.server_log) else 0
    started = time.monotonic()
    body = {"words": question["words"]}
    if question["project"]:
        body["project"] = question["project"]
    status, answer = request("POST", args.base + "/api/v2/going-requests", args.person, body)
    if status != 201 or not isinstance(answer, dict) or not answer.get("id"):
        line["code"] = "POST_%d" % status
        line["end_ms"] = int((time.monotonic() - started) * 1000)
        return line
    line["run"] = answer["id"]
    seen = read_stream(args, answer["id"], started)
    line.update({"outcome": "answered" if seen["terminal"] == "end" else "failed", "code": seen["code"],
                 "text": "".join(seen["texts"]), "first_text_ms": seen["first_text_ms"], "end_ms": seen["end_ms"],
                 "cited": seen["cited"]})
    record, steps, seed = log_lines(args.server_log, offset, answer["id"])
    # The seed is the frozen read the server logged it served this run, not one worked out from
    # the try: a run that searched the words twice, or a server that served another, shows.
    served = number(seed, "read")
    if served is not None and 1 <= served <= len(frozen["reads"]):
        read = frozen["reads"][served - 1]
        line.update({"seed_read": served, "seed_read_at": read.get("read_at"), "seed_took_ms": read["answer"].get("took_ms"),
                     "seed_hits": [{key: hit.get(key) for key in ("kind", "id", "href")}
                                   for hit in read["answer"].get("results", [])]})
    observed = observations(record, steps)
    observed["build"] = observed["build"] or args.build or None
    # The held seed is the seeding search step the steps line names, the time the server held the
    # frozen answer.
    seeding = re.match(r"\s*search (\d+)-(\d+)", observed.get("steps") or "")
    observed["held_seed_ms"] = int(seeding.group(2)) - int(seeding.group(1)) if seeding else None
    line.update(observed)
    return line


def middle(values, unit=""):
    values = [value for value in values if value is not None]
    if not values:
        return "UNKNOWN"
    return "median %d%s, p90 %d%s, max %d%s" % (statistics.median(values), unit, percentile(values, 0.9), unit,
                                               max(values), unit)


def frozen_of(path, questions):
    """The frozen search file at path, by project and words, and each way it cannot seed the
    questions: what the server refuses at boot (LoadGoingFrozenSearch: a line with no words or no
    read, a degraded read, a read whose took_ms is missing or below zero, a question named twice),
    and a question it holds no answer to."""
    frozen, problems = {}, []
    for row in jsonl(path):
        key = (row.get("project", ""), row.get("words") or "")
        reads = row.get("reads") or []
        if not key[1].strip():
            problems.append("a frozen line names no words")
        elif key in frozen:
            problems.append("the frozen search names %r twice" % key[1])
        elif not reads:
            problems.append("the frozen search holds no read of %r" % key[1])
        elif any((read.get("answer") or {}).get("degraded") for read in reads):
            problems.append("a frozen read of %r is degraded" % key[1])
        elif any(not isinstance((read.get("answer") or {}).get("took_ms"), int) or read["answer"]["took_ms"] < 0
                 for read in reads):
            problems.append("a frozen read of %r has no took_ms of zero or more" % key[1])
        frozen[key] = row
    for question in questions:
        if (question["project"], question["words"]) not in frozen:
            problems.append("the frozen search holds no answer to %r" % question["words"])
    return frozen, problems


def check_seeds(args):
    """ask's check before it starts a server: the questions are read, and the frozen search can seed
    each of them as the server would take it."""
    questions = questions_of(args.questions)
    if not questions:
        unknown("no question read from %s" % args.questions)
    _, problems = frozen_of(args.frozen_hits, questions)
    if problems:
        unknown("the corpus cannot seed every question: " + "; ".join(problems))


def ask(args):
    questions = questions_of(args.questions)
    if not questions:
        unknown("no question read from %s" % args.questions)
    args.frozen, problems = frozen_of(args.frozen_hits, questions)
    if problems:
        unknown("the corpus cannot seed every question: " + "; ".join(problems))
    print("seeds: production's frozen search answers (%s); every other search is the local server's, keyword-only"
          % args.frozen_hits)
    lines = []
    with open(os.path.join(args.out, "runs.jsonl"), "w", encoding="utf-8") as kept:
        for question in questions:
            for attempt in range(1, args.tries + 1):
                line = run_line(args, question, attempt)
                kept.write(json.dumps(line) + "\n")
                kept.flush()
                lines.append(line)
    waits = [line["first_text_ms"] if line["outcome"] == "answered" and line["first_text_ms"] is not None
             else args.window_ms for line in lines]
    failed = sum(1 for line in lines if line["outcome"] != "answered")
    p50, p90 = percentile(waits, 0.5), percentile(waits, 0.9)
    print("runs: %s" % os.path.join(args.out, "runs.jsonl"))
    print("first text: p50 %d ms, p90 %d ms over %d runs (a failed run counted as %d ms); failed runs: %d"
          % (p50, p90, len(lines), args.window_ms, failed))
    print("model calls per run: %s" % middle([line.get("model_calls") for line in lines]))
    print("searches per run: %s" % middle([line.get("searches") for line in lines]))
    print("input tokens per run: %s" % middle([line.get("input_tokens") for line in lines]))
    print("first call's input tokens: %s" % middle([line.get("first_call_input_tokens") for line in lines]))
    print("thinking tokens per run: %s" % middle([line.get("thinking_tokens") for line in lines]))
    bodies = [line["seed_body_chars"] for line in lines if line.get("seed_body_chars") is not None]
    print("seed bodies: %s" % ("UNKNOWN" if not bodies else "largest %d characters, largest seed %d characters"
                               % (max((max(b) for b in bodies if b), default=0), max(sum(b) for b in bodies))))
    print("ready-made non-answers: %d" % sum(1 for line in lines if READY_MADE.search(line["text"] or "")))
    # modelrun.Log writes a count the provider never reported as 0, so an answered run whose input
    # or output tokens are 0 reported none, which is no measurement of it.
    lacking = [line for line in lines if line["end_ms"] is None or line.get("input_tokens") is None
               or line.get("output_tokens") is None or line.get("held_seed_ms") is None or line.get("seed_read") is None
               or (line["outcome"] == "answered" and not (line.get("input_tokens") and line.get("output_tokens")))]
    if lacking:
        unknown("%d of %d runs lack a time, their held seed, the frozen read the server served them or their input and "
                "output tokens (first: %s try %d)" % (len(lacking), len(lines), lacking[0]["words"], lacking[0]["try"]))
    # The first text's two parts: the held seed, production's search time the seeding step waited,
    # which no change to the card's answer moves, and the answer's part, the rest.
    seeds = [line["held_seed_ms"] for line in lines]
    parts = [wait - seed for wait, seed in zip(waits, seeds)]
    part_p90 = percentile(parts, 0.9)
    print("held seed: p50 %d ms, p90 %d ms; first text less the held seed: p50 %d ms, p90 %d ms"
          % (percentile(seeds, 0.5), percentile(seeds, 0.9), percentile(parts, 0.5), part_p90))
    if args.need_thinking:
        thoughtless = [line for line in lines if line.get("thinking_tokens") is None]
        if thoughtless:
            unknown("%d of %d runs lack their thinking tokens" % (len(thoughtless), len(lines)))
    if args.bar is not None:
        if p90 > args.bar:
            if part_p90 <= args.answer_share:
                print("the held seed puts it over the bar: first text less the held seed has p90 %d ms, "
                      "within the answer's share of %d ms" % (part_p90, args.answer_share))
            else:
                print("the answer's part is over its share: first text less the held seed has p90 %d ms, "
                      "above the answer's share of %d ms" % (part_p90, args.answer_share))
            print("FAIL: first text p90 %d ms is above the bar of %d ms" % (p90, args.bar))
            sys.exit(1)
        print("PASS: first text p90 %d ms is at most the bar of %d ms" % (p90, args.bar))


# --- grade-file and score ------------------------------------------------------------------------


def escape(text):
    return (text or "").replace("\\", "\\\\").replace("\t", "\\t").replace("\n", "\\n")


def runs_of(paths):
    found = {}
    for path in paths:
        with open(path, encoding="utf-8") as lines:
            for index, line in enumerate(lines, 1):
                if line.strip():
                    found["%s:%d" % (os.path.realpath(path), index)] = json.loads(line)
    return found


def grade_file(args):
    args.out = args.out or tempfile.mkdtemp(prefix="card-questions.")
    os.makedirs(args.out, exist_ok=True)
    runs = runs_of(args.runs)
    rows = [(source, run["words"], shown(run["text"], run.get("cited")), "") for source, run in runs.items()]
    rows += [("control:%d" % index, words, shown(text, cited), grade)
             for index, (words, text, cited, grade) in enumerate(CONTROLS, 1)]
    random.SystemRandom().shuffle(rows)
    ids = set()
    with open(os.path.join(args.out, "grading.tsv"), "w", encoding="utf-8") as grading, \
            open(os.path.join(args.out, "grading-key.tsv"), "w", encoding="utf-8") as key:
        for source, words, text, grade in rows:
            ident = secrets.token_hex(4)
            while ident in ids:
                ident = secrets.token_hex(4)
            ids.add(ident)
            grading.write("%s\t%s\t%s\n" % (ident, escape(words), escape(text)))
            key.write("%s\t%s\t%s\n" % (ident, source, grade))
    print("grading: %s (%d answers, %d controls)" % (os.path.join(args.out, "grading.tsv"), len(runs), len(CONTROLS)))
    print("key: %s" % os.path.join(args.out, "grading-key.tsv"))


def score(args):
    runs = runs_of(args.files[:-1])
    grades_path = args.files[-1]
    key_path = args.key or os.path.join(os.path.dirname(os.path.abspath(grades_path)), "grading-key.tsv")
    grades = {}
    with open(grades_path, encoding="utf-8") as rows:
        for row in rows:
            cells = row.rstrip("\n").split("\t")
            if len(cells) >= 2 and cells[0].strip():
                grades[cells[0].strip()] = cells[1].strip()
    problems, by_kind = [], {}
    with open(key_path, encoding="utf-8") as rows:
        for row in rows:
            ident, source, expected = (row.rstrip("\n").split("\t") + ["", ""])[:3]
            grade = grades.get(ident)
            if grade not in GRADES:
                problems.append("%s is graded %r" % (ident, grade))
                continue
            if source.startswith("control:"):
                if grade != expected:
                    problems.append("control %s (%s) is graded %s where it must grade %s"
                                    % (source, ident, grade, expected))
                continue
            if source not in runs:
                problems.append("%s names %s, which no runs file given holds" % (ident, source))
                continue
            by_kind.setdefault(runs[source]["kind"], []).append(grade)
    if problems:
        unknown("the reader cannot be trusted to tell a useful answer from another: " + "; ".join(problems))
    every = [grade for kind in by_kind.values() for grade in kind]
    useful = sum(1 for grade in every if grade != "nothing")
    print("useful %d of %d (%.1f%%)" % (useful, len(every), 100.0 * useful / max(1, len(every))))
    for kind in sorted(by_kind):
        kind_grades = by_kind[kind]
        print("%s: useful %d of %d; answers %d, points %d, nothing %d" % (
            kind, sum(1 for grade in kind_grades if grade != "nothing"), len(kind_grades),
            kind_grades.count("answers"), kind_grades.count("points"), kind_grades.count("nothing")))


def main():
    parser = argparse.ArgumentParser(prog="card-questions.sh")
    commands = parser.add_subparsers(dest="command", required=True)
    reading = commands.add_parser("read")
    reading.add_argument("--questions", required=True)
    reading.add_argument("--meaning-query", required=True)
    reading.add_argument("--meaning-hit", required=True)
    reading.add_argument("--meaning-project", default="")
    reading.add_argument("--reads", type=int, default=3)
    reading.add_argument("--out", default=None)
    loading = commands.add_parser("load-plan")
    loading.add_argument("--corpus", required=True)
    planning = commands.add_parser("plan-sql")
    planning.add_argument("--plan", required=True)
    verifying = commands.add_parser("verify")
    verifying.add_argument("--corpus", required=True)
    verifying.add_argument("--base")
    verifying.add_argument("--person", default="card-questions@example.test")
    verifying.add_argument("--blocks")
    checking = commands.add_parser("check-seeds")
    checking.add_argument("--questions", required=True)
    checking.add_argument("--frozen-hits", required=True)
    asking = commands.add_parser("ask")
    asking.add_argument("--base", required=True)
    asking.add_argument("--server-log", required=True)
    asking.add_argument("--questions", required=True)
    asking.add_argument("--frozen-hits", required=True)
    asking.add_argument("--tries", type=int, default=3)
    asking.add_argument("--person", default="card-questions@example.test")
    asking.add_argument("--build", default="")
    asking.add_argument("--window-ms", type=int, default=30000)
    asking.add_argument("--bar", type=int)
    # The answer's share of the bar: the bar less the median of production's search once its speed
    # work is live (INFRA-8556, 2,000 ms), against which a slow first text is split.
    asking.add_argument("--answer-share", type=int, default=3000)
    asking.add_argument("--delay-first-text", type=int, default=0)
    asking.add_argument("--need-thinking", action="store_true")
    asking.add_argument("--out", required=True)
    grading = commands.add_parser("grade-file")
    grading.add_argument("--out", default=None)
    grading.add_argument("runs", nargs="+")
    scoring = commands.add_parser("score")
    scoring.add_argument("--key")
    scoring.add_argument("files", nargs="+")
    args = parser.parse_args()
    if args.command == "score" and len(args.files) < 2:
        parser.error("score needs at least one runs file and the grades file")
    # A harness that fails measures nothing: any failure is UNKNOWN (exit 2), never a bar missed
    # (exit 1), which only ask's bar check exits with.
    try:
        {"read": read_corpus, "load-plan": load_plan, "plan-sql": plan_sql, "verify": verify, "check-seeds": check_seeds,
         "ask": ask, "grade-file": grade_file, "score": score}[args.command](args)
    except Exception as failed:  # pylint: disable=broad-exception-caught
        unknown("%s failed: %r" % (args.command, failed))


main()
