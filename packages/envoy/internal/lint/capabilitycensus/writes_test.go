package capabilitycensus

import (
	"database/sql"
	"database/sql/driver"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/testcheckout"
)

const writesRows = "internal/dispatch/api/rows_writes.go"

func TestTheWritesWalkRunsNoRuleAtCallAndReadsPastALeadingComment(t *testing.T) {
	t.Parallel()
	census := held(t, Census{StatusAnswerers: answerers, ResultOnly: Stops.ResultOnly, Mappings: []Mapping{noRowsMapping}, AtCalls: map[SiteKey][]string{
		{Function: "api.server.judgeSteps", Form: atCallForm, Ordinal: 1}: {"api.server.recordStep"},
		{Function: "api.server.judgeSteps", Form: atCallForm, Ordinal: 2}: {"api.auditStep"},
	}, AtCallReasons: map[string]string{
		"api.server.recordStep": "a planted rule only the call decides",
		"api.auditStep":         "a planted rule only the call decides",
	}}, "writes")
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "writes"), newAnalyzer(census), linttest.Unmatched, apiTree),
		reported("internal/dispatch/api/ranges_writes.go", 30, "writes", "api.removals", "it calls os.Remove, outside the module, which Census.ResultOnly does not name"),
		reported(writesRows, 104, "writes", "api.touchLineCommentDraft", `it sends "update drafts set seen_at = now() where key = $1", a write off the check's read-only transaction`),
		reported(writesRows, 39, "writes", "api.server.stepDetail", `it sends "update step_details set read_at = now() where key = $1", a write off the check's read-only transaction`),
		reported(writesRows, 56, "writes", "api.auditComment", `it sends "insert into comment_audits (key) values ($1)", a write off the check's read-only transaction`),
		reported(writesRows, 93, "writes", "api.touchCommentedDraft", `it sends "update drafts set seen_at = now() where key = $1", a write off the check's read-only transaction`),
		reported(writesRows, 99, "writes", "api.commitCommented", `it sends "commit", which begins or ends a transaction`),
	)
}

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

const (
	countStepsCode   = "6b39d3105b8dd704"
	countOrAuditCode = "eb27ec720a89dce6"
	countJobsCode    = "4a685a5a437aca2b"
)

func TestASQLTheFoldCannotReadPassesOnlyAsItsConstantsOrItsPin(t *testing.T) {
	t.Parallel()
	census := held(t, Census{StatusAnswerers: answerers, ResultOnly: Stops.ResultOnly, Mappings: []Mapping{noRowsMapping}, BuiltReads: map[SiteKey]BuiltRead{
		{Function: "api.countSteps", Form: "Exec", Ordinal: 1}:     {Code: countStepsCode, Reason: "countStatement reads the count of a table its caller names, a constant"},
		{Function: "api.countDrafts", Form: "Exec", Ordinal: 1}:    {Code: "0000000000000000", Reason: "the count of a table, read when its code hashed otherwise"},
		{Function: "api.countOrAudit", Form: "Exec", Ordinal: 1}:   {Code: countOrAuditCode, Reason: "an entry whose builder also writes"},
		{Function: "api.countJobs", Form: "Exec", Ordinal: 1}:      {Code: countJobsCode, Reason: "checkedCountStatement reads the count of a table its caller names, a constant"},
		{Function: "api.readHeldOrOpen", Form: "Exec", Ordinal: 1}: {Code: "0000000000000000", Reason: "an entry for a statement the walk reads"},
	}}, "writetexts")
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "writetexts"), newAnalyzer(census), linttest.Unmatched, apiTree),
		reported("internal/dispatch/api/capability.go", 1, "writes", "api.readHeldOrOpen",
			"Census.BuiltReads names its statement Exec 1, which the walk of the capability route's writes does not meet as a statement whose SQL it cannot read"),
		reported(textsRows, 104, "writes", "api.countDrafts", "Census.BuiltReads pins the code that builds its statement as 0000000000000000, and that code now hashes to "),
		reported(textsRows, 114, "writes", "api.countOrAudit",
			`it sends a statement whose SQL the census cannot read, so it cannot tell it from a write, and the code that builds it holds "insert into audits (name) select '", which reads as a write`),
		reported(textsRows, 72, "writes", "api.touchByKey", `it sends "update steps set seen_at = now() where key = $1", a write off the check's read-only transaction`),
		reported(textsRows, 82, "writes", "api.readFedLocal", "it sends a statement whose SQL the census cannot read, so it cannot tell it from a write: name the statement with a constant"),
	)
}

