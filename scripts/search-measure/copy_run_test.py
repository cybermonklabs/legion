"""Exercise the copy command without creating a Kubernetes object."""

import base64
import gzip
import io
import json
import os
import random
import subprocess
import tempfile
import unittest
from contextlib import redirect_stderr
from pathlib import Path
from unittest.mock import Mock, patch

import copy_frames
import copy_run
import quality_set_test
from quality_run import run_set
from quality_score import ScoreRefused

FIXTURES = Path(__file__).with_name("testdata")
PROFILE = FIXTURES / "copy_run_profile.example.json"
MAIN, HEAD = "a" * 40, "b" * 40
DEV = {"DISPATCH_DEV_EMBEDDER": "1", "DISPATCH_DEV_SIGNIN": "1"}
QUOTA = "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE"
AZURE = {"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "${profile.azure.endpoint}",
         "DISPATCH_AZURE_EMBED_DEPLOYMENT": "eval-embed-v-4-0", QUOTA: "200000"}
ENTRY = "test \"$1\" != \"\" && echo $$ $(date)"


def build(name="local", commit="head", rows=DEV, **settings):
    return {"name": name, "commit": commit, "rows": dict(rows), **settings}


def spec(kind="seeded", builds=None, **settings):
    source = {"kind": kind}
    defaults = {}
    if kind == "seeded":
        source["scale"] = 0.01
    elif kind == "export":
        source["night"] = None
        defaults["rates_issue"] = "ACME-1"
    return {"source": source, "record_issue": "ACME-2", **defaults,
            "builds": builds if builds is not None else [build()] if kind == "seeded" else [], **settings}


class Runner:
    """Stand in for git, the seed binary, and the cluster's stdin and log reads."""

    def __init__(self):
        self.kube = []
        self.git = []
        self.missing = set()
        self.dirty = ""
        self.heads = f"{MAIN}\trefs/heads/main\n{HEAD}\trefs/heads/example\n"
        self.frames = self.frame_log({"kind": "start"})
        self.manifests = []
        self.dry_run_status = 0
        self.seed_plan = {"total": 1000}

    def frame_log(self, *records):
        output = io.StringIO()
        writer = copy_frames.FrameWriter(output)
        for record in records:
            writer.write(record)
        writer.end()
        return [f"2026-01-01T00:00:00Z {line}\n" for line in output.getvalue().splitlines()]

    def run(self, argv, **options):
        status, output = 0, ""
        if argv[0] == "git":
            self.git.append(argv[1:])
            operation = argv[1]
            if operation == "status":
                output = self.dirty
            elif operation == "rev-parse":
                output = HEAD + "\n"
            elif operation == "ls-remote":
                output = self.heads
            elif operation == "cat-file":
                status = int(argv[-1] in self.missing)
            else:
                raise AssertionError(argv)
        elif argv[0] == "go":
            assert argv == ["go", "run", "./cmd/dispatch-seed", "--plan", "--scale", "0.01"], argv
            output = json.dumps(self.seed_plan)
        elif argv[0] == "kubectl":
            assert argv[1:3] == ["-n", "builds"], argv
            operation = argv[3:]
            self.kube.append(operation)
            if operation[0] == "create":
                self.manifests.append(json.loads(options["input"]))
                if "--dry-run=server" in argv:
                    status = self.dry_run_status
                else:
                    output = "example-copy-run-abcde"
            elif operation[:2] == ["get", "pods"]:
                output = json.dumps({"items": [{"metadata": {"name": "example-pod"}, "status": {
                    "phase": "Running", "containerStatuses": [{"name": copy_run.CONTAINER, "state": {"running": {}}}],
                }}]})
            elif operation[:2] == ["delete", "job"]:
                assert operation[2] == "example-copy-run-abcde", argv
            else:
                raise AssertionError(argv)
        else:
            raise AssertionError(argv)
        if status and options.get("check"):
            raise subprocess.CalledProcessError(status, argv)
        return subprocess.CompletedProcess(argv, status, stdout=output)

    def popen(self, argv, **_options):
        self.kube.append(argv[3:])
        assert argv[-1] == "pod/example-pod", argv
        proc = Mock(stdout=iter(self.frames), poll=lambda: None)
        process = Mock()
        process.__enter__ = lambda *_: proc
        process.__exit__ = lambda *_: None
        return process


