//go:build testhooks

package issuelists_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

const priorityPageRows = 200

func TestAPriorityPageReadsOnlyItsRowsAndCountsFromTheIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	corpus := seedListCorpus(t)
	if err := testdb.ExecSetupMaintenance(ctx, corpus.database.Pool, `vacuum (analyze) priority_members`); err != nil {
		t.Fatalf("vacuum and analyze priority_members: %v", err)
	}
	t.Log(corpus.String())
	largest := corpus.priorities[0]
	first := fmt.Sprintf("/api/v1/issues?advances=%s&open=true&limit=%d&offset=0", largest, priorityPageRows)
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: corpus.database, Identity: apitest.HeaderIdentity(corpus.database)})
	opening := readPriorityPageAnswer(t, handler, first)
	if len(opening.Issues) != priorityPageRows || opening.Total != listCorpusLargestOpen || opening.NextAfter == "" {
		t.Fatalf("%s answers %d issues of %d with next_after %q, want %d of the corpus's %d and a next_after", first,
			len(opening.Issues), opening.Total, opening.NextAfter, priorityPageRows, listCorpusLargestOpen)
	}
	after := fmt.Sprintf("/api/v1/issues?advances=%s&open=true&limit=%d&after=%s", largest, priorityPageRows, url.QueryEscape(opening.NextAfter))
	const middleRows, middleOffset = 50, 100
	inTheMiddle := fmt.Sprintf("/api/v1/issues?advances=%s&limit=%d&offset=%d", largest, middleRows, middleOffset)
	for _, page := range []struct {
		name, target, reads string
		maxRows             int
	}{
		{"the first page", first, fmt.Sprintf("open issues, %d a page", priorityPageRows), priorityPageRows + 1},
		{"the page after the first page's last row", after, fmt.Sprintf("open issues, %d a page", priorityPageRows), priorityPageRows + 1},
		{"a page of the open and the closed past an offset", inTheMiddle, fmt.Sprintf("issues, %d a page past the first %d", middleRows, middleOffset), middleOffset + middleRows + 1},
	} {
		t.Run(strings.ReplaceAll(page.name, " ", "_"), func(t *testing.T) {
			forced := newForcedPlan(t, corpus.database, "force_custom_plan")
			began := time.Now()
			_, statement := listingRequest(t, forced.handler, forced.trace, page.target)
			_, count := requestStatement(t, forced.handler, forced.trace, page.target, []string{issues.PriorityListingTextsCountForTest(&issues.PriorityListingsForTest)})
			runs := forced.warm(t, page.target, began, planStableWarmBudget)
			where := fmt.Sprintf("%s's %s, %s", largest, page.reads, page.name)
			requirePriorityPageRowsFromTheIndex(t, forced.explain(t, statement, runs), where, page.maxRows)
			requirePriorityCountFromTheIndex(t, forced.explain(t, count, runs), where)
			requirePlannedForItsValues(t, corpus.database, page.target, listingReadStatements)
		})
	}
}

func requirePriorityPageRowsFromTheIndex(t *testing.T, reading forcedPlanReading, where string, maxRows int) {
	t.Helper()
	var (
		read  float64
		reads []string
	)
	for _, node := range reading.top.EveryNode() {
		if node.RelationName == "priority_members" || strings.HasPrefix(node.IndexName, "priority_members") {
			read += (node.Rows + node.RemovedByFilter) * node.Loops
			reads = append(reads, fmt.Sprintf("%s: %.0f rows over %.0f loops, %.0f thrown away by its filter", node.Name(), node.Rows*node.Loops, node.Loops, node.RemovedByFilter*node.Loops))
		}
	}
	if read == 0 || read > float64(maxRows) {
		t.Errorf("the page's rows (%s) read %.0f rows of priority_members, want some and at most %d, including rows skipped by the offset: %v:\n%s",
			where, read, maxRows, reads, reading.plan)
	}
}

func requirePriorityCountFromTheIndex(t *testing.T, reading forcedPlanReading, where string) {
	t.Helper()
	counted := false
	for _, node := range reading.top.EveryNode() {
		if node.RelationName != "priority_members" {
			continue
		}
		counted = true
		if node.NodeType != "Index Only Scan" || node.HeapFetches != 0 {
			t.Errorf("the page's count (%s) reads %s with %.0f heap fetches, want an index-only scan of priority_members with none:\n%s",
				where, node.Name(), node.HeapFetches, reading.plan)
		}
	}
	if !counted {
		t.Errorf("the page's count (%s) reads no priority_members at all:\n%s", where, reading.plan)
	}
}

type priorityPageAnswer struct {
	Issues    json.RawMessage `json:"issues"`
	Total     int             `json:"total"`
	Limit     int             `json:"limit"`
	Offset    int             `json:"offset"`
	NextAfter string          `json:"next_after"`
}

