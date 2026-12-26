#!/usr/bin/env python3
"""Compare production web trees and replay one sealed Bun action."""

import argparse
import ast
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import shutil
import stat
import subprocess
import sys
import tempfile
import time

ROUTE = "//packages/dispatch:route_budget_web_dist"
DERIVED = "//packages/dispatch:envoy_image_web_dist"
NOTICE = "//packages/envoy:smoke_web_notice"
TESTS = ["//packages/dispatch:route_budget_test", "//:gazelle_test",
         "//scripts:bun_test_semantic_line_breaks_guides"]
CHUNK = 1024 * 1024
RESOURCE_PROFILE = {
    "runner": {"cpu_request": 5, "cpu_limit": 7, "memory_request": "96Gi", "memory_limit": "96Gi",
               "ephemeral_storage_request": "400Gi", "ephemeral_storage_limit": "400Gi",
               "work_disk": "400Gi", "deadline_seconds": 21600, "one_shot": True},
    "bazel": {"jobs": 7, "local_cpu": 7, "local_memory_mib": 49152,
              "local_test_jobs": 4, "test_timeout": "60,300,900,4200"},
}


def resource_profile(seal):
    profile = seal.get("resources")
    if json.dumps(profile, sort_keys=True, separators=(",", ":")) != \
            json.dumps(RESOURCE_PROFILE, sort_keys=True, separators=(",", ":")):
        raise ValueError("sealed resource profile is missing, malformed or differs from the approved profile")
    return profile


def resource_sha256(seal):
    return hashlib.sha256(json.dumps(resource_profile(seal), sort_keys=True,
                                     separators=(",", ":")).encode("ascii")).hexdigest()


def purpose(seal):
    value = seal.get("purpose")
    if value not in ("parity", "capture"):
        raise ValueError("sealed purpose must be parity or capture")
    return value


def expected_install_sha256(seal):
    if purpose(seal) != "capture":
        return None
    reference = seal.get("capture_reference")
    value = reference.get("expected_install_sha256") if isinstance(reference, dict) else None
    if not isinstance(value, str) or len(value) != 64 or any(char not in "0123456789abcdef" for char in value):
        raise ValueError("capture reference requires the expected producer install SHA-256")
    return value


def dump(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, sort_keys=True, ensure_ascii=True, indent=2) + "\n")


def sha256(path):
    digest = hashlib.sha256()
    with Path(path).open("rb") as handle:
        for block in iter(lambda: handle.read(CHUNK), b""):
            digest.update(block)
    return digest.hexdigest()


def relative_path(value):
    path = PurePosixPath(value)
    if not value or path.is_absolute() or any(part in ("", ".", "..") for part in value.split("/")):
        raise ValueError(f"not a clean execution-root-relative path: {value!r}")
    return value


class CommandFailure(Exception):
    def __init__(self, name, status):
        super().__init__(f"{name} exited {status}")
        self.status = status


class Recorder:
    def __init__(self, out):
        self.out = Path(out)
        self.out.mkdir(parents=True, exist_ok=True)
        self.first_failure = 0

    def run(self, name, argv, cwd=None, env=None, check=True, expected_failure=False, stdin=None):
        argv = [os.fspath(arg) for arg in argv]
        start = time.time_ns()
        with (self.out / f"{name}.stdout").open("wb") as stdout, (self.out / f"{name}.stderr").open("wb") as stderr:
            try:
                with (Path(stdin).open("rb") if stdin is not None else open(os.devnull, "rb")) as input_stream:
                    status = subprocess.run(argv, cwd=cwd, env=env, stdin=input_stream, stdout=stdout,
                                            stderr=stderr, check=False).returncode
            except OSError as error:
                stderr.write((str(error) + "\n").encode())
                status = 127
        row = {"name": name, "argv": argv, "cwd": os.fspath(cwd or Path.cwd()),
               "environment": env, "stdin": os.fspath(stdin) if stdin is not None else None,
               "raw_exit": status, "start_ns": start, "end_ns": time.time_ns(),
               "expected_failure": expected_failure}
        with (self.out / "commands.jsonl").open("a") as handle:
            handle.write(json.dumps(row, sort_keys=True) + "\n")
        if status and not expected_failure and not self.first_failure:
            self.first_failure = status if status > 0 else 128 - status
        if check and status:
            raise CommandFailure(name, status)
        return status

    def output(self, name):
        return (self.out / f"{name}.stdout").read_text().strip()


