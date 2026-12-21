package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestZZBaseListingBuffers is a tester's throwaway measurement, run in a tree at the merge base: the
// shared buffers of the statements the base itself sends for the unpaged listing of the largest
// project of Scale(7558) and Scale(75580), beside those of main's frozen text (mainListing) for the
// same listing, which TestAStreamedListingReadsTheListOnce takes as the base.
func TestZZBaseListingBuffers(t *testing.T) {
	requireIssueListScaleTests(t)
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	shapeOf := func(sql string) string {
		for name, shapes := range map[string]listingShapes{"walk": listingTextsV1.walk, "stored": listingTextsV1.stored, "resolved": listingTextsV1.resolved} {
			for form, text := range map[string]string{"unpaged": shapes.unpaged, "paged": shapes.paged, "pinned": shapes.pinned, "pinnedPaged": shapes.pinnedPaged} {
				if sql == text {
					return name + "." + form
				}
			}
		}
		return ""
	}
	for _, n := range []int{7558, 75580} {
		t.Run(fmt.Sprintf("scale-%d", n), func(t *testing.T) {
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
				t.Fatalf("GET %s: status=%d body=%.200s", target, rec.Code, rec.Body.String())
			}
			traced, _ := trace.take()
			conn, err := rawDB.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			defer conn.Release()
			explain := func(sql string, args []any) float64 {
				t.Helper()
				root := explaintest.Nodes(t, explaintest.AnalyzedPlanUnder(t, t.Context(), conn, sql, nil, args...))[0]
				return root.SharedHitBlocks + root.SharedReadBlocks
			}
			var all float64
			var listing *speedStatement
			shape := ""
			for _, st := range traced {
				text := strings.TrimSpace(st.sql)
				upper := strings.ToUpper(text)
				if strings.HasPrefix(upper, "BEGIN") || strings.HasPrefix(upper, "COMMIT") ||
					strings.HasPrefix(upper, "ROLLBACK") || strings.HasPrefix(upper, "SET ") ||
					strings.HasPrefix(upper, "FETCH ") || strings.HasPrefix(upper, "CLOSE ") ||
					text == storetest.PoolPing {
					continue
				}
				b := explain(st.sql, st.arguments)
				all += b
				if s := shapeOf(st.sql); s != "" {
					st := st
					listing, shape = &st, s
				}
				t.Logf("BASE-STMT %.0f buffers: %.120s", b, norm(st.sql))
			}
			if listing == nil {
				t.Fatalf("the base sent no /api/v1 listing text")
			}
			frozen := mainListing(t, *listing)
			t.Logf("BASE-LISTING Scale(%d): rows=%d bytes=%d; the base's listing statement (%s) %.0f buffers; all its statements %.0f; main's frozen text %.0f; the texts equal after whitespace: %v",
				n, strings.Count(rec.Body.String(), `"key":`), rec.Body.Len(), shape, explain(listing.sql, listing.arguments), all,
				explain(frozen.sql, frozen.arguments), norm(listing.sql) == norm(frozen.sql))
		})
	}
}
