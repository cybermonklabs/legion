"""Choose the Job's PostgreSQL servers from Bazel's evaluated rule attributes."""

import json
import os
import re
import subprocess
import sys
from pathlib import Path

SERVER = "//bazel/postgres:server_pg_stat"


def go_environment(root, directory):
    # A caller's workspace and service URLs must not affect package selection or TestMain.
    workspace = next((str(parent / "go.work") for parent in (directory, *directory.parents)
                      if parent.is_relative_to(root) and (parent / "go.work").is_file()), "off")
    env = dict(os.environ, GOWORK=workspace, GOOS="linux", GOARCH="amd64", CGO_ENABLED="1",
               GOFLAGS="-mod=readonly")
    for key in ("DISPATCH_TEST_DATABASE_URL", "DISPATCH_TEST_DATABASE_URL_FROM",
                "DISPATCH_PG_STAT_DATABASE_URL", "BROKER_TEST_DATABASE_URL",
                "LEGION_TEST_PG_DSN", "LEGION_E2E_PG_DSN", "LEGION_TEST_NATS_URL",
                "LEGION_TEST_NATS_MONITOR_URL"):
        env.pop(key, None)
    return env


def product_of(label):
    for product in ("envoy", "daemon"):
        if label == f"packages/{product}" or label.startswith(f"packages/{product}/"):
            return product
    return "ordinary"


def go_tags(label):
    """The build tags of a package's tests: every test of the Envoy module builds with testhooks, none below its infra/ does."""
    infra = label == "packages/envoy/infra" or label.startswith("packages/envoy/infra/")
    return ("testhooks",) if product_of(label) == "envoy" and not infra else ()


def resolve(root, steps):
    resolved = {}
    for step in (step for step in steps if "script" not in step):
        module = root / step["dir"]
        go_env = go_environment(root, module)
        packages = {}
        for spec in step["packages"]:
            key = (module, spec)
            if key not in resolved:
                # An import path does not say whose package it is, so each lookup gives the tag that a package
                # of Envoy's tests can need. The lookup reads only where the package is.
                result = subprocess.run(
                    ["go", "-C", str(module), "list", "-find", "-tags=testhooks", "-json=Dir,ImportPath", spec],
                    env=go_env, text=True, stdout=subprocess.PIPE, check=False,
                )
                if result.returncode:
                    sys.exit(f"cannot resolve Go package {spec!r} in {step['dir']}")
                try:
                    metadata = json.loads(result.stdout)
                    path = Path(metadata["Dir"]).resolve()
                    import_path = metadata["ImportPath"]
                except (ValueError, KeyError, TypeError):
                    sys.exit(f"go list returned no package for {spec!r} in {step['dir']}")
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
                resolved[key] = (label, relative, import_path)
            label, relative, import_path = resolved[key]
            packages.setdefault(label, dict(path=relative, spec=spec, import_path=import_path,
                                            product=product_of(label), go_tags=go_tags(label)))
        step["packages"] = packages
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
    go_steps = [step for step in steps if "script" not in step]
    paths = set().union(*(step["packages"] for step in go_steps))
    patch_only = patch_only_packages(root, paths, source, ref) if has_patch else set()
    for step in go_steps:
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


def stamp_flags(root):
    """The flags of the checkout's nats-server stamp; an older checkout holds no helper and takes none."""
    helper = root / "packages/envoy/scripts/nats-server-stamp.sh"
    if not helper.is_file():
        return []
    return subprocess.run([str(helper)], text=True, stdout=subprocess.PIPE, check=False).stdout.splitlines()


