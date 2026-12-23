#!/usr/bin/env python3
import collections
import csv
import pathlib
import sys


def rows(path):
    with open(path, newline="") as stream:
        yield from csv.DictReader(stream, delimiter="\t")


def summarize(prefix, out):
    out = pathlib.Path(out)
    sets = set()
    coverage = collections.Counter()
    read_coverage = collections.Counter()
    seen_reads = set()
    matches = {}
    for r in rows(prefix + "-reads.tsv"):
        sets.add(r["set"])
        matches[r["ua"]] = r["bind_match"]
        key = (r["set"], r["binary"], r["assignment"], r["side"], r["read_ok"], r["block_kept"], r["bind_match"], r["parse_coverage"])
        coverage[key] += 1
        if r["ua"] not in seen_reads:
            read_coverage[key[:-1]] += 1
            seen_reads.add(r["ua"])
    counts = collections.Counter()
    sums = collections.Counter()
    histories = {}
    unassigned = collections.Counter()
    seen = 0
    for r in rows(prefix + "-events.tsv"):
        seen += 1
        h = tuple(r[k] for k in ("log_instance", "db", "pid", "prepared_name", "epoch"))
        histories[h] = r["parse_coverage"]
        if r["assignment_status"] == "unassigned":
            unassigned[(r["log_instance"], r["db"], r["kind"], r["parse_coverage"])] += 1
            continue
        if r["kind"] != "bind" or r["read_ok"] != "true" or r["block_kept"] != "true":
            continue
        pos = r["observed_bind_position"]
        bucket = str(min(int(pos), 11)) if pos != "unknown" else pos
        key = (r["set"], r["binary"], r["assignment"], r["side"], r["parse_coverage"], matches[r["ua"]], bucket)
        counts[key] += 1
        sums[key] += int(r["dur_us"])
    with open(out / "reuse-summary.tsv", "w", newline="") as stream:
        w = csv.writer(stream, delimiter="\t", lineterminator="\n")
        w.writerow(("set", "binary", "assignment", "side", "parse_coverage", "bind_match", "position_11_means_later", "binds", "sum_us", "mean_us"))
        for key in sorted(counts):
            w.writerow((*key, counts[key], sums[key], f"{sums[key] / counts[key]:.3f}"))
    with open(out / "reuse-coverage.tsv", "w", newline="") as stream:
        w = csv.writer(stream, delimiter="\t", lineterminator="\n")
        w.writerow(("set", "binary", "assignment", "side", "read_ok", "block_kept", "bind_match", "parse_coverage", "read_history_rows"))
        for key in sorted(coverage):
            w.writerow((*key, coverage[key]))
    with open(out / "reuse-read-coverage.tsv", "w", newline="") as stream:
        w = csv.writer(stream, delimiter="\t", lineterminator="\n")
        w.writerow(("set", "binary", "assignment", "side", "read_ok", "block_kept", "bind_match", "reads"))
        for key in sorted(read_coverage):
            w.writerow((*key, read_coverage[key]))
    with open(out / "reuse-analysis.txt", "w") as stream:
        def emit(text):
            print(text, file=stream)
        emit("Read-only retained-log diagnostic; no new judge decision.")
        emit("Positions count observed binds, including events outside judged windows. They are not lifetime uses for left-censored or unknown histories.")
        emit("Observed-parse histories establish only observed preparation, not custom/generic plan class. No plan class is inferred from position, time, or missing parse.")
        emit("Coverage TSV counts one row per read/history match; ambiguous reads can have several rows. Event TSV retains every row event and its original judge assignment, including rejected reads and dropped blocks.")
        emit("Duration tables use only read_ok=true and block_kept=true. BB is retained separately; head/base comparison uses H1 and H2, matched single row binds only. Means are descriptive, not the judge's p90 statistic or an offset-cancelled estimate.")
        emit(f"Row events={seen}; histories={dict(collections.Counter(histories.values()))}; unassigned={dict(sorted(unassigned.items()))}")
        for set_name in sorted(sets, key=lambda s: (s != "PRJC-1|noform", s)):
            emit("\n" + set_name + (" [featured: no form]" if set_name == "PRJC-1|noform" else ""))
            emit("unique reads: " + repr({key[1:]: n for key, n in sorted(read_coverage.items()) if key[0] == set_name}))
            read_counts = collections.Counter()
            for key, n in coverage.items():
                if key[0] == set_name:
                    read_counts[(key[1], key[6], key[7])] += n
            emit("coverage read/history rows: " + repr(dict(sorted(read_counts.items()))))
            for parse in ("observed_parse", "left_censored", "unknown"):
                emit(parse + ": head binds/sum_us/mean_us; base binds/sum_us/mean_us; head-base mean_us")
                for positions, label in [([str(i)], str(i)) for i in range(1, 12)] + [([str(i) for i in range(1, 6)], "1..5"), ([str(i) for i in range(6, 11)], "6..10")]:
                    totals = []
                    for binary in ("head", "base"):
                        n = us = 0
                        for key in counts:
                            if key[0] == set_name and key[1] == binary and key[2] in ("h1", "h2") and key[4] == parse and key[5] == "matched" and key[6] in positions:
                                n += counts[key]
                                us += sums[key]
                        totals.append((n, us, us / n if n else None))
                    def show(t):
                        return f"{t[0]}/{t[1]}/" + (f"{t[2]:.3f}" if t[2] is not None else "unknown")
                    delta = f"{totals[0][2] - totals[1][2]:+.3f}" if all(t[2] is not None for t in totals) else "unknown"
                    emit(f"  {('11+' if label == '11' else label):>4} {show(totals[0])}; {show(totals[1])}; {delta}")
            emit("Compare 1..5, 6..10 and 11+ above to locate observed excess. Empty groups or unequal history coverage leave that comparison inconclusive; no causal or plan-class claim follows.")


if __name__ == "__main__":
    if len(sys.argv) != 3:
        raise SystemExit("usage: reuse-summary.py <reuse prefix> <output directory>")
    summarize(sys.argv[1], sys.argv[2])
