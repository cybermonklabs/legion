#!/usr/bin/env python3
"""reduce.py LINES...: R, T and the cap of each kind, scope and scale, by prefilter-numbers.md
section 4's formulas and spec v33's count pass (v33-review-record-md@v1 G.1 to G.6, H.2, J.2, M.2),
from the cell lines driver.py printed (X S1, O and N S2, I the code read from the pass's rows, W
S3, R S5; warm and cold).

  A        one slice item's time: 188.5 ms in a search of one project; in a search of every project
           94.25 ms today (1x) and 53.86 ms at ten times (10x)
  c_pass   the pass's cost a live row read with its windows: c_read + w x c_window, c_read the S2
           item read's p95 us a live row read (live search_items rows, and for status the issue
           rows), c_window its pass's p95 us a window kept beyond the item read, w the windows kept
           a live row read; the largest among the kind's filters and shares
  c_I      the exact read as spec v33 "At or below T" writes it: the code read from the rows the
           pass found, which reads only the code rows; its p95 us a row, the largest among the
           kind's one-project cells
  c_exact  S1's whole p95 us a row, the passing windows read again with their tests: what an exact
           read costs that reads them again after the pass, and the conservative cost
  c_visit  the S3 walk's p95 us a row handed up; the largest among the kind's cells
  f        the share of A the pass may take; the architect chooses it. For f in 0.1 to 0.5:
           R = f x A / c_pass, and R x w_min, the fewest windows a pass within R reaches (w_min the
           smallest w among the kind's pass cells: a status pass's issue rows bring no window);
           T = (1 - f) x A / c, for c each of c_I and c_exact; the cap = the largest
           hnsw.max_scan_tuples setting whose S3 p95 fits (1 - f) x A in every share run
  v        the rows a walk at the cap hands up: the most among the walks that kept fewer than
           their L
  gap      a slice is read exactly only after a pass within R, so its exact bound is
           min(T, R x w_min); it has a gap band where N > min(T, R x w_min) x v / L (L 1,700 or
           1,000 documents, 3,000 comments)
Lines: U the unit costs; C the split for each f, with its gaps; T the worst-cell figures, each given
the whole A, R from the item read alone (for comparison); G the gap of the T line; P each filter
and share's pass; F T per filter from its own S1 cells and a line through its 1% and 20% cells; M
per share the largest setting whose p95 fits A; K per cold cell, blocks read outside shared buffers
a unit, priced at a PD-SSD read at queue depth 1, 2 ms (prefilter-numbers.md section 3, from
dispatch://INFRA-7302/comment/72b7fe07), over the same cell's warm p95; E each S2 cell beside the
same cell with no other project in the database. A cold line other than K says how many of its
input runs followed an emptying that left the page cache full (NOT COLD); a line whose inputs come
from the kind's other scope says so.
"""
import math
import re
import sys

A = {("one", "smoke"): 188.5, ("one", "1x"): 188.5, ("one", "10x"): 188.5,
     ("every", "smoke"): 94.25, ("every", "1x"): 94.25, ("every", "10x"): 53.86}
L = {("document", "one"): 1700, ("document", "every"): 1000, ("comment", "one"): 3000, ("comment", "every"): 3000}
SHARES_OF_A = (0.1, 0.2, 0.3, 0.4, 0.5)
PD_SSD_US = 2000
FIELDS = ("stage", "temp", "filter", "share", "kind", "scope", "scale", "setting", "runs", "units_p50", "units_p95",
          "ms_p50", "ms_p95", "us_p50", "us_p95", "unit", "read", "hit")