def inventory(root, output, name):
    root = Path(root)
    if not root.is_dir():
        raise ValueError(f"{name} is not a directory: {root}")
    files, entries = {}, []

    def visit(directory, prefix, ancestors):
        identity = (directory.stat().st_dev, directory.stat().st_ino)
        if identity in ancestors:
            raise ValueError(f"{name} contains a directory cycle at {prefix!r}")
        for item in sorted(os.scandir(directory), key=lambda entry: os.fsencode(entry.name)):
            rel = f"{prefix}/{item.name}" if prefix else item.name
            path = Path(item.path)
            mode = item.stat(follow_symlinks=False).st_mode
            if stat.S_ISLNK(mode):
                entries.append({"path": rel, "kind": "symlink", "target": os.readlink(path)})
                target_mode = path.stat().st_mode
                if stat.S_ISDIR(target_mode):
                    visit(path, rel, ancestors | {identity})
                elif stat.S_ISREG(target_mode):
                    files[rel] = path
                else:
                    entries.append({"path": rel, "kind": "special-target"})
            elif stat.S_ISDIR(mode):
                entries.append({"path": rel, "kind": "directory"})
                visit(path, rel, ancestors | {identity})
            elif stat.S_ISREG(mode):
                files[rel] = path
            else:
                entries.append({"path": rel, "kind": "special"})

    visit(root, "", set())
    rows = []
    for rel in sorted(files, key=os.fsencode):
        path = files[rel]
        before = path.stat()
        digest = sha256(path)
        after = path.stat()
        if (before.st_dev, before.st_ino, before.st_size, before.st_mtime_ns) != (
                after.st_dev, after.st_ino, after.st_size, after.st_mtime_ns):
            raise ValueError(f"{name} changed while hashing {rel!r}")
        rows.append({"path": rel, "bytes": after.st_size, "sha256": digest})
    output.mkdir(parents=True, exist_ok=True)
    for suffix, values in (("manifest", rows), ("entries", entries)):
        path = output / f"{name}.{suffix}.jsonl"
        with path.open("w") as handle:
            for row in values:
                handle.write(json.dumps(row, sort_keys=True, separators=(",", ":"), ensure_ascii=True) + "\n")
        (output / f"{name}.{suffix}.sha256").write_text(sha256(path) + "\n")
    return files, rows, entries


def byte_equal(left, right):
    with Path(left).open("rb") as first, Path(right).open("rb") as second:
        while True:
            a, b = first.read(CHUNK), second.read(CHUNK)
            if a != b:
                raise ValueError(f"bytes differ: {left} != {right}")
            if not a:
                return


