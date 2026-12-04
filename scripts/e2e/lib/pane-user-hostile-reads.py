#!/usr/bin/env python3
"""The log, claim and filesystem readers of scripts/e2e/pane-user-hostile.sh.

One subcommand per read, each printing the observed lines or value the proof reads and exiting 0
where the condition holds and 1 where it does not (2 on an unknown subcommand).
"""
import json
import os
import re
import stat
import sys


def held_of(text, mark):
    """How many bytes of the version the hostile stub writes into its manifest, mark and then its
    filler `x`, text holds, or None where text holds no mark. An error the daemon cut keeps its two
    ends (paneuser.CutText), so the version stands in it twice: the mark and the run of filler
    after it, and, before the rest of the gate's sentence, the run the end kept, which this counts
    as every other run of at least 64 of the filler after the mark's own."""
    head = re.search(re.escape(mark) + "x*", text)
    if head is None:
        return None
    return len(head.group()) + sum(len(run.group()) for run in re.finditer("x{64,}", text[head.end():]))


def claim_on(args):
    listed, issue, role = args[0], args[1], args[2]
    for claim in json.loads(listed).get("claims", []):
        if claim.get("issue") == issue and claim.get("role") == role:
            print(claim["token"])
            return 0
    return 1


def claims_count(args):
    print(len(json.loads(args[0]).get("claims", [])))
    return 0


def logged_since(args):
    path, offset = args[0], int(args[1])
    words = [word.encode() for word in args[2:]]
    with open(path, "rb") as opened:
        opened.seek(offset)
        found = [line for line in opened.read().split(b"\n") if all(word in line for word in words)]
    for line in found:
        print("      " + line[:600].decode(errors="replace"))
    return 0 if found else 1


def entries(args):
    path, offset, row = args[0], int(args[1]), args[2]
    planted, most, kept, fields = (int(value) for value in args[3:7])
    with open(path, "rb") as opened:
        whole = opened.read()
    lines, every = whole[offset:].split(b"\n"), whole.split(b"\n")
    prefix = row + "/pane-many-"
    named, counts, wrong = [], [], []
    for line in lines:
        try:
            record = json.loads(line)
        except ValueError:
            continue
        if not isinstance(record, dict):
            continue
        if str(record.get("path", "")).startswith(prefix):
            named.append(record)
        if record.get("row") == row and "unnamed_entries" in record:
            counts.append(record)
    longest = max(every, key=len, default=b"")
    shown = longest[:160].decode(errors="replace")
    print(f"      the boot named {len(named)} of the {planted} entries with a line each")
    for record in counts:
        told, untold, message = record.get("named_entries", 0), record["unnamed_entries"], str(record.get("msg", ""))[:160]
        print(f"      the line that counts the rest: named_entries={told} unnamed_entries={untold}: {message}")
    print(f"      the longest line of the whole log, {len(every)} lines, is {len(longest)} bytes: {shown}")
    if not 1 <= len(named) <= most:
        wrong.append(f"the boot named {len(named)} of the entries, and one step names from 1 to {most}")
    if len(counts) != 1:
        wrong.append(f"the log holds {len(counts)} lines counting the entries the walk of {row} named no line for, and the step logs one")
    else:
        told, untold = int(counts[0].get("named_entries", 0)), int(counts[0]["unnamed_entries"])
        if told + untold < planted:
            wrong.append(f"the step named {told} entries and counted {untold}, and the pane planted {planted}: the rest were passed in silence")
    if len(longest) > kept + fields:
        wrong.append(f"a line of the log is {len(longest)} bytes, more than the {kept} the daemon keeps of a line and {fields} for the fields of the record itself")
    for reason in wrong:
        print("      " + reason)
    return 1 if wrong else 0


