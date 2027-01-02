"""join_g5.py <folder>: resolve #20257 against the train's group g0102-5."""
import re, sys
P = sys.argv[1] + "/packages/envoy/internal/dispatch/"
BLOCK = re.compile(r"^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n", re.S | re.M)


def sides(name, pick):
    path = P + name
    text = open(path).read()
    new, n = BLOCK.subn(pick, text)
    assert n and not re.search(r"^(<<<<<<<|=======|>>>>>>>)", new, re.M), (name, n)
    open(path, "w").write(new)
    print(name, n)


theirs = lambda m: m.group(1)
sides("store/advisorystore/README.md", theirs)
sides("store/advisorystore/order.go", theirs)
sides("mergewindow/post_plan.go", lambda m: m.group(1).replace("halfBound(named)", "halfBound(createsTakeHalf)").replace("named bool", "createsTakeHalf bool"))
sides("mergewindow/check_writes_test.go", lambda m: m.group(1).replace("update merge_window_verdicts set", "update check_run_verdicts set"))

path = P + "mergewindow/check_writes_test.go"
text = open(path).read().replace("update merge_window_verdicts set", "update check_run_verdicts set")
assert "merge_window_verdicts" not in text
open(path, "w").write(text)
