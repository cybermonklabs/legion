#!/usr/bin/env python3
"""compare-r5.py OUT: the report of sweep/measure-r5.sh's two measurements, from OUT/*.measure.

(1) For each generator and mode (marker off, nothing before the answer, b0d0 no drop, b0d1 a drop):
the seeds that read worse than main with the no-marker rule (rule) and with it lifted (lifted).
Saw and breaks: a seed is worse where any surface's looks differ from that surface's looks in the
main play (MEASURE_MAIN=1). Others: a seed is worse where the judge lists a '(1)' entry. Each list
comes with example readings (rule, lifted, main) of its first seeds.

(2) Others with its own deliveries and the marker: the hard-break figures, each counted as it
says, with the old value (measured at 18bc9ffb) beside it, then the per-seed lists.

(3) Saw with its own deliveries and the marker (MEASURE_SAW_ACCOUNT=1, batch files named
p3-saw-account-*.measure): question 1's saw figures, Bob's Y lost through his Undo of a break and
the breaks Alice deleted that come back, each with its old value (measured at f1f7e03e) beside it.
Each section prints only where its batch files are in OUT.
"""
import collections
import glob
import json
import os
import re
import sys

out = sys.argv[1]
LIVE_FRAME_SEEDS = {922, 1366, 1433, 1439}
BR = '<hardbreak[["isInline",false]]>'

p1 = collections.defaultdict(dict)  # (mode, play, generator) -> seed -> data
p2 = {}  # seed -> data
p3 = {}  # seed -> data
for path in sorted(glob.glob(os.path.join(out, "*.measure"))):
    name = os.path.basename(path)
    m1 = re.match(r"p1-(b0d[01])-(rule|lifted|main)-(saw|breaks|others)-\d+\.measure$", name)
    m2 = re.match(r"p2-own-account-others-\d+\.measure$", name)
    m3 = re.match(r"p3-saw-account-\d+\.measure$", name)
    if m1 is None and m2 is None and m3 is None:
        continue
    for line in open(path, errors="replace"):
        try:
            _, generator, seed, data = line.rstrip("\n").split(" ", 3)
            parsed = json.loads(data)
        except ValueError:
            print(f"unreadable line in {name}: {line[:200]}")
            continue
        if m1 is not None:
            mode, play, gen = m1.groups()
            p1[(mode, play, gen)][int(seed)] = parsed
        elif m3 is not None:
            p3[int(seed)] = parsed
        else:
            p2[int(seed)] = parsed


