#!/usr/bin/env python3
"""Compare prompt/skill sizes and search the approved prompt and skill directories."""
import argparse
import json
import subprocess
import sys

DIRS = ("packages/daemon/internal/prompts", "skills/legion-architect", "skills/legion-controller", "skills/legion-worker")
AC = "packages/daemon/internal/prompts/go/architect-common.md"
WC = "packages/daemon/internal/prompts/go/worker-common.md"
WR = "skills/legion-architect/references/wake-routing.md"
ACC = "skills/legion-architect/references/acceptance.md"
CTL = "skills/legion-controller/"
OLD = {
    "wr15": (WR, "| `carried-gate-opened` |", 1, None),
    "wr21": (WR, "| `pr-merged` |", 1, None),
    "wr23": (WR, "| `pull-request-missing` |", 1, None),
    "ac-pr-merged": (AC, "A `pr-merged` notice is", 1, "before_closed"),
    "ac-pr-missing": (AC, "A `pull-request-missing` notice is", 1, "blank"),
    "ac-update": (AC, "The daemon can send an update message", 1, "update"),
    "wc-update": (WC, "The daemon can send an update message", 1, "update"),
    "acc-squash": (ACC, "- a squash into a base other than the default branch:", 3, "blank"),
    "ctl-51": (CTL + "SKILL.md", "| `slot-free`", 1, None),
    "wakes-awaiting": (CTL + "references/wakes.md", "## `awaiting-person`", 4, None),
    "esc-17": (CTL + "references/escalation.md", "   - The provider keeps refusing", 1, None),
}

class Unknown(Exception):
    pass

