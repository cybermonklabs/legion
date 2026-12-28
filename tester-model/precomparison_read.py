"""Read the new setup-failure control. Usage: precomparison_read.py LOG PLANTED_FAULT CAUGHT_FAULT PROVENANCE_REGEX."""
import re
import sys

path, planted, retained, provenance = sys.argv[1:]
lines = open(path).read().splitlines()
row_pattern = re.compile(r"^(PASS|FAIL|NORESULT|NOTRUN) dispatch-fence ")
rows = [(i, line) for i, line in enumerate(lines, 1) if row_pattern.match(line)]


def row(fragment):
    hits = [(i, line) for i, line in rows if fragment in line]
    if len(hits) != 1:
        sys.exit(f"UNAVAILABLE/FAIL: expected one row containing {fragment!r}, found {len(hits)}")
    i, line = hits[0]
    print(f"{path}:{i}: {line}")
    return i, line


def require(ok, text):
    if not ok:
        sys.exit("UNAVAILABLE/FAIL: " + text)
    print("ok:", text)


base_i, base = row(" fenceCodeAgrees go-tests:")
plant_i, plant = row(f" fenceCodeAgrees fault {planted} go-tests:")
other_i, other = row(f" fenceCodeAgrees fault {retained} go-tests:")
require(base.startswith("PASS ") and "Go tests passed:" in base and "completed=yes" in base, "unpatched replay passed completely")
require(base_i < plant_i, "passing baseline row precedes planted mutant result")
require(plant.startswith("NORESULT ") and "caught:" not in plant and "completed=no" in plant, "precomparison mutant is unavailable, not caught")
stop = next((i for i, _ in rows if i > plant_i), len(lines) + 1)
block = list(enumerate(lines[plant_i:stop - 1], plant_i + 1))
hits = [(i, line) for i, line in block if re.search(provenance, line)]
require(bool(hits), "mutant output identifies the planted error and its actual precomparison stage")
for i, line in hits:
    print(f"{path}:{i}: {line}")
require(any("model replay unavailable:" in line for _, line in block), "mutant output uses the replay unavailable marker")
require(any("--- FAIL: TestTheFenceCodeAgreesWithItsModel" in line for _, line in block), "mutant selected replay actually failed")
require(other.startswith("PASS ") and "caught: Go tests failed:" in other and "completed=yes" in other, "an unplanted real Go disagreement remains caught")
require(not any(line == "All selected checks passed." for line in lines), "unavailable mutant does not produce an all-pass summary")
print("RESULT: baseline PASS, precomparison mutant NORESULT, real mutant caught. Inspect the plant diff for stage provenance.")
