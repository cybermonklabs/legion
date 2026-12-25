#!/usr/bin/env python3
"""Round 5a's coverage gate: seventeen counters summed over the focused runs and the global witness run (seed 7,
1,000 x 100). A counter that already holds at a focused run's start is not counted for that run. Prints a Markdown
table and, last, "gate: pass" (each counter at least 10) or "gate: fail".

Usage: gate5a.py <out dir>   (reads <out dir>/logs/*.out and <out dir>/itf/focus-starts.json)
"""
import json
import os
import re
import sys

# witness name -> the ghost field or path that holds it
COUNTERS = {
    "owedKeyWritten": "owedWritten", "chargeBatchRefused": "chargeBatchRefused", "nameCleared": "nameCleared",
    "storedUnderExistingCharge": "underExistingCharge", "receiptThenRelease": "receiptReleased",
    "claimWhileMailWaits": "claimWhileMailWaits", "bEndWhileMailWaits": "bEndWhileMailWaits",
    "closePutStale": "closePutStale", "closeOwed": "closeOwed", "owedClosePut": "owedClosePut",
    "endCloseOwed": "endCloseOwed", "followedClosed": "followedClosed", "purgeLeft": "purgeLeft",
    "purgeReadSkipped": "purgeReadSkipped", "resendAnswered": "resendAnswered", "movePublishesOpen": "movePublishesOpen",
    "moveRebuildsFromCopy": "moveRebuildsFromCopy",
}


def counts(path):
    try:
        out = open(path).read()
    except OSError:
        return None
    return {n: int(c) for n, c in re.findall(r"(\w+) was observed in (\d+) trace", out)}


def main():
    out_dir = sys.argv[1]
    starts = json.load(open(os.path.join(out_dir, "itf", "focus-starts.json")))
    cols = [("global (seed 7)", counts(os.path.join(out_dir, "logs", "r5a-witnesses-c1.out")), [])]
    for i in starts:
        cols.append((i, counts(os.path.join(out_dir, "logs", "r5a-focus-%s.out" % i)), starts[i]["true_at_start"]))
    print("| Counter | " + " | ".join("`%s`" % c[0] for c in cols) + " | Sum | At least 10 |")
    print("| --- | " + " | ".join("---" for _ in cols) + " | --- | --- |")
    ok = True
    for w in COUNTERS:
        cells, total = [], 0
        for _name, c, pre in cols:
            if c is None:
                cells.append("not run")
            elif w in pre:
                cells.append("(%s)" % c.get(w, 0))
            else:
                cells.append(str(c.get(w, 0)))
                total += c.get(w, 0)
        ok = ok and total >= 10
        print("| `%s` | %s | %d | %s |" % (w, " | ".join(cells), total, "yes" if total >= 10 else "no"))
    print()
    print("A count in parentheses already held at that run's start and is not summed.")
    print()
    print("gate: %s" % ("pass" if ok else "fail"))


if __name__ == "__main__":
    main()
