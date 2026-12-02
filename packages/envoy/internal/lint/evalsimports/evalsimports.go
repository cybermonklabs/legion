// Package evalsimports holds the rule that the second reading of the Legion measures,
// internal/dispatch/evals/independent, and its command, internal/dispatch/evals/independent/cmd,
// import no package of this module but the reading itself.
//
// The reading is the second side of R6's check of dispatch://INFRA-2916, which compares every
// Legion measure the eval routes answer against a reading of the requirement's words
// (internal/dispatch/evals/independent/independent.go). A check whose two sides are one function
// can never fail: a reading that imported legion/metrics, legionfacts or evals, or a constant of
// a package they read, would share the rules it checks. So each import of a non-test file of the
// two packages that names a package of this module other than the reading is reported, and one
// of the computations the reading is compared with is named as such.
package evalsimports

import (
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each import of a package of this module by a non-test file of the reading or
// its command, but of the reading itself.
var Analyzer = &analysis.Analyzer{
	Name: "evalsimports",
	Doc:  "reports an import of a package of this module, other than internal/dispatch/evals/independent, by a non-test file of that package or of its command",
	Run:  run,
}

const (
	// module is the prefix of every import path of this module.
	module = "github.com/sjawhar/envoy/"
	// reading is the reading's package, the one package of the module its files may import, and
	// command the package of its command.
	reading = module + "internal/dispatch/evals/independent"
	command = reading + "/cmd"
)

// computations are the packages that compute what the reading is compared with, each with the
// packages below it, named so a finding says which one the reading reached.
var computations = []string{
	module + "internal/dispatch/legion/metrics",
	module + "internal/dispatch/legionfacts",
	module + "internal/dispatch/evals",
}

func run(pass *analysis.Pass) (any, error) {
	if path := pass.Pkg.Path(); path != reading && path != command {
		return nil, nil
	}
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		for _, spec := range file.Imports {
			name := pass.TypesInfo.PkgNameOf(spec)
			if name == nil {
				report.Reportf(pass, spec.Pos(), "an import of %s whose package the rule cannot read", spec.Path.Value)
				continue
			}
			path := name.Imported().Path()
			if !strings.HasPrefix(path, module) || path == reading {
				continue
			}
			named := "a package of this module"
			for _, computation := range computations {
				if path == computation || strings.HasPrefix(path, computation+"/") {
					named = "the computation it is compared with"
				}
			}
			report.Reportf(pass, spec.Pos(), "the reading imports %s, %s: a reading that shares the code it checks can never disagree with it, so it imports no package of this module but %s",
				path, named, reading)
		}
	}
	return nil, nil
}
