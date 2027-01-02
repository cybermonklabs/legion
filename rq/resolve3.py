import sys, re
root = sys.argv[1]
for f in ["bazel/casecap/fragments/packages/envoy/internal/dispatch/docs/docs_test.tsv", "bazel/test-case-exceptions.tsv", "packages/dispatch/e2e/acceptance/root-deletes.txt"]:
    p = root + "/" + f
    text = open(p, encoding="utf-8").read()
    out, n, inside = [], 0, False
    for line in text.splitlines(keepends=True):
        if line.startswith("<<<<<<< "):
            assert not inside; inside = True; n += 1; continue
        if line.startswith(">>>>>>> "):
            assert inside; inside = False; continue
        if not inside: out.append(line)
    assert not inside
    open(p, "w", encoding="utf-8").write("".join(out))
    print(f, "hunks removed:", n)
