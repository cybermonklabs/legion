"""Prepare the Bazel inputs and capability limits of the Job's Go test steps."""

import hashlib
import json
import os
import re
import shlex
import subprocess
import sys
import time
from collections import defaultdict
from pathlib import Path
from typing import NamedTuple

TOOLS = Path(__file__).resolve().parents[3]
sys.path[:0] = [str(TOOLS / "bazel"), str(TOOLS / ".github/scripts"), str(TOOLS / ".github/scripts/ci-targets")]
from bazel_patterns import QueryFailed, RuleGraph, values  # noqa: E402
from daemon_go_job_test_selection import CLICKHOUSE, CLICKHOUSE_VOLUME, EVENT_NATS, select, selectors  # noqa: E402
from go_name_lists import GO_BINARY_TEST_KINDS  # noqa: E402

CLI = "//packages/daemon/cmd/legion"
CLI_PREFIX = "LEGION_TEST_FIXTURE_"

RELATIVE = {"LEGION_TEST_POSTGRES16", "LEGION_TEST_POSTGRES18", "LEGION_TEST_PGBOUNCER", "DISPATCH_MIGRATION_BASE_STATE"}
NON_EXECUTABLE = {"LEGION_TEST_DISPATCH_JS", "DISPATCH_MIGRATION_BASE_STATE"}
STANDALONE_NAMES = {"GH_PILOT_TEST_RUNFILES": "GH_PILOT_TEST_BIN", "QUALITY_TEST_BINARY_RUNFILE": "QUALITY_TEST_BINARY"}
RUNFILE = re.compile(r"\$\(rlocationpath ([^\s)]+)\)")
SERVICE_INPUTS = {
    CLICKHOUSE: ("//bazel/clickhouse:clickhouse",),
    CLICKHOUSE_VOLUME: ("//bazel/clickhouse:clickhouse",),
    EVENT_NATS: ("//bazel/tools:nats_server_2_15_4", "//bazel/redpanda:connect"),
    "//bazel/seaweedfs:server": ("//bazel/seaweedfs:weed", "//packages/envoy/internal/tests3/cmd/masterget"),
}
CLICKHOUSE_CONFIG_KEYS = ("CLICKHOUSE_CONFIG", "CLICKHOUSE_BASE_USERS", "CLICKHOUSE_FIXTURE_CONFIG",
                          "CLICKHOUSE_FIXTURE_USERS")
VERSION_FLAGS = {
    "//bazel/clickhouse:clickhouse": "--version",
    "//bazel/tools:nats_server_2_15_4": "--version",
    "//bazel/redpanda:connect": "--version",
    "//bazel/seaweedfs:weed": "version",
}


def step_packages(steps):
    root = Path.cwd()
    known = {}
    groups = []
    for step in steps:
        directory = Path(step["dir"])
        group = {}
        for package in step["packages"]:
            key = directory, package
            if key not in known:
                if package in (".", "..") or package.startswith(("./", "../")):
                    path = (directory / package).resolve()
                else:
                    output = subprocess.run(["go", "-C", str(directory), "list", "-find", "-f", "{{.Dir}}", package],
                                            stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True,
                                            check=False)
                    path = Path(output.stdout.strip()).resolve() if output.returncode == 0 and output.stdout.strip() else None
                relative = path.relative_to(root) if path is not None and path.is_relative_to(root) else None
                known[key] = ("//" if relative == Path(".") else f"//{relative}") if relative is not None else None
            group[package] = known[key]
        groups.append(group)
    return groups


