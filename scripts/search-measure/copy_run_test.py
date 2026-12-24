"""Exercise the copy command without creating a Kubernetes object."""

import base64
import gzip
import hashlib
import io
import json
import os
import random
import subprocess
import tempfile
import unittest
from argparse import Namespace
from contextlib import redirect_stderr, redirect_stdout
from datetime import datetime, timedelta, timezone
from functools import partial
from pathlib import Path
from unittest.mock import Mock, call, patch

import copy_frames
import copy_run
import copy_run_job as job
import quality_set_test
from dispatch_read import DispatchRefused
from quality_dispatch import read_seeded_items
from quality_judge_test import PROMPT
from quality_run import MODES, run_set, write_saved_run
from quality_set import REFERENCE_SET_ISSUE
from quality_score import ScoreRefused

FIXTURES = Path(__file__).with_name("testdata")
PROFILE = FIXTURES / "copy_run_profile.example.json"
MAIN, HEAD = "a" * 40, "b" * 40
DEV = {"DISPATCH_DEV_EMBEDDER": "1", "DISPATCH_DEV_SIGNIN": "1"}
QUOTA = "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE"
AZURE = {"DISPATCH_EMBEDDER": "azure", "DISPATCH_AZURE_EMBED_ENDPOINT": "${profile.azure.endpoint}",
         "DISPATCH_AZURE_EMBED_DEPLOYMENT": "eval-embed-v-4-0", QUOTA: "200000"}
ENTRY = "test \"$1\" != \"\" && echo $$ $(date)"
WORKER_KUBECTL = ["kubectl", "-n", "builds"]
JOB_UID = "12345678-1234-1234-1234-123456789abc"
WORKLOADS = "workloads.kueue.x-k8s.io"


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
    if settings.get("set") is not None:
        defaults["models_under_test"] = ["none"]
    return {"source": source, "record_issue": "ACME-2", **defaults,
            "builds": builds if builds is not None else [build()] if kind == "seeded" else [], **settings}


def restore_records():
    reports = [{"kind": "night", "night": "2026-01-01", "status": "selected"},
               {"kind": "restore_seconds", "seconds": 600}]
    reports.extend({"kind": "timing", "part": part, "seconds": seconds, "status": 0}
                   for seconds, part in enumerate(("download", "load", "keys", "rewrite", "indexes", "analyze")))
    return [{"kind": "restore", "report": row} for row in reports] + [{"kind": "copy_ready", "seconds": 825}]


def hit(kind, identifier, rank=1, block=None):
    return {"id": identifier, "kind": kind, "rank": rank, "owner": "ACME-1", "score": 1, "block_id": block}


def saved_record(build, mode, version, ids, *, results=()):
    header = {"mode": mode, "set_version": version, "commit": build["commit"]}
    return {"kind": "saved_run", "build": build["name"], "mode": mode, "lines": [
        {"saved_run": header}, *({"id": qid, "requests": [{"status": 200}], "results": list(results)} for qid in ids)]}


def reference_set():
    return Dispatch(quality_set_test.data(
        *(quality_set_test.agent(f"A{i:03d}", context=quality_set_test.context()) for i in range(300)),
        meta=quality_set_test.header(2)))

def snapshot_record(name, night):
    start = (datetime.fromisoformat(night).replace(tzinfo=timezone.utc) - timedelta(hours=1)).isoformat()
    return {"version": 1, "snapshot": name, "export_night": night, "main_commit": MAIN,
            "restore_seconds": 400, "restore": [{"kind": "night", "status": "selected", "night": night}],
            "restored_coverage": {"items": 1, "current": 1, "not_current": 0},
            "restored_search_items": {"fill": [True], "items": {"issue": 1}, "sources": {
                "issue": 1, "document": 0, "ask": 0, "comment": 0, "message": 0}},
            "skewed_items": {"items": [], "count": 0, "window_start": start}}



class Runner:
    """Stand in for git, the seed binary, and both clusters' Kubernetes calls."""

    def __init__(self, manager_kubeconfig):
        self.manager = ["kubectl", "--kubeconfig", str(manager_kubeconfig), "-n", "builds"]
        self.kube = []
        self.git = []
        self.missing = set()
        self.absent_commits = set()
        self.unfetchable = set()
        self.dirty = ""
        self.heads = f"{MAIN}\trefs/heads/main\n{HEAD}\trefs/heads/example\n"
        self.frames = None
        self.scores = []
        self.score_status = []
        self.items = None
        self.extra_records = []
        self.manifests = []
        self.dry_run_status = 0
        self.seed_plan = {"total": 1000}
        self.empty_pod_lists = 0
        self.workload_lists = []
        self.manager_reads = {}
        self.placed_cluster = self.local_cluster = "example-worker"
        self.metadata_reads = []
        self.metadata_status = 0
        self.job_conditions = []
        self.pod_status = {"phase": "Running", "containerStatuses": [
            {"name": copy_run.CONTAINER, "state": {"running": {}}},
        ]}
        self.snapshots = []
        self.snapshot_status = 0
        self.claim_events = None

    def completed_job(self):
        manifest = self.manifests[-1]
        plan = copy_run.decode_run_plan(container(manifest)["args"][0])
        records = [{"kind": "start"}]
        if plan["source"]["kind"] == "export" and not plan["source"].get("list_only"):
            records.extend(restore_records())
        if snapshot := plan["source"].get("snapshot"):
            night = snapshot.removeprefix("dispatch-eval-copy-")[:10]
            records = [row for row in records if row["kind"] not in ("copy_ready", "restore")]
            records.append({"kind": "snapshot_record", "record": snapshot_record(snapshot, night)})
        if plan["set"]:
            header, *queries = map(json.loads, gzip.decompress(manifest_set(manifest)).splitlines())
            records.extend(saved_record(build, mode, header["meta"]["version"], [query["id"] for query in queries])
                           for build in plan["builds"] for mode in MODES)
        if self.items is not None:
            records.append({"kind": "items", "items": self.items})
        return self.frame_log(*records, *self.extra_records)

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
                assert argv[2] == "-e", argv
                target = argv[-1]
                if target.endswith("^{commit}"):
                    status = int(target.removesuffix("^{commit}") in self.absent_commits)
                else:
                    status = int(target in self.missing)
            elif operation == "fetch":
                assert argv[2:-1] == ["--no-tags", "--quiet", "origin"], argv
                status = int(argv[-1] in self.unfetchable)
                if not status:
                    self.absent_commits.discard(argv[-1])
            else:
                raise AssertionError(argv)
        elif argv[0] == "go":
            assert argv == ["go", "run", "./cmd/dispatch-seed", "--plan", "--scale", "0.01"], argv
            output = json.dumps(self.seed_plan)
        elif argv[0] == "curl":
            assert argv[-3:] == ["-H", "Metadata-Flavor: Google",
                                 "http://metadata.google.internal/computeMetadata/v1/instance/attributes/cluster-name"], argv
            self.metadata_reads.append(argv)
            status, output = self.metadata_status, self.local_cluster + "\n"
        elif argv[0] == "kubectl":
            on_worker = argv[:3] == WORKER_KUBECTL
            prefix = WORKER_KUBECTL if on_worker else self.manager
            assert argv[:len(prefix)] == prefix, argv
            operation = argv[len(prefix):]
            assert on_worker == (operation[:2] in (
                ["get", "pod"], ["get", "pods"], ["get", "events"],
                ["get", "volumesnapshots.snapshot.storage.k8s.io"])), argv
            self.kube.append(operation)
            if not on_worker and operation[0] == "get" and (reads := self.manager_reads.get(operation[1])):
                result = reads.pop(0)
                if isinstance(result, subprocess.SubprocessError):
                    raise result
                return subprocess.CompletedProcess(argv, 0, stdout=result)
            if operation[0] == "create":
                self.manifests.append(json.loads(options["input"]))
                if "--dry-run=server" in argv:
                    status = self.dry_run_status
                else:
                    assert operation == ["create", "-f", "-", "-o", "jsonpath={.metadata.name} {.metadata.uid}"], argv
                    output = f"example-copy-run-abcde {JOB_UID}\n"
            elif operation[:2] == ["get", "volumesnapshots.snapshot.storage.k8s.io"]:
                status, output = self.snapshot_status, json.dumps({"items": self.snapshots})
            elif operation[:2] == ["get", "events"]:
                assert "involvedObject.kind=PersistentVolumeClaim,involvedObject.name=example-pod-search-copy" in operation
                output = json.dumps({"items": [
                    {"involvedObject": {"name": "example-pod-search-copy"}, "reason": reason, "firstTimestamp": stamp}
                    for reason, stamp in (("Provisioning", "2026-01-01T00:00:00Z"),
                                          ("ProvisioningSucceeded", "2026-01-01T00:01:33Z"))]})
                if self.claim_events is not None:
                    output = json.dumps({"items": self.claim_events})
            elif operation[:2] == ["get", "pods"]:
                items = []
                if self.empty_pod_lists:
                    self.empty_pod_lists -= 1
                else:
                    items.append({"metadata": {"name": "example-pod"}, "status": self.pod_status})
                output = json.dumps({"items": items})
            elif operation[:2] == ["get", "pod"]:
                output = json.dumps({"metadata": {"name": "example-pod"}, "status": {"phase": "Failed"}})
            elif operation[:2] == ["get", WORKLOADS]:
                assert operation[2:] == ["-l", f"kueue.x-k8s.io/job-uid={JOB_UID}", "-o", "json"], argv
                items = (self.workload_lists.pop(0) if self.workload_lists else
                         [{"metadata": {"name": "example-workload"}, "status": {"clusterName": self.placed_cluster}}])
                output = json.dumps({"items": items})
            elif operation[:2] == ["get", "job"]:
                assert operation[2:] == ["example-copy-run-abcde", "--ignore-not-found", "-o", "json"], argv
                output = json.dumps({"status": {"conditions": self.job_conditions}})
            elif operation[:2] == ["delete", "job"]:
                assert operation[2] == "example-copy-run-abcde", argv
            else:
                raise AssertionError(argv)
        elif Path(argv[1]).name == "score_set.py":
            self.scores.append(argv[2:])
            if "--items" in argv:
                self.scoring_items = read_seeded_items(Path(argv[argv.index("--items") + 1]))
            assert self.kube[-1][:2] == ["delete", "job"], argv
            if self.score_status:
                status, output = self.score_status.pop(0)
            else:
                output = "nDCG@10 0.800"
        else:
            raise AssertionError(argv)
        if status and options.get("check"):
            raise subprocess.CalledProcessError(status, argv)
        return subprocess.CompletedProcess(argv, status, stdout=output)

    def popen(self, argv, **_options):
        assert argv[:4] == [*WORKER_KUBECTL, "logs"], argv
        self.kube.append(argv[3:])
        assert argv[-1] == "pod/example-pod", argv
        frames = self.frames if self.frames is not None else self.completed_job()
        proc = Mock(stdout=iter(frames), poll=lambda: None)
        process = Mock()
        process.__enter__ = lambda *_: proc
        process.__exit__ = lambda *_: None
        return process