class Dispatch:
    def __init__(self, queries=None, rates=True):
        self.calls = []
        self.files = {"copy-run-times.json": ("copy-run-times-json", b'{"version":1,"restore_seconds":500}')}
        if queries is not None:
            self.files["set-v2.jsonl.gz"] = ("set-v2-jsonl-gz", queries)
        if rates:
            self.files["embedder-rates.json"] = ("embedder-rates-json", (FIXTURES / "embedder-rates.json").read_bytes())

    def get(self, path):
        self.calls.append(path)
        if path == "/api/v1/search/coverage":
            return {"total": {"items": 40}}
        assert path in ("/api/v1/issues/ACME-1/artifacts", "/api/v1/issues/ACME-2/artifacts"), path
        return [{"name": name, "slug": slug, "kind": "file", "versions": [{"number": 3}]}
                for name, (slug, _) in self.files.items()]

    def get_bytes(self, path):
        self.calls.append(path)
        for slug, data in self.files.values():
            if path.endswith(f"/{slug}/versions/3"):
                return data
        raise AssertionError(path)


def container(manifest):
    return pod(manifest)["containers"][0]


def pod(manifest):
    return manifest["spec"]["template"]["spec"]


def manifest_set(manifest):
    return base64.b64decode("".join(part["value"] for part in container(manifest)["env"]))


class CommandTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.enterContext(patch.dict(os.environ, {"TMPDIR": str(self.directory)}))
        self.runner = Runner()
        self.profile = copy_run.load_profile(PROFILE)
        self.profile_path = self.directory / "profile.json"
        self.spec_path = self.directory / "spec.json"
        self.entry_path = self.directory / "entry.sh"
        self.entry_path.write_text(ENTRY, encoding="utf-8")

    def invoke(self, request, *flags, client=None, env=None):
        self.profile_path.write_text(json.dumps(self.profile), encoding="utf-8")
        self.spec_path.write_text(json.dumps(request), encoding="utf-8")
        self.out = []
        errors = io.StringIO()
        with redirect_stderr(errors):
            self.status = copy_run.main(["run", "--profile", str(self.profile_path), "--spec", str(self.spec_path),
                                         *flags], runner=self.runner, client=client or Dispatch(),
                                        out=self.out.append, env={"PI_SESSION_ID": "example-session"} | (env or {}),
                                        entry_path=self.entry_path)
        self.error = errors.getvalue()
        return self.status

    def manifest(self, request, *flags, **options):
        self.assertEqual(self.invoke(request, *flags, **options), 0, (self.error, self.out))
        self.assertEqual(self.runner.manifests[-2], self.runner.manifests[-1])
        return self.runner.manifests[-1]

    def refused(self, request, reason, *flags, **options):
        self.assertEqual(self.invoke(request, *flags, **options), 1)
        self.assertIn(reason, "\n".join([*self.out, self.error]))
        self.assertFalse(self.runner.kube)


