import argparse
from datetime import datetime
import json
from pathlib import Path
import re
import sys


COMMIT = re.compile(r"[0-9a-f]{40}\Z")
KINDS = {"confirmation", "registration", "process-start", "first-work"}


def identity(record, field):
    value = record.get(field)
    if not isinstance(value, str) or not value.strip():
        raise ValueError(f"{record['kind']}: missing {field}")
    return value


def authority(record):
    issue, task, attempt = (identity(record, field) for field in ("issue", "task", "attempt"))
    launch = record.get("launch")
    if type(launch) is not int or launch < 1:
        raise ValueError(f"{record['kind']}: missing launch number")
    return issue, task, attempt, launch, identity(record, "binding")


def event_time(record):
    try:
        at = datetime.fromisoformat(identity(record, "at"))
    except ValueError as error:
        raise ValueError(f"{record['kind']}: invalid observation time") from error
    if at.utcoffset() is None:
        raise ValueError(f"{record['kind']}: observation time needs a UTC offset")
    return at


def record_first(table, key, at):
    table[key] = min(table.get(key, at), at)


def record_once(table, key, observation, kind):
    if key in table:
        raise ValueError(f"duplicate {kind}: {key}")
    table[key] = observation


def require_prior(events, event, at, subject, kind):
    if event not in events or events[event] >= at:
        raise ValueError(f"{subject}: no prior {kind} for {event}")


def check_trace(trace, selected_build):
    if not COMMIT.fullmatch(selected_build):
        raise ValueError("selected build must be a full Git commit")
    if not isinstance(trace, dict):
        raise ValueError("expected a wake trace object")
    if trace.get("commit") != selected_build:
        raise ValueError(f"tested build {trace.get('commit')} differs from selected build {selected_build}")
    if not isinstance(trace.get("events"), list):
        raise ValueError("missing wake trace events")

    confirmations, registrations, starts, turns = {}, {}, {}, {}
    for record in trace["events"]:
        kind = record.get("kind") if isinstance(record, dict) else None
        if not isinstance(kind, str) or kind not in KINDS:
            raise ValueError("unknown wake trace event")
        key, at = authority(record), event_time(record)
        if kind == "confirmation":
            record_first(confirmations, key, at)
        elif kind == "registration":
            session, process = (identity(record, field) for field in ("session", "process"))
            record_first(registrations, (key, process, session), at)
        elif kind == "process-start":
            process, provider = (identity(record, field) for field in ("process", "provider"))
            record_once(starts, key, (at, process, provider), kind)
        else:
            process, provider, session = (identity(record, field) for field in ("process", "provider", "session"))
            reused = record.get("reused")
            if type(reused) is not bool:
                raise ValueError("first-work: missing process reuse observation")
            record_once(turns, key, (at, process, provider, session, reused), kind)

    for key, (at, _, _) in starts.items():
        require_prior(confirmations, key, at, "process-start", "confirmation")
    started_processes = {}
    for at, process, provider in starts.values():
        record_once(started_processes, (process, provider), at, "process identity")
    for key, (at, process, provider, session, reused) in turns.items():
        require_prior(confirmations, key, at, "first-work", "confirmation")
        require_prior(registrations, (key, process, session), at, "first-work", "matching registration")
        if reused:
            if key in starts:
                raise ValueError(f"first-work: a reused process restarted for {key}")
            require_prior(started_processes, (process, provider), at, "first-work", "matching process-start")
        elif key not in starts or starts[key][0] >= at or starts[key][1:] != (process, provider):
            raise ValueError(f"first-work: no prior matching process-start for {key}")
    for key in starts:
        if key not in turns:
            raise ValueError(f"process-start: no first-work observation for {key}")
    if not starts or not turns:
        raise ValueError("trace must contain worker starts and first turns")
    return {"starts": len(starts), "first_turns": len(turns)}


def main():
    parser = argparse.ArgumentParser(description="Check the Dispatch authority of observed worker starts and first turns.")
    parser.add_argument("--commit", required=True, help="full commit selected for measurement")
    parser.add_argument("trace", type=Path, help="JSON capture of the tested commit and the observation events")
    args = parser.parse_args()
    try:
        counts = check_trace(json.loads(args.trace.read_text()), args.commit)
    except (OSError, ValueError) as error:
        print(f"{args.trace}: {error}", file=sys.stderr)
        return 1
    print(json.dumps(counts, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
