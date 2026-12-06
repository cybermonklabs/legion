package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// applyStoreMigration, whose only change is testdbcost's measurement, does the same database work
// with the recorder set and unset (packages/envoy/testdbcost/setunset): the same values and
// errors, and the same statements in the same order. In each copy of the binary the scenario takes
// a clone of Open's template, undoes 20261101182447 and 20261101182454 (undoDocumentSearch) and
// applies both shipped files again through the helper, then writes one project, three issues and
// their events by COPY at a fixed time and runs 20261125144002's shipped fill through the helper
// (fillNewestEventPairs). It prints the schema the two files leave (document_search's columns and
// indexes, the trigger on artifact_versions and its function) and the newest-event pair the fill
// leaves on each issue: one whose event of last_seq is there, one with no event, and one whose
// event of last_seq is missing.
//
// It closes the clone's pool and waits, on a connection of its own to the server itself
// (setunset.Upstream), until the server has ended the clone's backends, so the clone's drop takes
// one attempt, and it waits for that drop (storetest.WaitForDrops) before TestMain drops the
// template on storetest's admin pool. buildPrioritiesReadCorpus is not here: it writes rows
// stamped with the time it runs, so two runs copy different bytes whatever the recorder does, and
// its native callers need individual proofs instead.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{storetest.DatabaseURLEnv},
		Spans:     []string{"migrate direct"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			observer, err := pgx.Connect(ctx, setunset.Upstream(t, storetest.DatabaseURLEnv))
			if err != nil {
				t.Fatal(err)
			}
			defer observer.Close(ctx)
			t.Run("applyStoreMigration", func(t *testing.T) {
				database := storetest.Open(t)
				name := database.Pool.Config().ConnConfig.Database
				// Each read of the schema reads the catalogs, so an object the files did not
				// make prints as nothing rather than failing the copy before the comparison.
				describe := func(what, query string) {
					t.Helper()
					var described string
					err := database.Pool.QueryRow(ctx, query).Scan(&described)
					setunset.Value(t, "%s: %q, %v", what, described, err)
					if err != nil {
						t.Fatal(err)
					}
				}

				undoDocumentSearch(t, database)
				applyStoreMigration(t, database, documentSearchTableMigration)
				applyStoreMigration(t, database, documentSearchTriggerMigration)
				describe("document_search's columns", `select coalesce(string_agg(a.attname || ' ' || format_type(a.atttypid, a.atttypmod)
					|| case when a.attnotnull then ' not null' else '' end, ', ' order by a.attnum), '')
				from pg_attribute a
				join pg_class c on c.oid = a.attrelid
				join pg_namespace n on n.oid = c.relnamespace
				where n.nspname = current_schema() and c.relname = 'document_search' and a.attnum > 0 and not a.attisdropped`)
				describe("document_search's indexes", `select coalesce(string_agg(indexdef, '; ' order by indexname), '')
				from pg_indexes
				where schemaname = current_schema() and tablename = 'document_search'`)
				describe("artifact_versions' document_search trigger", `select coalesce(string_agg(pg_get_triggerdef(t.oid), '; ' order by t.tgname), '')
				from pg_trigger t
				join pg_class c on c.oid = t.tgrelid
				join pg_namespace n on n.oid = c.relnamespace
				where n.nspname = current_schema() and c.relname = 'artifact_versions'
					and t.tgname = 'artifact_versions_document_search' and not t.tgisinternal`)
				describe("the trigger's function", `select coalesce(string_agg(p.proname || ' returns ' || format_type(p.prorettype, null)
					|| ' language ' || l.lanname || ', body md5 ' || md5(p.prosrc), '; ' order by p.oid), '')
				from pg_proc p
				join pg_language l on l.oid = p.prolang
				join pg_namespace n on n.oid = p.pronamespace
				where n.nspname = current_schema() and p.proname = 'artifact_versions_document_search'`)

				// The fill's three cases, every time fixed so that both copies copy the same bytes:
				// SETU-1's event of last_seq is there, SETU-2 has no event, and SETU-3's event of
				// last_seq is missing, so its pair stays null.
				at := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
				copySeededRows(t, database, "projects", seededProjectColumns, [][]any{seededProject("SETU", 3, at)})
				var issueRows [][]any
				for index, lastSeq := range []int{2, 0, 2} {
					issueRows = append(issueRows, seededIssueRow{
						key: seededIssueKey("SETU", index+1), project: "SETU", number: index + 1,
						title: fmt.Sprintf("Set and unset %d", index+1), status: "todo",
						rank: seededRank(index), at: at, lastSeq: lastSeq,
					}.values())
				}
				copySeededRows(t, database, "issues", seededIssueColumns, issueRows)
				copySeededRows(t, database, "events", seededEventColumns, [][]any{
					seededEvent("SETU-1", 1, "issue.created", seededIssuePayload(t, "todo"), at.Add(time.Minute)),
					seededEvent("SETU-1", 2, "issue.updated", seededIssuePayload(t, "todo", "title"), at.Add(2*time.Minute)),
					seededEvent("SETU-3", 1, "issue.created", seededIssuePayload(t, "todo"), at.Add(3*time.Minute)),
				})
				fillNewestEventPairs(t, database)
				rows, err := database.Pool.Query(ctx, `select key, last_seq, last_event_at_seq, last_event_at
					from issues where project_key = 'SETU' order by key collate "C"`)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				for rows.Next() {
					var key string
					var lastSeq int64
					var pairSeq *int64
					var pairAt *time.Time
					if err := rows.Scan(&key, &lastSeq, &pairSeq, &pairAt); err != nil {
						t.Fatal(err)
					}
					seq, when := "null", "null"
					if pairSeq != nil {
						seq = fmt.Sprint(*pairSeq)
					}
					if pairAt != nil {
						when = pairAt.UTC().Format(time.RFC3339)
					}
					setunset.Value(t, "fillNewestEventPairs: %s with last_seq %d holds the pair (%s, %s)", key, lastSeq, seq, when)
				}
				setunset.Value(t, "fillNewestEventPairs: the rows read, %v", rows.Err())
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}

				database.Pool.Close()
				testwait.Until(t, "the clone's backends to end before its drop", func() (int, bool) {
					var n int
					if err := observer.QueryRow(ctx, "select count(*) from pg_stat_activity where datname = $1 and backend_type <> 'autovacuum worker'", name).Scan(&n); err != nil {
						t.Fatal(err)
					}
					return n, n == 0
				})
			})
			storetest.WaitForDrops(t)
			setunset.Value(t, "the clone is dropped")
		},
	})
}
