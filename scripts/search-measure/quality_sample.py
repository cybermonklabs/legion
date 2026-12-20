#!/usr/bin/env python3
"""Sample a new set version's agent and people's queries, before its freeze (INFRA-4896 R1).

`agent` reads the `dispatch search` calls of the transcript store after a time, chooses them by
query class and host, and writes one part (a) row for each, with the items the agent opened next.
`people` turns a reviewed list of people's queries, each with its source and the item meant, into
part (b) rows. Both write rows in the set's schema without a pool, as quality_candidates.py writes
part (c); the freeze adds the pools and grades. Each id is derived from its source's id, so the
fixed hash that holds out half of each part (quality_set.held_out) is chosen by no one.

The rows hold query text, so they go to a private file and to the set's issue, never to this
repository.
"""

import argparse
import gzip
import hashlib
import json
import re
import shlex
import subprocess
import sys
import tempfile
import time
from collections import defaultdict
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from pathlib import Path
from urllib.parse import urlencode

from dispatch_read import DispatchRefused, ReadOnlyDispatch, SEARCH_USER_AGENT
from quality_dispatch import ItemReads, SetArtifacts, write_artifact
from quality_freeze_judge import FreezeCheckpoint, grade_pairs, sample_records
from quality_gate import case_wordings, fold_query
from quality_judge import (
    DEFAULT_KEY_ENV, DEFAULT_WORKERS, Judge, _sample_pairs, check_judging, kappa_text, parse_models_under_test,
)
from quality_run import search_parameters
from quality_score import ScoreRefused
from quality_set import (
    REFERENCE_SET_ISSUE, ClassRule, Query, QuerySet, SetRefused, classify, held_out, read_set, read_set_header,
)

# The reads an agent makes this long after a search, and before its next search, are what it opened
# from that search.
OPEN_WINDOW = timedelta(minutes=30)
# The thinking or reply text read before a search, as version 2's context keeps it: its last 600
# characters, from at most this long before the call.
BEFORE_CHARS = 600
BEFORE_WINDOW = timedelta(minutes=10)

_ISSUE_KEY = re.compile(r"[A-Z][A-Z0-9]*-[0-9]+")
_REF = re.compile(r"dispatch://([A-Z][A-Z0-9]*(?:-\d+)?)(/.*)?$")
_REF_ID = re.compile(r"/(comment|message|ask)/([0-9a-f-]{36})")
_SAFE_ID = re.compile(r"[A-Za-z0-9_.:-]+")
_UNEXPANDED = re.compile(r"[$`]")
# The words that may come before `dispatch` in one simple command and still run it.
_WRAPPERS = frozenset(("timeout", "env", "nice", "command", "time", "exec", "nohup"))
_WRAPPER_ARG = re.compile(r"-[A-Za-z]+|[0-9]+[smhd]?|[A-Za-z_][A-Za-z0-9_]*=.*")
_CONTROL = frozenset(";&|()<>\n")
_VALUE_FLAGS = {
    "search": {"--query", "--query-file", "--project", "--project-file", "--kind", "--limit", "--offset", "--as-of",
               "--as-of-file"},
    "read": {"--issue", "--ref", "--issue-file", "--ref-file", "--events", "--limit"},
    "doc-read": {"--issue", "--ref", "--artifact", "--version", "--project"},
    "api": {"--path", "--method", "--body", "--body-file"},
}
_SWITCHES = {"--help", "--dry-run", "--blocks", "--events", "--json", "--include-verification"}


@dataclass(frozen=True)
class AgentCall:
    """One bash call of the transcript store, as `agent` reads it."""

    session_id: str
    call_id: str
    host: str
    started_at: str
    command: str
    intent: str = ""


@dataclass(frozen=True)
class Later:
    """A bash call of the same session after a chosen search."""

    call_id: str
    started_at: str
    command: str


@dataclass(frozen=True)
class Chosen:
    """A chosen search: its call, the query it sent, its project filter and how many calls sent it."""

    call: AgentCall
    query: str
    project: str | None
    matches: int = 1


def _time(text):
    return datetime.fromisoformat(text.replace("Z", "+00:00"))


def _tokens(command):
    lexer = shlex.shlex(command, posix=True, punctuation_chars="".join(sorted(_CONTROL)))
    lexer.whitespace = " \t\r"
    lexer.whitespace_split = True
    return list(lexer)


def _is_control(token):
    return bool(token) and set(token) <= _CONTROL


