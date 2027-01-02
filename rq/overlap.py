import subprocess, re, sys
O, N, H = sys.argv[1:4]
G = "/legion/repos/github.com/cybermonklabs/legion"; S = "packages/envoy/internal/dispatch/store/migrations/"
git = lambda *a: subprocess.run(["git", "-C", G, *a], capture_output=True, text=True, errors="replace").stdout
mine = [f for f in git("diff", "--name-only", "--diff-filter=A", O, H, "--", S).split()]
theirs = [f for f in git("diff", "--name-only", "--diff-filter=A", O, N, "--", S).split()]
fn = re.compile(r"(?:create(?: or replace)?|alter|drop) function (?:if exists )?(?:public\.|\"public\"\.\")?\"?(\w+)", re.I)
m = {}
for f in mine:
    for n in fn.findall(git("show", f"{H}:{f}")): m.setdefault(n, []).append(f.split("/")[-1])
print("functions in my migrations:"); [print("  ", n, sorted(set(v))) for n, v in sorted(m.items())]
names = set(m) | {"refs_forms_owed", "refs_grammar_owed", "refs_forms_owe", "document_blocks_owe_asks"}
print("== their new migrations that name one of them")
for f in theirs:
    t = git("show", f"{N}:{f}")
    for i, l in enumerate(t.split("\n"), 1):
        hit = [n for n in names if re.search(r"\b" + n + r"\b", l)]
        if hit: print(f.split("/")[-1], i, l.strip()[:230])