const settleRows = "internal/dispatch/api/rows_settle.go"

const (
	resolveRows   = "internal/dispatch/api/rows_resolve.go"
	tieOwnerText  = "with locked as (select pg_advisory_xact_lock_shared(hashtext($3), hashtext($2::text))), written as (insert into session_owners (session_id, login) select $1, $2 from locked where not exists (select 1 from session_owners recorded where recorded.session_id = $1 and recorded.login = $2) returning 1) select count(*), (select pg_notify('dispatch_session_access_changed', '') from written limit 1) from written"
	tieOwnerLocks = "with locked as (select pg_advisory_xact_lock_shared(hashtext($3), hashtext($2::text))"
	tieOwnerCount = "select count(*), "
)

func TestTheResolutionAloneReachesWhatItsListAdmits(t *testing.T) {
	t.Parallel()
	entry := func(function, form string) ResolutionWrite {
		return ResolutionWrite{Site: SiteKey{Function: function, Form: form, Ordinal: 1}}
	}
	tie := func(function string) ResolutionWrite {
		return ResolutionWrite{Site: SiteKey{Function: function, Form: "Exec", Ordinal: 1}, Table: "ties", Columns: []string{"login", "session_id"},
			Takes: []string{"pg_advisory_xact_lock_shared"}}
	}
	listed := func(function, form, at string) ResolutionWrite {
		index := slices.IndexFunc(Stops.Resolution, func(each ResolutionWrite) bool {
			return each.Site == SiteKey{Function: function, Form: form, Ordinal: 1}
		})
		if index < 0 {
			t.Fatalf("Census.Resolution names no %s %s 1", function, form)
		}
		listed := Stops.Resolution[index]
		listed.Site.Function = at
		return listed
	}
	sends := func(text, fault string) string {
		return "it sends " + strconv.Quote(text) + ", which " + fault
	}
	resultOnly := maps.Clone(Stops.ResultOnly)
	resultOnly["api.noteStep io.Writer.Write"] = "a test entry"
	census := held(t, Census{StatusAnswerers: answerers, ResultOnly: resultOnly, Mappings: []Mapping{noRowsMapping},
		ThirdParty: map[string]ThirdPartyRead{
			"example.com/strategy.New": {Module: "example.com/strategy", Version: "v1.0.0", Reason: "it builds the strategy"},
			"example.com/strategy.Strategy.Check": {Module: "example.com/strategy", Version: "v1.0.0", Reason: "it records the key in the store it was handed",
				Followed: []string{"api.proofStore.Record", "settings.Window.Seconds", "settings.skew.Seconds", "settings.lockName"}},
			"example.com/strategy.Run": {Module: "example.com/strategy", Version: "v1.0.0", Reason: "it fires each hook registered with it",
				FollowedInterfaces: []string{"example.com/strategy.Hook"}},
			"example.com/strategy.Sink.Put": {Module: "example.com/strategy", Version: "v1.0.0", Reason: "a test entry"},
		},
		ResolutionCalls: map[string]string{"api.server.refreshSignIn": "the resolution's own renewal of the caller's sign-in"},
		Seams:           map[string]string{"api.stepRewriteKey{}": "only WithStepRewrite stores it, and only tests call that"},
		AtCut:           map[string]string{cutEnd: "a test entry"},
		BuiltReads: map[SiteKey]BuiltRead{
			{Function: "api.readFromTable", Form: "QueryRow", Ordinal: 1}: {Code: builtTableCode, Reason: "a test entry"},
			{Function: "api.readFromKind", Form: "QueryRow", Ordinal: 1}:  {Code: builtKindCode, Reason: "a test entry"},
			{Function: "api.readRewritten", Form: "QueryRow", Ordinal: 1}: {Code: builtRewrittenCode, Reason: "a test entry",
				Functions: []string{settleAPI + ".stepQuery"}, Leaves: []string{"the call rewrite in " + settleAPI + ".readRewritten"},
				Uncalled: []string{settleAPI + ".WithStepRewrite"}},
		},
		Resolution: slices.Concat([]ResolutionWrite{
			entry("api.endSession", "BeginTx"), entry("api.endSession", "Commit"), entry("api.endSignIn", "BeginTx"), entry("api.endSignIn", "Commit"),
			entry("api.endJudgedSession", "BeginTx"), entry("api.endJudgedSession", "Commit"), tie("api.tieSession"), tie("api.tieOtherSession"),
			listed("access.TieSession", "QueryRow", "api.tieSessionSettingTheSession"), listed("access.TieSession", "QueryRow", "api.tieSessionLockingTwice"),
			listed("access.TieSession", "QueryRow", "api.tieSessionCallingUnproven"),
			listed("peoplestore.PgPeopleStore.EndSubject", "QueryRow", "api.endSubjectCallingUnproven"),
		}, Stops.Resolution),
		Implementers: map[string][]string{"journal.Pacer": {"journal.filePacer", "journal.lostPacer"}},
	}, "writesettle")
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "writesettle"), newAnalyzer(census), linttest.Unmatched, apiTree),
		reported("internal/dispatch/api/capability.go", 1, "writes", "api.endJudgedSession",
			"Census.Resolution names its BeginTx 1, which the walk from the capability route's handler does not reach as a statement that writes nothing"),
		reported("internal/dispatch/api/capability.go", 1, "writes", "api.endJudgedSession",
			"Census.Resolution names its Commit 1, which the walk from the capability route's handler does not reach as a statement that writes nothing"),
		reported("internal/dispatch/api/capability.go", 1, "writes", "api.endSubjectCallingUnproven",
			"Census.Resolution names its QueryRow 1, which the walk from the capability route's handler does not reach as a statement that writes nothing and takes for update"),
		reported("internal/dispatch/api/capability.go", 1, "writes", "api.tieOtherSession",
			"Census.Resolution names its Exec 1, which the walk from the capability route's handler does not reach as a statement that writes ties (login, session_id)"),
		reported("internal/dispatch/api/capability.go", 1, "writes", "api.tieSessionCallingUnproven", "Census.Resolution names its QueryRow 1, which the walk from "+
			"the capability route's handler does not reach as a statement that writes session_owners (login, session_id) and takes pg_advisory_xact_lock_shared, pg_notify"),
		reported("internal/dispatch/api/capability.go", 1, "writes", "api.tieSessionLockingTwice", "Census.Resolution names its QueryRow 1, which the walk from "+
			"the capability route's handler does not reach as a statement that writes session_owners (login, session_id) and takes pg_advisory_xact_lock_shared, pg_notify"),
		reported("internal/dispatch/api/capability.go", 1, "writes", "api.tieSessionSettingTheSession", "Census.Resolution names its QueryRow 1, which the walk from "+
			"the capability route's handler does not reach as a statement that writes session_owners (login, session_id) and takes pg_advisory_xact_lock_shared, pg_notify"),
		reported("internal/dispatch/api/rows_gate.go", 79, "writes", "api.stashRow.Scan",
			`it sends "insert into stash_reads (key) values ($1)", a write off the check's read-only transaction`),
		reported("internal/dispatch/api/rows_journal.go", 18, "writes", "api.journalStep", "it calls os.WriteFile through journal.fileSink.Take, outside the module"),
		reported(resolveRows, 38, "writes", "api.tieSessionSettingTheSession",
			sends(strings.Replace(tieOwnerText, tieOwnerCount, tieOwnerCount+"set_config('dispatch.owner', $2, false), ", 1), "takes a lock, notifies, moves a sequence")),
		reported(resolveRows, 42, "writes", "api.tieSessionLockingTwice",
			sends(strings.Replace(tieOwnerText, tieOwnerLocks, tieOwnerLocks+", pg_advisory_xact_lock_shared(hashtext($1), 0)", 1), "takes a lock, notifies, moves a sequence")),
		reported(resolveRows, 46, "writes", "api.tieSessionCallingUnproven",
			sends(strings.Replace(tieOwnerText, tieOwnerCount, tieOwnerCount+"session_audit($1), ", 1), "calls session_audit, "+unprovenFault)),
		reported(resolveRows, 51, "writes", "api.endSubjectCallingUnproven",
			sends("select coalesce(sub, '') || subject_audit($1) from people where email = $1 for update", "calls subject_audit, "+unprovenFault)),
		reported(settleRows, 103, "writes", "api.readSettledQueries", "it sends a statement whose SQL the census cannot read"),
		reported(settleRows, 108, "writes", "api.readSettledQueries", "it sends a statement whose SQL the census cannot read"),
		reported(settleRows, 116, "writes", "api.auditHook.Fire", `it sends "insert into hook_audits (fired_at) values (now())", a write off the check's read-only transaction`),
		reported(settleRows, 155, "writes", "api.endJudgedSession", "it begins a transaction beside the capability route's own read-only one"),
		reported(settleRows, 159, "writes", "api.endJudgedSession", "it commits a transaction"),
		reported(settleRows, 173, "writes", "api.tieOtherSession", `it sends "with locked as (select pg_advisory_xact_lock_shared(1)), written as (insert into other_ties`),
		reported(settleRows, 25, "writes", "api.server.judgeSteps", "it calls api.server.refreshSignIn, which Census.ResolutionCalls admits only on the walk from the capability route's handler"),
		reported(settleRows, 35, "writes", "api.server.judgeSteps",
			"it calls example.com/strategy.Strategy.Check, which Census.ThirdParty follows into settings.lockName, a function outside package api's closure"),
		reported(settleRows, 63, "writes", "api.endSignIn", "it begins a transaction beside the capability route's own read-only one"),
		reported(settleRows, 67, "writes", "api.endSignIn", "it commits a transaction"),
		reported(settleRows, 74, "writes", "api.proofStore.Record", `it sends "insert into proofs (key) values ($1)", a write off the check's read-only transaction`),
		reported("internal/dispatch/journal/journal.go", 114, "writes", "journal.Pace",
			"it calls journal.Pacer.Pace, whose implementers in Census.Implementers include journal.lostPacer, which package api's program does not hold"),
		reported("internal/dispatch/journal/journal.go", 114, "writes", "journal.Pace", "it calls os.WriteFile through journal.filePacer.Pace, outside the module"),
		reported("internal/dispatch/journal/journal.go", 12, "writes", "journal.Note",
			"it calls os.WriteFile through journal.function literal at journal.go:11:11, outside the module"),
		reported("internal/dispatch/journal/journal.go", 18, "writes", "journal.Drop", "it calls os.Remove, outside the module"),
		reported("internal/dispatch/journal/journal.go", 33, "writes", "journal.Journal.Mark", "it calls os.WriteFile, outside the module"),
		reported("internal/dispatch/journal/journal.go", 68, "writes", "journal.MarkStep", "it calls os.WriteFile through journal.fileMarker.mark, outside the module"),
		reported("internal/dispatch/journal/journal.go", 80, "writes", "journal.Flush", "it calls os.File.Sync, outside the module"),
		reported("internal/dispatch/journal/journal.go", 91, "writes", "journal.Wait",
			"it calls journal.Clock.Tick, a method of an interface of the module the program makes no value of, which only main wires in"),
		reported("internal/dispatch/queued/queued.go", 21, "writes", "queued.scanSteps",
			`it sends "insert into step_counts (seen_at) values (now())", a write off the check's read-only transaction`),
		reported("internal/dispatch/settings/settings.go", 29, "writes", "settings.Cleanup.Fire", "it calls os.Remove, outside the module"),
		reported("internal/dispatch/store/store.go", 3, "writes", cutEnd,
			"Census.AtCut names store.endRead as run only under a cut, which holds only while no cut reaches the capability route's context, "+
				"and the route's row declares an as-of read (Read.AsOf asOfAnswers)"),
	)
}

