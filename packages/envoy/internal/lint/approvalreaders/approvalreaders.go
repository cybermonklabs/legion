// Package approvalreaders holds the two arms of the approval reader inventory over the module's
// Go code: each declaration that holds model.ArtifactReview, and each file whose strings name
// artifact_reviews, has an anchor of the inventory in it.
//
// The approval reader inventory, packages/contracts/testdata/approval-readers.json, lists every
// reader of an approval in the repository (packages/contracts/src/approval-readers.test.ts
// describes its members), each with anchors: a file, relative to packages/, and a text that stands
// in it. An anchor of this module may name a package directory instead, written with a trailing /,
// whose text stands in one of its non-test Go files, so a declaration can move between the files of
// its package without moving its anchor. go vet gives an analyzer no file outside the module, so
// Anchors holds the inventory's anchors of this module's files.
//
// The holding arm reads the declarations at the top level of each non-test file: a function, or a
// type or variable spec, a spec of a declaration without parentheses with its keyword. A
// declaration holds the review where it holds one of these:
//   - a declared type, named or an alias, whose type reaches the review through its storage: a
//     field of a struct, the element of a pointer, slice, array, map or channel, a type argument
//     (of another module's generic type too), and the storage of each named type of the module it
//     reaches;
//   - a variable, parameter or result, or a type written in the source, that is the review or
//     reaches it through storage of its own, entering no named type of the module.
//
// Such a declaration is reported where the text of no anchor of its file, or of its package's
// directory, starts inside it.
//
// The select arm reads each non-test file's strings: each statement package sqltext folds
// (literals, + chains, constants and package-level string variables of the module) and the value
// of each constant expression, lower-cased with its whitespace collapsed. A file whose string
// names artifact_reviews as SQL names it, bare, quoted or schema-qualified after no other
// character of a name, is reported at that string where the text of no anchor of the file, or of
// its package's directory, stands in the file. The packages Excluded names are outside the select
// arm.
//
// An anchor of a non-test file of the pass's package whose text is empty or not in its file is
// reported at the file's package clause, and an anchor of the package's directory whose text is
// empty or in none of its non-test files at the package clause of its first file by name.
package approvalreaders

import (
	"cmp"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each declaration of a non-test file that holds model.ArtifactReview, and each
// non-test file outside Excluded whose string names artifact_reviews, where no anchor of the
// inventory stands, and each anchor of a non-test file or of a package's directory that cites text
// it does not hold.
var Analyzer = newAnalyzer(Anchors)

// newAnalyzer is the rule over anchors, the anchors of the inventory in files of the module: the
// module's own (Anchors), or a test's.
func newAnalyzer(anchors []Anchor) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "approvalreaders",
		Doc:      "reports a declaration of a non-test file that holds model.ArtifactReview, and a non-test file outside the packages approvalreaders.Excluded names whose string names artifact_reviews, in which no anchor of the approval reader inventory (approvalreaders.Anchors) starts, and an anchor of a non-test file, or of a package directory, that cites text its file, or each non-test file of the directory, does not hold",
		Requires: []*analysis.Analyzer{sqltext.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, anchors) },
	}
}

// Anchor is an anchor of the inventory in a file of this module: its entry's id, its file as the
// inventory writes it (relative to packages/, "envoy/..."), or its package directory with a
// trailing /, and its text.
type Anchor struct {
	ID, File, Text string
}

