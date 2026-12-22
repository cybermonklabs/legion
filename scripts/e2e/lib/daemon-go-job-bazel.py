"""Choose the Job's PostgreSQL servers from Bazel's evaluated rule attributes."""

import json
import os
import re
import subprocess
import sys
from pathlib import Path

SERVER = "//bazel/postgres:server_pg_stat"


def resolve(root, steps):
    resolved = {}
    go_env = dict(os.environ, GOWORK="auto", GOOS="linux", GOARCH="amd64", CGO_ENABLED="1",
                  GOFLAGS="-mod=readonly")
    for step in steps:
        module = root / step["dir"]
        packages = {}
        for spec in step["packages"]:
            key = (module, spec)
            if key not in resolved:
                result = subprocess.run(
                    ["go", "-C", str(module), "list", "-find", "-f", "{{.Dir}}", spec],
                    env=go_env, text=True, stdout=subprocess.PIPE, check=False,
                )
                directories = result.stdout.splitlines()
                if result.returncode or len(directories) != 1:
                    sys.exit(f"cannot resolve Go package {spec!r} in {step['dir']}")
                path = Path(directories[0]).resolve()
                if not path.is_relative_to(root):
                    sys.exit(f"Go package {spec!r} in {step['dir']} resolves outside the checkout")
                label = path.relative_to(root).as_posix().removeprefix("./")
                if label == ".":
                    label = ""
                if not re.fullmatch(r"[A-Za-z0-9_./+-]*", label):
                    sys.exit(f"Go package {spec!r} has unsupported Bazel package path {label!r}")
                relative = os.path.relpath(path, module)
                if relative != "." and not relative.startswith("../"):
                    relative = "./" + relative
                resolved[key] = (label, relative)
            label, relative = resolved[key]
            packages.setdefault(label, (relative, spec))
        step["packages"] = packages
    return steps


def query(steps):
    paths = set().union(*(step["packages"] for step in steps))
    labels = " ".join(f'"//{path}:*"' for path in sorted(paths))
    return f'kind("test rule$", set({labels})) + {SERVER}'


def attribute(name, attrs, field, key):
    attr = attrs.get(field, {})
    if attr.get("type") == "SELECTOR_LIST" or "selectorList" in attr:
        sys.exit(f"{name}: {field} uses select(); the Go Job cannot choose a Bazel configuration")
    return attr.get(key, [])


def selected_tests(name, args):
    # Bazel leaves its $$ escape for the execution-time expansion of args.
    try:
        pattern = args[args.index("-test.run") + 1]
    except (ValueError, IndexError):
        pattern = ""
    match = re.fullmatch(r"\^\((Test\w*(?:\|Test\w*)*)\)\$\$?", pattern, re.ASCII)
    if not match:
        sys.exit(f"cannot read the tests of {name}, which runs on the pg_stat server")
    return match[1].split("|")


def settings(args):
    if len(args) % 2 or any(flag != "-c" for flag in args[::2]) or any(
        "=" not in setting for setting in args[1::2]
    ):
        sys.exit("expected -c <name>=<value> PostgreSQL arguments")
    return args[1::2]


def route(steps, rules, command):
    pg_stat = {}
    overrides = None
    for line in rules:
        rule = json.loads(line).get("rule")
        if not rule:
            continue
        name = rule["name"]
        attrs = {attr["name"]: attr for attr in rule.get("attribute", [])}
        if name == SERVER:
            overrides = settings(attribute(name, attrs, "args", "stringListValue"))
            continue
        pkg = name.removeprefix("//").split(":", 1)[0]
        tests = pg_stat.setdefault(pkg, set())
        for entry in attribute(name, attrs, "env", "stringDictValue"):
            if entry["key"] != "DISPATCH_TEST_DATABASE_URL_FROM":
                continue
            if entry["value"] != "DISPATCH_PG_STAT_DATABASE_URL":
                sys.exit(f"{name}: unsupported DISPATCH_TEST_DATABASE_URL_FROM={entry['value']!r}")
            tests.update(selected_tests(name, attribute(name, attrs, "args", "stringListValue")))
    if overrides is None:
        sys.exit(f"Bazel returned no rule for {SERVER}")
    program, *args = command.split()
    if program != "postgres":
        sys.exit("postgres-service-settings.sh did not print a postgres command")
    ordinary = settings(args)
    combined = dict(setting.split("=", 1) for setting in ordinary + overrides)
    routed = []
    for step in steps:
        groups = {}
        for pkg, (relative, spec) in step["packages"].items():
            if pkg not in pg_stat:
                sys.exit(f"Bazel returned no test rules for Go package {spec!r} (//{pkg}:*)")
            ordinary_tests, stat_tests = [], []
            for name in step["tests"]:
                (stat_tests if name in pg_stat[pkg] else ordinary_tests).append(name)
            for stat, tests in ((False, ordinary_tests), (True, stat_tests)):
                if tests:
                    groups.setdefault((stat, tuple(tests)), []).append(relative)
        # The ordinary server still runs first. Only packages with identical routes and test
        # lists can share a go test invocation.
        for (stat, tests), packages in sorted(groups.items(), key=lambda item: item[0][0]):
            result = dict(dir=step["dir"], packages=packages, tests=list(tests))
            if stat:
                result["database"] = "pg_stat"
            routed.append(result)
    return dict(steps=routed, postgres_settings=ordinary,
                postgres_pg_stat_settings=[f"{key}={value}" for key, value in combined.items()])


mode, *args = sys.argv[1:]
if mode == "query":
    root, step_file, resolved_file = args
    steps = resolve(Path(root).resolve(), json.loads(Path(step_file).read_text()))
    Path(resolved_file).write_text(json.dumps(steps))
    print(query(steps))
else:
    step_file, rule_file, command = args
    with open(rule_file) as rules:
        print(json.dumps(route(json.loads(Path(step_file).read_text()), rules, command)))
