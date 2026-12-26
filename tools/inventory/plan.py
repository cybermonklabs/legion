"""The rule graph to one plan entry for each public Bazel test target.

The mapping of a public target to its inner Go binary, its variant and its Bun command is
`bazel/casecap`'s; this module calls it rather than reading the graph a second way.
"""

from pathlib import Path

from bazel_patterns import path_of
from casecap import bun_timeouts
from casecap.go_census import go_inputs, go_request
from casecap.graph import route, runners_of

CI_INNER = "ci-inner"
MANUAL = "manual"
SCHEMA = "legion.inventory.plan.v1"
GO_BINARIES = {"go_test", "go_test_binary"}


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


def bun_section(graph, label, files, root):
    """The Bun command's directory and the tracked repository files it runs. A runner that runs
    `bun run <script>` names its command only in the package.json of its directory, so the
    manifests are read from the tree rather than left empty."""
    runner = bun_timeouts.expanded_bun_runner(graph, label)
    manifests = {}
    for path in files:
        if path.rsplit("/", 1)[-1] == "package.json":
            try:
                manifests[path] = (root / path).read_text()
            except OSError:
                continue
    directory, words = bun_timeouts.runner_command(graph, runner, manifests)
    return {
        "directory": directory,
        "files": sorted(path for path in files if bun_timeouts.applies(path, directory, words)),
    }


def entry(graph, label, architecture, files, root):
    """One plan entry: the label, its runner and the sections that runner needs."""
    unknown = []
    found = {"label": label, "runner": "target", "unknown": unknown}
    try:
        chain = route(graph, label)
        runners = {kind for kind, _ in runners_of(graph, label, chain)}
    except (ValueError, KeyError) as error:
        unknown.append(f"{label}: cannot route the target: {error}")
        return found
    if runners == {"go", "bun"}:
        found["runner"] = "go+bun"
    elif runners:
        found["runner"] = next(iter(runners))
    if "go" in runners:
        try:
            request = go_request(graph, label, chain, architecture)
            if request is None:
                unknown.append(f"{label}: casecap identifies no Go variant of it")
            else:
                found["variant"] = request
                found["binary"] = go_binary(graph, label, chain, request)
        except (ValueError, KeyError) as error:
            unknown.append(f"{label}: cannot read its Go variant: {error}")
    if "bun" in runners:
        try:
            found["bun"] = bun_section(graph, label, files, root)
        except (ValueError, KeyError, IndexError) as error:
            unknown.append(f"{label}: cannot read its Bun command: {error}")
    return found


def plan(graph, files, *, targets=(), architecture="amd64", root=Path(".")):
    """The plan: one entry for each public test target, the exclusions with their reasons, the
    public targets a `--target` selection left out, and what could not be read. A plan with no
    target is UNKNOWN.

    `restricted` is what the selection narrowed the plan by: without it a plan of one target and
    a plan of the whole repository read alike, and an inventory made from either would hold a run
    to whatever its caller asked for. It is empty where nothing narrowed the plan."""
    public, excluded = public_tests(graph)
    unknown = []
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
    entries = [entry(graph, label, architecture, files, root) for label in public]
    if not entries:
        unknown.append("the plan names no target: nothing was enumerated")
    return {
        "schema": SCHEMA,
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
