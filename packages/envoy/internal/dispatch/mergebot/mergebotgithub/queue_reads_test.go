package mergebotgithub_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

// The bot reads the queue through the reads it gives the landing (mergebot.QueueReads).
var _ mergebot.QueueReads = mergebotgithub.Reads{}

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
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"mergeQueue":{"entries":{"pageInfo":{"hasNextPage":true,"endCursor":"next"},"nodes":[{"id":"MQE_7","enqueuedAt":"2026-01-02T00:00:02Z","position":1,"enqueuer":{"__typename":"Bot","login":"merge-bot-tests"},"pullRequest":{"number":7,"headRefOid":%q}}]}}}}}`, head)
				return
			}
			_, _ = fmt.Fprintf(w, `{"data":{"repository":{"mergeQueue":{"entries":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[{"id":"MQE_8","enqueuedAt":"2026-01-02T00:00:03Z","position":2,"enqueuer":{"__typename":"User","login":"octocat"},"pullRequest":{"number":8,"headRefOid":%q}}]}}}}}`, other)
			return
		}
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"id":"PR_7","headRefOid":%q,"baseRefName":"main","state":"OPEN","merged":false}}}}`, head)
	})
	r := mergebotgithub.New(client)
	entries, err := r.QueueSnapshot(t.Context(), repo)
	want := []mergebot.QueueEntry{
		{Number: 7, Head: head, Position: 1, ID: "MQE_7", EnqueuedAt: time.Date(2026, 1, 2, 0, 0, 2, 0, time.UTC), ByApp: true},
		{Number: 8, Head: other, Position: 2, ID: "MQE_8", EnqueuedAt: time.Date(2026, 1, 2, 0, 0, 3, 0, time.UTC)},
	}
	if err != nil || len(entries) != 2 || entries[0] != want[0] || entries[1] != want[1] {
		t.Fatalf("queue = %+v, %v; want %+v", entries, err, want)
	}
	node, gotHead, base, closed, merged, err := r.QueuePull(t.Context(), repo, 7)
	if err != nil || node != "PR_7" || gotHead != head || base != "main" || closed || merged {
		t.Fatalf("pull = %s %s %s %t %t %v", node, gotHead, base, closed, merged, err)
	}
}

// A queue read whose entry lacks GitHub's identity is no read: the bot could not tell its own entry
// from a re-entry.
func TestQueueSnapshotRefusesAnEntryWithoutItsIdentity(t *testing.T) {
	for _, node := range []string{
		`{"enqueuedAt":"2026-01-02T00:00:02Z","position":1,"pullRequest":{"number":7,"headRefOid":"%s"}}`,
		`{"id":"MQE_7","position":1,"pullRequest":{"number":7,"headRefOid":"%s"}}`,
	} {
		t.Run(node, func(t *testing.T) {
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"mergeQueue":{"entries":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[`+node+`]}}}}}`, head)
			})
			if entries, err := mergebotgithub.New(client).QueueSnapshot(t.Context(), repo); err == nil {
				t.Fatalf("queue = %+v, want an error", entries)
			}
		})
	}
}

const (
	appActor    = `{"__typename":"Bot","login":"merge-bot-tests"}`
	personActor = `{"__typename":"User","login":"octocat"}`
)

func queueAdded(at, actor string) string {
	return fmt.Sprintf(`{"__typename":"AddedToMergeQueueEvent","id":"A%s","createdAt":%q,"actor":%s}`, at, at, actor)
}

func queueRemoved(at, reason, actor string) string {
	return fmt.Sprintf(`{"__typename":"RemovedFromMergeQueueEvent","id":"R%s","createdAt":%q,"reason":%q,"actor":%s}`, at, at, reason, actor)
}

// EntryRemoval names the removal of the entry GitHub enqueued at a given time: the event after that
// entry's own add, read from the whole timeline, whatever came before the add or after the
// removal. A timeline it cannot read in full is an error.
func TestEntryRemovalNamesTheRemovalAfterTheEntrysOwnAdd(t *testing.T) {
	enqueuedAt := time.Date(2026, 1, 2, 0, 1, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, page string
		events     []string
		want       mergebot.EntryRemoval
		wantErr    bool
	}{
		{name: "the entry's add alone", events: []string{queueAdded("2026-01-02T00:01:00Z", appActor)},
			want: mergebot.EntryRemoval{State: "none"}},
		{name: "the App's removal", events: []string{queueAdded("2026-01-02T00:01:00Z", appActor), queueRemoved("2026-01-02T00:01:05Z", "MANUAL", appActor)},
			want: mergebot.EntryRemoval{State: "removed", ByApp: true, Event: mergebot.RemovalEvent{Reason: "MANUAL", Actor: "merge-bot-tests", At: time.Date(2026, 1, 2, 0, 1, 5, 0, time.UTC)}}},
		{name: "the sweep's removal of an earlier entry is before the add", events: []string{queueAdded("2026-01-02T00:00:57Z", personActor), queueRemoved("2026-01-02T00:00:59Z", "MANUAL", appActor), queueAdded("2026-01-02T00:01:00Z", appActor)},
			want: mergebot.EntryRemoval{State: "none"}},
		{name: "a person's removal, then a re-entry removed again", events: []string{queueAdded("2026-01-02T00:01:00Z", appActor), queueRemoved("2026-01-02T00:01:03Z", "MANUAL", personActor), queueAdded("2026-01-02T00:01:04Z", personActor), queueRemoved("2026-01-02T00:01:09Z", "MANUAL", appActor)},
			want: mergebot.EntryRemoval{State: "removed", Event: mergebot.RemovalEvent{Reason: "MANUAL", Actor: "octocat", At: time.Date(2026, 1, 2, 0, 1, 3, 0, time.UTC)}}},
		{name: "a merge", events: []string{queueAdded("2026-01-02T00:01:01Z", appActor), queueRemoved("2026-01-02T00:09:00Z", "MERGED", `null`)},
			want: mergebot.EntryRemoval{State: "removed", Event: mergebot.RemovalEvent{Reason: "MERGED", At: time.Date(2026, 1, 2, 0, 9, 0, 0, time.UTC)}}},
		{name: "no add of the entry", events: []string{queueAdded("2026-01-02T00:00:50Z", appActor), queueRemoved("2026-01-02T00:01:05Z", "MANUAL", appActor)},
			want: mergebot.EntryRemoval{State: "unattributed"}},
		{name: "incomplete", page: `{"hasNextPage":true,"endCursor":null}`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := tc.page
			if page == "" {
				page = `{"hasNextPage":false,"endCursor":null}`
			}
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"pageInfo":%s,"nodes":[%s]}}}}}`, page, strings.Join(tc.events, ","))
			})
			removal, err := mergebotgithub.New(client).EntryRemoval(t.Context(), repo, 7, enqueuedAt)
			if (err != nil) != tc.wantErr || removal != tc.want {
				t.Fatalf("entry removal = %+v, %v; want %+v err=%t", removal, err, tc.want, tc.wantErr)
			}
		})
	}
}

