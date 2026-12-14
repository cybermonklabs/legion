#!/usr/bin/env python3
"""Run the cases against a Dispatch search route and record where the right answer landed.

usage: DISPATCH_TOKEN_FILE=<file> run_search.py --cases cases.json \\
         --url <dispatch-url> --out $TMPDIR/out.jsonl [--mode full] [--workers 1] [--pace 1]

If FIXTURE_DATABASE_URL is set, case texts come from that database; otherwise they come from
the deployment's read API. The database URL and the bearer from DISPATCH_TOKEN_FILE stay out of
the command line, and psql is given the URL without its password (pg.py).
--token gives a bearer as an argument, for a fixture server's own fixed token alone.

Each case's query is extracted by case_text.py and checked against the descriptor's SHA-256.
A case whose text has moved is refused, never guessed at and never run.
Measured rows do not include the query.

One request at a time (--workers 1) is the latency measurement: a person's search is served
alone. More workers measure recall faster and say nothing about latency.
"""

import argparse
import json
import math
import os
import sys
import threading
import time
import urllib.parse
import uuid
from functools import cache

import pg
from case_text import digest, extract_ask_span, extract_document_span
from dispatch_read import SEARCH_USER_AGENT, DispatchRefused, ReadOnlyDispatch, pmap


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cases", required=True)
    parser.add_argument("--url", required=True, help="the Dispatch server to measure")
    parser.add_argument("--token", default="",
                        help="a fixture server's fixed bearer; else DISPATCH_TOKEN_FILE's contents")
    parser.add_argument("--out", required=True)
    parser.add_argument("--only", default="", help="path to a file holding a JSON list of case ids")
    parser.add_argument("--workers", type=int, default=1)
    parser.add_argument("--mode", choices=("keywords_only", "full"), default="keywords_only",
                        help="measure the keyword path (default) or full search")
    parser.add_argument("--pace", type=float, default=0.0,
                        help="minimum seconds between search starts, including warmup")
    parser.add_argument("--limit", type=int, default=50, help="results per page; a rank past it is absent")
    parser.add_argument("--first-words", type=int, default=0,
                        help="send only each query's first N words: the probe of what a query's "
                             "length costs, since a short query is likelier to match as typed and "
                             "a long one likelier to answer nothing and reach the rarest-words leg")
    parser.add_argument("--warmup", action="store_true",
                        help="run every case once, unrecorded, before the run that is recorded")
    arguments = parser.parse_args()
    if not math.isfinite(arguments.pace) or arguments.pace < 0:
        parser.error("--pace must be a finite, non-negative number")
    fixture_url = os.environ.get("FIXTURE_DATABASE_URL", "")

    with open(arguments.cases) as handle:
        cases = json.load(handle)
    if arguments.only:
        with open(arguments.only) as handle:
            wanted = set(json.load(handle))
        cases = [case for case in cases if case["case_id"] in wanted]

    dispatch = ReadOnlyDispatch(arguments.url, arguments.token or None, user_agent=SEARCH_USER_AGENT)
    if fixture_url:
        queries, refused = resolve(cases, fixture_url)
    else:
        queries, refused = resolve_deployment(cases, dispatch)
    print(f"{len(queries)} cases resolved, {len(refused)} refused", file=sys.stderr)
    for case_id, why in refused[:10]:
        print(f"  refused {case_id}: {why}", file=sys.stderr)
    runnable = [case for case in cases if case["case_id"] in queries]
    if arguments.first_words:
        queries = {case_id: " ".join(query.split()[: arguments.first_words])
                   for case_id, query in queries.items()}

    mode, limit, pace = arguments.mode, arguments.limit, arguments.pace
    pace_lock = threading.Lock()
    last_start = None

    def start_search():
        nonlocal last_start
        if not pace:
            return time.monotonic()
        with pace_lock:
            if last_start is not None:
                remaining = last_start + pace - time.monotonic()
                if remaining > 0:
                    time.sleep(remaining)
            last_start = time.monotonic()
            return last_start

    def search(case):
        return measure(dispatch, case, queries[case["case_id"]], limit, mode, start_search)

    if arguments.warmup:
        print("warming up", file=sys.stderr)
        for case in runnable:
            search(case)
    # Each row is written as its search answers, so a run that is stopped keeps what it measured
    # and a long run can be read while it is still going.
    handle = open(arguments.out, "w")
    lock = threading.Lock()
    written = [0]

    def run(case):
        try:
            row = search(case)
        except Exception as error:  # noqa: BLE001 - one unanswered search is one row, not the run
            # The class and the HTTP status alone: the error's message quotes the request, and a
            # row of the output carries no Dispatch text.
            status = getattr(error, "status", None)
            label = type(error).__name__ + ("" if status is None else f" {status}")
            row = {"case_id": case["case_id"], "kind": case["kind"], "error": label}
            if hasattr(error, "shape"):
                row["shape"] = error.shape
            if getattr(error, "attempts", None):
                row["attempts"] = error.attempts
        row["mode"] = mode
        with lock:
            handle.write(json.dumps(row) + "\n")
            handle.flush()
            written[0] += 1
        return None

    pmap(run, runnable, max(1, arguments.workers), "searches", every=50)
    for case_id, why in refused:
        handle.write(json.dumps({"case_id": case_id, "mode": mode, "refused": why}) + "\n")
    handle.close()
    print(f"{written[0]} runs -> {arguments.out}", file=sys.stderr)