def compare_trees(original, derived, route, notice, output):
    output = Path(output)
    trees = [inventory(root, output, name) for root, name in
             ((original, "original"), (derived, "derived"), (route, "route"))]
    (o, _, oe), (d, _, de), (r, rr, re) = trees
    route_only = [row for row in rr if row["path"] not in d]
    with (output / "route-only.jsonl").open("w") as handle:
        for row in route_only:
            handle.write(json.dumps(row, sort_keys=True, separators=(",", ":")) + "\n")
    (output / "route-only.sha256").write_text(sha256(output / "route-only.jsonl") + "\n")
    for name, entries in (("original", oe), ("derived", de), ("route", re)):
        if any(row["kind"].startswith("special") or
               (name == "derived" and row["kind"] == "symlink") for row in entries):
            raise ValueError(f"{name} contains a forbidden non-regular entry; see entries manifest")
    metadata = Path(route) / ".vite"
    if metadata.is_symlink() or not metadata.is_dir() or sorted(p.name for p in metadata.iterdir()) != ["manifest.json"]:
        raise ValueError("route metadata is not exactly .vite/manifest.json")
    if not stat.S_ISREG((metadata / "manifest.json").lstat().st_mode):
        raise ValueError("route metadata manifest is not a regular file")
    if os.path.lexists(Path(derived) / ".vite"):
        raise ValueError("derived tree still contains .vite metadata")
    if set(o) != set(d):
        raise ValueError(f"original/derived paths differ: missing={sorted(set(o) - set(d))!r}, extra={sorted(set(d) - set(o))!r}")
    if set(r) != set(d) | {".vite/manifest.json"}:
        raise ValueError("route/derived paths differ by more than .vite/manifest.json")
    comparisons = 0
    with (output / "byte-comparisons.jsonl").open("w") as handle:
        for rel in sorted(d, key=os.fsencode):
            for name, first, second in (("original-derived", o[rel], d[rel]), ("derived-route", d[rel], r[rel])):
                byte_equal(first, second)
                handle.write(json.dumps({"pair": name, "path": rel, "equal": True}, sort_keys=True) + "\n")
                comparisons += 1
        rel = "THIRD_PARTY_NOTICES.txt"
        if rel not in d:
            raise ValueError("THIRD_PARTY_NOTICES.txt is absent")
        if not stat.S_ISREG(Path(notice).lstat().st_mode):
            raise ValueError("smoke_web_notice output is not a regular file")
        byte_equal(d[rel], notice)
        handle.write(json.dumps({"pair": "derived-smoke-web-notice", "path": rel, "equal": True}) + "\n")
        comparisons += 1
    result = {"equal": True, "regular_files": len(d), "byte_comparisons": comparisons,
              "route_manifest_sha256": sha256(metadata / "manifest.json"),
              "smoke_notice_sha256": sha256(notice),
              "hidden_paths": sorted((p for p in d if any(part.startswith(".") for part in p.split("/"))), key=os.fsencode),
              "map_paths": sorted((p for p in d if p.endswith(".map")), key=os.fsencode),
              "compressed_paths": sorted((p for p in d if p.endswith((".gz", ".br"))), key=os.fsencode)}
    shutil.copyfile(metadata / "manifest.json", output / "route-manifest.json")
    dump(output / "comparison.json", result)
    return result


def helper_command(helper):
    tree = ast.parse(Path(helper).read_text(), filename=os.fspath(helper))
    calls = [node for node in ast.walk(tree) if isinstance(node, ast.Call) and
             isinstance(node.func, ast.Attribute) and node.func.attr == "run_shell"]
    if len(calls) != 1:
        raise ValueError("helper must contain exactly one run_shell action")
    keywords = {item.arg: item.value for item in calls[0].keywords}
    command = ast.literal_eval(keywords["command"])
    if not isinstance(command, str) or ast.literal_eval(keywords["env"]) != {"PATH": "/usr/bin:/bin"}:
        raise ValueError("helper shell/environment shape differs")
    return command


def helper_fixtures(helper, output):
    output = Path(output)
    output.mkdir(parents=True, exist_ok=False)
    command = helper_command(helper)
    (output / "actual-helper-command.sh").write_text(command)
    recorder = Recorder(output)
    result = {}
    for case in ("valid", "missing", "extra-hidden"):
        root, dest = output / case / "input", output / case / "output"
        for name, data in {".hidden": b"hidden\n", "assets/a.js": b"asset\n",
                           "assets/a.js.gz": b"compressed\x00", "source-maps/a.js.map": b"map\n",
                           "THIRD_PARTY_NOTICES.txt": b"notice\n"}.items():
            path = root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(data)
        (root / "linked-asset").symlink_to("assets/a.js")
        if case != "missing":
            (root / ".vite").mkdir()
            (root / ".vite/manifest.json").write_bytes(b"{}\n")
        if case == "extra-hidden":
            (root / ".vite/.unexpected").write_bytes(b"extra\n")
        status = recorder.run(case, ["/bin/bash", "-c", command, "image-web-dist-fixture", root, dest],
                              env={"PATH": "/usr/bin:/bin"}, check=False, expected_failure=case != "valid")
        result[case] = status
        if case == "valid":
            if status:
                raise CommandFailure(case, status)
            source_files, _, _ = inventory(root, output, "fixture-source")
            dest_files, _, entries = inventory(dest, output, "fixture-destination")
            wanted = set(source_files) - {".vite/manifest.json"}
            if set(dest_files) != wanted or any(row["kind"] == "symlink" for row in entries) or (dest / ".vite").exists():
                raise ValueError("valid helper fixture lost files, kept metadata or failed to dereference input")
            for rel in wanted:
                byte_equal(source_files[rel], dest_files[rel])
        elif status == 0 or os.path.lexists(dest):
            raise ValueError(f"helper accepted {case} metadata or copied before refusing it")
    dump(output / "result.json", {"helper_sha256": sha256(helper), "command_sha256": sha256(output / "actual-helper-command.sh"),
                                  "raw_exits": result})
    return result