def read_lines(paths):
    """The timed cells; where a cell's line comes more than once (a cold cell's lines are written
    again as each of its runs ends), its last line, which holds every run that ended."""
    cells = {}
    for path in paths:
        for line in open(path):
            parts = line.rstrip("\n").split("|")
            if parts[0] not in ("X", "O", "N", "I", "W", "R") or len(parts) != len(FIELDS):
                continue
            c = dict(zip(FIELDS, parts))
            for k in ("runs", "units_p50", "units_p95"):
                c[k] = int(c[k])
            for k in ("ms_p50", "ms_p95", "read", "hit"):
                c[k] = float(c[k])
            for k in ("us_p50", "us_p95"):
                c[k] = None if c[k] == "n/a" else float(c[k])
            m = re.search(r" emptied=(\d+)/(\d+)", c["setting"])
            c["emptied"] = (int(m.group(1)), int(m.group(2))) if m else None
            c["setting"] = re.sub(r" emptied=\d+/\d+", "", c["setting"])
            if c["stage"] == "W":
                c["kept"] = int(re.search(r" kept=(\d+)", c["setting"]).group(1))
                c["setting"] = re.sub(r" kept=\d+", "", c["setting"])
            cells[tuple(c[k] for k in FIELDS[:8])] = c
    return list(cells.values())


def note(cells):
    """For cold inputs, how many of their runs followed an emptying that left the page cache full."""
    marks = [c["emptied"] for c in cells if c and c["temp"] == "cold" and c["emptied"]]
    if not marks:
        return ""
    good, runs = sum(a for a, _ in marks), sum(b for _, b in marks)
    if good < runs:
        return f" [NOT COLD: {runs - good} of {runs} input runs followed an emptying that left the page cache full]"
    return f" [cold: all {runs} input runs followed an emptying]"


def of(cs, stage, kind, scope, scale, temp):
    """The stage's timed cells for the kind, scale and temperature, of the scope where it has any;
    otherwise of the kind's other scope, which the line then names."""
    mine = [c for c in cs if c["stage"] == stage and c["kind"] == kind and c["scale"] == scale and c["temp"] == temp
            and c["us_p95"] is not None]
    exact = [c for c in mine if scope in c["scope"].split(",")]
    return (exact, "") if exact or not mine else (mine, f" [inputs from scope {mine[0]['scope']}]")


def name(c):
    return f"{c['stage']} {c['filter']} {c['share']} {c['setting']}"


def worst(cs):
    return max(cs, key=lambda c: c["us_p95"]) if cs else None


def setting(c):
    return int(c["setting"].split("cap=")[1].split()[0])


def cell_limit(c):
    return int(re.search(r"L=(\d+)", c["setting"]).group(1))


def cap_of(w, budget):
    """The largest setting whose p95 fits budget in every share run, and v: the most rows a walk at
    it hands up among the walks that kept fewer than their own L. Answers (cap, v, text, inputs)."""
    shares = sorted({c["share"] for c in w})
    if not shares:
        return None, None, "not measured", []
    fitting = []
    for share in shares:
        fits = [setting(c) for c in w if c["share"] == share and c["ms_p95"] <= budget]
        if not fits:
            return None, None, f"none: share {share} fits no setting in {budget:.2f} ms", []
        fitting.append(max(fits))
    cap = min(fitting)
    at = [c for c in w if setting(c) == cap]
    short = [c for c in at if c["kept"] < cell_limit(c)]
    if short:
        top = max(short, key=lambda c: c["units_p50"])
        text = (f"setting {cap} fits {budget:.2f} ms in shares {', '.join(shares)}; v = {top['units_p50']} rows handed up (p50,"
                f" share {top['share']}, kept {top['kept']} of L {cell_limit(top)})")
    else:
        top = max(at, key=lambda c: c["units_p50"])
        text = (f"setting {cap} fits {budget:.2f} ms in shares {', '.join(shares)}; every walk at it reached its L,"
                f" so v = {top['units_p50']} rows (p50, share {top['share']}) is a floor")
    return cap, top["units_p50"], text, at


