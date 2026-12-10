"""Replay only the selector's observation over captured inputs; never recompute affectedness."""
import json
import os
from pathlib import Path
import sys
from types import SimpleNamespace

root, capture, work = map(Path, sys.argv[1:])
sys.path[:0] = [str(root / "bazel"), str(root / ".github/scripts")]
import bazel_patterns

work.mkdir(parents=True, exist_ok=True)
os.environ.update(BAZEL_SELECT_DIR=str(work), BAZEL_REACHED_DIR=str(capture / "bazel-reached"), BAZEL_AFFECTED_DIR=str(capture / "bazel-affected"))
# Import the existing shell command's embedded Python definitions, not its verb dispatcher.
# Its external reads below come from the captured tested-source unit model and Bazel answer.
source = (root / "bazel/bazel-select.sh").read_text().split("<<'PY'\n", 1)[1].split("\nverb = sys.argv[1]", 1)[0]
namespace = {}
exec(compile(source, str(root / "bazel/bazel-select.sh"), "exec"), namespace)
units = json.loads((capture / "graph/units.json").read_text())
event_input = json.loads((capture / "event-fields/event-fields.json").read_text())
merge = json.loads((capture / "merge.json").read_text())
tree = merge["sha"]
base, head = merge["parents"]
if tree != event_input["sha"] or base != event_input["pull_request"]["base_sha"]:
    raise ValueError("captured event and merge parents disagree")
runs = {job: {unit: entry["runs"] for unit, entry in own.items()} for job, own in units.items()}
def read_units(where):
    where.update(runs)
    return units
namespace["read_units"] = read_units
namespace["git"] = lambda *args: SimpleNamespace(stdout=tree + "\n")
answer = {}
for path in sorted((capture / "bazel-reached").glob("*/*.txt")):
    unit, leg = path.stem.rsplit(".", 1)
    answer.setdefault(path.parent.name, {}).setdefault(unit, []).append(int(leg))
(work / "plan.json").write_text(json.dumps(dict(mode="query", head=tree, base=base)))
(work / "answer.json").write_text(json.dumps(dict(mode="query", units=answer)))
(work / "comparison.json").write_text(json.dumps(dict(comparison_head="")))
rows = [json.loads(line) for line in (capture / "graph/ci-test-graph.jsonl").read_text().splitlines() if line.strip()]
by_label = {row["rule"]["name"]: row for row in rows}
graph = bazel_patterns.Graph(by_label)
# Independent oracle: read declared flag tokens, raw graph tags and captured reached files.
# This does not read the observation's output or call its grouping/complement builder.
event = json.loads((capture / "event-fields/event-fields.json").read_text())
oracle_rows = [json.loads(line) for line in (capture / "graph/graph.jsonl").read_text().splitlines() if line.strip()]
oracle_rules = {row["rule"]["name"]: row["rule"] for row in oracle_rows}

def oracle_expand(patterns):
    """Read the captured pattern subset directly, independently of bazel_patterns.Graph."""
    selected = set()
    for raw in patterns:
        pattern = raw.removeprefix("-")
        if pattern.endswith("/..."):
            prefix = pattern[:-4]
            matches = {label for label in oracle_rules if label.partition(":")[0] == prefix or label.startswith(prefix + "/")}
        elif pattern.endswith((":all", ":*")):
            matches = {label for label in oracle_rules if label.partition(":")[0] == pattern.partition(":")[0]}
        elif pattern.startswith("//") and ":" in pattern:
            matches = {pattern} if pattern in oracle_rules else set()
        else:
            raise ValueError(f"oracle does not recognize captured pattern {pattern!r}")
        if raw.startswith("-"):
            selected.difference_update(matches)
        else:
            selected.update(matches)
    return selected

groups = {}
for job, own in units.items():
    for unit, entry in own.items():
        for run in entry["runs"]:
            for step in run["steps"]:
                if step["command"] != "test":
                    continue
                flags = iter(step["flags"])
                names = set()
                for flag in flags:
                    if flag == "--config":
                        names.add(next(flags))
                    elif flag.startswith("--config="):
                        names.add(flag.partition("=")[2])
                configuration = " ".join(sorted(names - {"ci"}))
                groups.setdefault(configuration, {})[(job, unit)] = entry
oracle = []
for configuration, producers in sorted(groups.items()):
    labels, reached = set(), set()
    for (job, unit), entry in producers.items():
        expanded = oracle_expand(entry["patterns"])
        labels.update(expanded)
        for path in sorted((capture / "bazel-reached" / job).glob(f"{unit}.*.txt")):
            raw = [line.strip() for line in path.read_text().splitlines() if line.strip()]
            observed = oracle_expand(raw[1:]) if raw[:1] == ["whole"] else set(raw)
            reached.update(observed)
    if not reached <= labels:
        raise ValueError("captured reached target is outside the invocation universe")
    universe = []
    for label in sorted(labels):
        attributes = oracle_rules[label]["attribute"]
        tags = next((row.get("stringListValue", []) for row in attributes if row["name"] == "tags"), [])
        universe.append(dict(label=label, tags=sorted(tags)))
    oracle.append(dict(commit="", tested_tree=event["sha"], base=event["pull_request"]["base_sha"], configuration=configuration,
                       universe=universe, reached=sorted(reached), not_selected=sorted(labels - reached)))
(work / "oracle.json").write_text(json.dumps(oracle) + "\n")
answers = {}
replay_universe = set()
for configuration, producers in namespace["configuration_groups"](units, runs).items():
    labels = set()
    for entry in producers.values():
        expanded = graph.evaluate(entry["patterns"])
        if expanded is None:
            raise ValueError("captured unit patterns cannot be expanded")
        labels.update(expanded)
    replay_universe.update(labels)
    query = " + ".join(f"tests({bazel_patterns.expression(entry['patterns'])})" for entry in producers.values())
    answers[query] = [json.dumps(by_label[label]) for label in sorted(labels)]
if replay_universe != set(by_label):
    raise ValueError("evaluated unit union differs from the captured CI-test graph")
def query_lines(query, output):
    if output != "streamed_jsonproto" or query not in answers:
        raise ValueError("replay asked for an uncaptured graph query")
    return iter(answers[query])
bazel_patterns.query_lines = query_lines
namespace["report_selection"]()
path = work / "selection.json"
print(path)
