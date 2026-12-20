package capabilitycensus

import (
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// serverPath is the Dispatch server's main package. The packages it links are the served
// program, whose every non-test package the module-wide checks read.
const serverPath = report.ModulePath + "/cmd/dispatch"

// servedPass holds, in the pass of the server's main package, the module-wide checks of the forms
// that carry no mapped error to the packages the server links besides package api's program,
// which the test pass of package api reads itself (sinkFaults, readOutside): no function of one
// changes a package-level variable of a package outside the module where it can hand it code of
// the module, or assigns a package-level error of the module after its declaration, and no type
// of one implements context.Context with an Err of its own unless a type of package api's program
// does too, since package api's pass reads ctx.Err by its own program alone. Each package the
// server links, followed through the imports of the summaries, must load (a summary of it in the
// program).
func servedPass(pass *analysis.Pass) error {
	prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
	byPath := map[string]*program.Package{}
	sentinels := map[string]bool{}
	for _, pkg := range prog.Packages {
		byPath[pkg.Path] = pkg
		for _, each := range pkg.Sentinels {
			sentinels[pkg.Strings[each.Var]] = true
		}
	}
	reach := func(root string) (map[string]bool, []string) {
		reached, queue := map[string]bool{root: true}, []string{root}
		var missing []string
		for len(queue) > 0 {
			path := queue[0]
			queue = queue[1:]
			pkg := byPath[path]
			if pkg == nil {
				missing = append(missing, path)
				continue
			}
			for _, imported := range pkg.Imports {
				if !reached[imported.Path] {
					reached[imported.Path] = true
					queue = append(queue, imported.Path)
				}
			}
		}
		return reached, missing
	}
	served, missing := reach(serverPath)
	api, _ := reach(apiPath)
	for _, path := range slices.Sorted(slices.Values(missing)) {
		report.Absence(pass, 0, "%s: %s: the census cannot load package %s, which the server links: the module-wide checks read every package the server links",
			checkInput, strings.TrimPrefix(serverPath, report.ModulePath+"/"), strings.TrimPrefix(path, report.ModulePath+"/"))
	}
	apiContext := false
	for path := range api {
		apiContext = apiContext || byPath[path] != nil && len(byPath[path].Contexts) > 0
	}
	for _, fn := range prog.Functions {
		if !served[fn.Package.Path] || api[fn.Package.Path] {
			continue
		}
		site := fn.Package.Site(fn.Function.At)
		for _, variable := range fn.Function.Assigns {
			name := fn.Package.Strings[variable]
			short := strings.TrimPrefix(name, report.ModulePath+"/")
			switch {
			case !report.InModule(packageOf(name)):
				program.Report(pass, site, "%s: %s: it changes %s, a package-level variable of a package outside the module: the census reads that package's calls "+
					"as carrying no error a writer maps only while the module keeps none of its state there", checkRule, fn.Name, short)
			case sentinels[name]:
				program.Report(pass, site, "%s: %s: it assigns %s, a package-level error of the module, after its declaration: the census follows a sentinel "+
					"as the error it was declared with only while no function assigns it", checkRule, fn.Name, short)
			}
		}
	}
	if apiContext {
		return nil
	}
	for _, path := range slices.Sorted(maps.Keys(served)) {
		pkg := byPath[path]
		if pkg == nil || api[path] {
			continue
		}
		for _, each := range pkg.Contexts {
			report.Absence(pass, 0, "%s: %s: %s implements context.Context with an Err of its own, and no type of package api's program does: the census reads "+
				"ctx.Err as carrying no mapped error only while no served type declares its own Err", checkRule, strings.TrimPrefix(path, report.ModulePath+"/"),
				strings.TrimPrefix(pkg.Strings[each], report.ModulePath+"/"))
		}
	}
	return nil
}
