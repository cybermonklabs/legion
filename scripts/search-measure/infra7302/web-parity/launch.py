#!/usr/bin/env python3
"""Seal source objects and invoke the deployment's existing --sh/input route."""

import argparse
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import sys
import tarfile
import time

from proof import CommandFailure, Recorder, RESOURCE_PROFILE, dump, expected_install_sha256, purpose, relative_path, resource_profile, resource_sha256, sha256

HERE = Path(__file__).resolve().parent
PREFIX = "scripts/search-measure/infra7302/web-parity"
HARNESS = ("README.md", "job.sh", "launch.py", "local_checks.py", "proof.py")
PINS = (".bazelversion", ".bun-version", ".bazelrc", "MODULE.bazel", "MODULE.bazel.lock", "bun.lock",
        ".github/ci-tools.yaml", ".github/scripts/ci-tools.sh", ".github/workflows/ci.yaml",
        ".github/actions/setup-bazel/action.yml", ".github/actions/setup-bazel/home-rc.sh",
        ".github/actions/setup-bazel/host-go.sh", ".github/actions/setup-bazel/go-version.sh",
        ".github/actions/setup-bazel/sandbox-rc.sh", ".github/actions/setup-bazel/sandbox.bazelrc",
        ".github/actions/setup-bazel/downloader.cfg", ".github/actions/setup-bazel/remote-cache.sh",
        "bazel/bun/defs.bzl", "bazel/bun/build.sh", "bazel/tools/bun-checkout.sh",
        "bazel/stage-change-base.py", "bazel/change-base.sh", "bazel/change-base-archive.sh",
        "packages/dispatch/BUILD.bazel", "packages/dispatch/web-dist.bzl",
        "packages/dispatch/web/vite.config.ts", "packages/envoy/image_targets.bzl",
        "patches/vite@5.4.21.patch", "go.work")
BOOTSTRAP = (".github/ci-images.yaml", ".bun-version", "go.work", ".bazelversion")
MEMBERS = set(HARNESS) | {"seal.json", "checksums.json", "SHA256SUMS", "source.pack", "candidate.commit",
                          "candidate.tree", "candidate.ls-tree", "base.commit", "base.tree", "base.ls-tree"}


def commit_id(value):
    if not re.fullmatch(r"[0-9a-f]{40}", value):
        raise ValueError(f"expected a full lower-case Git commit/tree ID: {value!r}")
    return value


def digest(value):
    if not re.fullmatch(r"[0-9a-f]{64}", value):
        raise ValueError("expected a lower-case SHA-256")
    return value


def input_pin(value):
    match = re.fullmatch(r"([A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*)#([1-9][0-9]{0,18})@([0-9a-f]{64})", value)
    if not match or any(part in (".", "..") for part in match[1].split("/")):
        raise ValueError("input pin must be object#generation@sha256 without dot segments")
    return match.groups()


def git(repo, *args):
    env = {key: value for key, value in os.environ.items() if not key.startswith("GIT_")}
    env.update(GIT_NO_REPLACE_OBJECTS="1", GIT_NO_LAZY_FETCH="1", GIT_TERMINAL_PROMPT="0")
    return subprocess.check_output(["git", "-C", os.fspath(repo), *args], env=env)


def optional_blob(repo, revision, path):
    entry = git(repo, "ls-tree", revision, "--", path)
    return git(repo, "show", f"{revision}:{path}") if entry else None


def bootstrap_pins(source, candidate, runner_repo, runner_ref):
    pins = {}
    for path in BOOTSTRAP:
        data = optional_blob(source, candidate, path)
        if data != optional_blob(runner_repo, runner_ref, path):
            raise ValueError(f"runner bootstrap presence/bytes differ from candidate: {path}")
        if path == ".github/ci-images.yaml" and data is not None:
            raise ValueError("this proof requires .github/ci-images.yaml absent from candidate and runner ref")
        pins[path] = hashlib.sha256(data).hexdigest() if data is not None else None
    return pins