class ManifestTest(CommandTest):
    def test_the_fixture_and_load_profile_hold_the_schemas_key_set(self):
        schema = json.loads((copy_run.HERE / "copy_run_profile.schema.json").read_text())

        def check(profile, rule):
            if "properties" in rule:
                self.assertFalse(rule["additionalProperties"])
                self.assertEqual(profile.keys(), rule["properties"].keys())
                self.assertEqual(profile.keys(), set(rule["required"]))
                for key, item in profile.items():
                    check(item, rule["properties"][key])

        check(self.profile, schema)
        self.profile["azure"]["extra"] = "value"
        self.refused(spec(), "profile.azure.extra")

    def test_a_profile_missing_a_key_the_run_needs_is_refused_naming_it(self):
        del self.profile["classes"]["long_ondemand"]
        self.refused(spec(), "profile.classes.long_ondemand")

    def test_the_four_run_kinds_use_the_least_privileged_account(self):
        gateway = {"DISPATCH_RERANK_CHAT_TOKEN_FILE": "{gateway_token_file}"}
        for request, evaluation, azure_token, gateway_token in (
            (spec(), False, False, False),
            (spec(builds=[build(rows=AZURE)], rates_issue="ACME-1"), True, True, False),
            (spec(builds=[build(rows=DEV | gateway)]), True, False, True),
            (spec("export", []), True, False, False),
            (spec("probe"), False, False, False),
            (spec(builds=[build(rows={"DISPATCH_EMBEDDER": "vertex", "DISPATCH_VERTEX_MODEL": "example-model",
                                      "DISPATCH_VERTEX_LOCATION": "example-region",
                                      "DISPATCH_VERTEX_EMBED_TOKENS_PER_MINUTE": "200000"})],
                  test={"rate_items_per_minute": 10}), True, False, False),
            (spec(cache={"mode": "cache", "upstreams": ["${profile.azure.endpoint}"]}), True, False, False),
        ):
            with self.subTest(request=request):
                manifest = self.manifest(request)
                template = pod(manifest)
                account = self.profile["service_account"] if evaluation else "build-no-identity"
                self.assertEqual(template["serviceAccountName"], account)
                self.assertNotEqual(template["serviceAccountName"], "default")
                self.assertFalse(template["automountServiceAccountToken"])
                self.assertFalse(template["enableServiceLinks"])
                volumes = {entry["name"]: entry for entry in template["volumes"]}
                self.assertEqual("azure-token" in volumes, azure_token)
                self.assertEqual("gateway-token" in volumes, gateway_token)
                self.assertEqual("example.invalid/use-gateway" in manifest["spec"]["template"]["metadata"]["labels"],
                                 gateway_token)
                if azure_token:
                    projected = volumes["azure-token"]["projected"]["sources"][0]["serviceAccountToken"]
                    profile = self.profile["azure"]
                    self.assertEqual(projected["audience"], profile["token_audience"])
                    mount = next(m for m in container(manifest)["volumeMounts"] if m["name"] == "azure-token")
                    self.assertEqual(str(Path(mount["mountPath"]) / projected["path"]), profile["token_path"])
                    self.assertTrue(mount["readOnly"])

    def test_a_gateway_build_on_the_fake_token_source_keeps_no_identity(self):
        # cp-gateway-token's runs: the file is written from the fake source, so the run asks the
        # metadata server for nothing and reaches no gateway.
        rows = DEV | {"DISPATCH_RERANK_CHAT_TOKEN_FILE": "{gateway_token_file}"}
        manifest = self.manifest(spec(builds=[build(rows=rows)], test={"token_source": "A"}))
        template = pod(manifest)
        self.assertEqual(template["serviceAccountName"], "build-no-identity")
        self.assertIn("gateway-token", {entry["name"] for entry in template["volumes"]})
        self.assertNotIn("example.invalid/use-gateway", manifest["spec"]["template"]["metadata"]["labels"])

    def test_the_class_and_both_deadlines(self):
        billed = build(rows=AZURE, mark=True)
        production = build(rows=AZURE, production_model=True)
        for request, class_ in ((spec(builds=[billed], rates_issue="ACME-1"), "long_ondemand"),
                                (spec(), "long"), (spec("export", [production]), "long")):
            with self.subTest(class_=class_):
                manifest = self.manifest(request)
                self.assertEqual(pod(manifest)["nodeSelector"],
                                 {self.profile["class_selector_key"]: self.profile["classes"][class_]})
                self.assertEqual(manifest["spec"]["activeDeadlineSeconds"], 43_200)
                self.assertEqual(pod(manifest)["activeDeadlineSeconds"], 43_200)

    def test_probe_can_lower_deadline_and_bound_memory(self):
        request = spec("probe", deadline_seconds=120, probe={"memory_limit": "512Mi", "action": "example"})
        manifest = self.manifest(request)
        self.assertEqual(manifest["spec"]["activeDeadlineSeconds"], 120)
        self.assertEqual(pod(manifest)["activeDeadlineSeconds"], 120)
        self.assertEqual(container(manifest)["resources"]["limits"]["memory"], "512Mi")
        self.assertEqual(copy_run.decode_run_plan(container(manifest)["args"][0])["probe"], request["probe"])

    def test_the_set_in_the_job_carries_no_context_field(self):
        query = quality_set_test.agent(context=quality_set_test.context(), filters={"project": "ACME"})
        queries = quality_set_test.data(query, meta=quality_set_test.header(2))
        expected = {key: query[key] for key in ("id", "text", "filters")}
        for kind in ("seeded", "export"):
            with self.subTest(kind=kind):
                manifest = self.manifest(spec(kind, set={"issue": "ACME-2", "version": None}),
                                         client=Dispatch(queries))
                packed = manifest_set(manifest)
                result = [json.loads(line) for line in gzip.decompress(packed).splitlines()]
                self.assertEqual(result, [{"meta": {"version": 2}},
                                         expected | ({"pool": list(query["pool"])} if kind == "seeded" else {})])
                path = self.directory / "runner-set.gz"
                path.write_bytes(packed)
                bearer = self.directory / "bearer"
                bearer.write_text("example-token")
                with patch("quality_run._SearchDispatch") as search:
                    search.return_value.search.return_value = (0, {"status": 200, "wall_ms": 0}, [])
                    reply = run_set(path, "http://example.invalid", bearer, "full", 0, "example",
                                    self.directory / "saved.gz")
                self.assertEqual(reply.header["set_version"], 2)
                self.assertEqual([row["id"] for row in reply.lines], [query["id"]])
                self.assertEqual(search.return_value.search.call_args.args[0]["project"], "ACME")

    def test_each_set_part_is_at_most_100000_characters_and_the_parts_rebuild_the_set(self):
        text = base64.b64encode(random.Random(81).randbytes(170_000)).decode("ascii")
        query = quality_set_test.agent(text=text, context=quality_set_test.context(), **{"class": "exact"})
        data = quality_set_test.data(query, meta=quality_set_test.header(2))
        request = spec(set={"issue": "ACME-2", "version": 2})
        manifest = self.manifest(request, client=Dispatch(data))
        parts = container(manifest)["env"]
        self.assertGreater(len(parts), 1)
        for number, part in enumerate(parts):
            self.assertEqual(part["name"], f"DISPATCH_EVAL_SET_PART_{number}")
            self.assertLessEqual(len(part["value"]), 100_000)
        self.assertEqual(json.loads(gzip.decompress(manifest_set(manifest)).splitlines()[1])["text"], text)

    def test_the_run_plan_argument_rebuilds_the_plan_the_command_made(self):
        request = spec(builds=[build(commit="main", rows=DEV | {"FUTURE_FLAG": "${env.EXAMPLE}"})])
        make_plan = copy_run.build_run_plan
        plans = []

        def record_plan(*args, **options):
            plan = make_plan(*args, **options)
            plans.append(plan)
            return plan

        with patch("copy_run.build_run_plan", side_effect=record_plan):
            manifest = self.manifest(request, "--session", "chosen-session", "--title", "Example title",
                                     env={"EXAMPLE": "{database_url}"})
        command = container(manifest)
        argument, = command["args"]
        plan = copy_run.decode_run_plan(argument)
        self.assertEqual(plan, plans[0])
        self.assertEqual(plan["builds"][0]["commit"], MAIN)
        self.assertEqual(plan["builds"][0]["rows"]["FUTURE_FLAG"], "{database_url}")
        self.assertEqual(plan["tool_commit"], HEAD)
        self.assertEqual(plan["session_id"], "chosen-session")
        self.assertTrue(plan["run_id"])
        self.assertEqual(command["command"], ["/bin/bash", "-c", ENTRY.replace("$", "$$"), copy_run.CONTAINER])
        for metadata in (manifest["metadata"], manifest["spec"]["template"]["metadata"]):
            self.assertEqual(metadata["labels"]["example.invalid/session"], "chosen-session")
            self.assertEqual(metadata["annotations"]["example.invalid/session-title"], "Example title")

    def test_the_job_holds_no_secret_no_secret_key_ref_and_no_config_map(self):
        rows = AZURE | {"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "{azure_token_file}",
                        "DISPATCH_CHAT_TOKEN_FILE": "{gateway_token_file}"}
        manifest = self.manifest(spec(builds=[build(rows=rows)], rates_issue="ACME-1"))
        forbidden = {"secret", "secretKeyRef", "secretRef", "configMap", "configMapKeyRef", "configMapRef"}

        def check(value):
            if isinstance(value, dict):
                self.assertFalse(forbidden & value.keys(), value)
                self.assertNotIn(value.get("kind"), ("Secret", "ConfigMap"))
                for item in value.values():
                    check(item)
            elif isinstance(value, list):
                for item in value:
                    check(item)

        check(manifest)
        self.assertEqual([cmd[0] for cmd in self.runner.kube], ["create", "create", "get", "logs", "delete"])

    def test_job_and_raw_log_survive_in_output_but_job_is_deleted_on_frame_failure(self):
        self.runner.frames[0] = "2026-01-01T00:00:00Z not a valid frame\n"
        self.assertEqual(self.invoke(spec()), 1)
        self.assertIn("Job: example-copy-run-abcde", self.out)
        raw_log = next(line.removeprefix("Raw log: ") for line in self.out if line.startswith("Raw log:"))
        self.assertTrue(Path(raw_log).is_file())
        self.assertEqual(self.runner.kube[-1], ["delete", "job", "example-copy-run-abcde", "--ignore-not-found"])

    def test_a_framed_job_error_fails_even_with_end(self):
        self.runner.frames = self.runner.frame_log({"kind": "error", "step": "probe"})
        self.assertEqual(self.invoke(spec("probe")), 1)
        self.assertIn("reported an error", self.error)
        self.assertEqual(self.runner.kube[-1][0], "delete")
        log = next(entry.removeprefix("Raw log: ") for entry in self.out if entry.startswith("Raw log: "))
        verified = []
        self.assertEqual(copy_run.main(["check-log", "--log", log], out=verified.append), 0)
        self.assertEqual(verified, ["Verified 1 records"])

    def test_server_dry_run_refusal_starts_no_job(self):
        self.runner.dry_run_status = 1
        self.assertEqual(self.invoke(spec()), 1)
        self.assertEqual(self.runner.kube, [["create", "--dry-run=server", "-f", "-"]])


