"""Find the Bun sources a Bazel test runs and enumerate their named cases."""

import fnmatch
import json
import os
import re
import shlex
import subprocess
import sys
from pathlib import Path, PurePosixPath

from bazel_patterns import manifest_of


ONE_TEST = re.compile(r"bun[ \t]+test(?:[ \t]+[^\s;&|<>()`$'\"\\]+)*")
BLACKHOLE = "bash e2e/__tests__/with-blackhole-network.sh "
VALUE_FLAGS = frozenset(("--timeout", "--preload", "-t", "--test-name-pattern", "--path-ignore-patterns", "--timings", "--parallel", "--parallel-delay", "--max-concurrency", "--shard", "--seed"))


def command_words(command, manifest):
    if command[:2] == ["bun", "test"]:
        return command[2:]
    if len(command) < 3 or command[:2] != ["bun", "run"]:
        raise ValueError("expected one `bun test` or `bun run <test script>` command")
    # The manifest comes shaped (bazel_patterns.manifest_shape), so its scripts are an object of
    # strings or absent; a text no reader shaped, which only a caller of this function alone can
    # give, is passed over here rather than ending the run.
    shaped = manifest_of("a manifest", manifest)[0] or {}
    script = shaped.get("scripts", {}).get(command[2])
    if isinstance(script, str):
        script = script.removeprefix(BLACKHOLE)
    if not isinstance(script, str) or not ONE_TEST.fullmatch(script.strip()):
        raise ValueError(f"{command[2]!r} is not one literal bun test command")
    return shlex.split(script)[2:] + command[3:]



def track_words(words):
    """Bun's paths, path ignores, and preloads, not operands of other flags."""
    includes, excludes, preloads = [], [], []
    args = iter(words)
    for word in args:
        flag, equals, value = word.partition("=")
        if flag in VALUE_FLAGS and not equals:
            value = next(args, "")
        if flag == "--path-ignore-patterns":
            excludes.append(value)
        elif flag == "--preload":
            preloads.append(value)
        elif not word.startswith("-"):
            includes.append(word.lstrip("./"))
    return includes, excludes, preloads


def parse_sources(sources, compiler):
    if not sources:
        return {}
    raw = subprocess.check_output(
        ["node", str(Path(__file__).with_name("bun-sources.cjs")), str(compiler)],
        input=json.dumps(sources), text=True,
    )
    return json.loads(raw)


def typescript_compiler():
    local = Path("node_modules/typescript/lib/typescript.js")
    if os.environ.get("GITHUB_ACTIONS") != "true" and local.is_file():
        return local.resolve()
    bazel = os.environ.get("BAZEL", "bazel")
    subprocess.run([bazel, "build", "//bazel/bun:typescript"], check=True, stdout=sys.stderr)
    output = subprocess.check_output([bazel, "info", "bazel-bin"], text=True).strip()
    return Path(output) / "bazel/bun/typescript.cjs"


def tracked_files():
    args = ["ls-files", "-z"]
    return set(subprocess.check_output(["git", *args], text=True).rstrip("\0").split("\0")) - {""}

def expanded_bun_runner(graph, public):
    if graph.rules[public].kind != "timed_service_test":
        return public
    service, = graph.values(public, "service")
    if graph.rules[service].kind != "service_test_binary":
        raise ValueError(f"{service} is not the runner of {public}")
    return service


def runner_command(graph, runner, files):
    args = graph.values(runner, "args")
    directory = args[args.index("$(rlocationpath @bun//:bun)") + 2]
    manifest = str(PurePosixPath(directory) / "package.json")
    return directory, command_words(list(args[args.index("--") + 1:]), files.get(manifest, "{}"))



def applies(path, directory, words):
    rel = PurePosixPath(path)
    try:
        rel = str(rel.relative_to(PurePosixPath(directory)))
    except ValueError:
        return False
    includes, excludes, preloads = track_words(words)
    discovered = re.search(r"[._](?:test|spec)\.[cm]?[jt]sx?$", rel)
    picked = any(include in rel for include in includes) if includes else discovered
    return (picked or rel in preloads) and not any(fnmatch.fnmatch(rel, pattern) for pattern in excludes)
