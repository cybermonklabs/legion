package routes_test

import (
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// probe reports, in the pass of package api, at each declaration the reader read, the declaration
// (its String), the base name of its file and each route the server mounts from it, with " keyed"
// where register keys it and " v2bound" where the rules of /api/v2 bind it; and each form the
// reader does not know, as "unknown <field>: <why>" ("declaration" for a whole one), at its
// position in that pass.
var probe = &analysis.Analyzer{
	Name:     "probe",
	Doc:      "reports what the route reader reads of each declaration and each form it does not know",
	Requires: []*analysis.Analyzer{routes.Analyzer},
	Run: func(pass *analysis.Pass) (any, error) {
		if pass.Pkg.Path() != routes.APIPackage {
			return nil, nil
		}
		read := pass.ResultOf[routes.Analyzer].(*routes.Result)
		mounted := read.Table.Routes()
		for _, declared := range read.Declared {
			var mounts []string
			for _, route := range mounted {
				if route.Declaration != declared.Declaration {
					continue
				}
				mount := route.Name()
				if route.Keyed() {
					mount += " keyed"
				}
				if route.V2Bound() {
					mount += " v2bound"
				}
				mounts = append(mounts, mount)
			}
			report.Reportf(pass, declared.Call.Pos(), "%s in %s | %s", declared.Declaration, filepath.Base(declared.File), strings.Join(mounts, ", "))
		}
		fields := []string{routes.FieldMethod, routes.FieldPattern, routes.FieldHandler, routes.FieldOAuthScopes, routes.FieldTestHook,
			routes.FieldVersions, routes.FieldOfINFRA979, routes.FieldNoRequestKey, routes.FieldQuery, routes.FieldBody, routes.FieldShape}
		for unknown := range read.Table.Unread(fields...) {
			field := unknown.Field
			if field == "" {
				field = "declaration"
			}
			report.Absence(pass, unknown.Pos(), "unknown %s: %s", field, unknown.Why)
		}
		return nil, nil
	},
}

// Each declaration shape of the route files, read: a routeDecl and a test hook, a routeRow served
// at /api/v2 alone and in both versions, one whose function runs statements before its return,
// its JSON, upload and union bodies, a row of the INFRA-979 tree, a row declared with NoRequestKey,
// a pattern a constant names, scopes a variable holds; the mounts, keyed and bound to /api/v2 as
// keyedMethod and v2Bound decide, so the NoRequestKey row's POST is keyed at neither version; and
// each form the reader does not know, whole or one field, reported rather than passed over, among
// them a routeRow function with a second return, a defer or a declaration inside it, one that
// returns a variable, a NoRequestKey that is no constant, and a field of routeRow the reader
// neither reads nor names in routes.Unmodelled. A test file's declaration is not read.
func TestTheReaderReadsEachDeclarationAndListsWhatItCannotRead(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), probe, routes.APIPackage)
}

// A package api that declares no declareRow lists the absence, at its first file's package
// clause, and still reads the routes declareRoute declares.
func TestAPackageWithoutADeclareFunctionIsListed(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "nodeclare"), probe, routes.APIPackage)
}

// A package api that declares no onlyV2 lists each row's Versions unread, so a rule that reads
// the versions reports it, rather than reading every row as served at /api/v1 too.
func TestAPackageWithoutOnlyV2ListsVersionsUnread(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "noonly"), probe, routes.APIPackage)
}

// The pass of api exports the table as a package fact, a package that imports api carries it,
// and so does a package that reaches api only through that one; a package that imports neither
// carries none.
func TestTheTableIsCarriedToEveryImporter(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(analysistest.TestData(), "facts")
	analysistest.Run(t, dir, routes.Analyzer, routes.APIPackage,
		"github.com/sjawhar/envoy/internal/direct",
		"github.com/sjawhar/envoy/internal/indirect",
		"github.com/sjawhar/envoy/internal/apart")
}

// judgeProbe reports, at each declareCapabilityJudge call of the pass, what ReadJudges reads of
// it, as "judged <route> by <judge>", with " reading <read>" for a read of a body's targets, and
// each fault, as "fault <kind> <route>".
var judgeProbe = &analysis.Analyzer{
	Name: "judges",
	Doc:  "reports what ReadJudges reads of each declareCapabilityJudge call and what failed in each it cannot read",
	Run: func(pass *analysis.Pass) (any, error) {
		judged, faults := routes.ReadJudges(pass, pass.Files)
		for _, each := range judged {
			read := ""
			if each.BodyTargets != nil {
				read = " reading " + each.BodyTargets.Name()
			}
			report.Reportf(pass, each.At, "judged %s by %s%s", each.Route, each.Judge.Name(), read)
		}
		kinds := map[routes.JudgeFaultKind]string{routes.JudgeArguments: "arguments", routes.JudgeRoute: "route", routes.JudgeFunc: "judge",
			routes.JudgeSecond: "second", routes.JudgeOption: "option"}
		for _, each := range faults {
			report.Reportf(pass, each.At, "fault %s %q", kinds[each.Kind], each.Route)
		}
		return nil, nil
	},
}

// Each declareCapabilityJudge call is read, with its options, and each the reader cannot read
// names what failed and the route it read: a call with no judge, a route that is no constant
// string, a judge held in a variable, a second judge of a route, and an option that is neither
// judgeReadsTargets nor readsBodyTargets, whose call still declares its judge.
func TestEachJudgeDeclarationTheReaderCannotReadNamesWhatFailed(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "judges"), judgeProbe, routes.APIPackage)
}