class RefusalTest(CommandTest):
    def test_every_credential_setting_of_cmd_dispatch_is_refused(self):
        # Credential inventory from packages/envoy/cmd/dispatch/settings.go, including its _FILE forms.
        for name in ("DISPATCH_SIGNIN_CLIENT_SECRET", "NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE",
                     "NATS_SERVICE_TOKEN_FILE", "ENVOY_TOKEN", "ENVOY_ACCOUNT_TOKEN_FILE",
                     "DISPATCH_APP_PEM_B64", "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE",
                     "DISPATCH_AZURE_EMBED_KEY", "DISPATCH_AZURE_EMBED_KEY_FILE", "DISPATCH_DEV_SIGNIN_SHARED_KEY"):
            with self.subTest(name=name):
                self.refused(spec(builds=[build(rows=DEV | {name: "example"})]), name)

    def test_every_job_owned_row_is_refused(self):
        for name in ("DATABASE_URL", "DISPATCH_AGENT_TOKEN", "DISPATCH_PORT", "DISPATCH_LISTEN_HOST",
                     "DISPATCH_LISTEN_FD", "DISPATCH_SERVER_URL", "HOME", "DISPATCH_NATS_DISABLED",
                     "DISPATCH_IDENTITY", "DISPATCH_IDENTITY_HEADER_TRUSTED", "DISPATCH_SIGNING_KEY"):
            with self.subTest(name=name):
                self.refused(spec(builds=[build(rows=DEV | {name: "example"})]), name)
                self.assertIn("owned by the Job", self.error)

    def test_every_credential_suffix_is_refused(self):
        for suffix in ("_KEY", "_KEY_FILE", "_SECRET", "_PASSWORD", "_PEM_B64", "_TOKEN", "_TOKEN_FILE"):
            name = "FUTURE_SETTING" + suffix
            with self.subTest(name=name):
                self.refused(spec(builds=[build(rows=DEV | {name: "example"})]), name)

    def test_token_file_rows_only_pass_with_the_jobs_placeholder(self):
        allowed = {"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": "{azure_token_file}",
                   "DISPATCH_CHAT_TOKEN_FILE": "{gateway_token_file}",
                   "DISPATCH_RERANK_CHAT_TOKEN_FILE": "{gateway_token_file}"}
        for name in allowed:
            with self.subTest(name=name):
                self.refused(spec(builds=[build(rows=DEV | {name: "/example/token"})]), name)
        rows = AZURE | allowed
        manifest = self.manifest(spec(builds=[build(rows=rows)], rates_issue="ACME-1"))
        plan = copy_run.decode_run_plan(container(manifest)["args"][0])
        self.assertEqual({key: plan["builds"][0]["rows"][key] for key in allowed}, allowed)
        self.assertEqual(plan["gateway_token"], {"period_seconds": 1200})

    def test_bedrock_is_refused_when_explicit_or_the_default(self):
        for rows in ({}, {"DISPATCH_EMBEDDER": "bedrock"}, DEV | {"DISPATCH_EMBEDDER": "bedrock"}):
            with self.subTest(rows=rows):
                self.refused(spec(builds=[build(rows=rows)]), "Bedrock")

    def test_the_dev_embedder_on_a_copy_is_refused(self):
        self.refused(spec("export", [build()]), "DISPATCH_DEV_EMBEDDER")

    def test_a_test_setting_on_a_copy_is_refused(self):
        self.refused(spec("export", test={"omit_table": "projects"}), "test.omit_table")

    def test_a_deadline_override_outside_a_probe_run_is_refused(self):
        self.refused(spec(deadline_seconds=120), "deadline_seconds is allowed only on a probe")

    def test_a_named_script_its_builds_tree_lacks_is_refused_before_any_job(self):
        path = "scripts/search-measure/not-on-main.sh"
        self.runner.missing.add(f"{MAIN}:{path}")
        request = spec(builds=[build("head-script", "head", scripts=[{"path": path}]),
                               build("main-script", "main", scripts=[{"path": path}])])
        self.refused(request, f"{path} is absent from build commit {MAIN}")
        self.assertEqual(self.runner.git[-2:], [["cat-file", "-e", f"{sha}:{path}"] for sha in (HEAD, MAIN)])

    def test_a_script_that_starts_a_server_beside_a_dev_sign_in_build_is_refused(self):
        script = {"path": "scripts/example.sh", "starts_server": True}
        self.refused(spec(builds=[build(scripts=[script])]), "starts a server beside a DISPATCH_DEV_SIGNIN=1 build")

    def test_an_export_cannot_ask_for_the_no_identity_or_default_account(self):
        for account in ("build-no-identity", "default"):
            with self.subTest(account=account):
                self.profile["service_account"] = account
                self.refused(spec("export"), f"profile.service_account: {account} cannot serve an export")

    def test_estimate_and_run_print_the_same_rate_refusals_without_kubectl(self):
        base = AZURE | {"DISPATCH_AZURE_EMBED_ENDPOINT": "${profile.azure.endpoint}"}
        for rows, test, why in (
            (base | {"DISPATCH_NEXT_EMBED_TOKENS_PER_MINUTE": "700"}, {}, "times current embedders only"),
            ({key: value for key, value in base.items() if key != QUOTA}, {}, QUOTA),
            (base, {"unmatched_embedder": True}, "no embedder-rates.json entry matches"),
            (base, {"rate_items_per_minute": 1}, "Sum seconds: 67200.0"),
        ):
            with self.subTest(why=why):
                request = spec(builds=[build(rows=rows, mark=True)], test=test)
                self.refused(request, why, "--estimate")
                before = self.out[:]
                self.refused(request, why)
                self.assertEqual(self.out, before)
                self.assertIn("Bound seconds: 39600", self.out[0])
                self.assertIn("Answer: refused", self.out[0])

    def test_estimate_creates_no_job(self):
        self.assertEqual(self.invoke(spec(), "--estimate"), 0)
        self.assertEqual(self.runner.kube, [])
        self.assertIn("Items: 1000", self.out[0])
        self.assertIn("Answer: admitted", self.out[0])
        estimate = self.out[:]
        self.manifest(spec())
        self.assertEqual(self.out[:1], estimate)

    def test_export_estimate_reads_production_coverage_and_the_record(self):
        client = Dispatch()
        request = spec("export", [build("main", "main", AZURE, production_model=True)])
        self.assertEqual(self.invoke(request, "--estimate", client=client), 0)
        self.assertIn("Items: 40", self.out[0])
        self.assertIn("Restore seconds: 500", self.out[0])
        self.assertIn("/api/v1/search/coverage", client.calls)
        self.assertIn("/api/v1/issues/ACME-1/artifacts/embedder-rates-json/versions/3", client.calls)
        self.assertFalse(self.runner.kube)

    def test_tool_commit_must_be_clean_and_advertised_as_a_branch_head(self):
        self.runner.dirty = "?? new-file\n"
        self.refused(spec(), "working copy is dirty")
        self.runner.dirty = ""
        self.runner.heads = f"{MAIN}\trefs/heads/main\n{HEAD}\trefs/tags/example\n"
        self.refused(spec(), f"tool commit {HEAD} is not the head of a branch on origin")

    def test_a_gate_run_the_start_check_refuses_creates_no_job(self):
        with patch("copy_run.start_check", side_effect=ScoreRefused("gate refused")) as check:
            self.refused(spec(gate={"issue": "ACME-9", "aim": ["short"]}), "gate refused")
        check.assert_called_once_with("ACME-9", ["short"])

    def test_an_unknown_row_and_DISPATCH_TEST_HOOKS_reach_the_build_unchanged(self):
        rows = AZURE | {"FUTURE_SETTING": " keep this $literal ", "DISPATCH_TEST_HOOKS": "1"}
        manifest = self.manifest(spec(builds=[build(rows=rows)], rates_issue="ACME-1"))
        plan = copy_run.decode_run_plan(container(manifest)["args"][0])
        self.assertEqual(plan["builds"][0]["rows"], rows | {
            "DISPATCH_AZURE_EMBED_ENDPOINT": self.profile["azure"]["endpoint"],
        })