def fixture_labels(graph, packages, notices):
    catalogs = defaultdict(lambda: defaultdict(set))
    errors = defaultdict(list)
    cli_declared = False
    for test, rule in sorted(graph.rules.items()):
        if rule.kind not in GO_BINARY_TEST_KINDS:
            continue
        package = test.split(":", 1)[0]
        data = set(values(rule.attrs.get("data")))
        for entry in rule.attrs.get("env", {}).get("stringDictValue", []):
            key, expression = entry["key"], entry.get("value", "")
            if not (key.startswith(CLI_PREFIX) or key in RELATIVE or key in NON_EXECUTABLE or key in STANDALONE_NAMES):
                if package == CLI and RUNFILE.search(expression) and key not in os.environ:
                    errors[package].append(f"{test}: the Job has no standalone path for {key} ({expression}).")
                continue
            cli_declared |= package == CLI and key.startswith(CLI_PREFIX)
            name = STANDALONE_NAMES.get(key, key)
            if key in os.environ or name in os.environ:
                continue
            matches = list(RUNFILE.finditer(expression))
            if not matches or ":".join(match[0] for match in matches) != expression:
                errors[package].append(f"{test} does not name Bazel runfiles for {key} ({expression!r}).")
                continue
            labels = tuple(label if label.startswith(("//", "@")) else f"{package}:{label.removeprefix(':')}"
                           for label in (match[1] for match in matches))
            missing = [label for label in labels if label not in data]
            if missing:
                errors[package].append(f"{test} names {', '.join(missing)} for {key} but does not include it in data.")
                continue
            catalogs[package][name].add(labels)
    if CLI in packages and not cli_declared:
        notices.append("legion_test declares no LEGION_TEST_FIXTURE_* variables, so the Job builds no CLI fixtures.")
    return catalogs, errors


def build_outputs(bazel, config, targets):
    print(f"Building Bazel fixtures: {', '.join(targets)}", file=sys.stderr)
    build = subprocess.run([*bazel, "build", *config, "--spawn_strategy=local", "--keep_going", *targets],
                           stdout=sys.stderr, check=False)
    if build.returncode:
        raise ValueError(f"Bazel build exited with status {build.returncode}.")
    print("Finding the built fixture files.", file=sys.stderr)
    wanted = "set(" + " ".join(map(json.dumps, targets)) + ")"

    expr = '"\\t".join([str(target.label)] + [file.path for file in target.files.to_list()])'
    cquery = [*bazel, "cquery", *config, "--keep_going"]
    files = subprocess.run([*cquery, "--output=starlark", f"--starlark:expr={expr}", wanted],
                           stdout=subprocess.PIPE, text=True, check=True).stdout
    info = subprocess.check_output([*bazel, "info"], text=True)
    locations = dict(line.split(": ", 1) for line in info.splitlines() if ": " in line)
    if not locations.get("execution_root") or not locations.get("output_base"):
        raise ValueError("Bazel did not report an execution root and output base.")
    execroot = Path(locations["execution_root"])
    output_base = Path(locations["output_base"]).resolve(strict=True)
    by_label = {}
    for row in files.splitlines():
        label, *outputs = row.split("\t")
        by_label[label.removeprefix("@@")] = outputs
    paths = {}
    for label in targets:
        outputs = by_label.get(label)
        if outputs is None:

            outputs = subprocess.run([*cquery, "--output=files", label], stdout=subprocess.PIPE,
                                     text=True, check=True).stdout.splitlines()
        candidates = (execroot / name for name in outputs)
        matches = [path.resolve(strict=True) for path in candidates if path.exists()]
        if len(matches) == 1:
            paths[label] = matches[0]
    return paths, output_base


