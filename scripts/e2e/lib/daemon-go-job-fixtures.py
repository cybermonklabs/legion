#!/usr/bin/env python3
"""Build the Go Job's Legion CLI fixtures from the tested checkout."""

import json
import os
import re
import subprocess
import sys
from pathlib import Path

TOOLS = Path(__file__).resolve().parents[3]
sys.path[:0] = [str(TOOLS / ".github/scripts"), str(TOOLS / "bazel")]
from bazel_patterns import QueryFailed, RuleGraph, query_lines
from go_name_lists import absolute, env_of

PACKAGE = "packages/daemon/cmd/legion"
TARGET = f"//{PACKAGE}:legion_test"
PREFIX = "LEGION_TEST_FIXTURE_"
STARTUP = ("--batch",)
LOCKFILE = "--lockfile_mode=error"


def main_label(label):
    for prefix in ("@@//", "@//"):
        if label.startswith(prefix):
            return "//" + label[len(prefix):]
    return label


def fixture_bindings():
    graph = RuleGraph(query_lines(
        TARGET, "streamed_jsonproto", (*RuleGraph.FLAGS, LOCKFILE), startup_flags=STARTUP
    ))
    rule = next((rule for label, rule in graph.rules.items() if main_label(label) == TARGET), None)
    if rule is None:
        raise ValueError(f"Bazel query did not return {TARGET}")
    bindings = {}
    for key, value in env_of(rule.attrs).items():
        if not key.startswith(PREFIX):
            continue
        match = re.fullmatch(r"\$\(rlocationpath ([^\s()]+)\)", value)
        if not match:
            raise ValueError(f"{TARGET}: cannot read {key}={value!r}; expected one $(rlocationpath <label>)")
        bindings[key] = absolute(main_label(match[1]), PACKAGE)
    return bindings


def build_fixtures(race):
    # Other Bazel versions need the writable scratch home, not the image's read-only cache.
    home = Path("/opt/bazelisk")
    version_file = Path(".bazelversion")
    if version_file.is_file():
        version = version_file.read_text().strip()
        machine = os.uname().machine
        arch = {"aarch64": "arm64", "amd64": "x86_64"}.get(machine, machine)
        if version and "/" not in version:
            metadata = home / "downloads/metadata/bazelbuild" / f"bazel-{version}-linux-{arch}"
            if metadata.is_file():
                os.environ.setdefault("BAZELISK_HOME", str(home))
    bindings = fixture_bindings()
    if not bindings:
        print(f"{TARGET} declares no {PREFIX} variables", file=sys.stderr)
        return []

    bazel = [os.environ.get("BAZEL", "bazel"), *STARTUP]
    flags = [LOCKFILE, "--spawn_strategy=local"]
    if race:
        flags.append("--config=race")
    targets = sorted(set(bindings.values()))
    print(f"Building {len(targets)} cmd/legion test fixtures with Bazel", file=sys.stderr)
    subprocess.run([*bazel, "build", *flags, *targets], check=True, stdout=sys.stderr)
    root = Path(subprocess.check_output([*bazel, "info", LOCKFILE, "execution_root"], text=True).strip())
    outputs = subprocess.check_output([
        *bazel, "cquery", *flags, "--output=starlark",
        '--starlark:expr=str(target.label) + "\\t" + (providers(target)["DefaultInfo"].files_to_run.executable.path if providers(target)["DefaultInfo"].files_to_run.executable else "")',
        f"set({' '.join(map(json.dumps, targets))})",
    ], text=True)
    paths = {}
    for line in outputs.splitlines():
        label, _, path = line.partition("\t")
        if path:
            paths[main_label(label)] = root / path
    assignments = []
    for key, label in bindings.items():
        path = paths.get(label)
        if path is None or not path.is_absolute() or not path.is_file() or not os.access(path, os.X_OK):
            raise ValueError(f"{TARGET}: {key} names {label}, but Bazel provided no executable")
        assignments.append(f"{key}={path}")
    return assignments


if __name__ == "__main__":
    try:
        for assignment in build_fixtures(sys.argv[1] == "true"):
            print(assignment)
    except QueryFailed as error:
        if error.stderr:
            print(error.stderr, file=sys.stderr, end="" if error.stderr.endswith("\n") else "\n")
        sys.exit(str(error))
    except subprocess.CalledProcessError as error:
        sys.exit(f"Bazel {error.cmd[2]} exited {error.returncode}")
    except (OSError, ValueError) as error:
        sys.exit(str(error))
