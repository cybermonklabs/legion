// Package eventtypes holds the rule that every type the Dispatch server gives an event it writes is
// a type contracts.DispatchEventTypes lists. The list is generated from the DispatchEvent union of
// packages/contracts. An event feed reads its exclude_types query against it
// (parseEventExcludeTypes, internal/dispatch/api/events.go), and the keyword fill sorts every type
// on it (package textversions), so a type the server writes and the list lacks is one no reader of
// a feed can leave out, and one the web client's union does not name.
//
// An event's type is the Type field of model.Event (internal/dispatch/model). The rule reads each
// place a non-test file of the module sets it, by a key or by position in a struct literal or by
// an assignment, and follows the value back to the strings it can hold:
//
//   - a constant string expression, of any package;
//   - a local variable, through every value the package stores in it: an assignment, a
//     declaration, or a range over a literal or over a variable that only literals are stored in;
//   - a parameter of a function or method of the same package, through the argument of each call
//     of it there (a call of an interface method with the method's Id and signature included),
//     and through every value the function stores in it;
//   - a struct field or a package-level variable the same package declares, through every value
//     that package stores in it;
//   - the result of a call of a function or method of the same package, through each value it
//     returns and each value it stores in a named result;
//   - a conversion, through its operand, and a concatenation, through both of its operands;
//   - the type of another event, which adds none: it holds what that event's writer set, which
//     the writer's own pass follows, or what a row of the log holds, which a writer set.
//
// A value crosses into another package in two shapes, which object facts carry: a parameter of an
// exported function, and an exported field or package-level variable. Each one the rule followed
// is a sink of its package: the pass of each package that imports it follows the argument of each
// of its own calls of that function, and each value it stores in that field or variable, as it
// follows a value an event's type is set from, and reports a function it passes as a value. An
// exported field or variable no value its own package stores reaches is a fault unless a package
// the server reaches stores one there, so a field only a row's Scan or a decoder fills is reported
// as an unexported one is.
//
// A value of any other shape is a fault the rule reports at its place, so no writer of those
// shapes passes unseen: a call of a function of another package, of an interface method or
// through a function value; a field or variable another package declares; a parameter of a
// function literal, of a method whose name is exported (a call through an interface in another
// package may reach it), of a function the package also uses as a value, or of an unexported
// function no call of the package reaches; a receiver, and a range over one; a read of a map or a
// slice; a range over a variable an element write changes (v[i] = x) or over an exported
// package-level variable; one of several values of an assignment; a compound assignment; a
// concatenation onto a value that holds no string the rule finds (another event's type, or its
// own value reached again through a cycle of variables or of calls, as in t = t + ".x"); a
// parameter of an exported function, or an exported field or variable, that a concatenation joins
// into a type, since a package that calls or stores there would be checked against the value
// unjoined; a call that passes a slice to a variadic parameter, or another call's several results.
// Follow the new shape here, or set the type from a constant. The rule does not see a value
// written through a pointer (a row's Scan into &v), which is no store; no writer on the tree sets
// a type that way.
// Where a call of the package also reaches a method, the rule follows the calls it indexes and no
// other: it does not see a call through a method value of an interface method (f := i.m; f(x)),
// nor a call through an interface of a method of a generic type whose signature names the type's
// type parameters. Nor does it see an element write through another name for a slice it ranges
// over (s := v; s[0] = x), or in a function the slice is passed to.
//
// The empty string is no type: a writer that only takes an event owner's lock may build an event
// with none (owner.event("", ...) before events.Broker.LockOwners), and never appends it.
//
// A pass sees one package, so what each package finds is carried as a package fact (the analyzer
// that finds it, eventwrites, holds no rule and reports nothing): the pass of each package of the
// module exports the types it found and the faults, and, in package internal/contracts, the list
// DispatchEventTypes holds, with those of every package its non-test files import, directly or
// through another. The rule is judged in the pass of cmd/dispatch, the Dispatch server, over the
// packages its non-test files reach, so a fixture or a seeding command that writes events of its
// own is outside it. A type the list lacks is reported where the package that found it sets it,
// and each fault at its place. Writers holds the rule to the writers it is about, so it cannot
// pass by losing them: each entry the rule no longer finds is reported at cmd/dispatch's package
// clause, and so are a server that reaches no list and one whose packages write no type at all.
package eventtypes

import (
	"go/token"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const (
	// modelPackage declares model.Event, whose Type field is an event's type.
	modelPackage = report.ModulePath + "/internal/dispatch/model"
	// contractsPackage declares DispatchEventTypes, the list the types are held to.
	contractsPackage = report.ModulePath + "/internal/contracts"
	// rootPackage is the Dispatch server, whose pass judges the rule over the packages it reaches.
	rootPackage = report.ModulePath + "/cmd/dispatch"
)

// Analyzer reports, in the pass of cmd/dispatch, each type a package the server reaches gives an
// event that contracts.DispatchEventTypes does not list, each value an event's type is set from
// that the rule cannot follow, and each entry of Writers it no longer finds.
var Analyzer = newAnalyzer(Writers)

// newAnalyzer is the rule over writers, the census of the writers it must find: the module's own
// (Writers), or a test's.
func newAnalyzer(writers []Writer) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "eventtypes",
		Doc:      "reports, in the pass of cmd/dispatch, a type a package of the Dispatch server gives an event (model.Event's Type) that contracts.DispatchEventTypes does not list, a value such a type is set from that the rule cannot follow to its strings, and an entry of eventtypes.Writers the rule no longer finds",
		Requires: []*analysis.Analyzer{writes},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, writers) },
	}
}

