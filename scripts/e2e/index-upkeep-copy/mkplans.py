"""Write the plan files of the copy measurement's runs (f-a to f-p4-44, f-s31 to f-s40, m-a, m-b, m-e).
Scale m (1M live rows): graph-fit maintenance_work_mem 12GB.  Scale f (6.4M live rows): 56GB.
usage: mkplans.py OUTDIR
"""
import json
import os
import sys

HNSW_ORDER = ["embeddings_cosine_issue", "embeddings_cosine_ask_part", "embeddings_cosine_message_block", "embeddings_cosine"]
PERKIND = HNSW_ORDER[:3]


def cycle(label, mwm, workers, steady_wait=3600, second=True, vac_cap=None):
    """Rebuild the four graphs (per-kind first, the shared graph last), read the state, clean up at once,
    read the state; one hour later the cleanup again (steady state); then a second whole cycle."""
    v = {"do": "vacuum", "label": f"{label}-cleanup1"}
    if vac_cap:
        v["cap_s"] = vac_cap
    steps = [{"do": "reindex", "label": f"{label}-rebuild1", "indexes": HNSW_ORDER, "mwm": mwm, "workers": workers},
             {"do": "state", "label": f"{label}-before-cleanup1"},
             v,
             {"do": "state", "label": f"{label}-after-cleanup1"}]
    if steady_wait:
        steps += [{"do": "wait", "seconds": steady_wait, "label": f"{label}-steady-wait"},
                  {"do": "state", "label": f"{label}-before-steady"},
                  {"do": "vacuum", "label": f"{label}-steady-cleanup"},
                  {"do": "state", "label": f"{label}-after-steady"}]
    if second:
        steps += [{"do": "reindex", "label": f"{label}-rebuild2", "indexes": HNSW_ORDER, "mwm": mwm, "workers": workers},
                  {"do": "state", "label": f"{label}-before-cleanup2"},
                  {"do": "vacuum", "label": f"{label}-cleanup2"},
                  {"do": "state", "label": f"{label}-after-cleanup2"}]
    return steps


def head():
    return [{"do": "geometry"}, {"do": "state", "label": "S0"}, {"do": "snapshot", "name": "S0"}]


