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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type recordList struct {
	address, whole, member string
	judgesEachRank         bool
	record                 func(t *testing.T, db *store.Store, repo string, at time.Time, members []mergebot.Member)
}

var (
	stagingList = recordList{address: "/api/internal/merge-bot/staging", whole: "/api/v2/merge-bot/staging", member: "stagings", judgesEachRank: true, record: recordStaging}
	groupList   = recordList{address: "/api/internal/merge-bot/groups", whole: "/api/v2/merge-bot/groups", member: "groups", judgesEachRank: true, record: recordGroup}
	journalList = recordList{address: "/api/internal/merge-bot/journal", whole: "/api/v2/merge-bot/journal", member: "entries", record: recordRefusedMerge}

	targetReportList = recordList{address: "/api/internal/merge-bot/target-reports", whole: "/api/v2/merge-bot/target-reports", member: "batches"}

	recordLists = []recordList{stagingList, groupList, journalList}
)

func recordStaging(t *testing.T, db *store.Store, repo string, at time.Time, members []mergebot.Member) {
	t.Helper()
	staging := stagingDayRow(t, db, repo, at, members)
	for _, member := range members {
		apitest.SeedExec(t, db, "a departure", `insert into merge_bot_staging_left values ($1,$2,$3,$4,'','conflict',0,'file.go')`, repo, staging, member.Number, member.Head)
	}
}

func recordGroup(t *testing.T, db *store.Store, repo string, at time.Time, members []mergebot.Member) {
	t.Helper()
	group := mergebot.Group{
		Repo: repo, ID: uuid.Must(uuid.NewV7()), PassAt: at, Judgement: storetest.Judgement(t, db.Pool, at), BaseSHA: at.Format(time.RFC3339Nano),
		Members: members, Size: 4, Mode: mergebot.ModePrint,
	}
	if recorded, err := mergebotstore.New(db.Pool).RecordGroup(t.Context(), group); err != nil || !recorded {
		t.Fatalf("record a group: %t, %v", recorded, err)
	}
}

func recordRefusedMerge(t *testing.T, db *store.Store, repo string, at time.Time, members []mergebot.Member) {
	t.Helper()
	refusal, layers := "Pull Request is not mergeable", make([]map[string]any, len(members))
	for i, member := range members {
		refusal += " before " + member.Rank.IssueKey
		layers[i] = map[string]any{"number": member.Number, "head": member.Head, "commit": ""}
	}
	apitest.SeedExec(t, db, "a refused unit", `insert into merge_bot_merges
		(repo,staging,action,main_before,intended_at,posted_at,refused_kind,refused_reason,refused_at,failure_posted_at,stack_request,layers)
		values ($1,$2,'failure_posted','main',$3::timestamptz,$3::timestamptz,'github_refused',$4,$3::timestamptz,$3::timestamptz,'',$5)`,
		repo, stagingDayRow(t, db, repo, at, members), at, refusal, layers)
}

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
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	handler, db, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.New(day), Register: apptest.RegisterModules})
	at := func(hours int) time.Time { return day.Add(time.Duration(hours) * time.Hour) }
	for _, list := range recordLists {
		repo := "acme/" + list.member
		for i, hours := range []int{-3, -2, 0, 1, 1, 1, 5, 24} {
			list.record(t, db, repo, at(hours), []mergebot.Member{{Number: i + 1, Head: fmt.Sprintf("head-%d", i)}})
		}
		list.record(t, db, "acme/other-"+list.member, at(1), nil)
	}
	for i, hours := range []int{2, 1, 9, 3, 3, 2, 25, 25} {
		apitest.SeedExec(t, db, "the staging's end", `update merge_bot_stagings set ended_at=$2
			where repo='acme/stagings' and (members->0->>'number')::int=$1`, i+1, at(hours))
	}
	apitest.SeedExec(t, db, "a drained row", `insert into merge_bot_merges(repo,action,main_before,intended_at,drain_id,layers)
		values ('acme/entries','drained','',$1,'rollback-1','[]')`, at(6))
	alice := func(target string) *http.Request {
		return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
	}
	for _, read := range []struct {
		list         recordList
		query, other string
		total        int
	}{
		{stagingList, "?repo=acme/stagings&day=2026-12-07", "?repo=acme/stagings&day=2026-12-07&by=ended", 5},
		{stagingList, "?repo=acme/stagings&day=2026-12-07&by=ended", "?repo=acme/stagings&day=2026-12-07", 6},
		{groupList, "?repo=acme/groups&day=2026-12-07", "?repo=acme/groups&day=2026-12-08", 5},
		{journalList, "?repo=acme/entries&day=2026-12-07", "?repo=acme/entries&day=2026-12-07&drain_ids=true", 6},
		{journalList, "?repo=acme/entries&day=2026-12-07&drain_ids=true", "?repo=acme/entries&day=2026-12-07", 6},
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
			apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, read.list.address+read.other+"&page_token="+token, nil, "alice"),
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
		for _, list := range recordLists {
			apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, list.address+"?repo=acme/widgets&day=2026-12-07", nil, "alice"), http.StatusNotFound, "FEATURE_OFF")
		}
	})
}

