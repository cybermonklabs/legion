// Package registrationrefusals holds the rules of the listener's registration refusals
// (cmd/listener), read from the listener's non-test files with their full types.
//
// Every answer of the registration route (POST /v1/interests/subscribe, the listener's
// subscribeRoute) that is no 2xx answer is written through the registration refusal writer, a
// method of registrationRefusals, which counts it under its cause, or after the route's count of
// its cause (registrationRefusals.count) in the same block. The rule reads the route from the
// handler of each Handle and HandleFunc of net/http whose pattern serves the route's path, the most
// specific of each mux and host, the /v1/ middleware among them, from the handler of each
// http.Server and each call of http.ListenAndServe, ListenAndServeTLS, Serve and ServeTLS, which
// serves every path, and from each function of the package that code names, transitively, outside
// the branches the route's path cannot take. A pattern is a constant, or a field of a struct of the
// package whose every write is a constant; any other pattern is reported, and so are a pattern with
// a wildcard that can serve the route and a registration called in another form or taken as a
// value. Each handler on the route resolves to code of the package: a function or function
// literal, a value of a type of the package through its ServeHTTP, an http.HandlerFunc
// conversion, what a function of the package returns, a local or package value through each of
// its definitions, a field through each of its writes, a parameter through what each call of its
// function hands it, or a ServeMux, whose patterns the rule reads; the rule walks the code each
// resolves to. A handler that resolves to nothing else is reported, and so is a handler of the
// route handed to a function of another package, such as http.TimeoutHandler, http.StripPrefix or
// http.MaxBytesHandler, which write answers of their own; the mux's registration (Handle,
// HandleFunc) is no such hand-off. The walk must reach apiAuth and startingGate.ahead, the /v1/
// middleware, and the route must call the refusal writer.
//
// The writer is any value whose type implements http.ResponseWriter, and a value of another type
// it flows into through a definition, a multi-value assignment, a function's result, a conversion
// or a type assertion, or a parameter of a function value it is handed. On the route, the rule
// reports a method of the writer other than Header, called or taken as a method value; the writer
// handed to a function of another package (http.MaxBytesReader aside), to an interface method, or
// to a function value the rule cannot resolve to functions of the package; a ServeHTTP whose
// handler does not resolve as above (a middleware's next http.Handler does, through what each
// call of the middleware hands it, and a ServeMux's does); and the writer stored into a slice, a
// map, a struct field, a channel or a package variable, unless the struct is itself a writer. A
// call that hands the writer a 2xx status of net/http writes no refusal. A write in a function the
// writer is handed to is reported at each call that hands it the writer from code the route enters
// as a handler, naming the write; any other write is reported where it is.
//
// Every constant of type registrationRefusal that the listener declares is an element of
// registrationRefusalCauses, the cause labels of envoy_registrations_refused_total, and every
// element of that list is an identifier of such a constant. A constant expression of the type
// whose value no listed constant holds, and a conversion or sum that makes a value of the type
// from a value that is no constant, are reported too, so the list holds every cause the code can
// count. TestTheRefusalCausesAreTheDocsList (cmd/listener) holds docs/architecture.md's list of
// registration refusals to registrationRefusalCauses.
package registrationrefusals

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

var Analyzer = &analysis.Analyzer{
	Name: "registrationrefusals",
	Doc:  "reports, in cmd/listener, an answer of the registration route written around the registration refusal writer or handed to code the rule cannot follow, a route pattern or handler the rule cannot read, a walk of the route that misses the /v1/ middleware, and a registrationRefusal constant outside registrationRefusalCauses",
	Run:  run,
}

const listenerPackage = report.ModulePath + "/cmd/listener"

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != listenerPackage {
		return nil, nil
	}
	var files []*ast.File
	for _, file := range pass.Files {
		if !strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			files = append(files, file)
		}
	}
	checkCauses(pass, files)
	checkRoute(pass, files)
	return nil, nil
}

func typeNamed(pass *analysis.Pass, name string) *types.TypeName {
	named, _ := pass.Pkg.Scope().Lookup(name).(*types.TypeName)
	return named
}

func netHTTP(pass *analysis.Pass) *types.Package {
	for _, imported := range pass.Pkg.Imports() {
		if imported.Path() == "net/http" {
			return imported
		}
	}
	return nil
}
