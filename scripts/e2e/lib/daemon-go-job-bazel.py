"""Choose the Job's PostgreSQL servers from Bazel's evaluated rule attributes."""

import json
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path

SERVER = "//bazel/postgres:server_pg_stat"


def go_environment():
    # Match the worker's compilation platform and do not let listing attach to a caller's
    # test database or broker from TestMain.
    env = dict(os.environ, GOWORK="auto", GOOS="linux", GOARCH="amd64", CGO_ENABLED="1",
               GOFLAGS="-mod=readonly")
    for key in ("DISPATCH_TEST_DATABASE_URL", "DISPATCH_TEST_DATABASE_URL_FROM",
                "DISPATCH_PG_STAT_DATABASE_URL", "BROKER_TEST_DATABASE_URL",
                "LEGION_TEST_PG_DSN", "LEGION_E2E_PG_DSN", "LEGION_TEST_NATS_URL",
                "LEGION_TEST_NATS_MONITOR_URL"):
        env.pop(key, None)
    return env


def relative_package(path, module):
    relative = os.path.relpath(path, module)
    return relative if relative == "." or relative.startswith("../") else "./" + relative


def local_paths(source, step_file):
    steps = json.loads(step_file.read_text())
    git = ["git", "-C", str(source)]
    entries = subprocess.check_output([*git, "ls-files", "--stage", "-z"]).split(b"\0")
    with tempfile.TemporaryDirectory(dir=step_file.parent) as directory:
        tree = Path(directory).resolve()
        worker_root = Path("/scratch/src")
        for entry in entries:
            if not entry.startswith(b"120000 "):
                continue
            header, name = entry.split(b"\t", 1)
            _, blob, _ = os.fsdecode(header).split()
            target = Path(os.fsdecode(subprocess.check_output([*git, "cat-file", "blob", blob])))
            if target.is_absolute():
                target = (tree / target.relative_to(worker_root) if target.is_relative_to(worker_root)
                          else tree.parent / "outside-checkout")
            link = tree / os.fsdecode(name)
            link.parent.mkdir(parents=True, exist_ok=True)
            link.symlink_to(target)
        expected = []
        for step in steps:
            module = tree / step["dir"]
            paths = {}
            for spec in step["packages"]:
                if spec not in (".", "..") and not spec.startswith(("./", "../")):
                    continue
                path = Path(os.path.normpath(module / spec)).resolve()
                if not path.is_relative_to(tree):
                    sys.exit(f"Go package {spec!r} in {step['dir']} resolves outside the checkout")
                paths[spec] = relative_package(path, module)
            expected.append(paths)
        return expected


def find_package(module, spec, go_env):
    result = subprocess.run(
        ["go", "-C", str(module), "list", "-find", "-json=Dir,ImportPath", spec],
        env=go_env, text=True, stdout=subprocess.PIPE, check=False,
    )
    if result.returncode:
        sys.exit(f"cannot resolve Go package {spec!r} in {module}")
    try:
        metadata = json.loads(result.stdout)
        return Path(metadata["Dir"]), metadata["ImportPath"]
    except (ValueError, KeyError, TypeError):
        sys.exit(f"go list returned no package for {spec!r} in {module}")


def reported_package(import_path, module):
    if import_path == module:
        return "."
    prefix = module + "/"
    return "./" + import_path.removeprefix(prefix) if import_path.startswith(prefix) else import_path


def resolve(root, steps):
    resolved = {}
    modules = {}
    go_env = go_environment()
    for step in steps:
        module = root / step["dir"]
        if module not in modules:
            metadata = subprocess.check_output(["go", "-C", str(module), "mod", "edit", "-json"], env=go_env)
            modules[module] = json.loads(metadata)["Module"]["Path"]
        packages = {}
        package_paths = {}
        for spec in step["packages"]:
            key = (module, spec)
            if key not in resolved:
                listed, import_path = find_package(module, spec, go_env)
                path = listed.resolve()
                if not path.is_relative_to(root):
                    sys.exit(f"Go package {spec!r} in {step['dir']} resolves outside the checkout")
                label = path.relative_to(root).as_posix().removeprefix("./")
                if label == ".":
                    label = ""
                if not re.fullmatch(r"[A-Za-z0-9_./+-]*", label):
                    sys.exit(f"Go package {spec!r} has unsupported Bazel package path {label!r}")
                relative = relative_package(path, module)
                if listed != path:
                    _, import_path = find_package(module, relative, go_env)
                resolved[key] = (label, relative, import_path)
            label, relative, import_path = resolved[key]
            packages.setdefault(label, dict(path=relative, spec=spec, import_path=import_path))
            package_paths[spec] = dict(path=relative, reported=reported_package(import_path, modules[module]))
        step["packages"] = packages
        step["package_paths"] = package_paths
    return steps


