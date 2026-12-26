#!/usr/bin/env python3
import copy
import importlib.util
import pathlib
import os
import tempfile
import unittest

HERE = pathlib.Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("proof", HERE / "proof.py")
proof = importlib.util.module_from_spec(spec)
spec.loader.exec_module(proof)


class ProofGuards(unittest.TestCase):
    def test_missing_snapshot_is_not_a_default(self):
        with self.assertRaisesRegex(ValueError, "template_snapshot"):
            proof.validate_config({})

    def test_missing_head_is_refused(self):
        config = {"template_snapshot": {"object": "results/copy", "generation": "1", "sha256": "a" * 64}}
        with self.assertRaisesRegex(ValueError, "count_head"):
            proof.validate_config(config)

    def test_pin_requires_generation_and_digest(self):
        for bad in ({}, {"object": "a", "generation": "latest", "sha256": "a" * 64},
                    {"object": "a", "generation": "1", "sha256": ""}):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                proof.pin(bad, "input")

    def test_named_skip_never_passes(self):
        result = proof.native_result("--- SKIP: TestSearchReadsOnCorpus (0.00s)\nPASS\n", 0)
        self.assertFalse(result["pass"])
        self.assertEqual(result["named_status"], "SKIP")

    def test_native_pass_requires_ten_distinct_observations(self):
        log = "--- PASS: TestSearchReadsOnCorpus (1.00s)\n"
        self.assertFalse(proof.native_result(log, 0)["pass"])
        reads = "".join(f"    source.go:129: reads: statement={form} query=hash class=c{n} shared_hit=1 shared_read=0 total=1 rows=1\n"
                        for n in range(5) for form in ("fused", "keyword"))
        self.assertTrue(proof.native_result(reads + log, 0)["pass"])
        self.assertFalse(proof.native_result(reads + log, 1)["pass"])
        self.assertFalse(proof.native_result(reads.replace("class=c4", "class=c3") + log, 0)["pass"])

    def test_nearest_rank_keeps_three_run_maximum(self):
        self.assertEqual(proof.percentile([1, 299, 300], .95), 300)
        self.assertEqual(proof.percentile([1, 999, 1000], .99), 1000)

    def test_cost_bound_is_strict_and_per_command(self):
        rows = []
        for repetition in range(1, 4):
            for command in ("doc-read", "held-name"):
                for build in ("base", "head"):
                    rows.append({"build": build, "command": command, "repetition": repetition,
                                 "pass": True, "total_bytes": 100001 if build == "base" else 99999,
                                 "legacy_list": build == "base", "v2_times_ms": [300] if build == "head" else []})
        self.assertTrue(proof.cost_result(rows)["pass"])
        bad = copy.deepcopy(rows)
        next(row for row in bad if row["build"] == "head")["total_bytes"] = 100000
        self.assertFalse(proof.cost_result(bad)["pass"])
        bad = copy.deepcopy(rows)
        next(row for row in bad if row["build"] == "base")["legacy_list"] = False
        self.assertFalse(proof.cost_result(bad)["pass"])
        self.assertFalse(proof.cost_result(rows[:-1])["pass"])

    def test_v2_latency_and_actual_base_negative_are_required(self):
        rows = [{"build": b, "command": c, "repetition": n, "pass": True,
                 "total_bytes": 200000 if b == "base" else 100,
                 "legacy_list": b == "base", "v2_times_ms": [301] if b == "head" else []}
                for n in (1, 2, 3) for c in ("doc-read", "held-name") for b in ("base", "head")]
        self.assertFalse(proof.cost_result(rows)["pass"])
        for row in rows:
            if row["build"] == "head":
                row["v2_times_ms"] = [100]
            else:
                row["total_bytes"] = 99
        self.assertFalse(proof.cost_result(rows)["pass"])

    def test_access_capture_counts_all_requests_and_rejects_foreign_traffic(self):
        frozen = pathlib.Path(os.environ["FROZEN_JOB"])
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            log = root / "dispatch.log"
            result = root / "result.json"
            result.write_text('{"code":0,"stdout":"raw output\\\\n","stderr":""}')
            line = ('time=2026-12-26T00:00:00Z level=INFO msg="dispatch: request" '
                    'method=GET route=/api/v2/projects/{key}/artifacts '
                    'path=/api/v2/projects/PRJC/artifacts caller=caller '
                    'user_agent="dispatch/0.0.0-dev (source)" status=200 elapsed_ms=300 bytes=40000\n')
            extra = line.replace("/api/v2/projects/PRJC/artifacts", "/api/v1/whoami").replace("bytes=40000", "bytes=50000")
            log.write_text(line + extra)
            record = proof.parse_access_span(frozen / "lib.sh", log, 0, "head", "doc-read", 1, result, {}, {})
            self.assertTrue(record["pass"])
            self.assertEqual(record["total_bytes"], 90000)
            self.assertEqual(len(record["requests"]), 2)
            log.write_text(line + extra.replace("dispatch/0.0.0-dev (source)", "dispatch/0.0.0-dev"))
            record = proof.parse_access_span(frozen / "lib.sh", log, 0, "head", "doc-read", 1, result, {}, {})
            self.assertFalse(record["pass"])
            self.assertEqual(len(record["unexpected_requests"]), 1)
            log.write_text(line.rstrip("\n"))
            with self.assertRaisesRegex(ValueError, "incomplete"):
                proof.parse_access_span(frozen / "lib.sh", log, 0, "head", "doc-read", 1, result, {}, {})

    def test_corpus_input_hashes_cannot_be_substituted(self):
        text = "\n".join(f"{name} copy86/{name} 123 {sha}" for name, sha in proof.CORPUS_HASHES.items())
        self.assertEqual(len(proof.validate_corpus_inputs(text)), 5)
        with self.assertRaisesRegex(ValueError, "differs"):
            proof.validate_corpus_inputs(text.replace(proof.CORPUS_HASHES["shapes.json"], "0" * 64))


if __name__ == "__main__":
    unittest.main()
