package mergebotgithub_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type queueReader interface {
	QueueSnapshot(context.Context, string) ([]mergebot.QueueEntry, error)
	QueuePull(context.Context, string, int) (string, string, string, bool, bool, error)
	QueueHistory(context.Context, string, int, time.Time) (string, time.Time, error)
}

func TestQueueReadsBindHeadAndReadEveryQueuePage(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string
			Variables map[string]any
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(request.Query, "mergeQueue") {
			if request.Variables["cursor"] == nil {
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"mergeQueue":{"entries":{"pageInfo":{"hasNextPage":true,"endCursor":"next"},"nodes":[{"position":1,"pullRequest":{"number":7,"headRefOid":%q}}]}}}}}`, head)
				return
			}
			_, _ = fmt.Fprintf(w, `{"data":{"repository":{"mergeQueue":{"entries":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[{"position":2,"pullRequest":{"number":8,"headRefOid":%q}}]}}}}}`, other)
			return
		}
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"id":"PR_7","headRefOid":%q,"baseRefName":"main","state":"OPEN","merged":false}}}}`, head)
	})
	r, ok := any(mergebotgithub.New(client)).(queueReader)
	if !ok {
		t.Fatal("queue reads are unavailable")
	}
	entries, err := r.QueueSnapshot(t.Context(), repo)
	if err != nil || len(entries) != 2 || entries[0].Number != 7 || entries[0].Head != head || entries[1].Number != 8 || entries[1].Position != 2 {
		t.Fatalf("queue = %+v, %v", entries, err)
	}
	node, gotHead, base, closed, merged, err := r.QueuePull(t.Context(), repo, 7)
	if err != nil || node != "PR_7" || gotHead != head || base != "main" || closed || merged {
		t.Fatalf("pull = %s %s %s %t %t %v", node, gotHead, base, closed, merged, err)
	}
}

