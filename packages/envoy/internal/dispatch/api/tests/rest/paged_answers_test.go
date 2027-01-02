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

func pagedAnswers(t *testing.T) pagedList {
	t.Helper()
	handler, database, _, _ := testserver.NewInteractionServer(t, nil)
	spec := apitest.CreateInteractionIssue(t, handler, "TEST", "Reviewed often", "A spec").PrimaryArtifactID
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	id := func(number int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", number) }
	put := func(number int, event *int64, minute int) {
		t.Helper()
		apitest.SeedExec(t, database, fmt.Sprintf("review %d", number), `
			insert into artifact_reviews (id, artifact_id, version, state, kind, actor, event_seq, created_at)
			values ($1, $2, 1, 'approved', 'person', '{"kind":"user","id":"alice"}'::jsonb, $3, $4) on conflict (id) do nothing`,
			id(number), spec, event, start.Add(time.Duration(minute)*time.Minute))
	}
	leave := func(review string) {
		t.Helper()
		apitest.SeedExec(t, database, review+" leaves", `delete from artifact_reviews where id = $1`, review)
	}
	const first, last = 90, 91
	return pagedList{
		target: "/api/v2/answers?artifact=" + spec, id: "id", noHidden: "a reader sees every review of one artifact or none", leave: leave,
		send: func(target string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		},
		seed: func() {
			put(1, nil, 1)
			put(2, nil, 1)
			put(3, new(int64(1003)), 5)
			put(4, new(int64(1004)), 3)
			put(5, new(int64(1005)), 6)
			put(6, new(int64(1006)), 7)
			leave(id(first))
			leave(id(last))
		},
		join: func(atStart bool) {
			if atStart {
				put(first, nil, 0)
			} else {
				put(last, new(int64(1099)), 9)
			}
		},
	}
}