def check_runner(runner, expected):
    if sha256(runner) != digest(expected):
        raise ValueError("runner digest differs from the parent's reviewed deployment runner")


def check_payload(payload, binding):
    _, _, expected = input_pin(binding["input"]["pin"])
    if payload.stat().st_size != binding["input"]["bytes"] or sha256(payload) != expected or \
            binding["input"]["readback_sha256"] != expected:
        raise ValueError("input bytes or read-back digest differ from the sealed binding")


def capture_reference(path, artifact_sha256, install_sha256, candidate, tree):
    document = json.loads(path.read_text())
    if len(document) != 1 or document[0].get("kind") != 4 or not \
            document[0].get("path", "").endswith("/packages/dispatch/route_budget_web_dist"):
        raise ValueError("capture reference must be the retained route output tree inventory")
    files = []
    for row in document[0]["files"]:
        size = row["digest"]["bytes"]
        if type(size) is not int or size < 0:
            raise ValueError("capture reference has an invalid byte count")
        files.append({"path": relative_path(row["path"]), "bytes": size, "sha256": digest(row["digest"]["hash"])})
    names = {row["path"] for row in files}
    if len(names) != len(files) or ".vite/manifest.json" not in names or \
            not any(name.endswith(".js") for name in names) or not any(name.endswith(".map") for name in names):
        raise ValueError("capture reference lacks unique manifest/JavaScript/map paths")
    return {"candidate": candidate, "tree": tree, "artifact_sha256": digest(artifact_sha256),
            "expected_install_sha256": digest(install_sha256),
            "inventory_sha256": sha256(path), "files": sorted(files, key=lambda row: os.fsencode(row["path"]))}