func TestACollectionRewriteConditionStaysWithItsBuiltRead(t *testing.T) {
	t.Parallel()
	tree := filepath.Join(analysistest.TestData(), "writesettle")
	sourcePath := filepath.Join("src", filepath.FromSlash(apiTree), "rows_built.go")
	source, err := os.ReadFile(filepath.Join(tree, sourcePath))
	if err != nil {
		t.Fatal(err)
	}
	const reader = `
func readCollectionRewrite(ctx context.Context) error {
	values := []string{"title"}
	query := "select 1"
	if rewrite, ok := ctx.Value(stepRewriteKey{}).(func([]string) string); ok {
		query = rewrite(values)
	}
	var held bool
	return sharedPool.QueryRow(ctx, query).Scan(&held)
}
`
	for _, row := range []struct {
		name, addition string
		closed         bool
	}{
		{"unused unique setter", "", true},
		{"production setter", `func useRewrite(ctx context.Context) context.Context { return WithStepRewrite(ctx, func(value string) string { return value }) }`, false},
		{"setter value", `var savedRewriteSetter = WithStepRewrite`, false},
		{"second setter", `func anotherRewrite(ctx context.Context, rewrite func(string) string) context.Context { return context.WithValue(ctx, stepRewriteKey{}, rewrite) }`, false},
		{"open setter", `func openRewrite(ctx context.Context, rewrite any) context.Context { return context.WithValue(ctx, stepRewriteKey{}, rewrite) }`, false},
		{"copied store", `type otherRewriteKey struct{}; func copiedRewrite(ctx context.Context) context.Context { return context.WithValue(ctx, stepRewriteKey{}, ctx.Value(otherRewriteKey{})) }`, false},
		{"result store", `func unknownRewrite() func(string) string; func resultRewrite(ctx context.Context) context.Context { return context.WithValue(ctx, stepRewriteKey{}, unknownRewrite()) }`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := copiedTree(t, tree)
			if err := os.WriteFile(filepath.Join(dir, sourcePath), append(append(slices.Clone(source), reader...), row.addition...), 0o644); err != nil {
				t.Fatal(err)
			}
			var code *builtCode
			analyzer := &analysis.Analyzer{Name: "collectionrewrite", Doc: "checks scoped callback exclusion", Requires: []*analysis.Analyzer{program.Analyzer}, Run: func(pass *analysis.Pass) (any, error) {
				code = newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program())
				return nil, nil
			}}
			analysistest.Run(t, dir, analyzer, apiTree)
			if code == nil {
				t.Fatal("the analyzer produced no callback proof")
			}
			name := apiTree + ".readCollectionRewrite"
			if got := code.functionCode(name); got != "" {
				t.Errorf("an unconditional consumer accepts the unresolved collection rewrite: %q", got)
			}
			conditions := code.collectionConditions([]string{apiTree + ".WithStepRewrite"}, map[string]string{"api.stepRewriteKey{}": "only the listed unused setter stores the callback"})
			if (len(conditions) > 0) != row.closed {
				t.Fatalf("closed callback exclusion %v, want %v", conditions, row.closed)
			}
			scoped := code.underConditions(conditions)
			if got := scoped.functionCode(name); (got != "") != row.closed {
				t.Errorf("conditioned pin %q, closed %v", got, row.closed)
			}
			if got := scoped.underConditions(nil).functionCode(name); got != "" {
				t.Errorf("an unconditional consumer borrowed the scoped proof: %q", got)
			}
			if got := code.functionCode(name); got != "" {
				t.Errorf("the scoped consumer changed the original graph: %q", got)
			}
		})
	}
}