def saw_section() -> None:
    """(3): question 1's saw figures, by item, from each seed's account."""
    if not p3:
        return
    seeds = sorted(p3)
    acc = {s: p3[s]["account"] for s in seeds}
    server = -1  # reads are Alice's, Bob's, then the server's
    print("\n# (3) saw, own deliveries, marker on: Bob's Y lost through his Undo of a break, and the breaks Alice deleted")
    print(f"measured seeds: {len(seeds)}; seeds 1-120 not measured: {sorted(set(range(1, 121)) - set(seeds))}")
    print(
        "Counted by item on the server (every surface's state is in the per-seed list): Bob's Y is the Y item his view "
        "holds after his later edits; a play keeps it where the server holds that item (o), an item the play's carry "
        "wrote for it (c, by the carry's record of its runs and writes) or another item of Y (y); it is lost where "
        "the server holds no Y (-). The head is sawRun's play, the no-edit run its play without Alice's structural "
        "edit, main sawPlay(run, true, { carry: false })."
    )
    undo_y = [s for s in seeds if acc[s]["later"] == "types Y and puts a break and undoes it"]
    y_only = [s for s in seeds if acc[s]["later"] == "types Y"]
    undo_only = [s for s in seeds if acc[s]["later"] == "puts a break and undoes it"]
    lost = lambda s, play: acc[s]["y"][play][server] == "-"
    head_lost = [s for s in undo_y if lost(s, "head")]
    only_change = [s for s in head_lost if not lost(s, "bare")]
    both = [s for s in head_lost if lost(s, "bare")]
    bare_only = [s for s in undo_y if lost(s, "bare") and not lost(s, "head")]
    main_lost = [s for s in head_lost + bare_only if lost(s, "main")]
    print(f"\n## Bob's Y and his Undo of a break")
    print(f"- seeds where Bob types Y, then puts a break and undoes it: {len(undo_y)}; types Y only: {len(y_only)}; puts a break and undoes it only: {len(undo_only)}")
    print(f"- Y lost at head where the no-edit run keeps it: {len(only_change)} (old 10): {only_change}")
    print(f"- Y lost at head and in the no-edit run: {len(both)} (old 5, 'even with no structural edit'): {both}")
    print(f"- Y lost in the no-edit run but kept at head: {len(bare_only)}: {bare_only}")
    print(f"- of the seeds above ({len(head_lost) + len(bare_only)}), main loses Y in {len(main_lost)} (old: all 15)")
    print(f"- Y lost at main in all {len(undo_y)} seeds with the Undo: {len([s for s in undo_y if lost(s, 'main')])}; in the {len(y_only)} with Y only: {len([s for s in y_only if lost(s, 'main')])}")
    print(f"- for contrast, Y lost at head with no Undo (types Y only): {len([s for s in y_only if lost(s, 'head')])}: {[s for s in y_only if lost(s, 'head')]}")
    kinds = collections.Counter(acc[s]["y"]["head"][server] for s in undo_y + y_only)
    print(f"- how the head holds Y on the server, every seed with Y: {dict(sorted(kinds.items()))} (o own item, c the carry's write, y another item of Y, - lost)")
    deleted = [(s, d) for s in seeds for d in acc[s]["deleted"]]
    aimed = sum(acc[s]["aimed"] for s in seeds)
    back = lambda d, play: d[play][server] != "-"
    head_back = [(s, d) for s, d in deleted if back(d, "head")]
    main_back = [(s, d) for s, d in deleted if back(d, "main")]
    clamp = lambda s, play: max(0, min(acc[s]["extra"][play][server], len(acc[s]["deleted"])))
    count_head = sum(clamp(s, "head") for s in seeds)
    count_main = sum(clamp(s, "main") for s in seeds)
    unpaired = sum(acc[s]["unpaired"]["head"] for s in seeds)
    print(f"\n## The breaks Alice deleted")
    print(f"- breaks Alice's editor deleted, by item: {len(deleted)} (old 93); she aimed at {aimed}")
    print(f"- come back at head, by item (the server holds an item the carry wrote for it): {len(head_back)} (old 11): {[(s, d['id']) for s, d in head_back]}")
    print(f"- come back at head, by count (each seed's server breaks less those she kept, at most her deletes): {count_head}")
    print(f"- come back at main, by item: {len(main_back)}; by count: {count_main} (old none)")
    print(f"- carry writes the head's record did not pair with a run: {unpaired} in seeds {[s for s in seeds if acc[s]['unpaired']['head']]}; a break back through one of them counts by count, not by item")
    print("\n## per-seed list (saw)")
    print("seed later(Y = types Y, U = puts a break and undoes it); Y head/bare/main per surface; deleted breaks: item aimed? head/bare/main per surface; extra breaks head/bare/main on the server")
    for s in seeds:
        a = acc[s]
        later = {"types Y": "Y", "puts a break and undoes it": "U", "types Y and puts a break and undoes it": "YU"}[a["later"]]
        y = "-" if a["y"] is None else f"{a['y']['head']}/{a['y']['bare']}/{a['y']['main']}"
        dels = " ".join(f"{d['id']}{'' if d['aimed'] else '!'} {d['head']}/{d['bare']}/{d['main']}" for d in a["deleted"])
        ex = "/".join(str(a["extra"][play][server]) for play in ("head", "bare", "main"))
        print(f"{s} {later} Y:{y} | {dels or '.'} | extra {ex}")