def prepare(args):
    source, measurement = args.source.resolve(), args.measurement_repo.resolve()
    runner_repo = args.runner_repo.resolve()
    candidate, base, revision, runner_ref = [commit_id(value) for value in
                                           (args.candidate, args.base, args.measurement, args.runner_ref)]
    check_runner(args.runner, args.runner_sha256)
    if (args.base_kind, args.registry_mode) not in (("pull-request", "head"), ("merged-range", "merged-range")):
        raise ValueError("base kind and registry mode do not match the source CI contract")
    for repo, oid in ((source, candidate), (source, base), (measurement, revision), (runner_repo, runner_ref)):
        if git(repo, "cat-file", "-t", oid).strip() != b"commit":
            raise ValueError(f"{oid} is not a locally present commit")
    tree = git(source, "rev-parse", f"{candidate}^{{tree}}").decode().strip()
    if tree != commit_id(args.tree):
        raise ValueError("candidate tree differs from the supplied tree")
    reference = None
    if args.purpose == "capture":
        if not args.capture_inventory or not args.failed_artifact_sha256 or not args.expected_install_sha256:
            raise ValueError("capture preparation requires retained inventory, failed artifact SHA-256 and expected producer install SHA-256")
        reference = capture_reference(args.capture_inventory, args.failed_artifact_sha256,
                                      args.expected_install_sha256, candidate, tree)
    elif args.capture_inventory or args.failed_artifact_sha256 or args.expected_install_sha256:
        raise ValueError("capture reference inputs require --purpose capture")
    pins = {path: hashlib.sha256(git(source, "show", f"{candidate}:{path}")).hexdigest() for path in PINS}
    pins.update(bootstrap_pins(source, candidate, runner_repo, runner_ref))
    if pins["packages/dispatch/web-dist.bzl"] != "965733bc81e5de181c246041fbe503e20e13214b1ad39571f847ab9e000d35f3":
        raise ValueError("sealed image helper differs from the reviewed upstream helper bytes")
    destination = args.destination.resolve()
    destination.mkdir(parents=True, exist_ok=False)
    staged = destination / "members"
    staged.mkdir()
    harness_hashes = {}
    for name in HARNESS:
        data = git(measurement, "show", f"{revision}:{PREFIX}/{name}")
        if data != (HERE / name).read_bytes():
            raise ValueError(f"local harness differs from measurement commit: {name}")
        (staged / name).write_bytes(data)
        harness_hashes[name] = hashlib.sha256(data).hexdigest()
    object_ids = {candidate, base, tree}
    for label, oid in (("candidate", candidate), ("base", base)):
        (staged / f"{label}.commit").write_bytes(git(source, "cat-file", "commit", oid))
        root_tree = git(source, "rev-parse", f"{oid}^{{tree}}").decode().strip()
        object_ids.add(root_tree)
        (staged / f"{label}.tree").write_bytes(git(source, "cat-file", "tree", root_tree))
        listing = git(source, "ls-tree", "-r", "-t", "-z", "--full-tree", oid)
        (staged / f"{label}.ls-tree").write_bytes(listing)
        for entry in listing.removesuffix(b"\0").split(b"\0"):
            header, _ = entry.split(b"\t", 1)
            mode, kind, object_id = header.split()
            if kind not in (b"tree", b"blob") or mode == b"160000":
                raise ValueError("source export contains a submodule or an unsupported Git entry")
            object_ids.add(object_id.decode())
    object_list = destination / "source-object-ids.txt"
    object_list.write_text("".join(oid + "\n" for oid in sorted(object_ids)))
    argv = ["git", "-C", str(source), "pack-objects", "--stdout", "--window=0", "--threads=1", "--compression=1"]
    start = time.time_ns()
    with object_list.open("rb") as stdin, (staged / "source.pack").open("wb") as stdout, \
            (destination / "pack.stderr").open("wb") as stderr:
        result = subprocess.run(argv, stdin=stdin, stdout=stdout, stderr=stderr, check=False,
                                env={**os.environ, "GIT_NO_LAZY_FETCH": "1", "GIT_NO_REPLACE_OBJECTS": "1"})
    dump(destination / "pack-command.json", {"argv": argv, "stdin": str(object_list), "raw_exit": result.returncode,
                                            "start_ns": start, "end_ns": time.time_ns()})
    if result.returncode:
        raise CommandFailure("source-object-pack", result.returncode)
    seal = {"schema": 1, "purpose": args.purpose, "candidate": candidate, "tree": tree, "base": base,
            "base_tree": git(source, "rev-parse", f"{base}^{{tree}}").decode().strip(),
            "base_kind": args.base_kind, "registry_mode": args.registry_mode, "expected_userns_exit": args.expected_userns_exit,
            "measurement": revision, "runner_ref": runner_ref, "runner_sha256": args.runner_sha256,
            "resources": RESOURCE_PROFILE,
            "source_pins": pins, "harness_sha256": harness_hashes,
            "source_pack_sha256": sha256(staged / "source.pack"),
            "source_export": {"kind": "git-object-pack", "commits_are_shallow_boundaries": sorted({candidate, base}),
                              "objects": len(object_ids), "pack_argv": argv,
                              "object_list_sha256": sha256(object_list)}}
    if reference is not None:
        seal["capture_reference"] = reference
    dump(staged / "seal.json", seal)
    dump(staged / "checksums.json", {path.name: sha256(path) for path in sorted(staged.iterdir())})
    (staged / "SHA256SUMS").write_text("".join(f"{sha256(path)}  {path.name}\n" for path in sorted(staged.iterdir())))
    payload = destination / "input.tar.gz"
    with payload.open("wb") as raw:
        with gzip.GzipFile(fileobj=raw, mode="wb", mtime=0, filename="") as compressed:
            with tarfile.open(fileobj=compressed, mode="w", format=tarfile.GNU_FORMAT) as archive:
                for path in sorted(staged.iterdir()):
                    entry = tarfile.TarInfo(path.name)
                    entry.size, entry.mode, entry.mtime = path.stat().st_size, 0o644, 0
                    with path.open("rb") as data:
                        archive.addfile(entry, data)
    dump(destination / "prepared.json", {**seal, "payload": str(payload), "bytes": payload.stat().st_size,
                                        "sha256": sha256(payload)})
    print(destination / "prepared.json")