func TestTheCheckAdmitsTheWritersOfItsOwnLayersAlone(t *testing.T) {
	t.Parallel()
	census := held(t, Census{StatusAnswerers: answerers, ResultOnly: Stops.ResultOnly, CheckLayers: []string{"api.server.countAnswers", "api.server.goneLayer"},
		AtCut: map[string]string{cutEnd: "a test entry", "store.goneRead": "a test entry"}}, "writelayers")
	var writes []string
	for _, line := range linttest.Reported(t, filepath.Join(analysistest.TestData(), "writelayers"), newAnalyzer(census), linttest.Unmatched, apiTree) {
		if strings.Contains(line, "capabilitycensus: writes:") || strings.Contains(line, "api.stashRow") || strings.Contains(line, "api.poolQueryer") {
			writes = append(writes, line)
		}
	}
	linttest.Expect(t, writes,
		reported("internal/dispatch/api/capability.go", 1, "writes", "api.server.goneLayer",
			"Census.CheckLayers names api.server.goneLayer, which is the wrap of no row of routeLayerTable"),
		reported("internal/dispatch/api/layers.go", 37, "writes", "api.countingWriter.WriteHeader",
			`it sends "insert into answer_counts (status) values ($1)", a write off the check's read-only transaction`),
		reported("internal/dispatch/store/store.go", 3, "writes", "store.goneRead", "Census.AtCut names a function the program does not hold"),
	)
}

