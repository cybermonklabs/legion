"""Prepare the Bazel inputs and capability limits of the Job's Go test steps."""

import hashlib
import json
import os
import re
import subprocess
import sys
from collections import defaultdict
from pathlib import Path
from typing import NamedTuple

TOOLS = Path(__file__).resolve().parents[3]
sys.path[:0] = [str(TOOLS / "bazel"), str(TOOLS / ".github/scripts"), str(TOOLS / ".github/scripts/ci-targets")]
from bazel_patterns import QueryFailed, RuleGraph, values  # noqa: E402
from daemon_go_job_test_selection import matching_tests, select, selectors  # noqa: E402
from go_name_lists import absolute, env_of, go_tests  # noqa: E402

CLI = "//packages/daemon/cmd/legion"
CLI_PREFIX = "LEGION_TEST_FIXTURE_"
STAGED_DOWNLOADER_CONFIG = TOOLS / ".github/actions/setup-bazel/downloader.cfg"

RELATIVE = {"LEGION_TEST_POSTGRES16", "LEGION_TEST_POSTGRES18", "LEGION_TEST_PGBOUNCER", "DISPATCH_MIGRATION_BASE_STATE"}
NON_EXECUTABLE = {"LEGION_TEST_DISPATCH_JS", "DISPATCH_MIGRATION_BASE_STATE"}
STANDALONE_NAMES = {"GH_PILOT_TEST_RUNFILES": "GH_PILOT_TEST_BIN", "QUALITY_TEST_BINARY_RUNFILE": "QUALITY_TEST_BINARY"}
PATH_EXPRESSION = re.compile(r"\$\((?:rlocationpaths?|rootpaths?|execpaths?|locations?)\b")
RUNFILE = re.compile(r"\$\((?:rlocationpath|rootpath|execpath|location)\s+([^\s)]+)\)")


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


def fixture_labels(graph, binaries):
    choices = defaultdict(set)
    errors = []
    for binary in sorted(binaries):
        rule = graph.rules[binary]
        package = binary[2:].split(":", 1)[0]
        data = {absolute(label, package) for label in values(rule.attrs.get("data"))}
        for key, expression in env_of(rule.attrs).items():
            if not PATH_EXPRESSION.search(expression):
                continue
            name = STANDALONE_NAMES.get(key, key)
            if os.environ.get(key) or os.environ.get(name):
                continue
            matches = list(RUNFILE.finditer(expression))
            if not matches or ":".join(match[0] for match in matches) != expression:
                errors.append(f"{binary}: the Job cannot bind {key} from {expression!r}.")
                continue
            labels = tuple(absolute(match[1], package) for match in matches)
            missing = [label for label in labels if label not in data]
            if missing:
                errors.append(f"{binary} names {', '.join(missing)} for {key} but does not include it in data.")
                continue
            choices[name].add(labels)
    return choices, errors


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


class FixtureBinding(NamedTuple):
    variables: dict[str, tuple[str, ...]]
    targets: list[str]
    errors: list[str]


def step_binding(graph, binaries):
    choices, errors = fixture_labels(graph, binaries)
    variables = {}
    targets = set()
    for key, choices_for_key in choices.items():
        labels = {label for choice in choices_for_key for label in choice}
        targets.update(labels)
        if len(choices_for_key) == 1:
            variables[key] = next(iter(choices_for_key))
        else:
            errors.append(f"The selected targets declare different runfiles for {key}: {', '.join(sorted(labels))}.")
    return FixtureBinding(variables, sorted(targets), errors)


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