def service_inputs(cache, services):
    """Read configured outputs only when a selected invocation first needs them."""
    inputs = json.loads(cache.read_text()) if cache.exists() else {}
    missing = set(services) - inputs.keys()
    if not missing:
        return
    started = time.monotonic()
    flags = downloader_flags(cache.parent / "fixtures")
    graph = RuleGraph.load(pattern="set(" + " ".join(map(json.dumps, sorted(missing))) + ")")
    envs, configs = {}, {}
    for service in sorted(missing):
        rule = graph.rules[service]
        envs[service] = {entry["key"]: entry["value"] for entry in rule.attrs["env"]["stringDictValue"]}
        configs[service] = {}
        if service in {CLICKHOUSE, CLICKHOUSE_VOLUME}:
            for key in CLICKHOUSE_CONFIG_KEYS:
                if not (match := RUNFILE.fullmatch(envs[service][key])):
                    raise ValueError(f"{service}: {key} does not name one Bazel file.")
                target = match[1]
                configs[service][key] = f"//bazel/clickhouse{target}" if target.startswith(":") else target
    files = {key: Path(value) for service in inputs.values() for key, value in service["files"].items()}
    executable = {target for service in missing for target in SERVICE_INPUTS[service]}
    targets = executable | {target for config in configs.values() for target in config.values()}
    needed = sorted(targets - files.keys())
    if needed:
        bazel = [os.environ.get("BAZEL", "bazel")]
        paths, root = build_outputs(bazel, flags, needed)
        for target in needed:
            path = paths.get(target)
            if path is None or not path.is_file() or (target in executable and not os.access(path, os.X_OK)):
                raise ValueError(f"Bazel did not produce a usable file for {target}.")
            with path.open("rb") as binary:
                digest = hashlib.file_digest(binary, "sha256").hexdigest()
            version = ""
            if target in VERSION_FLAGS:
                version = subprocess.check_output([path, VERSION_FLAGS[target]], text=True, timeout=15).strip()
            print(f"{target}: {path}, sha256={digest} {version}", file=sys.stderr, flush=True)
        files.update(paths)
    else:
        root = next(iter(inputs.values()))["root"]
    for service in sorted(missing):
        service_targets = (*SERVICE_INPUTS[service], *configs[service].values())
        inputs[service] = {
            "root": str(root), "files": {target: str(files[target]) for target in service_targets},
            "env": envs[service], "configs": configs[service],
            "prepare_started": started,
        }
    cache.write_text(json.dumps(inputs))
    print(f"Bazel service input preparation: {time.monotonic() - started:.3f} seconds.", file=sys.stderr)


class FixtureBinding(NamedTuple):
    variables: dict[str, tuple[str, ...]]
    targets: list[str]
    errors: list[str]


def step_bindings(groups, catalogs, errors_by_package):
    bindings = []
    for group in groups:
        choices = defaultdict(set)
        errors = []
        for package in sorted({label for label in group.values() if label is not None}):
            errors.extend(errors_by_package.get(package, ()))
            for key, labels in catalogs.get(package, {}).items():
                choices[key].update(labels)
        step = {}
        targets = set()
        for key, choices_for_key in choices.items():
            labels = {label for choice in choices_for_key for label in choice}
            targets.update(labels)
            if len(choices_for_key) == 1:
                step[key] = next(iter(choices_for_key))
            else:
                errors.append(f"The selected targets declare different runfiles for {key}: {', '.join(sorted(labels))}.")
        bindings.append(FixtureBinding(step, sorted(targets), errors))
    return bindings


def fixture_batches(bindings):
    dependents = defaultdict(list)
    for n, binding in enumerate(bindings, start=1):
        if not binding.errors:
            for label in binding.targets:
                dependents[label].append(n)
    batches = defaultdict(list)
    for label, steps in dependents.items():
        batches[tuple(steps)].append(label)
    return batches


def step_env(step, paths, root, errors):
    env = {}
    for key, labels in step.items():
        outputs = [paths.get(label) for label in labels]
        if any(path is None or not path.is_file() or (key not in NON_EXECUTABLE and not os.access(path, os.X_OK))
               for path in outputs):
            errors.append(f"Bazel did not produce the required files for {key} ({', '.join(labels)}).")
            continue
        if key in RELATIVE:
            if len(outputs) != 1 or not outputs[0].is_relative_to(root):
                errors.append(f"{key} does not name one file inside the Bazel output base ({', '.join(labels)}).")
                continue
            env[key] = outputs[0].relative_to(root)
            env["RUNFILES_DIR"] = root
        else:
            env[key] = os.pathsep.join(map(str, outputs))
    return b"".join(f"{key}={value}\0".encode() for key, value in env.items())


def checkout_sets_downloader_config():
    rc = Path(".bazelrc")
    if not rc.is_file():
        return False
    for line in rc.read_text().splitlines():
        if "--downloader_config" not in line:
            continue
        tokens = shlex.split(line, comments=True)
        if tokens and tokens[0] in {"common", "build"} and any(
            flag == "--downloader_config" or flag.startswith("--downloader_config=") for flag in tokens[1:]
        ):
            return True
    return False