func TestDecoderStateDoesNotReadButDecoderReadsRunTheModuleReader(t *testing.T) {
	t.Parallel()
	const rows = "internal/dispatch/api/rows_rows.go"
	tree := filepath.Join(analysistest.TestData(), "writelayers")
	source, err := os.ReadFile(filepath.Join(tree, "src", filepath.FromSlash(apiTree), "rows_rows.go"))
	if err != nil {
		t.Fatal(err)
	}
	census := held(t, Census{StatusAnswerers: answerers, ResultOnly: Stops.ResultOnly, CheckLayers: []string{"api.server.countAnswers"},
		AtCut: map[string]string{cutEnd: "a test entry"}}, "writelayers")
	for _, row := range []struct {
		method, call string
		reads        bool
	}{
		{"StackDepth", "_ = decoder.StackDepth()", false},
		{"ReadToken", "_, _ = decoder.ReadToken()", true},
		{"ReadValue", "_, _ = decoder.ReadValue()", true},
	} {
		t.Run(row.method, func(t *testing.T) {
			dir := copiedTree(t, tree)
			path := filepath.Join(dir, "src", filepath.FromSlash(apiTree), "rows_rows.go")
			if err := os.WriteFile(path, []byte(strings.Replace(string(source), "_ = decoder.StackDepth()", row.call, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			var writes []string
			for _, line := range linttest.Reported(t, dir, newAnalyzer(census), linttest.Unmatched, apiTree) {
				if strings.Contains(line, "capabilitycensus: writes:") {
					writes = append(writes, line)
				}
			}
			want := []string{
				reported("internal/dispatch/api/layers.go", 37, "writes", "api.countingWriter.WriteHeader",
					`it sends "insert into answer_counts (status) values ($1)", a write off the check's read-only transaction`),
			}
			if row.reads {
				want = append(want, reported(rows, 68, "writes", "api.stepJSONReader.Read",
					`it sends "insert into step_json_reads (read_at) values (now())", a write off the check's read-only transaction`))
			}
			linttest.Expect(t, writes, want...)
		})
	}
}

const (
	settleAPI          = "github.com/sjawhar/envoy/internal/dispatch/api"
	builtTableCode     = "e89ab1d6bb22c21b"
	builtKindCode      = "9713867dd9d21c35"
	builtRewrittenCode = "af43c6cfffa21860"
)

func TestACallOutsideTheModulePassesOnlyAsTheTableNamesIt(t *testing.T) {
	t.Parallel()
	table := Census{
		ResultOnly: map[string]string{"reflect.Value.Kind": "a test entry", "example.com/md": "a test entry", "runtime.GOMAXPROCS(0)": "a test entry",
			"api.spill os.File.Write": "a test entry", "hash.Hash.Write": "a test entry"},
		ThirdParty: map[string]ThirdPartyRead{"example.com/md/ast.Node.Kind": {Module: "example.com/md", Version: "v1.0.0", Reason: "a test entry"}},
	}
	for _, row := range []struct {
		in      string
		call    outsideCall
		reports bool
	}{
		{"api.judge", outsideCall{path: "example.com/md/ast", recv: "Node", name: "Kind", iface: true}, false},
		{"api.judge", outsideCall{path: "example.com/md/ast", recv: "Node", name: "SetKind", iface: true}, true},
		{"api.judge", outsideCall{path: "example.com/md", name: "Parse"}, true},
		{"api.judge", outsideCall{path: "reflect", recv: "Value", name: "Kind"}, false},
		{"api.judge", outsideCall{path: "reflect", recv: "Value", name: "Call"}, true},
		{"api.judge", outsideCall{path: "runtime", name: "GOMAXPROCS", arg: "0"}, false},
		{"api.judge", outsideCall{path: "runtime", name: "GOMAXPROCS", arg: "4"}, true},
		{"api.judge", outsideCall{path: "runtime", name: "GOMAXPROCS"}, true},
		{"api.spill", outsideCall{path: "os", recv: "File", name: "Write", pointer: true}, false},
		{"the function literal #1 in api.spill", outsideCall{path: "os", recv: "File", name: "Write", pointer: true}, false},
		{"api.judge", outsideCall{path: "os", recv: "File", name: "Write", pointer: true}, true},
		{"the function literal #1 in api.judge", outsideCall{path: "os", recv: "File", name: "Write", pointer: true}, true},
		{"api.judge", outsideCall{path: "io", recv: "Writer", name: "Write", iface: true, within: "hash.Hash"}, false},
		{"api.judge", outsideCall{path: "io", recv: "Writer", name: "Write", iface: true}, true},
		{"api.judge", outsideCall{path: pgxModule + "/pgconn", recv: "CommandTag", name: "RowsAffected"}, false},
		{"api.judge", outsideCall{path: pgxModule + "/pgconn", recv: "CommandTag", name: "Hijack"}, true},
		{"api.judge", outsideCall{path: pgxModule, recv: "BatchResults", name: "QueryRow", iface: true}, false},
		{"api.judge", outsideCall{path: pgxModule, recv: "BatchResults", name: "Hijack", iface: true}, true},
	} {
		w := &writesWalk{table: table}
		if reported := !w.passes(&node{name: row.in}, row.call, ""); reported != row.reports {
			t.Errorf("a call of %s (first argument %q) in %s reports %v, want %v", row.call, row.call.arg, row.in, reported, row.reports)
		}
	}
}

func TestEachThirdPartyReadIsOfTheVersionGoModRequires(t *testing.T) {
	t.Parallel()
	gomod, err := os.ReadFile(testcheckout.In(t, "../../../go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for _, fault := range thirdPartyFaults("Census.ThirdParty", Stops.ThirdParty, string(gomod)) {
		t.Error(fault)
	}
	boundaries := map[string]ThirdPartyRead{}
	for name, entry := range Stops.CollectionBoundaries {
		boundaries[name] = ThirdPartyRead{Module: entry.Module, Version: entry.Version, Reason: entry.Reason}
	}
	for _, fault := range thirdPartyFaults("Census.CollectionBoundaries", boundaries, string(gomod)) {
		t.Error(fault)
	}
	pgx := map[string]ThirdPartyRead{}
	for _, name := range append(slices.Clone(pgxReads), slices.Collect(maps.Keys(methodsRun))...) {
		if _, read := Stops.ThirdParty[name]; !standardLibrary(name) && !read {
			pgx[name] = ThirdPartyRead{Module: pgxModule, Version: pgxVersion}
		}
	}
	for _, fault := range thirdPartyFaults("pgxReads", pgx, string(gomod)) {
		t.Error(fault)
	}
	for _, name := range slices.Sorted(maps.Keys(Stops.ResultOnly)) {
		if call := name[strings.LastIndex(name, " ")+1:]; !standardLibrary(call) {
			t.Errorf("Census.ResultOnly names %s, which is no call of the standard library: name each of its functions in Census.ThirdParty", name)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(methodsRun)) {
		if methodsRun[key].reason == "" {
			t.Errorf("methodsRun's entry %s gives no reason: say why its call runs what it lists of the values it is handed", key)
		}
	}
	bumped := map[string]ThirdPartyRead{"github.com/google/uuid.Parse": {Module: uuidModule, Version: "v0.0.1", Reason: "a test entry"}}
	if faults := thirdPartyFaults("Census.ThirdParty", bumped, string(gomod)); len(faults) != 1 || !strings.Contains(faults[0], "github.com/google/uuid.Parse") {
		t.Errorf("an entry read against another version than go.mod's gives %q, want one fault naming it", faults)
	}
}

func thirdPartyFaults(table string, reads map[string]ThirdPartyRead, gomod string) []string {
	versions := goModVersions(gomod)
	var faults []string
	for _, name := range slices.Sorted(maps.Keys(reads)) {
		read := reads[name]
		switch version, required := versions[read.Module]; {
		case !strings.HasPrefix(name, read.Module+"/") && !strings.HasPrefix(name, read.Module+"."):
			faults = append(faults, table+" names "+name+" for module "+read.Module+", which does not hold it")
		case !required:
			faults = append(faults, table+" names "+name+" of "+read.Module+", which go.mod does not require")
		case version != read.Version:
			faults = append(faults, table+" names "+name+" as read against "+read.Module+" "+read.Version+", and go.mod takes "+version+
				": read it again against that version and set the entry's version")
		}
	}
	return faults
}

func TestAMethodACallRunsResolvesToItsInterfaceOrIsAFault(t *testing.T) {
	t.Parallel()
	for _, list := range runLists() {
		for _, method := range list {
			if fault := compiledFault(method); method.in != (runSpec{}) && fault != "" {
				t.Error(fault)
			}
		}
	}
	loaded := map[string]*types.Package{}
	for path, source := range map[string]string{
		"io":       "package io\n\ntype Reader interface{ Read(p []byte) (int, error) }\n",
		"net/http": "package http\n\ntype ResponseController struct{}\n\nfunc (*ResponseController) Flush() error { return nil }\n",
	} {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path+".go", source, 0)
		if err != nil {
			t.Fatal(err)
		}
		pkg, err := (&types.Config{}).Check(path, fset, []*ast.File{file}, nil)
		if err != nil {
			t.Fatal(err)
		}
		loaded[path] = pkg
	}
	lookup := func(path string) *types.Package { return loaded[path] }
	read := through(reflect.TypeFor[io.Reader](), "Read")[0]
	flushError := alone(reflect.TypeFor[http.ResponseController](), "Flush", "FlushError")
	afterFunc := shaped(reflect.TypeFor[func(func()) func() bool](), "AfterFunc")
	unloaded := asserted(reflect.TypeFor[sql.Scanner](), "Scan")[0]
	otherBuild := through(reflect.TypeFor[io.ByteReader](), "ReadByte")[0]
	faulty := []runMethod{
		through(reflect.TypeFor[driver.Valuer](), "Valeu")[0],
		through(reflect.TypeFor[http.ResponseController](), "Flush")[0],
		alone(reflect.TypeFor[http.ResponseController](), "Flsuh", "FlushError"),
		{name: "Read", in: runSpec{method: "Read"}},
	}
	resolved, faults := resolveRuns(lookup, append([]runMethod{read, flushError, afterFunc, unloaded, otherBuild}, faulty...))
	if got := resolved[read]; got != loaded["io"].Scope().Lookup("Reader").Type() {
		t.Errorf("Read through io.Reader resolves to %v, want io.Reader", got)
	}
	if got := resolved[flushError]; got == nil || !types.Identical(methodSignature(t, got, "FlushError"), methodSignature(t, loaded["net/http"].Scope().Lookup("ResponseController").Type(), "Flush")) {
		t.Errorf("FlushError through ResponseController.Flush resolves to %v, want an interface of FlushError with Flush's signature", got)
	}
	if got := resolved[afterFunc]; got == nil || types.TypeString(methodSignature(t, got, "AfterFunc"), nil) != "func(func()) func() bool" {
		t.Errorf("AfterFunc shaped by func(func()) func() bool resolves to %v, want an interface of AfterFunc of that signature", got)
	}
	if resolved[unloaded] != nil || resolved[otherBuild] != nil {
		t.Errorf("a method of a package the pass does not load, and one its loaded package declares no interface of, resolve to %v and %v, want none",
			resolved[unloaded], resolved[otherBuild])
	}
	if len(faults) != len(faulty) {
		t.Fatalf("the methods the census is built with none of give %d faults (%q), want %d", len(faults), faults, len(faulty))
	}
	for _, method := range faulty {
		if resolved[method] != nil || !slices.ContainsFunc(faults, func(fault string) bool {
			return strings.Contains(fault, method.name+" through "+method.in.String()+",")
		}) {
			t.Errorf("%s through %s resolves to %v with faults %q, want none and a fault naming it", method.name, method.in, resolved[method], faults)
		}
	}
}

func methodSignature(t *testing.T, of types.Type, name string) *types.Signature {
	t.Helper()
	object, _, _ := types.LookupFieldOrMethod(types.NewPointer(of), true, nil, name)
	if object == nil {
		object, _, _ = types.LookupFieldOrMethod(of, true, nil, name)
	}
	fn, ok := object.(*types.Func)
	if !ok {
		t.Fatalf("%s holds no method %s", of, name)
	}
	return fn.Signature()
}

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