def _invocations(command, subcommand):
    """The flags of each `dispatch <subcommand>` that the shell runs in command, as (flags, ok).

    ok is False where a flag is one the parser does not know or a value is missing. A command the
    shell could not split (an unclosed quote) gives none.
    """
    try:
        tokens = _tokens(command)
    except ValueError:
        return []
    found = []
    for index in range(len(tokens) - 1):
        if tokens[index] != "dispatch" or tokens[index + 1] != subcommand:
            continue
        start = index
        while start > 0 and not _is_control(tokens[start - 1]):
            start -= 1
        prefix = tokens[start:index]
        if prefix and (prefix[0] not in _WRAPPERS or not all(_WRAPPER_ARG.fullmatch(t) for t in prefix[1:])):
            continue
        flags, ok, position = defaultdict(list), True, index + 2
        while position < len(tokens) and not _is_control(tokens[position]):
            token = tokens[position]
            name, equals, value = token.partition("=")
            if token in _SWITCHES:
                flags[token].append("")
                position += 1
            elif equals and name in _VALUE_FLAGS[subcommand]:
                flags[name].append(value)
                position += 1
            elif token in _VALUE_FLAGS[subcommand]:
                if position + 1 >= len(tokens) or _is_control(tokens[position + 1]):
                    ok = False
                    break
                flags[token].append(tokens[position + 1])
                position += 2
            elif token.startswith("-"):
                ok = False
                break
            else:
                break
        found.append((flags, ok))
    return found


def search_invocations(command):
    """Each `dispatch search` in command that names the text it asked: {"query", "project"}.

    A search is left out when its query or project comes from a file or a shell variable, when it
    pages past the first page, reads a past time, prints help or only checks its arguments.
    """
    searches = []
    for flags, ok in _invocations(command, "search"):
        query, project = flags.get("--query", [None])[-1], flags.get("--project", [None])[-1]
        skip = (not ok or query is None or len(query.strip()) < 2
                or any(name in flags for name in ("--query-file", "--project-file", "--as-of", "--as-of-file",
                                                  "--help", "--dry-run"))
                or flags.get("--offset", ["0"])[-1] != "0"
                or _UNEXPANDED.search(query) or (project is not None and _UNEXPANDED.search(project)))
        if not skip:
            searches.append({"query": query, "project": project})
    return searches


def read_clicks(command):
    """Each read in command, as version 1's clicks: {"type": "issue"|"ref"|"doc"|"api", ...}."""
    clicks = []
    for subcommand in ("read", "doc-read", "api"):
        for flags, ok in _invocations(command, subcommand):
            if not ok:
                continue
            issue, ref = flags.get("--issue", [None])[-1], flags.get("--ref", [None])[-1]
            if ref is not None and (match := _REF.match(ref)) and not _UNEXPANDED.search(ref):
                clicks.append((_position(command, ref), {"type": "ref", "key": match.group(1), "ref": ref}))
            elif subcommand == "read" and issue and _ISSUE_KEY.fullmatch(issue):
                clicks.append((_position(command, issue), {"type": "issue", "key": issue}))
            elif subcommand == "doc-read" and issue and _ISSUE_KEY.fullmatch(issue):
                artifact = flags.get("--artifact", [None])[-1]
                if artifact is None or not _UNEXPANDED.search(artifact):
                    clicks.append((_position(command, issue), {"type": "doc", "key": issue, "artifact": artifact}))
            elif subcommand == "api":
                path = flags.get("--path", [""])[-1]
                if match := re.match(r"/api/v[12]/issues/([A-Z][A-Z0-9]*-[0-9]+)(?:[/?#]|$)", path):
                    clicks.append((_position(command, path), {"type": "api", "key": match.group(1)}))
    return [click for _, click in sorted(clicks, key=lambda pair: pair[0])]


def _position(command, value):
    return command.find(value)


def _norm_slug(slug):
    slug = (slug or "").strip().lower()
    out = {slug, slug.replace(".", "-")}
    if slug in ("spec", "spec.md", "spec-md"):
        out |= {"spec", "spec.md"}
    if slug in ("plan", "plan.md", "plan-md"):
        out |= {"plan-md", "plan.md", "plan"}
    if not slug.endswith("-md") and "." not in slug:
        out.add(slug + "-md")
    return out


def _result_key(result):
    prefix = "doc" if result["kind"] == "document" else result["kind"]
    return f"{prefix}:{result['id']}"


