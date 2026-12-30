//go:build testhooks

package routes_test

import (
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func keepsItsAnswer(route core.ApiRouteForTest, request testserver.TourRequest, param string) bool {
	switch {
	case param == "session_id":
		return true
	case param == "id" && route.Pattern == "/api/v2/me/marks/{kind}/{id}":
		return request.Path["kind"] == "agent"
	case param == "owner" || param == "repo":
		return strings.HasSuffix(route.Pattern, "/app-installation") || strings.HasSuffix(route.Pattern, "/forward-merge") ||
			strings.HasSuffix(route.Pattern, "/snippet")
	}
	return false
}

func withQueryValue(query url.Values, key, value string) url.Values {
	with := url.Values{}
	for name, values := range query {
		with[name] = slices.Clone(values)
	}
	with.Add(key, value)
	return with
}

const (
	tourCICheckBroken   = ":::check{#c1 ci_check=\"go-test\"}\nThe server builds at the head.\n:::\n"
	tourAskBlockBroken  = "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n```\ncode\n```\n:::\n\nAfter.\n"
	tourMarkdownRefused = "<details>x</details>"
)

var tourStaleDocumentToken = "sha256:" + strings.Repeat("0", 64)

func withoutMembers(t *testing.T, body []byte, paths []string) json.RawMessage {
	t.Helper()
	if len(paths) == 0 {
		return body
	}
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode the answer %s: %v", body, err)
	}
	for _, path := range paths {
		value = withoutMember(value, strings.Split(path, "."))
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	return encoded
}

func withoutMember(value any, path []string) any {
	switch node := value.(type) {
	case map[string]any:
		if len(path) == 1 {
			delete(node, path[0])
		} else if child, held := node[path[0]]; held {
			node[path[0]] = withoutMember(child, path[1:])
		}
	case []any:
		if path[0] == "*" && len(path) > 1 {
			for index := range node {
				node[index] = withoutMember(node[index], path[1:])
			}
		}
	}
	return value
}

func withUndeclaredMember(t *testing.T, body any) any {
	t.Helper()
	if upload, ok := body.(apitest.TourUpload); ok {
		upload.Fields = maps.Clone(upload.Fields)
		if upload.Fields == nil {
			upload.Fields = map[string]string{}
		}
		upload.Fields["zz_undeclared"] = "1"
		return upload
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the request's body: %v", err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &members); err != nil {
		t.Fatalf("the step's body %s is no JSON object to add a member to", encoded)
	}
	members["zz_undeclared"] = json.RawMessage(`{"deep":[1]}`)
	return members
}

func TestATourDrainKeepsItsRelayAcrossLeafTestsAndAnUnownedHold(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	heldIssue := apitest.CreateInteractionIssue(t, handler, "HELD", "A tour drain behind an unowned publisher hold", "A spec")
	holder := uuid.New()
	var expires time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		insert into duty_holds (name, holder, expires_at)
		values ('dispatch-outbox', $1, clock_timestamp() + interval '6 seconds')
		returning expires_at
	`, holder).Scan(&expires); err != nil {
		t.Fatalf("write an unowned publisher hold: %v", err)
	}
	var unpublished int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where published_at is null`).Scan(&unpublished); err != nil {
		t.Fatalf("read the events the drain must publish: %v", err)
	}
	if unpublished == 0 {
		t.Fatal("the drain has no unpublished event, so the unowned hold would prove nothing")
	}
	testserver.AwaitRelayAndOutboxIdle(t, database)
	var publisher uuid.UUID
	var afterExpiry, replaced bool
	if err := database.Pool.QueryRow(t.Context(), `
		select clock_timestamp() >= $1, holder <> $2, holder
		from duty_holds where name = 'dispatch-outbox'
	`, expires, holder).Scan(&afterExpiry, &replaced, &publisher); err != nil {
		t.Fatalf("read the publisher's takeover: %v", err)
	}
	t.Run("takes over after the unowned hold lapses", func(t *testing.T) {
		if !afterExpiry || !replaced {
			t.Fatalf("the drain ended after the hold lapsed=%t, with another publisher holding=%t, want both", afterExpiry, replaced)
		}
		if unpublished := apitest.UnpublishedEvents(t, database, heldIssue.Key); unpublished != 0 {
			t.Fatalf("the held issue still has %d unpublished events", unpublished)
		}
	})
	t.Run("publishes the next leaf's events on the same relay", func(t *testing.T) {
		nextIssue := apitest.CreateInteractionIssue(t, handler, "NEXT", "The next tour leaf still has a publisher", "A spec")
		testserver.AwaitRelayAndOutboxIdle(t, database)
		if unpublished := apitest.UnpublishedEvents(t, database, nextIssue.Key); unpublished != 0 {
			t.Fatalf("the next issue still has %d unpublished events", unpublished)
		}
		var current uuid.UUID
		if err := database.Pool.QueryRow(t.Context(), `select holder from duty_holds where name = 'dispatch-outbox'`).Scan(&current); err != nil {
			t.Fatalf("read the next leaf's publisher: %v", err)
		}
		if current != publisher {
			t.Fatalf("the next leaf's publisher is %s, want the same publisher %s", current, publisher)
		}
	})
}
