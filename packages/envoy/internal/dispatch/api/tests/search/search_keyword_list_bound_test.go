//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

type keywordListReadsAhead struct {
	*storetest.StatementRecorder
	by, ahead atomic.Int64
}

func readsKeywordList(statement string) bool {
	return strings.HasSuffix(statement, core.SearchKeywordListReadOrderForTest)
}

func (d *keywordListReadsAhead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if readsKeywordList(data.SQL) {
		d.ahead.Add(d.by.Load())
	}
	return d.StatementRecorder.TraceQueryStart(ctx, conn, data)
}

// TestEachFurtherScanOfTheKeywordListRunsInWhatIsLeftOfItsTime writes more comments of one score than
// the first scan of the one keyword list reads, so the list takes a second scan. The server's clock
// moves on at the start of each scan, as if the scan took that long. The second scan's statement_timeout
// is what the scans before it left of the search's bound, those of a broadened read included. Where they
// left nothing, no further one runs and the search says so: it does not answer with the empty first read.
func TestEachFurtherScanOfTheKeywordListRunsInWhatIsLeftOfItsTime(t *testing.T) {
	t.Parallel()
	ahead := &keywordListReadsAhead{StatementRecorder: &storetest.StatementRecorder{}}
	options := serverOnLists(oneList)
	options.Tracer = ahead
	options.Clock = clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(time.Duration(ahead.ahead.Load())) })
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	apitest.CreateInteractionIssue(t, handler, "HOME", "Host thread", "")
	apitest.SeedExec(t, database, "comments of one score", `
		insert into comments (issue_key, author, body, created_at)
		select 'HOME-1', '{"kind":"user","id":"alice"}', 'aurora sentinel', $1::timestamptz + n * interval '1 minute' from generate_series(1, $2::int) n`,
		keywordRowsEpoch, searchkit.SearchKeywordListScanForTest+100)
	apitest.DrainSearchItems(t, t.Context(), database)
	spillSearchIndexes(t, database)
	bound := api.ServerStatementBoundForTest(served)
	for _, search := range []struct {
		name, text string
		takes      time.Duration
		most       []time.Duration
		status     int
		broadened  bool
	}{
		{"a second scan in what is left of the bound", "aurora", bound / 4,
			[]time.Duration{bound, bound - bound/4}, http.StatusOK, false},
		{"a second scan of a broadened read in what is left of the bound", `"zenith quarry" aurora`, bound / 4,
			[]time.Duration{bound, bound - bound/4, bound - 2*(bound/4)}, http.StatusOK, true},
		{"a first scan that takes the whole bound", "aurora", bound,
			[]time.Duration{bound}, http.StatusServiceUnavailable, false},
		{"a first scan of a broadened read that takes all that is left", `"zenith quarry" aurora`, bound / 2,
			[]time.Duration{bound, bound - bound/2}, http.StatusServiceUnavailable, false},
	} {
		ahead.by.Store(int64(search.takes))
		mark := len(ahead.Statements())
		response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?"+apitest.Keywords(search.text).Encode(), "alice", ""))
		requireListBounds(t, search.name, searchStatementsSince(ahead.StatementRecorder, mark), search.most)
		requireBoundedAnswer(t, search.name, response, search.status, search.broadened)
	}
}

func requireListBounds(t *testing.T, name string, statements []string, most []time.Duration) {
	t.Helper()
	const setting = "set local statement_timeout = "
	var bounds []time.Duration
	var bound time.Duration
	for _, statement := range statements {
		if at := strings.LastIndex(statement, setting); at >= 0 {
			value, _, _ := strings.Cut(statement[at+len(setting):], ";")
			milliseconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				t.Fatalf("%s: %q sets no number of milliseconds", name, statement)
			}
			bound = time.Duration(milliseconds) * time.Millisecond
		}
		if readsKeywordList(statement) {
			bounds = append(bounds, bound)
		}
	}
	if len(bounds) != len(most) {
		t.Errorf("%s: the search made %d scans of the keyword list, within %v, want %d", name, len(bounds), bounds, len(most))
		return
	}
	for at := range most {
		if bounds[at] <= most[at]/2 || bounds[at] > most[at] {
			t.Errorf("%s: scan %d ran within %s, want what is left of the %s that the scans before it left, so more than half of it", name, at+1, bounds[at], most[at])
		}
	}
}

func requireBoundedAnswer(t *testing.T, name string, response *httptest.ResponseRecorder, status int, broadened bool) {
	t.Helper()
	if response.Code != status {
		t.Errorf("%s: the search answered %d %s, want %d", name, response.Code, response.Body, status)
		return
	}
	if status != http.StatusOK {
		if !strings.Contains(response.Body.String(), `"SEARCH_TIMEOUT"`) {
			t.Errorf("%s: the search answered %s, want SEARCH_TIMEOUT", name, response.Body)
		}
		return
	}
	if answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response); answer.Query.Broadened != broadened {
		t.Errorf("%s: the answer of %d results is broadened: %t, want %t", name, len(answer.Results), answer.Query.Broadened, broadened)
	}
}
