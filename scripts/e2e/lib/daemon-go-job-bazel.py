"""Choose the Job's PostgreSQL servers from Bazel's evaluated rule attributes."""

import json
import posixpath
import re
import sys
from pathlib import Path

SERVER = "//bazel/postgres:server_pg_stat"


def packages(step):
    return {posixpath.normpath(step["dir"] + "/" + pkg) for pkg in step["packages"]}


def query(root, steps):
    paths = set().union(*(packages(step) for step in steps))
    labels = [f'"//{path}:*"' for path in sorted(paths)
              if any((root / path / name).is_file() for name in ("BUILD.bazel", "BUILD"))]
    return f'kind("test rule$", set({" ".join(labels)})) + {SERVER}' if labels else SERVER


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
        attrs = {attr["name"]: attr for attr in rule["attribute"]}
        args = attrs.get("args", {}).get("stringListValue", [])
        if name == SERVER:
            overrides = settings(args)
        elif any(
            entry["key"] == "DISPATCH_TEST_DATABASE_URL_FROM"
            and entry["value"] == "DISPATCH_PG_STAT_DATABASE_URL"
            for entry in attrs.get("env", {}).get("stringDictValue", [])
        ):
            pkg = name.removeprefix("//").split(":", 1)[0]
            pg_stat.setdefault(pkg, set()).update(selected_tests(name, args))
    if overrides is None:
        sys.exit(f"Bazel returned no rule for {SERVER}")
    program, *args = command.split()
    if program != "postgres":
        sys.exit("postgres-service-settings.sh did not print a postgres command")
    ordinary = settings(args)
    combined = dict(setting.split("=", 1) for setting in ordinary + overrides)
    routed = []
    for step in steps:
        pg_stat_tests = set().union(*(pg_stat.get(pkg, ()) for pkg in packages(step)))
        primary, stat = [], []
        for name in step["tests"]:
            (stat if name in pg_stat_tests else primary).append(name)
        if primary:
            routed.append(dict(step, tests=primary))
        if stat:
            routed.append(dict(step, tests=stat, database="pg_stat"))
    return dict(steps=routed, postgres_settings=ordinary,
                postgres_pg_stat_settings=[f"{key}={value}" for key, value in combined.items()])


mode, *args = sys.argv[1:]
if mode == "query":
    root, step_file = args
    print(query(Path(root), json.loads(Path(step_file).read_text())))
else:
    step_file, rule_file, command = args
    with open(rule_file) as rules:
        print(json.dumps(route(json.loads(Path(step_file).read_text()), rules, command)))
