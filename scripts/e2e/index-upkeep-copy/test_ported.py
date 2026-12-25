"""The ported copy inputs still draw what the copy measurement drew, and the writer's classes sum to
its offered rate. `bazel test //scripts:index_upkeep_copy_ported_test` runs it on the Python and
numpy of the copy's builds Jobs; in this directory, a python3 that imports numpy runs it with
`python3 -m unittest -v test_ported`."""
import heapq
import json
import math
import os
import tempfile
import types
import unittest

import numpy as np

import calibrate
import corpus
import load
import rates
import summary
import writer

HERE = os.path.dirname(os.path.abspath(__file__))


def committed(name):
    return json.load(open(os.path.join(HERE, "expected", name)))


def check_the_generator_reproduces_the_committed_geometry():
    want = committed("generator.json")
    model = corpus.Model(corpus.Params(**corpus.FITTED), seed=corpus.SEED)
    got = calibrate.stats(calibrate.sample(model))
    # float32 dot products differ in their last bits from one BLAS to another
    assert math.isclose(got["mean_norm"], want["mean_norm"], abs_tol=1e-5)
    assert np.allclose(got["pair"], want["pair"], atol=1e-5)
    assert np.allclose(got["nn"], want["nn"], atol=1e-5)
    assert calibrate.loss(got) <= want["loss"] + 1e-6


def check_the_generator_reproduces_the_committed_starting_state():
    want = committed("copy-100000.json")
    got = summary.expect(100000)
    text_want, text_got = want.pop("text_bytes"), got.pop("text_bytes")
    assert got == want
    assert set(text_got) == set(text_want)
    for kind, pct in text_want.items():
        assert np.allclose(text_got[kind], pct, rtol=1e-12, atol=0), kind


def check_a_copy_that_differs_fails_the_comparison():
    want = committed("copy-100000.json")
    read = json.loads(json.dumps(want))
    read.update({"reembed_update_rows": want["reembedded_rows"], "pass1_rows": want["loaded_rows"],
                 "pass2_rows": want["live_rows"], "invalid_indexes": []})
    assert summary.compare(want, read)["pass"]
    for name, wrong in (("deleted_rows", want["deleted_rows"] - 1), ("vacuum_index_cleanup", ""),
                        ("hnsw_indexes", want["hnsw_indexes"][1:]), ("invalid_indexes", ["embeddings_cosine_ccnew"]),
                        ("pass2_rows", want["live_rows"] + 1)):
        altered = dict(read, **{name: wrong})
        verdict = summary.compare(want, altered)
        assert not verdict["pass"] and not verdict["checks"][name]["pass"], name
    altered = json.loads(json.dumps(read))
    altered["text_bytes"]["issue"][1] += 1
    assert not summary.compare(want, altered)["checks"]["text_bytes"]["pass"]


def check_the_writers_classes_sum_to_its_offered_rate():
    for mix in writer.RATES:
        per_class = writer.offered_per_hour(mix, 1.0)
        per_statement = writer.statements_per_hour(mix, 1.0)
        regrouped = {}
        for typ, n in per_statement.items():
            regrouped[writer.CLASS[typ]] = regrouped.get(writer.CLASS[typ], 0) + n
        assert regrouped == per_class, mix
        assert math.isclose(sum(per_class.values()), sum(per_statement.values()))
    assert writer.offered_per_hour("today", 2.0)["insert"] == 2 * writer.RATES["today"]["insert"]


