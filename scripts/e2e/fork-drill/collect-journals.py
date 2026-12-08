#!/usr/bin/env python3
"""collect-journals.py: collect the fork route's journal evidence of one window from Dispatch.

usage:
  collect-journals.py --issue KEY --start TIME --end TIME --output DIR

Reads the controller's report issue KEY through `dispatch api`, as the caller's configured
identity, and writes under DIR the exact bytes of the files the canonical CI reader
(ci-reading.py --controller-journals DIR) reads, and manifest.json last:

  {"schema_version": 1, "repository": "cybermonklabs/legion",
   "files": [{"path", "day", "artifact", "version", "digest"}],
   "registrations": [{"unit_id", "path", "day", "artifact", "version": 1, "digest", "published_at"}]}

TIME is an RFC 3339 time in UTC (Z or +00:00), and the window [--start, --end) is half-open, as
the reader's is. The reader reads whole UTC hours, from the hour --start is in to the end of the
hour --end - 1ns is in, and it decides itself what of the files reaches those hours.

What it collects, with no cap and nothing left out by its contents:

- Day files: every fork-route-journal-<YYYY-MM-DD>.jsonl the issue lists when the collector reads
  its list, whatever its day, each at its newest version. An earlier day holds the lines of a unit
  that may still reach the window, the first unit of a subject's changes, or the start of a unit
  whose close came on a later day. A later day holds the lines of a unit registered in the window
  that published them on that day: a unit's lines go to the file of their publication day, however
  many days after its registration that is. The reader keeps each record by its recorded times, so
  it decides which of them reach the window.
- Registrations: every fork-route-unit-<unit>.jsonl published (version 1's created_at) before the
  end of the reading's last hour, each at version 1 alone. A later version of a registration is
  never read.

Each file's bytes are checked against the sha256 that Dispatch's version metadata gives before
anything is written; each manifest reference names the artifact's actual slug and fixed version.
published_at is version 1's created_at as Dispatch gives it, never this program's clock. Nothing
here reads the producer's home, local journal or transcripts, and nothing of the files' contents
decides what is collected.

Standard output holds references, counts and digests alone: no record's body and no credential.

Exit 0: manifest.json was written.
Exit 1: a read was refused, incomplete or did not match Dispatch's metadata, or a write failed.
        No manifest.json is written, so a failed read never becomes an empty inventory.
Exit 2: a usage error, or DIR exists and is not an empty directory. Nothing is read.
"""

import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
import urllib.parse
from datetime import datetime, timezone

REPOSITORY = "cybermonklabs/legion"
DAY_FILE = re.compile(r"fork-route-journal-(\d{4}-\d\d-\d\d)\.jsonl")
# A unit ID as `legion gh-journal open` takes it: letters, digits, '.', '_' and '-', starting with
# a letter or a digit, at most 128.
REGISTRATION = re.compile(r"fork-route-unit-([A-Za-z0-9][A-Za-z0-9._-]{0,127})\.jsonl")
ISSUE = re.compile(r"[A-Z][A-Z0-9]*-[1-9][0-9]*")
RFC3339 = re.compile(r"(\d{4})-(\d\d)-(\d\d)T(\d\d):(\d\d):(\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)")
SHA256 = re.compile(r"[0-9a-f]{64}")
SECOND = 10**9
HOUR = 3600 * SECOND
# The longest a single `dispatch api` call may take, its own retries included.
CALL_SECONDS = 300


class Refused(Exception):
    """A read that was refused, incomplete or unlike Dispatch's metadata: no manifest is written."""


class Usage(Exception):
    """A usage error: nothing is read."""


def nanoseconds(text):
    """An RFC 3339 time -> integer nanoseconds since the epoch, or None when it is not one."""
    found = RFC3339.fullmatch(text) if isinstance(text, str) else None
    if found is None:
        return None
    try:
        at = datetime(*(int(found[i]) for i in range(1, 7)), tzinfo=timezone.utc)
    except ValueError:
        return None
    offset = 0
    if found[8] != "Z":
        hours, minutes = int(found[8][1:3]), int(found[8][4:6])
        if hours > 23 or minutes > 59:
            return None
        offset = (1 if found[8][0] == "+" else -1) * (hours * 60 + minutes) * 60
    return (int(at.timestamp()) - offset) * SECOND + int((found[7] or "").ljust(9, "0"))