def parse_action(document, route_output):
    actions = document.get("actions", [])
    if len(actions) != 1 or actions[0].get("mnemonic") != "BunBuild":
        raise ValueError("expected exactly one route BunBuild action")
    action = actions[0]
    targets = {str(row["id"]): row["label"] for row in document.get("targets", [])}
    if targets.get(str(action.get("targetId"))) not in (ROUTE, "@@" + ROUTE):
        raise ValueError("BunBuild action is not owned by route_budget_web_dist")
    argv = action.get("arguments", [])
    if len(argv) != 16 or argv[0] != "bazel/bun/build.sh" or argv[2] != "bazel/tools/bun-checkout.sh" or \
            argv[4:7] != ["packages/dispatch", "", "web/dist"] or argv[7] != route_output or argv[9] != "" or \
            argv[10:] != ["bun", "--bun", "run", "build:web", "--", "--manifest"] or action.get("paramFiles"):
        raise ValueError("route BunBuild argv shape differs from the inspected wrapper contract")
    for index in (0, 1, 2, 3, 7, 8):
        relative_path(argv[index])
    env = {}
    for row in action.get("environmentVariables", []):
        if row["key"] in env:
            raise ValueError("duplicate action environment key")
        env[row["key"]] = row["value"]
    if env != {"DISPATCH_BUILD": "bazel", "PATH": "/usr/bin:/bin"}:
        raise ValueError("route action environment differs from production-only DISPATCH_BUILD/PATH")
    fragments = {str(row["id"]): row for row in document.get("pathFragments", [])}

    def fragment(key, seen=frozenset()):
        key = str(key)
        if key in seen or key not in fragments:
            raise ValueError("invalid aquery path fragment graph")
        row = fragments[key]
        parent = row.get("parentId")
        return fragment(parent, seen | {key}) + "/" + row["label"] if parent and str(parent) != "0" else row["label"]

    artifacts = {str(row["id"]): row for row in document.get("artifacts", [])}
    paths = {key: relative_path(fragment(row["pathFragmentId"])) for key, row in artifacts.items()}
    outputs = [str(key) for key in action.get("outputIds", [])]
    if len(outputs) != 1 or paths.get(outputs[0]) != route_output or not artifacts[outputs[0]].get("isTreeArtifact"):
        raise ValueError("route action does not declare exactly its one output tree")
    deps = {str(row["id"]): row for row in document.get("depSetOfFiles", [])}

    def inputs(key, seen=frozenset()):
        key = str(key)
        if key in seen or key not in deps:
            raise ValueError("invalid aquery input depset graph")
        row = deps[key]
        result = {str(value) for value in row.get("directArtifactIds", [])}
        for child in row.get("transitiveDepSetIds", []):
            result |= inputs(child, seen | {key})
        return result

    ids = set()
    for key in action.get("inputDepSetIds", []):
        ids |= inputs(key)
    if any(key not in paths for key in ids):
        raise ValueError("aquery input artifact is absent")
    input_paths = {paths[key] for key in ids}
    if not {argv[index] for index in (0, 1, 2, 3, 8)} <= input_paths:
        raise ValueError("wrapper/tool/install/listing missing from the declared action inputs")
    return {"argv": argv, "environment": env, "input_paths": sorted(input_paths, key=os.fsencode),
            "output": route_output}


def independent_argv(action, output):
    relative_path(output)
    if output == action["output"]:
        raise ValueError("independent output aliases the route output")
    argv = action["argv"][:10]
    argv[5], argv[7] = "build:web", output
    return argv