def click_items(clicks, results):
    """Version 1's item keys for a query's clicks, and the document slugs no result resolved.

    The rules of INFRA-4896's evallib.py click_items, so the keys match version 2's: an issue or
    api click is the issue; a link to a comment, message or ask is that item; a document is the
    search result of its owner with its slug or name, else docslug:KEY/slug. A link to a project
    with no item names nothing.
    """
    items, needs = [], []
    for click in clicks:
        key = click["key"]
        if click["type"] in ("issue", "api"):
            items.append("issue:" + key)
            continue
        if click["type"] == "ref":
            ref = click.get("ref") or ""
            if match := _REF_ID.search(ref):
                items.append(f"{match.group(1)}:{match.group(2)}")
                continue
            match = re.search(r"/artifact/([^/#?@\s]+)", ref) or re.search(r"/(spec|plan)\b", ref)
            if not match:
                if "-" in key:
                    items.append("issue:" + key)
                continue
            slug = match.group(1)
        else:
            slug = click.get("artifact") or "spec"
        names = _norm_slug(slug)
        hit = next((result for result in results
                    if result["kind"] == "document" and result.get("owner_key") == key
                    and ((result.get("artifact_slug") or "").lower() in names
                         or (result.get("artifact_name") or "").lower() in names)), None)
        if hit:
            items.append(_result_key(hit))
        else:
            item = f"docslug:{key}/{slug}"
            items.append(item)
            needs.append({"item": item, "kind": "docslug", "owner_key": key, "slug": slug})
    return list(dict.fromkeys(items)), list({need["item"]: need for need in needs}.values())


def ref_item(ref):
    """Version 1's item key for a person's dispatch:// link (evallib.py ref_item), or None."""
    match = _REF.match(ref.strip())
    if not match:
        return None
    key, rest = match.group(1), match.group(2) or ""
    if found := _REF_ID.search(rest):
        return f"{found.group(1)}:{found.group(2)}"
    if found := re.search(r"/artifact/([^/#?@\s]+)", rest):
        return f"docslug:{key}/{found.group(1)}"
    if rest.startswith("/spec"):
        return f"docslug:{key}/spec"
    if "-" in key:
        return "issue:" + key
    return None


def query_id(prefix, source_id):
    """A query's id, derived from its source's id: its part's letter and 16 hex digits."""
    return f"{prefix}-{hashlib.sha256(source_id.encode()).hexdigest()[:16]}"


def _call_hash(call):
    return hashlib.sha256(call.call_id.encode()).hexdigest()


def _shares(quota, sizes):
    """Split quota over sizes (name -> size) in proportion, by largest remainder, ties by name."""
    total = sum(sizes.values())
    if not total or quota <= 0:
        return {name: 0 for name in sizes}
    exact = {name: quota * size / total for name, size in sizes.items()}
    shares = {name: int(value) for name, value in exact.items()}
    left = quota - sum(shares.values())
    for name in sorted(sizes, key=lambda name: (-(exact[name] - shares[name]), name))[:left]:
        shares[name] += 1
    return shares


def choose_calls(calls, rule, *, size, class_floor, after, leave_out):
    """Choose size searches by class and host, each class at least class_floor where it has them.

    Only calls after the time after count. A query whose folded text (quality_gate.fold_query) is
    one of leave_out's, or another chosen query's, is not chosen twice: of the calls that sent one
    folded text, the call whose id hashes lowest stands. Within a stratum, calls are taken in the
    order of their ids' hashes, so the text decides no choice.
    """
    after_time = _time(after)
    left_out = {fold_query(text) for text in leave_out}
    by_text = {}
    counts = defaultdict(int)
    for call in calls:
        if _time(call.started_at) <= after_time:
            continue
        searches = search_invocations(call.command)
        if not searches:
            continue
        query, project = searches[0]["query"], searches[0]["project"]
        folded = fold_query(query)
        if not folded or folded in left_out:
            continue
        counts[folded] += 1
        if folded not in by_text or _call_hash(call) < _call_hash(by_text[folded].call):
            by_text[folded] = Chosen(call, query, project)
    candidates = [Chosen(c.call, c.query, c.project, counts[folded]) for folded, c in by_text.items()]
    strata = defaultdict(lambda: defaultdict(list))
    for candidate in candidates:
        strata[classify(candidate.query, rule)][candidate.call.host].append(candidate)
    available = {name: sum(len(calls) for calls in hosts.values()) for name, hosts in strata.items()}
    floors = {name: min(class_floor, count) for name, count in available.items()}
    spare = _shares(size - sum(floors.values()), {name: available[name] - floors[name] for name in available})
    chosen = []
    for name in sorted(strata):
        hosts = strata[name]
        quota = min(available[name], floors[name] + spare[name])
        for host, share in sorted(_shares(quota, {host: len(calls) for host, calls in hosts.items()}).items()):
            chosen.extend(sorted(hosts[host], key=lambda c: _call_hash(c.call))[:share])
    return sorted(chosen, key=lambda c: _call_hash(c.call))


