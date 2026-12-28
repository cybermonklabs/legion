"""The rule graph to one plan entry for each public Bazel test target.

A target whose runner enumerates no case of its own is read by the file Bazel runs for it: the
one case of a report Bazel writes itself is named after that executable. A rule declares its
executable in its implementation, so `bazel query` does not hold it, and the entry takes it from
the configured graph, which `collect.sh` asks with the flags of the run it serves.
"""

import posixpath
import re
import shlex
from pathlib import Path

from bazel_patterns import path_of
from inventory import bun_sources
from inventory.go_census import GO_BINARIES, go_binaries, go_inputs, go_request
from inventory.routes import env_of, route

CI_INNER = "ci-inner"
MANUAL = "manual"
SCHEMA = "legion.inventory.plan.v1"


def public_tests(graph):
    """Each public test target, and each excluded one with its reason: a rule whose class ends in
    `_test`, less the inner tests a public test runs and the manual ones no wildcard selects."""
    public, excluded = [], []
    for label in sorted(graph.tests()):
        tags = set(graph.values(label, "tags"))
        if CI_INNER in tags:
            excluded.append({"label": label, "reason": "tagged ci-inner: its public test runs it"})
        elif MANUAL in tags:
            excluded.append({"label": label, "reason": "tagged manual: no wildcard selects it"})
        else:
            public.append(label)
    return public, excluded


def go_binary(graph, label, chain, request):
    """The inner test binary the variant describes: the rule of the chain whose Go sources are
    the files `go_request` reported, so that no second reading of the graph can disagree."""
    if graph.rules[label].kind == "go_test":
        return label
    data = {child for rule in chain for attr in ("srcs", "data") for child in graph.values(rule, attr)}
    found = sorted(
        child
        for child in data
        if child in graph.rules
        and graph.rules[child].kind in GO_BINARIES
        and list(dict.fromkeys(map(path_of, go_inputs(graph, child)))) == request["Files"]
    )
    if len(found) != 1:
        raise ValueError(f"the chain holds {len(found)} test binaries of the variant's sources")
    return found[0]


def name_filter(words, arguments):
    """The pattern of the Bun command's own `-t`, which chooses the cases the target runs as
    `-test.run` chooses a Go target's tests, or None where the command has none. A word of the
    rule's arguments still holds the quotes that Bazel takes off; a word of a script does not."""
    found = []
    rest = iter(words)
    for word in rest:
        flag, equals, value = word.partition("=")
        given = word
        if flag in bun_sources.VALUE_FLAGS and not equals:
            given = value = next(rest, "")
        if flag in ("-t", "--test-name-pattern"):
            found.append(shlex.split(value) if given in arguments else [value])
    if not found:
        return None
    if len(found) > 1 or len(found[0]) != 1:
        raise ValueError(f"its command does not give one name pattern: {found}")
    return found[0][0]


_BUN_TEST_FILE = re.compile(r"[._](?:test|spec)\.[cm]?[jt]sx?$")


def _named(path, directory, words):
    """Whether the Bun command names this file itself, and not a directory or a part of its path."""
    includes, _, _ = bun_sources.track_words(words)
    return any(posixpath.normpath(posixpath.join(directory, word)) == path for word in includes)


def bun_section(graph, label, files, root):
    """The Bun command's directory, its name filter and the tracked repository files it runs. A
    runner that runs `bun run <script>` names its command only in the package.json of its
    directory, so the manifests are read from the tree rather than left empty.

    Bun runs the test files it finds under the words of the command, and it finds those the rule
    gives the test: two targets can split a directory by their `srcs` under one command. A file
    whose name is no test file's runs only where the command names it in full."""
    runner = bun_sources.expanded_bun_runner(graph, label)
    manifests = {}
    for path in files:
        if path.rsplit("/", 1)[-1] == "package.json":
            try:
                manifests[path] = (root / path).read_text()
            except OSError:
                continue
    directory, words = bun_sources.runner_command(graph, runner, manifests)
    given = {held.removeprefix("//").replace(":", "/").lstrip("/")
             for held in graph.closure([label], graph.dependencies)}
    return {
        "directory": directory,
        "filter": name_filter(words, set(graph.values(runner, "args"))),
        "files": sorted(path for path in files if path in given
                        and bun_sources.applies(path, directory, words)
                        and (_BUN_TEST_FILE.search(path) or _named(path, directory, words))),
    }


def read_executables(path):
    """The executable of each test target, as `collect.sh` gathers it from the configured graph:
    one `<label>\\t<path in the runfiles tree>` a line. A row with no path names a target whose
    executable that graph did not give, which is no executable found."""
    rows = {}
    with open(path) as handle:
        for raw in handle:
            line = raw.rstrip("\n")
            if not line:
                continue
            label, tab, found = line.partition("\t")
            if not label or not tab:
                raise ValueError(f"{path}: a row is not <label>\\t<executable path>")
            label = label.removeprefix("@@").removeprefix("@")
            if rows.setdefault(label, found) != found:
                raise ValueError(f"{path}: {label} is given two executables, "
                                 f"{rows[label]} and {found}")
    return rows


