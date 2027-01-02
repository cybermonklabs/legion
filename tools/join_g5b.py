"""join_g5b.py <folder>: resolve #20257 without the lock (ours, first) against the train's group g0102-5b."""
import re
import sys

P = sys.argv[1] + "/packages/envoy/internal/dispatch/mergewindow/"
BLOCK = re.compile(r"^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n", re.S | re.M)


def group(name, count, change):
    text = open(P + name, encoding="utf-8").read()
    text, n = BLOCK.subn(lambda m: change(m.group(2)), text)
    if n != count:
        sys.exit(f"{name}: {n} conflicts, expected {count}")
    text = re.sub(r"\bupdate merge_window_verdicts set\b", "update check_run_verdicts set", text) if name.endswith("_test.go") else text
    if re.search(r"^(<<<<<<<|=======|>>>>>>>)|merge_window_(verdicts|post_attempts)", text, re.M):
        sys.exit("left over in " + name)
    open(P + name, "w", encoding="utf-8").write(text)
    print(name, n)


def renamed(t):
    return t.replace("named bool", "createsTakeHalf bool").replace("halfBound(named)", "halfBound(createsTakeHalf)")


group("post_plan.go", 2, renamed)
group("check_writes_test.go", 1, lambda t: t)