// The queue timeline counts an event as the bot's only where its actor is the bot user of the App
// the bot writes through: Dispatch's own App, or the App WrittenBy names.
func TestQueueHistoryRefusesUnattributedOrIncompleteEvidence(t *testing.T) {
	const writerAdded = `[{"__typename":"AddedToMergeQueueEvent","createdAt":"2026-01-02T00:00:02Z","actor":{"__typename":"Bot","login":"merge-bot-writer[bot]"}}]`
	for _, tc := range []struct {
		name, nodes, page, want string
		wantErr                 bool
		writer                  bool
	}{
		{"none", `[]`, `{"hasNextPage":false,"endCursor":null}`, "none", false, false},
		{"added", `[{"__typename":"AddedToMergeQueueEvent","createdAt":"2026-01-02T00:00:02Z","actor":{"__typename":"Bot","login":"merge-bot-tests"}}]`, `{"hasNextPage":false,"endCursor":null}`, "added", false, false},
		{"removed", `[{"__typename":"AddedToMergeQueueEvent","createdAt":"2026-01-02T00:00:02Z","actor":{"__typename":"Bot","login":"merge-bot-tests"}},{"__typename":"RemovedFromMergeQueueEvent","createdAt":"2026-01-02T00:00:03Z"}]`, `{"hasNextPage":false,"endCursor":null}`, "removed", false, false},
		{"foreign", `[{"__typename":"AddedToMergeQueueEvent","createdAt":"2026-01-02T00:00:02Z","actor":{"__typename":"User","login":"other"}}]`, `{"hasNextPage":false,"endCursor":null}`, "ambiguous", false, false},
		{"same-second", `[{"__typename":"AddedToMergeQueueEvent","createdAt":"2026-01-02T00:00:00Z","actor":{"__typename":"Bot","login":"merge-bot-tests"}}]`, `{"hasNextPage":false,"endCursor":null}`, "added", false, false},
		{"incomplete", `[]`, `{"hasNextPage":true,"endCursor":null}`, "", true, false},
		{"added by the writer's App", writerAdded, `{"hasNextPage":false,"endCursor":null}`, "added", false, true},
		{"the writer's App beside a reader that writes nothing", writerAdded, `{"hasNextPage":false,"endCursor":null}`, "ambiguous", false, false},
		{"the reader's App where another writes", `[{"__typename":"AddedToMergeQueueEvent","createdAt":"2026-01-02T00:00:02Z","actor":{"__typename":"Bot","login":"merge-bot-tests[bot]"}}]`, `{"hasNextPage":false,"endCursor":null}`, "ambiguous", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"pageInfo":%s,"nodes":%s}}}}}`, tc.page, tc.nodes)
			})
			reads := mergebotgithub.New(client)
			if tc.writer {
				reads = reads.WrittenBy(writerClient(t, 99, "merge-bot-writer"))
			}
			r, ok := any(reads).(queueReader)
			if !ok {
				t.Fatal("queue reads are unavailable")
			}
			state, _, err := r.QueueHistory(t.Context(), repo, 7, time.Date(2026, 1, 2, 0, 0, 0, 5e8, time.UTC))
			if (err != nil) != tc.wantErr || state != tc.want {
				t.Fatalf("history = %q, %v; want %q err=%t", state, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestQueueRemovalHistoryRequiresTheSameApp(t *testing.T) {
	const app, otherBot, person = `{"__typename":"Bot","login":"merge-bot-tests"}`, `{"__typename":"Bot","login":"other"}`, `{"__typename":"User","login":"octocat"}`
	added := func(at, actor string) string {
		return fmt.Sprintf(`{"__typename":"AddedToMergeQueueEvent","createdAt":%q,"actor":%s}`, at, actor)
	}
	removed := func(at, actor string) string {
		return fmt.Sprintf(`{"__typename":"RemovedFromMergeQueueEvent","createdAt":%q,"actor":%s}`, at, actor)
	}
	intent := time.Date(2026, 1, 2, 0, 1, 0, 5e8, time.UTC)
	for _, tc := range []struct {
		name, want, at string
		events         []string
	}{
		{"app removal", "removed", "2026-01-02T00:01:01Z", []string{removed("2026-01-02T00:01:01Z", app)}},
		{"another bot's removal", "ambiguous", "", []string{removed("2026-01-02T00:01:01Z", otherBot)}},
		{"app add then app removal", "removed", "2026-01-02T00:01:01Z", []string{added("2026-01-02T00:00:55Z", app), removed("2026-01-02T00:01:01Z", app)}},
		{"app add alone", "none", "", []string{added("2026-01-02T00:00:55Z", app)}},
		{"another actor's add", "ambiguous", "", []string{added("2026-01-02T00:00:55Z", person), removed("2026-01-02T00:01:01Z", app)}},
		{"app add after the removal", "ambiguous", "", []string{added("2026-01-02T00:00:55Z", app), removed("2026-01-02T00:01:01Z", app), added("2026-01-02T00:01:02Z", app)}},
		{"second removal", "ambiguous", "", []string{removed("2026-01-02T00:01:01Z", app), removed("2026-01-02T00:01:02Z", app)}},
		{"app add in the boundary second", "removed", "2026-01-02T00:01:01Z", []string{added("2026-01-02T00:00:00Z", app), removed("2026-01-02T00:01:01Z", app)}},
		{"app removal in the boundary second", "removed", "2026-01-02T00:00:00Z", []string{removed("2026-01-02T00:00:00Z", app)}},
		{"another actor's add before the window", "removed", "2026-01-02T00:01:01Z", []string{added("2026-01-01T23:59:59Z", person), removed("2026-01-02T00:01:01Z", app)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[%s]}}}}}`, strings.Join(tc.events, ","))
			})
			reader, ok := any(mergebotgithub.New(client)).(interface {
				QueueRemovalHistory(context.Context, string, int, time.Time) (string, time.Time, error)
			})
			if !ok {
				t.Fatal("queue removal history is unavailable")
			}
			var want time.Time
			if tc.at != "" {
				var err error
				if want, err = time.Parse(time.RFC3339, tc.at); err != nil {
					t.Fatal(err)
				}
			}
			state, at, err := reader.QueueRemovalHistory(t.Context(), repo, 7, intent.Add(-time.Minute))
			if err != nil || state != tc.want || !at.Equal(want) {
				t.Fatalf("removal history = %q at %v, %v; want %q at %v", state, at, err, tc.want, want)
			}
		})
	}
}

