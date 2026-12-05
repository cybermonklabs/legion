package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// testOwnerRule is the rule the package's tests of AsOwner and QueueAsOwner name: they run on a
// context that carries no owner rules, the server's own work, which checks none.
const testOwnerRule OwnerRule = "a store test's owner operation"

// TestTheOwnerLookupCheckFindsEachCallOfALookup holds checkOwnerLookups to what it finds: each
// call of a lookup of OwnerLookups, in any case, schema-qualified, quoted, or with white space
// before its parenthesis, is refused naming its rule where the context's owner rules do not name
// it, and passes where they do, or, for an as-of shadows' lookup, where they name
// OwnerAsOfShadows; a name that only holds a lookup's, a lookup named but not called, and a
// statement with no rules on its context pass.
func TestTheOwnerLookupCheckFindsEachCallOfALookup(t *testing.T) {
	t.Parallel()
	route := "GET /api/v2/test"
	none := WithOwnerRules(context.Background(), route, nil)
	for _, refused := range []struct{ sql, rule string }{
		{`select * from dispatch_issue_backlog_move($1)`, "dispatch_issue_backlog_move"},
		{`select * from public.DISPATCH_Issue_Backlog_Move ($1)`, "dispatch_issue_backlog_move"},
		{`select * from public."dispatch_issue_backlog_move"($1)`, "dispatch_issue_backlog_move"},
		{"select 1 from issues i, lateral public.dispatch_issue_state_at\n\t(i.key, $1) s", "dispatch_issue_state_at"},
		{`select (select count(*) from dispatch_session_asks($1)), dispatch_issue_matches($2, $3)`, "dispatch_session_asks"},
	} {
		err := checkOwnerLookups(none, refused.sql)
		if !errors.Is(err, ErrOwnerRuleNotNamed) || !strings.Contains(err.Error(), `"`+refused.rule+`"`) || !strings.Contains(err.Error(), route) {
			t.Errorf("%q under no owner rule answered %v, want ErrOwnerRuleNotNamed naming %q and %s", refused.sql, err, refused.rule, route)
		}
		if err := checkOwnerLookups(context.Background(), refused.sql); err != nil {
			t.Errorf("%q with no owner rules on its context, the server's own work, answered %v", refused.sql, err)
		}
	}
	named := WithOwnerRules(context.Background(), route, []OwnerRule{OwnerLookupIssueBacklogMove, OwnerAsOfShadows})
	for _, passed := range []string{
		`select * from dispatch_issue_backlog_move($1)`,
		`select 1 from issues i, lateral public.dispatch_issue_state_at(i.key, $1) s`,
		`select my_dispatch_session_asks($1), xdispatch_issue_matches($2)`,
		`select 'dispatch_session_asks' as name, dispatch_session_asks_total from totals`,
		`select set_config('role', 'dispatch_app', true)`,
	} {
		if err := checkOwnerLookups(named, passed); err != nil {
			t.Errorf("%q under the rules of dispatch_issue_backlog_move and the as-of shadows answered %v, want it to pass", passed, err)
		}
	}
	if err := checkOwnerLookups(named, `select * from dispatch_issue_backlog_move($1), dispatch_person_answer_events($2)`); !errors.Is(err, ErrOwnerRuleNotNamed) {
		t.Errorf("a statement calling a lookup its rules do not name beside one they do answered %v, want ErrOwnerRuleNotNamed", err)
	}
}

// ownerLookupBenchmarkStatement is one statement BenchmarkTheOwnerLookupCheck checks.
type ownerLookupBenchmarkStatement struct {
	name, sql string
}

// ownerLookupBenchmarkStatements is the statements of testdata/owner_lookup_statements: the
// statements of the API's listPriorities (priorityReadQuery), readIssueListing
// (listIssuesPageQuery), a search's keyword scan (searchQuery) and a read of the issue listing at
// a cut, a route of as_of kind asOfAnswers (listIssuesPageQueryAtCut), each copied from what the
// code sends, the last bound at a cut as asof.Bind emits it for the request pool.
func ownerLookupBenchmarkStatements(b *testing.B) []ownerLookupBenchmarkStatement {
	b.Helper()
	read := func(name string) string {
		text, err := os.ReadFile(filepath.Join("testdata", "owner_lookup_statements", name+".sql"))
		if err != nil {
			b.Fatalf("read the statement %s: %v", name, err)
		}
		return strings.TrimSuffix(string(text), "\n")
	}
	bound, err := asof.Bind(read("read_issue_listing_at_cut"), asof.CutAt(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)))
	if err != nil {
		b.Fatalf("bind the issue listing at a cut: %v", err)
	}
	return []ownerLookupBenchmarkStatement{
		{"listPriorities", read("list_priorities")},
		{"readIssueListing", read("read_issue_listing")},
		{"search keyword scan", read("search_keyword_scan")},
		{"readIssueListing at a cut", bound},
	}
}

// BenchmarkTheOwnerLookupCheck measures checkOwnerLookups on the statements of
// ownerLookupBenchmarkStatements, one sub-benchmark a statement, so ns/op and allocs/op are each a
// statement's: the check the request pool makes of each statement it sends under a viewer. The
// context names every lookup of OwnerLookups and the as-of shadows, so every statement passes
// after a scan of its whole text, and each lookup it calls is looked up in the longest list a
// route could name.
func BenchmarkTheOwnerLookupCheck(b *testing.B) {
	rules := []OwnerRule{OwnerAsOfShadows}
	for _, lookup := range OwnerLookups {
		rules = append(rules, lookup.Rule)
	}
	ctx := WithOwnerRules(context.Background(), "GET /api/v2/benchmark", rules)
	for _, statement := range ownerLookupBenchmarkStatements(b) {
		b.Run(statement.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(statement.sql)))
			for b.Loop() {
				if err := checkOwnerLookups(ctx, statement.sql); err != nil {
					b.Fatalf("%s: %v", statement.name, err)
				}
			}
		})
	}
}