// Anchors is each anchor of packages/contracts/testdata/approval-readers.json whose file is a file
// of this module, in the inventory's order.
var Anchors = []Anchor{
	{"G1", "envoy/internal/dispatch/model/", "type ArtifactReview struct {"},
	{"G2", "envoy/internal/dispatch/docs/approval_review.go", "func ScanReview("},
	{"G2", "envoy/internal/dispatch/docs/approval_review.go", "const ReviewColumns ="},
	{"G2", "envoy/internal/dispatch/docs/approval_review.go", "func LatestApprovedReview("},
	{"G2", "envoy/internal/dispatch/docs/approval_review.go", "func NewestReview("},
	{"G2", "envoy/internal/dispatch/docs/approval_review.go", "func namedDocumentsApproved("},
	{"G2", "envoy/internal/dispatch/docs/approval_review.go", "func newestReview("},
	{"G2", "envoy/internal/dispatch/docs/approval_review.go", "func changesRequestedSince("},
	{"G3", "envoy/internal/dispatch/api/reviews.go", "func (s *server) loadReviews("},
	{"G3", "envoy/internal/dispatch/api/reviews.go", "func applyApprovals("},
	{"G3", "envoy/internal/dispatch/api/reviews.go", "type approvalFacts struct {"},
	{"G3", "envoy/internal/dispatch/inbox/inboxsql/gates.go", "var GateReviews ="},
	{"G3", "envoy/internal/dispatch/api/approval_gate.go", "func queueApprovalGates("},
	{"G3", "envoy/internal/dispatch/inbox/statement.go", "func build("},
	{"G3", "envoy/internal/dispatch/api/me_inbox.go", "func decodeInboxGates("},
	{"G3", "envoy/internal/dispatch/api/reviews.go", "func scanLatestReviews("},
	{"G3", "envoy/internal/dispatch/api/reviews.go", "func queueApprovalFacts("},
	{"G3", "envoy/internal/dispatch/api/reviews.go", "func (s *server) listArtifactReviews("},
	{"G3", "envoy/internal/dispatch/api/v2_documents.go", "func (s *server) listArtifactReviewsV2("},
	{"G4", "envoy/internal/dispatch/api/display_trees.go", "type artifactReviewRead struct {"},
	{"G4", "envoy/internal/dispatch/displaymodel/approvals.go", "type ArtifactApprovalWithTree struct {"},
	{"G4", "envoy/internal/dispatch/api/display_trees.go", "type artifactRead struct {"},
	{"G4", "envoy/internal/dispatch/api/display_trees.go", "func artifactReviewReads("},
	{"G5", "envoy/internal/dispatch/api/v2_documents.go", "type artifactV2 struct {"},
	{"G5", "envoy/internal/dispatch/api/openapi_tables.go", "\"ArtifactApprovalWithTrees\""},
	{"G6", "envoy/internal/dispatch/docs/ledger.go", "func (l *Ledger) PendingReview("},
	{"G6", "envoy/internal/dispatch/api/write_advice.go", "ledger.PendingReview(artifactID)"},
	{"G6", "envoy/internal/dispatch/docs/ledger.go", "type Ledger struct {"},
	{"G6", "envoy/internal/dispatch/docs/ledger.go", "func recordPendingReview("},
	{"G6", "envoy/internal/dispatch/docs/settlement.go", "type settlement struct {"},
	{"G6", "envoy/internal/dispatch/docs/ask_roll_window.go", "type blockWriteReads struct {"},
	{"G6", "envoy/internal/dispatch/api/write_advice.go", "func newestReviewAsApproval("},
	{"G6", "envoy/internal/dispatch/api/write_advice.go", "func supersededBy("},
	{"G7", "envoy/internal/dispatch/docs/approval_carry.go", "func writeCarriedReview("},
	{"G7", "envoy/internal/dispatch/docs/approval_carry.go", "func approvalOrigin(newest model.ArtifactReview) int {"},
	{"G7", "envoy/internal/dispatch/docs/approval_carry.go", "func (s *Service) carryApproval("},
	{"G7", "envoy/internal/dispatch/docs/approval_carry.go", "func CarryUploadedApproval("},
	{"G7", "envoy/internal/dispatch/docs/ask_lifecycle.go", "func (s *Service) followVersion("},
	{"G7", "envoy/internal/dispatch/docs/approval_carry.go", "func (s *Service) carryStandingApproval("},
	{"G7", "envoy/internal/dispatch/docs/approval_carry.go", "func carryNewestApproval("},
	{"G7", "envoy/internal/dispatch/docs/approval_carry.go", "func restoredReason("},
	{"G7", "envoy/internal/dispatch/docs/approval_carry.go", "func approverAnswers("},
	{"G9", "envoy/internal/dispatch/api/document_as_of.go", "func approvalAtTheCut("},
	{"G10", "envoy/internal/dispatch/model/", "type ArtifactApproval struct {"},
	{"G11", "envoy/internal/dispatch/model/", "type ArtifactReviewEventPayload struct {"},
	{"G12", "envoy/internal/dispatch/docs/approval_review.go", "func queueReview("},
	{"G12", "envoy/internal/dispatch/docs/approval_review.go", "func QueueReview("},
	{"G12", "envoy/internal/dispatch/docs/approval_review.go", "func (l *Ledger) QueueReview("},
	{"G13", "envoy/internal/dispatch/outbox/batch_read.go", "json.Unmarshal(payload, &item.event.Payload)"},
	{"G13", "envoy/internal/dispatch/outbox/publisher.go", "func publishBatch("},
	{"G14", "envoy/internal/contracts/dispatch_frame_generated.go", "const dispatchFrameSchemaJSON"},
	{"G14", "envoy/cmd/listener/edge_frames.go", "contracts.DispatchPayloadIsEvent(payload)"},
	{"G15", "envoy/internal/dispatch/api/route_api_v1_artifacts_{id}_reviews+post.go", "Response: model.ArtifactReview{}"},
	{"G15", "envoy/internal/dispatch/api/route_api_v1_artifacts_{id}_versions_{number}_reviews+post.go", "Response: model.ArtifactReview{}"},
	{"G15", "envoy/internal/dispatch/api/route_api_v1_artifacts_{id}_plan-reviews+post.go", "Response: model.ArtifactReview{}"},
	{"G15", "envoy/internal/dispatch/api/route_api_v2_artifacts_{id}_reviews+post.go", "Response: model.ArtifactReview{}"},
	{"G15", "envoy/internal/dispatch/api/route_api_v2_artifacts_{id}_plan-reviews+post.go", "Response: model.ArtifactReview{}"},
	{"G16", "envoy/internal/dispatch/api/reviews_mine.go", "func (s *server) listMyReviews("},
	{"G16", "envoy/internal/dispatch/api/reviews_mine.go", "func (s *server) readMyReviews("},
	{"G16", "envoy/internal/dispatch/api/reviews_mine.go", "type myReviewRead struct {"},
	{"G16", "envoy/internal/dispatch/api/reviews_mine.go", "type myReviewsRead struct {"},
	{"G16", "envoy/internal/dispatch/api/route_api_v1_me_reviews+get.go", "\"/api/v1/me/reviews\""},
	{"G16", "envoy/internal/dispatch/api/route_api_v1_me_reviews+get.go", "Response: myReviewsRead{}"},
	{"G17", "envoy/internal/dispatch/api/spec_terms.go", "func (f SpecForm) approvedSpecTexts("},
	{"G17", "envoy/internal/dispatch/api/spec_terms.go", "var definitionJoinsQuery ="},
	{"G18", "envoy/internal/dispatch/texttreefill/texttreefill.go", "textSource(kindReview, \"artifact_reviews\", \"reason\")"},
	{"G18", "envoy/internal/dispatch/texttreefill/texttreefill.go", "func readSource("},
	{"G19", "envoy/internal/dispatch/api/artifact_removal.go", "func artifactIsUntouched("},
	{"G20", "envoy/internal/dispatch/asof/shadows.go", "{Table: \"artifact_reviews\", Definition: createdByTheCut(\"artifact_reviews\")}"},
	{"G20", "envoy/internal/dispatch/asof/shadows.go", "func createdByTheCut("},
	{"G20", "envoy/internal/dispatch/asof/shadows.go", "func shadowList("},
	{"G21", "envoy/internal/dispatch/docs/decision_writes.go", "func newestApproval("},
	{"G21", "envoy/internal/dispatch/docs/decision_writes.go", "func (r *issueRestore) reportApprovals("},
	{"G22", "envoy/internal/dispatch/api/reviews.go", "func (s *server) recordReview("},
	{"G22", "envoy/internal/dispatch/api/reviews.go", "func (s *server) queueApprovalReviews("},
	{"G22", "envoy/internal/dispatch/api/reviews.go", "func (s *server) openApprovalAsk("},
	{"G22", "envoy/internal/dispatch/api/reviews.go", "func (s *server) recordPlanReview("},
	{"G23", "envoy/internal/dispatch/api/results_settled_check.go", "var latestVerificationApprovalSQL ="},
	{"G23", "envoy/internal/dispatch/docs/approval_review.go", "func StandingDesignVersionSQL("},
	{"G23", "envoy/internal/dispatch/api/results.go", "func indexedCheckBlock("},
	{"G23", "envoy/internal/dispatch/api/check_states.go", "func (c *checkStatesSettler) beforeMergeChecks("},
	{"G24", "envoy/internal/dispatch/api/parent_approval.go", "type parentApprovalResponse struct"},
	{"G24", "envoy/internal/dispatch/api/parent_approval.go", "func unrecordedParentApproval("},
	{"G24", "envoy/internal/dispatch/api/parent_approval.go", "type parentApprovalDocument struct"},
	{"G24", "envoy/internal/dispatch/api/parent_approval.go", "func (s *server) takeParentApproval("},
	{"G24", "envoy/internal/dispatch/api/parent_approval.go", "func readNewestDesignReview("},
	{"G24", "envoy/internal/dispatch/api/parent_approval.go", "func readParentApprovalBasis("},
	{"G24", "envoy/internal/dispatch/docs/approval_review.go", "func (l *Ledger) PlanParentReview("},
	{"C9", "envoy/internal/dispatch/api/openapi.go", "additionalProperties"},
	{"T12", "envoy/cmd/listener/edge_frames.go", "contracts.DispatchPayloadIsEvent(payload)"},
}

