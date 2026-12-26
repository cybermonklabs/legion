"""Prepare the Bazel inputs and capability limits of the Job's Go test steps."""

import json
import os
import re
import signal
import subprocess
import sys
from collections import defaultdict
from pathlib import Path

TOOLS = Path(__file__).resolve().parents[3]
sys.path[:0] = [str(TOOLS / "bazel"), str(TOOLS / "bazel/go")]
from bazel_patterns import QueryFailed, RuleGraph, values  # noqa: E402
from daemon_go_job_test_selection import select, selectors  # noqa: E402

CLI = "//packages/daemon/cmd/legion"
CLI_PREFIX = "LEGION_TEST_FIXTURE_"

RELATIVE = {"LEGION_TEST_POSTGRES16", "LEGION_TEST_POSTGRES18", "LEGION_TEST_PGBOUNCER", "DISPATCH_MIGRATION_BASE_STATE"}
NON_EXECUTABLE = {"LEGION_TEST_DISPATCH_JS", "DISPATCH_MIGRATION_BASE_STATE"}
STANDALONE_NAMES = {"GH_PILOT_TEST_RUNFILES": "GH_PILOT_TEST_BIN", "QUALITY_TEST_BINARY_RUNFILE": "QUALITY_TEST_BINARY"}
RUNFILE = re.compile(r"\$\(rlocationpath ([^\s)]+)\)")
BUILD_TIMEOUT = 1800
BAZEL_TIMEOUT = 300
STOP_TIMEOUT = 60


class Notices(list):
    def __init__(self, path):
        super().__init__()
        self.path = path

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
    relevant = packages & {CLI}
    cli_declared = False
    for test, rule in sorted(graph.rules.items()):
        if rule.kind not in ("go_test", "go_test_binary"):
            continue
        package = test.split(":", 1)[0]
        data = set(values(rule.attrs.get("data")))
        for entry in rule.attrs.get("env", {}).get("stringDictValue", []):
            key, expression = entry["key"], entry.get("value", "")
            if not (key.startswith(CLI_PREFIX) or key in RELATIVE or key in NON_EXECUTABLE or key in STANDALONE_NAMES):
                if package == CLI and RUNFILE.search(expression) and key not in os.environ:
                    notices.append(f"The Job has no standalone path for the Bazel runfile variable {key}.")
                continue
            cli_declared |= package == CLI and key.startswith(CLI_PREFIX)
            relevant.add(package)
            name = STANDALONE_NAMES.get(key, key)
            if key in os.environ or name in os.environ:
                continue
            matches = list(RUNFILE.finditer(expression))
            if not matches or ":".join(match[0] for match in matches) != expression:
                notices.append(f"{test} does not name Bazel runfiles for {key}.")
                continue
            labels = tuple(runfile_label(match[1], package) for match in matches)
            missing = [label for label in labels if label not in data]
            if missing:
                notices.append(f"{test} names {', '.join(missing)} for {key} but does not include it in data.")
                continue
            catalogs[package][name].add(labels)
    if CLI in packages and not cli_declared:
        notices.append("legion_test declares no LEGION_TEST_FIXTURE_* variables, so the Job builds no CLI fixtures. "
                       "It still runs the CLI tests.")
    return catalogs, relevant


def bazel_info(bazel, key):
    try:
        answer = subprocess.run([*bazel, "info", key], stdout=subprocess.PIPE, text=True, check=True,
                                timeout=BAZEL_TIMEOUT).stdout.strip()
    except (OSError, subprocess.SubprocessError):
        return None
    return answer or None