// GitHub's GraphQL names a queue event's App actor by its bare account login, the form a live
// read of a pull request's queue timeline recorded ("__typename":"Bot","login":"sjawhar-agent"),
// while REST spells the identical account with the "[bot]" suffix the App's slug does not carry
// (delivery/github_prs.go documents both). The bot's own removal must read as its own in either
// spelling, and another App's, or a user's whose login equals the slug, must not.
func TestEntryRemovalReadsTheAppFromGitHubsRecordedActorShapes(t *testing.T) {
	const recorded = `{"__typename":"Bot","login":"sjawhar-agent"}`
	for _, tc := range []struct {
		name, slug, actor string
		want              bool
	}{
		{"the recorded GraphQL login of #9519", "sjawhar-agent", recorded, true},
		{"REST's suffixed spelling of the same account", "sjawhar-agent", `{"__typename":"Bot","login":"sjawhar-agent[bot]"}`, true},
		{"another App whose login ends in the slug", "sjawhar-agent", `{"__typename":"Bot","login":"not-sjawhar-agent"}`, false},
		{"another App of the recorded shape", "merge-bot-tests", recorded, false},
		{"a user whose login equals the slug", "sjawhar-agent", `{"__typename":"User","login":"sjawhar-agent"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := landClientForApp(t, tc.slug, func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[%s,%s]}}}}}`,
					queueAdded("2026-01-02T00:00:02Z", tc.actor), queueRemoved("2026-01-02T00:00:09Z", "MANUAL", tc.actor))
			})
			removal, err := mergebotgithub.New(client).EntryRemoval(t.Context(), repo, 7, time.Date(2026, 1, 2, 0, 0, 2, 0, time.UTC))
			if err != nil || removal.State != "removed" || removal.ByApp != tc.want {
				t.Fatalf("entry removal = %+v, %v; want removed by the App: %t", removal, err, tc.want)
			}
		})
	}
}

// The bot enters and removes queue entries with a token of the App WithWriterApp names, so where
// that App is not the reads' own, an entry or a removal is the bot's when the writer App made it,
// and not when the reads' own App did.
func TestQueueReadsTakeTheWriterAppsEntriesAsTheBots(t *testing.T) {
	const writer = `{"__typename":"Bot","login":"legion-implementer"}`
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if strings.Contains(request.Query, "mergeQueue") {
			_, _ = fmt.Fprintf(w, `{"data":{"repository":{"mergeQueue":{"entries":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[`+
				`{"id":"MQE_7","enqueuedAt":"2026-01-02T00:00:02Z","position":1,"enqueuer":%s,"pullRequest":{"number":7,"headRefOid":%q}},`+
				`{"id":"MQE_8","enqueuedAt":"2026-01-02T00:00:03Z","position":2,"enqueuer":%s,"pullRequest":{"number":8,"headRefOid":%q}}]}}}}}`, writer, head, appActor, other)
			return
		}
		_, _ = fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"timelineItems":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[%s,%s,%s,%s]}}}}}`,
			queueAdded("2026-01-02T00:00:02Z", writer), queueRemoved("2026-01-02T00:00:05Z", "MANUAL", writer),
			queueAdded("2026-01-02T00:00:06Z", writer), queueRemoved("2026-01-02T00:00:09Z", "MANUAL", appActor))
	})
	reads := mergebotgithub.New(client).WithWriterApp(5341240, "legion-implementer")
	entries, err := reads.QueueSnapshot(t.Context(), repo)
	if err != nil || len(entries) != 2 || !entries[0].ByApp || entries[1].ByApp {
		t.Fatalf("queue = %+v, %v; want #7 the bot's entry and #8 not", entries, err)
	}
	for _, row := range []struct {
		enqueuedAt time.Time
		byApp      bool
	}{
		{time.Date(2026, 1, 2, 0, 0, 2, 0, time.UTC), true},
		{time.Date(2026, 1, 2, 0, 0, 6, 0, time.UTC), false},
	} {
		removal, err := reads.EntryRemoval(t.Context(), repo, 7, row.enqueuedAt)
		if err != nil || removal.State != "removed" || removal.ByApp != row.byApp {
			t.Fatalf("removal of the entry enqueued at %s = %+v, %v; want removed by the bot: %t", row.enqueuedAt, removal, err, row.byApp)
		}
	}
}