// Excluded names each package, with the packages under it, whose strings the select arm does not
// read, with the reason.
var Excluded = map[string]string{
	report.ModulePath + "/internal/lint": "the code-rule analyzers name the tables their rules are about, and read no row of artifact_reviews",
}

const (
	// modelPath is the package that declares the review, and reviewName its name.
	modelPath  = report.ModulePath + "/internal/dispatch/model"
	reviewName = "ArtifactReview"
	// inventory is the file of the inventory, from the repository's root.
	inventory = "packages/contracts/testdata/approval-readers.json"
	// fileRoot is the directory, from packages/, of the module's files, as an anchor names them.
	fileRoot = "envoy/"
)

var reviewTable = sqltext.TablePattern("artifact_reviews")

var (
	// namesTable matches a string that names the table after no other character of a name: a
	// column it qualifies (artifact_reviews.id) matches, an index named after it does not.
	namesTable = regexp.MustCompile(`(?:^|[^\w.])` + reviewTable)
	// selectsTable matches a string that reads the table after a from or a join.
	selectsTable = regexp.MustCompile(`\b(?:from|join)\s+` + reviewTable)
)

// unit is a declaration at the top level of a file, by the name it is listed by, and its span.
type unit struct {
	name       string
	start, end token.Pos
}

// reading is a string of a file that names the table: where it stands, the declaration that holds
// it, and its text.
type reading struct {
	pos      token.Pos
	in, text string
}