def step_env(step, paths, root, errors, daemon_helper):
    env = {}
    for key, labels in step.items():
        outputs = [paths.get(label) for label in labels]
        executable = (
            key.startswith(CLI_PREFIX) or key in RELATIVE or key in STANDALONE_NAMES.values()
        ) and key not in NON_EXECUTABLE
        if any(path is None or not path.is_file() or not os.access(path, os.X_OK if executable else os.R_OK)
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
    if daemon_helper and "RUNFILES_DIR" in env:
        env["LEGION_TEST_NATS_IMAGE_HELPER"] = os.path.relpath(daemon_helper, env["RUNFILES_DIR"])
    return b"".join(f"{key}={value}\0".encode() for key, value in env.items())


def bazel_rc_tokens(line):
    token = []
    quote = None
    escaped = False
    for char in line.strip(" \t\r\v\f"):
        if escaped:
            token.append(char)
            escaped = False
        elif char == "\\":
            escaped = True
        elif quote is not None:
            if char == quote:
                quote = None
            else:
                token.append(char)
        elif char in "'\"":
            quote = char
        elif char == "#":
            break
        elif char in " \t\r":
            if token:
                yield "".join(token)
                token.clear()
        else:
            token.append(char)
    if token:
        yield "".join(token)


def checkout_sets_downloader_config():
    rc = Path(".bazelrc")
    if not rc.is_file():
        return False
    for line in rc.read_text(errors="replace").replace("\\\n", "").split("\n"):
        tokens = bazel_rc_tokens(line)
        if next(tokens, None) in {"common", "build"} and any(
            flag == "--downloader_config" or flag.startswith("--downloader_config=") for flag in tokens
        ):
            return True
    return False


def downloader_flags():
    STAGED_DOWNLOADER_CONFIG.open("rb").close()
    if checkout_sets_downloader_config():
        print("Bazel fixture builds use the tested checkout's downloader configuration.", file=sys.stderr)
        return []
    print(f"Bazel fixture builds use {STAGED_DOWNLOADER_CONFIG}.", file=sys.stderr)
    return [f"--downloader_config={STAGED_DOWNLOADER_CONFIG}"]


def prepare(directory, config, daemon_helper):
    flags = downloader_flags()
    groups = step_packages(config["steps"])
    packages = {label for group in groups for label in group.values() if label is not None}
    patterns = [f"{package}:*" for package in sorted(packages)
                if any((Path(package[2:]) / file).is_file() for file in ("BUILD.bazel", "BUILD"))]
    graph = (RuleGraph.load(pattern="set(" + " ".join(map(json.dumps, patterns)) + ")",
                            startup_flags=("--batch",)) if patterns else RuleGraph(()))
    tests = go_tests(graph=graph)
    fixture_packages = {
        test.package for test in tests.values()
        if any(PATH_EXPRESSION.search(expr) for expr in env_of(graph.rules[test.binary].attrs).values())
    }
    by_package, restricted = selectors(graph, tests, fixture_packages, nats=config.get("nats", False))
    bindings, route_digests = [], []
    for n, (group, step) in enumerate(zip(groups, config["steps"], strict=True), start=1):
        routes = {name: by_package.get(label) if label in restricted else None for name, label in group.items()}
        data = json.dumps(routes).encode()
        (directory / f"{n}.routes").write_bytes(data)
        route_digests.append(hashlib.sha256(data).hexdigest())
        candidates = None if step.get("whole_package") else set(step["tests"])
        binaries = {
            tests[rule["label"]].binary
            for package in set(group.values())
            for rule in by_package.get(package, ())
            if not any(rule["requires"].values()) and matching_tests(rule, candidates)
        }
        bindings.append(step_binding(graph, binaries))

    notices = []
    if CLI in packages and not any(
        key.startswith(CLI_PREFIX) for test in tests.values() if test.package == CLI[2:]
        for key in env_of(graph.rules[test.binary].attrs)
    ):
        notices.append("legion_test declares no LEGION_TEST_FIXTURE_* variables, so the Job builds no CLI fixtures.")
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
            helper = daemon_helper if config["steps"][n - 1]["dir"] == "packages/daemon" else ""
            try:
                env = step_env(binding.variables, paths, root, errors, helper)
                if not errors:
                    (directory / f"{n}.env").write_bytes(env)
            except OSError as error:
                errors.append(f"Could not prepare the fixture environment: {error}")
        required = dict(binding.variables)
        relative_labels = sorted({label for key in RELATIVE for label in required.get(key, ())})
        if relative_labels:
            required["RUNFILES_DIR"] = relative_labels
        manifest = {"labels": binding.targets, "errors": errors, "required": required,
                    "routes_sha256": route_digests[n - 1]}
        (directory / f"{n}.fixtures.json").write_text(json.dumps(manifest))
    notice = " ".join(dict.fromkeys(notices))
    (directory / "notice").write_text(f"{notice}\n" if notice else "")


if __name__ == "__main__":
    try:
        if sys.argv[1] == "--select":
            _, _, routes, manifest, *packages = sys.argv
            data = Path(routes).read_bytes()
            expected = json.loads(Path(manifest).read_text())["routes_sha256"]
            print(json.dumps(select(json.loads(data), json.load(sys.stdin), packages,
                                    matches_prepared=hashlib.sha256(data).hexdigest() == expected)))
        else:
            print("Preparing Go test fixtures and reading Bazel test rules.", file=sys.stderr)
            prepare(Path(sys.argv[1]).resolve(), json.loads(Path(sys.argv[2]).read_text()), sys.argv[3])
            print("Go test fixture preparation finished.", file=sys.stderr)
    except QueryFailed as error:
        print(error.stderr, file=sys.stderr, end="")
        sys.exit(str(error))
    except (OSError, ValueError) as error:
        sys.exit(str(error))