def compact(text: str) -> str:
    return text.replace(BR, "<br>")


def short(value: str, size: int = 240) -> str:
    return value if len(value) <= size else value[:size] + "…"


def surfaces_text(data: dict | None, field: str) -> str:
    """Each surface's reading, one value where all agree."""
    if data is None:
        return "(not measured)"
    reads = data.get(field)
    if reads is None:
        return "(none)"
    if isinstance(reads[0], list):  # others: [surface, looks]
        values = [compact(v) for _, v in reads]
        names = [s for s, _ in reads]
    else:
        values = [compact(v) for v in reads]
        names = [str(k) for k in range(len(values))]
    if len(set(values)) == 1:
        return f"all: {values[0]}"
    return "; ".join(f"{n}: {v}" for n, v in zip(names, values))


def worse_entries(data: dict) -> list:
    return [e for e in data.get("worse") or [] if str(e).startswith("(1)")]


def looks_of(data: dict):
    reads = data.get("looks") if "looks" in data else data.get("reads")
    return json.dumps(reads)


def texts_of(data: dict):
    return json.dumps(data.get("reads"))


def answered(gen: str, data: dict) -> bool:
    """Whether a page of the seed reads a reconnect's answer, the only reading the marker changes."""
    if gen == "others":
        return data.get("via") == "a reconnect" or data.get("carolSees") == "neither"
    return data.get("via") == "a reconnect"


def oracle(data: dict | None) -> str:
    if data is None:
        return "?"
    return "fails" if data.get("failures") else "passes"


def reasons(gen: str, data: dict) -> set:
    """The oracle's misses, without the surface's text: breaks writes `<text>: <miss>`; saw writes
    `<text>, not <accepted>`, which names no miss, or `<text>: <miss>`."""
    found = set()
    for failure in data.get("failures") or []:
        failure = str(failure)
        if gen == "saw" and ", not " in failure and ": " not in failure:
            found.add("a text the oracle does not accept")
        else:
            found.add(failure.split(": ", 1)[-1])
    return found


if p1:
    print("# (1) marker off, nothing before the answer: seeds worse than main, rule and lifted")
    print("Saw and breaks: a seed counts where some surface's looks (letters, marks, authorship, nodes) differ from")
    print("that surface's in the main play (MEASURE_MAIN=1). Only a seed with a reconnect reads an answer, so only")
    print("there can the marker or the rule change a reading; a seed without one reads with the carry at work, and")
    print("differs from main wherever the carry keeps Bob's edits. Each differing seed with an answer is classed by")
    print("the generator's own oracle: a reading with a miss the oracle names that main's lacks reads worse than")
    print("main by the oracle (saw's oracle names no miss for a text it does not accept).")
    print("Others: a seed counts where the judge (judgeSeed) lists a '(1)' entry, worse than its own main play.")
