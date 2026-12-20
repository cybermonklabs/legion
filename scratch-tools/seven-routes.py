#!/usr/bin/env python3
"""Scratch (INFRA-8856 c-cases-kept, routes, Verification v28): targets.py's selection of the seven
browser targets on each route, over one change set, three times: at B, at H, and at H with each
target's `external` tag put back where B had it. The change set is one Playwright spec file per
target, one it declares at both B and H, the same seven files in every run. First each target's
timeout class must be the same at B and H, and `git diff B H` must change nothing under
.github/scripts/ci-targets/. Each target's place on a route is its job, whether its leg's daily list
holds it and whether the leg withholds it. The restored places must equal B's. On each route that
selects a target at H, its leg's daily list must hold it and withhold nothing; and each difference
between H and the restored places must be that join of the daily list, or a short or moderate target
gaining the pull-request route. Any other difference fails.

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

# The change set: for each target, the first Playwright spec file it declares at both B and H, the
# same seven files in all three runs; each reaches its own target.
change_set = {}
for label in sorted(h_graph):
    both = sorted(set(b_graph[label].get("specs", [])) & set(h_graph[label].get("specs", [])))
    if not both:
        sys.exit("seven-routes: %s declares no spec file at both B and H" % label)
    change_set[label] = both[0]
print("change set, one spec file per target, the same in every run: %s" % {label.split(":")[1]: spec for label, spec in change_set.items()})

seven_class = '''
SEVEN = {"B": json.load(open(%(b)r)), "H": json.load(open(%(h)r))}
SEVEN["R"] = {label: dict(rule, tags=sorted(set(rule.get("tags", [])) | ({"external"} & set(SEVEN["B"][label].get("tags", [])))))
              for label, rule in SEVEN["H"].items()}
PRINTED = %(printed)r
CHANGE_SET = %(change_set)r


class SevenRoutes(unittest.TestCase):
    """The seven targets at B, at H, and at H with `external` restored (R), selected per route over
    one change set: each target's place (its job, whether its leg's daily list holds it, whether
    that leg withholds it from the daily list)."""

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
        reached = sorted(CHANGE_SET)
        out = {}
        for name, how in self.ROUTES:
            g = Graph(graph)
            kwargs = {k: v for k, v in how.items() if k not in ("route", "impacted")}
            if how.get("impacted"):
                kwargs["impacted"] = reached
            result = g.select(how["route"], **kwargs)
            self.assertEqual(result.returncode, 0, f"{side} {name}: {g.stderr}")
            places = {}
            for job, legs in g.selection()["legs"].items():
                for leg in legs.values():
                    for label in leg["labels"]:
                        if label in SEVEN[side]:
                            places[label] = {"job": job, "daily": label in leg.get("daily", []),
                                             "withheld": label in leg.get("daily_withheld", {})}
            out[name] = {label.split(":")[1]: places.get(label, {"job": "-", "daily": False, "withheld": False})
                         for label in SEVEN[side]}
        return out

    def test_restored_equals_b_and_each_h_difference_is_explained(self):
        print(f"attributes the fake prints: {PRINTED}", file=sys.stderr)
        b, h, r = self.placed("B"), self.placed("H"), self.placed("R")
        for name, _ in self.ROUTES:
            for side, placed in (("B", b), ("H", h), ("R", r)):
                print(f"{name:20} {side} {json.dumps(placed[name], sort_keys=True)}", file=sys.stderr)
        unexplained = []
        for name, _ in self.ROUTES:
            for target in sorted(h[name]):
                was, now = r[name][target], h[name][target]
                timeout = SEVEN["H"]["//packages/dispatch:" + target].get("timeout")
                if now["job"] != "-" and (not now["daily"] or now["withheld"]):
                    unexplained.append((name, target, "selected at H but not on its leg's daily list, or withheld"))
                if was == now:
                    continue
                joins_daily = was["job"] == now["job"] != "-" and not was["daily"] and now["daily"] and not now["withheld"]
                gains_pull_request = (name == "pull_request" and was["job"] == "-" and now["job"] != "-"
                                      and timeout in ("short", "moderate"))
                why = "joins its leg's daily list" if joins_daily else "gains pull_request" if gains_pull_request else "UNEXPLAINED"
                print(f"H-vs-R {name}: {target} ({timeout}) {json.dumps(was)} -> {json.dumps(now)}: {why}", file=sys.stderr)
                if why == "UNEXPLAINED":
                    unexplained.append((name, target, "an H-versus-restored difference no rule explains"))
        self.assertEqual(b, r)
        self.assertEqual(unexplained, [])

''' % {"b": b_fixture, "h": h_fixture, "printed": printed, "change_set": change_set}

harness = main.sub(lambda _: seven_class + '\nunittest.main(argv=[sys.argv[0], "SevenRoutes"], verbosity=2)', harness)
run = subprocess.run(["bash", "-c", harness], capture_output=True, text=True)
sys.stdout.write(run.stdout)
sys.stderr.write(run.stderr)
sys.exit(run.returncode)
