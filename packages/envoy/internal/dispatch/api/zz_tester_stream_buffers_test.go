package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestZZTesterTheStreamsExtraBuffersByStatement is the INFRA-7548 tester's throwaway probe, never
// merged: it repeats TestAStreamedListingReadsTheListOnce's sum for Scale(7558) and Scale(75580)
// and logs, for each statement the stream sends that the sum counts, its shared buffers (hit plus
// read, the root node of EXPLAIN (ANALYZE, BUFFERS)) and its text, then the base's unpaged
// statement's buffers, so the difference can be named statement by statement.
func TestZZTesterTheStreamsExtraBuffersByStatement(t *testing.T) {
	requireIssueListScaleTests(t)
	for _, n := range []int{7558, 75580} {
		rawDB, corpus := openScaleCorpus(t, n)
		sent := &storetest.SentStatements{}
		sentDB := storetest.SentStore(t, rawDB, sent)
		trace := &speedTrace{}
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: sentDB, tracer: trace, identity: headerIdentity(sentDB)})
		target := "/api/v1/issues?project=" + corpus.LargestProject
		trace.take()
		req := httptest.NewRequestWithContext(context.WithValue(context.Background(), countedRead{}, true), http.MethodGet, target, nil)
		req.Header.Set("X-Dispatch-User", scaleCorpusReader)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d", target, rec.Code)
		}
		traced, _ := trace.take()
		declared := ""
		for _, ws := range sent.Statements() {
			if query, ok := splitCursorDeclare(ws.SQL); ok {
				declared = query
			}
		}
		conn, err := rawDB.Pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		buffers := func(sql string, args []any) (float64, float64, float64) {
			root := explaintest.Nodes(t, explaintest.AnalyzedPlanUnder(t, t.Context(), conn, sql, nil, args...))[0]
			return root.SharedHitBlocks + root.SharedReadBlocks, root.SharedHitBlocks, root.SharedReadBlocks
		}
		var total float64
		var listing *speedStatement
		for i, st := range traced {
			text := strings.TrimSpace(st.sql)
			upper := strings.ToUpper(text)
			skipped := strings.HasPrefix(upper, "BEGIN") || strings.HasPrefix(upper, "COMMIT") || strings.HasPrefix(upper, "ROLLBACK") ||
				strings.HasPrefix(upper, "SET ") || strings.HasPrefix(upper, "FETCH ") || strings.HasPrefix(upper, "CLOSE ") || text == storetest.PoolPing
			short := strings.Join(strings.Fields(text), " ")
			if len(short) > 220 {
				short = short[:220]
			}
			if skipped {
				t.Logf("Scale(%d) statement %d: not counted: %s", n, i, short)
				continue
			}
			b, hit, read := buffers(st.sql, st.arguments)
			total += b
			isListing := st.sql == declared
			if isListing {
				st := st
				listing = &st
			}
			t.Logf("Scale(%d) statement %d: %.0f buffers (hit %.0f, read %.0f), listing=%t: %s", n, i, b, hit, read, isListing, short)
		}
		if listing == nil {
			t.Fatalf("no listing statement")
		}
		base := mainListing(t, *listing)
		bb, bhit, bread := buffers(base.sql, base.arguments)
		lb, _, _ := buffers(listing.sql, listing.arguments)
		t.Logf("Scale(%d): counted statements %.0f buffers; the listing statement alone %.0f; the base's unpaged statement %.0f (hit %.0f, read %.0f); stream less base %.0f; listing less base %.0f", n, total, lb, bb, bhit, bread, total-bb, lb-bb)
		conn.Release()
	}
}