def plans():
    P = {}
    # 1M scale, part A: build settings without writes, the cleanup-first control, the cycle under today's mix
    P["m-a"] = head() + [
        {"do": "recall", "n": 30},
        {"do": "reindex", "label": "build-1GB-0w", "indexes": ["embeddings_cosine"], "mwm": "1GB", "workers": 0},
        {"do": "reindex", "label": "build-64MB-2w", "indexes": ["embeddings_cosine"], "mwm": "64MB", "workers": 2},
        {"do": "reindex", "label": "build-12GB-4w", "indexes": ["embeddings_cosine"], "mwm": "12GB", "workers": 4},
        {"do": "reindex", "label": "build-12GB-8w", "indexes": ["embeddings_cosine"], "mwm": "12GB", "workers": 8},
        {"do": "reindex", "label": "build-perkind-64MB-2w", "indexes": PERKIND, "mwm": "64MB", "workers": 2},
        {"do": "restore", "name": "S0"},
        {"do": "writer", "mix": "today"}, {"do": "wait", "seconds": 600, "label": "warm"},
        {"do": "vacuum", "label": "control-cleanup-first", "cap_s": 6 * 3600},
        {"do": "state", "label": "control-after"},
        {"do": "restore", "name": "S0"},
        {"do": "writer", "mix": "today"}, {"do": "wait", "seconds": 600, "label": "warm"},
    ] + cycle("today-12GB-8w", "12GB", 8) + [{"do": "writer_stop"}]
    # 1M scale, part B: post-#6816 mix, production's default build settings, the curve, delay, interruption
    P["m-b"] = head() + [
        {"do": "writer", "mix": "post6816"}, {"do": "wait", "seconds": 600, "label": "warm"},
    ] + cycle("post6816-12GB-8w", "12GB", 8, second=True) + [
        {"do": "restore", "name": "S0"},
        {"do": "writer", "mix": "today"}, {"do": "wait", "seconds": 600, "label": "warm"},
    ] + cycle("today-64MB-2w", "64MB", 2, steady_wait=0, second=False) + [
        {"do": "restore", "name": "S0"},
        {"do": "reindex", "label": "fresh-rebuild", "indexes": HNSW_ORDER, "mwm": "12GB", "workers": 8},
        {"do": "vacuum", "label": "fresh-cleanup"},
        {"do": "snapshot", "name": "S1"},
        {"do": "state", "label": "S1"},
    ]
    for label, kw in [("curve-d1000", {"deletes": 280, "reembeds": 720}),
                      ("curve-d5000", {"deletes": 1400, "reembeds": 3600}),
                      ("curve-d20000", {"deletes": 5600, "reembeds": 14400}),
                      ("curve-d80000", {"deletes": 22400, "reembeds": 57600}),
                      ("curve-keep50000x1", {"keep_rows": 50000, "keep_per_row": 1}),
                      ("curve-keep5000x12-overflow", {"keep_rows": 5000, "keep_per_row": 12}),
                      ("curve-insert20000", {"inserts": 20000}),
                      ("curve-none", {})]:
        P["m-b"] += [{"do": "restore", "name": "S1"}, {"do": "apply", "label": label, **kw},
                     {"do": "state", "label": label}, {"do": "vacuum", "label": label}]
    P["m-b"] += [
        {"do": "restore", "name": "S1"},
        {"do": "writer", "mix": "today"}, {"do": "wait", "seconds": 7200, "label": "delay-2h"},
        {"do": "state", "label": "delay-2h"}, {"do": "vacuum", "label": "delay-2h"},
        {"do": "writer_stop"},
        {"do": "restore", "name": "S0"},
        {"do": "writer", "mix": "today"}, {"do": "wait", "seconds": 300, "label": "warm"},
        {"do": "cancel_reindex", "label": "cancel-main-build", "index": "embeddings_cosine", "after_s": 90, "mwm": "12GB", "workers": 8},
        {"do": "reindex", "label": "resume-rebuild", "indexes": ["embeddings_cosine"], "mwm": "12GB", "workers": 8},
        {"do": "writer_stop"},
    ]
    # full scale: builds without writes, then two cycles under today's mix with the fast setting
    P["f-a"] = head() + [
        {"do": "reindex", "label": "build-56GB-8w", "indexes": ["embeddings_cosine"], "mwm": "56GB", "workers": 8},
        {"do": "reindex", "label": "build-56GB-4w", "indexes": ["embeddings_cosine"], "mwm": "56GB", "workers": 4},
        {"do": "reindex", "label": "build-perkind-64MB-2w", "indexes": PERKIND, "mwm": "64MB", "workers": 2},
        {"do": "restore", "name": "S0"},
        {"do": "writer", "mix": "today"}, {"do": "wait", "seconds": 600, "label": "warm"},
    ] + cycle("today-56GB-8w", "56GB", 8) + [{"do": "writer_stop"}]
    # full scale: post-#6816 mix, same cycle
    P["f-b"] = head() + [
        {"do": "writer", "mix": "post6816"}, {"do": "wait", "seconds": 600, "label": "warm"},
    ] + cycle("post6816-56GB-8w", "56GB", 8) + [{"do": "writer_stop"}]
    # full scale: the cleanup-first negative control, same starting state and today's mix
    P["f-c"] = head() + [
        {"do": "writer", "mix": "today"}, {"do": "wait", "seconds": 600, "label": "warm"},
        {"do": "vacuum", "label": "control-cleanup-first", "cap_s": 20 * 3600},
        {"do": "state", "label": "control-after"},
        {"do": "writer_stop"},
    ]
    # full scale: the cycle at production's default build settings under today's mix, and the no-write
    # build at the brief's 1GB / 0 workers
    P["f-d"] = head() + [
        {"do": "writer", "mix": "today"}, {"do": "wait", "seconds": 600, "label": "warm"},
    ] + cycle("today-64MB-2w", "64MB", 2, steady_wait=0, second=False) + [
        {"do": "writer_stop"},
        {"do": "restore", "name": "S0"},
        {"do": "reindex", "label": "build-1GB-0w", "indexes": ["embeddings_cosine"], "mwm": "1GB", "workers": 0},
    ]
    # serial in-memory builds (0 parallel workers: the graph in the backend's local memory, no DSM segment,
    # no instance flag): the no-write build, then the cycle under today's mix
    P["f-e"] = head() + [
        {"do": "reindex", "label": "build-56GB-0w", "indexes": ["embeddings_cosine"], "mwm": "56GB", "workers": 0},
        {"do": "restore", "name": "S0"},
        {"do": "writer", "mix": "today"}, {"do": "wait", "seconds": 600, "label": "warm"},
    ] + cycle("today-56GB-0w", "56GB", 0, steady_wait=0, second=False) + [{"do": "writer_stop"}]
    P["m-e"] = head() + [
        {"do": "reindex", "label": "build-12GB-0w", "indexes": ["embeddings_cosine"], "mwm": "12GB", "workers": 0},
        {"do": "restore", "name": "S0"},
        {"do": "writer", "mix": "today"}, {"do": "wait", "seconds": 600, "label": "warm"},
    ] + cycle("today-12GB-0w", "12GB", 0, steady_wait=0, second=False) + [{"do": "writer_stop"}]
    # the same serial cycle without the no-write build first, so its cycle lands sooner
    P["f-e2"] = [{"do": "geometry"}, {"do": "writer", "mix": "today"}, {"do": "wait", "seconds": 600, "label": "warm"},
                 ] + cycle("today-56GB-0w", "56GB", 0, steady_wait=0, second=False) + [{"do": "writer_stop"}]
    # flag-free parallel: as many workers as production's 8-slot pool usually has free
    for w in (4, 2):
        P[f"f-p{w}"] = [{"do": "geometry"}, {"do": "writer", "mix": "today"}, {"do": "wait", "seconds": 600, "label": "warm"},
                        ] + cycle(f"today-56GB-{w}w", "56GB", w, steady_wait=0, second=False) + [{"do": "writer_stop"}]
    # the largest DSM segment production allowed in the probe (44 GB allocated, 50 GB refused)
    for w in (4, 2):
        P[f"f-p{w}-44"] = [{"do": "geometry"}, {"do": "writer", "mix": "today"}, {"do": "wait", "seconds": 600, "label": "warm"},
                           ] + cycle(f"today-44GB-{w}w", "44GB", w, steady_wait=0, second=False) + [{"do": "writer_stop"}]
    # partial spill at 4 workers: the graph area holds (mwm - 3 MB) / ~6,940 B elements of ~6.42M
    for gb in (40, 37, 31):
        P[f"f-s{gb}"] = [{"do": "geometry"}, {"do": "writer", "mix": "today"}, {"do": "wait", "seconds": 600, "label": "warm"},
                         ] + cycle(f"today-{gb}GB-4w", f"{gb}GB", 4, steady_wait=0, second=False) + [{"do": "writer_stop"}]
    return P


if __name__ == "__main__":
    out = sys.argv[1]
    os.makedirs(out, exist_ok=True)
    for name, plan in plans().items():
        json.dump(plan, open(os.path.join(out, f"plan-{name}.json"), "w"), indent=1)
        print(name, len(plan), "steps")
