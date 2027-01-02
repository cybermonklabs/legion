#!/usr/bin/env python3
"""Self-test for faultrun.py: show that it can say no.

usage: python3 -I selftest.py [--keep]

Builds a small Go module in a temporary git repository, writes seven manifest rows with patches,
runs faultrun.py on them, and checks each verdict:
  1 a real fault                       SHOWN
  2 a patch that changes nothing used  STAYS_GREEN
  3 a patch that does not compile      NO_COMPILE
  4 a panic                            CRASH
  5 a named case that does not exist   ABSENT
  6 a case that is skipped             BASELINE_RED
  7 a case that fails without a fault  BASELINE_RED
Then runs faultrun.py again to show that finished rows are not run twice.
Exit 0 only if every verdict is the expected one.
"""
import json
import os
import shutil
import subprocess
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))

CALC = """package calc

// Add returns the sum of a and b.
func Add(a, b int) int {
	return a + b
}
"""

CALC_TEST = """package calc

import "testing"

func TestAdd(t *testing.T) {
	for _, c := range []struct {
		name       string
		a, b, want int
	}{
		{"one", 1, 2, 3},
		{"two", 0, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Add(c.a, c.b); got != c.want {
				t.Errorf("Add(%d, %d) = %d, want %d", c.a, c.b, got, c.want)
			}
		})
	}
}

func TestSkip(t *testing.T) {
	t.Skip("not ready")
}

func TestRed(t *testing.T) {
	t.Errorf("always red")
}
"""

# Each variant: (file content of calc.go or None for no patch, manifest row fields, expected verdict)
VARIANTS = [
    ("sub", CALC.replace("a + b", "a - b"),
     {"run": "^TestAdd$", "cases": ["TestAdd/one", "TestAdd/two"], "fail_cases": ["TestAdd/one"],
      "fail_line": r"calc_test\.go:\d+: Add\(1, 2\) = -1, want 3"}, "SHOWN"),
    ("comment", CALC.replace("// Add returns", "// A comment only.\n\n// Add returns"),
     {"run": "^TestAdd$", "cases": ["TestAdd/one", "TestAdd/two"], "fail_cases": ["TestAdd/one"],
      "fail_line": r"calc_test\.go"}, "STAYS_GREEN"),
    ("syntax", CALC.replace("return a + b", "return a +"),
     {"run": "^TestAdd$", "cases": ["TestAdd/one", "TestAdd/two"], "fail_cases": ["TestAdd/one"],
      "fail_line": r"calc_test\.go"}, "NO_COMPILE"),
    ("panic", CALC.replace("return a + b", 'panic("boom")'),
     {"run": "^TestAdd$", "cases": ["TestAdd/one", "TestAdd/two"], "fail_cases": ["TestAdd/one"],
      "fail_line": r"calc_test\.go"}, "CRASH"),
    ("absent", CALC.replace("a + b", "a - b"),
     {"run": "^TestAdd$", "cases": ["TestAdd/one", "TestAdd/three"], "fail_cases": ["TestAdd/three"],
      "fail_line": r"calc_test\.go"}, "ABSENT"),
    ("skip", CALC.replace("a + b", "a - b"),
     {"run": "^TestSkip$", "cases": ["TestSkip"], "fail_cases": ["TestSkip"], "fail_line": r"calc_test\.go"},
     "BASELINE_RED"),
    ("red", CALC.replace("a + b", "a - b"),
     {"run": "^TestRed$", "cases": ["TestRed"], "fail_cases": ["TestRed"], "fail_line": r"calc_test\.go"},
     "BASELINE_RED"),
]


def sh(cmd, cwd):
    subprocess.run(cmd, cwd=cwd, check=True, capture_output=True, text=True)


