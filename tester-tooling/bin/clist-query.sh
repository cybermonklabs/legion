#!/usr/bin/env bash
# clist-query.sh BASE: c-list's builds Job (Verification v24), run by legion-remote-test --sh at the repository root
# of a checkout at HEAD. It puts the bazelisk of .github/ci-tools.yaml's row, held to its digest, on PATH as bazel;
# lists with bazel query the three c-list labels, the two period-cap targets and every test target of
# //packages/envoy/internal/storeaudit (ci-inner and ci-service-inner left out) with size, timeout, tags and
# target_compatible_with; reads with bazel cquery whether each is compatible with this linux x86_64 host; reads the
# size and tag filters of ci.yaml's bazel test command; and runs bazel/check-inventory.sh against BASE.
# Lines: TARGET, COMPAT, FILTER, COND (one condition of the check, PASS or FAIL) and INVENTORY.
set -uo pipefail
export BASE=$1
export RUNNER_TEMP=${RUNNER_TEMP:-$(mktemp -d)}
. .github/scripts/ci-tools.sh || exit 2
mkdir -p "$RUNNER_TEMP/bzbin"
ci_tools_fetch bazelisk "$RUNNER_TEMP/bzbin/bazel" && chmod +x "$RUNNER_TEMP/bzbin/bazel" || exit 2
export PATH=$RUNNER_TEMP/bzbin:$PATH
bazel --version || exit 2
echo "HOST $(uname -sm)"
python3 - <<'PY'
import re
import subprocess
import sys
import xml.etree.ElementTree as ET

AUDIT = "//packages/envoy/internal/storeaudit:"
THREE = ["//packages/envoy:code_rules_vet", "//packages/envoy/internal/lint/storesites:storesites_test",
         "//packages/envoy/internal/storesites:storesites_test"]
CAPS = ["//packages/envoy/cmd/listener:listener_period_cap_test", "//packages/envoy/cmd/dispatch:dispatch_period_cap_test"]


def bazel(*args):
    r = subprocess.run(["bazel", *args], capture_output=True, text=True)
    if r.returncode:
        print("BAZEL", args[0], "exit", r.returncode, r.stderr[-3000:], flush=True)
        sys.exit(2)
    return r.stdout


expr = "%s + tests(%sall)" % (" + ".join(THREE + CAPS), AUDIT)
rows = {}
for rule in ET.fromstring(bazel("query", "--output=xml", expr)):
    if rule.tag != "rule":
        continue
    lists = {l.get("name"): [c.get("value") for c in l] for l in rule.findall("list")}
    strings = {s.get("name"): s.get("value") for s in rule.findall("string")}
    tags = lists.get("tags", [])
    if "ci-inner" in tags or "ci-service-inner" in tags:
        continue
    rows[rule.get("name")] = {"size": strings.get("size", "medium"), "timeout": strings.get("timeout", "-"),
                              "tags": tags, "compat": lists.get("target_compatible_with", [])}
out = bazel("cquery", "--config=ci", "--output=starlark",
            "--starlark:expr=str(target.label) + ' ' + "
            "('no' if [k for k in providers(target) if 'IncompatiblePlatformProvider' in k] else 'yes')",
            "set(%s)" % " ".join(rows))
fits = {}
for line in out.splitlines():
    label, _, yes = line.rpartition(" ")
    fits[re.sub(r"^@+", "", label)] = yes
for label in sorted(rows):
    r = rows[label]
    print("TARGET", label, "size=" + r["size"], "timeout=" + r["timeout"], "tags=" + ",".join(r["tags"]),
          "compatible_with=" + ",".join(r["compat"]))
    print("COMPAT", label, fits.get(label, "MISSING"))
ci = open(".github/workflows/ci.yaml").read()
size = re.findall(r"--test_size_filters=(\S+)", ci)
tag = re.findall(r"--test_tag_filters=(\S+)", ci)
print("FILTER size", size, "tags", tag)
ns = {}
exec(open("packages/envoy/internal/storeaudit/targets.bzl").read(), ns)
audit = {AUDIT + "storeaudit_test" + ("" if n == 0 else "_shard_%d" % (n + 1)): row for n, row in enumerate(ns["TESTS"])}
nine = [l for l, (_, ci_runs, runs) in audit.items() if ci_runs and runs]
runs_of_runs = AUDIT + "storeaudit_test"
passes = lambda l: rows[l]["size"] == "small" and "manual" not in rows[l]["tags"] and fits.get(l) == "yes"


def cond(name, bad):
    print("COND", name, "FAIL " + " ".join(bad) if bad else "PASS", flush=True)


cond("filters-as-the-check-dates-them", [] if size == ["small"] and tag and all("-manual" in t for t in tag) else ["size", str(size), "tags", str(tag)])
cond("the-list-holds-storeaudit_test-and-each-row", [l for l in audit if l not in rows])
cond("three-labels-caps-and-test-of-the-runs-run-in-ci", [l for l in THREE + CAPS + [runs_of_runs] if l not in rows or not passes(l)])
body = open("packages/envoy/internal/storeaudit/toplevel_test.go").read()
call = lambda test: (re.search(r"func %s\(t \*testing\.T\) \{\n\t(.*)" % test, body) or [None, ""])[1]
want = [r"FirstHub\(t, storesites\.%s, grantRelease, untagged", r"EmptyHub\(t, storesites\.%s, grantRelease, untagged"]
expect = [w % p for w in want for p in ("WebhookListener", "DispatchListener", "Dispatch")] + [
    r'storesites\.WebhookListener, "KV_envoy_merge_state", untagged', r'storesites\.DispatchListener, "KV_legion_agents", untagged',
    r'storesites\.Dispatch, "KV_envoy_webhook_redelivery", untagged']
calls = [call(audit[l][0]) for l in nine]
cond("the-nine-per-merge-targets", ([] if len(nine) == 9 else ["count=%d" % len(nine)]) + [e for e in expect if not any(re.search(e, c) for c in calls)])
cond("the-nine-run-in-ci", [l for l in nine if l not in rows or not passes(l)])
cond("the-nine-carry-no-cache", [l for l in nine if "no-cache" not in rows.get(l, {"tags": []})["tags"]])
cond("each-other-audit-run-is-manual", [l for l, (_, _, runs) in audit.items() if runs and l not in nine and "manual" not in rows.get(l, {"tags": []})["tags"]])
cond("source-checks-carry-no-manual", [l for l in rows if l.startswith(AUDIT) and (l not in audit or not audit[l][2]) and "manual" in rows[l]["tags"]])
print("NINE", " ".join(nine))
PY
echo "QUERY exit $?"
LEGION_BASE_SHA=$BASE bash bazel/check-inventory.sh
echo "INVENTORY exit $?"