def stage(args):
    prepared = json.loads(args.prepared.read_text())
    resource_profile(prepared)
    purpose(prepared)
    expected_install_sha256(prepared)
    payload = Path(prepared["payload"])
    if payload.stat().st_size != prepared["bytes"] or sha256(payload) != prepared["sha256"]:
        raise ValueError("prepared input bytes changed")
    uri = args.uri
    match = re.fullmatch(r"gs://([a-z0-9][a-z0-9._-]*)/in/([A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*)", uri)
    if not match or any(part in (".", "..") for part in match[2].split("/")):
        raise ValueError("supply an input URI gs://BUCKET/in/OBJECT with no dot segments")
    out = args.prepared.parent
    recorder = Recorder(out / "staging")
    recorder.run("upload", ["gcloud", "storage", "cp", "--if-generation-match=0", payload, uri])
    recorder.run("describe", ["gcloud", "storage", "objects", "describe", uri, "--format=json"])
    metadata = json.loads(recorder.output("describe"))
    generation = str(metadata.get("generation", ""))
    if not re.fullmatch(r"[1-9][0-9]{0,18}", generation) or int(metadata.get("size", -1)) != prepared["bytes"]:
        raise ValueError("stored generation or size differs from prepared input")
    recorder.run("readback", ["gcloud", "storage", "cp", f"{uri}#{generation}", out / "readback.tar.gz"])
    if sha256(out / "readback.tar.gz") != prepared["sha256"]:
        raise ValueError("stored input read-back SHA-256 differs")
    binding = {**prepared, "input": {"uri": uri, "generation": generation, "bytes": prepared["bytes"],
                                    "readback_sha256": prepared["sha256"],
                                    "pin": f"{match[2]}#{generation}@{prepared['sha256']}"}}
    dump(out / "binding.json", binding)
    print(out / "binding.json")


def command_body(binding):
    selected = purpose(binding)
    expected_install_sha256(binding)
    bootstrap = "/work/tmp/web-parity-bootstrap"
    command = ["python3", f"{bootstrap}/launch.py", "materialize", "--input", '"$RT_INPUTS/parity"',
               "--staged", bootstrap, "--root", "/work/tmp/web-parity", "--candidate", binding["candidate"],
               "--tree", binding["tree"], "--measurement", binding["measurement"], "--runner-ref", binding["runner_ref"],
               "--runner-sha256", binding["runner_sha256"], "--input-pin", binding["input"]["pin"],
               "--input-bytes", str(binding["input"]["bytes"]), "--resources-sha256", resource_sha256(binding),
               "--purpose", selected]
    materialize_command = " ".join(value if value == '\"$RT_INPUTS/parity\"' else shlex.quote(value) for value in command)
    return (f'mkdir {bootstrap} && tar -xzf "$RT_INPUTS/parity" -C {bootstrap} '
            f'&& (cd {bootstrap} && sha256sum --strict -c SHA256SUMS) '
            f'&& PYTHONDONTWRITEBYTECODE=1 {materialize_command} '
            f'&& bash {bootstrap}/job.sh {bootstrap} /work/tmp/web-parity/source {selected}')


def workload_kind(binding):
    return {"capture": "dispatch-web-output-capture", "parity": "dispatch-web-parity"}[purpose(binding)]


