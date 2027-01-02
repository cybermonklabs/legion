//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type recordList struct {
	address, whole, member string
}

var stagingList = recordList{address: "/api/internal/merge-bot/staging", whole: "/api/v2/merge-bot/staging", member: "stagings"}

type recordPage struct {
	Items []json.RawMessage `json:"items"`
	Total int               `json:"total"`
	Next  *string           `json:"next"`
}

func readRecordPage(t *testing.T, handler http.Handler, request *http.Request) recordPage {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s, want 200", request.URL, response.Code, response.Body)
	}
	page := apitest.DecodeBody[recordPage](t, response)
	if page.Items == nil {
		t.Fatalf("GET %s answers null for its items: %s", request.URL, response.Body)
	}
	return page
}

func pagedRecords(t *testing.T, handler http.Handler, limit int, address string, request func(target string) *http.Request) []string {
	t.Helper()
	records := []string{}
	target := fmt.Sprintf("%s&limit=%d", address, limit)
	for {
		page := readRecordPage(t, handler, request(target))
		for _, item := range page.Items {
			records = append(records, string(item))
		}
		if page.Next == nil {
			if len(records) != page.Total {
				t.Errorf("the pages of %s hold %d records, and the total is %d", address, len(records), page.Total)
			}
			return records
		}
		if len(page.Items) != limit {
			t.Fatalf("%s holds %d records and names a next page, want %d on each page but the last", target, len(page.Items), limit)
		}
		if *page.Next == target {
			t.Fatalf("%s names itself as its next page", target)
		}
		target = *page.Next
	}
}

func (list recordList) wholeRecords(t *testing.T, answer string) []string {
	t.Helper()
	var members map[string]json.RawMessage
	var rows []json.RawMessage
	if err := json.Unmarshal([]byte(answer), &members); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(members[list.member], &rows); err != nil {
		t.Fatalf("%s has no list %s: %v", list.whole, list.member, err)
	}
	records := make([]string, len(rows))
	for i, row := range rows {
		records[i] = string(row)
	}
	return records
}

func requireSameRecords(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: the pages hold\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestTheMergeBotsRecordListsPageTheRecordsOfTheWholeAnswer(t *testing.T) {
	t.Parallel()
	handler, db, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	at := func(hours int) time.Time { return day.Add(time.Duration(hours) * time.Hour) }
	for i, hours := range []struct{ started, ended int }{{-3, 2}, {-2, 1}, {0, 9}, {1, 3}, {1, 3}, {1, 2}, {5, 25}} {
		staging := stagingDayRow(t, db, "acme/widgets", at(hours.started), []mergebot.Member{{Number: i + 1, Head: fmt.Sprintf("head-%d", i)}})
		apitest.SeedExec(t, db, "the staging's end", `update merge_bot_stagings set ended_at=$2 where id=$1`, staging, at(hours.ended))
		apitest.SeedExec(t, db, "a departure", `insert into merge_bot_staging_left values ('acme/widgets',$1,$2,$3,'','conflict',0,'file.go')`, staging, i+1, fmt.Sprintf("head-%d", i))
	}
	stagingDayRow(t, db, "acme/widgets", at(24), nil)
	stagingDayRow(t, db, "acme/other", at(1), nil)
	alice := func(target string) *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
	}
	for _, read := range []struct {
		list         recordList
		query, other string
		total        int
	}{
		{stagingList, "?repo=acme/widgets&day=2026-12-07", "&by=ended", 5},
		{stagingList, "?repo=acme/widgets&day=2026-12-07&by=ended", "&by=started", 6},
	} {
		t.Run(read.list.address+read.query, func(t *testing.T) {
			address := read.list.address + read.query
			whole := read.list.wholeRecords(t, outsiderAnswer(t, handler, alice(read.list.whole+read.query)))
			if len(whole) != read.total {
				t.Fatalf("%s holds %d records, want %d", read.list.whole, len(whole), read.total)
			}
			for _, limit := range []int{1, 2, read.total, read.total + 1} {
				requireSameRecords(t, fmt.Sprintf("limit=%d", limit), pagedRecords(t, handler, limit, address, alice), whole)
			}
			if count := readRecordPage(t, handler, alice(address+"&limit=0")); len(count.Items) != 0 || count.Total != read.total || count.Next != nil {
				t.Errorf("limit=0 answers %+v, want the total %d alone", count, read.total)
			}
			next := readRecordPage(t, handler, alice(address+"&limit=1")).Next
			_, token, _ := strings.Cut(*next, "page_token=")
			apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, strings.Replace(address, "&by=ended", "", 1)+read.other+"&page_token="+token, nil, "alice"),
				http.StatusBadRequest, "PAGE_TOKEN_FILTERS")
			apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, address+"&page_token=none", nil, "alice"), http.StatusBadRequest, "PAGE_TOKEN_INVALID")
			for _, bad := range []struct {
				target, login, code string
				status              int
			}{
				{address, "", "NO_IDENTITY", http.StatusUnauthorized},
				{address + "&limit=201", "alice", "INVALID_INPUT", http.StatusBadRequest},
				{address + "&nope=1", "alice", "QUERY_KEY_UNKNOWN", http.StatusBadRequest},
				{read.list.address + "?repo=acme&day=2026-12-07", "alice", "INVALID_REPOSITORY", http.StatusBadRequest},
			} {
				apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, bad.target, nil, bad.login), bad.status, bad.code)
			}
		})
	}
	t.Run("a Dispatch with no merge bot records", func(t *testing.T) {
		handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{NoMergeBot: true, Register: apptest.RegisterModules})
		for _, list := range []recordList{stagingList} {
			apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, list.address+"?repo=acme/widgets&day=2026-12-07", nil, "alice"), http.StatusNotFound, "FEATURE_OFF")
		}
	})
}

