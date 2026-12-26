"""Prepare the Bazel inputs and capability limits of the Job's Go test steps."""

import json
import os
import re
import signal
import subprocess
import sys
from collections import defaultdict
from pathlib import Path
from typing import NamedTuple

TOOLS = Path(__file__).resolve().parents[3]
sys.path[:0] = [str(TOOLS / "bazel"), str(TOOLS / "bazel/go")]
from bazel_patterns import QueryFailed, RuleGraph, values  # noqa: E402
from daemon_go_job_test_selection import select, selectors  # noqa: E402
from go_name_lists import env_of  # noqa: E402

CLI = "//packages/daemon/cmd/legion"
CLI_PREFIX = "LEGION_TEST_FIXTURE_"
STAGED_DOWNLOADER_CONFIG = TOOLS / ".github/actions/setup-bazel/downloader.cfg"
# Under gVisor, Zig links that share one cache can block forever on its lock files.
# A relative cache prefix resolves in each sandboxed link's own directory.
ZIG_LINK_CACHE = ["--repo_env=HERMETIC_CC_TOOLCHAIN_CACHE_PREFIX=.zig-cache",
                  "--strategy=GoLink=processwrapper-sandbox"]

CHANGE_BASES = {"DISPATCH_MIGRATION_BASE_STATE": "dispatch_migrations_base",
                "DAEMON_MIGRATION_BASE_STATE": "daemon_migrations_base"}
RELATIVE = {"LEGION_TEST_POSTGRES16", "LEGION_TEST_POSTGRES18", "LEGION_TEST_PGBOUNCER"} | set(CHANGE_BASES)
NON_EXECUTABLE = {"LEGION_TEST_DISPATCH_JS"} | set(CHANGE_BASES)
STANDALONE_NAMES = {"GH_PILOT_TEST_RUNFILES": "GH_PILOT_TEST_BIN", "QUALITY_TEST_BINARY_RUNFILE": "QUALITY_TEST_BINARY"}
EXECUTABLE = {"LEGION_TEST_BUILT_LEGION"} | set(STANDALONE_NAMES)
RUNFILE = re.compile(r"\$\(rlocationpath\s+([^\s)]+)\)")
BUILD_TIMEOUT = 1800
BAZEL_TIMEOUT = 300
STOP_TIMEOUT = 60


class Notices(list):
    def __init__(self, path):
        super().__init__()
        self.path = path
        path.write_text("")

    def append(self, notice):
        super().append(notice)
        self.path.write_text(" ".join(dict.fromkeys(self)) + "\n")


def step_packages(steps):
    root = Path.cwd()
    known = {}
    groups = []
    for step in steps:
        if "script" in step:
            groups.append({})
            continue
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


def runfile_label(label, package):
    if label.startswith(("@//", "@@//")):
        label = label[label.index("//"):]
    if not label.startswith(("//", "@")):
        return f"{package}:{label.removeprefix(':')}"
    repository, separator, path = label.partition("//")
    if not separator:
        return f"{label}//:{label.lstrip('@')}"
    if ":" in path:
        return label
    return f"{label}:{path.rsplit('/', 1)[-1] or repository.lstrip('@')}"


def fixture_labels(graph, packages, notices):
    catalogs = defaultdict(lambda: defaultdict(set))
    errors = defaultdict(list)
    cli_declared = False
    for target, rule in sorted(graph.rules.items()):
        package = target.split(":", 1)[0]
        if package not in packages or rule.kind not in {"go_test", "go_test_binary"}:
            continue
        data = {runfile_label(label, package) for label in values(rule.attrs.get("data"))}
        for key, expression in env_of(rule.attrs).items():
            if not (key.startswith(CLI_PREFIX) or key in RELATIVE or key in NON_EXECUTABLE or key in EXECUTABLE):
                continue
            cli_declared |= package == CLI and key.startswith(CLI_PREFIX)
            name = STANDALONE_NAMES.get(key, key)
            matches = list(RUNFILE.finditer(expression))
            if not matches or ":".join(match[0] for match in matches) != expression:
                errors[package].append(f"{target}: the Job cannot bind {key} from {expression!r}.")
                continue
            labels = tuple(runfile_label(match[1], package) for match in matches)
            missing = [label for label in labels if label not in data]
            if missing:
                errors[package].append(f"{target} names {', '.join(missing)} for {key} but does not include it in data.")
                continue
            catalogs[package][name].add(labels)
    if CLI in packages and not cli_declared:
        notices.append("legion_test declares no LEGION_TEST_FIXTURE_* variables, so the Job builds no CLI fixtures.")
    return catalogs, errors


