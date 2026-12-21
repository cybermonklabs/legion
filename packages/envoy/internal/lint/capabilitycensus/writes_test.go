package capabilitycensus

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

const writesRows = "internal/dispatch/api/rows_writes.go"

// The walk of the capability route's writes (testdata/writes) runs what the check runs: the rule
// ruleAtCallOf is handed is stored for the answer and never run, so its write is no write of the
// check, while an argument the call evaluates runs, and a function handed to any other call is
// one it may run. A read whose SQL starts with a block comment, nested or not, is a read; a write
// or a commit behind one reports as the statement it is, and a statement behind a line comment,
// whose end the collapsed SQL no longer holds, reports as one the census cannot read.
func TestTheWritesWalkRunsNoRuleAtCallAndReadsPastALeadingComment(t *testing.T) {
	t.Parallel()
	census := held(t, Census{StatusAnswerers: answerers, ResultOnly: Stops.ResultOnly, Mappings: []Mapping{noRowsMapping}, AtCalls: map[SiteKey][]string{
		{Function: "api.server.judgeSteps", Form: atCallForm, Ordinal: 1}: {"api.server.recordStep"},
		{Function: "api.server.judgeSteps", Form: atCallForm, Ordinal: 2}: {"api.auditStep"},
	}}, "writes")
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "writes"), newAnalyzer(census), linttest.Unmatched, apiTree),
		reported(writesRows, 107, "writes", "api.readLineCommentDraft", `it sends "-- drafts: whether the draft is held select exists (select 1 from drafts where key = $1)", which is neither a read nor a write`),
		reported(writesRows, 39, "writes", "api.server.stepDetail", `it sends "update step_details set read_at = now() where key = $1", a write off the check's read-only transaction`),
		reported(writesRows, 56, "writes", "api.auditComment", `it sends "insert into comment_audits (key) values ($1)", a write off the check's read-only transaction`),
		reported(writesRows, 93, "writes", "api.touchCommentedDraft", `it sends "update drafts set seen_at = now() where key = $1", a write off the check's read-only transaction`),
		reported(writesRows, 99, "writes", "api.commitCommented", `it sends "commit", which begins or ends a transaction`),
	)
}

// A statement is read past the block comments it starts with, each to its own end, and no
// further: a comment that does not end, or one after the statement's start, stays.
func TestAStatementIsReadPastTheCommentsItStartsWith(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		" /**/ /* a /* b */ c */ select 1": "select 1",
		"/* a */ select 1 /* b */":         "select 1 /* b */",
		"/* a /* b */ select 1":            "/* a /* b */ select 1",
		"select '/*' /* a */":              "select '/*' /* a */",
		"/*/ commit":                       "/*/ commit",
	} {
		if got := uncommented(text); got != want {
			t.Errorf("uncommented(%q) = %q, want %q", text, got, want)
		}
	}
}

const textsRows = "internal/dispatch/api/rows_texts.go"

// countStepsCode and countOrAuditCode are the hashes of the code that builds the statements of
// countSteps and countOrAudit in testdata/writetexts.
const (
	countStepsCode   = "4ce04e21a128c5df"
	countOrAuditCode = "eb27ec720a89dce6"
)

// A statement whose SQL the fold cannot read passes the walk of the capability route's writes
// (testdata/writetexts) only as each constant it may hold, or as its entry of Census.BuiltReads
// pins it. A local or a function's result that only ever holds constant reads passes; one that
// holds a write reports it, and one a value built at run time feeds is unread. A statement built
// at run time passes while the code that builds it hashes as its entry pins it, and reports once
// that code hashes otherwise or holds a string that reads as a write; an entry for a statement the
// walk reads is stale.
func TestASQLTheFoldCannotReadPassesOnlyAsItsConstantsOrItsPin(t *testing.T) {
	t.Parallel()
	census := held(t, Census{StatusAnswerers: answerers, ResultOnly: Stops.ResultOnly, Mappings: []Mapping{noRowsMapping}, BuiltReads: map[SiteKey]BuiltRead{
		{Function: "api.countSteps", Form: "Exec", Ordinal: 1}:     {Code: countStepsCode, Reason: "countStatement reads the count of a table its caller names, a constant"},
		{Function: "api.countDrafts", Form: "Exec", Ordinal: 1}:    {Code: "0000000000000000", Reason: "the count of a table, read when its code hashed otherwise"},
		{Function: "api.countOrAudit", Form: "Exec", Ordinal: 1}:   {Code: countOrAuditCode, Reason: "an entry whose builder also writes"},
		{Function: "api.readHeldOrOpen", Form: "Exec", Ordinal: 1}: {Code: "0000000000000000", Reason: "an entry for a statement the walk reads"},
	}}, "writetexts")
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "writetexts"), newAnalyzer(census), linttest.Unmatched, apiTree),
		reported("internal/dispatch/api/capability.go", 1, "writes", "api.readHeldOrOpen",
			"Census.BuiltReads names its statement Exec 1, which the walk of the capability route's writes does not meet as a statement whose SQL it cannot read"),
		reported(textsRows, 101, "writes", "api.countDrafts", "Census.BuiltReads pins the code that builds its statement as 0000000000000000, and that code now hashes to "),
		reported(textsRows, 111, "writes", "api.countOrAudit",
			`it sends a statement whose SQL the census cannot read, so it cannot tell it from a write, and the code that builds it holds "insert into audits (name) select '", which reads as a write`),
		reported(textsRows, 69, "writes", "api.touchByKey", `it sends "update steps set seen_at = now() where key = $1", a write off the check's read-only transaction`),
		reported(textsRows, 79, "writes", "api.readFedLocal", "it sends a statement whose SQL the census cannot read, so it cannot tell it from a write: name the statement with a constant"),
	)
}

