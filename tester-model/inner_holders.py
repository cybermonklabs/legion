"""v38's inner-test clause, read from the //... rule graph (the one answer go_name_lists.py reads).

Usage: python3 inner_holders.py <repo> <rules.jsonl> [<setup regression name>...]
The rules file is bazel_patterns.RuleGraph's saved answer: `bazel query //...` in streamed_jsonproto
with each rule's inputs. Each rule's direct inputs are its edges, so the rules that hold a label
in any attribute (data, deps, srcs, test, service, ...) are its direct dependents over //..., as
rdeps(//..., label, 1) gives them, without loading the external repositories' closure.
For each inner test of the fencemodel package (a go_test that compiles replay_test.go):
its tags (manual), and every rule over //... that holds it, with that rule's class and tags.
Then every rule over //... whose direct inputs hold replay_test.go, and T's own internal rules.
Exit 0 when each inner is tagged manual and held only by formal_model_dispatch_fence or by its own
internal rules (formal_model_dispatch_fence_*), and no other test rule holds replay_test.go.
"""
import json
import re
import sys
from pathlib import Path

sys.path.insert(0, f"{sys.argv[1]}/bazel")
from bazel_patterns import RuleGraph  # noqa: E402

graph = RuleGraph.load(sys.argv[2])
PKG = "//packages/envoy/internal/dispatch/legion/fencemodel"
T = f"{PKG}:formal_model_dispatch_fence"
SRC = f"{PKG}:replay_test.go"
TEST_KINDS = ("go_test", "sh_test", "service_test", "timed_service_test", "service_test_binary", "go_test_binary")


def tags(label):
    rule = graph.rules[label]
    attr = rule.attrs.get("tags", {})
    return attr.get("stringListValue", [])


def kind(label):
    return graph.rules[label].kind if label in graph.rules else "(file or output)"


ok = True
compilers = sorted(d for d in graph.dependents.get(SRC, []) if d in graph.rules)
# The replay has one go_test and one go_test_binary for each manifest Go fault.
# All are manual and held only by the model target's rules.
entry = next(m for m in json.loads(Path(sys.argv[1], "tests/models/manifest.json").read_text())["models"]
             if m["id"] == "dispatch-fence")
go_properties = {p["name"] for p in entry["properties"] if p.get("go_test")}
expected = {f"{PKG}:fencemodel_test": "go_test"}
expected.update({f"{PKG}:fencemodel_test_{f['name']}": "go_test_binary"
                 for f in entry["faults"] if f["violates"] in go_properties})
if len(expected) != 5:
    ok = False
    print(f"NOT as required: one replay test and exactly four fault binaries required, got {expected}")
inners = [d for d in compilers if kind(d) in ("go_test", "go_test_binary")]
if set(inners) != set(expected) or any(kind(d) != k for d, k in expected.items()):
    ok = False
    print(f"NOT as required: expected replay compilers {expected}, found {[(d, kind(d)) for d in inners]}")
print(f"rules over //... whose direct inputs hold {SRC}:")
for d in compilers:
    print(f"  {kind(d)} {d} tags={tags(d)}")
print(f"inner tests (go_test rules compiling replay_test.go): {len(inners)}")
def ours(h):
    return h == T or h.startswith(T + "_")


regressions = sys.argv[3:] or ["TestReplayRaiseSetupFailures", "TestReplayRaiseControl"]
sources = {}
for path in Path(sys.argv[1], PKG[2:]).glob("*_test.go"):
    text = path.read_text()
    for name in regressions:
        if re.search(r"\bfunc\s+" + re.escape(name.split("/")[0]) + r"\s*\(", text):
            sources.setdefault(name, set()).add(f"{PKG}:{path.name}")
for name in regressions:
    held = sources.get(name, set())
    if not held:
        ok = False
        print(f"NOT as required: no source declares setup regression {name}")
    for source in sorted(held):
        # Follow Go compilation inputs, not data that a lint merely reads.
        frontier, seen, compiled = [source], set(), set()
        while frontier:
            current = frontier.pop()
            if current in seen:
                continue
            seen.add(current)
            for parent in graph.dependents.get(current, []):
                if parent not in graph.rules:
                    continue
                rule = graph.rules[parent]
                if current in graph.values(parent, "data"):
                    continue
                if rule.kind in ("go_test", "go_test_binary"):
                    compiled.add(parent)
                elif rule.kind in ("go_library", "go_source", "filegroup", "alias"):
                    frontier.append(parent)
        print(f"setup regression {name} in {source}: compiled by {sorted(compiled)}")
        if compiled != set(expected):
            ok = False
            print(f"NOT as required: setup regression compilers must be exactly {sorted(expected)}")
        for compiler in sorted(compiled):
            # Conservatively reject any other test owning a compiled regression executable.
            for owner in sorted(graph.reaching(compiler)):
                if owner not in graph.rules or not kind(owner).endswith("_test"):
                    continue
                if owner == f"{PKG}:fencemodel_test" or ours(owner):
                    continue
                ok = False
                print(f"NOT as required: another Bazel test can run setup regression {name}: {owner}")
if any(label == f"{PKG}:replay_setup_test" or label.startswith(f"{PKG}:replay_setup_test_")
       for label in graph.rules):
    ok = False
    print("NOT as required: a separate replay_setup_test target remains")


for inner in inners:
    holders = sorted(d for d in graph.dependents.get(inner, []) if d in graph.rules)
    manual = "manual" in tags(inner)
    need_manual = True
    print(f"{kind(inner)} {inner}: tags={tags(inner)} manual={manual}")
    bad = []
    for h in holders:
        print(f"   held by {kind(h)} {h} tags={tags(h)}")
        if ours(h):
            continue
        # route B: T holds a fault's test through `<inner>_executable`, a filegroup of its
        # executable alone; such a filegroup is ours where only T's rules hold it.
        if kind(h) == "filegroup" and h == inner + "_executable":
            up = sorted(d for d in graph.dependents.get(h, []) if d in graph.rules)
            for u in up:
                print(f"      {h} held by {kind(u)} {u} tags={tags(u)}")
            if up and all(ours(u) for u in up):
                continue
        bad.append(h)
    reached = any(ours(h) for h in holders) or any(
        ours(u) for h in holders if h == inner + "_executable" for u in graph.dependents.get(h, []))
    if (need_manual and not manual) or bad or not reached:
        ok = False
        print(f"   NOT as required: manual={manual}, other holders={bad}, held by T's rules={reached}")
# A test compiles replay_test.go only as a Go test (go_test/go_test_binary): any other kind that
# holds the file (a gofmt or sleep lint over the package's sources) reads it as text.
others = [d for d in compilers if d not in inners and kind(d) in ("go_test", "go_test_binary")]
for d in others:
    print(f"other Go test compiling replay_test.go: {kind(d)} {d}")
readers = [d for d in compilers if d not in inners and d not in others]
print(f"other rules holding replay_test.go, which compile no test of it: {[(kind(d), d, tags(d)) for d in readers]}")
internals = sorted(r for r in graph.rules if r.startswith(T + "_"))
print("T's internal rules:")
for r in internals:
    print(f"  {kind(r)} {r} tags={tags(r)} held by {sorted(d for d in graph.dependents.get(r, []) if d in graph.rules)}")
print(f"T: {kind(T)} tags={tags(T)}")
if others:
    ok = False
print("RESULT", "PASS" if ok else "FAIL")
sys.exit(0 if ok else 1)
