//go:build testhooks

package rest_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// pagedAnswers lists the reviews of an artifact and the declines of an ask, since each order goes with one of the two.
func pagedAnswers(t *testing.T) pagedList {
	t.Helper()
	handler, database, _, _ := testserver.NewInteractionServer(t, nil)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Reviewed and declined often", "A spec")
	spec, ask := issue.PrimaryArtifactID, apitest.CreateChangeableAsk(t, handler, issue.Key).ID
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	id := func(number int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", number) }
	put := func(number int, event *int64, minute int) {
		t.Helper()
		apitest.SeedExec(t, database, fmt.Sprintf("review %d", number), `
			insert into artifact_reviews (id, artifact_id, version, state, kind, actor, event_seq, created_at)
			values ($1, $2, 1, 'approved', 'person', '{"kind":"user","id":"alice"}'::jsonb, $3, $4) on conflict (id) do nothing`,
			id(number), spec, event, start.Add(time.Duration(minute)*time.Minute))
	}
	event := func(number int) int64 { return int64(9000 + number) }
	decline := func(number int, at time.Duration) {
		t.Helper()
		payload, err := json.Marshal(map[string]any{"id": ask, "resolution": model.AskResolution{
			Kind: model.AskResolutionDeclined, Reason: "Not mine to say.", Actor: model.Actor{Kind: "user", ID: "alice"}, At: start.Add(at),
		}})
		if err != nil {
			t.Fatal(err)
		}
		apitest.SeedExec(t, database, fmt.Sprintf("decline %d", number), `
			insert into events (id, issue_key, seq, type, actor, payload, notify)
			values ($1::bigint, $2, $1::bigint, 'ask.resolved', '{"kind":"user","id":"alice"}'::jsonb, $3::jsonb, false) on conflict (id) do nothing`,
			event(number), issue.Key, payload)
	}
	leave := func(answer string) {
		t.Helper()
		apitest.SeedExec(t, database, answer+" leaves as a review", `delete from artifact_reviews where id::text = $1`, answer)
		apitest.SeedExec(t, database, answer+" leaves as a decline", `delete from events where id::text = $1`, answer)
	}
	const first, last = 90, 91
	return pagedList{
		target: "/api/v2/answers?artifact=" + spec, id: "id", noHidden: "a reader sees every review of one artifact or none", leave: leave,
		send: func(target string) *httptest.ResponseRecorder {
			if strings.Contains(target, "created_at") {
				target = strings.Replace(target, "artifact="+spec, "ask="+ask, 1)
			}
			return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		},
		seed: func() {
			put(1, nil, 1)
			put(2, nil, 1)
			put(3, new(int64(1003)), 5)
			put(4, new(int64(1004)), 3)
			put(5, new(int64(1005)), 6)
			put(6, new(int64(1006)), 7)
			decline(1, time.Minute)
			decline(2, 2*time.Minute+100)
			decline(3, 2*time.Minute+200)
			decline(4, 3*time.Minute)
			decline(5, 4*time.Minute)
			for _, number := range []int{first, last} {
				leave(id(number))
				leave(strconv.FormatInt(event(number), 10))
			}
		},
		join: func(atStart bool) {
			if atStart {
				put(first, nil, 0)
				decline(first, 0)
			} else {
				put(last, new(int64(1099)), 9)
				decline(last, 9*time.Minute)
			}
		},
	}
}