for gen in ("saw", "breaks", "others") if p1 else ():
    for mode in ("b0d0", "b0d1"):
        rule = p1.get((mode, "rule", gen), {})
        lifted = p1.get((mode, "lifted", gen), {})
        main = p1.get((mode, "main", gen), {})
        answer_seeds = sorted(s for s, d in rule.items() if answered(gen, d))
        print(
            f"\n## {gen} {mode}: measured rule {len(rule)}, lifted {len(lifted)}, main {len(main)}; "
            f"seeds with a reconnect's answer: {len(answer_seeds)}"
        )
        worse = {}
        oracle_worse = {"rule": [], "lifted": []}
        if gen == "others":
            for play, data in (("rule", rule), ("lifted", lifted), ("main", main)):
                worse[play] = sorted(s for s, d in data.items() if worse_entries(d))
            for play, data in (("rule", rule), ("lifted", lifted)):
                both = sorted(set(data) & set(main))
                differ = [s for s in both if looks_of(data[s]) != looks_of(main[s])]
                in_answer = [s for s in differ if answered(gen, data[s])]
                print(
                    f"- {play}: '(1)' seeds {len(worse[play])} ({len([s for s in worse[play] if answered(gen, data[s])])} with an answer); "
                    f"looks differ from the MEASURE_MAIN=1 play on some surface in {len(differ)} of {len(both)} ({len(in_answer)} with an answer)"
                )
            print(f"- the MEASURE_MAIN=1 play's own '(1)' seeds: {len(worse['main'])}: {worse['main']}")
        else:
            for play, data in (("rule", rule), ("lifted", lifted)):
                both = sorted(set(data) & set(main))
                differ = [s for s in both if looks_of(data[s]) != looks_of(main[s])]
                texts = [s for s in both if texts_of(data[s]) != texts_of(main[s])]
                worse[play] = [s for s in differ if answered(gen, data[s])]
                classes = collections.Counter(f"{play} {oracle(data[s])}, main {oracle(main[s])}" for s in worse[play])
                print(
                    f"- {play}: compared {len(both)}; looks differ from main in {len(differ)} ({len(differ) - len(worse[play])} without an answer, "
                    f"{len(worse[play])} with one); texts differ in {len(texts)}; oracle fails {len([s for s in both if data[s].get('failures')])} "
                    f"(main {len([s for s in both if main[s].get('failures')])})"
                )
                print(f"  - with an answer, by the oracle: {dict(sorted(classes.items()))}")
                oracle_worse[play] = [s for s in worse[play] if reasons(gen, data[s]) - reasons(gen, main[s])]
                print(
                    f"  - with an answer, {play} has a miss the oracle names that main lacks: {len(oracle_worse[play])}: {oracle_worse[play]}"
                )
        for play in ("rule", "lifted"):
            print(f"- worse than main, {play}: {len(worse[play])}: {worse[play]}")
        only_lifted = sorted(set(worse["lifted"]) - set(worse["rule"]))
        only_rule = sorted(set(worse["rule"]) - set(worse["lifted"]))
        print(f"- worse rule-lifted only: {len(only_lifted)}: {only_lifted}")
        print(f"- worse with the rule only: {len(only_rule)}: {only_rule}")
        both = sorted(set(rule) & set(lifted))
        moved = [s for s in both if looks_of(rule[s]) != looks_of(lifted[s])]
        moved_answer = [s for s in moved if answered(gen, rule[s])]
        print(f"- rule and lifted read differently: {len(moved)} ({len(moved_answer)} with an answer): {moved}")
        shown = set()
        for label, seeds in (
            ("rule-lifted only", only_lifted),
            ("lifted has a miss main lacks", oracle_worse["lifted"]),
            ("rule has a miss main lacks", oracle_worse["rule"]),
            ("with the rule", worse["rule"]),
            ("rule-lifted", worse["lifted"]),
        ):
            for seed in seeds[:4]:
                if seed in shown:
                    continue
                shown.add(seed)
                print(f"  - example ({label}) seed {seed}, {rule.get(seed, {}).get('via')}:")
                for play, data in (("rule", rule), ("lifted", lifted), ("main", main)):
                    d = data.get(seed)
                    if gen == "others":
                        server = None if d is None else dict(d.get("reads") or []).get("server")
                        print(f"    - {play}: server {short(compact(server or '(none)'), 400)}")
                        if d is not None and worse_entries(d):
                            print(f"      (1): {short(' / '.join(worse_entries(d)), 500)}")
                    else:
                        print(f"    - {play} (oracle {oracle(d)}): {short(surfaces_text(d, 'reads'), 400)}")
                        if d is not None and d.get("failures"):
                            print(f"      oracle: {short(compact(str(d['failures'][0])), 300)}")

seeds = sorted(p2)
if not seeds:
    saw_section()
    sys.exit(0)
print("\n# (2) others, own deliveries, marker on: Bob's typed hard breaks")
print(f"measured seeds: {len(seeds)} (of them LIVE_FRAME_SEEDS, which the generated test leaves out: {sorted(LIVE_FRAME_SEEDS & set(seeds))})")
missing = sorted(set(range(1, 1501)) - set(seeds))
print(f"seeds 1-1500 not measured: {missing}")