func TestQueueRemovalObservationReadsTheReasonFromTheWholeTimeline(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[{"__typename":"RemovedFromMergeQueueEvent","id":"R1","createdAt":"2026-01-02T00:00:02Z","reason":"FAILED_CHECKS","beforeCommit":{"oid":"group"}}]}}}}}`)
	})
	reader, ok := any(mergebotgithub.New(client)).(interface {
		QueueRemovalObservation(context.Context, string, int, time.Time) (mergebot.RemovalEvent, bool, error)
	})
	if !ok {
		t.Fatal("queue removal observation is unavailable")
	}
	event, found, err := reader.QueueRemovalObservation(t.Context(), repo, 7, time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
	if err != nil || !found || event.Reason != "FAILED_CHECKS" || !event.At.Equal(time.Date(2026, 1, 2, 0, 0, 2, 0, time.UTC)) {
		t.Fatalf("removal = %+v found=%t err=%v", event, found, err)
	}
}

// GitHub's GraphQL names a queue event's App actor by its bare account login, the form a live
// read of a pull request's queue timeline recorded ("__typename":"Bot","login":"sjawhar-agent"),
// while REST spells the identical account with the "[bot]" suffix the App's slug does not carry
// (delivery/github_prs.go documents both). The bot's own queue events must read as its own in
// either spelling, and another App's, or a user's whose login equals the slug, must not.
func TestQueueHistoryReadsTheAppFromGitHubsRecordedActorShapes(t *testing.T) {
	const recorded = `{"__typename":"Bot","login":"sjawhar-agent"}`
	for _, tc := range []struct {
		name, slug, actor, want string
	}{
		{"the recorded GraphQL login of #9519", "sjawhar-agent", recorded, "added"},
		{"REST's suffixed spelling of the same account", "sjawhar-agent", `{"__typename":"Bot","login":"sjawhar-agent[bot]"}`, "added"},
		{"another App whose login ends in the slug", "sjawhar-agent", `{"__typename":"Bot","login":"not-sjawhar-agent"}`, "ambiguous"},
		{"another App of the recorded shape", "merge-bot-tests", recorded, "ambiguous"},
		{"a user whose login equals the slug", "sjawhar-agent", `{"__typename":"User","login":"sjawhar-agent"}`, "ambiguous"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := landClientForApp(t, tc.slug, func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[{"__typename":"AddedToMergeQueueEvent","id":"AQ1","createdAt":"2026-01-02T00:00:02Z","actor":%s}]}}}}}`, tc.actor)
			})
			reader, ok := any(mergebotgithub.New(client)).(queueReader)
			if !ok {
				t.Fatal("queue reads are unavailable")
			}
			state, _, err := reader.QueueHistory(t.Context(), repo, 7, time.Date(2026, 1, 2, 0, 0, 0, 5e8, time.UTC))
			if err != nil || state != tc.want {
				t.Fatalf("history = %q, %v; want %q", state, err, tc.want)
			}
		})
	}
}

// A queue timeline that cannot tell which App writes the queue says why: the writer's own answer
// to GET /app stays on the error, so a rate limit or a refused key reads as itself.
func TestQueueHistoryKeepsWhyItCouldNotIdentifyTheWriter(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		githubtest.Unexpected(t, w, r)
	})
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, `{"message":"A JSON web token could not be decoded"}`)
	}})
	_, pem := githubapptest.Key(t)
	writer, err := githubapp.NewRepositoryWriter(&auth.AppConfig{ID: 99, ClientID: "Iv1.writer", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	reader, ok := any(mergebotgithub.New(client).WrittenBy(writer)).(queueReader)
	if !ok {
		t.Fatal("queue reads are unavailable")
	}
	_, _, err = reader.QueueHistory(t.Context(), repo, 7, time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
	var status *githubapp.StatusError
	if !errors.As(err, &status) || status.Status != http.StatusUnauthorized {
		t.Fatalf("history error = %v, want it to carry GitHub's 401 to the writer's GET /app", err)
	}
}