def patch_only_packages(root, paths, source, ref):
    """Find Go packages introduced by the patch that have no Bazel package."""
    added = set()
    for path in paths:
        if not path or any(os.path.lexists(root / path / build) for build in ("BUILD", "BUILD.bazel")):
            continue
        result = subprocess.run(
            ["git", "-C", str(source), "--literal-pathspecs",
             "ls-tree", "-rz", "--name-only", ref, "--", path],
            stdout=subprocess.PIPE, check=False,
        )
        if result.returncode:
            sys.exit(f"cannot check Go package //{path} in base commit {ref}")
        parent = os.fsencode(path)
        for entry in result.stdout.split(b"\0"):
            directory, _, basename = entry.rpartition(b"/")
            if directory == parent and (basename.endswith(b".go") or basename in (b"BUILD", b"BUILD.bazel")):
                break
        else:
            added.add(path)
    return added


def query(root, steps, source, ref, has_patch):
    paths = set().union(*(step["packages"] for step in steps))
    patch_only = patch_only_packages(root, paths, source, ref) if has_patch else set()
    for step in steps:
        for path in patch_only.intersection(step["packages"]):
            step["packages"][path]["probe_without_build"] = True
    labels = " ".join(f'"//{path}:*"' for path in sorted(paths - patch_only))
    if not labels:
        return SERVER
    return (f'let tests = kind("test rule$", set({labels})) in '
            f'$tests + labels(service, kind("^timed_service_test rule$", $tests)) + {SERVER}')


def attribute(name, attrs, field, key):
    attr = attrs.get(field, {})
    if attr.get("type") == "SELECTOR_LIST" or "selectorList" in attr:
        sys.exit(f"{name}: {field} uses select(); the Go Job cannot choose a Bazel configuration")
    return attr.get(key, [])


def selected_tests(name, args):
    # Bazel leaves its $$ escape for the execution-time expansion of args.
    filters = []
    for i, arg in enumerate(args):
        flag, equals, value = arg.partition("=")
        if flag in ("-test.run", "--test.run", "-run", "--run"):
            filters.append(value if equals else (args[i + 1] if i + 1 < len(args) else ""))
        if flag in ("-test.skip", "--test.skip", "-skip", "--skip"):
            sys.exit(f"{name}: Go skip filters are not supported for pg_stat routing")
    if len(filters) > 1:
        sys.exit(f"{name}: repeated Go run filters (-test.run or -run)")
    pattern = filters[0] if filters else ""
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


def report_list_failure(result, module):
    events = []
    for line in result.stdout.splitlines(keepends=True):
        try:
            events.append(json.loads(line))
        except json.JSONDecodeError:
            events.append({"Action": "output", "Output": line})
    failed = {event["Package"] for event in events
              if event.get("Action") == "fail" and event.get("Package")}
    failed_builds = {event["ImportPath"] for event in events
                     if event.get("Action") == "build-fail" and event.get("ImportPath")}
    # Compiler diagnostics can name a dependency, not the package whose test binary failed.
    # Keep those diagnostics as well as failed packages' test output, not successful censuses.
    for event in events:
        action = event.get("Action")
        if action == "build-output" or (
            action == "output" and (not event.get("Package") or event["Package"] in failed)
        ):
            sys.stderr.write(event.get("Output", ""))
    if packages := failed or failed_builds:
        sys.exit(f"go test -list failed for {', '.join(sorted(packages))}")
    sys.exit(f"go test -list exited {result.returncode} in {module} without naming a failed package")


