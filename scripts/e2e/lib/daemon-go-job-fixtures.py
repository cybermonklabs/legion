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
from daemon_go_job_test_selection import select, selectors  # noqa: E402
from go_name_lists import absolute, env_of  # noqa: E402

CLI = "//packages/daemon/cmd/legion"
CLI_PREFIX = "LEGION_TEST_FIXTURE_"
STAGED_DOWNLOADER_CONFIG = TOOLS / ".github/actions/setup-bazel/downloader.cfg"

RELATIVE = {"LEGION_TEST_POSTGRES16", "LEGION_TEST_POSTGRES18", "LEGION_TEST_PGBOUNCER", "DISPATCH_MIGRATION_BASE_STATE"}
NON_EXECUTABLE = {"LEGION_TEST_DISPATCH_JS", "DISPATCH_MIGRATION_BASE_STATE"}
STANDALONE_NAMES = {"GH_PILOT_TEST_RUNFILES": "GH_PILOT_TEST_BIN", "QUALITY_TEST_BINARY_RUNFILE": "QUALITY_TEST_BINARY"}
EXECUTABLE = {"LEGION_TEST_BUILT_LEGION"} | set(STANDALONE_NAMES)
PATH_EXPRESSION = re.compile(r"\$\((?:rlocationpaths?|rootpaths?|execpaths?|locations?)\b")
RUNFILE = re.compile(r"\$\(rlocationpath\s+([^\s)]+)\)")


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
    unbound = defaultdict(dict)
    standalone = defaultdict(set)
    for target, rule in sorted(graph.rules.items()):
        package = target.split(":", 1)[0]
        if package not in packages:
            continue
        binary = rule.kind in {"go_test", "go_test_binary"}
        if not binary and rule.kind not in {"sh_test", "service_test", "service_test_binary", "timed_service_test"}:
            continue
        data = {absolute(label, package[2:]) for label in values(rule.attrs.get("data"))} if binary else set()
        environment = env_of(rule.attrs)
        generated = {
            "LEGION_WRAPPED_TEST", "SERVICE_TEST_INNER", "SERVICE_TEST_TOOLS",
            "LEGION_TOOL_PATH", "LEGION_RACE_MEMORY", "LEGION_TEST_IMAGES",
        }
        if not binary:
            generated.update(environment.get("LEGION_TOOL_FILES", "").split())
            generated.update(environment.get("LEGION_TOOL_DIRS", "").split())
        for key, expression in environment.items():
            if key in generated:
                continue
            bind = key.startswith(CLI_PREFIX) or key in RELATIVE or key in NON_EXECUTABLE or key in EXECUTABLE
            if not bind or not binary:
                if PATH_EXPRESSION.search(expression):
                    unbound[package].setdefault(key, target)
                continue
            standalone[package].add(key)
            name = STANDALONE_NAMES.get(key, key)
            if os.environ.get(key) or os.environ.get(name):
                continue
            matches = list(RUNFILE.finditer(expression))
            if not matches or ":".join(match[0] for match in matches) != expression:
                errors[package].append(f"{target}: the Job cannot bind {key} from {expression!r}.")
                continue
            labels = tuple(absolute(match[1], package[2:]) for match in matches)
            missing = [label for label in labels if label not in data]
            if missing:
                errors[package].append(f"{target} names {', '.join(missing)} for {key} but does not include it in data.")
                continue
            catalogs[package][name].add(labels)
    for package, variables in sorted(unbound.items()):
        omitted = [f"{key} ({target})" for key, target in sorted(variables.items()) if key not in standalone[package]]
        if omitted:
            notices.append(f"{package} declares runfile variables the Job does not bind outside Bazel: "
                           + ", ".join(omitted))
    if CLI in packages and not any(key.startswith(CLI_PREFIX) for key in standalone[CLI]):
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


class FixtureBinding(NamedTuple):
    variables: dict[str, tuple[str, ...]]
    targets: list[str]
    errors: list[str]


