package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The marks of a degraded answer (search_record.go, settle): the reason the answer's degraded
// names and its cause, on the search's request line, in its record and in
// envoy_dispatch_search_degraded_total.

// A degraded answer's line names the reason its answer carries and, of the causes the search noted
// for that reason, the first in SearchRecordDegradedCauses' order, whatever order they were noted
// in; a cause noted for a reason the answer does not carry is dropped; embedder_unavailable takes
// its cause from the shape the search noted; and the search of an answer run, whose context is
// another request's, names nothing on that request's line.
func TestADegradedAnswerNamesTheFirstCauseOfItsReasonInOrder(t *testing.T) {
	t.Parallel()
	const partial = "meaning_partial"
	for _, row := range []struct {
		name     string
		logKey   string
		shape    string
		noted    [][2]string
		answered string
		// reason and cause are the fields the line names, "" for a field it leaves out; causeField
		// is the field the cause is under.
		reason, causeField, cause string
	}{
		{name: "an unmarked answer", logKey: "0123456789abcdef", shape: "meaning-every"},
		{name: "one missing graph", logKey: "0123456789abcdef", shape: "meaning-every",
			noted: [][2]string{{partial, "graph_missing"}}, answered: partial,
			reason: partial, causeField: "search_meaning_partial", cause: "graph_missing"},
		{name: "a held graph, then a cold one", logKey: "0123456789abcdef", shape: "meaning-every",
			noted: [][2]string{{partial, "graph_held"}, {partial, "graph_cold"}}, answered: partial,
			reason: partial, causeField: "search_meaning_partial", cause: "graph_cold"},
		{name: "a cold graph, then a held one", logKey: "0123456789abcdef", shape: "meaning-every",
			noted: [][2]string{{partial, "graph_cold"}, {partial, "graph_held"}}, answered: partial,
			reason: partial, causeField: "search_meaning_partial", cause: "graph_cold"},
		{name: "a short walk, a failed reach, then a missing graph", logKey: "0123456789abcdef", shape: "meaning-every",
			noted: [][2]string{{partial, "filter_budget"}, {partial, "reach_failed"}, {partial, "graph_missing"}}, answered: partial,
			reason: partial, causeField: "search_meaning_partial", cause: "graph_missing"},
		{name: "a short walk alone", logKey: "0123456789abcdef", shape: "meaning-every",
			noted: [][2]string{{partial, "filter_budget"}}, answered: partial,
			reason: partial, causeField: "search_meaning_partial", cause: "filter_budget"},
		{name: "a cold graph, then the meaning statement ended at its bound", logKey: "0123456789abcdef", shape: "meaning-every",
			noted: [][2]string{{partial, "graph_cold"}}, answered: "meaning_timeout", reason: "meaning_timeout"},
		{name: "a cold graph noted on an unmarked answer", logKey: "0123456789abcdef", shape: "meaning-every",
			noted: [][2]string{{partial, "graph_cold"}}},
		{name: "every meaning slot held", logKey: "0123456789abcdef", shape: "keyword-busy", answered: "embedder_unavailable",
			reason: "embedder_unavailable", causeField: "search_embedder_unavailable", cause: "slots_busy"},
		{name: "no query embedding", logKey: "0123456789abcdef", shape: "keyword-degraded", answered: "embedder_unavailable",
			reason: "embedder_unavailable", causeField: "search_embedder_unavailable", cause: "embed_failed"},
		{name: "a search index still building", logKey: "0123456789abcdef", shape: "meaning-every",
			answered: "indexes_building", reason: "indexes_building"},
		{name: "an answer run's search", shape: "meaning-every",
			noted: [][2]string{{partial, "graph_cold"}}, answered: partial},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logged, logger := serverLog()
			accesslog.HandlerFuncOn("/api/v1/search", func(w http.ResponseWriter, r *http.Request) {
				trace := newSearchTrace()
				trace.take(directSearchOrigin(), searchParameters{text: "lighthouse", limit: searchDefaultLimit, logKey: row.logKey})
				trace.noteShape(row.shape)
				for _, noted := range row.noted {
					trace.noteDegraded(noted[0], noted[1])
				}
				trace.settle(r.Context(), displaymodel.SearchResponse{Degraded: row.answered}, nil)
			}, nil, logger).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/search", nil))
			lines := accessLines(t, logged)
			if len(lines) != 1 {
				t.Fatalf("the search wrote %d request lines, want one: %q", len(lines), lines)
			}
			line := lines[0]
			reason, named := horizontest.Field(line, "search_degraded")
			if reason != row.reason || named != (row.reason != "") {
				t.Errorf("the line names search_degraded=%q (named %t), want %q: %s", reason, named, row.reason, line)
			}
			for _, field := range []string{"search_meaning_partial", "search_embedder_unavailable"} {
				want := ""
				if field == row.causeField {
					want = row.cause
				}
				if cause, named := horizontest.Field(line, field); cause != want || named != (want != "") {
					t.Errorf("the line names %s=%q (named %t), want %q: %s", field, cause, named, want, line)
				}
			}
		})
	}
}

// searchDegradedRecord is the two members of a record /api/v2/search-records answers that name its
// answer's mark, with the words that tell the record of one search from another's.
type searchDegradedRecord struct {
	Words         string  `json:"words"`
	Degraded      *string `json:"degraded"`
	DegradedCause *string `json:"degraded_cause"`
}

