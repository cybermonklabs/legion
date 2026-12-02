package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// searchTermQueueStepSetting names the one setting TestTheHeadKeepsBothQueuesAtMostOneBatch
// reads: `off` runs the test's negative control, a worker that leaves search_term_queue to the
// related terms refresh alone (SearchItemsIndexConfig.skipTermQueue), under which the test fails.
// No other test and no build reads it.
const searchTermQueueStepSetting = "DISPATCH_TEST_SEARCH_TERM_QUEUE_STEP"

// The head keeps both queues the release before's triggers fill at most one batch long, since
// it keeps every trigger for that release (the expand step) and the queues would grow without
// it: 2,000 comments written through the comment route, four writers at once on four issues of
// one project, with the worker running as the boot runs it, woken by each event's notification.
// Once the worker has taken every event and the queue of search_items (its cursor at the newest
// event and the queue empty) and made one pass more, search_items_queue and search_term_queue
// each hold at most store.SearchItemsQueueBatch rows, and the related terms refresh's
// search_term_stats and search_term_totals, which the worker's step keeps for the release before,
// equal what that refresh's full build counts of the project (searchTermItemsTSStat).
//
// Negative control: with DISPATCH_TEST_SEARCH_TERM_QUEUE_STEP=off the worker runs no step of the
// related terms refresh, and search_term_queue holds a row of every comment, past the bound; seen
// failing so.
func TestTheHeadKeepsBothQueuesAtMostOneBatch(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	const project, writers, writes = "QUEUE", 4, 2000
	// Four issues that share no word, so the near-copy gate refuses none of the creates.
	issues := []string{createTestIssue(t, handler, project, "Harbor ferry timetable")}
	for _, title := range []string{"Orchard irrigation valves", "Glacier survey drones", "Violin workshop inventory"} {
		issues = append(issues, createProjectIssue(t, handler, project, title, "The "+strings.ToLower(title)+", described."))
	}
	skip := os.Getenv(searchTermQueueStepSetting) == "off"
	if skip {
		t.Logf("%s=off: the worker runs no step of the related terms refresh", searchTermQueueStepSetting)
	}
	// Woken by each event's notification, as the boot wires it, and by the test's own wake
	// (indexWorker.Wake), which awaitPass sends.
	w := startIndexWorker(t, database, func(config *SearchItemsIndexConfig) {
		config.Events = duty.MergeWakes(t.Context(), listenForEvents(t, database), config.Events)
		config.skipTermQueue = skip
	})

	// The requests are built here, on the test's goroutine, which alone may fail the test
	// (newDispatchRequest), and served by the writers.
	requests := make([][]*http.Request, writers)
	for n := range writes {
		writer := n % writers
		requests[writer] = append(requests[writer], newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issues[writer]+"/comments",
			map[string]any{"body": fmt.Sprintf("Comment %d names the word queueword%04d.", n, n)}, "alice"))
	}
	failures := make(chan string, writes)
	var written sync.WaitGroup
	for writer := range writers {
		written.Go(func() {
			for _, request := range requests[writer] {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if response.Code != http.StatusCreated {
					failures <- fmt.Sprintf("a comment on %s: status=%d body=%s", issues[writer], response.Code, response.Body.String())
					return
				}
			}
		})
	}
	written.Wait()
	close(failures)
	for failure := range failures {
		t.Fatal(failure)
	}

	var newest int64
	if err := database.Pool.QueryRow(t.Context(), `select max(id) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	testwait.Until(t, fmt.Sprintf("the worker to take every event up to %d and the queue of search_items", newest), func() (string, bool) {
		w.Wake()
		cursor, _ := indexCursor(t, database)
		queued := countRows(t, database, `select count(*) from search_items_queue`)
		return fmt.Sprintf("the cursor at %d, %d queue rows", cursor, queued), cursor >= newest && queued == 0
	})
	w.awaitPass(t, "one pass of the worker once it took every event")

	items, terms := countRows(t, database, `select count(*) from search_items_queue`), countRows(t, database, `select count(*) from search_term_queue`)
	t.Logf("after %d comments: search_items_queue holds %d rows and search_term_queue %d", writes, items, terms)
	if items > store.SearchItemsQueueBatch {
		t.Errorf("search_items_queue holds %d rows, past one batch of %d", items, store.SearchItemsQueueBatch)
	}
	if terms > store.SearchItemsQueueBatch {
		t.Errorf("search_term_queue holds %d rows, past one batch of %d", terms, store.SearchItemsQueueBatch)
	}
	requireSearchTermStatsEqualTheirBuild(t, database, project)
}

// requireSearchTermStatsEqualTheirBuild holds project's rows of search_term_stats and its item
// count in search_term_totals to what the related terms refresh's full build counts of the
// project: ts_stat over searchTermItemsTSStat, and the rows of searchTermItemsSQL.
func requireSearchTermStatsEqualTheirBuild(t *testing.T, database *store.Store, project string) {
	t.Helper()
	var held, built string
	var heldItems, builtItems int64
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce((select string_agg(lexeme || ':' || ndoc, ' ' order by lexeme) from search_term_stats where project_key = $1), ''),
		       coalesce((select string_agg(word || ':' || ndoc, ' ' order by word) from ts_stat(format($2::text, $1::text))), ''),
		       coalesce((select items from search_term_totals where project_key = $1), -1),
		       (select count(*) from (`+strings.ReplaceAll(searchTermItemsSQL, "{project}", "$1::text")+`) counted)`,
		project, searchTermItemsTSStat).Scan(&held, &built, &heldItems, &builtItems); err != nil {
		t.Fatalf("read project %s's term statistics and their build: %v", project, err)
	}
	if heldItems != builtItems {
		t.Errorf("search_term_totals counts %d items of project %s; its build counts %d", heldItems, project, builtItems)
	}
	if held != built {
		heldWords, builtWords := strings.Fields(held), strings.Fields(built)
		t.Errorf("search_term_stats holds %d lexemes of project %s and its build %d, and they differ: the first held %.300q, the first built %.300q",
			len(heldWords), project, len(builtWords), held, built)
	}
}