func readPriorityPageAnswer(t *testing.T, handler http.Handler, target string) displaymodel.IssueSummaryPage {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%.300s", target, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[displaymodel.IssueSummaryPage](t, response)
}

// TestAPriorityPageAnswersAsTheGeneralListing holds each page of one priority's issues, by offset
// and by cursor, to the general listing's page of the same filter, byte for byte, over the
// listing graph. A page holds one row or three, so each pair of neighbours in the order is parted
// by some cursor. The five writes give two members one rank and one created_at, so the pages read
// after them part a tie as well.
//
// If this test fails because it is brittle, delete it.
func TestAPriorityPageAnswersAsTheGeneralListing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := seedListGraph(t)
	pageTrace := &testserver.SpeedTrace{}
	pages, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Tracer: pageTrace, Identity: apitest.HeaderIdentity(database)})
	general, generalTrace := newGeneralListingServer(t, database)
	both := priorityPageServers{pages: pages, pageTrace: pageTrace, general: general, generalTrace: generalTrace}
	comparePages := func(priority string) {
		t.Helper()
		for _, open := range []bool{false, true} {
			whole := both.wholeOf(t, priority, open)
			for _, limit := range []int{1, 3} {
				both.compareEveryPage(t, priority, open, limit, whole)
			}
		}
	}
	for _, priority := range []string{listGraphLargest, listGraphSecond, listGraphThird} {
		comparePages(priority)
	}

	for _, offset := range []int{math.MaxInt, math.MaxInt - priorityPageRows + 1} {
		target := fmt.Sprintf("/api/v1/issues?advances=%s&open=true&limit=%d&offset=%d", listGraphLargest, priorityPageRows, offset)
		got, want := both.pageOf(t, target), both.generalOf(t, target)
		holdPage(t, target, got, want, offset)
		var rows []json.RawMessage
		if err := json.Unmarshal(got.Issues, &rows); err != nil {
			t.Fatalf("decode the issues of %s: %v", target, err)
		}
		if len(rows) != 0 || want.Total != listGraphLargestOpen || got.Offset != offset || want.Offset != offset {
			t.Fatalf("%s answers %d issues of %d at offset %d, and the listing's text offset %d, want none of a total of %d at offset %d from both",
				target, len(rows), got.Total, got.Offset, want.Offset, listGraphLargestOpen, offset)
		}
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writes of %s's members: %v", listGraphLargest, err)
	}
	const tie = `update issues set rank = 'tied' where key = $1 and created_at = (select created_at from issues where key = 'PRD01-1')`
	for _, write := range []struct{ what, sql, key string }{
		{"move a rank to the end of its status", `update issues set rank = 'zzzzzzzz' where key = $1`, "PRD01-6"},
		{"close a member into done", `update issues set status = 'done', closed_at = now() where key = $1`, "PRD01-10"},
		{"reopen a member with a rank of its own", `update issues set status = 'todo', closed_at = null, rank = '0' where key = $1`, "PRD01-8"},
		{"give a backlog member a rank", tie, "PRD01-7"},
		{"give another backlog member of the same created_at that rank", tie, "PRD01-12"},
	} {
		if tag, err := tx.Exec(ctx, write.sql, write.key); err != nil || tag.RowsAffected() != 1 {
			_ = tx.Rollback(ctx)
			t.Fatalf("%s (%s): %d rows (%v)", write.what, write.key, tag.RowsAffected(), err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the writes of %s's members: %v", listGraphLargest, err)
	}
	comparePages(listGraphLargest)

	archivePriorityMembers(t, database, listGraphThird, false)
	both.compareTheTail(t, listGraphThird, 4)
}

type priorityPageServers struct {
	pages, general          http.Handler
	pageTrace, generalTrace *testserver.SpeedTrace
}

func (s priorityPageServers) wholeOf(t *testing.T, priority string, open bool) []json.RawMessage {
	t.Helper()
	target := fmt.Sprintf("/api/v1/issues?advances=%s&open=%t", priority, open)
	response, sent := listingRequest(t, s.general, s.generalTrace, target)
	if sent.Sql != issues.ListingTextKeysForTest(issues.ListingTextPairEveryForTest(issues.ListingTextsNowForTest(&issues.ListingTextsV1ForTest))) {
		t.Fatalf("%s sent a statement that is not the general listing's keys", target)
	}
	var whole []json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &whole); err != nil || len(whole) == 0 {
		t.Fatalf("%s: decode nonempty general listing: %d rows, %v", target, len(whole), err)
	}
	return whole
}

func (s priorityPageServers) pageOf(t *testing.T, target string) priorityPageAnswer {
	t.Helper()
	response, sent := listingRequest(t, s.pages, s.pageTrace, target)
	if !isPriorityPageText(sent.Sql) {
		t.Fatalf("%s sent a statement that is not a page of one priority's issues", target)
	}
	return apitest.DecodeBody[priorityPageAnswer](t, response)
}