def bazel_info(bazel, key):
    try:
        answer = subprocess.run([*bazel, "info", key], stdout=subprocess.PIPE, text=True, check=True,
                                timeout=BAZEL_TIMEOUT).stdout.strip()
    except (OSError, subprocess.SubprocessError):
        return None
    return answer or None


def bazel_output(command):
    try:
        return subprocess.run(command, stdout=subprocess.PIPE, text=True, check=False,
                              timeout=BAZEL_TIMEOUT).stdout
    except subprocess.TimeoutExpired:
        return ""


def stop_server(bazel, output_base, notices):
    try:
        subprocess.run([*bazel, "shutdown"], stdout=sys.stderr, check=False, timeout=STOP_TIMEOUT)
        return
    except OSError:
        return
    except subprocess.TimeoutExpired:
        pass
    if output_base is None:
        return
    try:
        pid = int((Path(output_base) / "server" / "server.pid.txt").read_text())
    except (OSError, ValueError):
        return
    marker = f"--output_base={output_base}".encode()
    try:
        command_line = Path(f"/proc/{pid}/cmdline").read_bytes().split(b"\0") if pid > 0 else []
    except OSError:
        command_line = []
    if marker not in command_line:
        notices.append(f"Bazel's server did not stop, and the Job killed nothing: process {pid}, which "
                       f"{output_base}/server/server.pid.txt names, has no {marker.decode()} argument.")
        return
    try:
        os.kill(pid, signal.SIGKILL)
    except OSError:
        pass


def run_build(bazel, command, phase, notices, output_base):
    client = subprocess.Popen(command, stdout=sys.stderr)
    try:
        status = client.wait(timeout=BUILD_TIMEOUT)
    except subprocess.TimeoutExpired:
        client.send_signal(signal.SIGINT)
        try:
            client.wait(timeout=STOP_TIMEOUT)
        except subprocess.TimeoutExpired:
            client.kill()
            client.wait()
        notices.append(f"Bazel's {phase} build of the fixtures did not finish in {BUILD_TIMEOUT} s and was stopped.")
        stop_server(bazel, output_base, notices)
        return 124
    if status:
        notices.append(f"Bazel's {phase} build of the fixtures exited {status}; "
                       "a fixture it did not build may be missing or left from an earlier build.")
    return status


def build_outputs(bazel, config, targets, notices, output_base=None):
    if output_base is None:
        output_base = bazel_info(bazel, "output_base")
    print(f"Building Bazel fixtures: {', '.join(targets)}", file=sys.stderr)
    build = [*bazel, "build", *config, "--spawn_strategy=local", "--keep_going"]
    statuses = [run_build(bazel, [*build, "--output_groups=compilation_outputs", *targets], "parallel",
                          notices, output_base),
                run_build(bazel, [*build, "--jobs=1", *targets], "one-at-a-time", notices, output_base)]
    print("Finding the built fixture files.", file=sys.stderr)
    wanted = "set(" + " ".join(map(json.dumps, targets)) + ")"

    expr = '"\\t".join([str(target.label)] + [file.path for file in target.files.to_list()])'
    cquery = [*bazel, "cquery", *config, "--keep_going"]
    files = bazel_output([*cquery, "--output=starlark", f"--starlark:expr={expr}", wanted])
    execution_root = bazel_info(bazel, "execution_root")
    if execution_root is None or output_base is None:
        raise ValueError("Bazel did not report an execution root and output base.")
    execroot = Path(execution_root)
    output_base = Path(output_base).resolve(strict=True)
    by_label = {}
    for row in files.splitlines():
        label, *outputs = row.split("\t")
        by_label[label.removeprefix("@@")] = outputs
    paths = {}
    for label in targets:
        outputs = by_label.get(label)
        if outputs is None:
            outputs = bazel_output([*cquery, "--output=files", label]).splitlines()
        candidates = (execroot / name for name in outputs)
        matches = [path.resolve(strict=True) for path in candidates if path.exists()]
        if len(matches) == 1:
            paths[label] = matches[0]
    if any(statuses):
        raise ValueError(f"Bazel build exited with status {[status for status in statuses if status][-1]}.")
    return paths, output_base


