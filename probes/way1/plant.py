"""plant.py <tree> <what> [text]: plants mistakes in packages/envoy/internal/dispatch/api. An external test file goes into api (package api_test) in the arm
before, and into api/integration (package integration_test) in the arm after. SETS has a build constraint for each of the five settings that a vet test asks for.

edit-test:       one comment line with <text> in an internal test file.
edit-library:    an exported function named by <text> in a library file, so that every package that imports api is built and checked again.
lint:            all mistakes that only a lint reports, in one tree: a wrong printf and a (*testing.M).Run in an internal and an external test file, and in a
                 library file a writer with Flush and no FlushError, once for each setting; a wrong printf through a wrapper of package apicode that neither
                 test file imports; a go_library and a go_test added to the BUILD file; a named test of storewriters and the test of lockwaits renamed.
types-internal, types-external: an unused import, a wrong type or a missing function, one of them for each setting.
export:          a library function whose name lost its capital letter; an external test file still calls it by the old name.
export-real:     DepsInput.IdentityCacheOff loses its capital letter in the whole package; identity_cache_test.go, in integration, sets it.
compiler:        a function without a body, in an internal and in an external test file, and in one internal file without a constraint.
compiler-lines:  a line that only the compiler refuses: go:embed without its import, go:linkname without unsafe, a misplaced go:noinline; one of them for each
                 setting, in an internal and in an external test file, and all three in one internal file without a constraint.
cycle:           an internal test file that imports routes, which imports api.
helper:          an external test file that calls a function which only an internal test file exports.
unlisted:        an external test file in api itself, in both arms.
"""
import pathlib, re, sys
root, what = pathlib.Path(sys.argv[1]), sys.argv[2]; A = root / "packages/envoy/internal/dispatch/api"; O = A / "integration"; after = O.is_dir(); B = A / "BUILD.bazel"; API = "github.com/sjawhar/envoy/internal/dispatch/api"
SETS = {"Linuxnotag": "linux && !e2e", "Linuxa": "linux && e2e && !testhooks", "Linuxb": "linux && testhooks", "Darwina": "darwin && !testhooks", "Darwinb": "darwin && testhooks"}
files, external = {}, []
def put(name, where, constraint, body):
    n = f"plant_{name.lower()}_{where}" + (".go" if where == "library" else "_test.go")
    out = after and where == "external"
    files[O / n if out else A / n] = (f"//go:build {constraint}\n\n" if constraint else "") + f"package {'integration_test' if out else 'api_test' if where == 'external' else 'api'}\n\n{body}"
    if out: external.append(n)
def printf(name): return f'import (\n\t"fmt"\n\t"testing"\n)\n\nfunc TestPlanted{name}(t *testing.T) {{\n\tt.Log(fmt.Sprintf("planted{name} %d", "text"))\n}}\n'
BAD = [lambda s: 'import "fmt"\n', lambda s: f'func planted{s}() int {{ return "text" }}\n', lambda s: f"func planted{s}() {{ plantedMissing{s}() }}\n"]
LINES = [lambda s: f"//go:embed BUILD.bazel\nvar plantedEmbed{s} string\n", lambda s: f"//go:linkname plantedLink{s} runtime.nanotime\nfunc plantedLink{s}() int64\n", lambda s: f"//go:noinline\nvar plantedLine{s} = 1\n"]
if what.startswith("edit-"):
    test = what == "edit-test"; t = sorted(x for x in A.glob("*.go") if x.name.endswith("_test.go") == test and re.search(r"^package api$", x.read_text(), re.M))[0]
    name = re.sub(r"\W", "", sys.argv[3].title())
    more = f"\n// Planted edit {sys.argv[3]}.\n" if test else f"\n// PlantedEdit{name} is an edit that changes what the package exports.\nfunc PlantedEdit{name}() string {{ return \"{name}\" }}\n"
    t.write_text(t.read_text() + more); print("edited", t.name); sys.exit()