class Dispatch:
    def __init__(self, queries=None, rates=True):
        self.calls = []
        self.files = {"copy-run-times.json": ("copy-run-times-json", b'{"version":1,"restore_seconds":500}')}
        self.documents = {"judge-prompt.md": PROMPT} if queries is not None else {}
        if queries is not None:
            self.files["set-v2.jsonl.gz"] = ("set-v2-jsonl-gz", queries)
        if rates:
            self.files["embedder-rates.json"] = ("embedder-rates-json", (FIXTURES / "embedder-rates.json").read_bytes())

    def get(self, path):
        self.calls.append(path)
        if path == "/api/v1/search/coverage":
            return {"total": {"items": 40}}
        if path.startswith("/api/v1/artifacts/") and path.endswith("/text"):
            return {"markdown": self.documents[path.split("/")[-2]]}
        prefix = "/api/v1/issues/"
        assert path.startswith(prefix), path
        issue, _, route = path.removeprefix(prefix).partition("/")
        known = issue in ("ACME-1", "ACME-2", "ACME-9", REFERENCE_SET_ISSUE)
        if not route:
            if not known:
                raise DispatchRefused(404, "not found")
            return {"key": issue}
        assert route == "artifacts", path
        if not known:
            return []
        return ([{"name": name, "id": name, "kind": "doc"} for name in self.documents]
                + [{"name": name, "slug": slug, "kind": "file", "versions": [{"number": 3}]}
                   for name, (slug, _) in self.files.items()])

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
    return base64.b64decode("".join(part["value"] for part in container(manifest)["env"]
                                    if part["name"].startswith(job.SET_PART)))


class CommandTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.enterContext(patch.dict(os.environ, {"TMPDIR": str(self.directory),
                                                  "ANTHROPIC_BASE_URL": "https://example.invalid"}))
        self.gateway_token = self.directory / "gateway-token"
        self.gateway_token.write_text("stand-in-token", encoding="utf-8")
        self.enterContext(patch("quality_judge.DEFAULT_TOKEN_FILE", str(self.gateway_token)))
        self.kubeconfig = self.directory / "manager kubeconfig"
        self.kubeconfig.touch()
        self.runner = Runner(self.kubeconfig)
        self.profile = copy_run.load_profile(PROFILE)
        self.profile_path = self.directory / "profile.json"
        self.spec_path = self.directory / "spec.json"
        self.entry_path = self.directory / "entry.sh"
        self.entry_path.write_text(ENTRY, encoding="utf-8")
        self.uploads = []

    def publish(self, issue, name, path, **options):
        self.assertTrue(Path(path).is_relative_to(self.directory))
        self.uploads.append((issue, name, Path(path).read_bytes()))

    def write_inputs(self, request):
        self.profile_path.write_text(json.dumps(self.profile), encoding="utf-8")
        self.spec_path.write_text(json.dumps(request), encoding="utf-8")

    def invoke(self, request, *flags, client=None, env=None, manager=True):
        self.write_inputs(request)
        self.out = []
        errors = io.StringIO()
        if manager:
            flags = ("--manager-kubeconfig", str(self.kubeconfig), *flags)
        with redirect_stderr(errors):
            self.status = copy_run.main(["run", "--profile", str(self.profile_path), "--spec", str(self.spec_path),
                                         *flags], runner=self.runner, client=client or Dispatch(),
                                        out=self.out.append, env={"PI_SESSION_ID": "example-session"} | (env or {}),
                                        entry_path=self.entry_path, publish=self.publish)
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

    def assert_run_refused(self, request, reason, *, client, estimate=False):
        self.write_inputs(request)
        args = Namespace(profile=self.profile_path, spec=self.spec_path, estimate=estimate,
                         session="example-session", title=None, manager_kubeconfig=str(self.kubeconfig))
        with self.assertRaises(copy_run.Refused) as refusal:
            copy_run.run_command(args, runner=self.runner, client=client, env={}, out=Mock(),
                                 entry_path=self.entry_path, publish=self.publish)
        self.assertEqual(str(refusal.exception), reason)
        self.assertFalse(self.runner.kube)


class SnapshotCommandTest(CommandTest):
    def setUp(self):
        super().setUp()
        self.profile["snapshot_class"] = "example-copy"

    def snapshot(self, night, age, *, ready=True, deleting=False):
        name = f"dispatch-eval-copy-{night}-12345678-1234-1234-1234-123456789abc"
        created = datetime.now(timezone.utc) - timedelta(hours=age)
        metadata = {"name": name, "creationTimestamp": created.isoformat()}
        if deleting:
            metadata["deletionTimestamp"] = datetime.now(timezone.utc).isoformat()
        self.runner.snapshots.append({"metadata": metadata, "spec": {"volumeSnapshotClassName": "example-copy"},
                                      "status": {"readyToUse": ready}})
        return name

    def claim(self, manifest):
        return pod(manifest)["volumes"][0]["ephemeral"]["volumeClaimTemplate"]["spec"]

    def test_newest_ready_live_snapshot_is_the_claim_source(self):
        self.snapshot("2026-01-01", 2)
        wanted = self.snapshot("2026-01-02", 3)
        self.snapshot("2026-01-03", 1, ready=False)
        self.snapshot("2026-01-04", 1, deleting=True)
        self.snapshot("2026-01-05", 36)
        manifest = self.manifest(spec("export"))
        self.assertEqual(self.claim(manifest)["dataSource"],
                         {"apiGroup": "snapshot.storage.k8s.io", "kind": "VolumeSnapshot", "name": wanted})
        self.assertEqual(pod(manifest)["volumes"][0]["name"], "search-copy")
        self.assertIn({"name": "search-copy", "mountPath": "/scratch"}, container(manifest)["volumeMounts"])
        refresh = next((issue, json.loads(data)) for issue, name, data in self.uploads
                       if name == f"copy-refresh-{wanted}.json")
        self.assertEqual((refresh[0], refresh[1]["export_night"]), ("INFRA-4896", "2026-01-02"))
        [times] = [json.loads(data) for _, name, data in self.uploads if name == "copy-run-times.json"]
        self.assertEqual(times["snapshot_seconds"], 93)
        self.assertNotIn("restore_seconds", times)

    def test_no_snapshot_for_requested_night_uses_empty_claim(self):
        self.snapshot("2026-01-02", 1)
        manifest = self.manifest(spec("export", source={"kind": "export", "night": "2026-01-01"}))
        self.assertNotIn("dataSource", self.claim(manifest))
        self.assertEqual(copy_run.decode_run_plan(container(manifest)["args"][0])["source"]["night"], "2026-01-01")

    def test_failed_snapshot_list_does_not_start_a_restore(self):
        self.runner.snapshot_status = 1
        self.assertEqual(self.invoke(spec("export")), 1)
        self.assertFalse(self.runner.manifests)
        self.assertIn("snapshot", self.error)

    def test_pending_copy_names_snapshot_lost_to_rotation_and_deletes_the_job(self):
        gone = self.snapshot("2026-01-02", 1)
        self.runner.claim_events = [{
            "involvedObject": {"name": "example-pod-search-copy", "kind": "PersistentVolumeClaim"},
            "reason": "ProvisioningFailed", "message": f'volumesnapshots.snapshot.storage.k8s.io "{gone}" not found',
        }]
        self.runner.pod_status = {"phase": "Pending"}
        self.assertEqual(self.invoke(spec("export")), 1)
        self.assertIn(f"snapshot {gone} disappeared", self.error)
        self.assertEqual(self.runner.kube[-1][:2], ["delete", "job"])
        self.assertFalse(self.uploads)

    def test_refresh_log_can_be_published_without_running_a_copy(self):
        name = self.snapshot("2026-01-02", 1)
        record = snapshot_record(name, "2026-01-02")
        evidence = {"restore_size": "500Gi", "ready_at": "2026-01-02T12:00:00Z", "deleted": []}
        path = self.directory / "refresh.log"
        frames = io.StringIO()
        writer = copy_frames.FrameWriter(frames)
        writer.write({"kind": "start", "source": "refresh"})
        writer.write({"kind": "snapshot_record", "record": record, "evidence": evidence})
        writer.end()
        path.write_text(frames.getvalue())
        self.assertEqual(copy_run.main(["publish-refresh", "--log", str(path), "--record-issue", "INFRA-5535"],
                                       publish=self.publish, out=Mock()), 0)
        [(issue, artifact, data)] = self.uploads
        self.assertEqual((issue, artifact), ("INFRA-5535", f"copy-refresh-{name}.json"))
        self.assertEqual(json.loads(data)["snapshot_evidence"], evidence)
        self.assertFalse(self.runner.kube)

    def test_malformed_copy_refresh_record_is_not_uploaded(self):
        name = self.snapshot("2026-01-02", 1)
        record = snapshot_record(name, "2026-01-02")
        record["restore"][0]["body"] = "private item marker"
        self.runner.frames = self.runner.frame_log({"kind": "snapshot_record", "record": record})
        self.assertEqual(self.invoke(spec("export")), 1)
        self.assertIn("Invalid snapshot refresh record", self.error)
        self.assertNotIn("private item marker", self.error)
        self.assertFalse(self.uploads)

    def test_estimate_with_snapshot_does_not_use_old_export_restore_time(self):
        self.snapshot("2026-01-02", 1)
        self.assertEqual(self.invoke(spec("export"), "--estimate", manager=False), 0, self.error)
        self.assertIn("Restore seconds: 7200", self.out[0])
        self.assertFalse(self.runner.manifests)

    def test_estimate_uses_last_matching_timing_not_last_artifact_version(self):
        class Times(Dispatch):
            history = {
                1: {"version": 1, "restore_seconds": 700},
                2: {"version": 1, "snapshot_seconds": 130},
                3: {"version": 1, "restore_seconds": 500},
                4: {"version": 1, "snapshot_seconds": 93},
            }

            def get(self, path):
                result = super().get(path)
                if path.endswith("/artifacts"):
                    for file in result:
                        if file["name"] == "copy-run-times.json":
                            file["versions"] = [{"number": number} for number in self.history]
                return result

            def get_bytes(self, path):
                if "/copy-run-times-json/versions/" in path:
                    return json.dumps(self.history[int(path.rsplit("/", 1)[1])]).encode()
                return super().get_bytes(path)

        self.snapshot("2026-01-02", 1)
        self.assertEqual(self.invoke(spec("export"), "--estimate", manager=False, client=Times()), 0, self.error)
        self.assertIn("Restore seconds: 93", self.out[0])
        self.runner.snapshots.clear()
        self.assertEqual(self.invoke(spec("export"), "--estimate", manager=False, client=Times()), 0, self.error)
        self.assertIn("Restore seconds: 500", self.out[0])