def one_output(recorder, name):
    lines = recorder.output(name).splitlines()
    if len(lines) != 1:
        raise ValueError(f"{name} did not produce exactly one path")
    return relative_path(lines[0])


def require_test_summaries(path):
    summaries = {}
    with Path(path).open() as handle:
        for line in handle:
            event = json.loads(line)
            if "testSummary" not in event:
                continue
            label = event["id"]["testSummary"]["label"].removeprefix("@@")
            summaries.setdefault(label, []).append(event["testSummary"].get("overallStatus", "NO_STATUS"))
    if any(summaries.get(label) != ["PASSED"] for label in TESTS):
        raise ValueError(f"focused tests missing, skipped, duplicated or not PASSED: {summaries!r}")
    return summaries


def collect_output(source, out, flags, recorder):
    recorder.run("retention-route-path", ["bazel", "cquery", *flags, "--output=files", ROUTE], cwd=source)
    recorder.run("retention-execution-root", ["bazel", "info", *flags, "execution_root"], cwd=source)
    execroot = Path(recorder.output("retention-execution-root"))
    if not execroot.is_absolute() or not execroot.is_dir():
        raise ValueError("Bazel returned no existing absolute execution root")
    route_path = one_output(recorder, "retention-route-path")
    route = execroot / route_path
    retained = out / "retained-output"
    files, rows, entries = inventory(route, retained, "produced-route")
    if any(row["kind"].startswith("special") for row in entries):
        raise ValueError("route output contains a forbidden non-regular entry")
    destination = retained / "route"
    shutil.copytree(route, destination)
    copied, copied_rows, _ = inventory(destination, retained, "route")
    if copied_rows != rows:
        raise ValueError("retained route inventory differs from the produced output")
    for name in files:
        byte_equal(files[name], copied[name])
    dump(retained / "capture.json", {"complete": True, "source": str(route),
                                     "directory": str(destination), "files": len(rows),
                                     "bytes": sum(row["bytes"] for row in rows),
                                     "manifest_sha256": sha256(retained / "route.manifest.jsonl")})
    return execroot, route_path, destination, rows


def validate_action_inputs(action, execroot, source, out, seal, bun_digest, recorder):
    argv = action["argv"]
    byte_equal(execroot / argv[0], source / "bazel/bun/build.sh")
    byte_equal(execroot / argv[2], source / "bazel/tools/bun-checkout.sh")
    if sha256(execroot / argv[1]) != bun_digest:
        raise ValueError("action Bun binary differs from sealed bun-linux-x64 pin")
    listing_path = execroot / argv[8]
    listing = listing_path.read_bytes()
    lines = listing.splitlines(keepends=True)
    if not lines or any(not line.endswith(b"\n") for line in lines):
        raise ValueError("action source listing is empty or lacks its final newline")
    names = [os.fsdecode(line[:-1]) for line in lines]
    if names != sorted(set(names), key=os.fsencode):
        raise ValueError("action source listing is not unique and byte-sorted")
    recorder.run("sealed-source-unchanged", ["git", "-C", source, "diff", "--exit-code", "--no-ext-diff",
                                            "--no-textconv", "HEAD", "--"], cwd=source)
    tracked_raw = subprocess.check_output(["git", "-C", source, "ls-tree", "-r", "-z", "--name-only", seal["candidate"]])
    tracked = {os.fsdecode(path) for path in tracked_raw.removesuffix(b"\0").split(b"\0")}
    if not set(names) <= tracked:
        raise ValueError("action source listing includes paths absent from sealed candidate")
    listing_rows = []
    for name in names:
        relative_path(name)
        if name not in action["input_paths"]:
            raise ValueError(f"source listing path is not a declared action input: {name!r}")
        byte_equal(execroot / name, source / name)
        listing_rows.append({"path": name, "bytes": (execroot / name).stat().st_size,
                             "sha256": sha256(execroot / name)})
    shutil.copyfile(listing_path, out / "route-source-listing.txt")
    dump(out / "route-source-inputs.json", listing_rows)
    digests = [{"path": argv[i], "bytes": (execroot / argv[i]).stat().st_size,
                "sha256": sha256(execroot / argv[i])} for i in (0, 1, 2, 3, 8)]
    install_root = (execroot / argv[3]).resolve(strict=True).parent
    publisher_inputs = []
    for name in ("members.txt", "workspaces.txt", "install.sha256"):
        path = install_root / name
        publisher_inputs.append({"path": str(path), "bytes": path.stat().st_size, "sha256": sha256(path)})
        shutil.copyfile(path, out / ("install-" + name))
    dump(out / "publisher-sibling-inputs.json", publisher_inputs)
    dump(out / "action-input-digests.json", digests)
    expected_install = expected_install_sha256(seal)
    if expected_install is not None and digests[3]["sha256"] != expected_install:
        raise ValueError("action install.tar differs from the expected producer install SHA-256")