def simulate(tmp_path, mix, seconds, warm, step=0.2):
    """The writer's own scheduler over simulated time, every statement committed at once: the
    statements it offers in [warm, seconds), by type, as stmts.tsv rows."""
    np.random.seed(5)
    args = types.SimpleNamespace(dsn=None, outdir=str(tmp_path), mix=mix, scale=1.0, seed=3, maxbatch=96,
                                 workers=1, sample_pct=10.0)
    keys = [("document_block", f"k/{i}#0") for i in range(40000)]
    w = writer.Writer(args, keys=keys)
    rows, t = [], 0.0
    while t < seconds:
        w.arrivals(t + step, t)
        t += step
        due = {}
        while w.heap and w.heap[0][0] <= t:
            _, _, typ, key, rest = heapq.heappop(w.heap)
            due.setdefault(typ, []).append((key, rest))
        for typ, items in due.items():
            for i in range(0, len(items), args.maxbatch):
                chunk = items[i:i + args.maxbatch]
                if t >= warm:
                    rows.append((t, typ, len(chunk), len(chunk), True))
                for key, rest in chunk:
                    w.follow(typ, key, rest, t)
    return rows


def check_the_writers_scheduler_offers_each_statement_at_its_rate(tmp_path):
    rows = simulate(tmp_path, "today", 3720, 120)
    counts = {}
    for _, typ, nb, _, _ in rows:
        counts[typ] = counts.get(typ, 0) + nb
    for typ, rate in writer.statements_per_hour("today", 1.0).items():
        assert abs(counts.get(typ, 0) - rate) <= 4.5 * math.sqrt(rate), (typ, counts.get(typ), rate)


def check_the_rate_check_fails_on_a_shortfall_or_a_failed_statement(tmp_path):
    rows = simulate(tmp_path, "today", 1320, 120)
    assert rates.judge(rows, "today", 1.0, 1200)["pass"]
    failed = list(rows)
    t, typ, nb, _, _ = failed[len(failed) // 2]
    failed[len(failed) // 2] = (t, typ, nb, 0, False)
    verdict = rates.judge(failed, "today", 1.0, 1200)
    assert not verdict["pass"] and not verdict["classes"][writer.CLASS[typ]]["committed_all"]
    short = [r for i, r in enumerate(rows) if not (r[1] == "delete" and i % 2)]
    verdict = rates.judge(short, "today", 1.0, 1200)
    assert not verdict["pass"] and not verdict["classes"]["delete"]["within_rate"]
    assert not rates.judge(rows, "today", 1.0, 3600)["pass"]


def _rows_of_a_part(args):
    """A stand-in for load_part: copies nothing, touches no counter, answers its rows."""
    rows, _counter = args
    return rows


def check_the_load_reports_the_rows_its_parts_copied():
    # The shared counter is progress only: its increments from parallel parts race and lose
    # updates (a production-scale load reported 7,287,301 of the 7,309,372 rows it copied, run
    # 20261218T062551Z-0f0b825122d6-5b16). The reported total is the sum of each part's own count.
    counter = load.mp.Manager().Value("q", 0)
    n, _ = load.run(_rows_of_a_part, [(5, counter), (7, counter), (11, counter)], counter, "test")
    assert n == 23, f"the load reported {n} rows, want the parts' 23"



class TestPorted(unittest.TestCase):
    """Each check above as a test, each simulation in a directory of its own."""

    def test_the_generator_reproduces_the_committed_geometry(self):
        check_the_generator_reproduces_the_committed_geometry()

    def test_the_generator_reproduces_the_committed_starting_state(self):
        check_the_generator_reproduces_the_committed_starting_state()

    def test_a_copy_that_differs_fails_the_comparison(self):
        check_a_copy_that_differs_fails_the_comparison()

    def test_the_writers_classes_sum_to_its_offered_rate(self):
        check_the_writers_classes_sum_to_its_offered_rate()

    def test_the_writers_scheduler_offers_each_statement_at_its_rate(self):
        with tempfile.TemporaryDirectory() as tmp:
            check_the_writers_scheduler_offers_each_statement_at_its_rate(tmp)

    def test_the_rate_check_fails_on_a_shortfall_or_a_failed_statement(self):
        with tempfile.TemporaryDirectory() as tmp:
            check_the_rate_check_fails_on_a_shortfall_or_a_failed_statement(tmp)

    def test_the_load_reports_the_rows_its_parts_copied(self):
        check_the_load_reports_the_rows_its_parts_copied()
