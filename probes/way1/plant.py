"""plant.py <tree> <what> <text>: an edit of packages/daemon/internal/daemon, different for each <text>. Scratch (INFRA-9656).

edit-library:  what most library changes there are: a few lines in the bodies of three library files, no change of what the package exports.
edit-test:     one comment line in an internal test file.
"""
import pathlib, re, sys

root, what = pathlib.Path(sys.argv[1]), sys.argv[2]
name = re.sub(r"\W", "", sys.argv[3].title())
A = root / "packages/daemon/internal/daemon"
if what == "edit-library":
    for n, f in enumerate(("outbox.go", "issue_reconcile.go", "daemon.go")):
        t = A / f
        assert re.search(r"^package daemon$", t.read_text(), re.M), f
        t.write_text(t.read_text() + f'\n// planted{n}{name} is a measuring edit.\nfunc planted{n}{name}(ready bool) string {{\n\tif ready {{\n\t\treturn "{name}"\n\t}}\n\treturn "{f}"\n}}\n\nvar _ = planted{n}{name}\n')
    print("edited three library files:", name)
elif what == "edit-test":
    t = sorted(x for x in A.glob("*_test.go"))[0]
    t.write_text(t.read_text() + f"\n// Planted edit {name}.\n")
    print("edited", t.name)
else:
    sys.exit(__doc__)
