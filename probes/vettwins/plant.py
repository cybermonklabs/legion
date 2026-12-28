"""plant.py <tree> edit|findings|types-internal|types-external|compiler|cycle: writes test files into packages with a vet twin and names them in the BUILD file.

edit:            one comment line in an internal test file of dispatch/api and of dispatch/mergebot, so that their twins run again.
findings:        in dispatch/graphcensus one wrong printf for each setting that a vet test asks for, once in an internal and once in an external test file, each with a name of its
                 own; and an external file that misuses a printf wrapper which an internal test file declares, so the finding needs the facts of the tested package.
types-internal:  in test files that only darwin builds: an unused import (graphcensus), a wrong type (kvwatch), a missing function (bus). The lint names the first type error alone, so one a package.
types-external:  the same three in external test files, each in another of the three packages.
compiler:        mistakes that only the compiler reports, all in one darwin file of graphcensus.
cycle:           an internal darwin file of graphcensus that imports a package which imports graphcensus.
"""
import pathlib, re, sys
root, what = pathlib.Path(sys.argv[1]), sys.argv[2]; I = "packages/envoy/internal/"; GC, KV, BUS = I + "dispatch/graphcensus", I + "kvwatch", I + "bus"
SETS = {"all": "", "linuxnotag": "linux && !e2e", "linuxa": "linux && e2e && !testhooks", "linuxb": "linux && testhooks", "darwina": "darwin && !testhooks", "darwinb": "darwin && testhooks"}
files = {}
def put(pkg, name, constraint, where, body):
    p = pkg.rsplit("/", 1)[1]; files[pkg, name] = (f"//go:build {constraint}\n\n" if constraint else "") + f"package {p}{'_test' if where == 'external' else ''}\n\n{body}"
if what == "edit":
    for pkg, f in ((I + "dispatch/api", None), (I + "dispatch/mergebot", None)):
        t = sorted(x for x in (root / pkg).glob("*_test.go") if re.search(rf"^package {pkg.rsplit('/', 1)[1]}$", x.read_text(), re.M))[0]; t.write_text(t.read_text() + "\n// Planted edit.\n"); print("edited", t.relative_to(root))
    sys.exit()
if what == "findings":
    for s, c in SETS.items():
        for where in ("internal", "external"):
            f = f"plant{s.capitalize()}{where.capitalize()}"; put(GC, f"plant_{s}_{where}_test.go", c, where, f'import (\n\t"fmt"\n\t"testing"\n)\n\nfunc TestP{f[1:]}(t *testing.T) {{\n\tt.Log(fmt.Sprintf("{f} %d", "text"))\n}}\n')
    put(GC, "plant_wrapper_internal_test.go", "", "internal", 'import "fmt"\n\n// PlantedWrap formats as fmt.Sprintf does.\nfunc PlantedWrap(format string, args ...any) string { return fmt.Sprintf(format, args...) }\n')
    put(GC, "plant_wrapper_external_test.go", "", "external", 'import (\n\t"testing"\n\n\t"github.com/sjawhar/envoy/internal/dispatch/graphcensus"\n)\n\nfunc TestPlantedWrap(t *testing.T) { t.Log(graphcensus.PlantedWrap("plantWrapper %d", "text")) }\n')
BAD = {"unused import": 'import "fmt"\n', "wrong type": 'func plantedType() int { return "text" }\n', "missing function": "func plantedCall() { plantedMissing() }\n"}
if what == "types-internal":
    for pkg, b in zip((GC, KV, BUS), BAD.values()): put(pkg, "plant_types_internal_test.go", "darwin", "internal", b)
if what == "types-external":
    for pkg, b in zip((KV, BUS, GC), BAD.values()): put(pkg, "plant_types_external_test.go", "darwin", "external", b)
if what == "compiler": put(GC, "plant_compiler_internal_test.go", "darwin", "internal", 'import _ "embed"\n\nfunc plantedNoBody()\n\n//go:noinline\nvar plantedDirective = 1\n\nvar plantedLarge [1 << 50]byte\n\n//go:linkname plantedLink runtime.fastrand\nfunc plantedLink() uint32 { return 0 }\n\nfunc plantedEmbed() {\n\t//go:embed graphcensus.go\n\tvar plantedInner string\n\t_ = plantedInner\n}\n')
if what == "cycle": put(GC, "plant_cycle_internal_test.go", "darwin", "internal", 'import _ "github.com/sjawhar/envoy/internal/dispatch/docs"\n')
if not files: sys.exit(__doc__)
for pkg in {p for p, _ in files}:
    b = root / pkg / "BUILD.bazel"; s = b.read_text(); a = f'    name = "{pkg.rsplit("/", 1)[1]}_test",\n'; assert s.count(a) == 1, (pkg, "the test's name"); i = s.index("    srcs = [\n", s.index(a)) + len("    srcs = [\n")
    b.write_text(s[:i] + "".join(f'        "{n}",\n' for p, n in sorted(files) if p == pkg) + s[i:])
for (pkg, n), t in files.items(): (root / pkg / n).write_text(t)
print(f"{len(files)} files planted: {what}")