func run(pass *analysis.Pass, anchors []Anchor) error {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	// files is each non-test file of the pass, by its token.File, with its name as an anchor
	// names it; offsets is, by that name, where each anchor's text stands in it; dirs is the
	// directory of each, as an anchor names it, and held, by its index in anchors, whether one of
	// them holds the text of an anchor of its directory.
	files := map[*token.File]*ast.File{}
	names := map[*ast.File]string{}
	offsets := map[string][]int{}
	dirs := map[string]bool{}
	held := map[int]bool{}
	for _, file := range pass.Files {
		filename := pass.Fset.File(file.Pos()).Name()
		if strings.HasSuffix(filename, "_test.go") {
			continue
		}
		site, ok := report.SiteOf(pass, file.Package)
		if !ok {
			continue
		}
		name := fileRoot + site.Path
		files[pass.Fset.File(file.Pos())] = file
		names[file] = name
		dirs[path.Dir(name)+"/"] = true
		offsets[name] = anchorOffsets(pass, file, filename, name, anchors, held)
	}
	if len(files) == 0 {
		return nil
	}
	for i, anchor := range anchors {
		if dirs[anchor.File] && !held[i] {
			report.Absence(pass, token.NoPos, "anchor %s of the approval reader inventory (%s) cites %q, which no non-test file of %s holds, so it lists nothing: correct it there and in approvalreaders.Anchors",
				anchor.ID, inventory, anchor.Text, anchor.File)
		}
	}
	anchoredWithin := func(file *ast.File, start, end token.Pos) bool {
		from, to := pass.Fset.PositionFor(start, false).Offset, pass.Fset.PositionFor(end, false).Offset
		return slices.ContainsFunc(offsets[names[file]], func(offset int) bool { return offset >= from && offset < to })
	}
	fileOf := func(pos token.Pos) *ast.File { return files[pass.Fset.File(pos)] }

	// The holding arm.
	type holding struct {
		pos  token.Pos
		what string
	}
	var found []holding
	for ident, object := range pass.TypesInfo.Defs {
		if object == nil || fileOf(ident.Pos()) == nil {
			continue
		}
		switch object := object.(type) {
		case *types.TypeName:
			if !isReview(object) && reaches(object.Type(), map[*types.Named]bool{}) {
				found = append(found, holding{ident.Pos(), "type " + object.Name()})
			}
		case *types.Var:
			if !object.IsField() && object.Name() != "_" && reaches(object.Type(), nil) {
				found = append(found, holding{ident.Pos(), "var " + object.Name() + " " + types.TypeString(object.Type(), byName)})
			}
		}
	}
	for expression, value := range pass.TypesInfo.Types {
		if value.IsType() && fileOf(expression.Pos()) != nil && reaches(value.Type, nil) {
			found = append(found, holding{expression.Pos(), types.TypeString(value.Type, byName)})
		}
	}
	slices.SortFunc(found, func(a, b holding) int { return cmp.Compare(a.pos, b.pos) })
	reported := map[token.Pos]bool{}
	for _, held := range found {
		file := fileOf(held.pos)
		declared := unitAt(file, held.pos)
		if reported[declared.start] || anchoredWithin(file, declared.start, declared.end) {
			continue
		}
		reported[declared.start] = true
		report.Reportf(pass, declared.start, "%s holds model.ArtifactReview (%s), and no anchor of the approval reader inventory (%s) stands in it: give an entry of the inventory an anchor whose text stands in it, and add the anchor to approvalreaders.Anchors",
			declared.name, held.what, inventory)
	}

	// The select arm.
	if excluded(pass.Pkg.Path()) {
		return nil
	}
	readings := map[*ast.File][]reading{}
	for _, file := range folded.Files {
		if file.Test || names[file.Syntax] == "" {
			continue
		}
		for _, statement := range file.Statements() {
			if namesTable.MatchString(statement.Text) {
				readings[file.Syntax] = append(readings[file.Syntax], reading{statement.Expr.Pos(), cmp.Or(statement.Function, statement.Value, "outside a function"), statement.Text})
			}
		}
	}
	for expression, value := range pass.TypesInfo.Types {
		file := fileOf(expression.Pos())
		if file == nil || value.Value == nil || value.Value.Kind() != constant.String {
			continue
		}
		if text := sqltext.Collapse(constant.StringVal(value.Value)); namesTable.MatchString(text) {
			readings[file] = append(readings[file], reading{expression.Pos(), unitAt(file, expression.Pos()).name, text})
		}
	}
	for file, read := range readings {
		if len(offsets[names[file]]) > 0 {
			continue
		}
		first := slices.MinFunc(read, func(a, b reading) int { return cmp.Compare(a.pos, b.pos) })
		how := "names artifact_reviews where the rule cannot place it after a from or a join"
		if selectsTable.MatchString(first.text) {
			how = "selects from artifact_reviews"
		}
		report.Reportf(pass, first.pos, "%s %s, in %s: %q, and no anchor of the approval reader inventory (%s) stands in the file: give an entry of the inventory an anchor whose text stands in the file, and add the anchor to approvalreaders.Anchors",
			names[file], how, first.in, first.text, inventory)
	}
	return nil
}

