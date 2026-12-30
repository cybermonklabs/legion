package mergebotgithub_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"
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

func TestRemovalEventSendsEachPagesExactBody(t *testing.T) {
	t.Parallel()
	var bodies []string
	reads := auditReads(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/graphql" {
			return false
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request: %v", err)
		}
		bodies = append(bodies, string(body))
		if len(bodies) == 1 {
			_, _ = fmt.Fprint(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"nodes":[],"pageInfo":{"hasNextPage":true,"endCursor":"next"}}}}}}`)
			return true
		}
		_, _ = fmt.Fprint(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}}`)
		return true
	})
	if event, found, err := reads.RemovalEvent(t.Context(), repo, 7, group); err != nil || found {
		t.Fatalf("removal event = %+v, %t, %v; want none", event, found, err)
	}
	const query = `{"query":"query MergeBotRemoval($owner:String!,$repo:String!,$number:Int!,$after:String){\n repository(owner:$owner,name:$repo){pullRequest(number:$number){\n  timelineItems(first:100,after:$after,itemTypes:[REMOVED_FROM_MERGE_QUEUE_EVENT]){\n   nodes{__typename ... on RemovedFromMergeQueueEvent{id createdAt reason beforeCommit{oid}}}\n   pageInfo{hasNextPage endCursor}\n  }\n }}\n}","variables":`
	want := []string{
		query + `{"after":null,"number":7,"owner":"acme","repo":"widgets"}}`,
		query + `{"after":"next","number":7,"owner":"acme","repo":"widgets"}}`,
	}
	if !slices.Equal(bodies, want) {
		t.Errorf("the timeline read sent %q, want exactly %q", bodies, want)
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