def opened_next(search, later):
    """The clicks of the reads after search, before the session's next search, within OPEN_WINDOW.

    A read in the search's own command was written before its results came back, so it is not one.
    """
    start = _time(search.started_at)
    clicks = []
    for call in sorted(later, key=lambda c: c.started_at):
        at = _time(call.started_at)
        if at <= start:
            continue
        if at - start > OPEN_WINDOW or _invocations(call.command, "search"):
            break
        for click in read_clicks(call.command):
            if click not in clicks:
                clicks.append(click)
    return clicks


def agent_rows(chosen, later, before, rule):
    """Part (a) rows for the chosen searches, without a pool.

    later maps a session id to its later calls (Later), and before a call id to the thinking or
    reply text the agent wrote before it.
    """
    rows = []
    for pick in chosen:
        call = pick.call
        qid = query_id("a", f"{call.session_id}/{call.call_id}")
        opened, _ = click_items(opened_next(call, later.get(call.session_id, [])), [])
        text = f"Intent: {call.intent}"
        if before.get(call.call_id):
            text += f"\nBefore the search: {before[call.call_id][-BEFORE_CHARS:]}"
        rows.append({
            "id": qid, "part": "a", "text": pick.query, "cut": False, "class": classify(pick.query, rule),
            "filters": {"project": pick.project}, "caller": "agent", "host": call.host, "held_out": held_out(qid),
            "opened": opened, "unreadable": [],
            "context": {"text": text, "found": True, "session_id": call.session_id, "call_id": call.call_id,
                        "called_at": call.started_at, "matches": pick.matches},
            "asked_at": call.started_at, "source": f"transcript call {call.session_id}/{call.call_id}",
        })
    return rows


def people_rows(sources, rule):
    """Part (b) rows from reviewed sources, without a pool.

    Each source is {"source": a dispatch:// link to the comment, message or ask that holds the
    query, "asked_at", "text", "named": dispatch:// links to the items meant}. The id is derived
    from the source's item id.
    """
    rows = []
    for source in sources:
        found = _REF_ID.search(source.get("source") or "")
        if not found or not (source.get("source") or "").startswith("dispatch://"):
            raise ValueError(f"source {source.get('source')!r}: expected a dispatch:// link to a comment, message or ask")
        named = [ref_item(ref) for ref in source.get("named") or []]
        if not named or None in named:
            raise ValueError(f"source {source['source']}: each named item must be a dispatch:// link to an item")
        qid = query_id("p", found.group(2))
        text = source["text"]
        rows.append({
            "id": qid, "part": "b", "text": text, "cut": False, "class": classify(text, rule), "filters": {},
            "caller": "person", "held_out": held_out(qid), "named": named, "unreadable": [],
            "context": {"text": text, "found": True, "source": source["source"]},
            "asked_at": source["asked_at"], "source": source["source"],
        })
    return rows

# The pool of a frozen version: the top this many hits of each search, as version 2's pool holds.
POOL_TOP = 10
REFERENCE_JUDGE = "claude-opus-5-5"


def resolve_docslugs(items, listings):
    """Map each docslug:KEY/slug of items to doc:<id> of KEY's document with that slug or name.

    listings maps an owner key to its artifact list ({"id", "kind", "slug", "name"}). A slug that
    names no document of its owner stays out of the map, and the freeze lists it as unreadable.
    """
    resolved = {}
    for item in items:
        if not item.startswith("docslug:"):
            continue
        key, _, slug = item[len("docslug:"):].partition("/")
        names = _norm_slug(slug)
        match = next((artifact for artifact in listings.get(key, [])
                      if artifact.get("kind") == "doc"
                      and ((artifact.get("slug") or "").lower() in names or (artifact.get("name") or "").lower() in names)),
                     None)
        if match:
            resolved[item] = f"doc:{match['id']}"
    return resolved


def _wanted(row, resolved):
    """A row's opened or named items, each document slug resolved where it can be."""
    return [resolved.get(item, item) for item in row.get("opened") or row.get("named") or []]


