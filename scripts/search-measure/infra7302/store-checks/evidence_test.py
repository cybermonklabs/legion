import importlib.util
import pathlib
import json
import tempfile
import unittest


spec = importlib.util.spec_from_file_location("store_checks_evidence", pathlib.Path(__file__).with_name("evidence.py"))
evidence = importlib.util.module_from_spec(spec)
spec.loader.exec_module(evidence)


class EvidenceTests(unittest.TestCase):
    def collection_fixture(self, work, identities):
        out = pathlib.Path(work) / "out"
        run = out / "runs/positive-store"
        run.mkdir(parents=True)
        labels = ["//packages/envoy/internal/dispatch/store:store_test",
                  "//packages/envoy/internal/dispatch/store:store_test_shard_2"]
        test = "TestMeaningGraphNeedIsCountTimesBytesWithMargin"
        (out / "queries").mkdir()
        (out / "queries/store.targets").write_text("\n".join(labels) + "\n")
        (run / "targets.txt").write_text("\n".join(labels) + "\n")
        (run / "raw.exit").write_text("0\n")
        events = []
        for number, label in enumerate(labels):
            target = label.split(":", 1)[1]
            source = pathlib.Path(work) / "bazel-logs" / target
            (source / "test.outputs").mkdir(parents=True)
            (source / "test.outputs/shard-tests.txt").write_text(test + "\n" if number else "TestUnselected\n")
            text = "\x16=== RUN   " + test + "\n\x16--- PASS: " + test + " (0.01s)\n" if number else "testing: warning: no tests to run\nPASS\n"
            (source / "test.log").write_text(text)
            for ran, shard, attempt in identities if number else [(1, 1, 1)]:
                events.append({"id": {"testResult": {"label": label, "run": ran, "shard": shard, "attempt": attempt}},
                               "testResult": {"status": "PASSED", "testActionOutput": [{"name": "test.log", "uri": (source / "test.log").as_uri()}]}})
            events.append({"id": {"testSummary": {"label": label}}, "testSummary": {"overallStatus": "PASSED"}})
        (run / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))
        return run

    def test_collect_round_trip_accepts_one_bazel_shard_per_target(self):
        with tempfile.TemporaryDirectory() as work:
            run = self.collection_fixture(work, [(1, 1, 1)])
            evidence.collect(run, "store")
            (run / "collect.exit").write_text("0\n")
            collection = json.loads((run / "collection.json").read_text())
            self.assertEqual(collection["errors"], [])
            self.assertEqual(set(collection["logs"]), {
                "//packages/envoy/internal/dispatch/store:store_test",
                "//packages/envoy/internal/dispatch/store:store_test_shard_2",
            })
            self.assertEqual((run / "store_test_shard_2/test.log").read_text(),
                             "\x16=== RUN   TestMeaningGraphNeedIsCountTimesBytesWithMargin\n\x16--- PASS: TestMeaningGraphNeedIsCountTimesBytesWithMargin (0.01s)\n")
            self.assertEqual((run / "store_test_shard_2/test.outputs/shard-tests.txt").read_text(),
                             "TestMeaningGraphNeedIsCountTimesBytesWithMargin\n")
            result = evidence.inspect_run(run, "store", ["TestMeaningGraphNeedIsCountTimesBytesWithMargin"],
                                          {"TestMeaningGraphNeedIsCountTimesBytesWithMargin": "store_test_shard_2"})
            self.assertTrue(result["holds"], result["problems"])
            self.assertEqual(result["raw_exit"], 0)
            self.assertEqual(result["rows"][0]["target"], "store_test_shard_2")
            self.assertEqual(result["rows"][0]["own_lines"], ["--- PASS: TestMeaningGraphNeedIsCountTimesBytesWithMargin (0.01s)"])

    def test_collect_rejects_extra_runs_shards_attempts_and_duplicate_results(self):
        for identities in (
            [(1, 0, 1)],
            [(1, 2, 1)],
            [(2, 1, 1)],
            [(1, 1, 2)],
            [(1, 1, 1), (1, 2, 1)],
            [(1, 1, 1), (1, 1, 2)],
            [(1, 1, 1), (1, 1, 1)],
        ):
            with self.subTest(identities=identities), tempfile.TemporaryDirectory() as work:
                run = self.collection_fixture(work, identities)
                with self.assertRaises(ValueError):
                    evidence.collect(run, "store")
                self.assertTrue(json.loads((run / "collection.json").read_text())["errors"])

    def test_parallel_output_belongs_to_the_named_test(self):
        parsed = evidence.parse_log("=== RUN   TestExpected\n=== PAUSE TestExpected\n=== RUN   TestOther\n    other_test.go:1: expected assertion\n=== CONT  TestExpected\n    expected_test.go:2: real assertion\n--- FAIL: TestExpected (0.01s)\n")
        self.assertEqual(parsed["output"]["TestExpected"], ["    expected_test.go:2: real assertion"])
        self.assertNotIn("expected assertion", "\n".join(parsed["output"]["TestExpected"]))

    def test_missing_or_skipped_test_never_counts_as_a_pass(self):
        for text in ("", "=== RUN   TestExpected\n--- SKIP: TestExpected (0.00s)\n"):
            with self.subTest(text=text):
                self.assertFalse(evidence.has_result(evidence.parse_log(text), "TestExpected", "PASS"))

    def test_own_pass_requires_one_run_and_one_pass(self):
        good = "=== RUN   TestExpected\n--- PASS: TestExpected (0.01s)\n"
        self.assertTrue(evidence.has_result(evidence.parse_log(good), "TestExpected", "PASS"))
        self.assertFalse(evidence.has_result(evidence.parse_log(good + good), "TestExpected", "PASS"))
        self.assertFalse(evidence.has_result(evidence.parse_log("--- PASS: TestExpected (0.01s)\n"), "TestExpected", "PASS"))

    def test_current_shards_are_not_the_stale_six(self):
        prefix = "//packages/envoy/internal/dispatch/store:store_test"
        labels = [prefix] + [prefix + "_shard_" + str(i) for i in range(2, 31)]
        self.assertEqual(evidence.ordered_targets("store", list(reversed(labels))), labels)
        with self.assertRaises(ValueError):
            evidence.ordered_targets("store", labels[:6] + labels[7:])

    def test_control_requires_its_assertion_not_a_build_failure(self):
        parsed = evidence.parse_log("=== RUN   TestExpected\n    x_test.go:12: wrong result\n--- FAIL: TestExpected (0.01s)\n")
        self.assertTrue(evidence.assertion_lines(parsed, "TestExpected", r"x_test[.]go:[0-9]+: wrong result"))
        self.assertFalse(evidence.assertion_lines(parsed, "TestExpected", r"different result"))
        self.assertFalse(evidence.assertion_lines(evidence.parse_log("ERROR: compilation failed\n"), "TestExpected", r"compilation failed"))

    def test_completed_subtest_does_not_hide_a_skipped_sibling(self):
        parsed = evidence.parse_log("=== RUN   TestExpected\n=== RUN   TestExpected/a\n--- PASS: TestExpected/a (0.01s)\n=== RUN   TestExpected/b\n--- SKIP: TestExpected/b (0.00s)\n--- PASS: TestExpected (0.01s)\n")
        self.assertFalse(evidence.has_result(parsed, "TestExpected", "PASS"))

    def test_incomplete_index_readings_fail_closed(self):
        with tempfile.TemporaryDirectory() as work:
            path = pathlib.Path(work) / "raw.log"
            path.write_text("=== RUN   TestMeasureStoreChecksWordIndexAcrossARollback\n--- PASS: TestMeasureStoreChecksWordIndexAcrossARollback (0.01s)\n")
            with self.assertRaises(ValueError):
                evidence.index_readings(path, "a" * 40, "b" * 40)

    def test_index_verdict_requires_the_selected_reading(self):
        head, base = "a" * 40, "b" * 40
        legacy = "CREATE INDEX search_items_search ON public.search_items USING gin (search) WITH (fastupdate=off)"
        wanted = "CREATE INDEX search_items_search ON public.search_items USING gin (project_key, kind, search) WITH (fastupdate=off)"
        def index(name, oid, definition):
            return {"name": name, "oid": oid, "definition": definition, "method": "gin", "valid": True, "ready": True, "live": True, "on_search": True}
        old = index("search_items_search", 1, legacy)
        scoped = index("search_items_search", 2, wanted)
        alternate = index("search_items_search_scoped", 3, wanted.replace("search_items_search ON", "search_items_search_scoped ON"))
        for mode, after, rollback, logs in (
            ("positive", [scoped], [scoped], []),
            ("b", [old], [old], []),
            ("c", [alternate], [old, alternate], ["dispatch: building a search index"]),
        ):
            with self.subTest(mode=mode), tempfile.TemporaryDirectory() as work:
                out = pathlib.Path(work)
                records = []
                for phase, indexes, commit, lines in (
                    ("base-database", [old], base, []),
                    ("after-head-boot", after, head, []),
                    ("after-base-boot", rollback, base, logs),
                ):
                    records.append({"phase": phase, "base_build": base, "head_build": head, "healthz_commit": commit,
                                    "indexes": indexes, "index_lines": lines, "head_builder_ended": phase == "after-head-boot"})
                text = "=== RUN   " + evidence.INDEX_TEST + "\n"
                text += "".join("    measure_test.go:1: INDEX_SWAP_MEASUREMENT " + json.dumps(record) + "\n" for record in records)
                text += "--- PASS: " + evidence.INDEX_TEST + " (0.01s)\n"
                (out / "raw.log").write_text(text)
                (out / "raw.exit").write_text("0\n")
                self.assertEqual(evidence.index_verdict(out, mode, head, base), 0)
                wrong_mode = "positive" if mode != "positive" else "b"
                self.assertEqual(evidence.index_verdict(out, wrong_mode, head, base), 1)
                (out / "raw.exit").write_text("1\n")
                with self.assertRaises(ValueError):
                    evidence.index_verdict(out, mode, head, base)

    def test_bazel_attribution_rejects_missing_skipped_and_provision_failures(self):
        test = "TestMeaningGraphNeedIsCountTimesBytesWithMargin"
        prefix = "//packages/envoy/internal/dispatch/store:"
        labels = [prefix + "store_test", prefix + "store_test_shard_2"]
        with tempfile.TemporaryDirectory() as work:
            out = pathlib.Path(work)
            (out / "queries").mkdir()
            (out / "queries/store.targets").write_text("\n".join(labels) + "\n")
            run = out / "runs/positive-store"
            for target in ("store_test", "store_test_shard_2"):
                (run / target / "test.outputs").mkdir(parents=True)
                (run / target / "test.outputs/shard-tests.txt").write_text(test + "\n" if target == "store_test" else "TestUnselected\n")
                (run / target / "test.log").write_text("testing: warning: no tests to run\n")
            (run / "targets.txt").write_text("\n".join(labels) + "\n")
            (run / "statuses.json").write_text(json.dumps(dict.fromkeys(labels, "PASSED")))
            (run / "raw.exit").write_text("0\n")
            (run / "collect.exit").write_text("0\n")
            own_log = run / "store_test/test.log"
            own_log.write_text("=== RUN   " + test + "\n--- PASS: " + test + " (0.01s)\n")
            self.assertTrue(evidence.inspect_run(run, "store", [test], {test: "store_test"})["holds"])
            for invalid in ("", "=== RUN   " + test + "\n--- SKIP: " + test + " (0.00s)\n", "ERROR: PostgreSQL did not start\n"):
                with self.subTest(invalid=invalid):
                    own_log.write_text(invalid)
                    self.assertFalse(evidence.inspect_run(run, "store", [test], {test: "store_test"})["holds"])

    def test_bazel_control_needs_own_fail_and_the_exact_assertion(self):
        test = "TestMeaningGraphNeedIsCountTimesBytesWithMargin"
        prefix = "//packages/envoy/internal/dispatch/store:"
        labels = [prefix + "store_test", prefix + "store_test_shard_2"]
        control = {"test": test, "assertion": r"fixture_test[.]go:7: wrong memory sum"}
        with tempfile.TemporaryDirectory() as work:
            out = pathlib.Path(work)
            (out / "queries").mkdir()
            (out / "queries/store.targets").write_text("\n".join(labels) + "\n")
            run = out / "runs/control"
            for target in ("store_test", "store_test_shard_2"):
                (run / target / "test.outputs").mkdir(parents=True)
                (run / target / "test.outputs/shard-tests.txt").write_text(test + "\n" if target == "store_test" else "TestUnselected\n")
                (run / target / "test.log").write_text("testing: warning: no tests to run\n")
            (run / "targets.txt").write_text("\n".join(labels) + "\n")
            (run / "statuses.json").write_text(json.dumps({labels[0]: "FAILED", labels[1]: "PASSED"}))
            (run / "raw.exit").write_text("3\n")
            (run / "collect.exit").write_text("0\n")
            own_log = run / "store_test/test.log"
            text = "=== RUN   " + test + "\n    fixture_test.go:7: wrong memory sum\n--- FAIL: " + test + " (0.01s)\n"
            own_log.write_text(text)
            self.assertTrue(evidence.inspect_run(run, "store", [test], {test: "store_test"}, control)["holds"])
            own_log.write_text(text.replace("wrong memory sum", "database unavailable"))
            self.assertFalse(evidence.inspect_run(run, "store", [test], {test: "store_test"}, control)["holds"])
            own_log.write_text(text)
            (run / "raw.exit").write_text("1\n")
            self.assertFalse(evidence.inspect_run(run, "store", [test], {test: "store_test"}, control)["holds"])


if __name__ == "__main__":
    unittest.main()
