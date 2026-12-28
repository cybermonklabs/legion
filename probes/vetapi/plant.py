"""plant.py <tree> <what> [text]: plants a mistake in packages/envoy/internal/dispatch/api, once for each of the five settings that a vet test asks for.

edit-test, edit-library: one comment line with <text>, in an internal test file or a library file.
findings:        a wrong printf, in an internal and in an external test file.
types-internal:  an unused import, a wrong type or a missing function in an internal test file, one of them for each setting.
types-external:  the same in an external test file.
export:          a library function whose name lost its capital letter; an external test file still calls it by the old name.
export-real:     DepsInput.IdentityCacheOff loses its capital letter in the whole package; identity_cache_test.go, an external file, sets it.
compiler:        a function without a body, in an internal and in an external test file.
compiler-plain:  the same in one internal file without a build constraint.
cycle:           an internal test file that imports routes, which imports api.
helper:          an external test file that calls a function which only an internal test file exports.
unlisted:        an external test file that `external` of vet_findings does not name.
rules:           for each setting a (*testing.M).Run in an internal and in an external test file (testmainrun), and in a library file a writer
                 that has Flush and no FlushError (flusherror, a code rule; every code rule leaves test files out).
facts:           a wrong printf through a wrapper of package apicode, which neither the internal nor the external test file imports: api hands it out.
later:           a go_library and a go_test added to the BUILD file, each with a wrong printf.
"""
import pathlib, re, sys
root, what = pathlib.Path(sys.argv[1]), sys.argv[2]; A = root / "packages/envoy/internal/dispatch/api"; B = A / "BUILD.bazel"; API = "github.com/sjawhar/envoy/internal/dispatch/api"
SETS = {"Linuxnotag": "linux && !e2e", "Linuxa": "linux && e2e && !testhooks", "Linuxb": "linux && testhooks", "Darwina": "darwin && !testhooks", "Darwinb": "darwin && testhooks"}
files, external = {}, []
def put(name, where, constraint, body):
    n = f"plant_{name.lower()}_{where}" + (".go" if where == "library" else "_test.go")
    files[n] = (f"//go:build {constraint}\n\n" if constraint else "") + f"package api{'_test' if where == 'external' else ''}\n\n{body}"
    if where == "external": external.append(n)
def printf(name): return f'import (\n\t"fmt"\n\t"testing"\n)\n\nfunc TestPlanted{name}(t *testing.T) {{\n\tt.Log(fmt.Sprintf("planted{name} %d", "text"))\n}}\n'
BAD = [lambda s: 'import "fmt"\n', lambda s: f'func planted{s}() int {{ return "text" }}\n', lambda s: f"func planted{s}() {{ plantedMissing{s}() }}\n"]
if what.startswith("edit-"):
    test = what == "edit-test"; t = sorted(x for x in A.glob("*.go") if x.name.endswith("_test.go") == test and re.search(r"^package api$", x.read_text(), re.M))[0]
    t.write_text(t.read_text() + f"\n// Planted edit {sys.argv[3]}.\n"); print("edited", t.name); sys.exit()
for i, (s, c) in enumerate(SETS.items()):
    if what == "findings": [put(s, w, c, printf(s + w.capitalize())) for w in ("internal", "external")]
    if what == "types-internal": put(s, "internal", c, BAD[i % 3](s))
    if what == "types-external": put(s, "external", c, BAD[(i + 1) % 3](s))
    if what == "export": put(s, "library", c, f"func plantedExport{s}() int {{ return 1 }}\n\nvar _ = plantedExport{s}\n"); put(s, "external", c, f'import "{API}"\n\nvar _ = api.PlantedExport{s}()\n')
    if what == "compiler": [put(s, w, c, f"func plantedNoBody{s}{w.capitalize()}()\n") for w in ("internal", "external")]
    if what == "rules":
        [put(s, w, c, f'import "testing"\n\nfunc planted{s}{w.capitalize()}(m *testing.M) int {{ return m.Run() }}\n') for w in ("internal", "external")]
        put(s, "library", c, f"type planted{s} struct{{}}\n\nfunc (planted{s}) Flush() {{}}\n")
if what == "facts":
    c = root / "packages/envoy/internal/dispatch/api/apicode"; (c / "plant_facts.go").write_text('package apicode\n\nimport "fmt"\n\ntype Planted struct{}\n\nfunc (Planted) Sayf(format string, args ...any) string { return fmt.Sprintf(format, args...) }\n')
    put("facts", "library", "", 'import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"\n\nfunc PlantedSayer() apicode.Planted { return apicode.Planted{} }\n')
    put("facts", "internal", "", 'var _ = PlantedSayer().Sayf("plantedFactsInternal %d", "text")\n'); put("facts", "external", "", f'import "{API}"\n\nvar _ = api.PlantedSayer().Sayf("plantedFactsExternal %d", "text")\n')
if what == "compiler-plain": put("plain", "internal", "", "func plantedNoBodyPlain()\n")
if what == "cycle": put("cycle", "internal", "", 'import _ "github.com/sjawhar/envoy/internal/dispatch/routes"\n')
if what == "helper": put("helper", "internal", "", "func PlantedHelper() int { return 1 }\n"); put("helper", "external", "", f'import "{API}"\n\nvar _ = api.PlantedHelper()\n')
if what == "unlisted": put("unlisted", "external", "", printf("Unlisted")); external = []
if what == "export-real":
    n = 0
    for x in A.glob("*.go"):
        t = x.read_text()
        if re.search(r"^package api$", t, re.M) and "IdentityCacheOff" in t: x.write_text(re.sub(r"\bIdentityCacheOff\b", "identityCacheOff", t)); n += 1
    assert n, "nothing renamed"; print("renamed in", n, "files"); sys.exit()
if what == "later":
    (A / "testdata/planted").mkdir(parents=True); (A / "testdata/planted/later.go").write_text('package planted\n\nimport "fmt"\n\nfunc Later() string { return fmt.Sprintf("plantedLaterLibrary %d", "text") }\n')
    (A / "testdata/planted/later_test.go").write_text("package planted\n\n" + printf("LaterTest"))
    B.write_text(B.read_text() + '\ngo_library(\n    name = "planted_later",\n    srcs = ["testdata/planted/later.go"],\n    importpath = "example.com/planted",\n)\n\ngo_test(\n    name = "planted_later_test",\n    size = "small",\n    srcs = ["testdata/planted/later_test.go"],\n    deadline = 60,\n    embed = [":planted_later"],\n)\n'); print("two targets planted"); sys.exit()
if not files: sys.exit(__doc__)
for n, t in files.items(): (A / n).write_text(t)
s = B.read_text(); a = '    external = [\n'
if a in s and external: B.write_text(s.replace(a, a + "".join(f'        "{n}",\n' for n in external)))
print(len(files), "files planted:", what)