def runner_argv(runner, binding, mode, log, expect_secs, runner_class, owner, project, namespace=None):
    resources = resource_profile(binding)["runner"]
    for key in ("candidate", "tree", "measurement", "base", "runner_ref"):
        commit_id(binding[key])
    digest(binding["runner_sha256"])
    input_pin(binding["input"]["pin"])
    if not re.fullmatch(r"[a-z][a-z0-9-]{0,62}", runner_class):
        raise ValueError("runner class must be a valid lowercase deployment class name")
    for value in (owner, project):
        if not re.fullmatch(r"[a-z](?:[a-z0-9_-]{0,61}[a-z0-9])?", value):
            raise ValueError("owner and project must be valid deployment labels")
    if namespace is not None and not re.fullmatch(r"builds(?:-[a-z0-9]+)?", namespace):
        raise ValueError("namespace must be builds or builds-<lowercase alphanumerics>")
    if type(expect_secs) is not int or not 1 <= expect_secs <= resources["deadline_seconds"]:
        raise ValueError("expected duration must be within the unchanged 21600-second deadline")
    return ["bash", str(runner), *(["--dry-run"] if mode == "dry-run" else []),
            "--ref", binding["runner_ref"], "--input", "parity=" + binding["input"]["pin"],
            *(["--namespace", namespace] if namespace else []),
            "--class", runner_class, "--one-shot", "--owner", owner, "--project", project,
            "--kind", workload_kind(binding), "--size-source", "placeholder",
            "--cpu-request", str(resources["cpu_request"]), "--cpus", str(resources["cpu_limit"]),
            "--mem-request", resources["memory_request"], "--mem", resources["memory_limit"],
            "--work-disk", resources["work_disk"], "--deadline", str(resources["deadline_seconds"]),
            "--expect-secs", str(expect_secs), "--artifacts", "/work/out",
            "--title", ("Production web output capture " if purpose(binding) == "capture" else
                        "Bounded production web parity ") + binding["candidate"][:12],
            "--out", str(log), "--sh", command_body(binding)]