def acc(seed):
    return p2[seed]["account"]


def at(seed, play, surface="server"):
    a = acc(seed)
    return a["counts"][play][a["surfaces"].index(surface)]


def fewer(seed, how):
    a = acc(seed)
    pairs = list(zip(a["counts"]["head"], a["counts"]["bare"]))
    if how == "server":
        return at(seed, "head") < at(seed, "bare")
    if how == "any":
        return any(h < b for h, b in pairs)
    return all(h < b for h, b in pairs)


def state(b, play, surface_index):
    return b[play][surface_index]


def server_index(seed):
    return acc(seed)["surfaces"].index("server")


def trace_breaks(seed):
    """Bob's break edits as the trace gives them, each with the tokens beside it in his view as he
    typed it, and his view after his edits. A token is ('o', i) a letter of the seed's text, ('p', i)
    a letter Alice typed before the race, ('L',) the letter Bob typed earlier, ('S',) the seed's
    break or ('B', k) his break of edit k."""
    trace = acc(seed)["trace"]
    view = [("S",) if ch == "\n" else ("o", i) for i, ch in enumerate(trace["unitText"])]
    for k, typed in enumerate(trace["pretyped"]):
        view.insert(typed["at"], ("p", k))
    if trace["bobLetter"]:
        view.insert(trace["bobLetter"]["at"], ("L",))
    put = []
    taken = None
    for k, edit in enumerate(trace["edits"]):
        if edit["kind"] == "delete":
            taken = (edit["at"], view[edit["at"]:edit["at"] + edit["length"]])
            del view[edit["at"]:edit["at"] + edit["length"]]
        elif edit["kind"] == "break":
            at_ = edit["at"]
            put.append({"k": k, "before": view[at_ - 1] if at_ > 0 else None, "after": view[at_] if at_ < len(view) else None})
            view.insert(at_, ("B", k))
        elif taken is not None:
            view[taken[0]:taken[0]] = taken[1]
    return put, view


def is_letter(token):
    return token is not None and token[0] in ("o", "p", "L")


def seed_letters(seed):
    put, _ = trace_breaks(seed)
    return any(each["before"] is not None and each["before"][0] == "o" and each["after"] is not None and each["after"][0] == "o" for each in put)


def standing_with_neighbours(seed):
    put, view = trace_breaks(seed)
    return any(
        is_letter(each["before"]) and is_letter(each["after"]) and ("B", each["k"]) in view and each["before"] in view and each["after"] in view
        for each in put
    )


MIDS = {
    "a": ("Bob put a break between two letters of his view as he typed it (one he deleted later counts)", lambda s: acc(s)["midAny"]),
    "b": ("a break of Bob's that stands after his edits stood between two letters as he typed it", lambda s: any(b["mid"] for b in acc(s)["breaks"])),
    "c": ("a break of Bob's stands between two letters of his view after all his edits", lambda s: any(b["midEnd"] for b in acc(s)["breaks"])),
    "d": ("as (a), both letters being letters of the seed's own text, not ones Alice typed before the race or the letter Bob typed earlier", seed_letters),
    "e": ("as (a), and that break and both letters still stand in his view after his edits", standing_with_neighbours),
    "f": ("a break of Bob's stands between two letters on the server in the run with no structural edit", lambda s: any(b["bareMid"] for b in acc(s)["breaks"])),
}
UNDOS = {
    "edit": ("Bob's edits include an Undo", lambda s: acc(s)["undo"]),
    "drawn": ("the seed's trace draws an Undo (undoes), whether or not an Undo edit follows", lambda s: acc(s)["trace"]["undoes"]),
}
FOURTHS = {
    "i": ("the checker names some token of the seed under the fourth case", lambda s: acc(s)["namesFourth"]),
    "ii": ("the checker names one of Bob's standing breaks under the fourth case", lambda s: any(b["named"] == "fourth" for b in acc(s)["breaks"])),
    "iii": ("the server's fit uses the fourth case (head.cases.fourth > 0)", lambda s: acc(s)["casesFourth"] > 0),
}
FEWER = {
    "server": "the server's hard breaks (inline nodes of the unit) in the head are fewer than in the run with no structural edit",
    "any": "on some surface, the head's hard breaks are fewer than that surface's in the run with no structural edit",
}