def test_census(module, packages, race, cache):
    """List the real test binaries once per package and read Go's package-tagged output."""
    uncached = {pkg["import_path"]: pkg["path"] for pkg in packages.values()
                if (module, pkg["import_path"]) not in cache}
    if uncached:
        flags = ["-race"] if race else []
        result = subprocess.run(
            ["go", "-C", str(module), "test", "-json", *flags, "-list", "^Test[A-Za-z0-9_]*$",
             *uncached.values()],
            env=go_environment(), text=True, stdout=subprocess.PIPE, check=False,
        )
        if result.returncode:
            report_list_failure(result, module)
        lists = {name: set() for name in uncached}
        completed = set()
        for line in result.stdout.splitlines():
            event = json.loads(line)
            package = event.get("Package")
            if package not in lists:
                continue
            if event["Action"] in ("pass", "skip"):
                completed.add(package)
            if event["Action"] == "output":
                test = event.get("Output", "").removesuffix("\n")
                if re.fullmatch(r"Test[A-Za-z0-9_]*", test):
                    lists[package].add(test)
        if unlisted := uncached.keys() - completed:
            sys.exit(f"go test -list returned no result for {', '.join(sorted(unlisted))}")
        cache.update(((module, name), tests) for name, tests in lists.items())
    return {label: cache[module, pkg["import_path"]] for label, pkg in packages.items()}



def route(root, steps, rules, command, race):
    pg_stat = {}
    bun = set()
    attributes = {}
    service_by_test = {}
    for line in rules:
        rule = json.loads(line).get("rule")
        if not rule:
            continue
        name = rule["name"]
        attrs = {attr["name"]: attr for attr in rule.get("attribute", [])}
        attributes[name] = attrs
        if rule.get("ruleClass") == "timed_service_test":
            service_by_test[name] = attribute(name, attrs, "service", "stringValue")
    for test, service in service_by_test.items():
        if not isinstance(service, str) or service not in attributes:
            sys.exit(f"{test}: missing its evaluated service rule: {service!r}")
    service_targets = set(service_by_test.values())
    overrides = None
    for name, attrs in attributes.items():
        if name == SERVER:
            overrides = settings(attribute(name, attrs, "args", "stringListValue"))
            continue
        if name in service_targets:
            continue
        pkg = name.removeprefix("//").split(":", 1)[0]
        tests = pg_stat.setdefault(pkg, set())
        service = service_by_test.get(name, name)
        service_attrs = attributes[service]
        env = {entry["key"]: entry["value"]
               for entry in attribute(service, service_attrs, "env", "stringDictValue")}
        services = attribute(service, service_attrs, "services", "stringListValue")
        if "//bazel/postgres:server_bun" in services:
            bun.add(pkg)
        if "DISPATCH_TEST_DATABASE_URL_FROM" not in env:
            if SERVER in services or "postgres_pg_stat" in services:
                sys.exit(f"{name}: pg_stat service has no DISPATCH_TEST_DATABASE_URL_FROM")
            continue
        override = env["DISPATCH_TEST_DATABASE_URL_FROM"]
        if override != "DISPATCH_PG_STAT_DATABASE_URL":
            sys.exit(f"{name}: unsupported DISPATCH_TEST_DATABASE_URL_FROM={override!r}")
        tests.update(selected_tests(name, attribute(name, attrs, "args", "stringListValue")))
    if overrides is None:
        sys.exit(f"Bazel returned no rule for {SERVER}")
    program, *args = command.split()
    if program != "postgres":
        sys.exit("postgres-service-settings.sh did not print a postgres command")
    ordinary = settings(args)
    combined = dict(setting.split("=", 1) for setting in ordinary + overrides)
    routed = []
    cache = {}
    for request, step in enumerate(steps):
        packages = step["packages"]
        ordinary_without_bazel = set()
        for pkg, metadata in packages.items():
            if pkg in pg_stat:
                continue
            if not metadata.get("probe_without_build"):
                sys.exit(f"Bazel returned no test rules for Go package {metadata['spec']!r} (//{pkg}:*)")
            ordinary_without_bazel.add(metadata["path"])
        if step.get("whole_package"):
            pkg, metadata = next(iter(packages.items()))
            result = dict(request=request, dir=step["dir"], packages=[metadata["path"]], tests=[],
                          whole_package=True, pg_stat_tests=sorted(pg_stat.get(pkg, ())))
            if pkg in bun:
                result["database"] = "postgres_bun"
            if ordinary_without_bazel:
                result["ordinary_without_bazel"] = [metadata["path"]]
            routed.append(result)
            continue
        # One package needs no census: the Go Job already detects missing names there. For
        # several packages a test absent from one is not missing if another owns it.
        ownership = (test_census(root / step["dir"], packages, race, cache)
                     if len(packages) > 1 else {next(iter(packages)): set(step["tests"])})
        if missing := set(step["tests"]) - set().union(*ownership.values()):
            sys.exit(f"tests missing from all requested Go packages in {step['dir']}: {', '.join(sorted(missing))}")
        groups = {}
        for pkg, metadata in packages.items():
            ordinary_tests, stat_tests = [], []
            for name in step["tests"]:
                if name in ownership[pkg]:
                    (stat_tests if name in pg_stat.get(pkg, ()) else ordinary_tests).append(name)
            primary = "postgres_bun" if pkg in bun else "postgres"
            for database, tests in ((primary, ordinary_tests), ("pg_stat", stat_tests)):
                if tests:
                    groups.setdefault((database, tuple(tests)), []).append(metadata["path"])
        ordered = sorted(groups.items(), key=lambda item: item[0][0] == "pg_stat")
        signatures = {(pkg in bun, frozenset(pg_stat.get(pkg, ()))) for pkg in packages}
        if len(signatures) > 1:
            runs = [dict(database=database, packages=paths, tests=list(tests))
                    for (database, tests), paths in ordered]
            result = dict(request=request, dir=step["dir"], packages=[pkg["path"] for pkg in packages.values()],
                          tests=step["tests"], runs=runs)
            if ordinary_without_bazel:
                result["ordinary_without_bazel"] = [
                    path for path in result["packages"] if path in ordinary_without_bazel
                ]
            routed.append(result)
            continue
        for (database, tests), paths in ordered:
            result = dict(request=request, dir=step["dir"], packages=paths, tests=list(tests))
            if database != "postgres":
                result["database"] = database
            if probes := [path for path in paths if path in ordinary_without_bazel]:
                result["ordinary_without_bazel"] = probes
            routed.append(result)
    return dict(steps=routed, postgres_settings=ordinary,
                postgres_pg_stat_settings=[f"{key}={value}" for key, value in combined.items()])


