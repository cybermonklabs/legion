#!/usr/bin/env python3
"""Scratch (INFRA-8856 c-cases-kept, routes): the seven browser targets of one checkout, as
`bazel query --output=xml` answers them, written as {label: {"kind": ..., <attribute>: ...}} for
seven-routes.py's fixture graph. Every list and string attribute the targets carry is kept, so a
targets.py that reads one more (a timeout class, a size) finds it. Each target's entry also holds
`specs`, the Playwright spec files (*.e2e.ts) it declares, from which seven-routes.py picks the
change set.

Both are read from one `bazel query --output=xml //packages/dispatch:*`, which loads that package
alone, by walking each rule's srcs, data and deps within the package: a whole deps() at a second
checkout would fetch every external repository again, and the spec files live in this package.

    routes-fixture.py <checkout> <out.json> [bazel startup option ...]
"""
import json
import subprocess
import sys
import xml.etree.ElementTree as ET

SEVEN = [
    "//packages/dispatch:e2e_ask_card",
    "//packages/dispatch:e2e_chromium_alone",
    "//packages/dispatch:e2e_chromium_bus",
    "//packages/dispatch:e2e_embedder",
    "//packages/dispatch:e2e_firefox_alone",
    "//packages/dispatch:e2e_layout",
    "//packages/dispatch:e2e_webkit_alone",
]

checkout, out, startup = sys.argv[1], sys.argv[2], sys.argv[3:]
answer = subprocess.run(["bazel", *startup, "query", "--output=xml", "//packages/dispatch:*"],
                        cwd=checkout, capture_output=True, text=True)
if answer.returncode != 0:
    sys.exit("routes-fixture: bazel query failed:\n" + answer.stderr)
rules = {rule.get("name"): rule for rule in ET.fromstring(answer.stdout).findall("rule")}

graph = {}
for label in SEVEN:
    rule = rules.get(label)
    if rule is None:
        sys.exit("routes-fixture: the query answered no rule for " + label)
    entry = {"kind": rule.get("class")}
    for attribute in rule:
        name = attribute.get("name")
        if attribute.tag == "list":
            entry[name] = [item.get("value") for item in attribute]
        elif attribute.tag == "string" and attribute.get("value") is not None:
            entry[name] = attribute.get("value")
    graph[label] = entry

edges = {name: [item.get("value") for attribute in rule.findall("list")
                if attribute.get("name") in ("srcs", "data", "deps") for item in attribute
                if (item.get("value") or "").startswith("//packages/dispatch:")]
         for name, rule in rules.items()}
for label in SEVEN:
    seen, stack = set(), [label]
    while stack:
        node = stack.pop()
        if node not in seen:
            seen.add(node)
            stack.extend(edges.get(node, []))
    graph[label]["specs"] = sorted(node for node in seen if node.endswith(".e2e.ts"))
    if not graph[label]["specs"]:
        sys.exit("routes-fixture: %s declares no spec file within //packages/dispatch" % label)

json.dump(graph, open(out, "w"), indent=1, sort_keys=True)
print("routes-fixture: %s from %s into %s" % ({label.split(":")[1]: len(rule["specs"]) for label, rule in graph.items()}, checkout, out))
