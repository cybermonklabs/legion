import argparse
from collections import defaultdict
from pathlib import Path
import re


OUTBOX = "//packages/envoy/internal/dispatch/outbox:"
LISTENER = "//packages/envoy/cmd/listener:"
GROUP = OUTBOX + "publish_order_model"
READS = "//tests/models:publish_order_model_reads"
REPLAYS = frozenset(OUTBOX + name for name in (
    "outbox_publish_order_model_test", "outbox_publish_order_delivery_model_test",
))
LISTENER_TEST = LISTENER + "listener_publish_order_delivery_model_test"
COMPILED = REPLAYS | {LISTENER_TEST}
FORMAL = frozenset(OUTBOX + "formal_model_publish_order" + suffix for suffix in (
    "", "_small", "_release", "_handover", "_lookup", "_delivery", "_role_service",
))
TYPECHECKS = frozenset(OUTBOX + "formal_model_publish_order" + suffix for suffix in (
    "_typecheck", "_lookup_typecheck", "_delivery_typecheck", "_delivery_scripted_typecheck",
    "_delivery_replay_typecheck", "_role_service_typecheck", "_role_service_scripted_typecheck",
))
MODELS = (
    "publish_order", "publish_order_test", "publish_order_session_test", "publish_order_release_test",
    "publish_order_handover_test", "publish_order_lookup_test", "publish_order_delivery",
    "publish_order_delivery_test", "publish_order_delivery_replay", "publish_order_role_service",
    "publish_order_role_service_test",
)
INPUTS = {"model_group": GROUP} | {
    name: OUTBOX + "publishorder/" + name + ".qnt" for name in MODELS
} | {
    "core_driver": OUTBOX + "publish_order_model_test.go",
    "delivery_driver": OUTBOX + "publish_order_delivery_model_test.go",
    "listener_driver": LISTENER + "publish_order_delivery_model_test.go",
    "outbox_library": OUTBOX + "outbox",
    "listener_library": LISTENER + "listener_lib",
    "batch_source": OUTBOX + "batch.go",
}
DOT = re.compile(r'\s*"([^"\\]+)"(?:\s*->\s*"([^"\\]+)")?\s*;?\s*')
SUFFIXES = ("", "_inner", "_run", "_service")
DECLARATIONS = FORMAL | TYPECHECKS | COMPILED | {
    READS, GROUP, OUTBOX + "outbox_test", LISTENER + "listener_test",
    INPUTS["outbox_library"], INPUTS["listener_library"],
}


def read_labels(path):
    rows = path.read_text().splitlines()
    if len(rows) != len(set(rows)) or any(not row.startswith("//") for row in rows):
        raise ValueError(f"{path}: expected distinct full main-repository labels")
    return set(rows)


def read_graph(path):
    nodes, edges = set(), set()
    for line in path.read_text().splitlines():
        if line.strip() in ("digraph mygraph {", "node [shape=box];", "}"):
            continue
        if line.strip().startswith('[label="') and line.strip().endswith('"];'):
            continue
        match = DOT.fullmatch(line)
        if not match:
            raise ValueError(f"{path}: unsupported unfactored graph row {line!r}")
        source, dependency = match.groups()
        nodes.add(source)
        if dependency is not None:
            nodes.add(dependency)
            edges.add((source, dependency))
    return nodes, edges


def selected(nodes, edges, source, public, masked=False):
    if source not in nodes:
        raise ValueError(f"the query graph omits input {source}")
    reverse = defaultdict(set)
    for owner, dependency in edges:
        if masked and GROUP in (owner, dependency):
            continue
        reverse[dependency].add(owner)
    found, pending = {source}, [source]
    while pending:
        for owner in reverse[pending.pop()]:
            if owner not in found:
                found.add(owner)
                pending.append(owner)
    return found & public


def mismatch(expected, actual):
    return set(expected) - actual, actual - set(expected)


def require_equal(name, expected, actual):
    missing, extra = mismatch(expected, actual)
    if missing or extra:
        raise ValueError(f"{name}: missing={sorted(missing)}, unexpected={sorted(extra)}")


def declaration_edges(edges, bases, dependency, suffixes=SUFFIXES):
    allowed = {base + suffix for base in bases for suffix in suffixes}
    unknown = set()
    for owner, child in edges:
        candidates = [base for base in DECLARATIONS if owner == base or owner.startswith(base + "_")]
        origin = max(candidates, key=len) if candidates else None
        if child == dependency and origin in bases and owner not in allowed:
            unknown.add(owner)
    if unknown:
        raise ValueError(f"unrecognised macro copies for {dependency}: {sorted(unknown)}")
    removed = {(owner, child) for owner, child in edges if child == dependency and owner in allowed}
    if not removed:
        raise ValueError(f"declaration {bases} has no edge to {dependency}")
    return removed