for label, pool in (("all measured seeds", seeds), ("without LIVE_FRAME_SEEDS", [s for s in seeds if s not in LIVE_FRAME_SEEDS])):
    print(f"\n## mid-text break seeds, {label} (old, at 18bc9ffb: 233 seeds; 179 fewer; 134 of those name the fourth case; 140 of the 233 name it)")
    print("row: mid definition, Undo seeds left out by; n; fewer (server) [any]; of the fewer, name the fourth case (i) (ii) (iii); of the n, name it (i) (ii) (iii)")
    for mk, (_, mf) in MIDS.items():
        for uk, (_, uf) in UNDOS.items():
            base = [s for s in pool if not uf(s) and mf(s)]
            few = [s for s in base if fewer(s, "server")]
            few_any = [s for s in base if fewer(s, "any")]
            among = [len([s for s in few if f(s)]) for _, f in FOURTHS.values()]
            of_all = [len([s for s in base if f(s)]) for _, f in FOURTHS.values()]
            print(f"- ({mk}, {uk}): n {len(base)}; fewer {len(few)} [{len(few_any)}]; of the fewer {among[0]} {among[1]} {among[2]}; of the n {of_all[0]} {of_all[1]} {of_all[2]}")
print("\ndefinitions:")
for k, (d, _) in MIDS.items():
    print(f"- mid ({k}): {d}")
for k, (d, _) in UNDOS.items():
    print(f"- Undo seeds ({k}): {d}")
for k, d in FEWER.items():
    print(f"- fewer ({k}): {d}")
for k, (d, _) in FOURTHS.items():
    print(f"- names the fourth case ({k}): {d}")


def kept_at(b, seed, play):
    return state(b, play, server_index(seed)) != "-"


def every_surface(b, play):
    return len(set(b[play])) == 1