def day_of(ns):
    return datetime.fromtimestamp(ns // SECOND, timezone.utc).strftime("%Y-%m-%d")


def day_start(day):
    return nanoseconds(day + "T00:00:00Z")


def clock(ns):
    return datetime.fromtimestamp(ns // SECOND, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def api(path):
    """The body `dispatch api` prints for a GET of path: Dispatch's JSON, or a file version's bytes
    as they came. A refusal or a failure of the command is Refused, never an empty answer."""
    try:
        run = subprocess.run(["dispatch", "api", "--path", path], capture_output=True, timeout=CALL_SECONDS)
    except FileNotFoundError:
        raise Refused("no `dispatch` is on PATH") from None
    except subprocess.TimeoutExpired:
        raise Refused(f"dispatch api --path {path} did not end within {CALL_SECONDS}s") from None
    if run.returncode != 0:
        said = run.stderr.decode("utf-8", "replace").strip().splitlines()
        raise Refused(f"dispatch api --path {path} exited {run.returncode}: {(said or ['no message'])[-1][:300]}")
    return run.stdout


def versions_of(name, entry):
    """An artifact's listed versions by number, each a version object with a positive number."""
    listed = entry.get("versions")
    if not isinstance(listed, list) or not listed:
        raise Refused(f"{name}: the issue's list of artifacts gives no versions for it")
    versions = {}
    for version in listed:
        number = version.get("number") if isinstance(version, dict) else None
        if type(number) is not int or number < 1 or number in versions:
            raise Refused(f"{name}: the issue's list of artifacts gives a version with no number of its own")
        versions[number] = version
    return versions


def fixed(name, number, version):
    """A version's sha256 and created_at, as Dispatch's metadata gives them, and created_at's time."""
    sha = version.get("sha256")
    if not (isinstance(sha, str) and SHA256.fullmatch(sha)):
        raise Refused(f"{name} version {number}: Dispatch's metadata gives no sha256 of its bytes")
    created = nanoseconds(version.get("created_at"))
    if created is None:
        raise Refused(f"{name} version {number}: Dispatch's metadata gives no RFC 3339 created_at")
    return sha, version["created_at"], created


class Artifact:
    """One file of the report issue at one fixed version, its bytes read and checked on demand, with
    every version the list gives it."""

    def __init__(self, issue, name, entry, number):
        slug = entry.get("slug")
        if not isinstance(slug, str) or not slug:
            raise Refused(f"{name}: the issue's list of artifacts gives it no slug")
        self.issue, self.name, self.slug, self.number = issue, name, slug, number
        self.versions = versions_of(name, entry)
        self.version = self.versions.get(number)
        if self.version is None:
            raise Refused(f"{name}: the issue's list of artifacts gives it no version {number}")
        self.sha, self.created_at, self.created = fixed(name, number, self.version)
        self.ref = f"dispatch://{issue}/artifact/{slug}"
        self.data = None

    def read(self):
        if self.data is None:
            path = (f"/api/v1/issues/{self.issue}/artifacts/{urllib.parse.quote(self.slug, safe='')}"
                    f"/versions/{self.number}?download=true")
            data = api(path)
            size = self.version.get("size")
            got = hashlib.sha256(data).hexdigest()
            if got != self.sha or (type(size) is int and size != len(data)):
                raise Refused(f"{self.name} version {self.number}: its {len(data)} downloaded bytes have sha256 {got}, "
                              f"and Dispatch's metadata gives sha256 {self.sha}" + (f" and {size} bytes" if type(size) is int else ""))
            self.data = data
        return self.data


def listing(issue):
    """The report issue's day files (newest version) and registrations (version 1), by day and unit."""
    try:
        entries = json.loads(api(f"/api/v1/issues/{issue}/artifacts"))
    except ValueError:
        raise Refused(f"the list of {issue}'s artifacts is no JSON") from None
    if not isinstance(entries, list):
        raise Refused(f"the list of {issue}'s artifacts is no list")
    days, registrations = {}, {}
    for entry in entries:
        name = entry.get("name") if isinstance(entry, dict) else None
        if not isinstance(name, str):
            raise Refused(f"the list of {issue}'s artifacts holds an entry with no name")
        day, unit = DAY_FILE.fullmatch(name), REGISTRATION.fullmatch(name)
        if day:
            if day[1] in days or day_start(day[1]) is None:
                raise Refused(f"{name}: two entries, or no calendar day, in the list of {issue}'s artifacts")
            days[day[1]] = Artifact(issue, name, entry, max(versions_of(name, entry)))
        elif unit:
            if unit[1] in registrations:
                raise Refused(f"{name}: two entries in the list of {issue}'s artifacts")
            registration = registrations[unit[1]] = Artifact(issue, name, entry, 1)
            if len(registration.versions) > 1:
                print(f"collect-journals: {name} has {len(registration.versions)} versions; version 1 alone is "
                      "its registration", file=sys.stderr)
    return days, registrations


def registration_day(registration):
    """The manifest's day of a registration: the UTC day of the unit_started_at its one record
    gives, or the day of its publication where its bytes give none, which the reader then refuses."""
    lines = [line for line in registration.read().split(b"\n") if line.strip()]
    try:
        at = nanoseconds(json.loads(lines[0]).get("unit_started_at")) if len(lines) == 1 else None
    except (ValueError, AttributeError):
        at = None
    return day_of(at if at is not None else registration.created)


def collect(issue, start, end):
    """The files and the manifest of the window [start, end): (name, bytes) pairs, the manifest's last,
    and the lines this prints."""
    first_hour = start // HOUR * HOUR
    until = first_hour + -(-(end - first_hour) // HOUR) * HOUR  # the end of the reading's last hour
    days, registrations = listing(issue)
    # Every day file the list holds now, with no last day: a unit registered in the window publishes
    # its lines in the file of its publication day, which can be any later day.
    order = sorted(days)
    files = [days[d] for d in order]
    kept = [registrations[u] for u in sorted(registrations) if registrations[u].created < until]
    manifest = {"schema_version": 1, "repository": REPOSITORY,
                "files": [{"path": f.name, "day": DAY_FILE.fullmatch(f.name)[1], "artifact": f.ref,
                           "version": f.number, "digest": "sha256:" + f.sha} for f in files],
                "registrations": [{"unit_id": REGISTRATION.fullmatch(g.name)[1], "path": g.name, "day": registration_day(g),
                                   "artifact": g.ref, "version": 1, "digest": "sha256:" + g.sha,
                                   "published_at": g.created_at} for g in kept]}
    out = [(f.name, f.read()) for f in files] + [(g.name, g.read()) for g in kept]
    data = (json.dumps(manifest, indent=1, ensure_ascii=False) + "\n").encode("utf-8")
    through = f" through {order[-1]}" if order else ""
    said = [f"collect-journals: {issue}, hours [{clock(first_hour)}, {clock(until)}): {len(files)} day files{through} "
            f"and {len(kept)} registrations published before {clock(until)}"]
    said += [f"file {f.name} {f.ref}@v{f.number} sha256:{f.sha}" for f in files]
    said += [f"registration {g.name} {g.ref}@v1 sha256:{g.sha} published {g.created_at}" for g in kept]
    said.append(f"manifest manifest.json sha256:{hashlib.sha256(data).hexdigest()}")
    return out + [("manifest.json", data)], said


def write(output, files):
    """Each file under output, created anew with mode 0600, manifest.json last and whole."""
    *data, (name, manifest) = files
    for each, body in data:
        fd = os.open(os.path.join(output, each), os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, "wb") as fh:
            fh.write(body)
    partial = os.path.join(output, "." + name + ".partial")
    fd = os.open(partial, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "wb") as fh:
        fh.write(manifest)
    os.replace(partial, os.path.join(output, name))


def window_time(flag, text):
    at = nanoseconds(text)
    if at is None or not (text.endswith("Z") or text.endswith("+00:00")):
        raise Usage(f"{flag} {text!r} is no RFC 3339 time in UTC")
    return at


def parse_args(argv):
    parser = argparse.ArgumentParser(prog="collect-journals.py",
                                     description="Collect the fork route's day journals and registrations of a window from Dispatch.")
    parser.add_argument("--issue", required=True, help="the controller's report issue, such as ACME-12")
    parser.add_argument("--start", required=True, help="the window's start, RFC 3339 in UTC")
    parser.add_argument("--end", required=True, help="the window's end, RFC 3339 in UTC, not in the window")
    parser.add_argument("--output", required=True, help="an empty or missing directory to write the files to")
    return parser.parse_args(argv)


def main(argv):
    args = parse_args(argv)
    try:
        if not ISSUE.fullmatch(args.issue):
            raise Usage(f"--issue {args.issue!r} is no issue key")
        start, end = window_time("--start", args.start), window_time("--end", args.end)
        if end <= start:
            raise Usage("--end must come after --start")
        if os.path.lexists(args.output) and (not os.path.isdir(args.output) or os.path.islink(args.output)
                                             or os.listdir(args.output)):
            raise Usage(f"--output {args.output} exists and is not an empty directory")
    except Usage as error:
        print(f"collect-journals: {error}", file=sys.stderr)
        return 2
    try:
        files, said = collect(args.issue, start, end)
        os.makedirs(args.output, mode=0o700, exist_ok=True)
        write(args.output, files)
    except Refused as error:
        print(f"collect-journals: refused, no manifest written: {error}", file=sys.stderr)
        return 1
    except OSError as error:
        print(f"collect-journals: no manifest written: {error.strerror or type(error).__name__}", file=sys.stderr)
        return 1
    print("\n".join(said))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
