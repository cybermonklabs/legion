"""Offered against committed rows per class of one writer run (its stmts.tsv), and the check that
the writer reached its rates.

Offered = keys the writer sent in its statements (the sum of batch sizes); committed = rows the
statements reported changed; a statement that failed commits nothing.  Rates are per hour over
the judged window: the WINDOW seconds that end at the run's last statement.

usage: rates.py WRITER_DIR MIX SCALE WINDOW_SECONDS
Prints one JSON verdict and exits 1 when a class committed fewer rows than it offered, or offered
a count further from writer.offered_per_hour than SIGMAS standard deviations of its arrivals.
"""
import json
import math
import os
import sys

import writer

# How far an offered count may stray from the rate before the check fails: the arrivals are
# Poisson, so the deviation is measured in their standard deviations, as derived below.
SIGMAS = 4.5


def read(directory):
    rows = []
    for line in open(os.path.join(directory, "stmts.tsv")):
        t, typ, nb, n, ms, ok = line.rstrip("\n").split("\t")
        rows.append((float(t), typ, int(nb), int(n), ok == "1"))
    return rows


def variance_per_hour(mix, scale):
    """The variance, per hour of window, of each class's offered rows: a Poisson arrival stream of
    rate R whose every arrival brings m rows to a class adds R * E[m^2] to that class's variance."""
    r = {k: v * scale for k, v in writer.RATES[mix].items()}
    p = writer.RETRY_SHARE if mix == "today" else 0.0
    out = {"insert": r["insert"], "delete": r["delete"], "upd_vec_change": r["insert"] + r["reembed"]}
    if mix == "today":
        # an insert brings claim + its retry: 1 + B(p); a re-embed brings enqueue + claim + retry: 2 + B(p)
        out["upd_vec_keep"] = r["insert"] * (1 + 3 * p) + r["reembed"] * (4 + 5 * p)
    else:
        out["upd_vec_keep"] = r["reembed"]
    return out


def judge(rows, mix, scale, window):
    end = max(t for t, *_ in rows)
    start = end - window
    if min(t for t, *_ in rows) > start:
        return {"pass": False, "reason": f"the run's statements span less than the {window} s window"}
    off, com, failed = {}, {}, {}
    for t, typ, nb, n, ok in rows:
        if t <= start:
            continue
        c = writer.CLASS[typ]
        off[c] = off.get(c, 0) + nb
        if ok:
            com[c] = com.get(c, 0) + n
        else:
            failed[c] = failed.get(c, 0) + 1
    hours = window / 3600.0
    want = writer.offered_per_hour(mix, scale)
    var = variance_per_hour(mix, scale)
    classes, ok = {}, True
    for c, rate in want.items():
        expected = rate * hours
        sd = math.sqrt(var[c] * hours)
        o, k = off.get(c, 0), com.get(c, 0)
        within = abs(o - expected) <= SIGMAS * sd
        committed_all = o == k and not failed.get(c)
        classes[c] = {"offered": o, "committed": k, "failed_statements": failed.get(c, 0),
                      "expected": round(expected, 1), "sd": round(sd, 1),
                      "offered_per_hour": round(o / hours), "committed_per_hour": round(k / hours),
                      "rate_per_hour": round(rate), "within_rate": within, "committed_all": committed_all}
        ok = ok and within and committed_all
    return {"pass": ok, "mix": mix, "scale": scale, "window_seconds": window,
            "window": [round(start, 3), round(end, 3)], "classes": classes}


if __name__ == "__main__":
    d, mix, scale, window = sys.argv[1], sys.argv[2], float(sys.argv[3]), float(sys.argv[4])
    verdict = judge(read(d), mix, scale, window)
    print(json.dumps(verdict))
    sys.exit(0 if verdict["pass"] else 1)