def executable_of(label, executables, unknown):
    """The path of the file Bazel runs for a target, which names the one case of a report Bazel
    writes itself. None where nothing gathered it, which is named: the alternative is to take the
    name from the run under test, which is the run the inventory judges."""
    if executables is None:
        unknown.append(f"{label}: nothing gathered the executables of the configured graph, so "
                       "the case a report Bazel writes itself holds is derived from no rule")
        return None
    found = executables.get(label)
    if not found:
        unknown.append(f"{label}: the gathered executables name no file Bazel runs for it, so "
                       "the case a report Bazel writes itself holds is derived from no rule")
        return None
    return found


def shards_of(graph, label, unknown):
    """How many shards the rule asks Bazel to run it in, 0 where it asks for none. Bazel writes a
    report for each shard, and names the case of each after the shard it ran."""
    held = graph.rules[label].attrs.get("shard_count")
    if held is None:
        return 0
    if "intValue" not in held:
        unknown.append(f"{label}: the graph gives its shard_count no one value, so how many "
                       "reports Bazel writes for it is unread")
        return 0
    return max(0, held["intValue"])


def entry(graph, label, architecture, files, root, executables=None):
    """One plan entry: the label, its runner and the sections that runner needs."""
    unknown = []
    found = {"label": label, "runner": "target", "unknown": unknown}
    try:
        chain = route(graph, label)
        wrapper = "//bazel/go:wrapper.sh"
        bun = any("--junit" in graph.values(rule, "args") for rule in chain)
        go = graph.rules[label].kind == "go_test" or (
            bool(go_binaries(graph, chain)) and any(
                wrapper in graph.values(rule, "srcs") or wrapper in graph.values(rule, "data")
                or any(wrapper in word for word in graph.values(rule, "args"))
                or any(wrapper in value for value in env_of(graph, rule).values())
                for rule in chain
            )
        )
        runners = {kind for kind, enabled in (("go", go), ("bun", bun)) if enabled}
    except (ValueError, KeyError) as error:
        unknown.append(f"{label}: cannot route the target: {error}")
        found["executable"] = executable_of(label, executables, unknown)
        found["shards"] = shards_of(graph, label, unknown)
        return found
    if runners == {"go", "bun"}:
        found["runner"] = "go+bun"
    elif runners:
        found["runner"] = next(iter(runners))
    if "go" in runners:
        try:
            request = go_request(graph, label, chain, architecture)
            if request is None:
                unknown.append(f"{label}: the rule graph identifies no Go variant of it")
            else:
                found["variant"] = request
                found["binary"] = go_binary(graph, label, chain, request)
        except (ValueError, KeyError) as error:
            unknown.append(f"{label}: cannot read its Go variant: {error}")
    if "bun" in runners:
        try:
            found["bun"] = bun_section(graph, label, files, root)
            if not found["bun"]["files"]:
                unknown.append(f"{label}: its Bun command runs no tracked file, so no source "
                               "names a case of it")
        except (ValueError, KeyError, IndexError) as error:
            unknown.append(f"{label}: cannot read its Bun command: {error}")
    if found["runner"] == "target":
        found["executable"] = executable_of(label, executables, unknown)
        found["shards"] = shards_of(graph, label, unknown)
    return found


def plan(graph, files, *, targets=(), architecture="amd64", root=Path("."), executables=None,
         unread=(), commit=None):
    """The plan: one entry for each public test target, the exclusions with their reasons, the
    public targets a `--target` selection left out, and what could not be read. A plan with no
    target is UNKNOWN.

    `restricted` is what the selection narrowed the plan by: without it a plan of one target and
    a plan of the whole repository read alike, and an inventory made from either would hold a run
    to whatever its caller asked for. It is empty where nothing narrowed the plan.

    `executables` is the file Bazel runs for each test target, from the configured graph. It is
    None where nothing gathered it, and then every target whose runner enumerates no case of its
    own is UNKNOWN and named. `unread` is what the caller could not read."""
    public, excluded = public_tests(graph)
    unknown = list(unread)
    restricted = []
    if targets:
        named = []
        for label in targets:
            if label not in graph.rules:
                unknown.append(f"{label}: --target names no rule of the graph")
            elif label not in public:
                unknown.append(f"{label}: --target names a rule the plan excludes, or no test")
            else:
                named.append(label)
        restricted = sorted(set(public) - set(named))
        public = named
    entries = [entry(graph, label, architecture, files, root, executables) for label in public]
    if not entries:
        unknown.append("the plan names no target: nothing was enumerated")
    return {
        "schema": SCHEMA,
        "commit": commit,
        "targets": entries,
        "excluded": excluded,
        "restricted": restricted,
        "unknown": sorted(unknown),
    }


def bun_directories(document):
    """The directory each Bun target's runner runs in, by label. A Bun case's identity holds the
    path of its file in the repository, which a reader of a Bun report makes from that directory
    and the path Bun reports."""
    return {target["label"]: target["bun"]["directory"]
            for target in document.get("targets", [])
            if isinstance(target.get("bun"), dict) and "directory" in target["bun"]}


def problems(document):
    """Each item a non-pass plan is about, named."""
    lines = list(document["unknown"])
    for target in document["targets"]:
        lines.extend(target["unknown"])
    return lines


def complete(document):
    """Whether the plan names a target and every entry was read whole."""
    return bool(document["targets"]) and not problems(document)