def resolve(cases, dsn):
    """Every case's query, read from the fixture and checked against its hash."""
    documents = {}
    wanted_documents = sorted({
        case["source"]["artifact_id"] for case in cases if case["source"]["kind"] == "document"
    })
    if wanted_documents:
        for row in pg.rows(dsn, """
            select v.artifact_id::text as artifact_id, v.number, v.markdown
              from artifact_versions v
             where v.artifact_id = any(%s::uuid[])""" % literal(wanted_documents)):
            documents[(row["artifact_id"], row["number"])] = row["markdown"]
    asks = {}
    wanted_asks = sorted({case["source"]["ask_id"] for case in cases if case["source"]["kind"] == "ask"})
    if wanted_asks:
        for row in pg.rows(dsn, """
            select k.id::text as id, k.question
              from asks k
             where k.id = any(%s::uuid[])""" % literal(wanted_asks)):
            asks[row["id"]] = row["question"]

    return resolve_queries(
        cases,
        lambda artifact_id, version: (documents.get((artifact_id, version)), None),
        lambda ask_id: (asks.get(ask_id), None),
        "fixture",
    )


def resolve_deployment(cases, dispatch):
    """Read each document version and ask at most once, including refused reads."""
    @cache
    def read(path, kind):
        try:
            answer = dispatch.get(path)
        except DispatchRefused as error:
            return None, error.status
        return (answer["markdown"] if kind == "document" else answer["ask"]["question"]), None

    def document(artifact_id, version):
        return read(f"/api/v1/artifacts/{path_uuid(artifact_id)}/versions/{version:d}", "document")

    def ask(ask_id):
        return read(f"/api/v1/asks/{path_uuid(ask_id)}", "ask")

    return resolve_queries(cases, document, ask, "deployment")


def resolve_queries(cases, document, ask, location):
    """Extract and verify the case queries from either source."""

    queries, refused = {}, []
    for case in cases:
        source = case["source"]
        if source["kind"] == "document":
            text, status = document(source["artifact_id"], source["version"])
            name, extract = "document version", extract_document_span
        elif source["kind"] == "ask":
            text, status = ask(source["ask_id"])
            name, extract = "ask", extract_ask_span
        else:
            refused.append((case["case_id"], f"no rule reads a {source['kind']} source"))
            continue
        if text is None:
            if status is None or status == 404:
                why = f"the {location} holds no such {name}"
            else:
                why = f"the {location} refused the {name} read (HTTP {status})"
            refused.append((case["case_id"], why))
            continue
        query = extract(text, source["offset"], source["length"])
        if digest(query) != case["sha256"]:
            refused.append((case["case_id"], "the text has moved since the descriptor was built"))
            continue
        queries[case["case_id"]] = query
    return queries, refused