// anchorOffsets is where the text of each anchor of name, file's name as an anchor names it, or of
// its directory stands in the file, and records in held, by its index in anchors, each anchor of
// the directory whose text the file holds. An anchor of the file whose text is empty or not in the
// file is reported at the file's package clause.
func anchorOffsets(pass *analysis.Pass, file *ast.File, filename, name string, anchors []Anchor, held map[int]bool) []int {
	var offsets []int
	var content []byte
	dir := path.Dir(name) + "/"
	for i, anchor := range anchors {
		if anchor.File != name && anchor.File != dir {
			continue
		}
		if content == nil {
			read, err := pass.ReadFile(filename)
			if err != nil {
				report.Reportf(pass, file.Package, "the rule cannot read %s for its anchors: %v", name, err)
				return nil
			}
			content = read
		}
		found := len(offsets)
		for offset := 0; anchor.Text != ""; {
			index := strings.Index(string(content[offset:]), anchor.Text)
			if index < 0 {
				break
			}
			offsets = append(offsets, offset+index)
			offset += index + len(anchor.Text)
		}
		switch {
		case anchor.File == dir:
			held[i] = held[i] || len(offsets) > found
		case len(offsets) == found:
			report.Reportf(pass, file.Package, "anchor %s of the approval reader inventory (%s) cites %q, which %s does not hold, so it lists nothing: correct it there and in approvalreaders.Anchors",
				anchor.ID, inventory, anchor.Text, name)
		}
	}
	return offsets
}