class ManifestTest(CommandTest):
    def test_run_help_names_dispatch_proxy_for_broker_sessions(self):
        out = io.StringIO()
        with redirect_stdout(out), self.assertRaises(SystemExit) as stopped:
            copy_run.main(["run", "--help"])
        self.assertEqual(stopped.exception.code, 0)
        self.assertIn("dispatch proxy", out.getvalue())

    def test_job_runs_with_restricted_pod_security(self):
        manifest = self.manifest(spec())
        pod_security = pod(manifest)["securityContext"]
        self.assertIs(pod_security.get("runAsNonRoot"), True)
        self.assertEqual((pod_security.get("runAsUser"), pod_security.get("runAsGroup")), (1000, 1000))
        self.assertEqual(pod_security.get("seccompProfile"), {"type": "RuntimeDefault"})
        container_security = container(manifest).get("securityContext", {})
        self.assertIs(container_security.get("allowPrivilegeEscalation"), False)
        self.assertEqual(container_security["capabilities"], {"drop": ["ALL"]})

    def test_the_fixture_and_load_profile_hold_the_schemas_key_set(self):
        schema = json.loads((copy_run.HERE / "copy_run_profile.schema.json").read_text())

        def check(profile, rule, *, optional=frozenset()):
            if "properties" in rule:
                self.assertFalse(rule["additionalProperties"])
                self.assertEqual(profile.keys() | optional, rule["properties"].keys())
                self.assertEqual(profile.keys(), set(rule["required"]))
                for key, item in profile.items():
                    check(item, rule["properties"][key])

        check(self.profile, schema, optional={"snapshot_class"})
        self.profile["azure"]["extra"] = "value"
        self.refused(spec(), "profile.azure.extra")

    def test_a_profile_missing_a_key_the_run_needs_is_refused_naming_it(self):
        del self.profile["classes"]["long_ondemand"]
        self.refused(spec(), "profile.classes.long_ondemand")

    def test_a_profile_without_cluster_is_refused_before_kubectl(self):
        del self.profile["cluster"]
        self.refused(spec(), "profile.cluster: required")

    def test_an_invalid_profile_cluster_is_refused_before_kubectl(self):
        for cluster in ("", None, "Example-worker", "example.worker", "-worker", "worker-", "a" * 64):
            with self.subTest(cluster=cluster):
                self.profile["cluster"] = cluster
                self.refused(spec(), "profile.cluster:")

    def test_the_manifest_pins_the_pod_template_with_an_annotation_not_a_label(self):
        self.profile["cluster"] = self.runner.placed_cluster = self.runner.local_cluster = "chosen-worker"
        manifest = self.manifest(spec())
        metadata = manifest["spec"]["template"]["metadata"]
        self.assertEqual(metadata["annotations"]["theorem.dev/cluster"], "chosen-worker")
        self.assertNotIn("theorem.dev/cluster", metadata["labels"])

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
        request = spec("probe", deadline_seconds=120, probe={"memory_limit": "512Mi", "action": "oom"})
        manifest = self.manifest(request)
        self.assertEqual(manifest["spec"]["activeDeadlineSeconds"], 120)
        self.assertEqual(pod(manifest)["activeDeadlineSeconds"], 120)
        self.assertEqual(container(manifest)["resources"]["limits"]["memory"], "512Mi")
        self.assertEqual(copy_run.decode_run_plan(container(manifest)["args"][0])["probe"], request["probe"])

    def test_probe_record_keeps_the_checks_without_the_chunk_payload(self):
        versions = {"kind": "versions", "packages": {"postgresql-18": "18.1"}}
        env = {"kind": "probe_env", "whole": True}
        metadata = {"kind": "probe_metadata", "status": 404}
        self.runner.extra_records = [versions, env, metadata, {"kind": "probe_chunk", "data": "YWI="}]
        self.manifest(spec("probe"))
        [record] = [json.loads(data) for _, name, data in self.uploads if name.startswith("copy-run-")]
        self.assertEqual(record["versions"], [versions])
        self.assertEqual(record["probe_env"], [env])
        self.assertEqual(record["probe_metadata"], [metadata])
        self.assertEqual(record["probe_chunk"], [{"kind": "probe_chunk", "length": 2}])

    def test_the_set_in_the_job_carries_no_context_field(self):
        query = quality_set_test.agent(context=quality_set_test.context(), filters={"project": "ACME"})
        queries = quality_set_test.data(query, meta=quality_set_test.header(2))
        expected = {key: query[key] for key in ("id", "text", "filters")}
        for kind in ("seeded", "export"):
            with self.subTest(kind=kind):
                builds = [build(rows=AZURE if kind == "export" else DEV)]
                manifest = self.manifest(spec(kind, builds, set={"issue": "ACME-2", "version": None}),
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

    def test_the_set_in_the_job_keeps_each_filter_the_runner_replays(self):
        # Set v3 on INFRA-4896 holds part (c) queries narrowed by author and by since, as people
        # searched; the Job's set keeps them for the runner, which replays them on the v1 route.
        filters = {"project": "ACME", "author": "sami@theorem.dev", "since": "2026-12-17T08:00:00Z", "status": "done"}
        query = quality_set_test.agent(context=quality_set_test.context(), filters=filters)
        queries = quality_set_test.data(query, meta=quality_set_test.header(2))
        manifest = self.manifest(spec("export", [build(rows=AZURE)], set={"issue": "ACME-2", "version": None}),
                                 client=Dispatch(queries))
        [_, row] = [json.loads(line) for line in gzip.decompress(manifest_set(manifest)).splitlines()]
        self.assertEqual(row["filters"], filters)

    def test_a_query_the_runner_would_refuse_is_refused_before_the_job(self):
        # The Job's runner checks each query as score_set.py does (quality_run.check_search_query);
        # the copy runner checks them first, so a query that would stop the run part way, after the
        # restore and the index build, stops it before any Job starts.
        for filters, reason in (({"until": "2026-12-18T00:00:00Z"}, "unknown filter until"),
                                ({"since": "2026-12-17T08:00Z"}, "the since filter must be an RFC 3339 time")):
            with self.subTest(filters=filters):
                query = quality_set_test.agent(context=quality_set_test.context(), filters=filters)
                queries = quality_set_test.data(query, meta=quality_set_test.header(2))
                self.refused(spec("export", [build(rows=AZURE)], set={"issue": "ACME-2", "version": None}),
                             f"query {query['id']}: {reason}", client=Dispatch(queries))

    def test_a_search_at_a_cut_is_refused_on_a_copy_of_the_export_before_the_job(self):
        # The server builds the keyword table's history from the event log (textversions), which no
        # export carries, so a copy answers a search at a cut 409 or from an empty history. A seeded
        # database holds the events its seed wrote, so a seeded run keeps the query.
        query = quality_set_test.agent(context=quality_set_test.context(), filters={"as_of": "2026-12-17T08:00:00Z"})
        queries = quality_set_test.data(query, meta=quality_set_test.header(2))
        self.refused(spec("export", [build(rows=AZURE)], set={"issue": "ACME-2", "version": None}),
                     f"query {query['id']}: a search at a cut (as_of)", client=Dispatch(queries))
        manifest = self.manifest(spec("seeded", [build(rows=DEV)], set={"issue": "ACME-2", "version": None}),
                                 client=Dispatch(queries))
        [_, row] = [json.loads(line) for line in gzip.decompress(manifest_set(manifest)).splitlines()]
        self.assertEqual(row["filters"], {"as_of": "2026-12-17T08:00:00Z"})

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

    def test_script_files_reach_only_the_named_script_and_the_record_keeps_metadata(self):
        data = random.Random(42).randbytes(262_144)
        query_file = self.directory / "queries.txt"
        query_file.write_bytes(data)
        empty = self.directory / "empty.txt"
        empty.touch()
        variable = "DISPATCH_SEARCH_QUERIES"
        path = "measure.py"
        manifest = self.manifest(spec(builds=[build(scripts=[
            {"path": path, "files": {variable: str(query_file), "EMPTY": str(empty)}},
            {"path": path},
        ])]))
        command = container(manifest)
        plan = copy_run.decode_run_plan(command["args"][0])
        environment = {row["name"]: row["value"] for row in command["env"]}
        self.assertEqual(len(environment), 5)
        self.assertTrue(all(len(value) <= 100_000 for value in environment.values()))
        self.assertNotIn(str(query_file), json.dumps(plan))

        tree = self.directory / "tree"
        tree.mkdir()
        (tree / path).write_text(
            'import os\nfrom pathlib import Path\n'
            'out = Path(os.environ["TMPDIR"]) / "build-1"\n'
            'assert not any(k.startswith("DISPATCH_EVAL_FILE_") for k in os.environ)\n'
            f'if "{variable}" in os.environ:\n'
            f'    queries = Path(os.environ["{variable}"])\n'
            f'    assert queries == out / "files" / "{variable}"\n'
            '    assert (queries.stat().st_mode & 0o777) == 0o600\n'
            '    assert Path(os.environ["EMPTY"]).read_bytes() == b""\n'
            '    data = queries.read_bytes()\n'
            '    (out / "read-back").write_bytes(data)\n'
            '    print(len(data))\n'
            'else:\n'
            '    assert "EMPTY" not in os.environ\n'
            '    assert not (out / "files").exists()\n'
            '    print("no file variables")\n', encoding="utf-8")
        frames = io.StringIO()
        writer = copy_frames.FrameWriter(frames)
        run = job.CopyJob(plan, writer, self.directory, tool_tree=tree)
        self.addCleanup(run.close)
        run.database = job.local_database(job.PG_PORT, "dispatch_seed")
        build_dir = run.work / "build-1"
        build_dir.mkdir()
        [plan_build] = plan["builds"]
        with patch.dict(os.environ, environment):
            for script in plan_build["scripts"]:
                run.run_script(script, plan_build, build_dir, tree, tree / "dispatch", "http://127.0.0.1:12345")
        self.assertEqual((build_dir / "read-back").read_bytes(), data)
        writer.end()
        records = copy_frames.read_frames(frames.getvalue().splitlines())
        self.assertEqual([(row["exit_status"], row["output"]) for row in records],
                         [(0, "262144\n"), (0, "no file variables\n")])

        [raw] = [value for _, name, value in self.uploads if name.startswith("copy-run-")]
        record = json.loads(raw)
        metadata = {"build": "local", "script": path}
        self.assertEqual(record["script_files"], [
            metadata | {"variable": variable, "size": len(data), "sha256": hashlib.sha256(data).hexdigest()},
            metadata | {"variable": "EMPTY", "size": 0, "sha256": hashlib.sha256(b"").hexdigest()},
        ])
        self.assertEqual({row["name"]: row["value"] for row in container(record["manifest"])["env"]},
                         {name: "sha256:" + hashlib.sha256(value.encode()).hexdigest()
                          for name, value in environment.items()})
        for value in environment.values():
            self.assertNotIn(value.encode(), raw)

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
        self.assertEqual([cmd[0] for cmd in self.runner.kube], ["create", "create", "get", "get", "logs", "delete"])

    def test_job_and_raw_log_survive_in_output_but_job_is_deleted_on_frame_failure(self):
        self.runner.frames = ["2026-01-01T00:00:00Z not a valid frame\n"]
        self.assertEqual(self.invoke(spec()), 1)
        self.assertIn("Job: example-copy-run-abcde", self.out)
        raw_log = next(line.removeprefix("Raw log: ") for line in self.out if line.startswith("Raw log:"))
        self.assertTrue(Path(raw_log).is_file())
        self.assertEqual(self.runner.kube[-1], ["delete", "job", "example-copy-run-abcde", "--ignore-not-found"])

    def test_a_framed_job_error_fails_even_with_end(self):
        self.runner.frames = self.runner.frame_log(
            {"kind": "start"},
            {"kind": "server_failure", "build": "example", "step": "boot",
             "exit_status": 17, "log_lines": 4, "log_tail": ["not for the refusal"]},
            {"kind": "error", "step": "boot", "message": "Build exited before it started"},
            {"kind": "error", "step": "cleanup", "message": "Cleanup failed"},
        )
        self.assertEqual(self.invoke(spec("probe")), 1)
        self.assertIn("reported an error", self.error)
        self.assertIn("boot: Build exited before it started", self.error)
        self.assertIn("cleanup: Cleanup failed", self.error)
        self.assertIn("example at boot: exit status 17, 4 log lines", self.error)
        self.assertNotIn("not for the refusal", self.error)
        self.assertEqual(self.runner.kube[-1][0], "delete")
        log = next(entry.removeprefix("Raw log: ") for entry in self.out if entry.startswith("Raw log: "))
        self.assertIn(log, self.error)
        verified = []
        self.assertEqual(copy_run.main(["check-log", "--log", log], out=verified.append), 0)
        self.assertEqual(verified, ["Verified 4 records", "start: 1", "server_failure: 1", "error: 2",
                                    "error at boot: Build exited before it started",
                                    "error at cleanup: Cleanup failed"])

    def test_server_dry_run_refusal_starts_no_job(self):
        self.runner.dry_run_status = 1
        self.assertEqual(self.invoke(spec()), 1)
        self.assertEqual(self.runner.kube, [["create", "--dry-run=server", "-f", "-"]])

    def test_main_reports_only_the_last_nonempty_kubectl_stderr_line(self):
        message = "copy_run: kubectl failed (exit 1)"
        for stderr, suffix in (
            ("first line\n  Unable to connect to the server: EOF \n \n", ": Unable to connect to the server: EOF"),
            ("x" * 310, ": " + "x" * 300),
            (None, ""),
            (" \n\t", ""),
            (b"not a string", ""),
        ):
            with self.subTest(stderr=stderr):
                error = subprocess.CalledProcessError(1, ["kubectl"], stderr=stderr)
                with patch.object(copy_run, "run_command", side_effect=error):
                    self.assertEqual(self.invoke(spec()), 1)
                self.assertEqual(self.error, message + suffix + "\n")

    def test_a_workload_on_another_worker_is_refused_and_deleted_on_the_manager(self):
        self.runner.placed_cluster = "wrong-worker"
        self.assertEqual(self.invoke(spec()), 1)
        self.assertIn("was placed on wrong-worker, not the profile's worker example-worker", self.error)
        self.assertEqual(self.runner.kube[2:], [
            ["get", WORKLOADS, "-l", f"kueue.x-k8s.io/job-uid={JOB_UID}", "-o", "json"],
            ["delete", "job", "example-copy-run-abcde", "--ignore-not-found"],
        ])

    def test_a_workload_on_a_worker_other_than_this_pods_is_refused_and_deleted(self):
        self.runner.local_cluster = "another-worker"
        self.assertEqual(self.invoke(spec()), 1)
        self.assertIn("was placed on example-worker, not this pod's worker another-worker", self.error)
        self.assertEqual(len(self.runner.metadata_reads), 1)
        self.assertEqual([entry[:2] for entry in self.runner.kube[2:]], [["get", WORKLOADS], ["delete", "job"]])

    def test_a_failed_or_empty_worker_metadata_read_refuses_the_run(self):
        for status, reason in ((22, "could not read this pod's worker name"), (0, "returned an empty worker name")):
            with self.subTest(status=status):
                self.runner = Runner(self.kubeconfig)
                self.runner.metadata_status = status
                self.runner.local_cluster = ""
                self.assertEqual(self.invoke(spec()), 1)
                self.assertIn(reason, self.error)
                self.assertEqual(len(self.runner.metadata_reads), 1)
                self.assertEqual([entry[:2] for entry in self.runner.kube[2:]],
                                 [["get", WORKLOADS], ["delete", "job"]])

    def test_waits_for_placement_then_reads_logs_on_the_worker(self):
        self.runner.empty_pod_lists = 1
        self.runner.workload_lists = [[], [{"status": {}}]]
        self.runner.job_conditions = [{"type": "Suspended", "status": "True"}]
        healthz = {"kind": "healthz", "build": "local", "commit": HEAD, "status": 200,
                   "answered_commit": HEAD, "schema_version": 27}
        self.runner.extra_records = [healthz]
        sleep = Mock()
        with patch.object(copy_frames, "follow", partial(copy_frames.follow, sleep=sleep)):
            self.assertEqual(self.invoke(spec()), 0, self.error)
        self.assertEqual(sleep.call_count, 3)
        self.assertEqual(len(self.runner.metadata_reads), 1)
        self.assertEqual([entry[:2] for entry in self.runner.kube[2:-1]], [
            ["get", WORKLOADS], ["get", "job"],
            ["get", WORKLOADS], ["get", "job"],
            ["get", WORKLOADS], ["get", "pods"], ["get", "job"],
            ["get", WORKLOADS], ["get", "pods"], ["logs", "-f"],
        ])
        self.assertEqual(self.runner.kube[-1][:2], ["delete", "job"])
        self.assertEqual([line for line in self.out if line.startswith("Worker:")],
                         ["Worker: example-worker (Workload example-workload)"])
        [record] = [json.loads(data) for _, name, data in self.uploads if name.startswith("copy-run-")]
        self.assertEqual(record["placement"], {"workload": "example-workload", "cluster": "example-worker"})
        self.assertEqual(record["builds"]["local"]["healthz"], [healthz])

    def test_retries_two_failed_manager_workload_reads_then_finishes(self):
        self.runner.manager_reads[WORKLOADS] = [
            subprocess.CalledProcessError(1, ["kubectl"], stderr="Unable to connect to the server: EOF")
            for _ in range(2)
        ]
        sleep = Mock()
        with patch.object(copy_run, "run_job", partial(copy_run.run_job, sleep=sleep)):
            self.assertEqual(self.invoke(spec()), 0, self.error)
        self.assertEqual(sleep.call_args_list, [call(2), call(4)])
        self.assertEqual([entry[:2] for entry in self.runner.kube[2:]],
                         [["get", WORKLOADS]] * 3 + [["get", "pods"], ["logs", "-f"], ["delete", "job"]])

    def test_a_successful_manager_read_resets_the_retry_count_after_timeouts(self):
        def timeouts():
            return [subprocess.TimeoutExpired(["kubectl"], 65) for _ in range(5)]

        self.runner.manager_reads[WORKLOADS] = timeouts() + ['{"items": []}'] + timeouts()
        sleep = Mock()
        with (patch.object(copy_run, "run_job", partial(copy_run.run_job, sleep=sleep)),
              patch.object(copy_frames, "follow", partial(copy_frames.follow, sleep=Mock()))):
            self.assertEqual(self.invoke(spec()), 0, self.error)
        self.assertEqual(sleep.call_args_list, [call(2), call(4), call(8), call(16), call(32)] * 2)

    def test_six_failed_manager_job_reads_refuse_the_run_and_delete_the_job(self):
        eof = "Unable to connect to the server: EOF"
        for last_failure, expected in (
            (subprocess.CalledProcessError(1, ["kubectl"], stderr=eof + "\n\n"), eof),
            (subprocess.CalledProcessError(1, ["kubectl"]), "none"),
            (subprocess.TimeoutExpired(["kubectl"], 65, stderr=b"timed out\n"), "timed out"),
        ):
            with self.subTest(last_failure=last_failure):
                self.runner = Runner(self.kubeconfig)
                self.runner.workload_lists = [[]]
                self.runner.manager_reads["job"] = [
                    subprocess.CalledProcessError(1, ["kubectl"], stderr="earlier error")
                    for _ in range(5)
                ] + [last_failure]
                sleep = Mock()
                with self.assertRaises(copy_run.Refused) as refusal:
                    copy_run.run_job(self.profile, {}, self.runner, manager_kubeconfig=str(self.kubeconfig),
                                     out=Mock(), sleep=sleep)
                self.assertEqual(str(refusal.exception),
                                 f"could not read the conditions for Job example-copy-run-abcde "
                                 f"after 6 failed reads: {expected}")
                self.assertEqual(sleep.call_args_list, [call(2), call(4), call(8), call(16), call(32)])
                self.assertEqual([entry[:2] for entry in self.runner.kube[3:-1]], [["get", "job"]] * 6)
                self.assertEqual(self.runner.kube[-1],
                                 ["delete", "job", "example-copy-run-abcde", "--ignore-not-found"])

    def test_a_malformed_manager_response_is_not_retried(self):
        self.runner.manager_reads[WORKLOADS] = ["not JSON"]
        sleep = Mock()
        with self.assertRaises(json.JSONDecodeError):
            copy_run.run_job(self.profile, {}, self.runner, manager_kubeconfig=str(self.kubeconfig),
                             out=Mock(), sleep=sleep)
        sleep.assert_not_called()
        self.assertEqual([entry[:2] for entry in self.runner.kube[2:]], [["get", WORKLOADS], ["delete", "job"]])

    def test_reads_the_failed_jobs_reason_on_the_manager(self):
        self.runner.pod_status = {"phase": "Failed", "reason": "Error"}
        self.runner.job_conditions = [{"type": "Failed", "status": "True", "reason": "DeadlineExceeded"}]
        self.assertEqual(self.invoke(spec()), 1)
        self.assertIn("the Job: DeadlineExceeded", self.error)
        self.assertEqual([entry[:2] for entry in self.runner.kube[-2:]], [["get", "job"], ["delete", "job"]])


class RefusalTest(CommandTest):
    def test_job_creation_requires_manager_kubeconfig_before_kubectl(self):
        self.refused(spec(), "--manager-kubeconfig is required", manager=False)

    def test_job_creation_requires_a_readable_manager_kubeconfig_file_before_kubectl(self):
        for path in (self.directory, self.directory / "missing-kubeconfig"):
            with self.subTest(path=path):
                self.refused(spec(), "--manager-kubeconfig must name a readable file",
                             "--manager-kubeconfig", str(path), manager=False)
        with patch("copy_run.os.access", return_value=False):
            self.refused(spec(), "--manager-kubeconfig must name a readable file")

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

    def test_an_unknown_probe_action_is_refused_before_any_job(self):
        self.refused(spec("probe", probe={"action": "example"}), "probe.action: expected check, oom or deadline")

    def test_a_cache_upstream_with_a_bad_port_is_refused_before_any_job(self):
        for port in ("invalid", "65536"):
            with self.subTest(port=port):
                cache = {"mode": "cache", "upstreams": [f"https://example.invalid:{port}/models"]}
                self.refused(spec(cache=cache), "cache.upstreams: expected an HTTP(S) URL")

    def test_script_file_variable_names_are_checked_before_kubectl(self):
        path = self.directory / "queries.txt"
        path.touch()
        script = "scripts/measure.sh"
        for name, reason in (("lower", "not a valid environment variable name"),
                             ("9NAME", "not a valid environment variable name"),
                             ("NAME-WITH-DASH", "not a valid environment variable name"),
                             ("DISPATCH_PORT", "owned by the Job"),
                             ("NATS_NKEY_SEED", "names a credential"),
                             ("DISPATCH_CHAT_TOKEN_FILE", "names a credential"),
                             ("FUTURE_PASSWORD", "names a credential"),
                             ("PATH", "set by the Job for scripts"),
                             ("DISPATCH_BENCH_DATABASE_URL", "set by the Job for scripts")):
            with self.subTest(name=name):
                request = spec(builds=[build(scripts=[{"path": script, "files": {name: str(path)}}])])
                self.refused(request, reason)
                for text in ("local", script, name):
                    self.assertIn(text, self.error)

    def test_script_files_must_name_readable_regular_files_at_most_262144_bytes(self):
        script = {"path": "scripts/measure.sh"}
        field = "local: scripts/measure.sh.files"
        self.refused(spec(builds=[build(scripts=[script | {"files": []}])]), f"{field}: expected an object")
        large = self.directory / "large.txt"
        large.write_bytes(b"x" * 262_145)
        pipe = self.directory / "pipe"
        os.mkfifo(pipe)
        paths = ((None, "expected a nonempty string"), ("", "expected a nonempty string"),
                 ("bad\0path", "expected a nonempty string"),
                 (self.directory, "expected a readable regular file"),
                 (self.directory / "missing", "expected a readable regular file"),
                 (pipe, "expected a readable regular file"), (large, "file exceeds 262,144 bytes"))
        for path, reason in paths:
            with self.subTest(path=path):
                files = {"QUERIES": str(path) if isinstance(path, Path) else path}
                self.refused(spec(builds=[build(scripts=[script | {"files": files}])]), f"{field}.QUERIES: {reason}")
        with patch("copy_run.os.open", side_effect=PermissionError):
            request = spec(builds=[build(scripts=[script | {"files": {"QUERIES": str(large)}}])])
            self.refused(request, f"{field}.QUERIES: expected a readable regular file")

    def test_the_combined_environment_limit_is_checked_before_kubectl(self):
        random_bytes = random.Random(42)
        file_data = random_bytes.randbytes(262_144)
        path = self.directory / "queries.txt"
        path.write_bytes(file_data)
        file_chars = len(base64.b64encode(gzip.compress(file_data, mtime=0)))
        query_text = base64.b64encode(random_bytes.randbytes(240_000)).decode("ascii")
        query = quality_set_test.agent(text=query_text, context=quality_set_test.context(), **{"class": "exact"})
        query_set = quality_set_test.data(query, meta=quality_set_test.header(2))
        stripped = quality_set_test.json_lines(
            {"meta": {"version": 2}},
            {key: query[key] for key in ("id", "text", "filters")} | {"pool": list(query["pool"])},
        )
        set_chars = len(base64.b64encode(gzip.compress(stripped, mtime=0)))
        for count, use_set in ((3, False), (2, True)):
            with self.subTest(use_set=use_set):
                files = {f"QUERIES{i}": str(path) for i in range(count)}
                query_spec = {"issue": "ACME-2", "version": 2} if use_set else None
                request = spec(builds=[build(scripts=[{"path": "scripts/measure.sh", "files": files}])], set=query_spec)
                total = file_chars * count + (set_chars if use_set else 0)
                self.refused(request, f"Job environment values total {total:,} characters. The limit is 1,000,000.",
                             client=Dispatch(query_set))

    def object_checks(self):
        return [argv for argv in self.runner.git if argv[0] in ("cat-file", "fetch")]

    def test_a_named_script_its_builds_tree_lacks_is_refused_before_any_job(self):
        path = "scripts/search-measure/not-on-main.sh"
        self.runner.missing.add(f"{MAIN}:{path}")
        request = spec(builds=[build("head-script", "head", scripts=[{"path": path}]),
                               build("main-script", "main", scripts=[{"path": path}])])
        self.refused(request, f"{path} is absent from build commit {MAIN}")
        self.assertEqual(self.object_checks(), [["cat-file", "-e", f"{sha}^{{commit}}"] for sha in (HEAD, MAIN)]
                         + [["cat-file", "-e", f"{sha}:{path}"] for sha in (HEAD, MAIN)])

    def test_a_build_commit_the_tree_lacks_is_fetched_once_and_then_its_scripts_are_checked(self):
        path = "scripts/search-measure/run_search.py"
        unscripted = "c" * 40
        self.runner.absent_commits.update((MAIN, unscripted))
        request = spec(builds=[build("main-full", "main", scripts=[{"path": path}]),
                               build("main-keywords", "main", scripts=[{"path": path}]),
                               build("unscripted", unscripted)])
        self.manifest(request)
        held = ["cat-file", "-e", f"{MAIN}^{{commit}}"]
        self.assertEqual(self.object_checks(), [held, ["fetch", "--no-tags", "--quiet", "origin", MAIN], held,
                                                *[["cat-file", "-e", f"{MAIN}:{path}"]] * 2])

    def test_a_build_commit_origin_does_not_give_is_refused_before_any_script_check(self):
        path = "scripts/search-measure/run_search.py"
        self.runner.absent_commits.add(MAIN)
        self.runner.unfetchable.add(MAIN)
        request = spec(builds=[build("head-script", "head", scripts=[{"path": path}]),
                               build("main-script", "main", scripts=[{"path": path}])])
        self.refused(request, f"main-script: build commit {MAIN} is not in the tool tree, and origin did not give it")
        held = ["cat-file", "-e", f"{MAIN}^{{commit}}"]
        self.assertEqual(self.object_checks(), [["cat-file", "-e", f"{HEAD}^{{commit}}"], held,
                                                ["fetch", "--no-tags", "--quiet", "origin", MAIN], held])

    def test_a_script_that_starts_a_server_beside_a_dev_sign_in_build_is_refused(self):
        script = {"path": "scripts/example.sh", "starts_server": True}
        self.refused(spec(builds=[build(scripts=[script])]), "starts a server beside a DISPATCH_DEV_SIGNIN=1 build")

    def test_a_scripts_starts_server_and_snippet_safe_must_be_booleans(self):
        # snippet_safe decides whether a script's output reaches the record on a copy of the export
        # (copy_run_job.run_script), so a string or a number is refused rather than read as truth.
        for field in ("starts_server", "snippet_safe"):
            for value in ("true", 1, None):
                with self.subTest(field=field, value=value):
                    script = {"path": "scripts/example.sh", field: value}
                    self.refused(spec("export", [build(rows=AZURE, scripts=[script])]),
                                 f"local.script.{field}: expected a boolean")

    def test_snippet_safe_reaches_the_plan_and_defaults_to_false(self):
        scripts = [{"path": "scripts/safe.sh", "snippet_safe": True}, {"path": "scripts/plain.sh"}]
        manifest = self.manifest(spec("export", [build(rows=AZURE, scripts=scripts)]))
        plan = copy_run.decode_run_plan(container(manifest)["args"][0])
        self.assertEqual([script["snippet_safe"] for script in plan["builds"][0]["scripts"]], [True, False])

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
        self.assertEqual(self.invoke(spec(), "--estimate", manager=False), 0)
        self.assertEqual(self.runner.kube, [])
        self.assertIn("Items: 1000", self.out[0])
        self.assertIn("Answer: admitted", self.out[0])
        estimate = self.out[:]
        self.manifest(spec())
        self.assertEqual(self.out[:1], estimate)

    def test_estimate_does_not_validate_a_supplied_manager_kubeconfig(self):
        self.assertEqual(self.invoke(spec(), "--estimate", "--manager-kubeconfig",
                                     str(self.directory / "missing-kubeconfig"), manager=False), 0, self.error)
        self.assertFalse(self.runner.kube)

    def test_missing_record_or_rates_issue_is_refused_before_estimate_and_kubernetes(self):
        for field, issues in (("record_issue", ["ACME-404"]), ("rates_issue", ["ACME-2", "ACME-404"])):
            for estimate in (False, True):
                with self.subTest(field=field, estimate=estimate):
                    client = Dispatch()
                    self.assert_run_refused(spec("export", **{field: "ACME-404"}), "ACME-404: no such issue",
                                            client=client, estimate=estimate)
                    self.assertEqual(client.calls, [f"/api/v1/issues/{issue}" for issue in issues])

    def test_a_refused_issue_read_keeps_its_status_and_message(self):
        client = Dispatch()
        with patch.object(client, "get", side_effect=DispatchRefused(403, "forbidden")):
            self.assert_run_refused(spec(), "403: forbidden", client=client)

    def test_export_estimate_reads_production_coverage_and_the_record(self):
        client = Dispatch()
        request = spec("export", [build("main", "main", AZURE, production_model=True)])
        self.assertEqual(self.invoke(request, "--estimate", client=client), 0)
        self.assertIn("Items: 40", self.out[0])
        self.assertIn("Restore seconds: 500", self.out[0])
        self.assertEqual(client.calls, [
            "/api/v1/issues/ACME-2", "/api/v1/issues/ACME-1",
            "/api/v1/search/coverage", "/api/v1/issues/ACME-1/artifacts",
            "/api/v1/issues/ACME-1/artifacts/copy-run-times-json/versions/3",
            "/api/v1/issues/ACME-1/artifacts/embedder-rates-json/versions/3",
        ])
        self.assertFalse(self.runner.kube)

    def test_a_missing_quota_refuses_an_estimate_without_downloading_rates(self):
        client = Dispatch()
        rows = {key: value for key, value in AZURE.items() if key != QUOTA}
        self.refused(spec(builds=[build(rows=rows)], rates_issue="ACME-1"), QUOTA, "--estimate", client=client)
        self.assertEqual(client.calls, [
            "/api/v1/issues/ACME-2", "/api/v1/issues/ACME-1", "/api/v1/issues/ACME-1/artifacts",
            "/api/v1/issues/ACME-1/artifacts/copy-run-times-json/versions/3",
        ])

    def test_tool_commit_must_be_clean_and_advertised_as_a_branch_head(self):
        self.runner.dirty = "?? new-file\n"
        self.refused(spec(), "working copy is dirty")
        self.runner.dirty = ""
        self.runner.heads = f"{MAIN}\trefs/heads/main\n{HEAD}\trefs/tags/example\n"
        self.refused(spec(), f"tool commit {HEAD} is not the head of a branch on origin")

    def test_models_under_test_requires_a_set(self):
        for settings in ({}, {"set": None}):
            with self.subTest(settings=settings):
                self.refused(spec(models_under_test=["none"], **settings), "models_under_test requires a set")

    def test_a_scored_run_requires_a_nonempty_list_of_models_or_none(self):
        missing = "specify --model-under-test at least once. Use --model-under-test none if testing no model."
        without_models = spec(set={"issue": "ACME-2"})
        del without_models["models_under_test"]
        self.refused(without_models, missing)
        for models, reason in (
            (None, "models_under_test: expected an array"),
            ("none", "models_under_test: expected an array"),
            (["none", 1], "models_under_test: expected a string without NUL"),
            ([], missing),
            (["none", "voyage-3"], "do not combine --model-under-test none with a model name"),
            (["unknown-model"], "unknown model name: unknown-model"),
        ):
            with self.subTest(models=models):
                self.refused(without_models | {"models_under_test": models}, reason)

    def test_a_model_in_either_judges_family_is_refused_before_kubernetes(self):
        query = quality_set_test.agent(context=quality_set_test.context())
        queries = quality_set_test.data(query, meta=quality_set_test.header(2))
        for tested, sample, reason in (
            ("claude-sonnet-4", None, "judge claude-opus-5-5 shares the anthropic family with a model under test"),
            ("gpt-6", None, "second judge openai/gpt-6.2-sol shares the openai family with a model under test"),
            ("gemini-embedding-001", "gemini-2.5-pro",
             "second judge gemini-2.5-pro shares the google family with a model under test"),
        ):
            with self.subTest(tested=tested):
                client = Dispatch(queries)
                if sample is not None:
                    pair = f"{query['id']}|issue:ACME-1"
                    row = {"pair": pair, "score": 2, "model": sample}
                    client.files["judge2-sample-v2.jsonl"] = ("judge2-sample-v2-jsonl", json.dumps(row).encode())
                self.refused(spec(set={"issue": "ACME-2"}, models_under_test=[tested]), reason, client=client)

    def test_missing_gateway_settings_are_refused_before_kubernetes(self):
        query = quality_set_test.agent(context=quality_set_test.context())
        client = Dispatch(quality_set_test.data(query, meta=quality_set_test.header(2)))
        with self.subTest(setting="ANTHROPIC_BASE_URL"), patch.dict(os.environ):
            del os.environ["ANTHROPIC_BASE_URL"]
            self.refused(spec(set={"issue": "ACME-2"}),
                         "give an HTTP(S) gateway URL with --gateway-url or ANTHROPIC_BASE_URL", client=client)
        self.gateway_token.unlink()
        with self.subTest(setting="gateway token file"):
            self.refused(spec(set={"issue": "ACME-2"}),
                         f"--gateway-token-file: cannot read bearer file {self.gateway_token}", client=client)

    def test_a_missing_judge_prompt_is_refused_before_kubernetes(self):
        query = quality_set_test.agent(context=quality_set_test.context())
        client = Dispatch(quality_set_test.data(query, meta=quality_set_test.header(2)))
        client.documents.clear()
        self.assert_run_refused(spec(set={"issue": "ACME-2"}), "ACME-2: no judge-prompt.md document", client=client)

    def test_gate_and_dry_run_refuse_invalid_step_names_before_kubernetes(self):
        client = reference_set()
        builds = [build("main", "main"), build("change"), build("step-one")]
        with patch("copy_run.start_check"):
            for field in ("gate", "dry_run"):
                for step, reason in (("main", "is reserved"), ("change", "is reserved"),
                                     ("has space", "is not filename-safe")):
                    with self.subTest(field=field, step=step):
                        comparison = {"issue": "ACME-9", "aim": ["short"], "steps": {step: "step-one"}}
                        request = spec(builds=builds, set={"issue": REFERENCE_SET_ISSUE}, **{field: comparison})
                        self.refused(request, f"step name {step!r} {reason}", client=client)

    def test_a_gate_run_the_start_check_refuses_creates_no_job(self):
        with patch("copy_run.start_check", side_effect=ScoreRefused("gate refused")) as check:
            self.refused(spec(builds=[build("main", "main"), build("change")],
                              gate={"issue": "ACME-9", "aim": ["short"]},
                              set={"issue": REFERENCE_SET_ISSUE}), "gate refused")
        check.assert_called_once_with("ACME-9", ["short"])

    def test_a_gate_run_on_any_set_but_the_newest_frozen_is_refused(self):
        client = reference_set()
        client.files["set-v3.jsonl.gz"] = ("set-v3-jsonl-gz", quality_set_test.data(
            quality_set_test.agent(context=quality_set_test.context()), meta=quality_set_test.header(3, frozen=False)))
        with patch("copy_run.start_check"):
            for issue, refusal in ((REFERENCE_SET_ISSUE, "version 2"), ("ACME-2", REFERENCE_SET_ISSUE)):
                with self.subTest(issue=issue):
                    self.refused(spec(builds=[build("main", "main"), build("change")],
                                      gate={"issue": "ACME-9", "aim": ["short"]}, set={"issue": issue, "version": 1}),
                                 refusal, client=client)
        self.assertFalse(self.uploads)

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


class SearchItemsRefreshSpecTest(CommandTest):
    def test_rewrite_build_is_last_and_carries_the_default_wait(self):
        request = spec(builds=[build("candidate", "main", rewrites_search_items=True), build("baseline")])
        manifest = self.manifest(request)
        plan = copy_run.decode_run_plan(container(manifest)["args"][0])
        self.assertEqual([row["name"] for row in plan["builds"]], ["baseline", "candidate"])
        self.assertIs(plan["builds"][-1]["rewrites_search_items"], True)
        self.assertEqual(plan["search_items_refresh_timeout_seconds"], 21_600)
        self.assertEqual(plan["search_items_vacuum_timeout_seconds"], 3600)

    def test_the_rewrite_marker_must_be_boolean(self):
        self.refused(spec(builds=[build(rewrites_search_items="true")]), "local.rewrites_search_items: expected a boolean")

    def test_two_rewrite_builds_are_refused_before_submission(self):
        request = spec(builds=[build("a", rewrites_search_items=True), build("b", rewrites_search_items=True)])
        self.refused(request, "at most one build can set rewrites_search_items")

    def test_an_explicit_wait_must_be_a_positive_integer_within_the_job_deadline(self):
        for value in (0, True, 43_201):
            with self.subTest(value=value):
                self.refused(spec(builds=[build(rewrites_search_items=True)],
                                  search_items_refresh_timeout_seconds=value),
                             "search_items_refresh_timeout_seconds: expected an integer from 1 to 43200")

    def test_the_vacuum_bound_must_be_a_positive_integer_within_the_job_deadline(self):
        for value in (0, True, 43_201):
            with self.subTest(value=value):
                self.refused(spec(builds=[build(rewrites_search_items=True)],
                                  search_items_vacuum_timeout_seconds=value),
                             "search_items_vacuum_timeout_seconds: expected an integer from 1 to 43200")

    def test_a_rewrite_after_a_different_embedder_requires_full_reembedding(self):
        builds = [build("first"), build("rewrite", rows=AZURE, rewrites_search_items=True)]
        self.refused(spec(builds=builds), "rewrite: rewrites_search_items after a different embedder requires mark=true")
        request = spec(builds=[builds[0], builds[1] | {"mark": True}], test={"rate_items_per_minute": 200})
        self.assertEqual(self.invoke(request, "--estimate"), 0, self.error)

    def test_estimate_charges_the_configured_wait_and_a_vacuum_allowance(self):
        request = spec(builds=[build(rewrites_search_items=True)], search_items_refresh_timeout_seconds=30_000,
                       search_items_vacuum_timeout_seconds=3000)
        self.assertEqual(self.invoke(request, "--estimate"), 1)
        self.assertIn("Search items refresh wait seconds: 30000", self.out[0])
        self.assertIn("Search items vacuum budget seconds: 3000", self.out[0])
        self.assertIn("Sum seconds: 40200.0", self.out[0])
        self.assertFalse(self.runner.kube)


class MainBuildTest(CommandTest):
    def test_the_comparison_names_main_else_the_build_named_main_at_mains_commit_else_the_first_at_it(self):
        head, main, other = build("head", MAIN), build("main", MAIN), build("other", HEAD)
        for comparison, builds, expected in (({"main": "head", "change": "other"}, [head, main, other], "head"),
                                             (None, [head, main, other], "main"),
                                             (None, [head, other], "head"),
                                             (None, [other], None)):
            with self.subTest(comparison=comparison, builds=[row["name"] for row in builds]):
                self.assertEqual(copy_run.main_build({"gate": None, "dry_run": comparison}, builds, MAIN), expected)

    def test_the_plan_names_the_main_build_the_job_and_the_record_read(self):
        manifest = self.manifest(spec(builds=[build("change", "main"), build("main", "main")]))
        self.assertEqual(copy_run.decode_run_plan(container(manifest)["args"][0])["main_build"], "main")


class ScoringJoinTest(CommandTest):
    def query_set(self):
        query = quality_set_test.agent(context=quality_set_test.context())
        return Dispatch(quality_set_test.data(query, meta=quality_set_test.header(2))), query

    def assert_models(self, argv, models):
        self.assertEqual([argv[i + 1] for i, arg in enumerate(argv) if arg == "--model-under-test"], models)

    def test_saved_runs_rebuilt_from_frames_equal_the_runners_files(self):
        client, query = self.query_set()
        source = self.directory / "set.gz"
        source.write_bytes(client.files["set-v2.jsonl.gz"][1])
        bearer = self.directory / "bearer"
        bearer.write_text("example-token")
        files, frames = {}, []
        for mode in MODES:
            path = self.directory / f"original-{mode}.gz"
            with patch("quality_run._SearchDispatch") as search:
                search.return_value.search.return_value = (0, {"status": 200, "wall_ms": 0}, [hit("issue", "ACME-1")])
                saved = run_set(source, "http://example.invalid", bearer, mode, 0, "local", path, commit=HEAD,
                                set_issue="ACME-1")
            files[mode] = path
            frames.append({"kind": "saved_run", "build": "local", "mode": mode,
                           "lines": [{"saved_run": saved.header}, *saved.lines]})
        self.runner.frames = self.runner.frame_log(*frames)
        self.assertEqual(self.invoke(spec(set={"issue": "ACME-1"}), client=client), 0, self.error)
        [score] = self.runner.scores
        self.assertEqual(score[0], "score")
        self.assertIn("--no-save", score)
        self.assert_models(score, ["none"])
        answers = [(issue, name, content) for issue, name, content in self.uploads if name.startswith("answers-")]
        self.assertEqual(len(answers), len(MODES))
        self.assertEqual({issue for issue, _, _ in answers}, {"ACME-1"})
        for mode, original in files.items():
            data, = [data for _, name, data in answers if name.endswith(f"-{mode}.jsonl.gz")]
            self.assertEqual(gzip.decompress(data), gzip.decompress(original.read_bytes()))
            self.assertNotIn(query["text"].encode(), gzip.decompress(data))

    def test_each_score_call_receives_model_flags_in_spec_order(self):
        client, _ = self.query_set()
        models = ["voyage-3", "gemini-embedding-001"]
        request = spec(builds=[build("main", "main"), build("change")],
                       set={"issue": "ACME-1"}, models_under_test=models)
        self.assertEqual(self.invoke(request, client=client), 0, self.error)
        self.assertEqual([argv[0] for argv in self.runner.scores], ["score", "score"])
        for argv in self.runner.scores:
            self.assert_models(argv, models)

    def test_a_saved_run_missing_a_query_is_refused(self):
        client, query = self.query_set()
        for ids in ([], ["A999"]):
            with self.subTest(ids=ids):
                local = build(commit=HEAD)
                self.runner.frames = self.runner.frame_log(saved_record(local, "full", 2, [query["id"]]),
                                                            saved_record(local, "keywords_only", 2, ids))
                self.assertEqual(self.invoke(spec(set={"issue": "ACME-2"}), client=client), 1)
                self.assertIn("saved run must answer all 1 set queries", self.error)
                self.assertFalse(self.uploads)
                self.assertFalse(self.runner.scores)

    def test_a_rewrite_failure_keeps_only_the_earlier_answers_without_scoring(self):
        client, query = self.query_set()
        baseline = build("baseline", "main")
        rewrite = build("candidate", rewrites_search_items=True)
        for code in ("search-items-vacuum-timeout", "search-items-refresh-timeout"):
            with self.subTest(code=code):
                self.uploads.clear()
                self.runner.frames = self.runner.frame_log(
                    *(saved_record(baseline | {"commit": MAIN}, mode, 2, [query["id"]]) for mode in MODES),
                    {"kind": "cleanup_failure", "step": "job-close", "reason": "timeout"},
                    {"kind": "build_refused", "build": "candidate", "code": code})
                request = spec(builds=[rewrite, baseline], set={"issue": "ACME-2"})
                self.assertEqual(self.invoke(request, client=client), 1, self.error)
                answers = [name for _, name, _ in self.uploads if name.startswith("answers-")]
                self.assertEqual(len(answers), 2)
                self.assertTrue(all("-build-1-" in name for name in answers))
                [record] = [json.loads(data) for _, name, data in self.uploads if name.startswith("copy-run-")]
                self.assertEqual(record["builds"]["candidate"]["build_refused"][0]["code"], code)
                self.assertFalse(self.runner.scores)

    def test_the_seeded_item_file_holds_each_top10_text_and_each_unreturned_pooled_items_owner_key_and_text(self):
        client, query = self.query_set()
        doc = quality_set_test.DOC.split(":")[1]
        self.runner.items = [
            {"item": "issue:ACME-1", "id": "ACME-1", "kind": "issue", "owner": "ACME-1", "text": "seed top"},
            {"item": f"doc:{doc}", "id": doc, "kind": "document", "owner": "ACME-2", "text": "seed pool only"},
        ]
        frames = [saved_record(build(commit=HEAD), mode, 2, [query["id"]], results=[hit("issue", "ACME-1")])
                  for mode in MODES]
        self.runner.frames = self.runner.frame_log(*frames, {"kind": "items", "items": self.runner.items})
        self.assertEqual(self.invoke(spec(set={"issue": "ACME-2"}), client=client), 0, self.error)
        self.assertEqual(self.runner.scoring_items, {row["item"]: row for row in self.runner.items})
        self.assertIn("nDCG@10 0.800", self.out)
        self.assertEqual(len(self.runner.scores), 1)
        self.assertFalse(any(b"seed pool only" in data for _, _, data in self.uploads))

    def test_a_copy_run_writes_no_item_text(self):
        client, query = self.query_set()
        request = spec("export", [build("main", "main", AZURE)], set={"issue": "ACME-2"})
        self.assertEqual(self.invoke(request, client=client), 0, self.error)
        self.assertNotIn("--items", self.runner.scores[0])
        record = json.loads(next(data for _, name, data in self.uploads if name.startswith("copy-run-") and
                                 name != "copy-run-times.json"))
        packed = container(self.runner.manifests[-1])["env"][0]["value"]
        self.assertEqual(container(record["manifest"])["env"][0]["value"],
                         "sha256:" + hashlib.sha256(packed.encode()).hexdigest())
        self.assertNotIn(query["text"], json.dumps(record))
        self.assertNotIn(packed, json.dumps(record))
        self.assertFalse(list(self.directory.rglob("seeded-items.jsonl")))
        self.uploads.clear()
        self.runner.items = [{"text": "not allowed"}]
        self.assertEqual(self.invoke(request, client=client), 1)
        self.assertIn("item text is not allowed", self.error)
        self.assertFalse(self.uploads)

    def test_a_dry_run_in_a_gate_runs_job_is_read_after_the_gate_run_is_recorded(self):
        client = reference_set()
        gate = {"issue": "ACME-9", "aim": ["short"], "main": "base", "steps": {"first": "step-one"}}
        dry_run = {"aim": ["question"], "main": "base", "change": "control"}
        builds = [build("base", "main"), build("change"), build("step-one"), build("control", "main")]
        self.runner.score_status = [(1, "Recorded\nGate verdict: fail\n"), (0, "Recorded\nDry run verdict: pass\n")]
        models = ["voyage-3", "gemini-embedding-001"]
        with patch("copy_run.start_check") as check:
            self.assertEqual(self.invoke(spec(builds=builds, set={"issue": REFERENCE_SET_ISSUE},
                                              gate=gate, dry_run=dry_run, models_under_test=models),
                                         client=client), 1, self.error)
        check.assert_called_once_with("ACME-9", ["short"])
        primary, control = self.runner.scores
        for argv in (primary, control):
            self.assert_models(argv, models)
        self.assertEqual(primary[0], "gate")
        self.assertNotIn("--dry-run", primary)
        self.assertIn("short", primary)
        self.assertEqual(primary[primary.index("--commit") + 1], HEAD)
        self.assertIn("--step", primary)
        self.assertTrue(primary[primary.index("--step") + 1].startswith("first="))
        self.assertEqual(control[-3:], ["--dry-run", "--record-issue", "ACME-2"])
        self.assertIn("question", control)
        self.assertEqual(control[control.index("--issue") + 1], "ACME-9")
        self.assertEqual(control[control.index("--commit") + 1], MAIN)
        self.assertLess(self.out.index("Recorded\nGate verdict: fail"), self.out.index("Recorded\nDry run verdict: pass"))
        self.assertEqual(sum(cmd[0] == "create" and "--dry-run=server" not in cmd for cmd in self.runner.kube), 1)
        self.assertEqual(self.error, "")

    def test_every_scored_run_uploads_the_answers_named_in_its_run_record(self):
        comparison = {"issue": "ACME-9", "aim": ["short"]}
        builds = [build("main", "main"), build("change"), build("other")]
        for field in ("score", "gate", "dry_run"):
            with self.subTest(field=field), patch("copy_run.start_check"):
                self.runner = Runner(self.kubeconfig)
                self.uploads.clear()
                options = {} if field == "score" else {field: comparison}
                request = spec(builds=builds, set={"issue": REFERENCE_SET_ISSUE}, **options)
                self.assertEqual(self.invoke(request, client=reference_set()), 0, self.error)
                if field == "score":
                    self.assertEqual([argv[0] for argv in self.runner.scores], ["score"] * len(builds))
                else:
                    [argv] = self.runner.scores
                    self.assertEqual(argv[0], "gate")
                    self.assertEqual("--dry-run" in argv, field == "dry_run")
                    self.assert_models(argv, ["none"])
                plan = copy_run.decode_run_plan(container(self.runner.manifests[-1])["args"][0])
                uploads = [(issue, name) for issue, name, _ in self.uploads]
                name = f"copy-run-{plan['run_id']}.json"
                [(issue, data)] = [(issue, data) for issue, filename, data in self.uploads if filename == name]
                self.assertEqual(issue, "ACME-2")
                record = json.loads(data)
                expected_uploads = [("ACME-2", name)]
                for index, build_spec in enumerate(builds, 1):
                    answers = {
                        mode: f"answers-{plan['run_id']}-build-{index}-{mode}.jsonl.gz" for mode in MODES
                    }
                    self.assertEqual(record["builds"][build_spec["name"]]["answers"], answers)
                    expected_uploads.extend((REFERENCE_SET_ISSUE, name) for name in answers.values())
                self.assertCountEqual(uploads, expected_uploads)

    def test_a_scorer_error_does_not_start_the_dry_run(self):
        client = reference_set()
        self.runner.score_status = [(1, "no grades found")]
        with patch("copy_run.start_check"):
            status = self.invoke(spec(builds=[build("main", "main"), build("change")],
                                      set={"issue": REFERENCE_SET_ISSUE}, gate={"issue": "ACME-9", "aim": ["short"]},
                                      dry_run={"aim": ["short"]}), client=client)
        self.assertEqual(status, 1)
        self.assertIn("score_set.py gate failed", self.error)
        self.assertEqual(len(self.runner.scores), 1)

    def test_a_copy_run_writes_a_new_restore_time_version_and_a_seeded_run_none(self):
        self.assertEqual(self.invoke(spec("export")), 0, self.error)
        self.assertEqual(self.invoke(spec("export")), 0, self.error)
        self.assertEqual(self.invoke(spec()), 0, self.error)
        rates = [(issue, json.loads(data)) for issue, name, data in self.uploads if name == "copy-run-times.json"]
        self.assertEqual(len(rates), 2)
        for issue, value in rates:
            self.assertEqual(issue, "ACME-1")
            self.assertTrue(value.pop("measured_at").endswith("Z"))
            self.assertEqual(value, {"version": 1, "restore_seconds": 825,
                                     "parts": {"download": 0, "load": 1, "keys": 2, "rewrite": 3, "indexes": 4,
                                               "analyze": 5},
                                     "export_night": "2026-01-01", "job": "example-copy-run-abcde", "tool_commit": HEAD})

    def test_bucket_report_counts_new_generations_except_nightly_export_files(self):
        prefix = self.profile["export_prefix"]

        def obj(name, created, generation="1"):
            return {"name": prefix + name, "generation": generation, "timeCreated": created}

        old = obj("old", "2025-12-31T02:00:00Z")
        normal = obj("2026-01-01/schema_migrations.sql.gz", "2026-01-01T02:00:00Z")
        unexpected = [obj("2026-01-01/issues.sql.gz", "2026-01-01T01:59:59Z"),
                      obj("2026-01-01/other.sql.gz", "2026-01-01T02:08:00Z"),
                      obj("2025-12-30/issues.sql.gz", "2026-01-01T03:01:00Z"),
                      obj("old", "2026-01-01T04:30:00Z", generation="2")]
        self.runner.extra_records = [
            {"kind": "bucket_objects", "phase": "start", "objects": [old]},
            {"kind": "bucket_objects", "phase": "end", "objects": [normal, *unexpected]},
            {"kind": "coverage", "build": "main", "phase": "after", "at": 4, "status": 200},
            {"kind": "coverage_ready", "build": "main", "seconds": 3, "newest_embedded_at": "example"},
            {"kind": "script", "build": "main", "commit": MAIN, "exit_status": 0, "output": "example"},
            {"kind": "resources", "step": "bootstrap", "memory_peak_bytes": 10},
        ]
        self.assertEqual(self.invoke(spec("export", [build("main", "main", AZURE)])), 0, self.error)
        record = json.loads(self.uploads[0][2])
        self.assertEqual(record["bucket"]["unexpected"], unexpected)
        self.assertEqual(record["job"], record["manifest"]["metadata"]["name"])
        self.assertEqual(record["profile"], {"path": str(self.profile_path),
                                            "sha256": hashlib.sha256(self.profile_path.read_bytes()).hexdigest()})
        self.assertEqual(record["builds"]["main"]["coverage"][0]["phase"], "after")
        self.assertEqual(record["builds"]["main"]["coverage_ready"][0]["seconds"], 3)
        self.assertEqual(record["builds"]["main"]["script"][0]["output"], "example")
        self.assertEqual(record["resources"][0]["memory_peak_bytes"], 10)


class KeywordAgreementTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.record = self.directory / "record.json"
        self.saved = self.directory / "production.jsonl.gz"
        self.reads = json.loads((FIXTURES / "read-api-times/items.json").read_text(encoding="utf-8"))
        self.client = Mock(get=Mock(side_effect=self.reads.__getitem__))

    def compare(self, copies, production, *, started_at, deleted=()):
        self.record.write_text(json.dumps({"source": "export", "export_night": "2026-11-30", "restore": deleted,
                                           "keyword_control": {"set_version": 2, "queries": copies}}))
        write_saved_run(self.saved, {"mode": "keywords_only", "set_version": 2, "started_at": started_at}, production)
        out = []
        status = copy_run.main(["keyword-agreement", "--record", str(self.record), "--production-run", str(self.saved)],
                               client=self.client, out=out.append)
        self.assertEqual(status, 0)
        return out

    def test_compares_sets_after_the_earlier_export_and_ignores_deleted_rows(self):
        ask = "00000000-0000-4000-8000-000000000003"
        doc = "00000000-0000-4000-8000-000000000001"
        comment = "00000000-0000-4000-8000-000000000002"
        self.reads["/api/v1/issues/ACME-4"] = {"created_at": "2026-11-30T02:00:00Z"}
        stable = [hit("ask", ask), hit("issue", "ACME-4", 2)]
        copies = [{"id": "A001", "answered": True, "results": stable},
                  {"id": "A002", "answered": False, "results": []}]
        production = [{"id": "A001", "requests": [{"status": 200}], "results": [
            stable[1] | {"rank": 1}, stable[0] | {"rank": 2}, hit("issue", "ACME-1", 3),
            hit("document", doc, 4), hit("comment", comment, 5), hit("issue", "ACME-8", 6)]},
            {"id": "A002", "requests": [{"status": 503}], "results": []}]
        result = self.compare(copies, production, started_at="2026-12-01T00:00:00Z",
                              deleted=[{"kind": "deleted", "table": "issues", "row_key": {"key": "ACME-8"}}])
        self.assertEqual(result, ["Keyword agreement: 1/2 (50.0%)",
                                  "Left out: 1 deleted and 3 created or changed hits (cutoff 2026-11-30T02:00:00+00:00)",
                                  "Queries without both answers: 1; items without readable times: 0"])
        self.assertEqual(self.client.get.call_count, 5)

    def test_excludes_an_ask_answered_after_production_started(self):
        ask = "00000000-0000-4000-8000-000000000003"
        copies = [{"id": "A001", "answered": True, "results": []}]
        production = [{"id": "A001", "requests": [{"status": 200}], "results": [hit("ask", ask)]}]
        result = self.compare(copies, production, started_at="2026-11-20T23:40:00Z")
        self.assertIn("Keyword agreement: 1/1 (100.0%)", result)
        self.assertIn("1 created or changed hits (cutoff 2026-11-20T23:40:00+00:00)", result[1])


if __name__ == "__main__":
    unittest.main()
