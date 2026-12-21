package messagetables

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// testAllowed is the allowed list of the trees at testdata: a function and a method.
var testAllowed = []string{
	"internal/dispatch/api/allowed.go: baseReader",
	"cmd/dispatch-seed/report.go: runner.writeMessages",
}

// Each refused form is reported: a message table after each keyword that names a table and after a
// comma of a from list (the base's read of unread replies among them), in capitals across lines,
// qualified, quoted and after only; a qualified column that names a message; a bare message_id or
// question_message in a statement on a table that holds one (the base's record of a rewrite's side
// question and of a going request's posts); a read split between two constants and one outside
// any function; and a string whose whole value is a message table's name, which a builder takes as
// its table (the base's pending attempts, its relay claim, its past-time search builders, the item
// kinds' storage, a constant and the seed's report list). Each allowed form is not: a route row's
// Resource and path, a counted noun, an operand of ==, a struct tag, a JSON key of an event or a
// recovery point, a comment table, the comment column of a shared table, another table, a file of
// the module, words of a sentence, a column chosen at run time (the base's history step), an entry
// of Allowed, an exemption, a test file, a helper package of tests and the migrations.
func TestTheRuleRefusesEachFormThatNamesAMessageTable(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), newAnalyzer(testAllowed),
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs",
		"github.com/sjawhar/envoy/internal/dispatch/store/storetest",
		"github.com/sjawhar/envoy/internal/dispatch/store/migrations",
		"github.com/sjawhar/envoy/cmd/dispatch-seed")
}

// An entry of Allowed whose reader names no message table any more is reported at its
// declaration.
func TestAnAllowedReaderThatNamesNoMessageTableIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "stale"), newAnalyzer(testAllowed), "github.com/sjawhar/envoy/internal/dispatch/api")
}

// TestTheMessageTablesAllowListIsEmpty holds that no reader of a message table is allowed: each
// entry of Allowed is a reader of the base release that this release has not moved to comments
// yet, and the list is empty once its last reader moves.
func TestTheMessageTablesAllowListIsEmpty(t *testing.T) {
	t.Parallel()
	for _, where := range Allowed {
		t.Errorf("%s reads or writes a message table: move it to comments and take it off messagetables.Allowed", where)
	}
}

// Each file Allowed names and each package an exemption names is one of the module, so an entry
// whose reader was moved or deleted fails here rather than in the pass of a package that is gone.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for _, where := range Allowed {
		file, _, _ := strings.Cut(where, ": ")
		linttest.RequireFiles(t, fmt.Sprintf("the entry %q of messagetables.Allowed", where), file)
	}
	for _, exemption := range Exemptions {
		linttest.RequireFiles(t, fmt.Sprintf("the exemption of %s in %s", exemption.Holder, exemption.Package), exemption.Package)
	}
}

// NamesMessage, which the tests that read the statements a server sends match them by, reads a
// statement as the rule does: each refused form names a message, each allowed form none.
func TestNamesMessageReadsAStatementAsTheRuleDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		statement string
		names     bool
	}{
		{"select r.reply_id from user_agent_reply_read, messages, user_agent_read", true},
		{"update ask_rewrites set question_message = $3 where ask_id = $1", true},
		{"insert into going_request_posts (request_id, comment_id, message_id) values ($1, $2, $3)", true},
		{"select d.message_id from comment_deliveries d", true},
		{"select messages.body from comments", true},
		{"select payload->>'message_id' from events", false},
		{"select recovery from request_keys where recovery ? 'message_id'", false},
		{"insert into post_body_history (comment_id, body, edited_by) values ($1, $2, $3)", false},
		{"post /api/v1/messages/{id}/deliveries", false},
	} {
		if _, names := NamesMessage(row.statement); names != row.names {
			t.Errorf("NamesMessage(%q) names a message: %t, want %t", row.statement, names, row.names)
		}
	}
}