def path_uuid(value):
    """A UUID in canonical form, safe to put in a path."""
    try:
        return str(uuid.UUID(value))
    except (AttributeError, ValueError, TypeError):
        raise SystemExit(f"not a uuid: {value!r}") from None


def literal(values):
    """A uuid[] literal of values already checked to be uuids by the route that answered them."""
    for value in values:
        if not all(character in "0123456789abcdef-" for character in value.lower()):
            raise SystemExit(f"not a uuid: {value!r}")
    return "'{" + ",".join(values) + "}'"


def measure(dispatch, case, query, limit, mode, start_search):
    """Measure one search on the command bar's results route.

    Keyword mode sends keywords_only=true, as a keystroke does, and makes no embedding call.
    Full mode leaves the parameter out so the server can search by keyword and meaning.
    A build that predates the results route refuses either mode rather than returning numbers
    from a different route.
    """
    parameters = {"q": query, "limit": limit}
    if mode == "keywords_only":
        parameters["keywords_only"] = "true"
    path = "/api/v1/search/results?" + urllib.parse.urlencode(parameters)
    shape = request_shape(query, mode, limit)
    attempts = []
    try:
        started = start_search()
        try:
            answer = dispatch.get(path, tries=1)
        except RuntimeError as error:
            attempts += getattr(error, "attempts", [])
            started = start_search()
            answer = dispatch.get(path, tries=1)
    except Exception as failed:
        # Only the record is added: the same exception ends the search, with its own label.
        failed.attempts, failed.shape = attempts + getattr(failed, "attempts", []), shape
        raise
    wall = (time.monotonic() - started) * 1000
    results = answer.get("results") or []
    row = {
        "case_id": case["case_id"],
        "kind": case["kind"],
        "answer_kind": case["answer_kind"],
        "answer_id": case["answer_id"],
        "issue": case.get("issue"),
        "project": case.get("project"),
        "nwords": len(query.split()),
        "rank": rank_of(results, case["answer_kind"], case["answer_id"]),
        "total": answer.get("total"),
        "took_ms": answer.get("took_ms"),
        "wall_ms": round(wall, 1),
        "degraded": answer.get("degraded"),
        # Whether the any-word leg ran: the server's own reading of the words it was sent.
        "broadened": (answer.get("query") or {}).get("broadened"),
        # kind and id alone: a row of this file carries no Dispatch text.
        "top": [{"kind": result.get("kind"), "id": str(result.get("id"))} for result in results[:5]],
    }
    row["shape"] = shape
    if attempts:
        row["attempts"] = attempts
    if case.get("doc_artifact_id"):
        row["doc_rank"] = rank_of(results, "document", case["doc_artifact_id"])
    if case.get("issue"):
        row["any_item_of_issue_rank"] = next(
            (index for index, result in enumerate(results, 1)
             if (result.get("owner") or {}).get("key") == case["issue"]
             or result.get("id") == case["issue"]),
            None,
        )
    return row


def request_shape(query, mode, limit):
    """What a search asked, with none of its words: their count, the mode and the page size, and
    the marks that make websearch_to_tsquery read operators, as words split at white space show
    them: a double quote, a dash followed by more of a word, the word "or". The server splits at
    ASCII white space alone and also decides by the tsquery (searchEngineReadingSQL), so these marks
    approximate its reading."""
    words = query.split()
    return {"nwords": len(words), "mode": mode, "limit": limit, "quote": '"' in query,
            "dash_words": sum(1 for word in words if len(word) > 1 and word.startswith("-")),
            "or_words": sum(1 for word in words if word.lower() == "or")}


def rank_of(results, kind, identifier):
    for index, result in enumerate(results, 1):
        if result.get("kind") == kind and str(result.get("id")) == str(identifier):
            return index
    return None


if __name__ == "__main__":
    main()
