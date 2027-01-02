//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AddRows(pagedLists, "pagedLists", map[string]func(t *testing.T) pagedList{
	"/api/v2/results": pagedResults,
})

func pagedResults(t *testing.T) pagedList {
	t.Helper()
	handler, database, deps, _ := testserver.NewInteractionServer(t, nil)
	issue := testserver.IssueInRepository(t, handler, "PAGE", "acme/widgets", "Holds the checks").Key
	hiddenIssue := testserver.IssueInRepository(t, handler, "VAULT", "acme/vault", "Records a result of them").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md",
		apitest.CheckStatesBlock("k1", "", "The list is read.")+apitest.CheckStatesBlock("k2", "", "Another check."))
	recorded := testserver.RecordStored(t, handler, issue, "k2", apitest.HeadCommit).ID
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	id := func(number int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", number) }
	put := func(number, minute int, recordedBy string) {
		t.Helper()
		apitest.SeedExec(t, database, "result "+id(number), `
			insert into check_results
			select (jsonb_populate_record(r, jsonb_build_object('id', $2::text, 'issue_key', $3::text, 'check_block_id', 'k1',
				'event_seq', null, 'created_at', $4::timestamptz, 'recorded_at', $4::timestamptz))).*
			from check_results r where r.id = $1::uuid
			on conflict (id) do update set check_block_id = excluded.check_block_id`,
			recorded, id(number), recordedBy, start.Add(time.Duration(minute)*time.Minute))
	}
	leave := func(id string) {
		t.Helper()
		apitest.SeedExec(t, database, id+" leaves", `update check_results set check_block_id = 'k2' where id = $1::uuid`, id)
	}
	as := func(login string) func(string) *httptest.ResponseRecorder {
		return func(target string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
		}
	}
	const hidden, oldest, newest = 3, 90, 91
	return pagedList{
		target: "/api/v2/results?check=k1&issue=" + issue, id: "id", hidden: id(hidden),
		send: as("bob"), sendAll: as("alice"), leave: leave,
		seed: func() {
			apitest.SeedExec(t, database, "no result is taken back", `delete from check_result_retractions`)
			for number, minute := range map[int]int{1: 1, 2: 2, 4: 2, 5: 3, 6: 4, 7: 5} {
				put(number, minute, issue)
			}
			put(hidden, 2, hiddenIssue)
			leave(id(oldest))
			leave(id(newest))
		},
		join: func(atStart bool) {
			if atStart {
				put(newest, 9, issue)
			} else {
				put(oldest, 0, issue)
			}
		},
		change: map[string]func(string, bool){
			"retraction": func(id string, _ bool) {
				apitest.SeedExec(t, database, id+" is taken back", `
					insert into check_result_retractions (result_id, reason, actor) values ($1::uuid, 'It read the wrong input.', '{"kind":"user","id":"alice"}')`, id)
			},
		},
	}
}