for label, pool in (("all measured seeds", seeds), ("without LIVE_FRAME_SEEDS", [s for s in seeds if s not in LIVE_FRAME_SEEDS])):
    print(f"\n## the fourth case's breaks, {label}")
    print("(old: 580 breaks that the fourth case names by the typist's own item; at head 60 kept (55 by the carry's own write), 520 lost (518 that the no-edit run keeps, 2 lost in both); all 580 lost at main)")
    fourth = [(s, b) for s in pool for b in acc(s)["breaks"] if b["named"] == "fourth"]
    own = [(s, b) for s, b in fourth if b["bobs"]]
    for flabel, group in (("named fourth", fourth), ("named fourth, own item Bob's", own)):
        si = lambda s: server_index(s)
        kept_own = [(s, b) for s, b in group if b["head"][si(s)] == "o"]
        kept_carry = [(s, b) for s, b in group if b["head"][si(s)] == "c"]
        lost = [(s, b) for s, b in group if b["head"][si(s)] == "-"]
        lost_bare_keeps = [(s, b) for s, b in lost if b["bare"][si(s)] == "o"]
        main_keeps = [(s, b) for s, b in group if b["main"][si(s)] == "o"]
        split = [(s, b) for s, b in group if not (every_surface(b, "head") and every_surface(b, "bare") and every_surface(b, "main"))]
        print(
            f"- {flabel}: {len(group)} breaks in {len({s for s, _ in group})} seeds; at head kept {len(kept_own) + len(kept_carry)} "
            f"({len(kept_carry)} by the carry's own write, {len(kept_own)} by its own item), lost {len(lost)} "
            f"({len(lost_bare_keeps)} that the no-edit run keeps, {len(lost) - len(lost_bare_keeps)} lost in both); "
            f"main keeps {len(main_keeps)}; surfaces disagree on {len(split)}"
        )
    noown = [(s, b) for s, b in fourth if not b["bobs"]]
    if noown:
        print(f"- named fourth whose own item is not Bob's: {[(s, b['name'], b['id']) for s, b in noown]}")

    print(f"\n## Bob's typed hard breaks, {label}")
    print("(old: 908 hard breaks that Bob typed in the 1,500 seeds, 361 kept at head, main keeps none)")
    typed = sum(acc(s)["typed"] for s in pool)
    standing = [(s, b) for s in pool for b in acc(s)["breaks"]]
    standing_own = [(s, b) for s, b in standing if b["bobs"]]
    print(f"- break edits Bob made (one he deleted later included): {typed}")
    for flabel, group in (("standing in his view after his edits", standing), ("standing, own item Bob's", standing_own)):
        kept_own = [x for x in group if x[1]["head"][server_index(x[0])] == "o"]
        kept_carry = [x for x in group if x[1]["head"][server_index(x[0])] == "c"]
        lost = [x for x in group if x[1]["head"][server_index(x[0])] == "-"]
        bare_keeps = [x for x in group if x[1]["bare"][server_index(x[0])] == "o"]
        main_keeps = [x for x in group if x[1]["main"][server_index(x[0])] == "o"]
        print(
            f"- {flabel}: {len(group)}; at head kept {len(kept_own) + len(kept_carry)} ({len(kept_carry)} by the carry's own write, "
            f"{len(kept_own)} by its own item), lost {len(lost)}; the no-edit run keeps {len(bare_keeps)}; main keeps {len(main_keeps)}"
        )
    classes = collections.Counter()
    for s, b in standing:
        i = server_index(s)
        classes[(b["named"] or "unnamed", "head kept" if b["head"][i] != "-" else "head lost", "bare keeps" if b["bare"][i] == "o" else "bare loses")] += 1
    print("- standing breaks by the checker's name, head and no-edit run (server):")
    for key, count in sorted(classes.items()):
        print(f"  - {' / '.join(key)}: {count}")

print("\n## per-seed table: every seed in which Bob makes a break edit")
print(
    "seed; U: Bob's edits include an Undo, D: the trace draws one; the mid definitions it meets (a-f); "
    "server hard breaks head/bare/main; F fewer on the server, f on some surface only; names the fourth "
    "case (1 2 3 for i ii iii); L a LIVE_FRAME seed; then each break of Bob's that stands after his edits: "
    "name@item, the checker's name for it (4 fourth, C collected items, R retyped, - none), * own item not "
    "Bob's, and head/bare/main on each surface in the seed's order, server last (o its own item, c the "
    "carry's write, - lost)"
)
NAMED = {"fourth": "4", "collected items": "C", "retyped": "R", None: "-"}
for s in seeds:
    a = acc(s)
    if a["typed"] == 0:
        continue
    undo = ("U" if a["undo"] else "") + ("D" if a["trace"]["undoes"] else "")
    mids = "".join(k for k, (_, f) in MIDS.items() if f(s))
    flag = "F" if fewer(s, "server") else ("f" if fewer(s, "any") else "")
    names = "".join(n for n, (_, f) in zip("123", FOURTHS.values()) if f(s))
    breaks = " ".join(
        f"{b['name'].replace('break ', 'b')}@{b['id']} {NAMED.get(b['named'], b['named'])}{'' if b['bobs'] else '*'} {b['head']}/{b['bare']}/{b['main']}"
        for b in a["breaks"]
    )
    print(
        f"{s} {undo or '.'} {mids or '.'} {at(s, 'head')}/{at(s, 'bare')}/{at(s, 'main')} {flag or '.'} {names or '.'}"
        f"{' L' if s in LIVE_FRAME_SEEDS else ''} | {breaks}"
    )

saw_section()