def bazel_output(command, env):
    try:
        return subprocess.run(command, stdout=subprocess.PIPE, text=True, check=False, env=env,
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


def run_build(bazel, command, phase, env, notices, output_base):
    client = subprocess.Popen(command, stdout=sys.stderr, env=env)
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
        return
    if status:
        notices.append(f"Bazel's {phase} build of the fixtures exited {status}; "
                       "a fixture it did not build may be missing or left from an earlier build.")


def build_outputs(bazel, config, targets, env, notices, output_base=None):
    if output_base is None:
        output_base = bazel_info(bazel, "output_base")
    build = [*bazel, "build", *config, "--spawn_strategy=local", "--keep_going"]
    run_build(bazel, [*build, "--output_groups=compilation_outputs", *targets], "parallel", env, notices, output_base)
    run_build(bazel, [*build, "--jobs=1", *targets], "one-at-a-time", env, notices, output_base)
    wanted = "set(" + " ".join(map(json.dumps, targets)) + ")"

    expr = '"\\t".join([str(target.label)] + [file.path for file in target.files.to_list()])'
    cquery = [*bazel, "cquery", *config, "--keep_going"]
    files = bazel_output([*cquery, "--output=starlark", f"--starlark:expr={expr}", wanted], env)
    execution_root = bazel_info(bazel, "execution_root")
    if execution_root is None:
        raise OSError("bazel info execution_root gave no answer")
    root = Path(execution_root)
    by_label = {}
    for row in files.splitlines():
        label, *outputs = row.split("\t")
        by_label[label.removeprefix("@@")] = outputs
    paths = {}
    for label in targets:
        outputs = by_label.get(label)
        if outputs is None:
            outputs = bazel_output([*cquery, "--output=files", label], env).splitlines()
        candidates = (root / name for name in outputs)
        matches = [path for path in candidates if path.exists()]
        if len(matches) == 1:
            paths[label] = matches[0]
    return paths, root


def step_bindings(groups, catalogs, notices):
    bindings = []
    for group in groups:
        choices = defaultdict(set)
        for package in sorted({label for label in group.values() if label is not None}):
            for key, labels in catalogs.get(package, {}).items():
                choices[key].update(labels)
        step = {}
        for key, labels in choices.items():
            if len(labels) == 1:
                step[key] = next(iter(labels))
            else:
                notices.append(f"The Job did not set {key} because the selected targets declare different runfiles: "
                               f"{', '.join(sorted({label for group in labels for label in group}))}.")
        bindings.append(step)
    return bindings


def step_env(step, paths, root, notices, daemon_helper):
    env = {}
    for key, labels in step.items():
        outputs = [paths.get(label) for label in labels]
        if any(path is None or (key not in NON_EXECUTABLE and not (path.is_file() and os.access(path, os.X_OK)))
               for path in outputs):
            notices.append(f"Bazel did not produce the required files for {key} ({', '.join(labels)}).")
            continue
        if key in RELATIVE:
            if len(outputs) != 1 or ".." in outputs[0].relative_to(root).parts:
                notices.append(f"{key} does not name one file inside the Bazel execution root.")
                continue
            env[key] = outputs[0].relative_to(root)
            env["RUNFILES_DIR"] = root
        else:
            env[key] = os.pathsep.join(map(str, outputs))
    if daemon_helper and "RUNFILES_DIR" in env:
        env["LEGION_TEST_NATS_IMAGE_HELPER"] = os.path.relpath(daemon_helper, env["RUNFILES_DIR"])
    return b"".join(f"{key}={value}\0".encode() for key, value in env.items())


def migration_build_env(ref, notices, snapshot_dir):
    env = os.environ.copy()
    if ref and not env.get("LEGION_BASE_SHA") and "CI_COMPARISON_KIND" not in env:
        base = subprocess.run(["git", "merge-base", ref, "refs/remotes/origin/main"],
                              stdout=subprocess.PIPE, text=True, check=False)
        if base.returncode == 0 and (commit := base.stdout.strip()) and commit != ref:
            env["LEGION_BASE_SHA"] = commit
        else:
            env["CI_COMPARISON_KIND"] = "none"
            if base.returncode != 0:
                notices.append("The Job could not find a change base in the tested checkout's history.")

    stage = Path("bazel/stage-change-base.py")
    if env.get("LEGION_BASE_SHA") and not env.get("LEGION_BASE_SNAPSHOTS") and stage.is_file():
        # Use the tested checkout's producer and declarations, not the job driver's revision.
        subprocess.run([sys.executable, stage, "--fetch-missing-blobs",
                        "--repository", "dispatch_migrations_base",
                        env["LEGION_BASE_SHA"], snapshot_dir], check=True)
        env["LEGION_BASE_SNAPSHOTS"] = str(snapshot_dir)
    return env


def prepare(directory, config, daemon_helper):
    groups = step_packages(config["steps"])
    packages = {label for group in groups for label in group.values() if label is not None}
    patterns = [f"{package}:*" for package in sorted(packages)
                if any((Path(package[2:]) / file).is_file() for file in ("BUILD.bazel", "BUILD"))]
    bazel = [os.environ.get("BAZEL", "bazel")]
    notices = Notices(directory / "notice")
    relevant = packages & {CLI}
    paths, root, output_base = {}, None, None
    bindings = [{} for _ in groups]
    try:
        graph = RuleGraph.load(pattern="set(" + " ".join(map(json.dumps, patterns)) + ")") if patterns else RuleGraph(())
        catalogs, relevant = fixture_labels(graph, packages, notices)
        try:
            by_package = selectors(graph, nats=config.get("nats", False))
        except ValueError as error:
            relevant = packages
            notices.append(f"The Job could not read the CI-only test selectors. It still runs the tests: {error}")
        else:
            for n, group in enumerate(groups, start=1):
                routes = {name: by_package.get(label, []) for name, label in group.items()}
                if any(any(rule["requires"].values()) for rules in routes.values() for rule in rules):
                    (directory / f"{n}.routes").write_text(json.dumps(routes))
        bindings = step_bindings(groups, catalogs, notices)
        targets = sorted({label for step in bindings for labels in step.values() for label in labels})
        if targets:
            env = migration_build_env(config.get("ref"), notices, directory / "change-base") if any(
                "DISPATCH_MIGRATION_BASE_STATE" in step for step in bindings) else None
            output_base = bazel_info(bazel, "output_base")
            paths, root = build_outputs(bazel, ["--config=race"] if config.get("race") else [], targets, env, notices,
                                        output_base)
    except QueryFailed as error:
        print(error.stderr, file=sys.stderr, end="")
        relevant = packages
        notices.append(f"Bazel could not read fixture declarations or CI-only test selectors: {error.reason}.")
    except (OSError, subprocess.SubprocessError) as error:
        print(error, file=sys.stderr)
        notices.append("Bazel could not locate the built fixtures. The fixture steps run without them.")
    finally:
        if patterns:
            stop_server(bazel, output_base, notices)
    for n, (group, step) in enumerate(zip(groups, bindings), start=1):
        if relevant.intersection(group.values()):
            helper = daemon_helper if config["steps"][n - 1]["dir"] == "packages/daemon" else ""
            (directory / f"{n}.env").write_bytes(step_env(step, paths, root, notices, helper))
    notice = " ".join(dict.fromkeys(notices))
    (directory / "notice").write_text(f"{notice}\n" if notice else "")


if __name__ == "__main__":
    if sys.argv[1] == "--select":
        print(json.dumps(select(json.loads(Path(sys.argv[2]).read_text()), json.load(sys.stdin))))
    else:
        prepare(Path(sys.argv[1]).resolve(), json.loads(Path(sys.argv[2]).read_text()), sys.argv[3])