// excluded is whether path is a package Excluded names, or a package under one.
func excluded(path string) bool {
	for prefix := range Excluded {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

// isReview is whether name is model.ArtifactReview.
func isReview(name *types.TypeName) bool {
	return name.Pkg() != nil && name.Pkg().Path() == modelPath && name.Name() == reviewName
}

// reaches reports whether typ is the review or reaches it through the fields of a struct, the
// elements of pointers, slices, arrays, maps and channels, and the type arguments of a generic
// type. With entered nil it enters no named type of the module; otherwise it enters each one's
// underlying storage once, entered recording which, so a recursive type ends.
func reaches(typ types.Type, entered map[*types.Named]bool) bool {
	switch typ := types.Unalias(typ).(type) {
	case *types.Named:
		if isReview(typ.Obj()) {
			return true
		}
		arguments := typ.TypeArgs()
		for index := range arguments.Len() {
			if reaches(arguments.At(index), entered) {
				return true
			}
		}
		pkg := typ.Obj().Pkg()
		if entered == nil || entered[typ] || pkg == nil || !report.InModule(pkg.Path()) {
			return false
		}
		entered[typ] = true
		return reaches(typ.Underlying(), entered)
	case *types.Struct:
		for index := range typ.NumFields() {
			if reaches(typ.Field(index).Type(), entered) {
				return true
			}
		}
	case *types.Pointer:
		return reaches(typ.Elem(), entered)
	case *types.Slice:
		return reaches(typ.Elem(), entered)
	case *types.Array:
		return reaches(typ.Elem(), entered)
	case *types.Chan:
		return reaches(typ.Elem(), entered)
	case *types.Map:
		return reaches(typ.Key(), entered) || reaches(typ.Elem(), entered)
	}
	return false
}

// byName qualifies a type by its package's name, as the source writes it.
func byName(pkg *types.Package) string {
	return pkg.Name()
}

// unitAt is the declaration at the top level of file that holds pos, or the whole file, named
// "outside a declaration", where none does.
func unitAt(file *ast.File, pos token.Pos) unit {
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			if pos >= decl.Pos() && pos < decl.End() {
				return unit{decl.Name.Name, decl.Pos(), decl.End()}
			}
		case *ast.GenDecl:
			if decl.Tok == token.IMPORT {
				continue
			}
			for _, spec := range decl.Specs {
				each := unit{start: decl.Pos(), end: decl.End()}
				if decl.Lparen.IsValid() {
					each.start, each.end = spec.Pos(), spec.End()
				}
				if pos < each.start || pos >= each.end {
					continue
				}
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					each.name = spec.Name.Name
				case *ast.ValueSpec:
					var declared []string
					for _, name := range spec.Names {
						declared = append(declared, name.Name)
					}
					each.name = strings.Join(declared, ", ")
				}
				return each
			}
		}
	}
	return unit{"outside a declaration", file.Pos(), file.End()}
}