def fixup(args):
    path, offset, clones, holder = args[0], int(args[1]), args[2], args[3]
    planted, most, kept, fields = (int(value) for value in args[4:8])
    entry, count = args[8], args[9]
    with open(path, "rb") as opened:
        whole = opened.read()
    lines, every = whole[offset:].split(b"\n"), whole.split(b"\n")
    prefixes = (clones + "/pane-long-", holder + "/pane-long-")
    named, others, counts, wrong = [], 0, [], []
    for line in lines:
        try:
            record = json.loads(line)
        except ValueError:
            continue
        if not isinstance(record, dict):
            continue
        message = str(record.get("msg", ""))
        if message.startswith(entry):
            if str(record.get("path", "")).startswith(prefixes):
                named.append(record)
            else:
                others += 1
        elif message.startswith(count) and "unnamed_entries" in record:
            counts.append(record)
    longest = max(every, key=len, default=b"")
    shown = longest[:160].decode(errors="replace")
    print(f"      the fix-up named {len(named)} of the {planted} entries at long names with a line each, and {others} other entries")
    for record in named[:1]:
        where, why = str(record.get("path", "")), str(record.get("why", ""))[:120]
        print(f"      its first such line names a path of {len(where)} bytes: {why}")
    for record in counts:
        told, untold, message = record.get("named_entries", 0), record["unnamed_entries"], str(record.get("msg", ""))[:160]
        print(f"      the line that counts the rest: named_entries={told} unnamed_entries={untold}: {message}")
    print(f"      the longest line of the whole log, {len(every)} lines, is {len(longest)} bytes: {shown}")
    if not 1 <= len(named) <= most:
        wrong.append(f"the fix-up named {len(named)} of the entries at long names, and one step names from 1 to {most}")
    if len(counts) != 1:
        wrong.append(f"the log holds {len(counts)} lines of the fix-up counting the entries it named no line for, and the step logs one")
    else:
        told, untold = int(counts[0].get("named_entries", 0)), int(counts[0]["unnamed_entries"])
        if told != len(named) + others:
            wrong.append(f"the fix-up says it named {told} entries, and the log holds {len(named) + others} of its lines that name one")
        if told + untold < planted:
            wrong.append(f"the fix-up named {told} entries and counted {untold}, and the pane planted {planted} at long names alone: the rest were passed in silence")
    if len(longest) > kept + fields:
        wrong.append(f"a line of the log is {len(longest)} bytes, more than the {kept} the daemon keeps of a line and {fields} for the fields of the record itself")
    for reason in wrong:
        print("      " + reason)
    return 1 if wrong else 0


def longest_since(args):
    with open(args[0], "rb") as opened:
        opened.seek(int(args[1]))
        longest = max(opened.read().split(b"\n"), key=len, default=b"")
    print(len(longest), longest[:160].decode(errors="replace"))
    return 0


def version_held(args):
    count = held_of(args[0], args[1])
    if count is None:
        return 1
    print(count)
    return 0


def launch_failure(args):
    path, offset, claim, mark = args[0], int(args[1]), args[2], args[3]
    written, kept, fields = (int(value) for value in args[4:7])
    with open(path, "rb") as opened:
        opened.seek(offset)
        lines = opened.read().split(b"\n")
    in_full = "supervise: a far side's error in full; the line it is of keeps its start"
    found, wrong = 0, []
    for line in lines:
        try:
            record = json.loads(line)
        except ValueError:
            continue
        if not isinstance(record, dict) or record.get("claim") != claim:
            continue
        msg = str(record.get("msg", ""))
        whole = msg == in_full and "launch failed" in str(record.get("of", ""))
        if not whole and "launch failed" not in msg:
            continue
        error = str(record.get("error", ""))
        held = held_of(error, mark)
        if held is None:
            continue
        named = re.search(r"\[([0-9]+) bytes cut\]", error)
        cut = int(named.group(1)) if named else 0
        shown = line[:200].decode(errors="replace")
        kind = "the error in full" if whole else "its start"
        print(f"      a line of {len(line)} bytes, holding {kind}, whose error holds {held} bytes of the version and names {cut} bytes cut: {shown}")
        if held > kept:
            wrong.append(f"a line holds {held} bytes of the version, more than the {kept} the daemon keeps of what a helper answered")
        if len(line) > kept + fields:
            wrong.append(f"a line is {len(line)} bytes, more than the {kept} the daemon keeps of a line and {fields} for the fields of the record itself")
        if whole:
            found += 1
            if not named or cut < written - held:
                wrong.append(f"the error in full names {cut} bytes cut, and the version is {written} bytes of which it holds {held}")
    if not found:
        wrong.append(f"no record of the daemon since the manifest was rewritten holds the failed launch of {claim} in full with the long version")
    for reason in wrong:
        print("      " + reason)
    return 1 if wrong else 0


def gate_passed(args):
    path, offset, mark, passed = args[0], int(args[1]), args[2], args[3]
    kept, fields = int(args[4]), int(args[5])
    with open(path, "rb") as opened:
        opened.seek(offset)
        lines = opened.read().split(b"\n")
    found, wrong = 0, []
    for line in lines:
        try:
            record = json.loads(line)
        except ValueError:
            continue
        if not isinstance(record, dict):
            continue
        message = str(record.get("msg", ""))
        if not message.startswith(passed):
            continue
        held = held_of(message, mark)
        if held is None:
            continue
        found += 1
        cut, level = record.get("cut_bytes"), record.get("level")
        print(f"      a line of {len(line)} bytes, at {level}, holds {held} bytes of the version, cut_bytes={cut}: {message[:160]}")
        if held > kept:
            wrong.append(f"a line of the gate holds {held} bytes of the version, more than the {kept} the daemon keeps of a line")
        if not isinstance(cut, int) or cut <= 0:
            wrong.append(f"a line of the gate holding the version names cut_bytes={cut}, and the relay names the bytes it cut")
        if len(line) > kept + fields:
            wrong.append(f"a line of the gate is {len(line)} bytes, more than the {kept} the daemon keeps of a line and {fields} for the fields of the record itself")
    if not found:
        wrong.append("no line of the daemon since the contract was put back is the gate's line of a pass holding the long version")
    for reason in wrong:
        print("      " + reason)
    return 1 if wrong else 0


