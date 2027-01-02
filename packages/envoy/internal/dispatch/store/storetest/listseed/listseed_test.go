package listseed

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestEveryQuestionAndCommentOfTheSeedFollowsTheGraph(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	facts.DropHandWrittenRows(t, database.Pool)
	started := time.Now()
	if _, err := Seed(t.Context(), database.Pool, Sizes{
		Sessions: 12, SessionEvents: 5, Asks: 40, IssueComments: 60, IssueEvents: 5, DocumentComments: 60,
		People: []Person{{Threads: 2, ThreadSessions: 2, ThreadMarks: 2, AskMarks: 2}},
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("seeded in %s", time.Since(started).Round(time.Millisecond))
	storetest.RequireItemsFollowTheGraph(t, database)
	for _, kind := range []struct{ name, count string }{
		{"open questions", `select count(*) from asks where state = 'open'`},
		{"answered questions", `select count(*) from ask_answers where answer is not null`},
		{"resolved questions", `select count(*) from ask_answers where resolution ->> 'kind' = 'resolved'`},
		{"withdrawn questions", `select count(*) from ask_answers where resolution ->> 'kind' = 'withdrawn'`},
		{"questions of a person", `select count(*) from asks where author ->> 'kind' = 'user'`},
		{"questions of a session", `select count(*) from asks where author ->> 'kind' = 'session'`},
		{"questions on a document", `select count(*) from asks where artifact_id is not null`},
		{"comments of a session", `select count(*) from comments where author ->> 'kind' = 'session'`},
		{"comments on a document", `select count(*) from comments where artifact_id is not null`},
		{"comments that quote a document", `select count(*) from comments where anchor is not null`},
		{"deleted comments", `select count(*) from comments where deleted_at is not null`},
		{"direct posts", `select count(*) from comments where direct_session_id is not null`},
	} {
		var rows int
		if err := database.Pool.QueryRow(t.Context(), kind.count).Scan(&rows); err != nil {
			t.Fatalf("count the %s: %v", kind.name, err)
		}
		if rows == 0 {
			t.Errorf("the seed wrote no %s, so the comparison says nothing of them", kind.name)
		}
	}
}

func TestTheSeedLeavesTheFactsOfHandWrittenRowsAsItFoundThem(t *testing.T) {
	t.Parallel()
	for _, had := range []bool{true, false} {
		t.Run("had them "+strconv.FormatBool(had), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			if !had {
				facts.DropHandWrittenRows(t, database.Pool)
			}
			for _, refused := range []bool{false, true} {
				_, err := Seed(t.Context(), database.Pool, Sizes{Sessions: 1, Asks: 5, IssueComments: 1, DocumentComments: 1})
				if (err != nil) != refused {
					t.Fatalf("the seed ended with %v, and a second seed of a database is refused", err)
				}
				var has bool
				if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_namespace where nspname = 'by_hand')`).Scan(&has); err != nil {
					t.Fatal(err)
				}
				if has != had {
					t.Errorf("after a seed that ended with %v the database has them: %t, before: %t", err, has, had)
				}
			}
		})
	}
}
