package mergebotgithub_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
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

func TestQueueHistoryRefusesUnattributedOrIncompleteEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, nodes, page, want string
		wantErr                 bool
	}{
		{"none", `[]`, `{"hasNextPage":false,"endCursor":null}`, "none", false},
		{"added", `[{"__typename":"AddedToMergeQueueEvent","createdAt":"2026-01-02T00:00:02Z","actor":{"__typename":"Bot","login":"merge-bot-tests[bot]"}}]`, `{"hasNextPage":false,"endCursor":null}`, "added", false},
		{"removed", `[{"__typename":"AddedToMergeQueueEvent","createdAt":"2026-01-02T00:00:02Z","actor":{"__typename":"Bot","login":"merge-bot-tests[bot]"}},{"__typename":"RemovedFromMergeQueueEvent","createdAt":"2026-01-02T00:00:03Z"}]`, `{"hasNextPage":false,"endCursor":null}`, "removed", false},
		{"foreign", `[{"__typename":"AddedToMergeQueueEvent","createdAt":"2026-01-02T00:00:02Z","actor":{"__typename":"User","login":"other"}}]`, `{"hasNextPage":false,"endCursor":null}`, "ambiguous", false},
		{"same-second", `[{"__typename":"AddedToMergeQueueEvent","createdAt":"2026-01-02T00:00:00Z","actor":{"__typename":"Bot","login":"merge-bot-tests[bot]"}}]`, `{"hasNextPage":false,"endCursor":null}`, "ambiguous", false},
		{"incomplete", `[]`, `{"hasNextPage":true,"endCursor":null}`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"pageInfo":%s,"nodes":%s}}}}}`, tc.page, tc.nodes)
			})
			r, ok := any(mergebotgithub.New(client)).(queueReader)
			if !ok {
				t.Fatal("queue reads are unavailable")
			}
			state, _, err := r.QueueHistory(t.Context(), repo, 7, time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
			if (err != nil) != tc.wantErr || state != tc.want {
				t.Fatalf("history = %q, %v; want %q err=%t", state, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestQueueRemovalHistoryRequiresTheSameApp(t *testing.T) {
	for _, tc := range []struct{ login, want string }{{"merge-bot-tests[bot]", "removed"}, {"other", "ambiguous"}} {
		t.Run(tc.login, func(t *testing.T) {
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[{"__typename":"RemovedFromMergeQueueEvent","createdAt":"2026-01-02T00:00:02Z","actor":{"__typename":"Bot","login":%q}}]}}}}}`, tc.login)
			})
			reader, ok := any(mergebotgithub.New(client)).(interface {
				QueueRemovalHistory(context.Context, string, int, time.Time) (string, time.Time, error)
			})
			if !ok {
				t.Fatal("queue removal history is unavailable")
			}
			state, _, err := reader.QueueRemovalHistory(t.Context(), repo, 7, time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
			if err != nil || state != tc.want {
				t.Fatalf("removal history = %q %v, want %q", state, err, tc.want)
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