for i, (s, c) in enumerate(SETS.items()):
    if what == "lint": [put(s, w, c, printf(s + w.capitalize())) for w in ("internal", "external")]
    if what == "types-internal": put(s, "internal", c, BAD[i % 3](s))
    if what == "types-external": put(s, "external", c, BAD[(i + 1) % 3](s))
    if what == "export": put(s, "library", c, f"func plantedExport{s}() int {{ return 1 }}\n\nvar _ = plantedExport{s}\n"); put(s, "external", c, f'import "{API}"\n\nvar _ = api.PlantedExport{s}()\n')
    if what == "compiler-lines": put(s, "internal", c, LINES[i % 3](s + "Internal")); put(s, "external", c, LINES[(i + 1) % 3](s + "External"))
    if what == "compiler": [put(s, w, c, f"func plantedNoBody{s}{w.capitalize()}()\n") for w in ("internal", "external")]
    if what == "lint":
        [put(s + "run", w, c, f'import "testing"\n\nfunc planted{s}{w.capitalize()}(m *testing.M) int {{ return m.Run() }}\n') for w in ("internal", "external")]
        put(s, "library", c, f"type planted{s} struct{{}}\n\nfunc (planted{s}) Flush() {{}}\n")
if what == "lint":
    c = root / "packages/envoy/internal/dispatch/api/apicode"; (c / "plant_facts.go").write_text('package apicode\n\nimport "fmt"\n\ntype Planted struct{}\n\nfunc (Planted) Sayf(format string, args ...any) string { return fmt.Sprintf(format, args...) }\n')
    put("facts", "library", "", 'import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"\n\nfunc PlantedSayer() apicode.Planted { return apicode.Planted{} }\n')
    put("facts", "internal", "", 'var _ = PlantedSayer().Sayf("plantedFactsInternal %d", "text")\n'); put("facts", "external", "", f'import "{API}"\n\nvar _ = api.PlantedSayer().Sayf("plantedFactsExternal %d", "text")\n')
if what == "compiler": put("plain", "internal", "", "func plantedNoBodyPlain()\n")
if what == "compiler-lines": put("plain", "internal", "", "\n".join(l("Plain") for l in LINES))
if what == "cycle": put("cycle", "internal", "", 'import _ "github.com/sjawhar/envoy/internal/dispatch/routes"\n')
if what == "helper": put("helper", "internal", "", "func PlantedHelper() int { return 1 }\n"); put("helper", "external", "", f'import "{API}"\n\nvar _ = api.PlantedHelper()\n')
if what == "unlisted": files[A / "plant_unlisted_external_test.go"] = "package api_test\n\n" + printf("Unlisted")
if what == "export-real":
    n = 0
    for x in A.glob("*.go"):
        t = x.read_text()
        if re.search(r"^package api$", t, re.M) and "IdentityCacheOff" in t: x.write_text(re.sub(r"\bIdentityCacheOff\b", "identityCacheOff", t)); n += 1
    assert n, "nothing renamed"; print("renamed in", n, "files"); sys.exit()
if what == "lint":
    for f, t in (("store_writer_lock_steps_test.go", "TestEveryApiStoreWriterTakesTheStoreLockOrder"), ("lock_waits_test.go", "TestTheRequestWritersLocksWaitPastTheRolesDefault")):
        x = A / f; y = x.read_text(); assert y.count(f"func {t}(") == 1, t; x.write_text(y.replace(f"func {t}(", f"func {t}Gone("))
    (A / "testdata/planted").mkdir(parents=True); (A / "testdata/planted/later.go").write_text('package planted\n\nimport "fmt"\n\nfunc Later() string { return fmt.Sprintf("plantedLaterLibrary %d", "text") }\n')
    (A / "testdata/planted/later_test.go").write_text("package planted\n\n" + printf("LaterTest"))
    B.write_text(B.read_text() + '\ngo_library(\n    name = "planted_later",\n    srcs = ["testdata/planted/later.go"],\n    importpath = "example.com/planted",\n)\n\ngo_test(\n    name = "planted_later_test",\n    size = "small",\n    srcs = ["testdata/planted/later_test.go"],\n    deadline = 60,\n    embed = [":planted_later"],\n)\n')
if not files: sys.exit(__doc__)
for n, t in files.items(): n.write_text(t)
if external:
    b = O / "BUILD.bazel"; t = b.read_text(); a = "    srcs = [\n"; assert t.count(a) == 1; b.write_text(t.replace(a, a + "".join(f'        "{n}",\n' for n in external)))
print(len(files), "files planted:", what, "after" if after else "before")