def compare_reference(seal, rows, out):
    reference = seal["capture_reference"]
    if any(reference[key] != seal[key] for key in ("candidate", "tree")):
        raise ValueError("capture reference source identity differs from the sealed source")
    expected = {row["path"]: row for row in reference["files"]}
    actual = {row["path"]: row for row in rows}
    missing = sorted(expected.keys() - actual.keys(), key=os.fsencode)
    extra = sorted(actual.keys() - expected.keys(), key=os.fsencode)
    changed = [name for name in sorted(expected.keys() & actual.keys(), key=os.fsencode)
               if expected[name] != actual[name]]
    equal = not (missing or extra or changed)
    dump(out / "reference-comparison.json", {"equal": equal, "missing": missing, "extra": extra,
                                             "changed": changed,
                                             "artifact_sha256": reference["artifact_sha256"],
                                             "inventory_sha256": reference["inventory_sha256"]})
    if not equal:
        raise ValueError("captured output differs from the retained failed packet; refusing attribution")


def bazel_flags(seal):
    bazel = resource_profile(seal)["bazel"]
    return ["--config=ci", f"--jobs={bazel['jobs']}", f"--local_resources=cpu={bazel['local_cpu']}",
             f"--local_resources=memory={bazel['local_memory_mib']}",
             "--remote_cache=", "--remote_executor=", "--noremote_upload_local_results",
             "--remote_download_outputs=all", f"--repo_env=LEGION_BASE_SHA={seal['base']}",
             f"--repo_env=LEGION_BASE_KIND={seal['base_kind']}", f"--repo_env=REGISTRY_MODE={seal['registry_mode']}",
             f"--repo_env=REGISTRY_BASE_SHA={seal['base']}", f"--repo_env=REGISTRY_HEAD_SHA={seal['candidate']}",
             f"--build_metadata=COMMIT_SHA={seal['candidate']}",
             "--build_metadata=REPO_URL=https://github.com/cybermonklabs/legion"]


def run_capture(seal, source, out, bun_digest):
    resources = resource_profile(seal)
    if purpose(seal) != "capture":
        raise ValueError("capture command requires a sealed capture purpose")
    expected_install_sha256(seal)
    recorder = Recorder(out)
    flags = bazel_flags(seal)
    dump(out / "effective-flags.json", flags)
    dump(out / "effective-resources.json", resources)
    status = 0
    retention_attempted = False
    reference_match = False
    try:
        recorder.run("capture-build", ["bazel", "build", *flags, f"--build_event_json_file={out}/build.bep.json",
                                      f"--execution_log_compact_file={out}/build.exec.binpb.zst", ROUTE], cwd=source)
        retention_attempted = True
        execroot, route_path, retained, rows = collect_output(source, out, flags, recorder)
        recorder.run("route-action", ["bazel", "aquery", *flags, "--output=jsonproto",
                                     f'mnemonic("BunBuild", {ROUTE})'], cwd=source)
        action = parse_action(json.loads(recorder.output("route-action")), route_path)
        validate_action_inputs(action, execroot, source, out, seal, bun_digest, recorder)
        dump(out / "action-binding.json", {**action, "execution_root": str(execroot)})
        compare_reference(seal, rows, out)
        reference_match = True
        argv = action["argv"]
        recorder.run("analysis-install", ["bash", execroot / argv[2], "publish", execroot / argv[3], source],
                     cwd=source, env=action["environment"])
        recorder.run("page-weight-static", [execroot / argv[1], "--bun", "web/scripts/page-weight.ts",
                                            "static", retained], cwd=source / "packages/dispatch",
                     env=action["environment"])
    except Exception as error:
        status = recorder.first_failure or (error.status if isinstance(error, CommandFailure) and error.status > 0 else 1)
        (out / "failure.txt").write_text(str(error) + "\n")
    finally:
        collection = 0
        if not retention_attempted:
            collection = recorder.run("collect-route-output", [sys.executable, Path(__file__), "collect-output",
                                        "--source", source, "--out", out,
                                        "--flags-file", out / "effective-flags.json"], check=False)
        shutdown = recorder.run("bazel-shutdown", ["bazel", "shutdown"], cwd=source, check=False)
        status = status or recorder.first_failure or collection or shutdown
        dump(out / "capture-result.json", {"exit": status, "purpose": "capture",
                                           "candidate": seal["candidate"], "tree": seal["tree"],
                                           "measurement": seal["measurement"], "runner_ref": seal.get("runner_ref"),
                                           "resources": resources, "resources_sha256": resource_sha256(seal),
                                           "first_command_failure": recorder.first_failure,
                                           "reference_match": reference_match, "parity": False,
                                           "route_budget_pass": False, "delivery_qualified": False})
    return status


