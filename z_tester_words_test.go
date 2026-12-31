//go:build testhooks

package search_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// The search of TestASearchAtACutTestsNoAskOrMessageItsTextsDoNotReach, for each statement that it sends with rows to read: the
// ranking of its words, with the memory it gets, and the page.
func TestZTesterEachStatementOfASearchAtACutReadsNoAskOrMessageItsTextsDoNotReach(t *testing.T) {
	for _, one := range []struct {
		name, part, project string
		scan                []string
	}{
		{"words", "'standing', (select", "ZTWO", []string{"set local work_mem = '64MB'"}},
		{"page", "meaning_message_candidates", "ZTPA", *core.SearchMeaningScanForTest},
	} {
		t.Run(one.name, func(t *testing.T) {
			statements := &apitest.StatementCounter{}
			w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: cutRoutedStatementBound}, one.project, "Survey the shoals", "The survey's notes.")
			ask, message := apitest.CreateSearchAsk(t, w.handler, w.issue, "Do we sound the eastern shoal, "+searchAtCutQuery+"?", "Yes", "No"), w.Message(t, "The western shoal is sounded, "+searchAtCutQuery+".")
			w.embedPost(t, "message", message, apitest.AngledVector(0.9, 2))
			apitest.EmbedWindowsAs(t, w.database, w.embedder, searchMeaningArmKinds["ask"], refs.ItemKind("ask").WindowOwnerKey(ask), apitest.AngledVector(0.85, 3))
			apitest.ProcessAllPending(t, w.database, w.embedder)
			other := apitest.AsOfIssue(t, w.handler, map[string]any{"project": one.project, "title": "Another issue"}).Key
			cut := w.Cut(t)
			w.Fill(t, cut)
			apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
			const added = 1000
			search := "/api/v1/search/results?" + meaning(searchAtCutQuery).Encode()
			apitest.RequireNoMoreWork(t, []string{search, search + "&project=" + one.project, search + "&kind=ask&kind=message"}, added/2, func(target string) apitest.RowsRead {
				took := searchRowsAtTheCut(t, w, statements, cut, target, one.part, one.scan, []string{"ask " + ask, "message " + message})
				t.Logf("ROWS %s %s: %.0f", one.name, strings.TrimPrefix(target, "/api/v1/search/results?"), took.Rows)
				return took
			}, func() {
				for _, from := range []time.Time{cut.Time().Add(-10 * time.Minute), cut.Time().Add(time.Millisecond)} {
					apitest.SeedExec(t, w.database, "asks", apitest.AskedQuestions, other, added, from, "another-agent", false)
					apitest.SeedExec(t, w.database, "messages", apitest.DeliveredPosts, other, added, from, "another-agent", true)
				}
				// The rows that the search needs go behind all others: each is read with limit 1, so a read of the whole table that meets them first would count as a short one.
				if _, err := w.database.Pool.Exec(t.Context(), `do $$ begin perform set_config('session_replication_role', 'replica', true); update public.asks set question = question where id = '`+ask+`'; update public.messages set body = body where id = '`+message+`'; end $$`); err != nil {
					t.Fatal(err)
				}
				if err := testdb.ExecSetupMaintenance(t.Context(), w.database.Pool, `vacuum (analyze)`); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}
