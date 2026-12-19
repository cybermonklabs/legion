#!/usr/bin/env python3
"""Read people's command bar searches with opened hits and write part (c) candidates."""

import argparse
import json
import re
import sys
import tempfile
from datetime import date, datetime, time, timedelta, timezone
from pathlib import Path
from urllib.parse import urlencode

from dispatch_read import DispatchRefused, ReadOnlyDispatch, SEARCH_USER_AGENT
from quality_dispatch import SetArtifacts, write_artifact
from quality_set import ClassRule, REFERENCE_SET_ISSUE, SetRefused, classify, held_out, item_key

CANDIDATES_ARTIFACT = "set-part-c-candidates.jsonl"
# A search stores its record once it has answered, up to 30 s after that answer,
# so a day read sooner misses records.
_SETTLE_DELAY = timedelta(minutes=2)


def _opened_items(hits):
    return list(dict.fromkeys(
        item_key(hit["kind"], hit["id"])
        for hit in hits
        if hit.get("kind") and hit.get("id")
    ))


def _candidate_filters(words, raw):
    raw = raw or {}
    # number_project picks the project a bare issue number is read in when no project
    # filter is set (numberScope in search_request.go); otherwise it changes nothing.
    stripped = words.strip()
    keep_number_project = (
        "projects" not in raw
        and bool(re.fullmatch(r"[0-9]{1,9}", stripped))
        and int(stripped) > 0
    )
    filters = {
        key: value for key, value in raw.items()
        if key != "number_project" or keep_number_project
    }
    projects = filters.get("projects")
    if (isinstance(projects, list) and len(projects) == 1 and isinstance(projects[0], str)
            and type(filters.get("project_count")) is int and filters["project_count"] == 1):
        del filters["projects"]
        del filters["project_count"]
        filters["project"] = projects[0]
    return filters


def _candidate_row(record, rule, opened):
    record_id = record["id"]
    words = record["words"]
    return {
        "id": record_id,
        "part": "c",
        "text": words,
        "cut": record["words_cut"],
        "class": classify(words, rule),
        "filters": _candidate_filters(words, record.get("filters")),
        "caller": "person",
        "held_out": held_out(record_id),
        "unreadable": [],
        "opened": opened,
        # Set version 3 and later record when each query was asked and where it was read from.
        "asked_at": record["searched_at"],
        "source": f"search record {record_id}",
    }


def _day_records(client, day):
    params = {
        "from": f"{day.isoformat()}T00:00:00Z",
        "to": f"{(day + timedelta(days=1)).isoformat()}T00:00:00Z",
        "caller_kind": "user",
        "limit": 500,
    }
    while True:
        items = client.get(f"/api/v2/search-records?{urlencode(params)}")["items"]
        if not items:
            return
        yield from items
        last = items[-1]
        params["after"] = f"{last['searched_at']},{last['id']}"


def _collect(client, rule, start, end):
    rows = []
    day = start
    while day <= end:
        route_searches = 0
        nameless = 0
        before = len(rows)
        for record in _day_records(client, day):
            if record.get("caller_kind") != "user" or record.get("source") == "answerer":
                continue
            route_searches += 1
            hits = record.get("opened_hits") or ()
            opened = _opened_items(hits)
            if not opened:
                if hits:
                    nameless += 1
                continue
            rows.append(_candidate_row(record, rule, opened))
        day_rows = len(rows) - before
        print(f"{day.isoformat()}: {route_searches} people's route searches read, {day_rows} rows kept, "
              f"{nameless} left out with opened hits naming no item")
        day += timedelta(days=1)
    return rows


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--from", dest="start", required=True, type=date.fromisoformat, metavar="YYYY-MM-DD")
    parser.add_argument("--to", dest="end", type=date.fromisoformat, metavar="YYYY-MM-DD")
    parser.add_argument("--issue", default=REFERENCE_SET_ISSUE)
    args = parser.parse_args(argv)

    start = args.start
    end = start if args.end is None else args.end
    if end < start:
        parser.error(f"--to ({end.isoformat()}) is before --from ({start.isoformat()})")
    day_end = datetime.combine(end + timedelta(days=1), time.min, tzinfo=timezone.utc)
    if day_end + _SETTLE_DELAY > datetime.now(timezone.utc):
        parser.error(f"{end.isoformat()} has not ended two minutes ago: its records are not all stored yet")

    try:
        client = ReadOnlyDispatch(user_agent=SEARCH_USER_AGENT)
        artifacts = SetArtifacts(args.issue, client)
        query_set = artifacts.read()
        rule = ClassRule.parse(query_set.meta["class_rule"])
        rows = _collect(client, rule, start, end)
        if not rows:
            print(f"0 rows kept; nothing uploaded to {args.issue} {CANDIDATES_ARTIFACT}")
            return 0
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / CANDIDATES_ARTIFACT
            path.write_text("".join(json.dumps(row) + "\n" for row in rows), encoding="utf-8")
            write_artifact(args.issue, CANDIDATES_ARTIFACT, path, token=artifacts.file_token(CANDIDATES_ARTIFACT))
        print(f"Wrote {len(rows)} rows to {args.issue} {CANDIDATES_ARTIFACT}")
    except (SetRefused, DispatchRefused, OSError, RuntimeError, json.JSONDecodeError) as error:
        print(error, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
