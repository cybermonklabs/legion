//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func askAnsweredAt(t *testing.T, handler http.Handler, key, askID string, at time.Time) time.Time {
	t.Helper()
	for _, event := range apitest.IssueEventsOfType(t, handler, key, "ask.answered") {
		var payload struct {
			ID     string          `json:"id"`
			Answer model.AskAnswer `json:"answer"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode ask.answered payload %s: %v", event.Payload, err)
		}
		if payload.ID == askID && payload.Answer.At.Equal(at) {
			return event.CreatedAt
		}
	}
	t.Fatalf("no ask.answered event for ask %s carries the answer at %s", askID, at.Format(time.RFC3339Nano))
	return time.Time{}
}

func databaseClockAhead(t *testing.T, database *store.Store, ahead time.Duration) *store.Store {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, fmt.Sprintf(
		`create function public.now() returns timestamptz language sql stable as $$ select pg_catalog.now() + interval '%d seconds' $$`,
		int64(ahead/time.Second))); err != nil {
		t.Fatalf("create the shadowing now(): %v", err)
	}
	shadowed := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "public, pg_catalog"
	})
	var skew int64
	if err := shadowed.Pool.QueryRow(ctx, `select extract(epoch from now() - pg_catalog.now())::bigint`).Scan(&skew); err != nil {
		t.Fatalf("read the shadowed clock: %v", err)
	}
	if skew != int64(ahead/time.Second) {
		t.Fatalf("the shadowed clock reads %d s ahead, want %v", skew, ahead)
	}
	return shadowed
}

func TestAClaimTakesItsTimeFromTheDatabase(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	key := testserver.ClaimIssueKey(t, handler, "todo")

	claimed := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{}, "alice")
	if claimed.Code != http.StatusOK {
		t.Fatalf("claim: status=%d body=%s", claimed.Code, claimed.Body.String())
	}
	answer := apitest.DecodeBody[struct {
		UpdatedAt time.Time `json:"updated_at"`
		Claim     *struct {
			At time.Time `json:"at"`
		} `json:"claim"`
	}](t, claimed)
	if answer.Claim == nil {
		t.Fatalf("claim answer holds no claim: %s", claimed.Body.String())
	}
	if !answer.Claim.At.Equal(answer.UpdatedAt) {
		t.Errorf("claim.at %s, updated_at %s: want the one transaction time both are stamped with",
			answer.Claim.At.Format(time.RFC3339Nano), answer.UpdatedAt.Format(time.RFC3339Nano))
	}
	events := apitest.IssueEventsOfType(t, handler, key, "issue.claimed")
	if len(events) != 1 || !events[0].CreatedAt.Equal(answer.Claim.At) {
		t.Errorf("issue.claimed events %+v, want one created at the claim's %s", events, answer.Claim.At.Format(time.RFC3339Nano))
	}
}

func TestAnAnswerTakesItsTimeFromTheDatabase(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answer on the database clock", "A spec")
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)

	first := apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Ship", nil)
	if first.Answer == nil {
		t.Fatal("first answer is missing")
	}
	if at := askAnsweredAt(t, handler, issue.Key, ask.ID, first.Answer.At); !at.Equal(first.Answer.At) {
		t.Errorf("first answer at %s, its ask.answered created at %s: want the one transaction time",
			first.Answer.At.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
	}
	firstAt := apiform.Timestamp(first.Answer.At)
	changed := apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Hold", &firstAt)
	if changed.Answer == nil || !changed.Answer.At.After(first.Answer.At) {
		t.Fatalf("changed answer %#v, want one after the first", changed.Answer)
	}
	if at := askAnsweredAt(t, handler, issue.Key, ask.ID, changed.Answer.At); !at.Equal(changed.Answer.At) {
		t.Errorf("changed answer at %s, its ask.answered created at %s: want the one transaction time",
			changed.Answer.At.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
	}
}

func TestACarriedApprovalAnswerTakesItsTimeFromTheDatabase(t *testing.T) {
	t.Parallel()
	handler := testserver.ApprovalCarryHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Carry on the database clock", "Context\n")
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "Context", "Context, revised", 2)
	request := apitest.RequestApproval(t, handler, issue.PrimaryArtifactID)

	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "Context, revised", "Context", 3)
	apitest.RequireReviewCarriedWith(t, handler, issue.PrimaryArtifactID, 3, 1, apitest.RestoreSentence(1), &request.ID)
	answered := testserver.ReadBlockAsk(t, handler, request.ID)
	if answered.State != "answered" || answered.Answer == nil {
		t.Fatalf("request after the carry = state %q answer %#v, want answered", answered.State, answered.Answer)
	}
	if at := askAnsweredAt(t, handler, issue.Key, request.ID, answered.Answer.At); !at.Equal(answered.Answer.At) {
		t.Errorf("carried answer at %s, its ask.answered created at %s: want the one transaction time",
			answered.Answer.At.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
	}
}

func TestASnoozeIsInTheFutureByTheDatabasesClock(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "Snooze on the database clock", "A spec")
	askID := apitest.CreateSnoozeAsk(t, handler, "/api/v1/issues/"+issue.Key+"/asks", "Issue question")

	ahead := deps
	ahead.Store = databaseClockAhead(t, database, 24*time.Hour)
	snoozing := testserver.DirectServer(ahead)
	snoozes := http.NewServeMux()
	snoozes.HandleFunc("PUT /api/v1/me/asks/{id}/snooze", func(w http.ResponseWriter, r *http.Request) {
		api.ServerAskRoutesForTest(snoozing).PutSnooze(w, testserver.WithAdmittedCaller(t, snoozing, r))
	})

	hostNow := testserver.DatabaseNow(t, database.Pool).UTC()
	for _, probe := range []struct {
		name   string
		askID  string
		until  time.Time
		status int
		code   string
	}{
		{"an hour out by this host, past by the database", askID, hostNow.Add(time.Hour), http.StatusBadRequest, "SNOOZE_INPUT"},
		{"an ask that does not exist", "00000000-0000-4000-8000-000000000000", hostNow.Add(48 * time.Hour), http.StatusNotFound, "NOT_FOUND"},
		{"two days out", askID, hostNow.Add(48 * time.Hour), http.StatusOK, ""},
	} {
		response := apitest.DispatchRequest(t, snoozes, http.MethodPut, "/api/v1/me/asks/"+probe.askID+"/snooze",
			map[string]any{"snoozed_until": probe.until.Format(time.RFC3339Nano)}, "alice")
		if response.Code != probe.status {
			t.Errorf("snooze %s: status=%d body=%s, want %d", probe.name, response.Code, response.Body.String(), probe.status)
			continue
		}
		if probe.code != "" {
			if got := apitest.DecodeBody[struct {
				Code string `json:"code"`
			}](t, response); got.Code != probe.code {
				t.Errorf("snooze %s: code=%q, want %q", probe.name, got.Code, probe.code)
			}
			continue
		}
		if stored := apitest.DecodeBody[askroutes.UserAskSnooze](t, response); !apitest.ParseTimestamp(t, stored.SnoozedUntil).Equal(probe.until) {
			t.Errorf("snooze %s: stored %s, want %s", probe.name, stored.SnoozedUntil, probe.until.Format(time.RFC3339Nano))
		}
	}
}