// Writer is one writer the rule must find: the type it gives an event, the file where the value
// becomes the event's type (Into), and the file where the string is written (From), each by its
// path in the module, packages/envoy.
type Writer struct {
	Type, Into, From string
}

// Writers are the writers the rule is about, one of each shape it follows on the tree: if a
// refactor hid a shape from the rule, the rule would pass by seeing nothing of it.
var Writers = []Writer{
	// A string literal in a struct literal.
	{"access_group.changed", "internal/dispatch/access/store.go", "internal/dispatch/access/store.go"},
	// A constant of another package.
	{"github_repository.invalidated", "internal/dispatch/delivery/github_authority.go", "internal/dispatch/delivery/github_authority.go"},
	// A local variable, through a parameter of a method (owner.event).
	{"issue.closed", "internal/dispatch/api/owner.go", "internal/dispatch/api/issue_patch.go"},
	// A struct field, through two parameters (claimEvent, then owner.event).
	{"issue.claimed", "internal/dispatch/api/owner.go", "internal/dispatch/api/issue_claim.go"},
	// A struct field set in an assignment of several values.
	{"comment.delivery", "internal/dispatch/outbox/role_expiry_notices.go", "internal/dispatch/outbox/role_expiry_notices.go"},
	// A constant of another package, through a parameter of a function of the same package.
	{"document.retired", "internal/dispatch/docs/ask_blocks.go", "internal/dispatch/docs/retire.go"},
}

func run(pass *analysis.Pass, writers []Writer) error {
	if pass.Pkg.Path() != rootPackage {
		return nil
	}
	found := pass.ResultOf[writes].(*census)
	var list *Package
	for index := range found.Packages {
		if found.Packages[index].Listed {
			list = &found.Packages[index]
		}
	}
	switch {
	case list == nil:
		report.Absence(pass, token.NoPos, "the Dispatch server reaches no package %s that declares DispatchEventTypes, so the rule has no list to hold the types it writes to", contractsPackage)
	case list.Unread != "":
		reportSite(pass, list.ListAt, "contracts.DispatchEventTypes holds %s, which is no string constant, so the rule cannot read the list", list.Unread)
		list = nil
	}
	const cannot = "the rule cannot follow %s: an event's type is set from it at %s. Follow its shape in package eventtypes, or set the type from a constant"
	written := false
	var stores []string
	for _, pkg := range found.Packages {
		stores = append(stores, pkg.Stores...)
		for _, write := range pkg.Writes {
			written = true
			if list != nil && !slices.Contains(list.List, write.Type) {
				reportSite(pass, write.Into, "Dispatch writes %q (from %s), which contracts.DispatchEventTypes does not list: add the type, with its payload, to the DispatchEvent union and to EVENT_TYPE_MEMBERS in packages/contracts, and run `bun run contracts` at the repository root",
					write.Type, write.From)
			}
		}
		for _, fault := range pkg.Faults {
			reportSite(pass, fault.At, cannot, fault.What, fault.Into)
		}
	}
	// An exported field or variable its own package stores no value in is a fault unless another
	// package the server reaches stores one: a value only a row's Scan or a decoder writes there is
	// no store the rule sees.
	for _, pkg := range found.Packages {
		for _, unstored := range pkg.Unstored {
			if !slices.Contains(stores, unstored.Key) {
				reportSite(pass, unstored.Fault.At, cannot, unstored.Fault.What, unstored.Fault.Into)
			}
		}
	}
	if !written {
		report.Absence(pass, token.NoPos, "the rule finds no type a package of the Dispatch server gives an event (model.Event's Type), so it read nothing it could fail on")
	}
	for _, writer := range writers {
		if !finds(found.Packages, writer) {
			report.Absence(pass, token.NoPos, "eventtypes.Writers names %s, set in %s from %s, which the rule no longer finds: it lost that writer's shape, or the writer moved; follow the shape again, or update the entry",
				writer.Type, writer.Into, writer.From)
		}
	}
	return nil
}

// finds is whether a write of packages is writer's: its type, set in its Into file from a string
// of its From file.
func finds(packages []Package, writer Writer) bool {
	for _, pkg := range packages {
		for _, write := range pkg.Writes {
			if write.Type == writer.Type && write.Into.Path == writer.Into && write.From.Path == writer.From {
				return true
			}
		}
	}
	return false
}

// reportSite reports at site: at its own position where the site is in a file of the pass's
// package, which analysistest matches to the file's // want rows, at the site's file and line
// through report.At elsewhere, and at the package clause where neither can place it.
func reportSite(pass *analysis.Pass, site report.Site, format string, args ...any) {
	for _, file := range pass.Files {
		own, ok := report.SiteOf(pass, file.Package)
		if !ok || own.Path != site.Path {
			continue
		}
		lines := pass.Fset.File(file.Pos())
		if site.Line >= 1 && site.Line <= lines.LineCount() {
			report.Reportf(pass, lines.LineStart(site.Line)+token.Pos(max(site.Column-1, 0)), format, args...)
			return
		}
	}
	if err := report.At(pass, site, format, args...); err != nil {
		report.Absence(pass, token.NoPos, format, args...)
	}
}
