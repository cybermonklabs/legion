"""steps.py <log of bazel with --subcommands>: how many compiles and lints ran, and the names of what they made."""
import collections, re, sys
C = collections.Counter()
for l in open(sys.argv[1], errors="replace"):
    m = re.match(r"SUBCOMMAND: # (\S+) \[action '([^']*)'.*mnemonic: (\w+)", l)
    if m and m[3] in ("GoCompilePkg", "RunNogo"): C[m[3], re.sub(r"^(GoCompilePkg|Running nogo on) ", "", m[2]).rsplit("/", 1)[-1]] += 1
print(sum(n for (k, _), n in C.items() if k == "GoCompilePkg"), "compiles,", sum(n for (k, _), n in C.items() if k == "RunNogo"), "lints")
for (k, w), n in sorted(C.items()): print(f"  {n} {k} {w}")