// TestAPageOfTheMergeBotsRecordsJudgesAPullRequestByTheWholeDay reads records that rank one pull
// request by an issue of HUB's and by one of another project, each on a page of its own. Each page
// answers each person what the whole answer of the day does: where the other project is VAULT, which
// alice alone sees, and where it is GONE, which Dispatch does not hold. The journal judges no rank in
// the second case, and names its records to both.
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
			day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
			handler, db, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.New(day), Register: apptest.RegisterModules})
			apitest.SeedPeople(t, db, "alice", "bob")
			apitest.CreateTestProject(t, handler, "HUB")
			if other.key == "VAULT-1" {
				apitest.CreateTestProject(t, handler, "VAULT")
				apitest.SeedExec(t, db, "VAULT made private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
			}
			for _, list := range recordLists {
				repo := "acme/" + list.member
				for i, member := range []mergebot.Member{
					{Number: 7, Head: "head-seven", Rank: outsiderRank("HUB-1")}, {Number: 7, Head: "head-seven", Rank: outsiderRank(other.key)},
					{Number: 7, Head: "head-seven", Rank: outsiderRank("HUB-1")}, {Number: 8, Head: "head-eight", Rank: outsiderRank("HUB-2")},
				} {
					list.record(t, db, repo, day.Add(time.Duration(i)*time.Hour), []mergebot.Member{member})
				}
				for login, names := range other.names {
					names = names || other.key == "GONE-1" && !list.judgesEachRank
					as := func(target string) *http.Request {
						return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
					}
					query := "?repo=" + repo + "&day=2026-12-07"
					whole := list.wholeRecords(t, outsiderAnswer(t, handler, as(list.whole+query)))
					requireSameRecords(t, list.address+" as "+login, pagedRecords(t, handler, 1, list.address+query, as), whole)
					if named := strings.Contains(whole[0], "HUB-1"); named != names || !strings.Contains(whole[3], "HUB-2") {
						t.Errorf("%s as %s names HUB-1: %t, want %t, and HUB-2 after it: %s", list.whole, login, named, names, whole)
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
	for _, list := range recordLists {
		t.Run(list.address, func(t *testing.T) {
			database := storetest.Open(t)
			commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.New(at), Store: storetest.TracedStore(t, database, commitInSnapshot{commits}), Register: apptest.RegisterModules})
			writer, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
			apitest.SeedPeople(t, database, "alice", "bob")
			apitest.CreateTestProject(t, writer, "VAULT")
			bob := func(target string) *http.Request {
				return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "bob")
			}
			commits.Arm(func() {
				apitest.SeedExec(t, database, "VAULT made private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
				list.record(t, database, "acme/widgets", at, []mergebot.Member{{Number: 7, Head: "head-seven", Rank: outsiderRank("VAULT-1")}})
			})
			during := readRecordPage(t, handler, bob(list.address+"?repo=acme/widgets&day=2026-12-07"))
			if !commits.Fired() {
				t.Fatal("no record landed while the request read the caller's projects")
			}
			if during.Total != 0 || len(during.Items) != 0 {
				t.Errorf("the list answers a record that landed after it read the caller: %s", during.Items)
			}
			after := readRecordPage(t, handler, bob(list.address+"?repo=acme/widgets&day=2026-12-07"))
			if len(after.Items) != 1 || strings.Contains(string(after.Items[0]), "VAULT") {
				t.Errorf("the next request answers %s, want the record without the words of VAULT", after.Items)
			}
		})
	}
}