def main():
    keep = "--keep" in sys.argv
    tmp = tempfile.mkdtemp(prefix="faultrun-selftest.")
    try:
        repo = os.path.join(tmp, "repo")
        mod = os.path.join(repo, "mod")
        os.makedirs(mod)
        open(os.path.join(mod, "go.mod"), "w").write("module example.com/calc\n\ngo 1.21\n")
        open(os.path.join(mod, "calc.go"), "w").write(CALC)
        open(os.path.join(mod, "calc_test.go"), "w").write(CALC_TEST)
        sh(["git", "init", "-q", "-b", "main"], repo)
        sh(["git", "add", "-A"], repo)
        sh(["git", "-c", "user.name=selftest", "-c", "user.email=selftest@example.com", "commit", "-qm", "calc"], repo)

        man_dir = os.path.join(tmp, "manifest")
        os.makedirs(man_dir)
        rows = []
        for n, (name, content, fields, _) in enumerate(VARIANTS, 1):
            open(os.path.join(mod, "calc.go"), "w").write(content)
            diff = subprocess.run(["git", "diff"], cwd=repo, check=True, capture_output=True, text=True).stdout
            sh(["git", "checkout", "--", "mod/calc.go"], repo)
            open(os.path.join(man_dir, name + ".patch"), "w").write(diff)
            row = {"id": str(n), "check": "selftest-" + name, "checks": ["selftest-" + name], "faults": [n],
                   "kind": "mutant", "patch": name + ".patch", "dir": "mod", "package": ".", "tags": ""}
            row.update(fields)
            rows.append(row)
        manifest = os.path.join(man_dir, "manifest.jsonl")
        with open(manifest, "w") as f:
            for row in rows:
                f.write(json.dumps(row) + "\n")

        out = os.path.join(tmp, "out")
        cmd = [sys.executable, "-I", os.path.join(HERE, "faultrun.py"), repo, manifest, "--jobs", "3",
               "--out", out, "--timeout", "300"]
        p = subprocess.run(cmd, capture_output=True, text=True)
        sys.stdout.write(p.stdout)
        sys.stderr.write(p.stderr)
        got = {}
        if not os.path.exists(os.path.join(out, "results.jsonl")):
            print(f"SELFTEST FAIL: faultrun wrote no results (exit {p.returncode})")
            return 1
        for line in open(os.path.join(out, "results.jsonl")):
            rec = json.loads(line)
            got[rec["id"]] = rec
        ok = True
        print()
        for n, (name, _, fields, want) in enumerate(VARIANTS, 1):
            rec = got.get(str(n), {})
            v = rec.get("verdict", "MISSING")
            reason = rec.get("reason", "")
            # A BASELINE_RED must name the red case, so a red reached for another cause is not a pass.
            good = v == want and (want != "BASELINE_RED" or f"{fields['cases'][0]} " in reason)
            ok &= good
            print(f"selftest {n} {name:8} want {want:12} got {v:12} {'ok' if good else 'WRONG'}  {reason[:110]}")
        shown = got.get("1", {})
        print(f"selftest row 1 first failing line: {shown.get('first_failing_line')!r}; product line: "
              f"{shown.get('product_file')}:{shown.get('product_line')}")
        # A second run must find every row done and run nothing.
        p2 = subprocess.run(cmd, capture_output=True, text=True)
        resumed = "7 already done, 0 to run" in p2.stdout
        ok &= resumed
        print(f"selftest resume: {'ok' if resumed else 'WRONG'}: {p2.stdout.splitlines()[0] if p2.stdout else p2.stderr[:200]}")
        left = subprocess.run(["git", "-C", repo, "worktree", "list"], capture_output=True, text=True).stdout.strip().splitlines()
        clean = len(left) == 1 and subprocess.run(["git", "-C", repo, "status", "--porcelain"], capture_output=True, text=True).stdout == ""
        ok &= clean
        print(f"selftest checkout untouched and worktrees removed: {'ok' if clean else 'WRONG'} ({len(left)} worktree(s))")
        print("SELFTEST " + ("PASS" if ok else "FAIL") + (f" (kept {tmp})" if keep else ""))
        return 0 if ok else 1
    finally:
        if not keep:
            shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