def run_proof(seal, source, out, bun_digest):
    resources = resource_profile(seal)
    if purpose(seal) != "parity":
        raise ValueError("run command requires a sealed parity purpose")
    bazel = resources["bazel"]
    recorder = Recorder(out)
    flags = bazel_flags(seal)
    dump(out / "effective-flags.json", flags)
    dump(out / "effective-resources.json", resources)
    status = 0
    bazel_started = False
    original_parent = None
    try:
        helper_fixtures(source / "packages/dispatch/web-dist.bzl", out / "helper-fixtures")
        bazel_started = True
        recorder.run("focused-build", ["bazel", "build", *flags, f"--build_event_json_file={out}/build.bep.json",
                                      f"--execution_log_compact_file={out}/build.exec.binpb.zst", ROUTE, DERIVED, NOTICE, *TESTS], cwd=source)
        recorder.run("focused-tests", ["bazel", "test", *flags, "--nocache_test_results", "--build_tests_only",
                                      "--test_size_filters=small", "--test_tag_filters=-manual",
                                      f"--local_test_jobs={bazel['local_test_jobs']}",
                                      f"--test_timeout={bazel['test_timeout']}", f"--build_event_json_file={out}/tests.bep.json",
                                      f"--execution_log_compact_file={out}/tests.exec.binpb.zst", *TESTS], cwd=source)
        dump(out / "test-summaries.json", require_test_summaries(out / "tests.bep.json"))
        recorder.run("route-action", ["bazel", "aquery", *flags, "--output=jsonproto",
                                     f'mnemonic("BunBuild", {ROUTE})'], cwd=source)
        for name, label in (("route-path", ROUTE), ("derived-path", DERIVED), ("notice-path", NOTICE)):
            recorder.run(name, ["bazel", "cquery", *flags, "--output=files", label], cwd=source)
        recorder.run("execution-root", ["bazel", "info", *flags, "execution_root"], cwd=source)
        execroot = Path(recorder.output("execution-root"))
        if not execroot.is_absolute() or not execroot.is_dir():
            raise ValueError("Bazel returned no existing absolute execution root")
        route_path, derived_path, notice_path = [one_output(recorder, name) for name in ("route-path", "derived-path", "notice-path")]
        if len({route_path, derived_path, notice_path}) != 3:
            raise ValueError("Bazel output paths alias one another")
        action = parse_action(json.loads((out / "route-action.stdout").read_text()), route_path)
        validate_action_inputs(action, execroot, source, out, seal, bun_digest, recorder)
        original_parent = Path(tempfile.mkdtemp(prefix="web-parity-original-", dir=execroot))
        original_rel = (original_parent / "dist").relative_to(execroot).as_posix()
        original_argv = independent_argv(action, original_rel)
        dump(out / "action-binding.json", {**action, "execution_root": str(execroot),
                                           "independent_argv": original_argv, "independent_output": original_rel})
        recorder.run("independent-production", original_argv, cwd=execroot, env=action["environment"])
        compare_trees(execroot / original_rel, execroot / derived_path, execroot / route_path,
                      execroot / notice_path, out / "comparison")
    except Exception as error:
        status = recorder.first_failure or (error.status if isinstance(error, CommandFailure) and error.status > 0 else 1)
        (out / "failure.txt").write_text(str(error) + "\n")
    finally:
        if original_parent is not None and original_parent.exists():
            shutil.rmtree(original_parent, ignore_errors=True)
        retention = 0
        collection = 0
        shutdown = 0
        if bazel_started:
            if status:
                retention = recorder.run("collect-route-output", [sys.executable, Path(__file__), "collect-output",
                                            "--source", source, "--out", out,
                                            "--flags-file", out / "effective-flags.json"], check=False)
            collection = recorder.run("collect-test-logs", [sys.executable, Path(__file__), "collect",
                                                            "--source", source, "--out", out / "test-logs",
                                                            "--flags-file", out / "effective-flags.json"], check=False)
            shutdown = recorder.run("bazel-shutdown", ["bazel", "shutdown"], cwd=source, check=False)
        status = status or recorder.first_failure or retention or collection or shutdown
        dump(out / "result.json", {"exit": status, "candidate": seal["candidate"], "tree": seal["tree"],
                                   "measurement": seal["measurement"], "runner_ref": seal.get("runner_ref"),
                                   "resources": resources, "resources_sha256": resource_sha256(seal),
                                   "first_command_failure": recorder.first_failure, "parity": status == 0})
    return status


