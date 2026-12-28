"""Declare each fixture package under <root>/packages/**/testdata/src as Go targets, and print the targets.

A package's non-test files are a go_library, and its test files a nogo_test_findings that embeds it, as a test's vet twin is."""
import os, re, sys
root = sys.argv[1]; packages = {}
for base in ("packages/envoy/internal/lint", "packages/daemon/internal/zzfaults"):
    for top, dirs, files in os.walk(os.path.join(root, base)):
        rel = os.path.relpath(top, root)
        if "/testdata/src/" not in rel or "/zz" not in rel or not any(f.endswith(".go") for f in files): continue
        packages[tuple(rel.split("/testdata/src/", 1))] = sorted(files)
targets, skipped = [], []
for (home, path), files in sorted(packages.items()):
    where = home + "/testdata/src/" + path; read = lambda f: open(os.path.join(root, where, f)).read()
    def deps(names, own=None):
        out = set()
        for f in names:
            if not f.endswith(".go"): continue
            text = read(f); head = text[:re.search(r"(?m)^(func|type|var|const) ", text + "\nvar ").start()]
            for path_ in re.findall(r'(?m)^(?:import )?\s*(?:[\w.]+ )?"([^"]+)"', head):
                if path_ == own or path_ == "C": continue
                if (home, path_) in packages: out.add("//%s/testdata/src/%s:lib" % (home, path_))
                elif "." in path_.split("/")[0]: skipped.append((where, path_)); return None
        return sorted(out)
    code = [f for f in files if f.endswith((".go", ".s")) and not f.endswith("_test.go")]; tests = [f for f in files if f.endswith("_test.go")]
    text = 'load("@rules_go//go:def.bzl", "go_library")\nload("//bazel/go:vet.bzl", "nogo_test_findings")\n'
    libdeps = deps(code)
    if code and libdeps is not None:
        text += "go_library(name = 'lib', srcs = %r, importpath = %r, deps = %r, cgo = %r, visibility = ['//visibility:public'])\n" % (code, path, libdeps, any('import "C"' in read(f) for f in code if f.endswith(".go")))
        targets.append("//%s:lib" % where)
    testdeps = deps(tests, path)
    if tests and testdeps is not None and libdeps is not None:
        text += "nogo_test_findings(name = 't_vet', srcs = %r, embed = %r, importpath = %r, deps = %r, testonly = True, visibility = ['//visibility:public'])\n" % (tests, [":lib"] if code else [], path, testdeps)
        targets.append("//%s:t_vet" % where)
    open(os.path.join(root, where, "BUILD.bazel"), "w").write(text)
for row in skipped: print("SKIPPED", *row, file=sys.stderr)
print("\n".join(targets))
