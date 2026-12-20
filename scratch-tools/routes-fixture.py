#!/usr/bin/env python3
"""Scratch (INFRA-8856 c-cases-kept, routes): the seven browser targets of one checkout, as
`bazel query --output=xml` answers them, written as {label: {"kind": ..., <attribute>: ...}} for
seven-routes.py's fixture graph. Every list and string attribute the targets carry is kept, so a
targets.py that reads one more (a timeout class, a size) finds it.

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
xml = subprocess.run(["bazel", *startup, "query", "--output=xml", "set(%s)" % " ".join(SEVEN)],
                     cwd=checkout, capture_output=True, text=True)
if xml.returncode != 0:
    sys.exit("routes-fixture: bazel query failed:\n" + xml.stderr)
graph = {}
for rule in ET.fromstring(xml.stdout).findall("rule"):
    entry = {"kind": rule.get("class")}
    for attribute in rule:
        name = attribute.get("name")
        if attribute.tag == "list":
            entry[name] = [item.get("value") for item in attribute]
        elif attribute.tag == "string" and attribute.get("value") is not None:
            entry[name] = attribute.get("value")
    graph[rule.get("name")] = entry
missing = sorted(set(SEVEN) - set(graph))
if missing:
    sys.exit("routes-fixture: the query answered no rule for " + ", ".join(missing))
json.dump(graph, open(out, "w"), indent=1, sort_keys=True)
print("routes-fixture: %d targets from %s into %s" % (len(graph), checkout, out))