def pool_candidates(row, full, keywords, resolved):
    """A query's pool candidates: the top POOL_TOP of each search, then its opened or named items.

    full and keywords are a run's hits ({"kind", "id", "block_id", ...}) in rank order. Each
    candidate maps to its hit, or to None for an opened or named item, each key once.
    """
    candidates = {}
    for hits in (full, keywords):
        for hit in hits[:POOL_TOP]:
            candidates.setdefault(_result_key(hit), hit)
    for item in _wanted(row, resolved):
        candidates.setdefault(item, None)
    return candidates


def judge_candidates(candidates):
    """Keep unresolved document slugs for the unreadable list, not for ItemReads."""
    return {(qid, key): hit for qid, by_key in candidates.items() for key, hit in by_key.items()
            if not key.startswith("docslug:")}


def frozen_rows(drafts, candidates, grades, resolved):
    """The frozen rows: each draft with its pool of graded candidates and its unreadable items.

    candidates and grades map a query id to its candidates (pool_candidates) and to the judge's
    grade of each, None where the judge could not read the item. An opened or named item with no
    grade is listed as unreadable, as version 2's are; a search hit with no grade is left out. A
    part (c) row, which quality_candidates.py writes with no context, gains its text as context.
    """
    rows = []
    for draft in drafts:
        row = dict(draft)
        qid = row["id"]
        query_grades = grades.get(qid, {})
        field_name = "named" if row["part"] == "b" else "opened"
        row[field_name] = _wanted(row, resolved)
        row["pool"] = {key: query_grades[key] for key in candidates.get(qid, {})
                       if query_grades.get(key) is not None}
        row["unreadable"] = [key for key in row[field_name] if key not in row["pool"]]
        row.setdefault("context", {"text": row["text"], "found": True, "source": row["source"]})
        rows.append(row)
    return rows


def freeze_header(class_rule, frozen_at, *, prompt_hash, based_on_sha256):
    """The header of a frozen version 3."""
    return {
        "version": 3, "set": "INFRA-4896 labelled set", "frozen_at": frozen_at,
        "judge_model": REFERENCE_JUDGE, "judge_prompt": "judge-prompt.md", "judge_prompt_hash": prompt_hash,
        "grades": "0 unrelated, 1 related, 2 partly satisfies, 3 exactly what was wanted",
        "held_out_rule": "sha256('infra-4896-set-v1:'+id) even",
        "pool": (f"each query's pool is the top {POOL_TOP} of production's full search and keyword-only search at "
                 "the freeze, and its opened or named items; an opened or named item the judge could not read is "
                 "listed under unreadable and left out of the pool"),
        "class_rule": class_rule,
        "based_on": {"version": 2, "sha256": based_on_sha256},
        "note": ("Version 3 holds no row of version 2: its agent queries were asked after version 2 was frozen, "
                 "its people's queries are the failed searches named on INFRA-4896 and the people's command-bar "
                 "searches with an opened hit, and each id is derived from its source's id (quality_sample.py)."),
    }



class TranscriptStore:
    """Reads the transcript store through `tq sql`, one JSON object a row."""

    def __init__(self, run=subprocess.run):
        self._run = run

    def rows(self, sql):
        done = self._run(["tq", "sql", f"{sql} FORMAT JSONEachRow"], capture_output=True, text=True, check=False)
        if done.returncode:
            raise RuntimeError(f"tq sql exited {done.returncode}: {done.stderr.strip()[-500:]}")
        return [json.loads(line) for line in done.stdout.splitlines() if line.startswith("{")]

    @staticmethod
    def _iso(value):
        return value.replace(" ", "T", 1) + "Z" if value and not value.endswith("Z") else value

    def searches(self, after):
        sql = ("SELECT session_id, call_id, host, toString(started_at) AS at, command, "
               "ifNull(intent, '') AS intent FROM calls WHERE tool = 'bash' "
               f"AND started_at > parseDateTime64BestEffort('{_checked_time(after)}', 3, 'UTC') "
               "AND positionCaseInsensitive(ifNull(command, ''), 'dispatch search') > 0 "
               "ORDER BY rev DESC LIMIT 1 BY session_id, call_id")
        return [AgentCall(row["session_id"], row["call_id"], row["host"], self._iso(row["at"]),
                          row["command"], row["intent"]) for row in self.rows(sql)]

    def _windows(self, chosen, column, before, after):
        clauses = []
        for pick in chosen:
            call = pick.call
            if not _SAFE_ID.fullmatch(call.session_id):
                continue
            at = _time(call.started_at)
            low, high = (at - before).strftime("%Y-%m-%d %H:%M:%S.%f")[:-3], (at + after).strftime(
                "%Y-%m-%d %H:%M:%S.%f")[:-3]
            clauses.append(f"(session_id = '{call.session_id}' AND {column} BETWEEN toDateTime64('{low}', 3, 'UTC') "
                           f"AND toDateTime64('{high}', 3, 'UTC'))")
        return " OR ".join(clauses) or "0"

    def later(self, chosen):
        sql = ("SELECT session_id, call_id, toString(started_at) AS at, command FROM calls WHERE "
               f"tool = 'bash' AND ({self._windows(chosen, 'started_at', timedelta(0), OPEN_WINDOW)}) "
               "ORDER BY rev DESC LIMIT 1 BY session_id, call_id")
        later = defaultdict(list)
        for row in self.rows(sql):
            later[row["session_id"]].append(Later(row["call_id"], self._iso(row["at"]), row["command"] or ""))
        return later

    def before(self, chosen):
        sql = ("SELECT session_id, toString(ts) AS at, text FROM messages WHERE kind IN ('thinking', 'assistant') "
               f"AND ({self._windows(chosen, 'ts', BEFORE_WINDOW, timedelta(0))})")
        by_session = defaultdict(list)
        for row in self.rows(sql):
            by_session[row["session_id"]].append((self._iso(row["at"]), row["text"] or ""))
        out = {}
        for pick in chosen:
            call = pick.call
            earlier = [(ts, text) for ts, text in by_session[call.session_id]
                       if ts <= call.started_at and text.strip()]
            if earlier:
                out[call.call_id] = max(earlier)[1].strip()
        return out