def test_census(root, module, packages, build_flags, cache):
    """List the real test binaries once per package and read Go's package-tagged output."""
    uncached = {}
    for pkg in packages.values():
        if (module, pkg["import_path"]) not in cache:
            uncached.setdefault(tuple(pkg["go_tags"]), {})[pkg["import_path"]] = pkg["path"]
    for tags, paths in uncached.items():
        flags = [f"-tags={','.join(tags)}"] if tags else []
        result = subprocess.run(
            ["go", "-C", str(module), "test", "-json", *build_flags, *flags, "-list", "^Test[A-Za-z0-9_]*$", *paths.values()],
            env=go_environment(root, module), text=True, stdout=subprocess.PIPE, check=False,
        )
        if result.returncode:
            report_list_failure(result, module)
        lists = {name: set() for name in paths}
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
        if unlisted := paths.keys() - completed:
            sys.exit(f"go test -list returned no result for {', '.join(sorted(unlisted))}")
        cache.update(((module, name), tests) for name, tests in lists.items())
    return {label: cache[module, pkg["import_path"]] for label, pkg in packages.items()}


def described(result, packages, product):
    paths = set(result["packages"])
    result["product"] = product
    result["go_tags"] = next(iter(packages.values()))["go_tags"]
    result["package_metadata"] = {metadata["path"]: dict(dir=label, import_path=metadata["import_path"])
                                  for label, metadata in packages.items() if metadata["path"] in paths}
    return result


def product_steps(step, product, packages, ownership, pg_stat, bun, ordinary_without_bazel):
    product_tests = [name for name in step["tests"] if any(name in ownership[pkg] for pkg in packages)]
    if not product_tests:
        return []
    groups = {}
    for pkg, metadata in packages.items():
        ordinary_tests, stat_tests = [], []
        for name in product_tests:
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
        result = dict(dir=step["dir"], packages=[pkg["path"] for pkg in packages.values()],
                      tests=product_tests, runs=runs)
        if probes := [path for path in result["packages"] if path in ordinary_without_bazel]:
            result["ordinary_without_bazel"] = probes
        return [described(result, packages, product)]
    steps = []
    for (database, tests), paths in ordered:
        result = dict(dir=step["dir"], packages=paths, tests=list(tests))
        if database != "postgres":
            result["database"] = database
        if probes := [path for path in paths if path in ordinary_without_bazel]:
            result["ordinary_without_bazel"] = probes
        steps.append(described(result, packages, product))
    return steps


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
    build_flags = (["-race"] if race else []) + stamp_flags(root)
    for step in steps:
        if "script" in step:
            routed.append(step)
            continue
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
            result = dict(dir=step["dir"], packages=[metadata["path"]], tests=[],
                          whole_package=True, pg_stat_tests=sorted(pg_stat.get(pkg, ())))
            if pkg in bun:
                result["database"] = "postgres_bun"
            if ordinary_without_bazel:
                result["ordinary_without_bazel"] = [metadata["path"]]
            routed.append(described(result, packages, metadata["product"]))
            continue
        # One package needs no census: the Go Job already detects missing names there. For
        # several packages a test absent from one is not missing if another owns it.
        ownership = (test_census(root, root / step["dir"], packages, build_flags, cache)
                     if len(packages) > 1 else {next(iter(packages)): set(step["tests"])})
        if missing := set(step["tests"]) - set().union(*ownership.values()):
            sys.exit(f"tests missing from all requested Go packages in {step['dir']}: {', '.join(sorted(missing))}")
        # The runner builds a step's packages with one set of tags.
        parts = {}
        for pkg, metadata in packages.items():
            parts.setdefault((metadata["product"], *metadata["go_tags"]), {})[pkg] = metadata
        for (product, *_), part_packages in parts.items():
            routed.extend(product_steps(step, product, part_packages, ownership, pg_stat, bun,
                                        ordinary_without_bazel))
    return dict(steps=routed, postgres_settings=ordinary,
                postgres_pg_stat_settings=[f"{key}={value}" for key, value in combined.items()])


mode, *args = sys.argv[1:]
if mode == "query":
    root, step_file, resolved_file, source, ref, patched = args
    root = Path(root).resolve()
    steps = resolve(root, json.loads(Path(step_file).read_text()))
    expression = query(root, steps, source, ref, patched == "true")
    Path(resolved_file).write_text(json.dumps(steps))
    print(expression)
else:
    root, step_file, rule_file, command, race = args
    with open(rule_file) as rules:
        print(json.dumps(route(Path(root), json.loads(Path(step_file).read_text()), rules, command, race == "true")))
