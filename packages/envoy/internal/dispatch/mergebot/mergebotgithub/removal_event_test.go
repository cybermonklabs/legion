package mergebotgithub_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

func TestRemovalEventUsesTheWholeExactGroupTimeline(t *testing.T) {
	for _, tc := range []struct {
		name, reason, sha string
		duplicate         bool
		want              bool
	}{
		{name: "failed checks exact group", reason: "failed_checks", sha: group, want: true},
		{name: "manual exact group", reason: "manual", sha: group, want: true},
		{name: "another group", reason: "failed_checks", sha: other},
		{name: "null group", reason: "failed_checks"},
		{name: "ambiguous group", reason: "failed_checks", sha: group, duplicate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pages := 0
			reads := auditReads(t, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/graphql" {
					return false
				}
				var request struct {
					Query     string
					Variables map[string]any
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Fatal(err)
				}
				if request.Variables["number"] != float64(7) {
					t.Errorf("wrong PR variable: %v", request.Variables)
				}
				pages++
				if pages == 1 {
					_, _ = fmt.Fprint(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"nodes":[],"pageInfo":{"hasNextPage":true,"endCursor":"next"}}}}}}`)
					return true
				}
				if request.Variables["after"] != "next" {
					t.Errorf("pagination did not continue: %v", request.Variables)
				}
				before := "null"
				if tc.sha != "" {
					before = fmt.Sprintf(`{"oid":%q}`, tc.sha)
				}
				node := fmt.Sprintf(`{"__typename":"RemovedFromMergeQueueEvent","id":"event","createdAt":"2026-12-04T19:16:03Z","reason":%q,"beforeCommit":%s}`, tc.reason, before)
				if tc.duplicate {
					node += "," + node
				}
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"nodes":[%s],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}}`, node)
				return true
			})
			event, found, err := reads.RemovalEvent(t.Context(), repo, 7, group)
			if err != nil || found != tc.want || pages != 2 {
				t.Fatalf("removal event=%+v found=%t pages=%d error=%v; want found=%t", event, found, pages, err, tc.want)
			}
			if found && (event.Reason != tc.reason || !event.At.Equal(time.Date(2026, 12, 4, 19, 16, 3, 0, time.UTC))) {
				t.Fatalf("event lost authoritative fields: %+v", event)
			}
		})
	}
}

func TestRemovalTimelineReadFailureIsNotMissingEvidence(t *testing.T) {
	for _, answer := range []string{`{"errors":[{"message":"denied"}]}`, `{"data":{"repository":null}}`, `{"data":{"repository":{"pullRequest":{"timelineItems":{"nodes":[],"pageInfo":{"hasNextPage":true,"endCursor":null}}}}}}`} {
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			reads := auditReads(t, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/graphql" {
					return false
				}
				_, _ = fmt.Fprint(w, answer)
				return true
			})
			if _, found, err := reads.RemovalEvent(t.Context(), repo, 7, group); err == nil || found {
				t.Fatalf("unread timeline became definite no-event evidence: found=%t error=%v", found, err)
			}
		})
	}
}

// Both readers of a pull request's removal timeline, the exact-group one and the one after an
// enqueue intent, walk it alike: they follow its pages to an event on the second, and refuse a
// continuation cursor that is missing or repeated rather than answer that no event exists.
func TestBothRemovalSelectorsWalkTheTimelineAlike(t *testing.T) {
	event := fmt.Sprintf(`{"__typename":"RemovedFromMergeQueueEvent","id":"R1","createdAt":"2026-12-04T19:16:03Z","reason":"FAILED_CHECKS","beforeCommit":{"oid":%q}}`, group)
	for _, tc := range []struct {
		name, second string
		found        bool
	}{
		{"an event on the second page", `{"nodes":[` + event + `],"pageInfo":{"hasNextPage":false,"endCursor":null}}`, true},
		{"a missing continuation cursor", `{"nodes":[],"pageInfo":{"hasNextPage":true,"endCursor":null}}`, false},
		{"a repeated continuation cursor", `{"nodes":[],"pageInfo":{"hasNextPage":true,"endCursor":"next"}}`, false},
	} {
		pages := func(t *testing.T, w http.ResponseWriter, read *int) {
			*read++
			page := `{"nodes":[],"pageInfo":{"hasNextPage":true,"endCursor":"next"}}`
			if *read > 1 {
				page = tc.second
			}
			_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"timelineItems":%s}}}}`, page)
		}
		check := func(t *testing.T, selector string, removal mergebot.RemovalEvent, found bool, err error, read int) {
			t.Helper()
			if tc.found && (err != nil || !found || read != 2 || removal.Reason != "FAILED_CHECKS") {
				t.Fatalf("%s: removal=%+v found=%t pages=%d error=%v; want the second page's event", selector, removal, found, read, err)
			}
			if !tc.found && (err == nil || found) {
				t.Fatalf("%s: found=%t error=%v; want a refusal of the unread timeline", selector, found, err)
			}
		}
		t.Run(tc.name+", exact group", func(t *testing.T) {
			t.Parallel()
			read := 0
			reads := auditReads(t, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/graphql" {
					return false
				}
				pages(t, w, &read)
				return true
			})
			removal, found, err := reads.RemovalEvent(t.Context(), repo, 7, group)
			check(t, "RemovalEvent", removal, found, err, read)
		})
		t.Run(tc.name+", after an intent", func(t *testing.T) {
			t.Parallel()
			read := 0
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) { pages(t, w, &read) })
			reader, ok := any(mergebotgithub.New(client)).(interface {
				QueueRemovalObservation(context.Context, string, int, time.Time) (mergebot.RemovalEvent, bool, error)
			})
			if !ok {
				t.Fatal("queue removal observation is unavailable")
			}
			removal, found, err := reader.QueueRemovalObservation(t.Context(), repo, 7, time.Date(2026, 12, 4, 19, 0, 0, 0, time.UTC))
			check(t, "QueueRemovalObservation", removal, found, err, read)
		})
	}
}

// A removal after an intent names the login of the actor GitHub's timeline gives it, and none
// where the timeline names no actor (a deleted account).
func TestQueueRemovalObservationNamesItsActor(t *testing.T) {
	for _, tc := range []struct{ actor, want string }{
		{`{"login":"alice"}`, "alice"},
		{`null`, ""},
	} {
		t.Run(tc.actor, func(t *testing.T) {
			t.Parallel()
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"nodes":[{"__typename":"RemovedFromMergeQueueEvent","id":"R1","createdAt":"2026-12-04T19:16:03Z","reason":"MANUAL","actor":%s}],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}}`, tc.actor)
			})
			reader, ok := any(mergebotgithub.New(client)).(interface {
				QueueRemovalObservation(context.Context, string, int, time.Time) (mergebot.RemovalEvent, bool, error)
			})
			if !ok {
				t.Fatal("queue removal observation is unavailable")
			}
			removal, found, err := reader.QueueRemovalObservation(t.Context(), repo, 7, time.Date(2026, 12, 4, 19, 0, 0, 0, time.UTC))
			if err != nil || !found || removal.Actor != tc.want || removal.Reason != "MANUAL" {
				t.Fatalf("removal=%+v found=%t err=%v, want reason MANUAL by %q", removal, found, err, tc.want)
			}
		})
	}
}