class OrderTest(CommandTest):
    def test_production_model_builds_come_first_main_first_then_each_vector_set_together(self):
        alternate = AZURE | {"DISPATCH_AZURE_EMBED_ENDPOINT": "{cache_endpoint}"}
        alternate_text = alternate | {"DISPATCH_EMBED_TEXT_VERSION": "2"}
        builds = [build("alt-1", rows=alternate), build("prod-head", rows=AZURE, production_model=True),
                  build("alt-text", rows=alternate_text), build("local"),
                  build("prod-main", "main", AZURE, production_model=True), build("alt-2", rows=alternate)]
        request = spec(builds=builds, test={"rate_items_per_minute": 20},
                       cache={"mode": "passthrough", "upstreams": ["${profile.azure.endpoint}"]})
        manifest = self.manifest(request)
        plan = copy_run.decode_run_plan(container(manifest)["args"][0])
        self.assertEqual([row["name"] for row in plan["builds"]],
                         ["prod-main", "prod-head", "alt-1", "alt-2", "alt-text", "local"])
        self.assertEqual(plan["builds"][2]["identity"], "azure:127.0.0.1:8443/eval-embed-v-4-0")
        self.assertEqual(plan["builds"][4]["vector_set"][1], "2")

    def test_a_marked_build_gets_a_sentinel_identity(self):
        manifest = self.manifest(spec(builds=[build("first"), build("second", mark=True), build("third", mark=True)]))
        plan = copy_run.decode_run_plan(container(manifest)["args"][0])
        self.assertEqual([row["sentinel_identity"] for row in plan["builds"]],
                         [None, "copy-run:forced:2", "copy-run:forced:3"])
        self.assertEqual({row["identity"] for row in plan["builds"]}, {"dev:hashed-words-v1"})


if __name__ == "__main__":
    unittest.main()