// Only a degraded search writes its mark, and it writes it in all three places: on one server, the
// search whose query embedding the model service did not answer names embedder_unavailable and
// embed_failed on its request line, in its record as /api/v2/search-records reads it, and as one
// rise of the counter's series for that pair; the search before it, whose meaning statement
// answered, names neither field, reads both members null and moves no series.
func TestOnlyADegradedSearchWritesItsMarkOnTheLineTheRecordAndTheCounter(t *testing.T) {
	t.Parallel()
	const refused = "lighthouse keeper"
	logged, logger := serverLog()
	registry := metrics.New()
	embedder := refusingQueryEmbedder{fakeEmbedder: &fakeEmbedder{}, refused: refused}
	// A held clock never makes the query's embedding bound due (embedQuery), so a slow machine
	// cannot turn the unmarked search's meaning statement into a keyword fallback.
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, clock: clocktest.Held(), logger: logger, metrics: registry})
	createInteractionIssue(t, handler, "MARKS", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	processAllPending(t, database, embedder)
	recordEmbeddingProjectKeyFill(t, database, true)
	from := time.Now().Add(-time.Minute)

	risen := func(t *testing.T) []string {
		t.Helper()
		var lines []string
		for _, line := range strings.Split(scrape(t, registry), "\n") {
			if strings.HasPrefix(line, searchDegradedMetric+"{") && !strings.HasSuffix(line, " 0") {
				lines = append(lines, line)
			}
		}
		return lines
	}

	unmarked, _ := sendSearch(t, handler, logged, "/api/v1/search", url.Values{"q": {"lighthouse"}}, false)
	for _, field := range []string{"search_degraded", "search_meaning_partial", "search_embedder_unavailable"} {
		if value, named := horizontest.Field(unmarked, field); named {
			t.Errorf("the unmarked search's line names %s=%q: %s", field, value, unmarked)
		}
	}
	if lines := risen(t); len(lines) != 0 {
		t.Errorf("after the unmarked search the counter reads %q, want every series at 0", lines)
	}

	degraded, _ := sendSearch(t, handler, logged, "/api/v1/search", url.Values{"q": {refused}}, false)
	reason, _ := horizontest.Field(degraded, "search_degraded")
	cause, _ := horizontest.Field(degraded, "search_embedder_unavailable")
	if reason != "embedder_unavailable" || cause != "embed_failed" {
		t.Errorf("the degraded search's line names search_degraded=%q search_embedder_unavailable=%q, want embedder_unavailable and embed_failed: %s",
			reason, cause, degraded)
	}
	want := searchDegradedMetric + `{reason="embedder_unavailable",cause="embed_failed"} 1`
	if lines := risen(t); len(lines) != 1 || lines[0] != want {
		t.Errorf("after the degraded search the counter reads %q, want %q alone above 0", lines, want)
	}

	served.detached.Wait()
	target := "/api/v2/search-records?" + url.Values{
		"from": {from.UTC().Format(time.RFC3339Nano)}, "to": {time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)},
	}.Encode()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s answered %d %s, want 200", target, response.Code, response.Body.String())
	}
	records := map[string]searchDegradedRecord{}
	for _, record := range decodeBody[struct {
		Items []searchDegradedRecord `json:"items"`
	}](t, response).Items {
		records[record.Words] = record
	}
	if record, found := records["lighthouse"]; !found || record.Degraded != nil || record.DegradedCause != nil {
		t.Errorf("the unmarked search's record reads %+v (found %t), want degraded and degraded_cause null", record, found)
	}
	if record, found := records[refused]; !found || deref(record.Degraded) != "embedder_unavailable" || deref(record.DegradedCause) != "embed_failed" {
		t.Errorf("the degraded search's record reads degraded %q and degraded_cause %q (found %t), want embedder_unavailable and embed_failed",
			deref(record.Degraded), deref(record.DegradedCause), found)
	}
}

// search_records refuses a reason or a cause outside its lists (SQLSTATE 23514, naming the
// column's check), though both checks were added not valid: not valid leaves the rows already
// there unchecked, and every row written after it is checked. A record of a cause in the list is
// stored.
func TestASearchRecordRefusesADegradedReasonOrCauseOutsideItsLists(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	for _, row := range []struct {
		name, reason, cause, refusedBy string
	}{
		{name: "a cause in the list", reason: "meaning_partial", cause: "graph_cold"},
		{name: "a cause outside the list", reason: "meaning_partial", cause: "cold", refusedBy: "search_records_degraded_cause_check"},
		{name: "a reason outside the list", reason: "slow", refusedBy: "search_records_degraded_check"},
	} {
		t.Run(row.name, func(t *testing.T) {
			trace := newSearchTrace()
			trace.take(directSearchOrigin(), searchParameters{text: "lighthouse " + row.name, limit: searchDefaultLimit})
			trace.noteDegraded(row.reason, row.cause)
			trace.settle(context.Background(), displaymodel.SearchResponse{Results: []displaymodel.SearchResult{}, Degraded: row.reason}, nil)
			err := served.insertSearchRecord(context.Background(), trace, "marks-test")
			var refusal *pgconn.PgError
			switch {
			case row.refusedBy == "" && err != nil:
				t.Fatalf("the record of %s/%s was refused: %v", row.reason, row.cause, err)
			case row.refusedBy == "":
				oneSearchRecord(t, database, "id = $1::uuid", trace.id)
			case !errors.As(err, &refusal) || refusal.Code != pgerrcode.CheckViolation || refusal.ConstraintName != row.refusedBy:
				t.Fatalf("the record of %s/%s answered %v, want SQLSTATE %s from %s", row.reason, row.cause, err, pgerrcode.CheckViolation, row.refusedBy)
			}
		})
	}
}
