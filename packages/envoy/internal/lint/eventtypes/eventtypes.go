package eventtypes

import (
	"go/token"
	"slices"

	"golang.org/x/tools/go/analysis"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/report"
)

const (
	modelPackage     = report.ModulePath + "/internal/dispatch/model"
	contractsPackage = report.ModulePath + "/internal/contracts"
	rootPackage      = report.ModulePath + "/cmd/dispatch"
)

var Analyzer = newAnalyzer(Writers)

func newAnalyzer(writers []Writer) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "eventtypes",
		Doc:      "reports, in the pass of cmd/dispatch, a type a package of the Dispatch server gives an event (model.Event's Type) that contracts.DispatchEventTypes does not list, a value such a type is set from that the rule cannot follow to its strings, and an entry of eventtypes.Writers the rule no longer finds",
		Requires: []*analysis.Analyzer{writes},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, writers) },
	}
}

type Writer struct {
	Type, Into, From string
}

var Writers = []Writer{
	{"access_group.changed", "internal/dispatch/access/store.go", "internal/dispatch/access/store.go"},
	{"github_repository.invalidated", "internal/dispatch/delivery/github_authority.go", "internal/dispatch/delivery/github_authority.go"},
	{"issue.closed", "internal/dispatch/api/owner.go", "internal/dispatch/api/issue_patch.go"},
	{"issue.claimed", "internal/dispatch/api/owner.go", "internal/dispatch/api/issue_claim.go"},
	{"comment.delivery", "internal/dispatch/outbox/role_expiry_notices.go", "internal/dispatch/outbox/role_expiry_notices.go"},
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
				reportSite(pass, write.Into, "Dispatch writes %q (from %s), which contracts.DispatchEventTypes does not list: add the type, with its payload, to the DispatchEvent union and to EVENT_TYPE_MEMBERS in packages/contracts, and run `bun run gen:go` there",
					write.Type, write.From)
			}
		}
		for _, fault := range pkg.Faults {
			reportSite(pass, fault.At, cannot, fault.What, fault.Into)
		}
	}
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