def prepare(root, config):
    steps = resolve(root, config["steps"])
    expression = query(root, steps, root, config["ref"], config["patch_sha256"] != "none")
    try:
        with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8") as query_file:
            query_file.write(expression)
            query_file.flush()
            result = subprocess.run(
                [os.environ.get("BAZEL", "bazel"), "--batch", "query", f"--query_file={query_file.name}",
                 "--output=streamed_jsonproto", "--noproto:locations",
                 "--noproto:rule_inputs_and_outputs", "--noproto:flatten_selects",
                 "--proto:output_rule_attrs=env,args,service,services"],
                cwd=root, text=True, stdout=subprocess.PIPE, check=True,
            )
    except (OSError, subprocess.CalledProcessError) as error:
        for step in steps:
            for label, package in step["packages"].items():
                print(f"Go package {package['spec']}: //{label}:*", file=sys.stderr)
        sys.exit(f"cannot read evaluated Bazel test and PostgreSQL targets: {error}")
    config["package_paths"] = [step.pop("package_paths") for step in steps]
    config.update(route(root, steps, result.stdout.splitlines(), config.pop("postgres_command"), config["race"]))
    config["planned_steps"] = config["steps"]
    return config


if __name__ == "__main__":
    if sys.argv[1] == "local-paths":
        source, step_file = map(Path, sys.argv[2:])
        print(json.dumps(local_paths(source, step_file)))
    else:
        config_file, = sys.argv[1:]
        print(json.dumps(prepare(Path.cwd(), json.loads(Path(config_file).read_text()))))