class SuppliedFixture(NamedTuple):
    value: str
    packages: list[str]


class FixtureBinding(NamedTuple):
    variables: dict[str, tuple[str, ...]]
    supplied: dict[str, SuppliedFixture]
    targets: list[str]
    errors: list[str]


def step_binding(packages, catalogs, errors_by_package, overrides):
    choices = defaultdict(set)
    declaring_packages = defaultdict(list)
    errors = []
    for package in packages:
        errors.extend(errors_by_package.get(package, ()))
        for key, labels in catalogs.get(package, {}).items():
            choices[key].update(labels)
            declaring_packages[key].append(package)
    variables = {}
    supplied = {}
    targets = set()
    for key, choices_for_key in choices.items():
        labels = {label for choice in choices_for_key for label in choice}
        if key in overrides:
            variables[key] = tuple(sorted(labels))
            supplied[key] = SuppliedFixture(overrides[key], declaring_packages[key])
        elif len(choices_for_key) == 1:
            targets.update(labels)
            variables[key] = next(iter(choices_for_key))
        else:
            targets.update(labels)
            errors.append(f"The selected targets declare different runfiles for {key}: {', '.join(sorted(labels))}.")
    return FixtureBinding(variables, supplied, sorted(targets), errors)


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


def supplied_fixture_paths(key, value, packages, root):
    # Preserve the spelling that the caller-supplied value will have at execution.
    if key in RELATIVE:
        if not value or os.path.isabs(value) or ".." in value.split(os.sep):
            return []
        return [os.path.join(root, value)]
    parts = value.split(os.pathsep) if key == "GH_PILOT_TEST_BIN" else [value]
    if not all(parts):
        return []
    return [os.path.join(package[2:], part) for package in packages for part in parts]


def step_env(binding, paths, root, errors, daemon_helper):
    env = {}
    for key, labels in binding.variables.items():
        mode = os.R_OK if key in NON_EXECUTABLE else os.X_OK
        if (supplied := binding.supplied.get(key)) is not None:
            value = supplied.value
            if key == "QUALITY_TEST_BINARY" and not os.path.isabs(value):
                errors.append(f"The supplied {key}={value!r} must be an absolute path ({', '.join(labels)}).")
                continue
            runfiles_root = root or Path.cwd()
            candidates = supplied_fixture_paths(key, value, supplied.packages, runfiles_root)
            if not candidates or not all(os.path.isfile(path) and os.access(path, mode) for path in candidates):
                errors.append(f"The supplied {key}={value!r} does not name usable files ({', '.join(labels)}).")
                continue
            env[key] = value
            if key in RELATIVE:
                env["RUNFILES_DIR"] = runfiles_root
            continue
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


def stage_change_bases(snapshots, repositories):
    stage = Path("bazel/stage-change-base.py")
    if not os.environ.get("LEGION_BASE_SHA") or os.environ.get("LEGION_BASE_SNAPSHOTS") or not stage.is_file():
        return {}
    errors = {}
    snapshots.mkdir()
    for repository in sorted(repositories):
        staged = snapshots.with_name(f"{snapshots.name}.{repository}")
        try:
            # Use the tested checkout's producer and declarations, not the job driver's revision.
            subprocess.run([sys.executable, stage, "--fetch-missing-blobs",
                            "--repository", repository,
                            os.environ["LEGION_BASE_SHA"], staged], check=True)
            (staged / f"{repository}.tar").rename(snapshots / f"{repository}.tar")
        except (OSError, subprocess.CalledProcessError) as error:
            print(error, file=sys.stderr)
            errors[repository] = f"Could not stage the change base {repository}: {error}"
    os.environ["LEGION_BASE_SNAPSHOTS"] = str(snapshots)
    return errors