def main(paths):
    cs = read_lines(paths)
    keys = sorted({(c["kind"], c["scale"], c["temp"]) for c in cs if c["scale"] in {s for _, s in A}})
    print("H|U|warm or cold|kind|scope|scale|A ms|c_pass us a live row read with its windows (its cell), and w_min (its cell)"
          "|c_I us a row of the code read from the pass's rows (its cell)|c_exact us a row of S1 whole (its cell)"
          "|c_visit us a row handed up (its cell)")
    print("H|C|warm or cold|kind|scope|scale|f|R = f x A / c_pass, and R x w_min windows|T_I = (1 - f) x A / c_I"
          "|T_exact = (1 - f) x A / c_exact, a read again and conservative|cap: the largest setting whose p95 fits (1 - f) x A, and v"
          "|gap: N above min(T, R x w_min) x v / L, for T_I and T_exact")
    print("H|T|warm or cold|kind|scope|scale|A ms|R|T|cap (setting)|worst cell, each figure given the whole A: R = A / c_read, the item read"
          " alone (S2 p95 us a live row read)|T = A / c_exact (S1 p95 us a row, the pass inside it)|cap: the largest setting whose p95 fits A"
          "|A / c_visit (S3 p95 us a visit)")
    print("H|G|warm or cold|kind|scope|scale|L|the T line's gap: T x v / L")
    print("H|P|warm or cold|kind|scope|scale|filter|share|A ms|c_read|c_window|w, windows kept a live row read|c_pass = c_read + w x c_window"
          "|R_pass = A / c_pass")
    print("H|F|warm or cold|kind|scope|scale|filter|A ms|c_exact of the filter (its largest p95 a row)|T of the filter"
          "|fixed ms and us a row through its 1% and 20% cells (p95)|T through that line, (A - fixed) / slope")
    print("H|M|warm or cold|kind|scope|scale|share|A ms|the largest hnsw.max_scan_tuples whose S3 p95 fits A|its p95 ms"
          "|its rows handed up (p50, p95)|rows kept (p50) of L|the next setting's p95 ms")
    print("H|K|kind|stage|filter|share|scope|scale|setting|blocks read outside shared buffers a unit (after a restart)|warm p95 us a unit"
          "|PD-SSD-priced us a unit = warm + blocks x 2,000 us|what A pays for at that price")
    print("H|E|kind|filter|share|scope|scale|item read us a live row read (p95): with the other projects, without"
          "|pass ms (p95): with, without|live rows read: with, without|windows kept: with, without")
    for kind, scale, temp in keys:
        for scope in ("one", "every"):
            if (scope, scale) not in A:
                continue
            a, lim = A[(scope, scale)], L[(kind, scope)]
            head = f"{temp}|{kind}|{scope}|{scale}"
            x, xnote = of(cs, "X", kind, scope, scale, temp)
            o, onote = of(cs, "O", kind, scope, scale, temp)
            n, _ = of(cs, "N", kind, scope, scale, temp)
            w, wnote = of(cs, "W", kind, scope, scale, temp)
            # The code read runs in one-project S2 cells over INFRA's slice, the same rows a search
            # of every project reads exactly in that slice.
            one_project = lambda stage: [c for c in cs if c["stage"] == stage and c["kind"] == kind and c["scale"] == scale
                                         and c["temp"] == temp and c["scope"] == "one" and c["us_p95"] is not None]
            show = lambda val: "not measured" if val is None else str(val)

            passes = []
            for nc in n:
                oc = next((c for c in o if c["filter"] == nc["filter"] and c["share"] == nc["share"] and c["scope"] == nc["scope"]), None)
                if oc is None:
                    continue
                per = nc["units_p50"] / max(1, oc["units_p50"])
                c_window = nc["us_p95"] or 0.0
                passes.append((oc["us_p95"] + per * c_window, oc, nc, per, c_window))
            for c_pass, oc, nc, per, c_window in sorted(passes, key=lambda p: (p[1]["filter"], p[1]["share"])):
                print(f"P|{head}|{oc['filter']}|{oc['share']}|{a}|{oc['us_p95']:.3f}|{c_window:.3f}|{per:.2f}"
                      f"|{oc['us_p95']:.3f} + {per:.2f} x {c_window:.3f} = {c_pass:.3f}|{a} ms / {c_pass:.3f} us = {math.floor(a * 1000 / c_pass)}"
                      f"{onote}{note([oc, nc])}")
            top_pass = max(passes, key=lambda p: p[0]) if passes else None
            low_w = min(passes, key=lambda p: p[3]) if passes else None
            ci, cx, ww = worst(one_project("I")), worst(x), worst(w)

            unit = lambda c, cnote="": f"{c['us_p95']:.3f} ({name(c)}{cnote})" if c else "not measured"
            pass_text = (f"{top_pass[0]:.3f} ({top_pass[1]['filter']} {top_pass[1]['share']} over {top_pass[1]['scope']}{onote}),"
                         f" w_min {low_w[3]:.2f} ({low_w[1]['filter']} {low_w[1]['share']} over {low_w[1]['scope']})"
                         if top_pass else "not measured")
            inputs = ([top_pass[1], top_pass[2], low_w[1], low_w[2]] if top_pass else []) + [c for c in (ci, cx, ww) if c]
            print(f"U|{head}|{a}|{pass_text}|{unit(ci)}|{unit(cx, xnote)}|{unit(ww, wnote)}{note(inputs)}")
            for f in SHARES_OF_A:
                left = (1 - f) * a
                r = reach = None
                r_text = "not measured"
                if top_pass:
                    r = math.floor(f * a * 1000 / top_pass[0])
                    reach = math.floor(r * low_w[3])
                    r_text = f"{f} x {a} ms / {top_pass[0]:.3f} us = {r}; R x w_min = {r} x {low_w[3]:.2f} = {reach}"
                cap, v, cap_text, at = cap_of(w, left)
                ts, gaps = [], []
                for label, c in (("I", ci), ("exact", cx)):
                    if c is None:
                        ts.append("not measured")
                        gaps.append(f"{label} not measured")
                    else:
                        t = math.floor(left * 1000 / c["us_p95"])
                        ts.append(f"{1 - f:.1f} x {a} ms / {c['us_p95']:.3f} us = {t}")
                        bound = t if reach is None else min(t, reach)
                        gaps.append(f"{label}: {bound} x {v} / {lim} = {math.floor(bound * v / lim)}" if v is not None else f"{label} not measured")
                print(f"C|{head}|{f}|{r_text}|{ts[0]}|{ts[1]}|{cap_text}{wnote}|{'; '.join(gaps)}{note(inputs + at)}")

            wo = worst(o)
            r_item = math.floor(a * 1000 / wo["us_p95"]) if wo else None
            t_whole = math.floor(a * 1000 / cx["us_p95"]) if cx else None
            cap, v, cap_text, at = cap_of(w, a)
            formula = lambda c, val, cnote: (f"{a} ms / {c['us_p95']:.3f} us = {val} ({name(c)}{cnote})" if c else "not measured")
            by_visit = f"{a} ms / {ww['us_p95']:.3f} us = {math.floor(a * 1000 / ww['us_p95'])} ({name(ww)}{wnote})" if ww else "not measured"
            t_inputs = [wo, cx, ww] + at
            print(f"T|{head}|{a}|{show(r_item)}|{show(t_whole)}|{show(cap)}|{formula(wo, r_item, onote)}|{formula(cx, t_whole, xnote)}"
                  f"|{cap_text}{wnote}|{by_visit}{note(t_inputs)}")
            if t_whole is not None and v is not None:
                print(f"G|{head}|{lim}|{t_whole} x {v} / {lim} = {math.floor(t_whole * v / lim)}{wnote}{note(t_inputs)}")

            for flt in sorted({c["filter"] for c in x}):
                mine = [c for c in x if c["filter"] == flt]
                wf = worst(mine)
                tf = math.floor(a * 1000 / wf["us_p95"])
                lo = [c for c in mine if c["share"] == "1%"]
                hi = [c for c in mine if c["share"] == "20%"]
                fit = through = "not measured"
                if lo and hi and hi[0]["units_p50"] > lo[0]["units_p50"]:
                    slope = (hi[0]["ms_p95"] - lo[0]["ms_p95"]) * 1000 / (hi[0]["units_p50"] - lo[0]["units_p50"])
                    fixed = lo[0]["ms_p95"] - slope * lo[0]["units_p50"] / 1000
                    fit = f"{fixed:.2f} ms + {slope:.3f} us a row"
                    through = (f"({a} - {fixed:.2f}) ms / {slope:.3f} us = {math.floor((a - fixed) * 1000 / slope)}"
                               if slope > 0 and a > fixed else "none: the fixed part alone passes A" if a <= fixed else "slope not positive")
                print(f"F|{head}|{flt}|{a}|{wf['us_p95']:.3f} ({wf['share']})|{tf}|{fit}|{through}{note(mine)}")
            for share in sorted({c["share"] for c in w}):
                runs = sorted(((setting(c), c) for c in w if c["share"] == share), key=lambda q: q[0])
                fits = [(s, c) for s, c in runs if c["ms_p95"] <= a]
                if fits:
                    s, c = fits[-1]
                    after = [c2["ms_p95"] for s2, c2 in runs if s2 > s]
                    print(f"M|{head}|{share}|{a}|{s}|{c['ms_p95']:.2f}|{c['units_p50']}, {c['units_p95']}|{c['kept']} of {cell_limit(c)}"
                          f"|{f'{after[0]:.2f}' if after else 'none run above it'}{wnote}{note([c])}")
                else:
                    print(f"M|{head}|{share}|{a}|none: the smallest setting run, {runs[0][0]}, takes {runs[0][1]['ms_p95']:.2f} ms||||"
                          f"{wnote}{note([runs[0][1]])}")
    for c in cs:
        if c["temp"] != "cold" or c["us_p95"] is None:
            continue
        warm = next((m for m in cs if m["temp"] == "warm" and all(m[k] == c[k] for k in ("stage", "kind", "filter", "share", "scope", "scale", "setting"))), None)
        if warm is None or warm["us_p95"] is None:
            continue
        blocks = c["read"] / max(1, c["units_p50"])
        priced = warm["us_p95"] + blocks * PD_SSD_US
        a = A.get((c["scope"].split(",")[0], c["scale"]))
        pays = f"{a} ms / {priced:.1f} us = {math.floor(a * 1000 / priced)} (unit: {c['unit']})" if a else "no A for this scale"
        if c["stage"] == "R":
            pays = f"{priced * 3000 / 1000:.1f} ms for D 3,000"
        print(f"K|{c['kind']}|{c['stage']}|{c['filter']}|{c['share']}|{c['scope']}|{c['scale']}|{c['setting']}|{blocks:.2f}"
              f"|{warm['us_p95']:.3f}|{warm['us_p95']:.3f} + {blocks:.2f} x {PD_SSD_US} = {priced:.1f}|{pays}")
    for c in cs:
        if c["stage"] == "O" and c["scale"].endswith("-alone"):
            base = c["scale"][:-len("-alone")]
            match = lambda stage, s: next((m for m in cs if m["stage"] == stage and m["scale"] == s and m["temp"] == c["temp"] and m["kind"] == c["kind"]
                                           and m["filter"] == c["filter"] and m["share"] == c["share"] and m["scope"] == c["scope"]), None)
            with_o, with_n, without_n = match("O", base), match("N", base), match("N", c["scale"])
            if with_o and with_n and without_n:
                fmt = lambda val: "n/a" if val is None else f"{val:.3f}"
                print(f"E|{c['kind']}|{c['filter']}|{c['share']}|{c['scope']}|{base}|{fmt(with_o['us_p95'])}, {fmt(c['us_p95'])}"
                      f"|{with_n['ms_p95']:.2f}, {without_n['ms_p95']:.2f}|{with_o['units_p50']}, {c['units_p50']}"
                      f"|{with_n['units_p50']}, {without_n['units_p50']}")


if __name__ == "__main__":
    if len(sys.argv) < 2:
        print(__doc__, file=sys.stderr)
        sys.exit(64)
    main(sys.argv[1:])
