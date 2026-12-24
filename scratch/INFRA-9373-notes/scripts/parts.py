import re
import sys

# parts.py <bazel.log> [attempts.tsv]: per api_release_one part, the template build time, each
# top-level test's result and seconds, and the label's status and time.
log = open(sys.argv[1], errors="replace").read().replace("\x16", "")
status = {}
for line in log.splitlines():
    m = re.match(r"^//packages/envoy/internal/dispatch/api:(api_release_one_\w+_test)\s+(PASSED|FAILED|TIMEOUT)\s+in\s+([\d.]+)s", line)
    if m:
        status[m.group(1)] = (m.group(2), float(m.group(3)))
sections = re.split(r"(?m)^.*Executing test: ", log)
for section in sections[1:]:
    m = re.search(r"(api_release_one_\w+?_test)\.runfiles", section.splitlines()[0])
    if not m:
        continue
    label = m.group(1)
    template = re.search(r"storetest: Open's template \S* ?on \S+ (?:made in|found in|could not be made after) ([\d.]+m?s)", section)
    tests = re.findall(r"(?m)^--- (PASS|FAIL|SKIP): (Test\w+) \(([\d.]+)s\)", section)
    timed_out = "test timed out" in section
    st = status.get(label, ("?", 0.0))
    total = sum(float(t[2]) for t in tests)
    print(f"{label}\t{st[0]}\t{st[1]:.1f}s\ttemplate {template.group(1) if template else '-'}\ttests {len(tests)} sum {total:.1f}s max {max((float(t[2]) for t in tests), default=0):.1f}s{' TIMED-OUT' if timed_out else ''}")
    for result, name, seconds in sorted(tests, key=lambda t: -float(t[2])):
        print(f"    {result} {name} {seconds}s")