def missing_direct(edges, declaration):
    return {declaration} - edges


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("expected", type=Path)
    parser.add_argument("graph", type=Path)
    parser.add_argument("targets", type=Path)
    parser.add_argument("native", nargs="+")
    args = parser.parse_args()
    try:
        public = read_labels(args.expected)
        require_equal("fixed 17-target inventory", FORMAL | TYPECHECKS | COMPILED, public)
        require_equal("native public-target census", public, read_labels(args.targets))
        native = {}
        for argument in args.native:
            name, path = argument.split("=", 1)
            if name in native:
                raise ValueError(f"duplicate native query {name}")
            native[name] = read_labels(Path(path))
        require_equal("native input names", INPUTS, set(native))
        nodes, edges = read_graph(args.graph)
        full, masked = {}, {}
        for name, source in INPUTS.items():
            expected = ({LISTENER_TEST} if name in ("listener_driver", "listener_library") else
                        COMPILED if name == "outbox_library" else public)
            full[name] = selected(nodes, edges, source, public)
            require_equal(name + " native/Python", native[name], full[name])
            require_equal(name + " full", expected, full[name])
            if name != "model_group":
                expected_masked = (set() if name in MODELS else REPLAYS if name in
                                   ("core_driver", "delivery_driver") else COMPILED if name in
                                   ("outbox_library", "batch_source") else {LISTENER_TEST})
                masked[name] = selected(nodes, edges, source, public, masked=True)
                require_equal(name + " without model filegroup", expected_masked, masked[name])
        controls = 0

        def omission(name, removed, cases):
            nonlocal controls
            if not removed or not removed <= edges:
                raise ValueError(name + ": control removes no actual declaration edges")
            for input_name, use_mask, lost in cases:
                baseline = masked[input_name] if use_mask else full[input_name]
                actual = selected(nodes, edges - removed, INPUTS[input_name], public, masked=use_mask)
                require_equal(name + " shortfall for " + input_name, lost, baseline - actual)
                if actual - baseline or not mismatch(baseline, actual)[0]:
                    raise ValueError(name + ": inventory checker accepted the omitted dependency")
            print(name + ": rejected omission of " + str(len(removed)) + " declaration edges")
            controls += 1

        for target in sorted(FORMAL):
            omission(target + ".data -> model reads", declaration_edges(edges, [target], READS),
                     [("model_group", False, {target})])
        omission("model reads -> model filegroup", declaration_edges(edges, [READS], GROUP),
                 [("model_group", False, FORMAL)])
        for target in sorted(TYPECHECKS | COMPILED):
            omission(target + ".data -> model filegroup", declaration_edges(edges, [target], GROUP),
                     [("model_group", False, {target})])
        for name in MODELS:
            omission("model filegroup publishorder/** -> " + name,
                     declaration_edges(edges, [GROUP], INPUTS[name]), [(name, False, public)])
        go_edges = {(owner, child) for owner, child in edges if owner == GROUP and child.endswith(".go")}
        omission("model filegroup *.go", go_edges,
                 [(name, False, public - REPLAYS) for name in ("core_driver", "delivery_driver")] +
                 [("batch_source", False, public - COMPILED)])
        outbox_bases = [OUTBOX + "outbox_test"] + sorted(REPLAYS)
        for name in ("core_driver", "delivery_driver"):
            omission("outbox_test.srcs -> " + name, declaration_edges(edges, outbox_bases, INPUTS[name]),
                     [(name, True, REPLAYS)])
        listener_bases = [LISTENER + "listener_test", LISTENER_TEST]
        omission("listener_test.srcs -> listener driver",
                 declaration_edges(edges, listener_bases, INPUTS["listener_driver"]),
                 [("listener_driver", True, {LISTENER_TEST})])
        omission("outbox_test.embed -> outbox", declaration_edges(edges, outbox_bases, INPUTS["outbox_library"]),
                 [("outbox_library", True, REPLAYS)])
        direct_listener = (LISTENER + "listener_test_inner", INPUTS["listener_library"])
        if missing_direct(edges, direct_listener):
            raise ValueError("listener_test.embed must directly name :listener_lib; helper binaries are insufficient")
        changed_listener = edges - {direct_listener}
        require_equal("listener embed omission must retain the helper-binary paths; review this control if those fixture dependencies change", {LISTENER_TEST},
                      selected(nodes, changed_listener, INPUTS["listener_library"], public, masked=True))
        if missing_direct(changed_listener, direct_listener) != {direct_listener}:
            raise ValueError("listener direct-embed checker accepted its omitted declaration")
        print("listener_test.embed -> listener_lib: direct declaration omission rejected despite helper paths")
        controls += 1
        batch_edges = declaration_edges(edges, [OUTBOX + "outbox"], INPUTS["batch_source"],
                                        suffixes=("", "_control_sources"))
        require_equal("outbox.srcs -> batch.go declaration edges", {
            (OUTBOX + "outbox", INPUTS["batch_source"]),
            (OUTBOX + "outbox_control_sources", INPUTS["batch_source"]),
        }, batch_edges)
        omission("outbox.srcs -> batch.go", batch_edges, [("batch_source", True, COMPILED)])
        direct = (LISTENER + "listener_test_inner", INPUTS["outbox_library"])
        if missing_direct(edges, direct):
            raise ValueError("listener_test.deps must directly name :outbox; telemetrytest's path is insufficient")
        changed = edges - {direct}
        require_equal("listener omission must retain the telemetrytest outbox path; review the alternate-path control if that fixture dependency changes", COMPILED,
                      selected(nodes, changed, INPUTS["outbox_library"], public, masked=True))
        if missing_direct(changed, direct) != {direct}:
            raise ValueError("listener direct-dependency checker accepted its omitted declaration")
        print("listener_test.deps -> outbox: direct declaration omission rejected despite alternate path")
        controls += 1
        print(f"all 17 required targets and {len(INPUTS)} native input queries agree; {controls} BUILD declaration omissions rejected")
    except (OSError, ValueError) as error:
        parser.exit(1, str(error) + "\n")


if __name__ == "__main__":
    main()