// TestAPageOfTheMergeBotsRecordsJudgesAPullRequestByTheWholeDay reads records that rank one pull
// request by an issue of HUB's and by one of another project, each on a page of its own. Each page
// answers each person what the whole answer of the day does: where the other project is VAULT, which
// alice alone sees, and where it is GONE, which Dispatch does not hold. So does each page of the
// stagings that ended on the day, where the staging of the other project started on the day before.
func TestAPageOfTheMergeBotsRecordsJudgesAPullRequestByTheWholeDay(t *testing.T) {
	t.Parallel()
	for _, other := range []struct {
		key   string
		names map[string]bool
	}{
		{"VAULT-1", map[string]bool{"alice": true, "bob": false}},
		{"GONE-1", map[string]bool{"alice": false, "bob": false}},
	} {
		t.Run(other.key, func(t *testing.T) {
			t.Parallel()
			handler, db, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
			apitest.SeedPeople(t, db, "alice", "bob")
			apitest.CreateTestProject(t, handler, "HUB")
			if other.key == "VAULT-1" {
				apitest.CreateTestProject(t, handler, "VAULT")
				apitest.SeedExec(t, db, "VAULT made private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
			}
			day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
			for i, key := range []string{"HUB-1", other.key, "HUB-1"} {
				stagingDayRow(t, db, "acme/widgets", day.Add(time.Duration(i)*time.Hour), []mergebot.Member{
					{Number: 7, Head: "head-seven", Rank: outsiderRank(key)}, {Number: 8, Head: "head-eight", Rank: outsiderRank("HUB-2")}})
			}
			for _, staging := range []struct {
				key            string
				started, ended time.Duration
			}{{"HUB-1", time.Hour, 2 * time.Hour}, {other.key, -time.Hour, 3 * time.Hour}} {
				id := stagingDayRow(t, db, "acme/ended", day.Add(staging.started), []mergebot.Member{
					{Number: 7, Head: "head-seven", Rank: outsiderRank(staging.key)}, {Number: 8, Head: "head-eight", Rank: outsiderRank("HUB-2")}})
				apitest.SeedExec(t, db, "the staging's end", `update merge_bot_stagings set ended_at=$2 where id=$1`, id, day.Add(staging.ended))
			}
			for _, read := range []struct {
				list  recordList
				query string
				total int
			}{
				{stagingList, "?repo=acme/widgets&day=2026-12-07", 3},
				{stagingList, "?repo=acme/ended&day=2026-12-07&by=ended", 2},
			} {
				for login, names := range other.names {
					as := func(target string) *http.Request {
						return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
					}
					whole := read.list.wholeRecords(t, outsiderAnswer(t, handler, as(read.list.whole+read.query)))
					if len(whole) != read.total {
						t.Fatalf("%s%s holds %d records, want %d", read.list.whole, read.query, len(whole), read.total)
					}
					requireSameRecords(t, read.list.address+read.query+" as "+login, pagedRecords(t, handler, 1, read.list.address+read.query, as), whole)
					if named := strings.Contains(whole[0], "HUB-1"); named != names || !strings.Contains(whole[0], "HUB-2") {
						t.Errorf("%s%s as %s names HUB-1: %t, want %t, and HUB-2 beside it: %s", read.list.whole, read.query, login, named, names, whole[0])
					}
				}
			}
		})
	}
}

type commitInSnapshot struct{ *storetest.CommitBetweenReads }

func (c commitInSnapshot) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if conn.PgConn().TxStatus() != 'T' {
		return ctx
	}
	return c.CommitBetweenReads.TraceQueryStart(ctx, conn, data)
}

// TestTheMergeBotsRecordListsReadTheCallerAndTheRecordsTogether commits a record between the read of
// the caller's projects and the read of the records, in the transaction order of a project that changes
// its visibility as the record lands. The list answers the records of the moment at which it read the
// caller, and the next request reads both anew. The record lands after a read inside a transaction, since
// the route's gate reads the caller's projects before the handler opens its snapshot.
func TestTheMergeBotsRecordListsReadTheCallerAndTheRecordsTogether(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	for _, read := range []struct {
		list   recordList
		query  string
		record func(t *testing.T, db *store.Store)
	}{
		{stagingList, "?repo=acme/widgets&day=2026-12-07", func(t *testing.T, db *store.Store) {
			stagingDayRow(t, db, "acme/widgets", at, []mergebot.Member{{Number: 7, Head: "head-seven", Rank: outsiderRank("VAULT-1")}})
		}},
	} {
		t.Run(read.list.address, func(t *testing.T) {
			database := storetest.Open(t)
			commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commitInSnapshot{commits}), Register: apptest.RegisterModules})
			writer, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
			apitest.SeedPeople(t, database, "alice", "bob")
			apitest.CreateTestProject(t, writer, "VAULT")
			bob := func(target string) *http.Request {
				return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "bob")
			}
			commits.Arm(func() {
				apitest.SeedExec(t, database, "VAULT made private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
				read.record(t, database)
			})
			during := readRecordPage(t, handler, bob(read.list.address+read.query))
			if !commits.Fired() {
				t.Fatal("no record landed while the request read the caller's projects")
			}
			if during.Total != 0 || len(during.Items) != 0 {
				t.Errorf("the list answers a record that landed after it read the caller: %s", during.Items)
			}
			after := readRecordPage(t, handler, bob(read.list.address+read.query))
			if len(after.Items) != 1 || strings.Contains(string(after.Items[0]), "VAULT") {
				t.Errorf("the next request answers %s, want the record without the words of VAULT", after.Items)
			}
		})
	}
}