// A call outside the module passes the walk of the capability route's writes only where the
// census table names it: a third-party method by its exact name, never by its package or its
// type, and a standard-library call by its package, its type or its name, a package of another
// module named in ResultOnly passing nothing. An unnamed method of a named package or type still
// reports.
func TestACallOutsideTheModulePassesOnlyAsTheTableNamesIt(t *testing.T) {
	t.Parallel()
	table := Census{
		ResultOnly: map[string]string{"reflect.Value.Kind": "a test entry", "example.com/md": "a test entry"},
		ThirdParty: map[string]ThirdPartyRead{"example.com/md/ast.Node.Kind": {Module: "example.com/md", Version: "v1.0.0", Reason: "a test entry"}},
	}
	for _, row := range []struct {
		call    outsideCall
		reports bool
	}{
		{outsideCall{path: "example.com/md/ast", recv: "Node", name: "Kind", iface: true}, false},
		{outsideCall{path: "example.com/md/ast", recv: "Node", name: "SetKind", iface: true}, true},
		{outsideCall{path: "example.com/md", name: "Parse"}, true},
		{outsideCall{path: "reflect", recv: "Value", name: "Kind"}, false},
		{outsideCall{path: "reflect", recv: "Value", name: "Call"}, true},
	} {
		w := &writesWalk{table: table}
		w.outside(&node{name: "api.judge"}, place{}, row.call, "")
		if reported := len(w.findings) > 0; reported != row.reports {
			t.Errorf("a call of %s reports %v, want %v", row.call, reported, row.reports)
		}
	}
}

// Each third-party entry of the census table was read against the version of its module that
// go.mod requires, or replaces it with, so a bump is read again before the entry passes; and each
// result-only entry names the standard library.
func TestEachThirdPartyReadIsOfTheVersionGoModRequires(t *testing.T) {
	t.Parallel()
	gomod, err := os.ReadFile(linttest.FromTest("go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for _, fault := range thirdPartyFaults(Stops.ThirdParty, string(gomod)) {
		t.Error(fault)
	}
	for _, name := range slices.Sorted(maps.Keys(Stops.ResultOnly)) {
		if !standardLibrary(name) {
			t.Errorf("Census.ResultOnly names %s, which is no call of the standard library: name each of its functions in Census.ThirdParty", name)
		}
	}
	bumped := map[string]ThirdPartyRead{"github.com/google/uuid.Parse": {Module: uuidModule, Version: "v0.0.1", Reason: "a test entry"}}
	if faults := thirdPartyFaults(bumped, string(gomod)); len(faults) != 1 || !strings.Contains(faults[0], "github.com/google/uuid.Parse") {
		t.Errorf("an entry read against another version than go.mod's gives %q, want one fault naming it", faults)
	}
}

// thirdPartyFaults is the fault of each entry of reads whose module go.mod, gomod, requires at
// another version than the entry was read against, or does not require, or whose name is no
// function of its module.
func thirdPartyFaults(reads map[string]ThirdPartyRead, gomod string) []string {
	versions := goModVersions(gomod)
	var faults []string
	for _, name := range slices.Sorted(maps.Keys(reads)) {
		read := reads[name]
		switch version, required := versions[read.Module]; {
		case !strings.HasPrefix(name, read.Module+"/") && !strings.HasPrefix(name, read.Module+"."):
			faults = append(faults, "Census.ThirdParty names "+name+" for module "+read.Module+", which does not hold it")
		case !required:
			faults = append(faults, "Census.ThirdParty names "+name+" of "+read.Module+", which go.mod does not require")
		case version != read.Version:
			faults = append(faults, "Census.ThirdParty names "+name+" as read against "+read.Module+" "+read.Version+", and go.mod takes "+version+
				": read it again against that version and set the entry's version")
		}
	}
	return faults
}

// goModVersions is the version go.mod takes of each module it requires: its replacement's where a
// replace names one with a version.
func goModVersions(gomod string) map[string]string {
	versions := map[string]string{}
	replaced := map[string]string{}
	inRequire := false
	for line := range strings.SplitSeq(gomod, "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		switch {
		case len(fields) == 0:
		case fields[0] == ")":
			inRequire = false
		case fields[0] == "require" && len(fields) == 2 && fields[1] == "(":
			inRequire = true
		case fields[0] == "require" && len(fields) == 3:
			versions[fields[1]] = fields[2]
		case inRequire && len(fields) == 2:
			versions[fields[0]] = fields[1]
		case fields[0] == "replace":
			if arrow := slices.Index(fields, "=>"); arrow > 0 && len(fields) == arrow+3 {
				replaced[fields[1]] = fields[arrow+2]
			}
		}
	}
	for module, version := range replaced {
		if _, required := versions[module]; required {
			versions[module] = version
		}
	}
	return versions
}