def _checked_time(text):
    _time(text)
    if not re.fullmatch(r"[0-9T:.Z-]+", text):
        raise ValueError(f"expected a UTC time such as 2026-11-29T19:44:51Z, got {text!r}")
    return text


def _write(path, rows):
    Path(path).write_text("".join(json.dumps(row, ensure_ascii=False) + "\n" for row in rows), encoding="utf-8")


def _search_hits(client, row, keywords_only, wait_s=10):
    """A query's top POOL_TOP hits from production's search, and the last error if every try failed."""
    parameters = search_parameters(row["id"], row["text"], row.get("filters") or {}, POOL_TOP,
                                   keywords_only=keywords_only)
    error = None
    for attempt in range(3):
        try:
            body = client.get("/api/v1/search/results?" + urlencode(parameters))
            return [{"kind": hit["kind"], "id": str(hit["id"]), "block_id": hit.get("block_id"),
                     "snippet": hit.get("snippet")} for hit in body.get("results") or []], None
        except DispatchRefused as refused:
            error = str(refused)
            if attempt < 2:
                time.sleep(wait_s)
    return [], error


def _query(row, pool=None):
    return Query(id=row["id"], part=row["part"], text=row["text"], cut=row["cut"], query_class=row["class"],
                 filters=row["filters"], caller=row["caller"], held_out=row["held_out"],
                 unreadable=row.get("unreadable") or [], pool=pool or {}, host=row.get("host"),
                 opened=row.get("opened") or [], named=row.get("named") or [], context=row.get("context"),
                 asked_at=row.get("asked_at"), source=row.get("source"))


