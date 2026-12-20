#!/usr/bin/env python3
"""Scratch (INFRA-8856 c-cases-kept, routes, Verification v26): targets.py's selection of the seven
browser targets on each route, over one change set that reaches all seven (a file of
:e2e_harness_data), three times: at B, at H, and at H with each target's `external` tag put back
where B had it. First each target's timeout class must be the same at B and H, and `git diff B H`
must change nothing under .github/scripts/ci-targets/. The restored selection must equal B's, and
each difference between H and the restored selection must be a short or moderate target of the seven
gaining the pull-request route; any other difference fails.

It runs H's own .github/scripts/ci-targets/targets.test.sh harness (its fake `bazel query` over a
fixture graph, and the real targets.py), with one test class added, so the comparison follows that
harness as it is at H.

    seven-routes.py <H checkout> <B commit> <B fixture.json> <H fixture.json>

B is `git merge-base H main`.
"""
import json
import re
import subprocess
import sys
from pathlib import Path

checkout, base, b_fixture, h_fixture = Path(sys.argv[1]), sys.argv[2], sys.argv[3], sys.argv[4]

b_graph, h_graph = json.load(open(b_fixture)), json.load(open(h_fixture))
changed_class = {label: (b_graph[label].get("timeout"), rule.get("timeout"))
                 for label, rule in h_graph.items() if b_graph[label].get("timeout") != rule.get("timeout")}
if changed_class:
    sys.exit("seven-routes: a timeout class differs between B and H: %s" % changed_class)
print("timeout classes, the same at B and H: %s" % {label.split(":")[1]: rule.get("timeout") for label, rule in sorted(h_graph.items())})
scripts = subprocess.run(["git", "-C", str(checkout), "diff", "--stat", base, "HEAD", "--", ".github/scripts/ci-targets/"],
                         capture_output=True, text=True)
if scripts.returncode != 0 or scripts.stdout.strip():
    sys.exit("seven-routes: git diff B H changes .github/scripts/ci-targets/ (or failed):\n" + scripts.stdout + scripts.stderr)
print("git diff %s HEAD -- .github/scripts/ci-targets/: empty" % base[:12])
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
        # One change set for every side: a file of :e2e_harness_data, which each of the seven holds.
        reached = sorted(SEVEN[side])
        out = {}
        for name, how in self.ROUTES:
            g = Graph(graph)
            kwargs = {k: v for k, v in how.items() if k not in ("route", "impacted")}
            if how.get("impacted"):
                kwargs["impacted"] = reached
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
        unexplained = []
        for name, _ in self.ROUTES:
            for target in sorted(h[name]):
                if h[name][target] != r[name][target]:
                    timeout = SEVEN["H"]["//packages/dispatch:" + target].get("timeout")
                    gains_pull_request = (name == "pull_request" and r[name][target] == "-" and h[name][target] != "-"
                                          and timeout in ("short", "moderate"))
                    print(f"H-vs-R {name}: {target} ({timeout}) {r[name][target]} -> {h[name][target]}"
                          f"{'' if gains_pull_request else ' UNEXPLAINED'}", file=sys.stderr)
                    if not gains_pull_request:
                        unexplained.append((name, target))
        self.assertEqual(b, r)
        self.assertEqual(unexplained, [])

''' % {"b": b_fixture, "h": h_fixture, "printed": printed}

harness = main.sub(lambda _: seven_class + '\nunittest.main(argv=[sys.argv[0], "SevenRoutes"], verbosity=2)', harness)
run = subprocess.run(["bash", "-c", harness], capture_output=True, text=True)
sys.stdout.write(run.stdout)
sys.stderr.write(run.stderr)
sys.exit(run.returncode)
