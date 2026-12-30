//go:build testhooks

package access_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestCompatibilityClaimReleaseRepeatKeepsANewClaimOnlyWhenKeyed(t *testing.T) {
	t.Parallel()
	t.Run("v2-keyed-replay-keeps-new-claim", func(t *testing.T) {
		tour := testserver.NewRouteTour(t)
		issue := tour.Issue(t)
		path := "/api/v2/issues/" + issue.Key + "/claim"
		claim := func(login string) {
			t.Helper()
			apitest.RequireTaken(t, "claim "+issue.Key+" as "+login,
				apitest.DispatchRequest(t, tour.Handler, http.MethodPut, path, map[string]any{}, login), http.StatusOK)
		}
		release := func(key string) *http.Request {
			request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodDelete, path, nil, "", ""), "alice")
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			return request
		}
		claim("alice")
		key := uuid.NewString()
		first := apitest.ServeAnswer(t, tour.Handler, release(key))
		apitest.RequireTaken(t, "release the original v2 claim", first, http.StatusOK)
		if apitest.Replayed(first) || apitest.DecodeBody[core.ClaimAnswerForTest](t, first).Claim != nil {
			t.Fatalf("the first v2 release answered replayed=%t, body=%s", apitest.Replayed(first), first.Body)
		}
		claim("bob")
		beforeReleases := tour.EventCount(t, issue.Key, "issue.released")
		beforeEvents := tour.EventsBesideReceipts(t)
		again := apitest.ServeAnswer(t, tour.Handler, release(key))
		apitest.RequireTaken(t, "replay the keyed v2 release", again, http.StatusOK)
		var held *model.Actor
		if err := tour.Database.Pool.QueryRow(t.Context(), `select claimed_by from issues where key = $1`, issue.Key).Scan(&held); err != nil {
			t.Fatalf("read the claim after the v2 replay: %v", err)
		}
		if held == nil || held.Kind != "user" || held.ID != "bob" || !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
			t.Fatalf("the keyed v2 release altered the new claim or saved answer: claim=%+v, replayed=%t, first=%s, again=%s",
				held, apitest.Replayed(again), first.Body, again.Body)
		}
		if after := tour.EventCount(t, issue.Key, "issue.released"); after != beforeReleases {
			t.Fatalf("the keyed v2 release appended %d issue.released events, want none", after-beforeReleases)
		}
		if after := tour.EventsBesideReceipts(t); after != beforeEvents {
			t.Fatalf("the keyed v2 release appended %d events, want none", after-beforeEvents)
		}
	})

	t.Run("v1-unkeyed-repeat-is-fresh-noop-with-current-viewer-projection", func(t *testing.T) {
		tour := testserver.NewRouteTour(t)
		privProject := tour.Project(t)
		pubProject := tour.Project(t)
		parentResp := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": privProject, "title": "Parent in project turning private", "priority": 1}, "alice")
		apitest.RequireTaken(t, "create the parent issue", parentResp, http.StatusCreated)
		parent := apitest.DecodeBody[apitest.TourIssue](t, parentResp)
		testserver.AwaitSettled(t, tour.Database, parent.Document)

		childResp := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": pubProject, "title": "Child before title change", "parent": parent.Key}, "alice")
		apitest.RequireTaken(t, "create the child issue", childResp, http.StatusCreated)
		child := apitest.DecodeBody[apitest.TourIssue](t, childResp)
		testserver.AwaitSettled(t, tour.Database, child.Document)

		path := "/api/v1/issues/" + child.Key + "/claim"
		claim := func(login string) {
			t.Helper()
			apitest.RequireTaken(t, "claim "+child.Key+" as "+login,
				apitest.DispatchRequest(t, tour.Handler, http.MethodPost, path, map[string]any{}, login), http.StatusOK)
		}
		release := func(login, key string) *http.Request {
			request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodDelete, path, nil, "", ""), login)
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			return request
		}
		claim("bob")
		key := uuid.NewString()
		first := apitest.ServeAnswer(t, tour.Handler, release("bob", key))
		apitest.RequireTaken(t, "release the original v1 claim", first, http.StatusOK)
		firstAnswer := apitest.DecodeBody[core.ClaimAnswerForTest](t, first)
		if apitest.Replayed(first) || firstAnswer.Claim != nil || firstAnswer.Parent == nil || *firstAnswer.Parent != parent.Key ||
			firstAnswer.ResolvedPriority == nil || *firstAnswer.ResolvedPriority != 1 {
			t.Fatalf("the initial v1 release answered replayed=%t, body=%s", apitest.Replayed(first), first.Body)
		}

		apitest.AccessWrite(t, tour.Database, "hide the parent project from bob", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, api.ServerDepsForTest(tour.Served).Events, privProject,
				model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
		apitest.RequireTaken(t, "update the visible child title",
			apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/issues/"+child.Key,
				map[string]any{"title": "Child after parent turned private"}, "alice"), http.StatusOK)

		beforeReleases := tour.EventCount(t, child.Key, "issue.released")
		beforeEvents := tour.EventsBesideReceipts(t)
		var beforeSeq int
		if err := tour.Database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, child.Key).Scan(&beforeSeq); err != nil {
			t.Fatalf("read the child sequence before the unkeyed repeat: %v", err)
		}

		noop := apitest.ServeAnswer(t, tour.Handler, release("bob", key))
		apitest.RequireTaken(t, "repeat the unkeyed v1 release while unclaimed", noop, http.StatusOK)
		noopAnswer := apitest.DecodeBody[core.ClaimAnswerForTest](t, noop)
		if apitest.Replayed(noop) || noopAnswer.Claim != nil || noopAnswer.Title != "Child after parent turned private" ||
			noopAnswer.Parent != nil || noopAnswer.PriorityFrom != nil ||
			noopAnswer.ResolvedPriority == nil || *noopAnswer.ResolvedPriority != 1 ||
			strings.Contains(noop.Body.String(), parent.Key) {
			t.Fatalf("the unkeyed v1 no-op did not project the current viewer: replayed=%t, body=%s", apitest.Replayed(noop), noop.Body)
		}
		var afterSeq int
		var held *model.Actor
		if err := tour.Database.Pool.QueryRow(t.Context(), `select last_seq, claimed_by from issues where key = $1`, child.Key).Scan(&afterSeq, &held); err != nil {
			t.Fatalf("read the child after the unkeyed no-op: %v", err)
		}
		if afterSeq != beforeSeq || held != nil || tour.EventCount(t, child.Key, "issue.released") != beforeReleases || tour.EventsBesideReceipts(t) != beforeEvents {
			t.Fatalf("the unkeyed v1 no-op changed stored state: seq %d->%d, claim=%+v", beforeSeq, afterSeq, held)
		}

		claim("bob")
		beforeReleases = tour.EventCount(t, child.Key, "issue.released")
		again := apitest.ServeAnswer(t, tour.Handler, release("bob", key))
		apitest.RequireTaken(t, "repeat the unkeyed v1 release over a new claim", again, http.StatusOK)
		if err := tour.Database.Pool.QueryRow(t.Context(), `select claimed_by from issues where key = $1`, child.Key).Scan(&held); err != nil {
			t.Fatalf("read the claim after the unkeyed v1 repeat: %v", err)
		}
		if held != nil || apitest.Replayed(again) || apitest.DecodeBody[core.ClaimAnswerForTest](t, again).Claim != nil ||
			strings.Contains(again.Body.String(), parent.Key) {
			t.Fatalf("the unkeyed v1 repeat did not release the new claim cleanly: claim=%+v, replayed=%t, body=%s", held, apitest.Replayed(again), again.Body)
		}
		if after := tour.EventCount(t, child.Key, "issue.released"); after != beforeReleases+1 {
			t.Fatalf("the unkeyed v1 repeat appended %d issue.released events, want 1", after-beforeReleases)
		}
	})
}