def step_binding(packages, catalogs, errors_by_package):
    choices = defaultdict(set)
    errors = []
    for package in packages:
        errors.extend(errors_by_package.get(package, ()))
        for key, labels in catalogs.get(package, {}).items():
            choices[key].update(labels)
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
        mode = os.R_OK if key in NON_EXECUTABLE else os.X_OK
        unusable = [(label, path) for label in labels
                    if (path := paths.get(label)) is None or not path.is_file() or not os.access(path, mode)]
        if unusable:
            locations = ", ".join(f"{label}: {path}" if path is not None else label for label, path in unusable)
            errors.append(f"Bazel did not produce the required files for {key} ({locations}).")
            continue
        outputs = [paths[label] for label in labels]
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


def stage_change_base(snapshots):
    stage = Path("bazel/stage-change-base.py")
    if os.environ.get("LEGION_BASE_SHA") and not os.environ.get("LEGION_BASE_SNAPSHOTS") and stage.is_file():
        # Use the tested checkout's producer and declarations, not the job driver's revision.
        subprocess.run([sys.executable, stage, "--fetch-missing-blobs",
                        "--repository", "dispatch_migrations_base",
                        os.environ["LEGION_BASE_SHA"], snapshots], check=True)
        os.environ["LEGION_BASE_SNAPSHOTS"] = str(snapshots)


def prepare(directory, config, daemon_helper):
    flags = downloader_flags()
    groups = step_packages(config["steps"])
    packages = {label for group in groups for label in group.values() if label is not None}
    patterns = [f"{package}:*" for package in sorted(packages)
                if any((Path(package[2:]) / file).is_file() for file in ("BUILD.bazel", "BUILD"))]
    graph = (RuleGraph.load(pattern="set(" + " ".join(map(json.dumps, patterns)) + ")",
                            startup_flags=("--batch",)) if patterns else RuleGraph(()))
    by_package = selectors(graph, nats=config.get("nats", False))
    notices = []
    catalogs, errors_by_package = fixture_labels(graph, packages, notices)
    bindings, route_digests = [], []
    for n, group in enumerate(groups, start=1):
        data = json.dumps({name: by_package.get(label) for name, label in group.items()}).encode()
        (directory / f"{n}.routes").write_bytes(data)
        route_digests.append(hashlib.sha256(data).hexdigest())
        selected = sorted({label for label in group.values() if label is not None})
        bindings.append(step_binding(selected, catalogs, errors_by_package))
    batches = fixture_batches(bindings)
    paths, root = {}, None
    failed = {}
    if batches:
        if config.get("race"):
            flags.append("--config=race")
        bazel = [os.environ.get("BAZEL", "bazel"), "--batch"]
        migration = {label for binding in bindings
                     for label in binding.variables.get("DISPATCH_MIGRATION_BASE_STATE", ())}
        for targets in batches.values():
            try:
                if migration.intersection(targets):
                    stage_change_base(directory / "change-base")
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
    (directory / "notice").write_text("".join(f"{notice}\n" for notice in notices))


if __name__ == "__main__":
    try:
        if sys.argv[1] == "--select":
            _, _, routes, manifest = sys.argv
            data = Path(routes).read_bytes()
            expected = json.loads(Path(manifest).read_text())["routes_sha256"]
            if hashlib.sha256(data).hexdigest() != expected:
                raise ValueError(f"Test selection at {routes} differs from what the fixture builder prepared.")
            print(json.dumps(select(json.loads(data), json.load(sys.stdin))))
        else:
            print("Preparing Go test fixtures and reading Bazel test rules.", file=sys.stderr)
            prepare(Path(sys.argv[1]).resolve(), json.loads(Path(sys.argv[2]).read_text()), sys.argv[3])
            print("Go test fixture preparation finished.", file=sys.stderr)
    except QueryFailed as error:
        print(error.stderr, file=sys.stderr, end="")
        sys.exit(str(error))
    except (OSError, ValueError) as error:
        sys.exit(str(error))