def boot_named(args):
    path, offset, wanted = args[0], int(args[1]), args[2:]
    with open(path, "rb") as opened:
        opened.seek(offset)
        lines = opened.read().split(b"\n")
    named = {want: [] for want in wanted}
    for line in lines:
        try:
            record = json.loads(line)
        except ValueError:
            continue
        if isinstance(record, dict) and record.get("path") in named:
            named[record["path"]].append(record)
    for records in named.values():
        for record in records:
            shown = {key: record[key] for key in ("level", "path", "aside", "stood") if key in record}
            message = str(record.get("msg", ""))[:160]
            print(f"      {json.dumps(shown)}: {message}")
    missing = [want for want, records in named.items() if not records]
    for want in missing:
        print(f"      no line of the boot names {want}")
    return 1 if missing else 0


def boot_named_nothing_under(args):
    path, offset, helpers, dirs = args[0], int(args[1]), args[2], args[3:]
    with open(path, "rb") as opened:
        opened.seek(offset)
        lines = opened.read().split(b"\n")
    found = []
    for line in lines:
        try:
            record = json.loads(line)
        except ValueError:
            continue
        if not isinstance(record, dict) or str(record.get("msg", "")).startswith(helpers):
            continue
        values = [value for value in record.values() if isinstance(value, str)]
        if any(value == d or value.startswith(d + "/") for value in values for d in dirs):
            found.append(line)
    for line in found:
        print("      " + line[:600].decode(errors="replace"))
    return 1 if found else 0


def standing(args):
    found = {}
    for path in args:
        try:
            held = os.lstat(path)
        except OSError as missing:
            found[path] = {"error": missing.strerror}
            continue
        entry = {"uid": held.st_uid, "mode": oct(held.st_mode)}
        if stat.S_ISLNK(held.st_mode):
            entry["link"] = os.readlink(path)
        elif stat.S_ISDIR(held.st_mode):
            try:
                entry["names"] = sorted(os.listdir(path))
            except OSError as refused:
                entry["names"] = refused.strerror
        found[path] = entry
    print(json.dumps(found, sort_keys=True))
    return 0


def standing_without(args):
    found = json.loads(args[0])
    found.pop(args[1], None)
    print(json.dumps(found, sort_keys=True))
    return 0


def planted(args):
    rows, uid, wanted = json.loads(args[0])["planted"], int(args[1]), args[2:]
    held = [row["path"] for row in rows] == wanted
    if not held:
        print("      the stub planted " + json.dumps([row["path"] for row in rows]) + ", and the proof reads " + json.dumps(wanted))
    for row in rows:
        said = row["kind"] + ": " + row["path"]
        if row["error"]:
            said += ": " + row["error"]
            held = False
        else:
            try:
                owner = os.lstat(row["path"]).st_uid
            except OSError as missing:
                owner = missing.strerror
            said += f", owned by uid {owner}"
            held = held and owner == uid
        print("      " + said)
    return 0 if held else 1


def probe_op(args):
    print(json.loads(args[0])["argv"][3])
    return 0


COMMANDS = {
    "claim-on": claim_on,
    "claims-count": claims_count,
    "logged-since": logged_since,
    "entries": entries,
    "fixup": fixup,
    "longest": longest_since,
    "version-held": version_held,
    "launch-failure": launch_failure,
    "gate-passed": gate_passed,
    "boot-named": boot_named,
    "boot-named-nothing-under": boot_named_nothing_under,
    "standing": standing,
    "standing-without": standing_without,
    "planted": planted,
    "probe-op": probe_op,
}


def main():
    if len(sys.argv) < 2 or sys.argv[1] not in COMMANDS:
        known = ", ".join(sorted(COMMANDS))
        print(f"usage: pane-user-hostile-reads.py <{known}> [arg...]", file=sys.stderr)
        return 2
    return COMMANDS[sys.argv[1]](sys.argv[2:])


if __name__ == "__main__":
    sys.exit(main())