def stage_registry(directory):
    base = os.environ.get("LEGION_BASE_SHA")
    stage = Path("tools/moves/registry/stage-inputs.py")
    if not base or not stage.is_file():
        return
    head = subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()
    archive = directory / "registry-inputs.tar"
    subprocess.run([sys.executable, "-I", stage, base, head, "head", archive], check=True)
    os.environ.update(REGISTRY_HEAD_SHA=head, REGISTRY_MODE="head", LEGION_REGISTRY_SNAPSHOT=str(archive))


def prepare(directory, config, daemon_helper):
    flags = [*downloader_flags(), *ZIG_LINK_CACHE]
    groups = step_packages(config["steps"])
    packages = {label for group in groups for label in group.values() if label is not None}
    if "//tools/moves/registry" in packages:
        stage_registry(directory)
    patterns = [f"{package}:*" for package in sorted(packages)
                if any((Path(package[2:]) / file).is_file() for file in ("BUILD.bazel", "BUILD"))]
    graph = (RuleGraph.load(pattern="set(" + " ".join(map(json.dumps, patterns)) + ")",
                            startup_flags=("--batch",)) if patterns else RuleGraph(()))
    by_package = selectors(graph, nats=config.get("nats", False))
    notices = Notices(directory / "notice")
    catalogs, errors_by_package = fixture_labels(graph, packages, notices)
    overrides = {name: os.environ[key] for key, name in STANDALONE_NAMES.items() if key in os.environ}
    overrides.update(os.environ)
    bindings = []
    for n, group in enumerate(groups, start=1):
        routes = {name: by_package.get(label) for name, label in group.items()}
        (directory / f"{n}.routes").write_text(json.dumps(routes))
        selected = sorted({label for label in group.values() if label is not None})
        bindings.append(step_binding(selected, catalogs, errors_by_package, overrides))
    batches = fixture_batches(bindings)
    paths, root = {}, None
    failed = {}
    if batches:
        if config.get("race"):
            flags.append("--config=race")
        bazel = [os.environ.get("BAZEL", "bazel"), "--batch"]
        bases = {label: CHANGE_BASES[key] for binding in bindings if not binding.errors
                 for key in CHANGE_BASES if key not in binding.supplied for label in binding.variables.get(key, ())}
        unstaged = stage_change_bases(directory / "change-base", set(bases.values())) if bases else {}
        for targets in batches.values():
            failed.update({label: unstaged[bases[label]] for label in targets if bases.get(label) in unstaged})
            targets = [label for label in targets if label not in failed]
            if not targets:
                continue
            try:
                outputs, root = build_outputs(bazel, flags, targets, notices)
                paths.update(outputs)
            except (OSError, ValueError, subprocess.CalledProcessError) as error:
                print(error, file=sys.stderr)
                failed.update(dict.fromkeys(targets, f"{', '.join(targets)}: {error}"))
    for n, binding in enumerate(bindings, start=1):
        errors = binding.errors + list(dict.fromkeys(failed[label] for label in binding.targets if label in failed))
        if not errors:
            helper = daemon_helper if config["steps"][n - 1].get("dir") == "packages/daemon" else ""
            try:
                env = step_env(binding, paths, root, errors, helper)
                if not errors:
                    (directory / f"{n}.env").write_bytes(env)
            except OSError as error:
                errors.append(f"Could not prepare the fixture environment: {error}")
        required = dict(binding.variables)
        relative_labels = sorted({label for key in RELATIVE for label in required.get(key, ())})
        if relative_labels:
            required["RUNFILES_DIR"] = relative_labels
        manifest = {"labels": binding.targets, "errors": errors, "required": required}
        (directory / f"{n}.fixtures.json").write_text(json.dumps(manifest))


if __name__ == "__main__":
    try:
        if sys.argv[1] == "--select":
            _, _, routes = sys.argv
            print(json.dumps(select(json.loads(Path(routes).read_text()), json.load(sys.stdin))))
        else:
            print("Preparing Go test fixtures and reading Bazel test rules.", file=sys.stderr)
            prepare(Path(sys.argv[1]).resolve(), json.loads(Path(sys.argv[2]).read_text()), sys.argv[3])
            print("Go test fixture preparation finished.", file=sys.stderr)
    except QueryFailed as error:
        print(error.stderr, file=sys.stderr, end="")
        sys.exit(str(error))
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        sys.exit(str(error))