def freeze(args):
    """Pool, grade and write a frozen version from the draft rows, and upload it when asked."""
    drafts = [json.loads(line) for path in args.draft for line in Path(path).read_text(encoding="utf-8").splitlines()
              if line.strip()]
    client = ReadOnlyDispatch(user_agent=SEARCH_USER_AGENT)
    artifacts = SetArtifacts(REFERENCE_SET_ISSUE, client)
    prior = artifacts.read_file(artifacts.files[f"set-v{args.based_on}.jsonl.gz"])
    header = freeze_header(read_set_header(prior)["class_rule"],
                           datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
                           prompt_hash=args.prompt_hash, based_on_sha256=hashlib.sha256(prior).hexdigest())
    if args.pool_record:
        header["pool_replay"] = json.loads(Path(args.pool_record).read_text(encoding="utf-8"))
    slugs = {item for row in drafts for item in row.get("opened") or row.get("named") or [] if item.startswith("docslug:")}
    listings = {}
    for key in sorted({item[len("docslug:"):].partition("/")[0] for item in slugs}):
        if _ISSUE_KEY.fullmatch(key):
            listings[key] = client.get(f"/api/v1/issues/{key}/artifacts")
    resolved = resolve_docslugs(slugs, listings)
    pool_file = Path(args.pool_file)
    if pool_file.exists():
        # A rerun after the judge stopped grades the pool the first run searched, not a new one.
        saved = json.loads(pool_file.read_text(encoding="utf-8"))
        candidates, failed = {qid: dict(pairs) for qid, pairs in saved["candidates"].items()}, saved["failed"]
        print(f"read the pool of {len(candidates)} queries from {pool_file}", file=sys.stderr, flush=True)
    else:
        candidates, failed = {}, 0
        for number, row in enumerate(drafts, 1):
            full, full_error = _search_hits(client, row, False)
            keywords, keywords_error = _search_hits(client, row, True)
            failed += bool(full_error) + bool(keywords_error)
            candidates[row["id"]] = pool_candidates(row, full, keywords, resolved)
            time.sleep(args.pace)
            if number % 50 == 0:
                print(f"searched {number} of {len(drafts)} queries", file=sys.stderr, flush=True)
        pool_file.write_text(json.dumps({"failed": failed, "candidates": {
            qid: list(by_key.items()) for qid, by_key in candidates.items()}}), encoding="utf-8")
    missing = {row["id"] for row in drafts} - candidates.keys()
    if missing:
        raise ValueError(f"{pool_file} has no pool for {len(missing)} draft queries; move it aside to search again")
    resolved_rows = frozen_rows(drafts, {}, {}, resolved)
    query_set = QuerySet(header, [_query(row) for row in resolved_rows])
    setup = check_judging(query_set, artifacts, models_under_test=args.model_under_test, sample_data=b"",
                          gateway_url=args.gateway_url, gateway_key_env=args.gateway_key_env, workers=args.workers)
    if not setup.set_judge or setup.prompt.hash != args.prompt_hash:
        raise ValueError(f"the judge prompt on {REFERENCE_SET_ISSUE} is not hash {args.prompt_hash}; nothing graded")
    with tempfile.TemporaryDirectory() as cache, FreezeCheckpoint(args.checkpoint) as checkpoint:
        items = ItemReads(client, cache)
        queries = {query.id: query for query in query_set.queries}
        pairs = judge_candidates(candidates)
        judged = grade_pairs(Judge(setup.model, setup.prompt), items, queries, pairs, setup.gateway,
                             setup.workers, checkpoint)
        grades = defaultdict(dict)
        for (qid, key), grade in judged.grades.items():
            grades[qid][key] = grade
        rows = frozen_rows(drafts, candidates, grades, resolved)
        # The second judge grades the same text for 200 randomly selected pooled pairs.
        original = {(row["id"], key): grade for row in rows for key, grade in row["pool"].items()}
        selected = _sample_pairs(original)
        if len(selected) != 200:
            raise ValueError(f"second judge needs 200 pooled pairs, found {len(selected)}")
        second_pairs = {pair: pairs.get(pair) for pair in selected}
        second = grade_pairs(Judge(setup.second_model, setup.prompt), items, queries, second_pairs, setup.gateway,
                             setup.workers, checkpoint)
        sample = sample_records(second.grades, setup.second_model)
        agreement = kappa_text(original, second.grades)
    data = gzip.compress("".join(json.dumps(line, ensure_ascii=False) + "\n"
                                 for line in [{"meta": header}, *rows]).encode())
    frozen = read_set(data, REFERENCE_SET_ISSUE)
    Path(args.out).write_bytes(data)
    parts = defaultdict(lambda: [0, 0])
    for query in frozen.queries:
        parts[query.part][0] += 1
        parts[query.part][1] += query.held_out
    print(f"Froze version 3 to {args.out}: " + ", ".join(f"part {part} {n} ({held} held out)"
                                                       for part, (n, held) in sorted(parts.items())))
    print(f"{sum(len(query.pool) for query in frozen.queries)} pooled grades, "
          f"{sum(len(query.unreadable) for query in frozen.queries)} unreadable opened or named items, "
          f"{failed} failed searches, {judged.calls + second.calls} judge calls, "
          f"{judged.reused + second.reused} exact-input judgments reused")
    print(f"second judge {setup.second_model}: {agreement}")
    sample_path = Path(args.sample_out)
    sample_path.write_text("".join(json.dumps(row) + "\n" for row in sample), encoding="utf-8")
    if args.upload:
        sample_name = "judge2-sample-v3.jsonl"
        write_artifact(REFERENCE_SET_ISSUE, sample_name, sample_path, token=artifacts.file_token(sample_name))
        name = "set-v3.jsonl.gz"
        write_artifact(REFERENCE_SET_ISSUE, name, Path(args.out), token=artifacts.file_token(name))
        print(f"Uploaded {sample_name} and {name} to {REFERENCE_SET_ISSUE}")



