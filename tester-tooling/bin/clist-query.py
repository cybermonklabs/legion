"""c-list's tag query, run from the repository root of a checkout: bazel query of the three c-list labels and
every test target of //packages/envoy/internal/storeaudit, each with its tags and size, the targets tagged
ci-inner or ci-service-inner left out. .github/scripts/ci-targets/targets.py, which the check names, is gone
from main since #11787; main's CI now runs `bazel test --test_tag_filters=-manual --test_size_filters=small`
over the affected targets (.github/workflows/ci.yaml), so each line says whether that filter keeps the target
("ci=yes": small and not manual). Prints "RUN label size=... ci=... tags=..." lines, then the storeaudit targets
the query found and a line naming any listed target the CI filter drops."""
import os
import subprocess
import xml.etree.ElementTree as ET

bazel = os.environ.get("BAZEL", "bazel")
labels = ["//packages/envoy:code_rules_vet", "//packages/envoy/internal/lint/storesites:storesites_test",
          "//packages/envoy/internal/storesites:storesites_test"]
expr = "(%s + tests(//packages/envoy/internal/storeaudit:all))" % " + ".join(labels)
out = subprocess.run([bazel, "query", "--keep_going", "--output=xml", expr], capture_output=True, text=True)
print("QUERY exit", out.returncode, (out.stderr.strip().splitlines() or [""])[-1][:300], flush=True)
dropped, audit, held = [], [], []
for rule in ET.fromstring(out.stdout):
    if rule.tag != "rule":
        continue
    label = rule.get("name")
    tags = [s.get("value") for l in rule.findall("list") if l.get("name") == "tags" for s in l.findall("string")]
    if "ci-inner" in tags or "ci-service-inner" in tags:
        held.append(label)
        continue
    size = next((s.get("value") for s in rule.findall("string") if s.get("name") == "size"), "medium")
    ci = "yes" if size == "small" and "manual" not in tags else "no"
    print("RUN", label, "size=" + size, "ci=" + ci, "tags=" + ",".join(tags))
    if label.startswith("//packages/envoy/internal/storeaudit:"):
        audit.append(label)
    if ci == "no":
        dropped.append(label)
print("STOREAUDIT", len(audit), " ".join(sorted(audit)))
print("HELD", len(held))
print("CI-FILTER-DROPS", len(dropped), " ".join(sorted(dropped)))