def downloader_flags(directory):
    writer = TOOLS / ".github/actions/setup-bazel/home-rc.sh"
    source = writer.with_name("downloader.cfg")
    with source.open("rb") as staged:
        staged.read(1)
    if checkout_sets_downloader_config():
        print("Bazel fixture builds use the tested checkout's downloader configuration.", file=sys.stderr)
        return []
    try:
        config = subprocess.check_output(["bash", str(writer)],
                                         env={**os.environ, "HOME": str(directory), "RUNNER_TEMP": str(directory)},
                                         text=True).strip()
    except (OSError, subprocess.CalledProcessError) as error:
        raise ValueError(f"Could not prepare the Bazel downloader configuration from {source}: {error}") from error
    print(f"Bazel fixture builds use {config}, copied from {source}.", file=sys.stderr)
    return [f"--downloader_config={config}"]


def prepare(directory, config):
    flags = downloader_flags(directory)
    groups = step_packages(config["steps"])
    packages = {label for group in groups for label in group.values() if label is not None}
    patterns = [f"{package}:*" for package in sorted(packages)
                if any((Path(package[2:]) / file).is_file() for file in ("BUILD.bazel", "BUILD"))]
    graph = (RuleGraph.load(pattern="set(" + " ".join(map(json.dumps, patterns)) + ")",
                            startup_flags=("--batch",)) if patterns else RuleGraph(()))
    by_package = selectors(graph, nats=config.get("nats", False))
    for n, group in enumerate(groups, start=1):
        routes = {name: by_package.get(label) for name, label in group.items()}
        (directory / f"{n}.routes").write_text(json.dumps(routes))

    notices = []
    catalogs, errors_by_package = fixture_labels(graph, packages, notices)
    bindings = step_bindings(groups, catalogs, errors_by_package)
    batches = fixture_batches(bindings)
    paths, root = {}, None
    failed = {}
    if batches:
        if config.get("race"):
            flags.append("--config=race")
        bazel = [os.environ.get("BAZEL", "bazel"), "--batch"]
        for targets in batches.values():
            try:
                outputs, root = build_outputs(bazel, flags, targets)
                paths.update(outputs)
            except (OSError, ValueError, subprocess.CalledProcessError) as error:
                print(error, file=sys.stderr)
                failed.update(dict.fromkeys(targets, f"{', '.join(targets)}: {error}"))
    for n, binding in enumerate(bindings, start=1):
        errors = binding.errors + list(dict.fromkeys(failed[label] for label in binding.targets if label in failed))
        if not errors:
            try:
                env = step_env(binding.variables, paths, root, errors)
                if not errors:
                    (directory / f"{n}.env").write_bytes(env)
            except OSError as error:
                errors.append(f"Could not prepare the fixture environment: {error}")
        (directory / f"{n}.fixtures.json").write_text(json.dumps({"labels": binding.targets, "errors": errors}))
    notice = " ".join(dict.fromkeys(notices))
    (directory / "notice").write_text(f"{notice}\n" if notice else "")


if __name__ == "__main__":
    try:
        if sys.argv[1] == "--select":
            _, _, routes, scratch, *packages = sys.argv
            print(json.dumps(select(json.loads(Path(routes).read_text()), json.load(sys.stdin), packages, Path(scratch))))
        elif sys.argv[1] == "--service-inputs":
            try:
                service_inputs(Path(sys.argv[2]), json.loads(sys.argv[3]))
            except (ValueError, KeyError, OSError, subprocess.SubprocessError, QueryFailed) as error:
                labels = ", ".join(json.loads(sys.argv[3]))
                print(f"The Job could not prepare {labels}: {error}", file=sys.stderr)
                sys.exit(3)
        else:
            print("Preparing Go test fixtures and reading Bazel test rules.", file=sys.stderr)
            prepare(Path(sys.argv[1]).resolve(), json.loads(Path(sys.argv[2]).read_text()))
            print("Go test fixture preparation finished.", file=sys.stderr)
    except QueryFailed as error:
        print(error.stderr, file=sys.stderr, end="")
        sys.exit(str(error))
    except (OSError, ValueError) as error:
        sys.exit(str(error))