def check_rendered_job(path, binding, runner_class):
    resources = resource_profile(binding)
    runner = resources["runner"]
    job = json.loads(path.read_text())
    spec = job["spec"]
    pod = spec["template"]["spec"]
    job_metadata = job.get("metadata", {})
    pod_metadata = spec["template"].get("metadata", {})
    kind = workload_kind(binding)
    if any(metadata.get("labels", {}).get("theorem.dev/kind") != kind or
           "theorem.dev/cpu-qos" in metadata.get("labels", {}) or
           "size.theorem.dev/test" in metadata.get("annotations", {})
           for metadata in (job_metadata, pod_metadata)) or \
            "size.theorem.dev/source" in job_metadata.get("annotations", {}) or \
            pod_metadata.get("annotations", {}).get("size.theorem.dev/source") != "placeholder":
        raise ValueError("rendered Job workload metadata differs from the sealed purpose and placeholder sizing source")
    expected = {
        "requests": {"cpu": str(runner["cpu_request"]), "memory": runner["memory_request"],
                     "ephemeral-storage": runner["ephemeral_storage_request"]},
        "limits": {"cpu": str(runner["cpu_limit"]), "memory": runner["memory_limit"],
                   "ephemeral-storage": runner["ephemeral_storage_limit"]},
    }
    if job.get("apiVersion") != "batch/v1" or job.get("kind") != "Job" or \
            spec.get("backoffLimit") != 0 or spec.get("activeDeadlineSeconds") != runner["deadline_seconds"] or \
            pod.get("activeDeadlineSeconds") != runner["deadline_seconds"] or pod.get("restartPolicy") != "Never" or \
            pod.get("runtimeClassName") or pod.get("initContainers") or \
            pod.get("nodeSelector", {}).get("cloud.google.com/compute-class") != runner_class:
        raise ValueError("rendered Job route, one-shot or deadline differs from sealed resource profile")
    containers = pod.get("containers", [])
    if len(containers) != 1 or containers[0].get("name") != "test" or containers[0].get("resources") != expected:
        raise ValueError("rendered Job container resources differ from sealed resource profile")
    work = [volume for volume in pod.get("volumes", []) if volume.get("name") == "work"]
    if len(work) != 1 or work[0].get("emptyDir") != {"sizeLimit": runner["work_disk"]}:
        raise ValueError("rendered Job work disk differs from sealed resource profile")
    environment = {}
    for row in containers[0].get("env", []):
        name = row["name"]
        if name in environment:
            raise ValueError("rendered Job has duplicate environment names")
        environment[name] = row.get("value")
    expected_environment = {
        "RT_REF": binding["runner_ref"], "RT_CLASS": runner_class, "RT_RUNTIME": "native",
        "RT_GOMAXPROCS": str(runner["cpu_limit"]), "RT_ONE_SHOT": "1",
        "RT_INPUT_SPECS": "parity=" + binding["input"]["pin"], "RT_ARTIFACTS": "/work/out",
        "RT_DEADLINE_MINUTES": str(runner["deadline_seconds"] // 60),
        "RT_CMD": command_body(binding).replace("$", "$$"),
    }
    if any(environment.get(name) != value for name, value in expected_environment.items()):
        raise ValueError("rendered Job runner/input/proof resource binding differs")
    return {**expected, "work_disk": runner["work_disk"], "deadline_seconds": runner["deadline_seconds"],
            "bazel": resources["bazel"]}


def invoke(args):
    binding = json.loads(args.binding.read_text())
    resources = resource_profile(binding)
    expected_install_sha256(binding)
    check_payload(Path(binding["payload"]), binding)
    check_runner(args.runner, binding["runner_sha256"])
    out = args.binding.parent
    argv = runner_argv(args.runner, binding, args.mode, args.log.resolve(), args.expect_secs,
                       args.runner_class, args.owner, args.project, args.namespace)
    dry_record = out / "dry-run.record.json"
    if args.mode == "run":
        if not args.forecast or not args.forecast_sha256 or not args.reviewed_job_sha256:
            raise ValueError("run requires the reviewed forecast file/hash and rendered Job hash")
        if sha256(args.forecast) != digest(args.forecast_sha256):
            raise ValueError("forecast bytes differ from reviewed SHA-256")
        previous = json.loads(dry_record.read_text())
        if previous["binding_sha256"] != sha256(args.binding) or previous["expect_secs"] != args.expect_secs or \
                previous["runner_sha256"] != binding["runner_sha256"] or \
                previous["runner_class"] != args.runner_class or previous["namespace"] != args.namespace or \
                previous["owner"] != args.owner or previous["project"] != args.project or \
                previous["job_sha256"] != digest(args.reviewed_job_sha256) or \
                sha256(Path(previous["job"])) != args.reviewed_job_sha256:
            raise ValueError("dry-run/input/runner/duration/rendered-Job binding differs")
        resource_profile(previous)
        rendered = check_rendered_job(Path(previous["job"]), binding, args.runner_class)
        if previous.get("resources") != resources or previous.get("rendered_resources") != rendered:
            raise ValueError("dry-run sealed/effective resource binding differs")
        with (out / "run.started.json").open("x") as handle:
            json.dump({"binding_sha256": sha256(args.binding), "forecast_sha256": args.forecast_sha256,
                       "rendered_job_sha256": args.reviewed_job_sha256, "resources": resources,
                       "rendered_resources": rendered, "argv": argv}, handle, sort_keys=True)
    recorder = Recorder(out / args.mode)
    status = recorder.run("deployment-runner", argv, check=False)
    dump(out / f"{args.mode}.exit.json", {"raw_exit": status, "argv": argv, "binding_sha256": sha256(args.binding)})
    if status == 0 and args.mode == "dry-run":
        job = Path(str(args.log.resolve()).removesuffix(".log") + ".job.json")
        rendered = check_rendered_job(job, binding, args.runner_class)
        dump(dry_record, {"binding_sha256": sha256(args.binding), "runner_sha256": binding["runner_sha256"],
                          "expect_secs": args.expect_secs, "runner_class": args.runner_class,
                          "namespace": args.namespace, "owner": args.owner, "project": args.project,
                          "job": str(job), "job_sha256": sha256(job), "job_evidence": "runner-authored",
                          "manager_admission": {
                              "object_available": False, "response_evidence": "unparsed runner output",
                              "stdout": str(recorder.out / "deployment-runner.stdout"),
                              "stdout_sha256": sha256(recorder.out / "deployment-runner.stdout"),
                              "stderr": str(recorder.out / "deployment-runner.stderr"),
                              "stderr_sha256": sha256(recorder.out / "deployment-runner.stderr")},
                          "resources": resources, "rendered_resources": rendered})
    return status if status >= 0 else 128 - status


def materialize(args):
    args.root.mkdir(parents=True, exist_ok=False)
    output = args.out
    output.mkdir(parents=True, exist_ok=True)
    recorder = Recorder(output / "materialization")
    pin_object, pin_generation, pin_sha = input_pin(args.input_pin)
    if args.input.stat().st_size != args.input_bytes or sha256(args.input) != pin_sha:
        raise ValueError("remote pinned input size/hash differs")
    if git(Path.cwd(), "rev-parse", "HEAD").decode().strip() != args.runner_ref:
        raise ValueError("runner checkout is not the sealed runner ref")
    staged = args.staged
    with tarfile.open(args.input, "r:gz") as archive:
        members = archive.getmembers()
        if len(members) != len(MEMBERS) or {entry.name for entry in members} != MEMBERS or any(not entry.isfile() for entry in members):
            raise ValueError("input archive members differ from the sealed file-only layout")
    recorder.run("input-sha256sums", ["sha256sum", "--strict", "-c", "SHA256SUMS"], cwd=staged)
    checksums = json.loads((staged / "checksums.json").read_text())
    if set(checksums) != MEMBERS - {"checksums.json", "SHA256SUMS"}:
        raise ValueError("input checksum file has missing or extra members")
    for name, expected in checksums.items():
        if sha256(staged / name) != digest(expected):
            raise ValueError(f"input checksum differs: {name}")
    seal = json.loads((staged / "seal.json").read_text())
    resources = resource_profile(seal)
    if resource_sha256(seal) != digest(args.resources_sha256):
        raise ValueError("remote sealed resource profile differs from launcher binding")
    purpose(seal)
    expected_install_sha256(seal)
    for key in ("candidate", "tree", "measurement", "runner_ref", "runner_sha256", "purpose"):
        if seal[key] != getattr(args, key):
            raise ValueError(f"remote source binding differs: {key}")
    for name, expected in seal["harness_sha256"].items():
        if name not in HARNESS or sha256(staged / name) != expected:
            raise ValueError(f"input harness differs from sealed measurement bytes: {name}")
    if set(seal["harness_sha256"]) != set(HARNESS) or sha256(staged / "source.pack") != seal["source_pack_sha256"]:
        raise ValueError("harness membership or source object pack differs")
    source = args.root / "source"
    recorder.run("git-init", ["git", "init", "--quiet", source])
    recorder.run("index-pack", ["git", "-C", source, "index-pack", "--stdin"], stdin=staged / "source.pack")
    (source / ".git/shallow").write_text("".join(oid + "\n" for oid in sorted({seal["candidate"], seal["base"]})))
    recorder.run("checkout", ["git", "-C", source, "-c", "core.autocrlf=false", "checkout", "--quiet", "--detach", seal["candidate"]])
    for label, oid in (("candidate", seal["candidate"]), ("base", seal["base"])):
        tree = git(source, "rev-parse", f"{oid}^{{tree}}").decode().strip()
        if tree != seal["tree" if label == "candidate" else "base_tree"] or \
                git(source, "cat-file", "commit", oid) != (staged / f"{label}.commit").read_bytes() or \
                git(source, "cat-file", "tree", tree) != (staged / f"{label}.tree").read_bytes() or \
                git(source, "ls-tree", "-r", "-t", "-z", "--full-tree", oid) != (staged / f"{label}.ls-tree").read_bytes():
            raise ValueError(f"reconstructed {label} raw commit/tree/listing differs")
    for path, expected in seal["source_pins"].items():
        if expected is None:
            if os.path.lexists(source / path):
                raise ValueError(f"reconstructed source unexpectedly contains: {path}")
        elif sha256(source / path) != expected:
            raise ValueError(f"reconstructed source pin differs: {path}")
    bootstrap_pins(source, args.candidate, Path.cwd(), args.runner_ref)
    recorder.run("clean-source", ["git", "-C", source, "status", "--porcelain", "--untracked-files=all"])
    if recorder.output("clean-source"):
        raise ValueError("reconstructed source checkout is not clean")
    for name in ("seal.json", "checksums.json", "SHA256SUMS", "candidate.commit", "candidate.tree", "candidate.ls-tree",
                 "base.commit", "base.tree", "base.ls-tree"):
        shutil.copyfile(staged / name, output / name)
    dump(output / "runner-input-binding.json", {"candidate": args.candidate, "tree": args.tree,
                                              "measurement": args.measurement, "runner_ref": args.runner_ref,
                                              "runner_sha256": args.runner_sha256, "purpose": args.purpose,
                                              "resources": resources, "resources_sha256": resource_sha256(seal),
                                              "input": {"object": pin_object, "generation": pin_generation,
                                                        "sha256": pin_sha, "actual_bytes": args.input_bytes},
                                              "proof_identity": {key: os.environ.get(key) for key in (
                                                  "PROOF_POD_NAME", "PROOF_POD_UID", "PROOF_JOB_NAME",
                                                  "PROOF_JOB_UID", "PROOF_NAMESPACE", "PROOF_IMAGE")}})
    dump(output / "materialization-result.json", {"exit": 0, "source": str(source), "clean": True})


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    prep = sub.add_parser("prepare")
    for name in ("source", "measurement-repo", "runner-repo", "runner", "destination"):
        prep.add_argument("--" + name, type=Path, required=True)
    for name in ("candidate", "tree", "base", "measurement", "runner-ref", "runner-sha256"):
        prep.add_argument("--" + name, required=True)
    prep.add_argument("--purpose", choices=("parity", "capture"), default="parity")
    prep.add_argument("--capture-inventory", type=Path)
    prep.add_argument("--failed-artifact-sha256")
    prep.add_argument("--expected-install-sha256")
    prep.add_argument("--base-kind", choices=("pull-request", "merged-range"), required=True)
    prep.add_argument("--registry-mode", choices=("head", "merged-range"), required=True)
    prep.add_argument("--expected-userns-exit", type=int, choices=(0, 1), required=True)
    upload = sub.add_parser("stage")
    upload.add_argument("--prepared", type=Path, required=True)
    upload.add_argument("--uri", required=True)
    call = sub.add_parser("invoke")
    call.add_argument("mode", choices=("dry-run", "run"))
    for name in ("runner", "binding", "log"):
        call.add_argument("--" + name, type=Path, required=True)
    for name in ("runner-class", "owner", "project"):
        call.add_argument("--" + name, required=True)
    call.add_argument("--namespace")
    call.add_argument("--expect-secs", type=int, required=True)
    call.add_argument("--forecast", type=Path)
    call.add_argument("--forecast-sha256")
    call.add_argument("--reviewed-job-sha256")
    unpack = sub.add_parser("materialize")
    for name in ("input", "staged", "root"):
        unpack.add_argument("--" + name, type=Path, required=True)
    for name in ("candidate", "tree", "measurement", "runner-ref", "runner-sha256", "input-pin", "resources-sha256"):
        unpack.add_argument("--" + name, required=True)
    unpack.add_argument("--purpose", choices=("parity", "capture"), required=True)
    unpack.add_argument("--input-bytes", type=int, required=True)
    unpack.add_argument("--out", type=Path, default=Path("/work/out"))
    args = parser.parse_args()
    try:
        if args.command == "prepare":
            prepare(args)
        elif args.command == "stage":
            stage(args)
        elif args.command == "invoke":
            return invoke(args)
        else:
            materialize(args)
    except (OSError, ValueError, KeyError, CommandFailure, subprocess.CalledProcessError, tarfile.TarError) as error:
        print(f"web-parity-launch: {error}", file=sys.stderr)
        if args.command == "materialize":
            status = error.status if isinstance(error, CommandFailure) else 1
            dump(args.out / "materialization-failure.json", {"exit": status, "error": str(error)})
        if isinstance(error, CommandFailure):
            return error.status if error.status > 0 else 128 - error.status
        return error.returncode if isinstance(error, subprocess.CalledProcessError) and error.returncode > 0 else 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
