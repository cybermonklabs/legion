#!/usr/bin/env python3
"""v1same_pair.py PLAN BASE HEAD OUT: c-v1-same's #6916 sentence over two captures (L-6916).

Every read of PLAN/requests.tsv (run.sh's v1same plan: key, entry, variant, target, path, cred,
trees, expect, owner) was captured from both #6916 servers, into BASE and HEAD (<key>.status: the
status on its first line, the Content-Type on its second; <key>.body). A read is equal only when
both sides answered it with the same status, the same Content-Type and the same body, byte for
byte, the top-level referenced_by_count number of a 200 of GET /api/v1/issues/{key} alone masked
(as issue-reads-v1same compare masks it): a pair of 200s is an identical body, any other pair an
equal refusal. A route that neither server serves is read and compared like any other. Any read
missing a side, or differing in status, Content-Type or body, fails; so does a required cell of
PLAN/required.tsv (entry, owner, trees/cut/form) that no equal read covers. Writes OUT/routes.tsv
(each entry's reads, identical bodies, equal refusals by status, differences), OUT/coverage.tsv,
OUT/missing.tsv and OUT/differences.txt; prints one summary line; exits 1 on any failure.
"""
import json
import os
import sys
from collections import Counter, defaultdict

ISSUE_ENTRY = "GET /api/v1/issues/{key}"


def mask_top_level_number(body, member):
    """The body with the number of its top-level member masked as 0 (issue_reads_v1same.go's maskTopLevelNumber)."""
    key = json.dumps(member).encode()
    depth, i, n = 0, 0, len(body)
    while i < n:
        c = body[i:i + 1]
        if c in (b"{", b"["):
            depth += 1
        elif c in (b"}", b"]"):
            depth -= 1
        elif c == b'"':
            end = i + 1
            while end < n and body[end:end + 1] != b'"':
                if body[end:end + 1] == b"\\":
                    end += 1
                end += 1
            if end >= n:
                return body
            token = body[i:end + 1]
            i = end
            if depth == 1 and token == key:
                j = end + 1
                while j < n and body[j:j + 1] in b" \t\n\r":
                    j += 1
                if j < n and body[j:j + 1] == b":":
                    j += 1
                    while j < n and body[j:j + 1] in b" \t\n\r":
                        j += 1
                    start = j
                    while j < n and body[j:j + 1] in b"-+.0123456789eE":
                        j += 1
                    if j > start:
                        return body[:start] + b"0" + body[j:]
        i += 1
    return body


def answer(side, key):
    try:
        with open(os.path.join(side, key + ".status")) as f:
            lines = f.read().split("\n")
        with open(os.path.join(side, key + ".body"), "rb") as f:
            body = f.read()
    except OSError:
        return None
    return lines[0].strip(), (lines[1].strip() if len(lines) > 1 else ""), body


def commit_of(side):
    try:
        with open(os.path.join(side, "build.json")) as f:
            return json.load(f).get("dispatch_commit", "unknown")
    except (OSError, ValueError):
        return "unknown"


def first_byte_difference(a, b):
    n = next((i for i, (x, y) in enumerate(zip(a, b)) if x != y), min(len(a), len(b)))
    return f"at byte {n} (the base {len(a)} bytes, the head {len(b)})"


def main(plan, base, head, out):
    os.makedirs(out, exist_ok=True)
    reads = []
    with open(os.path.join(plan, "requests.tsv")) as f:
        for line in f:
            if line.strip():
                reads.append(line.rstrip("\n").split("\t"))
    identical, refusals, differences = set(), {}, []
    for row in reads:
        key, entry, variant, target = row[0], row[1], row[2], row[3]
        b, h = answer(base, key), answer(head, key)
        if b is None or h is None:
            differences.append(f"{key} {entry} {variant} {target}: no answer at the {'base' if b is None else 'head'}")
            continue
        (bs, bt, bb), (hs, ht, hb) = b, h
        if bs != hs:
            differences.append(f"{key} {entry} {variant} {target}: the base answered {bs}, the head {hs}")
            continue
        if bt != ht:
            differences.append(f"{key} {entry} {variant} {target}: Content-Type: the base {bt!r}, the head {ht!r}")
            continue
        if bs == "200" and entry == ISSUE_ENTRY:
            bb, hb = mask_top_level_number(bb, "referenced_by_count"), mask_top_level_number(hb, "referenced_by_count")
        if bb != hb:
            differences.append(f"{key} {entry} {variant} {target}: {bs} on both sides, the bodies differ {first_byte_difference(bb, hb)}")
            continue
        if bs == "200":
            identical.add(key)
        else:
            refusals[key] = bs
    with open(os.path.join(out, "differences.txt"), "w") as f:
        f.writelines(d + "\n" for d in differences)
    by_entry = defaultdict(list)
    for row in reads:
        by_entry[row[1]].append(row[0])
    different = {d.split(" ", 1)[0] for d in differences}
    with open(os.path.join(out, "routes.tsv"), "w") as f:
        for entry in sorted(by_entry):
            keys = by_entry[entry]
            statuses = Counter(refusals[k] for k in keys if k in refusals)
            refused = ",".join(f"{s}x{c}" for s, c in sorted(statuses.items())) or "0"
            f.write(f"{entry}\treads={len(keys)}\tidentical={sum(k in identical for k in keys)}\t"
                    f"equal_refusals={refused}\tdifferences={sum(k in different for k in keys)}\n")
    covered = Counter()
    for row in reads:
        if row[0] in identical or row[0] in refusals:
            covered[(row[1], row[8], row[2].split(";version=")[0])] += 1
    missing = []
    with open(os.path.join(plan, "required.tsv")) as f, open(os.path.join(out, "coverage.tsv"), "w") as cov:
        for line in f:
            if not line.strip():
                continue
            cell = tuple(line.rstrip("\n").split("\t")[:3])
            cov.write("\t".join(cell) + f"\tequal={covered[cell]}\n")
            if covered[cell] == 0:
                missing.append("\t".join(cell))
    with open(os.path.join(out, "missing.tsv"), "w") as f:
        f.writelines(m + "\n" for m in missing)
    statuses = Counter(refusals.values())
    print(f"v1same-pair: the base {commit_of(base)}, the head {commit_of(head)}: {len(identical)} identical bodies and "
          f"{len(refusals)} equal refusals ({', '.join(f'{s}x{c}' for s, c in sorted(statuses.items())) or 'none'}) of "
          f"{len(reads)} reads, {len(differences)} differences, {len(missing)} required cells with no equal read")
    return 0 if not differences and not missing else 1


if __name__ == "__main__":
    if len(sys.argv) != 5:
        sys.exit(__doc__)
    sys.exit(main(*sys.argv[1:]))
