import subprocess, sys
# resolve.py <main commit> <my last head> <base of that head>: main's generated list without the names this change drops, and main's seedfinish.go with this change's two queries
main, head, base = sys.argv[1:]
G = "/legion/repos/github.com/cybermonklabs/legion"; W = "/legion/workspaces/cybermonklabs/legion/infra-10507.ref-queues/"
L = "packages/envoy/internal/dispatch/store/sqlfunctions_generated.go"; S = "packages/envoy/loadtest/seedfinish.go"
show = lambda c, f: subprocess.run(["git", "-C", G, "show", f"{c}:{f}"], capture_output=True, text=True, check=True).stdout
name = lambda l: l.split('"')[1] if l.startswith('\t"') else None
names = lambda t: {name(l) for l in t.split("\n") if name(l)}
dropped, added = names(show(base, L)) - names(show(head, L)), names(show(head, L)) - names(show(base, L))
assert not added, added
keep = [l for l in show(main, L).split("\n") if name(l) not in dropped]
text = subprocess.run(["gofmt"], input="\n".join(keep), capture_output=True, text=True, check=True).stdout
open(W + L, "w").write(text)
gone = names(show(main, L)) - names(text); assert gone == dropped and names(text) <= names(show(main, L))
print(len(gone), "names dropped:", *sorted(gone))
src = show(main, S).split("\n"); mine = show(head, S).split("\n"); n = 0
for k in ("\tsqlBlockIndexTables ", "\tsqlBlockIndexOwed "):
    i = [j for j, l in enumerate(src) if l.startswith(k)]; m = [l for l in mine if l.startswith(k)]
    assert len(i) == 1 and len(m) == 1; src[i[0]] = m[0]; n += 1
out = subprocess.run(["gofmt"], input="\n".join(src), capture_output=True, text=True, check=True).stdout
open(W + S, "w").write(out); print("seedfinish.go:", n, "queries of this change on main's file")
