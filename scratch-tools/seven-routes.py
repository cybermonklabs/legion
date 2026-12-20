#!/usr/bin/env python3
"""Scratch (INFRA-8856 c-cases-kept, routes, Verification v25): targets.py's selection of the seven
browser targets on each route, three times: at B, at H, and at H with each target's `external` tag
put back where B had it. The restored selection must equal B's; each difference between H and the
restored selection is printed, for the reader to match against a rule of targets.py at H that gives
a target without `external` its route.

It runs H's own .github/scripts/ci-targets/targets.test.sh harness (its fake `bazel query` over a
fixture graph, and the real targets.py), with one test class added, so the comparison follows that
harness as it is at H.

    seven-routes.py <H checkout> <B fixture.json> <H fixture.json>
"""
import json
import re
import subprocess
import sys
from pathlib import Path

checkout, b_fixture, h_fixture = Path(sys.argv[1]), sys.argv[2], sys.argv[3]
harness = (checkout / ".github/scripts/ci-targets/targets.test.sh").read_text()

script_dir = re.compile(r'^script_dir=.*$', re.M)
if len(script_dir.findall(harness)) != 1:
    sys.exit("seven-routes: targets.test.sh no longer sets script_dir on one line")
harness = script_dir.sub("script_dir=%s" % (checkout / ".github/scripts/ci-targets"), harness)

main = re.compile(r'^unittest\.main\(.*\)$', re.M)
if len(main.findall(harness)) != 1:
    sys.exit("seven-routes: targets.test.sh no longer ends in one unittest.main call")

fake = re.search(r"FAKE_BAZEL = textwrap\.dedent\(r'''(.*?)'''\)", harness, re.S)
if not fake:
    sys.exit("seven-routes: targets.test.sh holds no FAKE_BAZEL")
# The attributes the fake prints for a rule: only those reach targets.py.
printed = sorted(set(re.findall(r'rule\.get\("([a-z_]+)"\)', fake.group(1))) - {"silent_failure", "breaks_graph"})

seven_class = '''
SEVEN = {"B": json.load(open(%(b)r)), "H": json.load(open(%(h)r))}
SEVEN["R"] = {label: dict(rule, tags=sorted(set(rule.get("tags", [])) | ({"external"} & set(SEVEN["B"][label].get("tags", [])))))
              for label, rule in SEVEN["H"].items()}
PRINTED = %(printed)r


class SevenRoutes(unittest.TestCase):
    """The seven targets at B, at H, and at H with `external` restored (R), selected per route."""

    ROUTES = [
        ("pull_request", dict(route="pull_request", event="pull_request", ref="refs/pull/1/merge", impacted=True)),
        ("merge group", dict(route="group", event="merge_group", ref="refs/heads/gh-readonly-queue/main/pr-1-abc")),
        ("train", dict(route="group", event="workflow_dispatch", ref="refs/heads/force-march/train")),
        ("scheduled full", dict(route="full", event="schedule", ref="refs/heads/main")),
        ("named test-x86_64", dict(route="named", job="test-x86_64", event="workflow_dispatch", ref="refs/heads/feature")),
        ("named test-browser", dict(route="named", job="test-browser", event="workflow_dispatch", ref="refs/heads/feature")),
    ]

    def placed(self, side):
        graph = {label: rule for label, rule in GRAPH.items() if label not in SEVEN[side]}
        for label, rule in SEVEN[side].items():
            entry = {"kind": rule["kind"], "data": [E2E_DATA]}
            entry.update({name: rule[name] for name in PRINTED if name in rule and name != "data"})
            graph[label] = entry
        tests = sorted(l for l, r in graph.items() if r["kind"].endswith("_test"))
        out = {}
        for name, how in self.ROUTES:
            g = Graph(graph)
            kwargs = {k: v for k, v in how.items() if k not in ("route", "impacted")}
            if how.get("impacted"):
                kwargs["impacted"] = tests
            result = g.select(how["route"], **kwargs)
            self.assertEqual(result.returncode, 0, f"{side} {name}: {g.stderr}")
            jobs = {}
            for job in JOBS:
                for label in g.labels(job):
                    if label in SEVEN[side]:
                        jobs[label] = job
            out[name] = {label.split(":")[1]: jobs.get(label, "-") for label in SEVEN[side]}
        return out

    def test_restored_equals_b_and_h_differences_are_printed(self):
        print(f"attributes the fake prints: {PRINTED}", file=sys.stderr)
        b, h, r = self.placed("B"), self.placed("H"), self.placed("R")
        for name, _ in self.ROUTES:
            for side, placed in (("B", b), ("H", h), ("R", r)):
                print(f"{name:20} {side} {json.dumps(placed[name], sort_keys=True)}", file=sys.stderr)
        for name, _ in self.ROUTES:
            for target in sorted(h[name]):
                if h[name][target] != r[name][target]:
                    print(f"H-vs-R {name}: {target} {r[name][target]} -> {h[name][target]}", file=sys.stderr)
        self.assertEqual(b, r)

''' % {"b": b_fixture, "h": h_fixture, "printed": printed}

harness = main.sub(lambda _: seven_class + '\nunittest.main(argv=[sys.argv[0], "SevenRoutes"], verbosity=2)', harness)
run = subprocess.run(["bash", "-c", harness], capture_output=True, text=True)
sys.stdout.write(run.stdout)
sys.stderr.write(run.stderr)
sys.exit(run.returncode)
