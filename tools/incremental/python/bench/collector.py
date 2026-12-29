"""collector.py DIR ROUNDS: the CPU time of Pivot's answers in both forms, with and without Python's search for unused memory (gc)."""
import pathlib, statistics, sys

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import lp, parts

base, rounds = pathlib.Path(sys.argv[1]).resolve(), int(sys.argv[2])
base.mkdir(parents=True)
plain = lp.env
switch = {}
lp.env = lambda kind, home, more=None: plain(kind, home, {**(more or {}), **switch})
for kind in ("program", "library"):
    lp.make(kind, base / kind)
    for _ in range(6):
        if parts.parts(kind, base / kind)[1] == 0:
            break
    else:
        raise SystemExit("UNKNOWN: it never came to rest")
rows = {}
for _ in range(rounds):
    for off in ("on", "off"):
        switch["LP_GC"] = off
        for kind in ("program", "library"):
            found, ran, _ = parts.parts(kind, base / kind)
            assert ran == 0
            answers = sum(value for name, value in found.items() if name.startswith("Pivot's answers") and "waiting" not in name)
            rows.setdefault((kind, off), []).append((answers, found["whole"], found["Pivot: imports"]))
for (kind, off), all_ in rows.items():
    for place, what in enumerate(("answers, CPU", "whole", "imports")):
        values = [one[place] for one in all_]
        print(f"{kind:8} gc {off:3} {what:13} {statistics.median(values):6.0f} ({min(values):.0f} to {max(values):.0f})")
