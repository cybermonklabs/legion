import re, subprocess, sys
# shards.py <pkgdir relative to packages/envoy> <shards> <label prefix> <test names...>
pkg, shards, prefix = sys.argv[1], int(sys.argv[2]), sys.argv[3]
out = subprocess.run(["go", "-C", "/legion/workspaces/cybermonklabs/legion/infra-9373/packages/envoy", "list", "-tags", __import__("os").environ.get("GOTAGS", ""), "-f",
    "{{range .TestGoFiles}}{{.}}\n{{end}}{{range .XTestGoFiles}}{{.}}\n{{end}}", "./" + pkg], capture_output=True, text=True, check=True).stdout.split()
files = sorted(f for f in out if f not in __import__('os').environ.get('EXCLUDE', '').split())
pat = re.compile(r"^func (Test\w*)\(\s*\w+\s+\*\w+\.T\s*\)", re.M)
tests = []
for f in files:
    src = open("/legion/workspaces/cybermonklabs/legion/infra-9373/packages/envoy/" + pkg + "/" + f).read()
    tests += pat.findall(src)
print("declared", len(tests), file=sys.stderr)
pos = {t: i for i, t in enumerate(tests)}
for name in sys.argv[4:]:
    if name not in pos:
        print(name, "MISSING"); continue
    i = pos[name] % shards
    print(name, prefix + ("" if i == 0 else "_shard_%d" % (i + 1)))
