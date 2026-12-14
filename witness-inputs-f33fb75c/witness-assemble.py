"""Joins LINUX-3830's seeds and the two builds' writings into the input file of LINUX-3425's
two-build writer witness (scratch, never committed).

  python3 witness-assemble.py --texts TEXTS --seeds SEEDS \
      --previous-commit SHA --previous WRITINGS --current-commit SHA --current WRITINGS --out OUT

TEXTS is the JSON list of [name, markdown] pairs, SEEDS the {name, seed} lines of
zz_witness_seeds_test.go, and each WRITINGS the {name, live, headless} lines of
zz-witness-writings.test.ts at that commit. The inputs keep the texts' order. A seed's only block
ids are its typed blocks', `<name>-<n>` in document order, which both browser writers need. It
writes nothing unless every text has its seed and both builds' writings.
"""

import argparse
import json
import re
import sys

CHANGE_MARKER = "lists-after-indented-code.md"
NAME = re.compile(r"[A-Za-z0-9-]+")
COMMIT = re.compile(r"[0-9a-f]{40}")


def fail(message):
    sys.exit(f"witness-assemble: {message}")


def read_lines(path, fields):
    rows = {}
    with open(path, encoding="utf-8") as f:
        for number, line in enumerate(f, 1):
            if not line.strip():
                continue
            row = json.loads(line)
            if not isinstance(row, dict) or set(row) != {"name", *fields}:
                fail(f"{path}:{number} holds {sorted(row) if isinstance(row, dict) else row!r}, want name, {', '.join(fields)}")
            if row["name"] in rows:
                fail(f"{path}:{number} repeats the name {row['name']!r}")
            rows[row["name"]] = row
    return rows


def block_ids(node):
    ids = [node["attrs"]["blockId"]] if "blockId" in node.get("attrs", {}) else []
    for child in node.get("content", []):
        ids += block_ids(child)
    return ids


def writings(path, names):
    rows = read_lines(path, ("live", "headless"))
    if set(rows) != set(names):
        fail(f"{path} names {sorted(set(rows) - set(names))} beyond the texts and lacks {sorted(set(names) - set(rows))}")
    for name, row in rows.items():
        for writer in ("live", "headless"):
            if not isinstance(row[writer], str) or row[writer] == "":
                fail(f"{path}: {name} has no {writer} writing")
    return {name: {"live": row["live"], "headless": row["headless"]} for name, row in rows.items()}


def main():
    parser = argparse.ArgumentParser()
    for flag in ("--texts", "--seeds", "--previous-commit", "--previous", "--current-commit", "--current", "--out"):
        parser.add_argument(flag, required=True)
    args = parser.parse_args()

    for flag, commit in (("--previous-commit", args.previous_commit), ("--current-commit", args.current_commit)):
        if not COMMIT.fullmatch(commit):
            fail(f"{flag} {commit!r} is not a full 40-hex commit")
    if args.previous_commit == args.current_commit:
        fail(f"the previous and the current commit are both {args.current_commit}")

    with open(args.texts, encoding="utf-8") as f:
        texts = json.load(f)
    if not isinstance(texts, list) or not texts:
        fail(f"{args.texts} is not a list of [name, markdown] pairs")
    names = []
    for entry in texts:
        if not (isinstance(entry, list) and len(entry) == 2 and all(isinstance(s, str) for s in entry)):
            fail(f"{args.texts} holds {entry!r}, not a [name, markdown] pair")
        if not NAME.fullmatch(entry[0]):
            fail(f"the name {entry[0]!r} holds more than letters, digits and -")
        if entry[0] in names:
            fail(f"{args.texts} repeats the name {entry[0]!r}")
        names.append(entry[0])

    seeds = read_lines(args.seeds, ("seed",))
    if set(seeds) != set(names):
        fail(f"{args.seeds} names {sorted(set(seeds) - set(names))} beyond the texts and lacks {sorted(set(names) - set(seeds))}")
    with_ids = []
    for name, row in seeds.items():
        if not isinstance(row["seed"], dict) or row["seed"].get("type") != "doc":
            fail(f"{args.seeds}: the seed of {name} is not a doc")
        ids = block_ids(row["seed"])
        if ids != [f"{name}-{n}" for n in range(1, len(ids) + 1)]:
            fail(f"{args.seeds}: the seed of {name} holds the block ids {ids}, want only {name}-1, {name}-2, ... on its typed blocks")
        if ids:
            with_ids.append(name)
    previous = writings(args.previous, names)
    current = writings(args.current, names)

    inputs = []
    for name in names:
        seed = seeds[name]["seed"]
        inputs.append({
            "name": name,
            "seed": seed,
            "expected": seed,
            "previous_writings": {args.previous_commit: previous[name]},
            "current_writings": {args.current_commit: current[name]},
        })
    for entry in inputs:
        parts = [part for part in ("seed", "expected", "previous_writings", "current_writings") if not entry.get(part)]
        if parts:
            fail(f"{entry['name']} lacks {', '.join(parts)}")

    with open(args.out, "w", encoding="utf-8") as f:
        json.dump({"change_marker": CHANGE_MARKER, "admitted": [], "inputs": inputs}, f, ensure_ascii=False, indent=2)
        f.write("\n")
    print(f"witness-assemble: wrote {len(inputs)} inputs to {args.out}")
    if with_ids:
        print(f"witness-assemble: by design, {len(with_ids)} seeds hold a fixed id <name>-<n> on each typed block and no other id: {' '.join(n for n in names if n in with_ids)}")


if __name__ == "__main__":
    main()
