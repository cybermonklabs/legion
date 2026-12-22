"""Exercise the copy run's time check and the file versions it reads."""

import json
import unittest
from pathlib import Path
from unittest.mock import Mock

import copy_rates as rates
from quality_dispatch import SetArtifacts

ISSUE = "ACME-1"
ARTIFACTS = f"/api/v1/issues/{ISSUE}/artifacts"
TESTDATA = Path(__file__).with_name("testdata")
AZURE_QUOTA = "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE"
VERTEX_QUOTA = "DISPATCH_VERTEX_EMBED_TOKENS_PER_MINUTE"


def build(name, rows, *, mark=False, production_model=False):
    return {"name": name, "commit": "a" * 40, "rows": rows, "mark": mark,
            "production_model": production_model}


def azure(deployment="eval-embed-v-4-0", quota="60000"):
    return {"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "https://Example.INVALID:9443/models",
            "DISPATCH_AZURE_EMBED_DEPLOYMENT": deployment, AZURE_QUOTA: quota,
            "DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "{azure_token_file}"}


def vertex(location="us-west1", model="gemini-embedding-001"):
    return {"DISPATCH_EMBEDDER": "vertex", "DISPATCH_VERTEX_LOCATION": location,
            "DISPATCH_VERTEX_MODEL": model, VERTEX_QUOTA: "200000"}


def endpoint(endpoint_id="111111", quota="200000"):
    return {"DISPATCH_EMBEDDER": "vertex-endpoint", "DISPATCH_VERTEX_LOCATION": "us-west1",
            "DISPATCH_VERTEX_ENDPOINT_ID": endpoint_id, VERTEX_QUOTA: quota}


def dev():
    return {"DISPATCH_DEV_EMBEDDER": "1", "DISPATCH_DEV_SIGNIN": "1"}


class ArtifactClient:
    """Serve artifact listings and numbered downloads without a server."""

    def __init__(self, name, slug, versions):
        self.listing = [{"kind": "file", "name": name, "slug": slug,
                         "versions": [{"number": n} for n in versions]}]
        self.downloads = {f"{ARTIFACTS}/{slug}/versions/{n}": data for n, data in versions.items()}
        self.fetched = []

    def get(self, path):
        if path != ARTIFACTS:
            raise AssertionError(path)
        return self.listing

    def get_bytes(self, path):
        self.fetched.append(path)
        return self.downloads[path]


class RateTest(unittest.TestCase):
    def estimate(self, builds, source="seeded", *, items=300, restore_seconds=7200, record=None, test=None):
        return rates.estimate(builds, source, items=items, restore_seconds=restore_seconds,
                              rates=record, test={} if test is None else test)

    def rate_record(self):
        filename = "embedder-rates.json"
        client = ArtifactClient(filename, "embedder-rates-json", {
            2: (TESTDATA / filename).read_bytes(), 1: b'{"version": 1, "entries": []}',
        })
        record = rates.read_rate_record(SetArtifacts(ISSUE, client=client))
        self.assertEqual(client.fetched, [f"{ARTIFACTS}/embedder-rates-json/versions/2"])
        return record

    def test_each_build_gets_its_own_entry(self):
        builds = [build(name, rows, mark=True) for name, rows in (
            ("azure-v4", azure()), ("azure-v5", azure("eval-Cohere-Embed-V5-Pro", "150000")),
            ("vertex-001", vertex()), ("vertex-2", vertex("global", "gemini-embedding-2")),
            ("endpoint-1", endpoint()), ("endpoint-2", endpoint("222222")),
        )]
        # A publisher build can carry an endpoint id but only its current kind and rows match.
        builds[2]["rows"]["DISPATCH_VERTEX_ENDPOINT_ID"] = "222222"
        result = self.estimate(builds, "copy", record=self.rate_record())
        self.assertEqual(result.answer, "admitted")
        self.assertEqual([(b.measured_items_per_minute, b.estimated_tokens_per_item, b.rate_items_per_minute)
                          for b in result.builds],
                         [(101, 200, 101), (223, 350, 223), (317, 110, 317), (419, 150, 419),
                          (531, 80, 531), (643, 90, 643)])

    def test_the_default_azure_deployment_also_matches_the_record(self):
        rows = azure()
        del rows["DISPATCH_AZURE_EMBED_DEPLOYMENT"]
        record = self.rate_record()
        record["entries"][0]["azure_deployment"] = "embed-v-4-0"
        result = self.estimate([build("default", rows)], record=lambda: record)
        self.assertEqual(result.answer, "admitted")
        self.assertEqual(result.builds[0].rate_items_per_minute, 101)

    def test_four_unmatched_builds_are_refused_naming_their_rows(self):
        builds = [build(name, rows, mark=True) for name, rows in (
            ("wrong-location", vertex(location="global")), ("wrong-model", vertex(model="gemini-embedding-2")),
            ("wrong-endpoint", endpoint("999999")), ("wrong-deployment", azure("not-measured")),
        )]
        result = self.estimate(builds, "copy", record=self.rate_record())
        self.assertEqual(result.answer, "refused")
        self.assertIsNone(result.sum_seconds)
        for reason, one, fields in zip(result.reasons, builds, (
            ("DISPATCH_VERTEX_LOCATION='global'", "DISPATCH_VERTEX_MODEL='gemini-embedding-001'"),
            ("DISPATCH_VERTEX_LOCATION='us-west1'", "DISPATCH_VERTEX_MODEL='gemini-embedding-2'"),
            ("DISPATCH_VERTEX_LOCATION='us-west1'", "DISPATCH_VERTEX_ENDPOINT_ID='999999'"),
            ("DISPATCH_AZURE_EMBED_DEPLOYMENT='not-measured'",),
        ), strict=True):
            self.assertIn(one["name"], reason)
            self.assertIn("no embedder-rates.json entry", reason)
            self.assertIn(f"DISPATCH_EMBEDDER={one['rows']['DISPATCH_EMBEDDER']!r}", reason)
            for field in fields:
                self.assertIn(field, reason)

    def test_a_next_embedder_row_is_refused_by_estimate_and_by_the_command(self):
        rows = azure() | {"DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE": "500"}
        result = self.estimate([build("next", rows, mark=True)], record=self.rate_record())
        self.assertEqual(result.answer, "refused")
        self.assertIn("DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE", result.reasons[0])
        self.assertIn("a copy run times current embedders only", result.reasons[0].lower())

    def test_a_build_with_no_tokens_per_minute_is_refused(self):
        for rows, setting in ((azure(), AZURE_QUOTA), (vertex(), VERTEX_QUOTA), (endpoint(), VERTEX_QUOTA)):
            with self.subTest(kind=rows["DISPATCH_EMBEDDER"]):
                rows.pop(setting)
                result = self.estimate([build("no-quota", rows)], test={"rate_items_per_minute": 1})
                self.assertEqual(result.answer, "refused")
                self.assertIn(f"{setting} is required", result.reasons[0])

    def test_preflight_refusals_precede_any_attempt_to_read_the_record(self):
        missing_quota = azure()
        missing_quota.pop(AZURE_QUOTA)
        next_row = "DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE"
        builds = [build("local", dev()), build("missing-quota", missing_quota),
                  build("future-embedder", azure() | {next_row: "500"}),
                  build("unmatched-deployment", azure("not-measured"))]

        def unexpected_read():
            self.fail("read the rate record before refusing invalid rows")

        result = self.estimate(builds, "copy", record=unexpected_read, test={"unmatched_embedder": False})
        self.assertEqual(result.answer, "refused")
        self.assertIsNone(result.sum_seconds)
        self.assertEqual(len(result.reasons), 4)
        for reason, field in zip(result.reasons, (next_row, AZURE_QUOTA, "DISPATCH_DEV_EMBEDDER",
                                                 "unmatched_embedder")):
            self.assertIn(field, reason)

    def test_the_build_rate_is_the_smaller_of_measured_and_two_thirds_of_the_setting_over_tokens(self):
        builds = [build("high-quota", azure()), build("low-quota", azure(quota="15000"), mark=True),
                  build("machine-hour", endpoint(quota="42480"))]
        result = self.estimate(builds, record=self.rate_record())
        self.assertEqual(result.answer, "admitted")
        self.assertEqual([b.rate_items_per_minute for b in result.builds], [101, 50, 354])
        for charge, expected in zip(result.builds, (18000 / 101, 360, 18000 / 354)):
            self.assertAlmostEqual(charge.whole_embedding_seconds, expected)

    def test_restore_time_is_the_newest_copy_run_times_version_else_7200(self):
        name, slug = "copy-run-times.json", "copy-run-times-json"
        client = ArtifactClient(name, slug, {
            n: (TESTDATA / f"copy-run-times-v{n}.json").read_bytes() for n in (2, 1)
        })
        self.assertEqual(rates.restore_seconds(SetArtifacts(ISSUE, client=client)), 5000)
        self.assertEqual(client.fetched, [f"{ARTIFACTS}/{slug}/versions/2"])
        client = ArtifactClient(name, slug, {})
        self.assertEqual(rates.restore_seconds(SetArtifacts(ISSUE, client=client)), 7200)
        client.listing.clear()
        self.assertEqual(rates.restore_seconds(SetArtifacts(ISSUE, client=client)), 7200)
        self.assertEqual(client.fetched, [])

    def test_the_sum_above_39600_is_refused_and_prints_each_number(self):
        builds = [build("slow", azure(), mark=True)]
        result = self.estimate(builds, items=541, test={"rate_items_per_minute": 1})
        self.assertEqual(result.answer, "refused")
        self.assertEqual(result.sum_seconds, 39660)
        self.assertIn("exceeds the 39600 s bound", result.reasons[0])
        for line in ("Restore seconds: 7200", "Items: 541", "  Rate (items/minute): 1",
                     "  Whole embedding seconds: 32460.0", "Sum seconds: 39660.0", "Deadline seconds: 43200",
                     "Margin seconds: 3600", "Bound seconds: 39600", "Answer: refused"):
            self.assertIn(line, rates.format_estimate(result).splitlines())
        at_bound = self.estimate(builds, items=540, test={"rate_items_per_minute": 1})
        self.assertEqual(at_bound.sum_seconds, 39600)
        self.assertEqual(at_bound.answer, "admitted")

    def test_the_dev_embedder_counts_no_time(self):
        result = self.estimate([build("local", dev(), mark=True)], items=1_593_802)
        self.assertEqual(result.answer, "admitted")
        self.assertTrue(result.builds[0].whole_embedding)
        self.assertEqual(result.builds[0].whole_embedding_seconds, 0)
        self.assertEqual(result.sum_seconds, result.restore_seconds)
        self.assertFalse(result.whole_embedding_seconds_above_zero)

    def test_a_marked_build_counts_again_only_after_its_vector_set_is_whole(self):
        builds = [build("v4-first", azure(), mark=True), build("v4-second", azure(quota="15000"), mark=True),
                  build("dev-first", dev()), build("dev-second", dev())]
        result = self.estimate(builds, items=505, record=self.rate_record(), restore_seconds=5000)
        self.assertEqual(result.answer, "admitted")
        self.assertEqual([b.whole_embedding_seconds for b in result.builds], [300, 606, 0, 0])
        self.assertEqual([b.whole_embedding for b in result.builds], [True, True, True, False])
        self.assertEqual(result.sum_seconds, 5906)

    def test_copy_charges_changes_of_text_version_and_later_marks(self):
        rows = azure()
        changed = rows | {"DISPATCH_EMBED_TEXT_VERSION": "2"}
        builds = [build("main", rows, production_model=True), build("same-set", rows),
                  build("changed-text", changed), build("same-changed-text", changed),
                  build("production-again", rows, mark=True, production_model=True)]
        result = self.estimate(builds, "copy", items=101, record=self.rate_record())
        self.assertEqual([b.whole_embedding_seconds for b in result.builds], [0, 0, 60, 0, 60])
        self.assertTrue(result.whole_embedding_seconds_above_zero)

    def test_a_later_production_build_with_another_identity_is_rewritten_not_embedded(self):
        # A rewrite gives each unmarked build of production's model the same vectors.
        other = azure(deployment="eval-Cohere-Embed-V5-Pro")
        builds = [build("main", azure(), production_model=True),
                  build("head-other-identity", other, production_model=True),
                  build("head-new-text", other | {"DISPATCH_EMBED_TEXT_VERSION": "2"}, production_model=True)]
        result = self.estimate(builds, "copy", items=101, record=self.rate_record())
        self.assertEqual([b.whole_embedding for b in result.builds], [False, False, True])
        self.assertEqual(result.builds[1].whole_embedding_seconds, 0)
        self.assertGreater(result.builds[2].whole_embedding_seconds, 0)

    def test_a_seeded_runs_items_are_the_plans_total(self):
        plan = {"scale": 0.01, "kinds": {"issue": 101, "document_block": 99, "comment_block": 110,
                                         "message_block": 94, "ask_part": 101}, "total": 505}
        result = self.estimate([build("main", azure(), production_model=True)],
                               items=rates.seeded_items(plan), record=self.rate_record())
        self.assertEqual(result.items, 505)
        self.assertEqual(result.builds[0].whole_embedding_seconds, 300)
        self.assertEqual(rates.copy_items({"total": {"items": 1505, "current": 1000}}), 1505)

    def test_run_seed_plan_decodes_the_trees_plan(self):
        plan = {"scale": 0.01, "kinds": {"issue": 505}, "total": 505}
        run = Mock()
        run.return_value.stdout = json.dumps(plan)
        result = rates.run_seed_plan("example-tree", 0.01, run=run)
        self.assertEqual(result, plan)
        run.assert_called_once_with(["go", "run", "./cmd/dispatch-seed", "--plan", "--scale", "0.01"],
                                    cwd=Path("example-tree/packages/envoy"), check=True,
                                    capture_output=True, text=True)

    def test_test_settings_are_refused_on_a_copy(self):
        builds = [build("main", azure(), production_model=True)]
        for setting, value in (("unmatched_embedder", True), ("rate_items_per_minute", 1)):
            with self.subTest(setting=setting):
                result = self.estimate(builds, "copy", test={setting: value})
                self.assertEqual(result.answer, "refused")
                self.assertIn(f"{setting}: test settings are not allowed on a copy", result.reasons)

    def test_unmatched_setting_overrides_a_matching_record_and_synthetic_rate(self):
        result = self.estimate([build("main", azure(), mark=True)], record=self.rate_record(),
                               test={"unmatched_embedder": True, "rate_items_per_minute": 9999})
        self.assertEqual(result.answer, "refused")
        self.assertIn("no embedder-rates.json entry matches", result.reasons[0])

    def test_the_identity_of_each_embedder_kind(self):
        direct = azure()
        direct.pop("DISPATCH_AZURE_EMBED_DEPLOYMENT")
        cached = azure() | {"DISPATCH_AZURE_EMBED_ENDPOINT": "{cache_endpoint}"}
        for rows, expected in (
            (direct, "azure:example.invalid:9443/embed-v-4-0"),
            (cached, f"azure:127.0.0.1:{rates.CACHE_PORT}/eval-embed-v-4-0"),
            (vertex(), "vertex:us-west1/gemini-embedding-001"),
            (endpoint(), "vertex-endpoint:us-west1/111111"),
            (dev(), "dev:hashed-words-v1"),
        ):
            with self.subTest(identity=expected):
                self.assertEqual(rates.identity(rows), expected)
                self.assertEqual(rates.vector_set(rows), (expected, "1"))
                self.assertEqual(rates.vector_set(rows | {"DISPATCH_EMBED_TEXT_VERSION": "2"}), (expected, "2"))
        for rows in ({}, {"DISPATCH_EMBEDDER": "bedrock"}):
            with self.subTest(rows=rows):
                with self.assertRaisesRegex(ValueError, "Bedrock is not supported"):
                    rates.identity(rows)
                result = self.estimate([build("unsupported", rows)])
                self.assertEqual(result.answer, "refused")
                self.assertIn("Bedrock is not supported", result.reasons[0])

    def test_the_class_rule_counts_time_not_just_whole_embeddings(self):
        record = self.rate_record()
        model = self.estimate([build("marked", azure(), mark=True)], record=record)
        local = self.estimate([build("local", dev())], record=record)
        reused = self.estimate([build("main", azure(), production_model=True)], "copy", record=record)
        for result, whole, positive_time in ((model, True, True), (local, True, False), (reused, False, False)):
            self.assertEqual(result.answer, "admitted")
            self.assertEqual(result.builds[0].whole_embedding, whole)
            self.assertEqual(result.whole_embedding_seconds_above_zero, positive_time)
            self.assertEqual(result.deadline_seconds, 43200)
        no_record = self.estimate([build("main", azure(), production_model=True)], "copy")
        self.assertEqual(no_record.answer, "admitted")
        self.assertEqual(no_record.sum_seconds, 7200)


if __name__ == "__main__":
    unittest.main()