def collect_logs(source, output, flags=None):
    recorder = Recorder(output)
    effective = list(flags) if flags else ["--config=ci"]
    recorder.run("testlogs-root", ["bazel", "info", *effective, "bazel-testlogs"], cwd=source)
    root = Path(recorder.output("testlogs-root"))
    for label in TESTS:
        package, target = label[2:].split(":")
        directory = root / package / target
        if directory.is_dir():
            for path in directory.rglob("*"):
                if path.is_file() and path.name in ("test.log", "test.xml"):
                    destination = output / package / target / path.relative_to(directory)
                    destination.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copyfile(path, destination)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)
    for command in ("run", "capture"):
        run = sub.add_parser(command)
        run.add_argument("--seal", type=Path, required=True)
        run.add_argument("--source", type=Path, required=True)
        run.add_argument("--out", type=Path, required=True)
        run.add_argument("--bun-digest", required=True)
    resources = sub.add_parser("resources")
    resources.add_argument("--seal", type=Path, required=True)
    resources.add_argument("--out", type=Path, required=True)
    helper = sub.add_parser("helper-fixtures")
    helper.add_argument("--helper", type=Path, required=True)
    helper.add_argument("--out", type=Path, required=True)
    for command in ("collect", "collect-output"):
        collect = sub.add_parser(command)
        collect.add_argument("--source", type=Path, required=True)
        collect.add_argument("--out", type=Path, required=True)
        collect.add_argument("--flags-file", type=Path)
    args = parser.parse_args()
    try:
        if args.command == "resources":
            dump(args.out, resource_profile(json.loads(args.seal.read_text())))
            return 0
        if args.command == "run":
            return run_proof(json.loads(args.seal.read_text()), args.source, args.out, args.bun_digest)
        if args.command == "capture":
            return run_capture(json.loads(args.seal.read_text()), args.source, args.out, args.bun_digest)
        if args.command == "helper-fixtures":
            helper_fixtures(args.helper, args.out)
        else:
            flags = json.loads(args.flags_file.read_text()) if args.flags_file else None
            if args.command == "collect-output":
                collect_output(args.source, args.out, flags or ["--config=ci"], Recorder(args.out))
            else:
                collect_logs(args.source, args.out, flags)
    except (OSError, ValueError, KeyError, SyntaxError, CommandFailure) as error:
        print(f"web-parity: {error}", file=sys.stderr)
        return error.status if isinstance(error, CommandFailure) and error.status > 0 else 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
