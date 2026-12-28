"""bench.py DIR ROUNDS: times today's Pivot and the trial in its forms on one machine, and splits the runs in which nothing changed.

Every run is checked: how many stages ran, and that the outputs of all kinds are the same bytes. Rows go to DIR/rows.json.
"""
import json, os, pathlib, statistics, sys

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import lp, parts, same

KINDS = ["today", "trial", "program", "library"]
SPLIT = ["today", "program", "library"]


def ran(how):
    return sum(status == "ran" for status, _ in how.values())


def rest(e, root):
    for number in range(1, 7):
        how, _, _ = lp.repro(e, root)
        if ran(how) == 0:
            return number
    raise SystemExit(f"UNKNOWN: {root} never came to rest")


def main():
    base, rounds = pathlib.Path(sys.argv[1]).resolve(), int(sys.argv[2])
    base.mkdir(parents=True)
    rows = []

    def note(**row):
        rows.append(row)
        (base / "rows.json").write_text(json.dumps(rows, indent=1))
        if "ms" in row:
            print(f"{row['round']} {row['kind']:8} {row['case']:16} {row['ms']:7.0f} ms  {row['ran']} ran  load {row['load']:.1f}", flush=True)

    split = {}
    for kind in SPLIT:
        lp.make(kind, base / f"split-{kind}")
        split[kind] = base / f"split-{kind}"
        for _ in range(6):
            _, count, missed = parts.parts(kind, split[kind])
            if count == 0:
                break
        else:
            raise SystemExit("UNKNOWN: the split project never came to rest")
        note(kind=kind, case="split: not found", round=-1, missed=missed)
    for number in range(rounds):
        turn = number % len(KINDS)
        kinds = KINDS[turn:] + KINDS[:turn]
        made, outs = {}, {}

        def one(kind, case, expect):
            root, e = made[kind]
            how, took, _ = lp.repro(e, root)
            note(kind=kind, case=case, round=number, ms=took * 1000, ran=ran(how), of=len(how), load=os.getloadavg()[0])
            if ran(how) not in expect:
                raise SystemExit(f"{kind}, {case}: {ran(how)} ran, not {expect}")
            outs[kind] = lp.outputs(root)

        def alike(what):
            assert all(outs[kind] == outs[KINDS[0]] and outs[kind] for kind in KINDS), f"other outputs: {what}"

        for kind in kinds:
            made[kind] = lp.make(kind, base / f"r{number}-{kind}")
        for kind in kinds:
            one(kind, "first run", {32})
        alike("first run")
        first = dict(outs[KINDS[0]])
        for kind in kinds:
            root, e = made[kind]
            note(kind=kind, case="runs until rest", round=number, runs=rest(e, root))
        for _ in range(3):
            for kind in kinds:
                one(kind, "nothing changed", {0})
        for kind in kinds:
            same.swap(made[kind][0] / "pipelib/helpers.py", "BASE = 7", "BASE = 5")
        for kind in kinds:
            one(kind, "one edit", {31})
        alike("edit")
        assert outs[KINDS[0]] != first, "the edit changed no output, so the check of outputs shows nothing"
        for kind in kinds:
            same.swap(made[kind][0] / "pipelib/helpers.py", "BASE = 5", "BASE = 7")
        for kind in kinds:
            one(kind, "edit undone", range(33))
        alike("undone")
        for _ in range(3):
            for kind in SPLIT[number % 3:] + SPLIT[: number % 3]:
                found, count, _ = parts.parts(kind, split[kind])
                if count:
                    raise SystemExit(f"split {kind}: {count} ran")
                note(kind=kind, case="split", round=number, parts=found)
    table(rows)


def table(rows):
    print("\n| ms, median (lowest to highest) | " + " | ".join(KINDS) + " |")
    for case in ("first run", "nothing changed", "one edit", "edit undone"):
        cells = []
        for kind in KINDS:
            took = [row["ms"] for row in rows if row["kind"] == kind and row["case"] == case]
            cells.append(f"{statistics.median(took):.0f} ({min(took):.0f} to {max(took):.0f}), n={len(took)}")
        print(f"| {case} | " + " | ".join(cells) + " |")
    table_of_parts(rows)


def table_of_parts(rows):
    for kind in SPLIT:
        runs = [row["parts"] for row in rows if row["kind"] == kind and row["case"] == "split"]
        wholes = [one["whole"] for one in runs]
        print(f"\n{kind}: nothing changed, {len(runs)} runs, whole {statistics.median(wholes):.0f} ({min(wholes):.0f} to {max(wholes):.0f}); below the mean of each part, so that they add up")
        total = 0
        for name in sorted({name for one in runs for name in one if name != "whole"}):
            values = [one.get(name, 0) for one in runs]
            total += statistics.mean(values)
            print(f"  {statistics.mean(values):7.1f}  ({min(values):.1f} to {max(values):.1f})  {name}")
        print(f"  {total:7.1f}  the sum; the mean of the whole is {statistics.mean(wholes):.1f}")


if __name__ == "__main__":
    if len(sys.argv) == 2:
        table(json.loads(pathlib.Path(sys.argv[1]).read_text()))
    else:
        main()