def git(repo, *args):
    p = subprocess.run(["git", "-C", repo, *args], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if p.returncode:
        raise Unknown(p.stderr.decode(errors="replace").strip())
    return p.stdout

def tree(repo, ref):
    git(repo, "rev-parse", "--verify", ref + "^{commit}")
    raw = git(repo, "ls-tree", "-r", "-z", "--full-tree", ref)
    result = {}
    for item in raw.split(b"\0"):
        if not item:
            continue
        meta, path = item.split(b"\t", 1)
        mode, typ, oid = meta.split()
        if typ == b"blob":
            result[path.decode("utf-8", "surrogateescape")] = oid.decode()
    return result

def scan(repo, entries, needles):
    matches = {name: [] for name in needles}
    proc = subprocess.Popen(["git", "-C", repo, "cat-file", "--batch"], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
    try:
        for path, oid in entries.items():
            proc.stdin.write((oid + "\n").encode())
            proc.stdin.flush()
            header = proc.stdout.readline().split()
            if len(header) != 3 or header[1] != b"blob":
                raise Unknown(f"cannot read blob {oid}")
            size = int(header[2])
            data = proc.stdout.read(size)
            if len(data) != size or proc.stdout.read(1) != b"\n":
                raise Unknown(f"truncated blob {oid}")
            for name, parts in needles.items():
                if any(part in data for part in parts):
                    matches[name].append(path)
    finally:
        proc.stdin.close()
        proc.stdout.close()
        proc.wait()
    if proc.returncode:
        raise Unknown(f"git cat-file exited {proc.returncode}")
    return matches

def blobs(repo, entries):
    return {path: git(repo, "cat-file", "blob", oid) for path, oid in entries.items()}

def passage(data, start, count=1, mode=None, end=None, contains=False):
    if mode not in (None, "before_closed", "update", "blank"):
        raise Unknown(f"unsupported passage mode: {mode}")
    lines = data.splitlines(keepends=True)
    prefix = start.encode()
    matches = [i for i, line in enumerate(lines) if (prefix in line if contains else line.startswith(prefix))]
    if len(matches) != 1:
        raise Unknown(f"start {start!r}: {len(matches)} matching lines")
    i = matches[0]
    line_start = sum(map(len, lines[:i]))
    start_offset = data.index(prefix, line_start) if contains else line_start
    if end is not None:
        marker = end.encode()
        offset = data.find(marker, start_offset + len(prefix))
        if offset < 0:
            raise Unknown(f"end {end!r} not found")
        selected = data[start_offset:offset + len(marker)]
    else:
        if i + count > len(lines):
            raise Unknown(f"passage {start!r} runs past end")
        selected = b"".join(lines[i:i + count])
    if mode == "before_closed":
        a, sep, _ = selected.partition(b" A `pr-closed-unmerged` notice is")
        if not sep: raise Unknown("closed notice marker missing")
        return [a], len(a)
    if mode == "update":
        before, sep, rest = selected.partition(b"A `legion` call your plugin refuses")
        if not sep: raise Unknown("update kept rule start missing")
        _, sep, after = rest.partition(b"push every commit you want to keep and end the turn.")
        if not sep: raise Unknown("update kept rule end missing")
        after = after.removesuffix(b"\n")
        return [before, after], len(before) + len(after)
    if mode == "blank":
        if i + count >= len(lines) or lines[i + count] != b"\n":
            raise Unknown(f"blank line missing after {start!r}")
        return [selected], len(selected) + 1
    return [selected], len(selected)

def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--repo", required=True)
    parser.add_argument("--base", required=True)
    parser.add_argument("--head", required=True)
    parser.add_argument("--passages", default="")
    parser.add_argument("--size-only", action="store_true", help="check file sizes without checking passages")
    parser.add_argument("--passages-from")
    parser.add_argument("--require-found-at-base", action="store_true")
    args = parser.parse_args()
    requested = [x for x in args.passages.split(",") if x]
    if not requested and not args.size_only:
        raise Unknown("no passages selected; use --size-only for a size-only check")
    if args.size_only and (requested or args.require_found_at_base):
        raise Unknown("--size-only cannot be combined with passage checks")
    base, head = tree(args.repo, args.base), tree(args.repo, args.head)
    for directory in DIRS:
        for label, entries in (("base", base), ("head", head)):
            if not any(p.startswith(directory + "/") for p in entries):
                raise Unknown(f"{label} has no files in {directory}")
    old_tree = tree(args.repo, "085e2a33")
    old_files = blobs(args.repo, {p: old_tree[p] for p, _, _, _ in OLD.values()})
    pieces = {}
    total = 0
    for name, (path, start, count, mode) in OLD.items():
        pieces[name], size = passage(old_files[path], start, count, mode)
        total += size
        print(f"historical {name}: {size} bytes")
    print(f"historical total: {total} bytes")
    if total != 9350:
        raise Unknown("historical passage total differs from 9350")
    if args.passages_from:
        with open(args.passages_from, encoding="utf-8") as stream:
            spec = json.load(stream)
        source = tree(args.repo, spec["ref"])
        source_files = blobs(args.repo, {x["path"]: source[x["path"]] for x in spec["passages"].values()})
        for name, item in spec["passages"].items():
            collected = []
            measured = 0
            for part in item["parts"]:
                found, size = passage(source_files[item["path"]], part["start"], part.get("lines", 1), part.get("mode"), part.get("end"), part.get("contains", False))
                collected.extend(found)
                measured += size
            pieces[name] = collected
            print(f"source {name}: {measured} bytes")
    if any(name not in pieces for name in requested):
        raise Unknown("unknown passage: " + ", ".join(name for name in requested if name not in pieces))
    text_paths = sorted(p for p in base.keys() | head.keys() if any(p.startswith(d + "/") for d in DIRS))
    old_sizes = blobs(args.repo, {p: base[p] for p in text_paths if p in base})
    new_sizes = blobs(args.repo, {p: head[p] for p in text_paths if p in head})
    bad = False
    for path in text_paths:
        b, h = len(old_sizes.get(path, b"")), len(new_sizes.get(path, b""))
        status = "new" if path not in base else "grown" if h > b else ""
        print(f"{path}\t{b}\t{h}\t{status}")
        bad |= bool(status)
    for name in requested:
        if not pieces[name] or any(not n for n in pieces[name]):
            raise Unknown(f"empty piece for {name}")
    needles = {name: pieces[name] for name in requested}
    searchable_base = {p: oid for p, oid in base.items() if any(p.startswith(d + "/") for d in DIRS)}
    searchable_head = {p: oid for p, oid in head.items() if any(p.startswith(d + "/") for d in DIRS)}
    base_matches = scan(args.repo, searchable_base, needles) if requested and args.require_found_at_base else {}
    head_matches = scan(args.repo, searchable_head, needles) if requested else {}
    for name in requested:
        if args.require_found_at_base and not base_matches[name]:
            raise Unknown(f"{name} absent at base")
        if args.require_found_at_base:
            for path in base_matches[name]:
                print(f"{name}: base found {path}")
        matches = head_matches[name]
        if matches:
            for path in matches: print(f"{name}: found {path}")
            bad = True
        else:
            print(f"{name}: absent")
    return 1 if bad else 0

if __name__ == "__main__":
    try:
        sys.exit(main())
    except (Unknown, KeyError, ValueError, OSError, json.JSONDecodeError) as exc:
        print(f"UNKNOWN: {exc}", file=sys.stderr)
        sys.exit(2)