def main(argv=None, store=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    commands = parser.add_subparsers(dest="command", required=True)
    agent = commands.add_parser("agent", help="choose part (a) rows from the transcript store")
    agent.add_argument("--after", required=True, help="the time after which a search counts, such as the last freeze")
    agent.add_argument("--size", type=int, default=330)
    agent.add_argument("--class-floor", type=int, default=50)
    agent.add_argument("--class-rule", required=True, help="a JSON file holding the set header's class_rule")
    agent.add_argument("--leave-out-set", action="append", default=[], metavar="SET.jsonl.gz",
                       help="leave out each query of this frozen set version, by folded text")
    agent.add_argument("--leave-out-cases", action="append", default=[], metavar="CASES.json",
                       help="leave out each scored wording of this ruling-search cases file")
    agent.add_argument("--out", required=True)
    people = commands.add_parser("people", help="turn reviewed people's queries into part (b) rows")
    people.add_argument("--class-rule", required=True)
    people.add_argument("--sources", required=True, help="JSON lines, one reviewed source each")
    people.add_argument("--out", required=True)
    frozen = commands.add_parser("freeze", help="pool, grade and write a frozen version from draft rows")
    frozen.add_argument("--draft", action="append", required=True, metavar="ROWS.jsonl",
                        help="draft rows of one part, from agent, people or quality_candidates.py")
    frozen.add_argument("--based-on", type=int, default=2, help="the frozen version whose class rule this one keeps")
    frozen.add_argument("--prompt-hash", default="6288ad93f06f", help="the judge prompt's hash the set's judge uses")
    frozen.add_argument("--model-under-test", action="append", default=[], required=True,
                        help="the models of the search the pool comes from, so the judges are of other families")
    frozen.add_argument("--gateway-url")
    frozen.add_argument("--gateway-key-env", default=DEFAULT_KEY_ENV)
    frozen.add_argument("--workers", type=int, default=DEFAULT_WORKERS)
    frozen.add_argument("--pace", type=float, default=0.5, help="seconds between two queries' searches")
    frozen.add_argument("--pool-file", required=True, metavar="POOL.json",
                        help="where the searched pool is kept; a rerun reads it and grades the same pool")
    frozen.add_argument("--pool-record", metavar="RECORD.json",
                        help="record a correction to the saved pool in the set header")
    frozen.add_argument("--checkpoint", required=True, metavar="CHECKPOINT.sqlite",
                        help="persist each judgment by query, item and exact filled-prompt hash")
    frozen.add_argument("--sample-out", required=True, metavar="SAMPLE.jsonl",
                        help="where the second judge's 200-pair sample is written")
    frozen.add_argument("--out", required=True)
    frozen.add_argument("--upload", action="store_true", help="upload the frozen version to the set's issue")
    args = parser.parse_args(argv)
    if args.command == "freeze":
        try:
            args.model_under_test = parse_models_under_test(args.model_under_test)
            freeze(args)
        except (ValueError, OSError, RuntimeError, ScoreRefused, SetRefused, DispatchRefused) as error:
            print(error, file=sys.stderr)
            return 1
        return 0

    try:
        rule = ClassRule.parse(json.loads(Path(args.class_rule).read_text(encoding="utf-8")))
        if args.command == "people":
            sources = [json.loads(line) for line in Path(args.sources).read_text(encoding="utf-8").splitlines()
                       if line.strip()]
            rows = people_rows(sources, rule)
        else:
            leave_out = []
            for path in args.leave_out_set:
                prior = read_set(Path(path).read_bytes(), "INFRA-4896")
                leave_out += [query.text for query in prior.queries]
            for path in args.leave_out_cases:
                leave_out += [text for _, text in case_wordings(Path(path).read_bytes(), path)]
            store = store or TranscriptStore()
            calls = store.searches(args.after)
            chosen = choose_calls(calls, rule, size=args.size, class_floor=args.class_floor, after=args.after,
                                  leave_out=leave_out)
            rows = agent_rows(chosen, store.later(chosen), store.before(chosen), rule)
            print(f"{len(calls)} search calls after {args.after}; {len(chosen)} chosen", file=sys.stderr)
        _write(args.out, rows)
        print(f"Wrote {len(rows)} rows to {args.out}", file=sys.stderr)
    except (ValueError, OSError, RuntimeError) as error:
        print(error, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