func (s priorityPageServers) generalOf(t *testing.T, target string) priorityPageAnswer {
	t.Helper()
	response, sent := listingRequest(t, s.general, s.generalTrace, target)
	if sent.Sql != issues.ListingTextPageForTest(issues.ListingTextPairEveryForTest(issues.ListingTextsNowForTest(&issues.ListingTextsV1ForTest))) {
		t.Fatalf("%s sent a statement that is not the keys of the listing's page", target)
	}
	return apitest.DecodeBody[priorityPageAnswer](t, response)
}

func holdPage(t *testing.T, target string, got, want priorityPageAnswer, offset int) string {
	t.Helper()
	if !bytes.Equal(got.Issues, want.Issues) {
		at := 0
		for at < min(len(got.Issues), len(want.Issues)) && got.Issues[at] == want.Issues[at] {
			at++
		}
		excerpt := func(body []byte) string { return string(body[max(at-80, 0):min(at+160, len(body))]) }
		t.Fatalf("%s answers other issues than the listing's text at offset %d; the bytes part at %d:\n got  %s\n want %s",
			target, offset, at, excerpt(got.Issues), excerpt(want.Issues))
	}
	if got.Total != want.Total || got.Limit != want.Limit {
		t.Fatalf("%s answers total %d and limit %d, and the listing's text at offset %d total %d and limit %d",
			target, got.Total, got.Limit, offset, want.Total, want.Limit)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(got.Issues, &rows); err != nil {
		t.Fatalf("decode the issues of %s: %v", target, err)
	}
	if follow := offset+len(rows) < got.Total; follow != (got.NextAfter != "") {
		t.Fatalf("%s answers %d issues from offset %d of %d with next_after %q, want one exactly where rows follow",
			target, len(rows), offset, got.Total, got.NextAfter)
	}
	return got.NextAfter
}

func (s priorityPageServers) compareEveryPage(t *testing.T, priority string, open bool, limit int, whole []json.RawMessage) {
	t.Helper()
	base := fmt.Sprintf("/api/v1/issues?advances=%s&open=%t&limit=%d", priority, open, limit)
	total := len(whole)
	pages := (total + limit - 1) / limit
	want := make([]priorityPageAnswer, pages+1)
	var first string
	for page := range want {
		offset := page * limit
		rows := whole[min(offset, total):min(offset+limit, total)]
		raw, err := json.Marshal(rows)
		if err != nil {
			t.Fatalf("%s: encode the general listing's page at %d: %v", base, offset, err)
		}
		expected := priorityPageAnswer{Issues: raw, Total: total, Limit: limit, Offset: offset}
		want[page] = expected
		target := fmt.Sprintf("%s&offset=%d", base, offset)
		if page <= 1 || page >= pages-1 {
			general := s.generalOf(t, target)
			if !bytes.Equal(general.Issues, expected.Issues) || general.Total != total || general.Limit != limit || general.Offset != offset {
				t.Fatalf("%s: the general page does not match the complete general listing at offset %d", target, offset)
			}
		}
		next := holdPage(t, target, s.pageOf(t, target), expected, offset)
		if page == 0 {
			first = next
		}
	}
	walked := 1
	for after := first; after != ""; walked++ {
		if walked >= pages {
			t.Fatalf("%s's cursor walk reached page %d of %d", base, walked+1, pages)
		}
		target := base + "&after=" + url.QueryEscape(after)
		after = holdPage(t, target, s.pageOf(t, target), want[walked], walked*limit)
	}
	if walked != pages {
		t.Fatalf("%s's walk by cursor read %d pages of %d issues, want the %d its total %d holds", base, walked, total, pages, total)
	}
	t.Logf("%s: %d pages of %d issues by offset and by cursor match the general listing", base, walked, total)
}

func (s priorityPageServers) compareTheTail(t *testing.T, priority string, tail int) {
	t.Helper()
	base := fmt.Sprintf("/api/v1/issues?advances=%s&limit=1", priority)
	total := s.generalOf(t, base+"&offset=0").Total
	offset := total - tail
	target := fmt.Sprintf("%s&offset=%d", base, offset)
	after := holdPage(t, target, s.pageOf(t, target), s.generalOf(t, target), offset)
	var statuses []string
	for offset++; after != ""; offset++ {
		target := base + "&after=" + url.QueryEscape(after)
		got := s.pageOf(t, target)
		after = holdPage(t, target, got, s.generalOf(t, fmt.Sprintf("%s&offset=%d", base, offset)), offset)
		var rows []displaymodel.IssueSummary
		if err := json.Unmarshal(got.Issues, &rows); err != nil || len(rows) != 1 {
			t.Fatalf("decode the one issue of %s: %d issues (%v)", target, len(rows), err)
		}
		statuses = append(statuses, rows[0].Status)
	}
	if offset != total {
		t.Fatalf("%s's walk by cursor from offset %d ended at offset %d, want the total %d", base, total-tail, offset, total)
	}
	if outside := slices.DeleteFunc(slices.Clone(statuses), model.IsIssueStatus); len(outside) < 2 {
		t.Fatalf("%s's last pages stand in %v, want two pages past a row outside the lifecycle at least", base, statuses)
	}
	t.Logf("%s: the last %d issues, standing in %v after the first, answer as the listing's text one at a time by cursor", base, tail, statuses)
}

func TestAPriorityPageRefusesAnAfterItCannotAnswer(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	status := 4
	cursor := issues.PriorityPageCursorOfForTest(displaymodel.IssueSummary{Key: "REF-1", Status: model.IssueStatuses[status-1], Rank: "U", CreatedAt: time.Now()})
	undecoded := map[string]string{
		"no base64":        "not a cursor!",
		"no JSON":          base64.RawURLEncoding.EncodeToString([]byte("rank U")),
		"no key":           base64.RawURLEncoding.EncodeToString([]byte(`{"s":4,"r":"U","c":"2026-12-06T00:00:00Z"}`)),
		"no status":        base64.RawURLEncoding.EncodeToString([]byte(`{"r":"U","c":"2026-12-06T00:00:00Z","k":"REF-1"}`)),
		"a status past 10": base64.RawURLEncoding.EncodeToString([]byte(`{"s":11,"r":"U","c":"2026-12-06T00:00:00Z","k":"REF-1"}`)),
		"a status of 0":    base64.RawURLEncoding.EncodeToString([]byte(`{"s":0,"r":"U","c":"2026-12-06T00:00:00Z","k":"REF-1"}`)),
	}
	type refusalCase struct{ name, target, message string }
	refusals := []refusalCase{
		{"after beside offset 3", "/api/v1/issues?advances=ref-p&limit=50&offset=3&after=" + cursor, "after and an offset of 3 name two starts of one page"},
		{"after beside a second advances id", "/api/v1/issues?advances=ref-p&advances=ref-q&limit=50&after=" + cursor, issues.PriorityPageAfterRefusedForTest},
		{"after beside a q search", "/api/v1/issues?advances=ref-p&q=word&limit=50&after=" + cursor, issues.PriorityPageAfterRefusedForTest},
		{"after beside advances=any", "/api/v1/issues?advances=any&limit=50&after=" + cursor, issues.PriorityPageAfterRefusedForTest},
		{"after at a past time", testserver.WithAsOf(t, "/api/v1/issues?advances=ref-p&limit=50&after="+cursor, apitest.DatabaseCut(t, database)), issues.PriorityPageAfterAtCutForTest},
		{"cursor", "/api/v1/issues?advances=ref-p&limit=50&cursor=" + cursor, "cursor is not a query parameter of GET /api/v1/issues"},
	}
	for name, value := range undecoded {
		refusals = append(refusals, refusalCase{"a cursor with " + name,
			"/api/v1/issues?advances=ref-p&limit=50&after=" + url.QueryEscape(value), issues.PriorityPageAfterUndecodedForTest})
	}
	refuse := func(refusal refusalCase) {
		t.Run(strings.ReplaceAll(refusal.name, " ", "_"), func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, refusal.target, nil, "alice")
			body := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
			if response.Code != http.StatusBadRequest || body.Code != "INVALID_QUERY" || !strings.Contains(body.Error, refusal.message) {
				t.Fatalf("%s: status=%d body=%.400s, want 400 INVALID_QUERY saying %q", refusal.target, response.Code, response.Body.String(), refusal.message)
			}
		})
	}
	for _, refusal := range refusals {
		refuse(refusal)
	}

	target := "/api/v1/issues?advances=ref-p&limit=50&after=" + cursor
	if admitted := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); admitted.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%.300s, want 200", target, admitted.Code, admitted.Body.String())
	}
	unrepresentable := map[string]string{
		"a NUL in its rank": base64.RawURLEncoding.EncodeToString([]byte(`{"s":4,"r":"U\u0000","c":"2026-12-06T00:00:00Z","k":"REF-1"}`)),
		"a NUL in its key":  base64.RawURLEncoding.EncodeToString([]byte(`{"s":4,"r":"U","c":"2026-12-06T00:00:00Z","k":"REF-\u00001"}`)),
	}
	for name, value := range unrepresentable {
		refuse(refusalCase{"a cursor with " + name,
			"/api/v1/issues?advances=ref-p&limit=50&after=" + url.QueryEscape(value), issues.PriorityPageAfterUndecodedForTest})
	}
}
