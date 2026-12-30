//go:build testhooks

package conversations_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestTheEventFeedReplaysThenStreamsACommittedEvent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "TEST")

	client := rig.Dial(t, apitest.WithBearer("agent-token"))
	if start := testserver.SubscribeEvents(t, client, "events", new(int64(0))); start != 0 {
		t.Fatalf("events_start.since = %d, want the 0 the page resumed from", start)
	}
	if _, project := testserver.NextEvent(t, client, "events"); project.Type != "project.created" {
		t.Fatalf("first replayed event = %+v, want project.created", project)
	}
	if _, replayed := testserver.NextEvent(t, client, "events"); replayed.Type != "issue.created" || replayed.IssueKey == nil || *replayed.IssueKey != "TEST-1" {
		t.Fatalf("second replayed event = %+v, want issue.created of TEST-1", replayed)
	}

	apitest.RenameIssue(t, rig.Handler, issue, "Renamed")
	if _, live := testserver.NextEvent(t, client, "events"); live.Type != "issue.updated" || !strings.Contains(string(live.Payload), `"title":"Renamed"`) {
		t.Fatalf("live event = %+v, want the rename's issue.updated", live)
	}

	resumed := rig.Dial(t, apitest.WithBearer("agent-token"))
	if start := testserver.SubscribeEvents(t, resumed, "events", new(int64(2))); start != 2 {
		t.Fatalf("the resumed subscription's events_start.since = %d, want 2", start)
	}
	if _, event := testserver.NextEvent(t, resumed, "events"); event.ID != 3 || event.Type != "issue.updated" {
		t.Fatalf("resumed replay = %+v, want event 3, the issue.updated", event)
	}
}

// A person's socket and a bearer's are both served the feed.
func TestTheEventFeedServesAPersonAndABearer(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "TEST", "Issue", "A spec")
	person := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	bearer := rig.Dial(t, apitest.WithBearer("agent-token"))
	testserver.SubscribeEvents(t, person, "feed", nil)
	testserver.SubscribeEvents(t, bearer, "feed", nil)
	apitest.RenameIssue(t, rig.Handler, issue.Key, "Seen by both")
	for name, client := range map[string]*testserver.SocketClient{"the person": person, "the bearer": bearer} {
		if _, event := testserver.EventOfType(t, client, "feed", "issue.updated"); !strings.Contains(string(event.Payload), "Seen by both") {
			t.Errorf("%s was sent %+v, want the rename", name, event)
		}
	}
}

// A resuming subscription whose since is at or below the log's head is replayed everything after
// it, and its events_start says so (replay_complete), so a page owes no refresh for the gap; a
// subscription with no resume (nothing replayed) and a since above the head (an id of a log since
// replaced) say it is not.
func TestTheEventFeedSaysWhenItsReplayCoversTheGap(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	apitest.CreateInteractionIssue(t, rig.Handler, "TEST", "Replayed", "A spec")
	head := apitest.EventHead(t, rig.Database)

	for _, subscription := range []struct {
		name  string
		since *int64
		want  api.LiveEventsStart
	}{
		{name: "cold", since: nil, want: api.LiveEventsStartForTest("feed", head, false)},
		{name: "resuming below the head", since: new(head - 1), want: api.LiveEventsStartForTest("feed", head-1, true)},
		{name: "resuming at the head", since: new(head), want: api.LiveEventsStartForTest("feed", head, true)},
		{name: "since above the head", since: new(head + 100), want: api.LiveEventsStartForTest("feed", head, false)},
	} {
		t.Run(subscription.name, func(t *testing.T) {
			client := rig.Dial(t, apitest.WithBearer("agent-token"))
			if start := testserver.SubscribeEventsStart(t, client, "feed", subscription.since); start != subscription.want {
				t.Fatalf("events_start = %+v, want %+v", start, subscription.want)
			}
		})
	}
}

// A resume exactly maxLiveReplay events behind is replayed every one of them, in order, says so
// with replay_complete (its page then owes no refresh), and goes on to the live events, each once.
func TestTheEventFeedReplaysAResumeAtTheBoundInFullThenStreamsLive(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "TEST")
	since := apitest.EventHead(t, rig.Database)
	backlog := apitest.SeedEvents(t, rig.Database, issue, api.MaxLiveReplayForTest, 0)

	client := rig.Dial(t, apitest.WithBearer("agent-token"))
	if start := testserver.SubscribeEventsStart(t, client, "events", &since); start != api.LiveEventsStartForTest("events", since, true) {
		t.Fatalf("events_start = %+v on a resume %d events behind, want it complete from %d", start, api.MaxLiveReplayForTest, since)
	}
	for want := since + 1; want <= backlog; want++ {
		if id := testserver.NextEventID(t, client, "events"); id != want {
			t.Fatalf("the replay sent event %d, want %d", id, want)
		}
	}
	apitest.RenameIssue(t, rig.Handler, issue, "Renamed after the replay")
	apitest.RenameIssue(t, rig.Handler, issue, "Renamed again")
	last := apitest.EventHead(t, rig.Database)
	for want := backlog + 1; want <= last; want++ {
		if id := testserver.NextEventID(t, client, "events"); id != want {
			t.Fatalf("the live event %d followed the replay, want %d", id, want)
		}
	}
}

// A resume one event past maxLiveReplay behind, and one whose frames would total more than
// maxLiveReplayBytes, are each replayed nothing: their events_start says replay_complete false,
// which is the page's cue to refresh what it shows, and the subscription stays open for the live
// events.
func TestTheEventFeedSendsNoReplayPastItsBounds(t *testing.T) {
	t.Parallel()
	for name, backlog := range map[string]struct{ count, pad int }{
		"past the event bound": {count: api.MaxLiveReplayForTest + 1},
		"past the byte bound":  {count: api.MaxLiveReplayForTest, pad: api.MaxLiveReplayBytesForTest / api.MaxLiveReplayForTest},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveSocketClock: clocktest.Held()}, nil)
			issue := testserver.CreatePlainIssue(t, rig.Handler, "TEST")
			since := apitest.EventHead(t, rig.Database)
			head := apitest.SeedEvents(t, rig.Database, issue, backlog.count, backlog.pad)

			client := rig.Dial(t, apitest.WithBearer("agent-token"))
			if start := testserver.SubscribeEventsStart(t, client, "events", &since); start != api.LiveEventsStartForTest("events", head, false) {
				t.Fatalf("events_start = %+v on a resume %s, want nothing replayed from %d", start, name, head)
			}
			apitest.RenameIssue(t, rig.Handler, issue, "Renamed "+name)
			live := apitest.EventHead(t, rig.Database)
			if id := testserver.NextEventID(t, client, "events"); id != live {
				t.Fatalf("the first frame is event %d, want only the live %d and no replayed one", id, live)
			}
		})
	}
}

// The byte bound stands apart from the event bound and counts every byte a replayed frame's event
// carries (encodeLiveEvent), the display tree of a comment's markdown body among them: a resume far
// fewer than maxLiveReplay events behind, whose encodings total exactly maxLiveReplayBytes, is
// replayed every one of them and is complete, and the same backlog one byte larger is replayed
// nothing. Each byte of the last event's pad is one byte of its encoding, so the test sets that
// pad from the backlog's encodings, read and encoded as the replay reads and encodes them.
func TestTheEventFeedReplaysExactlyItsByteBoundAndNotOneByteMore(t *testing.T) {
	t.Parallel()
	for name, past := range map[string]int{"exactly the byte bound": 0, "one byte past it": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveSocketClock: clocktest.Held()}, nil)
			issue := testserver.CreatePlainIssue(t, rig.Handler, "TEST")
			since := apitest.EventHead(t, rig.Database)
			if posted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
				"body": "**Replay** every byte of this.",
			}, "alice"); posted.Code != http.StatusCreated {
				t.Fatalf("post the comment: status=%d body=%s", posted.Code, posted.Body.String())
			}
			apitest.SeedEvents(t, rig.Database, issue, 15, 1<<20)
			head := apitest.SeedEvents(t, rig.Database, issue, 1, 0)
			encoded := func() int {
				t.Helper()
				backlog, err := api.ServerReadEventsAfterIDForTest(rig.Served, t.Context(), model.Actor{}, since, head, api.MaxLiveReplayForTest)
				if err != nil {
					t.Fatalf("read the backlog: %v", err)
				}
				total := 0
				for _, event := range backlog {
					encoding, err := core.EncodeLiveEventForTest(event)
					if err != nil {
						t.Fatalf("encode event %d: %v", event.ID, err)
					}
					total += len(encoding)
				}
				return total
			}
			want := api.MaxLiveReplayBytesForTest + past
			pad := want - encoded()
			if pad < 0 {
				t.Fatalf("the backlog's encodings are %d bytes past %d before the last event's pad", -pad, want)
			}
			if _, err := rig.Database.Pool.Exec(t.Context(), `
				update events set payload = jsonb_set(payload, '{pad}', to_jsonb(repeat('x', $2::int))) where id = $1
			`, head, pad); err != nil {
				t.Fatalf("pad the last event: %v", err)
			}
			if total := encoded(); total != want {
				t.Fatalf("the backlog's encodings total %d bytes, want %d", total, want)
			}

			client := rig.Dial(t, apitest.WithBearer("agent-token"))
			start := testserver.SubscribeEventsStart(t, client, "events", &since)
			if past > 0 {
				if start != api.LiveEventsStartForTest("events", head, false) {
					t.Fatalf("events_start = %+v on a backlog of %d bytes, want nothing replayed from %d", start, want, head)
				}
			} else {
				if start != api.LiveEventsStartForTest("events", since, true) {
					t.Fatalf("events_start = %+v on a backlog of exactly %d bytes, want it complete from %d", start, want, since)
				}
				sent, trees := 0, 0
				for last := since; last < head; {
					frame, event := testserver.NextEvent(t, client, "events")
					if event.ID <= last {
						t.Fatalf("the replay sent event %d after %d", event.ID, last)
					}
					last = event.ID
					sent += len(frame.Event)
					var carried struct {
						Trees map[string]json.RawMessage `json:"trees"`
					}
					if err := json.Unmarshal(frame.Event, &carried); err != nil {
						t.Fatalf("decode the frame of event %d: %v", event.ID, err)
					}
					if _, held := carried.Trees["payload.body"]; held {
						trees++
					}
				}
				if sent != want {
					t.Fatalf("the replayed frames carry %d bytes of events, want the %d the bound allows", sent, want)
				}
				if trees == 0 {
					t.Fatal("no replayed frame carries the comment body's tree")
				}
			}
			apitest.RenameIssue(t, rig.Handler, issue, "Renamed "+name)
			if id := testserver.NextEventID(t, client, "events"); id <= head {
				t.Fatalf("event %d followed the events_start, want only live events above %d", id, head)
			}
		})
	}
}

// TestTheEventFeedResumeCursorOrdersConcurrentEventCommits: writes to two issues take no lock in
// common (events.Broker.Append), so a lower event id can commit after a higher one: tx A appends
// on issue X (id a) and stays open while tx B appends on issue Y (id b > a) and commits. A page
// resuming from just before a must be sent nothing while A is open, then a and b in that order, on
// the subscription it holds and on a fresh resume alike. Reading the log by `id > since` alone, the
// catch-up would send b at once and move the page past a, which would then never reach it. The
// catch-up and the live feed hand over at the relay's published cursor, which is read only up to
// the horizon (events.Horizon), and that stays below a while A is open.
func TestTheEventFeedResumeCursorOrdersConcurrentEventCommits(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveSocketClock: clocktest.Held()}, nil)
	reads := reportRelayReads((*api.ServerEventRelayForTest(rig.Served)))
	issue := testserver.CreatePlainIssue(t, rig.Handler, "TEST")
	other := testserver.CreatePlainIssue(t, rig.Handler, "OTHER")
	testserver.SubscribeEvents(t, rig.Dial(t, apitest.WithBearer("agent-token")), "starter", nil)

	drainRelayReads(reads)
	low, high, commitLow := apitest.AppendOutOfOrder(t, rig.Database, api.ServerDepsForTest(rig.Served).Events, issue, other)
	resume := func(sub string) *testserver.SocketClient {
		t.Helper()
		client := rig.Dial(t, apitest.WithBearer("agent-token"))
		if start := testserver.SubscribeEvents(t, client, sub, new(low-1)); start != low-1 {
			t.Fatalf("%s's events_start.since = %d, want the %d it resumed from", sub, start, low-1)
		}
		return client
	}
	open := resume("open")
	awaitRelayReadBelow(t, (*api.ServerEventRelayForTest(rig.Served)), reads, low, events.GapUnproven)
	expectNoEventAbove(t, open, "open", low-1, "while the lower id is still open")

	commitLow()
	expectEventsInOrder(t, open, "open", low, high)
	expectEventsInOrder(t, resume("resumed"), "resumed", low, high)
}

// TestTheEventFeedDoesNotResendAnEventAtOrBelowItsSince covers a since above the relay's published
// cursor. The relay is one per process and can stand behind a subscription opened after it: a page
// resuming from the last id it was sent, which this process's relay has not yet read up to. The
// relay then publishes into that subscription ids at or below its since, events the page already
// has; forwarding them would show it an event twice.
//
// The live loop drops every id at or below max(since, published), and that is safe because the
// relay publishes into a subscription only ids above published, in strictly increasing order: no
// event above since can arrive later below it.
func TestTheEventFeedDoesNotResendAnEventAtOrBelowItsSince(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveSocketClock: clocktest.Held()}, nil)
	fake := newRelayClock(t, (*api.ServerEventRelayForTest(rig.Served)))
	issue := testserver.CreatePlainIssue(t, rig.Handler, "TEST")

	testserver.SubscribeEvents(t, rig.Dial(t, apitest.WithBearer("agent-token")), "cold", nil)
	apitest.RenameIssue(t, rig.Handler, issue, "Renamed")
	since := apitest.EventHead(t, rig.Database)

	client := rig.Dial(t, apitest.WithBearer("agent-token"))
	if start := testserver.SubscribeEvents(t, client, "resumed", new(since)); start != since {
		t.Fatalf("events_start.since = %d, want the %d the page resumed from", start, since)
	}
	if published := testserver.RelayPublished((*api.ServerEventRelayForTest(rig.Served))); published >= since {
		t.Fatalf("the relay published through %d while its clock stood still (since %d): the relay-behind case was not built", published, since)
	}
	apitest.RenameIssue(t, rig.Handler, issue, "Renamed again")
	arrived := client.Arrival()
	var got apitest.SocketArrival
	horizontest.PollInProcess(t, "an event of resumed", rig.Database, func() bool {
		select {
		case got = <-arrived:
			return true
		default:
			fake.stepOwn()
			return false
		}
	})
	if got.Ended {
		t.Fatalf("the socket ended (%v) waiting for an event of resumed", got.Err)
	}
	frame := testserver.DecodeSocketFrame(t, got.Data)
	event, ok := frame.(core.LiveEventFrame)
	if !ok || event.Sub != "resumed" {
		t.Fatalf("frame = %+v, want an event of resumed", frame)
	}
	if id := mustEventFrameID(t, event); id <= since {
		t.Fatalf("live event id = %d, want an id above the subscription's since %d", id, since)
	}
}

// TestTheEventFeedColdStartSendsNoBacklogAndDeliversTheNextCommit: a cold subscription (no since)
// resolves its own head inside the subscription, after it has subscribed to the relay. It is sent
// nothing already committed, which is the backlog it asked not to get, and everything committing
// after it, which lands in its relay subscription however its catch-up went. A page that read its
// head through a separate request first would lose an event committing between that request and
// this subscription: invisible to the catch-up (id <= since) and to a relay subscription made only
// afterwards.
func TestTheEventFeedColdStartSendsNoBacklogAndDeliversTheNextCommit(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "TEST", "Issue", "A spec")
	backlog := apitest.EventHead(t, rig.Database)
	client := rig.Dial(t, apitest.WithBearer("agent-token"))
	if start := testserver.SubscribeEvents(t, client, "events", nil); start < backlog {
		t.Fatalf("a cold subscription starts after event %d, below the head %d it opened on", start, backlog)
	}

	apitest.RenameIssue(t, rig.Handler, issue.Key, "Renamed")
	live := apitest.EventHead(t, rig.Database)
	for id := int64(0); id != live; {
		id = testserver.NextEventID(t, client, "events")
		if id <= backlog {
			t.Fatalf("a cold subscription was sent event %d, backlog at or below the head %d it opened on", id, backlog)
		}
	}
}

// A cold subscription's events_start names the cursor the relay had published through when its
// relay subscription began, which is at or below the log's newest id and never above it: the page
// holding no cursor adopts it and resumes from it without a gap, since every event above it is the
// subscription's to send. The commit right after it reaches the subscription.
func TestAColdSubscriptionStartsAtTheRelaysPublishedCursor(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "TEST")
	client := rig.Dial(t, apitest.WithBearer("agent-token"))
	start := testserver.SubscribeEvents(t, client, "events", nil)
	published := testserver.RelayPublished((*api.ServerEventRelayForTest(rig.Served)))
	if head := apitest.EventHead(t, rig.Database); start != published || start > head {
		t.Fatalf("a cold subscription starts after event %d, want the relay's published cursor %d, at or below the log's newest id %d", start, published, head)
	}

	apitest.RenameIssue(t, rig.Handler, issue, "Renamed after the start")
	for {
		_, event := testserver.NextEvent(t, client, "events")
		if event.ID <= start {
			t.Fatalf("event %d reached a subscription that starts after %d", event.ID, start)
		}
		if event.Type == "issue.updated" && strings.Contains(string(event.Payload), "Renamed after the start") {
			return
		}
	}
}

// A since above the log's newest id is an id of a log this one replaced (or no id at all): the
// subscription starts where a cold one does, at the relay's published cursor, rather than at that
// since, which would drop every event of the log as it now stands; and it is served what commits
// next.
func TestASinceAboveTheHeadStartsAtTheRelaysPublishedCursor(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "TEST")
	client := rig.Dial(t, apitest.WithBearer("agent-token"))
	head := apitest.EventHead(t, rig.Database)
	start := testserver.SubscribeEvents(t, client, "events", new(head+1000))
	if published := testserver.RelayPublished((*api.ServerEventRelayForTest(rig.Served))); start != published || start > head {
		t.Fatalf("a since of %d starts after event %d, want the relay's published cursor %d, at or below the log's newest id %d", head+1000, start, published, head)
	}
	apitest.RenameIssue(t, rig.Handler, issue, "Renamed above the head")
	if _, event := testserver.EventOfType(t, client, "events", "issue.updated"); !strings.Contains(string(event.Payload), "Renamed above the head") {
		t.Fatalf("the clamped subscription was sent %+v, want the rename", event)
	}
}

func TestTheEventFeedResumesAfterTheEventLogIsResetBeneathTheReader(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "TEST", "Issue", "A spec")
	apitest.RenameIssue(t, rig.Handler, issue.Key, "Renamed before the reset")
	head := apitest.EventHead(t, rig.Database)
	if _, err := rig.Database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}

	client := rig.Dial(t, apitest.WithBearer("agent-token"))
	if start := testserver.SubscribeEvents(t, client, "events", new(head)); start >= head {
		t.Fatalf("a since of %d above the reset log's head starts after %d: it was not clamped", head, start)
	}

	apitest.RenameIssue(t, rig.Handler, issue.Key, "Renamed after the reset")
	live := apitest.EventHead(t, rig.Database)
	if live >= head {
		t.Fatalf("event %d committed after the reset is not below the pre-reset head %d: the reset reused no id, so this test proves nothing", live, head)
	}
	for id := int64(0); id != live; {
		id = testserver.NextEventID(t, client, "events")
		if id > live {
			t.Fatalf("event id %d, above the %d committed after the reset", id, live)
		}
	}
}

func TestTheEventFeedMarksARestoreErasedResumeIncompleteEvenPastAHighEvent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "TEST", "Before restore", "A spec")
	apitest.RenameIssue(t, rig.Handler, issue.Key, "Erased by restore")
	erased := apitest.EventHead(t, rig.Database)
	if _, err := rig.Database.Pool.Exec(t.Context(), `delete from events where id = $1`, erased); err != nil {
		t.Fatalf("erase the post-backup event: %v", err)
	}
	if err := events.RaiseIDs(t.Context(), rig.Database.Pool); err != nil {
		t.Fatalf("raise event ids after the restore: %v", err)
	}
	other := testserver.CreatePlainIssue(t, rig.Handler, "OTHER")
	head := apitest.EventHead(t, rig.Database)
	if head <= erased {
		t.Fatalf("post-restore event id %d is not above erased id %d", head, erased)
	}

	client := rig.Dial(t, apitest.WithBearer("agent-token"))
	if start := testserver.SubscribeEventsStart(t, client, "events", new(erased)); start != api.LiveEventsStartForTest("events", head, false) {
		t.Fatalf("erased resume %d: events_start = %+v, want %+v", erased, start, api.LiveEventsStartForTest("events", head, false))
	}
	apitest.RenameIssue(t, rig.Handler, other, "Live after restore")
	if _, event := testserver.EventOfType(t, client, "events", "issue.updated"); !strings.Contains(string(event.Payload), "Live after restore") {
		t.Fatalf("subscription after erased resume received %+v, want the live rename", event)
	}

	zero := rig.Dial(t, apitest.WithBearer("agent-token"))
	if start := testserver.SubscribeEventsStart(t, zero, "events", new(int64(0))); start != api.LiveEventsStartForTest("events", 0, true) {
		t.Fatalf("zero resume after restore: events_start = %+v, want %+v", start, api.LiveEventsStartForTest("events", 0, true))
	}
}

func stopOnCleanup(t *testing.T, kind string, running core.LiveSubscriptionForTest) {
	t.Helper()
	testcleanup.Add(t, func() {
		testwait.Returns(t, "the "+kind+" subscription's goroutine to return once stopped", running.Stop)
	})
}

// A subscription the relay drops, because it fell more than the relay holds for one subscriber
// behind, is caught up from the event log when what it missed is within the replay's bounds: it
// sends what its channel still held and what it missed, each event once and in id order, and goes
// on live on the subscription it made instead. The subscription here waits for room as a socket's
// does while its page reads nothing, so it drains nothing of what the relay publishes into it.
func TestARelayDropWithinTheBoundsCatchesTheSubscriptionUp(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreatePlainIssue(t, handler, "TEST")
	ctx, err := poolguard.ForConcurrentRead(poolguard.WithTransactionTracking(t.Context()))
	if err != nil {
		t.Fatalf("mark the subscription's context for the pool: %v", err)
	}
	stream := testserver.NewGatedStream()
	running := api.ServerStartEventsSubscriptionForTest(served, ctx, stream, "feed", new(int64(0)))
	stopOnCleanup(t, "events", running)
	relay := (*api.ServerEventRelayForTest(served))
	horizontest.PollInProcess(t, "the subscription subscribes to the relay", database, func() bool { return testserver.RelaySubscribers(relay) == 1 })

	head := apitest.SeedEvents(t, database, issue, api.LiveEventsBufferForTest+10, 0)
	if head > api.MaxLiveReplayForTest {
		t.Fatalf("the backlog of %d events is past the replay's bound of %d", head, api.MaxLiveReplayForTest)
	}
	horizontest.PollInProcess(t, "the relay drops the subscription that fell behind", database, func() bool {
		return testserver.RelaySubscribers(relay) == 0
	})

	close(stream.Gate)
	if start, ok := stream.FeedNext(t, database, "feed's events_start").(api.LiveEventsStart); !ok || start.Sub != "feed" || start.Since != "0" {
		t.Fatalf("first frame = %+v, want feed's events_start from 0", start)
	}
	for last := int64(0); last < head; {
		frame, ok := stream.FeedNext(t, database, "feed's events").(core.LiveEventFrame)
		if !ok {
			t.Fatalf("frame = %+v, want feed's next event rather than its end: what it missed is within the replay's bounds", frame)
		}
		id := mustEventFrameID(t, frame)
		if frame.Sub != "feed" || frame.ID != strconv.FormatInt(id, 10) || id <= last {
			t.Fatalf("event frame %+v after %d, want feed's next", frame, last)
		}
		last = id
	}

	apitest.RenameIssue(t, handler, issue, "Renamed after the drop")
	frame, ok := stream.FeedNext(t, database, "the rename").(core.LiveEventFrame)
	if !ok || !strings.Contains(string(frame.Event), "Renamed after the drop") {
		t.Fatalf("the caught-up subscription was sent %+v, want the rename committed after the drop", frame)
	}
}

// A subscription the relay drops that missed more than the replay's bound is not caught up: it
// sends what its channel still held and ends with an ended frame (behind) rather than missing
// events in silence, and the page's resubscribe from the last id it applied is served what
// commits next.
func TestARelayDropPastTheBoundsEndsTheSubscriptionAsBehind(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreatePlainIssue(t, handler, "TEST")
	ctx, err := poolguard.ForConcurrentRead(poolguard.WithTransactionTracking(t.Context()))
	if err != nil {
		t.Fatalf("mark the subscription's context for the pool: %v", err)
	}
	stream := testserver.NewGatedStream()
	running := api.ServerStartEventsSubscriptionForTest(served, ctx, stream, "feed", new(int64(0)))
	stopOnCleanup(t, "events", running)
	relay := (*api.ServerEventRelayForTest(served))
	horizontest.PollInProcess(t, "the subscription subscribes to the relay", database, func() bool { return testserver.RelaySubscribers(relay) == 1 })

	seeded := apitest.SeedEvents(t, database, issue, api.LiveEventsBufferForTest+api.MaxLiveReplayForTest+2, 0)
	horizontest.PollInProcess(t, "the relay drops the subscription that fell behind", database, func() bool {
		return testserver.RelaySubscribers(relay) == 0
	})
	horizontest.PollInProcess(t, "the relay publishes the whole backlog", database, func() bool {
		return testserver.RelayPublished(relay) >= seeded
	})

	close(stream.Gate)
	if start, ok := stream.FeedNext(t, database, "feed's events_start").(api.LiveEventsStart); !ok || start.Sub != "feed" || start.Since != "0" {
		t.Fatalf("first frame = %+v, want feed's events_start from 0", start)
	}
	var last int64
	for ended := false; !ended; {
		switch frame := stream.FeedNext(t, database, "the end of feed").(type) {
		case core.LiveEventFrame:
			id := mustEventFrameID(t, frame)
			if frame.Sub != "feed" || frame.ID != strconv.FormatInt(id, 10) || id <= last {
				t.Fatalf("event frame %+v after %d, want feed's next", frame, last)
			}
			last = id
		case api.LiveEnded:
			if frame.Sub != "feed" || frame.Reason != "behind" {
				t.Fatalf("ended = %+v, want feed's, behind", frame)
			}
			ended = true
		default:
			t.Fatalf("frame = %+v, want feed's events and then its end", frame)
		}
	}
	if head := apitest.EventHead(t, database); last >= head {
		t.Fatalf("the subscription sent through %d before it ended, want less than the head %d it could not catch up to", last, head)
	}
	testwait.Receive(t, "the dropped subscription's goroutine to return after its end", api.RunningSubscriptionDoneForTest(running.(*api.RunningSubscriptionForTest)))

	again := testserver.NewGatedStream()
	close(again.Gate)
	resubscribed := api.ServerStartEventsSubscriptionForTest(served, ctx, again, "feed", new(last))
	stopOnCleanup(t, "resubscribed events", resubscribed)
	start, ok := again.FeedNext(t, database, "the resubscribe's events_start").(api.LiveEventsStart)
	if since, err := strconv.ParseInt(start.Since, 10, 64); !ok || err != nil || since < last || start.ReplayComplete {
		t.Fatalf("the resubscribe's first frame = %+v, want its events_start at or above %d, not complete", start, last)
	}
	apitest.RenameIssue(t, handler, issue, "Renamed after the drop")
	frame, ok := again.FeedNext(t, database, "the rename").(core.LiveEventFrame)
	if !ok || !strings.Contains(string(frame.Event), "Renamed after the drop") {
		t.Fatalf("the resubscribe was sent %+v, want the rename committed after the drop", frame)
	}
}

// A subscription whose read fails (here, a database that no longer answers) ends with an ended
// frame (behind), so its page subscribes again, rather than going silent; and it waits the relay's
// retry on the server's clock first, so a read that keeps failing is asked again at that pace
// rather than as fast as the page can resubscribe. Before it waits it warns that it could not read,
// and the row requires that warning: it carries the read's error, and the page is told only that
// the feed is behind, so it is the server's one record of why the feed ended.
func TestAnEventsSubscriptionWhoseReadFailsEndsAsBehind(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	records := &logtest.Recorder{}
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: fake, Logger: slog.New(records)})
	testwait.Returns(t, "every connection of the server's pool to come back, so the pool closes", database.Pool.Close)
	ctx, err := poolguard.ForConcurrentRead(poolguard.WithTransactionTracking(t.Context()))
	if err != nil {
		t.Fatalf("mark the subscription's context for the pool: %v", err)
	}
	stream := testserver.NewGatedStream()
	close(stream.Gate)
	retry := fake.Now().Add(core.EventRelayRetryForTest)
	running := api.ServerStartEventsSubscriptionForTest(served, ctx, stream, "feed", nil)
	stopOnCleanup(t, "events", running)
	fake.AwaitArmedAt(t, "the failed subscription's retry", retry)
	if queued := len(stream.Frames); queued != 0 {
		t.Fatalf("the subscription whose read failed sent %d frames before its retry", queued)
	}
	if !slices.ContainsFunc(records.Records(), func(record slog.Record) bool {
		return strings.HasPrefix(record.Message, "dispatch: an events subscription could not ")
	}) {
		t.Fatal("the subscription whose read failed logged no warning that it could not read")
	}
	fake.Set(retry)
	ended, ok := stream.Next(t, "feed's end").(api.LiveEnded)
	if !ok || ended.Sub != "feed" || ended.Reason != "behind" {
		t.Fatalf("the first frame of a subscription whose read failed = %+v, want its end, behind", ended)
	}
}

// An event that commits between a subscription's relay subscription and its catch-up read is
// above the cursor the relay had published through when the subscription began (published), so
// the relay publishes it into the subscription's channel, and the catch-up, which reads only
// (since, published] (replayThrough), leaves it out: the page is sent it once. A catch-up that read
// past published would send it, and the relay would send it again. The case is built on every run:
// the subscription's catch-up read is held on its own goroutine before pgx sends it
// (catchUpHold, on the server's pool), after the subscription has subscribed to the relay and read
// the log's head, and the test commits the rename and only then lets the read go.
func TestAnEventCommittedDuringTheCatchUpIsSentOnce(t *testing.T) {
	t.Parallel()
	hold := newCatchUpHold(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: hold})
	issue := testserver.CreatePlainIssue(t, handler, "TEST")
	ctx, err := poolguard.ForConcurrentRead(poolguard.WithTransactionTracking(t.Context()))
	if err != nil {
		t.Fatalf("mark the subscription's context for the pool: %v", err)
	}
	stream := testserver.NewGatedStream()
	close(stream.Gate)
	running := api.ServerStartEventsSubscriptionForTest(served, context.WithValue(ctx, catchUpOfTheTest{}, true), stream, "feed", new(int64(0)))
	stopOnCleanup(t, "events", running)
	testwait.Receive(t, "the subscription's catch-up read to be held before it is sent, after its relay subscription", hold.held)
	if subscribers := testserver.RelaySubscribers((*api.ServerEventRelayForTest(served))); subscribers != 1 {
		t.Fatalf("the relay holds %d subscriptions as the catch-up read is held, want the subscription's own", subscribers)
	}

	apitest.RenameIssue(t, handler, issue, "Renamed during the catch-up")
	head := apitest.EventHead(t, database)
	hold.release()
	if start, ok := stream.FeedNext(t, database, "feed's events_start").(api.LiveEventsStart); !ok || start.Since != "0" {
		t.Fatalf("first frame = %+v, want feed's events_start from 0", start)
	}
	seen := map[int64]bool{}
	for last := int64(0); last < head; {
		frame, ok := stream.FeedNext(t, database, "feed's events").(core.LiveEventFrame)
		if !ok {
			t.Fatalf("frame = %+v, want feed's next event", frame)
		}
		id := mustEventFrameID(t, frame)
		if seen[id] {
			t.Fatalf("event %d was sent twice: the commit during the catch-up reached the page on both paths", id)
		}
		seen[id] = true
		last = max(last, id)
	}
	apitest.RenameIssue(t, handler, issue, "Renamed after the catch-up")
	frame, ok := stream.FeedNext(t, database, "the commit after the catch-up").(core.LiveEventFrame)
	if !ok {
		t.Fatalf("frame = %+v, want the event of the commit after the catch-up", frame)
	}
	if id := mustEventFrameID(t, frame); id <= head {
		t.Fatalf("the subscription sent event %d after the catch-up reached the head %d", id, head)
	}
}

type catchUpOfTheTest struct{}

type catchUpHold struct {
	held    chan struct{}
	release func()
	gone    chan struct{}
	taken   atomic.Bool
}

func newCatchUpHold(t *testing.T) *catchUpHold {
	gone := make(chan struct{})
	h := &catchUpHold{held: make(chan struct{}), gone: gone, release: sync.OnceFunc(func() { close(gone) })}
	testcleanup.Add(t, h.release)
	return h
}

func (h *catchUpHold) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(catchUpOfTheTest{}) == nil || !strings.HasPrefix(data.SQL, core.EventSelectForTest) || !h.taken.CompareAndSwap(false, true) {
		return ctx
	}
	close(h.held)
	select {
	case <-h.gone:
	case <-ctx.Done():
	}
	return ctx
}

func (h *catchUpHold) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// An unsubscribe or a replacement stops the subscription while its socket stays open: its
// goroutine returns and leaves the relay, and nothing more of it reaches the page.
func TestAStoppedEventsSubscriptionLeavesTheRelayWhileItsSocketStaysOpen(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveSocketClock: clocktest.Held()}, nil)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "TEST")
	relay := (*api.ServerEventRelayForTest(rig.Served))
	client := rig.Dial(t, apitest.WithBearer("agent-token"))

	testserver.SubscribeEvents(t, client, "feed", nil)
	testserver.SubscribeEvents(t, client, "feed", nil)
	testwait.Until(t, "the replaced subscription leaves the relay", func() (int, bool) {
		n := testserver.RelaySubscribers(relay)
		return n, n == 1
	})

	client.Send(t, api.LiveUnsubscribe{Type: "unsubscribe", Sub: "feed"})
	testwait.Until(t, "the unsubscribed subscription leaves the relay", func() (int, bool) {
		n := testserver.RelaySubscribers(relay)
		return n, n == 0
	})
	apitest.RenameIssue(t, rig.Handler, issue, "Renamed after the unsubscribe")
	testserver.SubscribeEvents(t, client, "after", nil)
	if subscribers := testserver.RelaySubscribers(relay); subscribers != 1 {
		t.Fatalf("the relay holds %d subscriptions once after started, want after's alone: a stopped feed joined the relay again", subscribers)
	}
	if !client.Open() {
		t.Fatalf("the socket ended: %v", client.Err)
	}
}

// An events view names its kind and nothing else, and its resume a decimal event id; anything else
// is refused and starts nothing.
func TestAnEventsViewNamesOnlyItsKindAndItsSinceIsAnEventID(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveSocketClock: clocktest.Held()}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	preset, query, at, session := 7, "repo=acme/widgets", "2026-10-14T09:00:00Z", "6f1c5b1e-8a3c-4b7e-9a51-0d2f3c4b5a69"
	for _, test := range []struct {
		name  string
		frame api.LiveSubscribe
	}{
		{"a window", testserver.LiveSubscribe("a", core.LiveView{DeliveryLiveView: core.DeliveryLiveView{Kind: api.LiveEventsViewForTest, Window: &core.DeliveryLiveWindow{Preset: &preset}}}, "")},
		{"a query", testserver.LiveSubscribe("b", core.LiveView{DeliveryLiveView: core.DeliveryLiveView{Kind: api.LiveEventsViewForTest, Query: &query}}, "")},
		{"an at", testserver.LiveSubscribe("c", core.LiveView{DeliveryLiveView: core.DeliveryLiveView{Kind: api.LiveEventsViewForTest, At: &at}}, "")},
		{"a session", testserver.LiveSubscribe("d", core.LiveView{DeliveryLiveView: core.DeliveryLiveView{Kind: api.LiveEventsViewForTest}, SessionID: &session}, "")},
		{"a since that is not a number", testserver.LiveSubscribe("e", testserver.EventsView(), `{"since":"seven"}`)},
		{"a negative since", testserver.LiveSubscribe("f", testserver.EventsView(), `{"since":"-1"}`)},
		{"an empty since", testserver.LiveSubscribe("g", testserver.EventsView(), `{"since":""}`)},
	} {
		client.Send(t, test.frame)
		client.Refusal(t, test.frame.Sub, "INVALID_FRAME")
	}
	if !client.Open() {
		t.Fatalf("after every refused events view: the socket ended (%v)", client.Err)
	}
	relay := (*api.ServerEventRelayForTest(rig.Served))
	core.EventStreamRelayMuForTest(relay).Lock()
	starting := core.EventStreamRelayStartingForTest(relay) != nil
	core.EventStreamRelayMuForTest(relay).Unlock()
	if starting {
		t.Fatal("the relay is starting a generation after every events view was refused")
	}
	if subscribers := testserver.RelaySubscribers(relay); subscribers != 0 {
		t.Fatalf("the relay holds %d subscriptions after every events view was refused", subscribers)
	}
	if start := testserver.SubscribeEvents(t, client, "h", new(int64(0))); start != 0 {
		t.Fatalf("an events view resuming from 0 starts after %d", start)
	}
	if subscribers := testserver.RelaySubscribers(relay); subscribers != 1 {
		t.Fatalf("the relay holds %d subscriptions after h started, want 1", subscribers)
	}
	testserver.SubscribeEvents(t, client, "i", nil)
	if subscribers := testserver.RelaySubscribers(relay); subscribers != 2 {
		t.Fatalf("the relay holds %d subscriptions after i started, want 2", subscribers)
	}
}

// Every /ws/live event frame carries the display trees of the stored text its payload holds, in
// the envelope's own `trees` map keyed by the payload field's path: a browser can set no header
// on a socket, so the frame never waits to be asked. The tree is the one ReadForDisplay makes of
// that text.
//
//nolint:paralleltest // it sets pmdoc's block ID generator for the whole process (pmdoc.SetBlockIDGenerator in liveFixtureEventFrame).
func TestALiveEventFrameCarriesItsTrees(t *testing.T) {
	frame := testserver.LiveFixtureEventFrame(t)
	var carried struct {
		Trees map[string]json.RawMessage `json:"trees"`
	}
	if err := json.Unmarshal(frame.Event, &carried); err != nil {
		t.Fatalf("decode the frame's event: %v", err)
	}
	tree, held := carried.Trees["payload.body"]
	if !held {
		t.Fatalf("the frame carries trees %v, want one at payload.body", carried.Trees)
	}
	want := pmdoc.DisplayJSON(apitest.LiveFixtureEventBody, pmdoc.DisplayLatest)
	if !bytes.Equal(tree, want) {
		t.Errorf("payload.body tree\n\t%s\nwant ReadForDisplay's\n\t%s", tree, want)
	}
	if len(carried.Trees) != 1 {
		t.Errorf("the frame carries %d trees, want only the body's", len(carried.Trees))
	}
}

// An event frame's event is byte for byte the event's own encoding (json.Marshal of the event the
// log reads back, its display trees among them), so a page reads every event as it always has;
// the socket's writer keeps those bytes.
func TestAnEventFrameCarriesTheEventsOwnBytes(t *testing.T) {
	t.Parallel()
	event := apitest.LiveFixtureEvent()
	sent := event
	sent.Trees = core.EventDisplayTreesForTest(event)
	encoded, err := json.Marshal(sent)
	if err != nil {
		t.Fatalf("encode the event: %v", err)
	}
	frame := api.LiveEventFrameForTest("events-1", core.RelayedEventForTest{Event: event, Encoded: encoded})
	if frame.Type != "event" || frame.Sub != "events-1" || frame.ID != "42" {
		t.Fatalf("frame = %+v, want events-1's event 42", frame)
	}
	if !bytes.Equal(frame.Event, encoded) {
		t.Fatalf("the frame's event\n\t%s\ndiffers from the event's own encoding\n\t%s", frame.Event, encoded)
	}
	written, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("encode the frame as the socket's writer does: %v", err)
	}
	if !bytes.Contains(written, encoded) {
		t.Fatalf("the socket writes\n\t%s\nwhich does not carry the event's bytes\n\t%s", written, encoded)
	}
}

func TestGitHubHeadNoticesAreCoalescedLiveAndScopedToLinkedIssues(t *testing.T) {
	t.Parallel()
	const baseRepo, forkRepo = "acme/widgets", "fork/widgets"
	head := strings.Repeat("a", 40)
	clock := clocktest.New(time.Now())
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Clock: clock, LiveSocketClock: clocktest.Held(), Relay: true}, nil)
	db := rig.Database
	privateIssue := testserver.CreatePlainIssue(t, rig.Handler, "PRIV")
	publicIssue := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	apitest.SeedExec(t, db, "restrict the private issue", `
		update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	apitest.SeedExec(t, db, "three pulls with the same fork head, two linked", `
		insert into pull_request_heads
		    (repo, number, head_sha, head_ref, base_ref, state, event_at, issue_key, read_via)
		values
		    ($1, 7, $3, 'work', 'main', 'open', now(), $4, $2),
		    ($1, 8, $3, 'work', 'main', 'open', now(), null, $2),
		    ($1, 9, $3, 'work', 'main', 'open', now(), null, $2)`,
		baseRepo, forkRepo, head, privateIssue)
	apitest.SeedExec(t, db, "link the public issue to pull eight", `
		insert into issue_external_links (issue_key, url, kind)
		values ($1, 'https://github.com/acme/widgets/pull/8', 'github_pr')`, publicIssue)

	alice := rig.DialBuild(t, "dev", apitest.AsUser("alice")).ServedBy(db)
	bob := rig.DialBuild(t, "dev", apitest.AsUser("bob")).ServedBy(db)
	before := testserver.SubscribeEvents(t, alice, "alice", nil)
	testserver.SubscribeEvents(t, bob, "bob", nil)
	want := func(client *testserver.SocketClient, sub string, number int, state string) {
		t.Helper()
		frame := testserver.EventFeedFrame(t, client, "a GitHub head notice")
		expected := api.LiveGitHubHeadChanged{Type: "github_head_changed", Sub: sub, Repo: baseRepo, Number: number, Head: head, State: state}
		if frame != expected {
			t.Fatalf("frame for %s = %+v, want %+v", sub, frame, expected)
		}
	}
	flush := func(repo string, number int) {
		t.Helper()
		notices := api.ServerGitHubHeadNoticesForTest(rig.Served)
		horizontest.PollInProcess(t, "the GitHub notice reaches the listener", db, func() bool {
			_, pulls := api.QueuedGitHubHeadForTest(notices, api.NewGitHubHeadKeyForTest(repo, head))
			return slices.Contains(pulls, number)
		})
		clock.Advance(api.GitHubHeadNoticeWaitForTest)
	}

	apitest.SeedExec(t, db, "the first CI generation and its repository ID alias", `
		insert into ci_head_evidence (repo, head_sha, generation)
		values ($1, $2, 1), ('id:123', $2, 1)`, forkRepo, head)
	for _, generation := range []int{2, 3} {
		apitest.SeedExec(t, db, "another CI generation before the notice flushes", `
			update ci_head_evidence set generation = $3 where repo = $1 and head_sha = $2`,
			forkRepo, head, generation)
	}
	const marker = 99
	apitest.SeedExec(t, db, "mark the end of the CI notice batch", `
		select pg_notify('dispatch_github_head_changed',
		    json_build_object('repo', $1::text, 'head', $2::text, 'number', $3::int)::text)`,
		forkRepo, head, marker)
	flush(forkRepo, marker)
	want(alice, "alice", 7, "")
	want(alice, "alice", 8, "")
	want(bob, "bob", 8, "")
	if got := apitest.EventHead(t, db); got != before {
		t.Fatalf("CI notices wrote event ids through %d, want the same head %d", got, before)
	}

	for _, state := range []string{"closed", "open", "closed"} {
		apitest.SeedExec(t, db, "the pull's close or reopen", `
			update pull_request_heads set state = $3, event_at = event_at + interval '1 second'
			where repo = $1 and head_sha = $2 and number = 7`, baseRepo, head, state)
		flush(baseRepo, 7)
		want(alice, "alice", 7, state)
	}
}

func TestGitHubCINoticesTrackTheVerdictAndTheFirstWholeRecord(t *testing.T) {
	t.Parallel()
	const repo = "acme/verdict"
	head := strings.Repeat("e", 40)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Clock: clocktest.Held(), Relay: true}, nil)
	db := rig.Database
	issue := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	notices := api.ServerGitHubHeadNoticesForTest(rig.Served)
	feed, unsubscribe := api.SubscribeGitHubHeadsForTest(notices)
	defer unsubscribe()
	key := api.NewGitHubHeadKeyForTest(repo, head)
	apitest.SeedExec(t, db, "a linked pull", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, issue_key)
		values ($1, 7, $2, 'work', 'main', 'open', now(), $3)`, repo, head, issue)
	horizontest.PollInProcess(t, "the pull notice reaches the listener", db, func() bool {
		_, pulls := api.QueuedGitHubHeadForTest(notices, key)
		return len(pulls) == 1
	})
	api.FlushGitHubHeadForTest(notices, key)
	testwait.Receive(t, "the linked pull notice", feed)
	check := func(want, whole bool) {
		t.Helper()
		horizontest.PollInProcess(t, "the CI notice reaches the listener", db, func() bool {
			ci, _ := api.QueuedGitHubHeadForTest(notices, key)
			return ci
		})
		api.FlushGitHubHeadForTest(notices, key)
		select {
		case frames := <-feed:
			if !want || len(frames) != 1 || api.GitHubHeadFrameForTest(frames[0]).Head != head ||
				(api.GitHubHeadFrameForTest(frames[0]).Whole != nil && *api.GitHubHeadFrameForTest(frames[0]).Whole) != whole {
				t.Errorf("got frames %+v, wanted one: %t", frames, want)
			}
		default:
			if want {
				t.Error("the changed CI verdict or newly whole record sent no frame")
			}
		}
	}
	writer := cieventstest.New(t, db.Pool)
	run := cieventstest.Run{Repo: repo, SHA: head, Name: "build", ID: 11, SuiteID: 12, Status: "in_progress"}
	writer.Runs(run)
	check(true, false)
	pending := run
	pending.Name, pending.ID = "lint", 13
	writer.Runs(pending)
	check(false, false)
	run.Status, run.Conclusion = "completed", "failure"
	writer.Runs(run)
	check(true, false)
	pending.Status, pending.Conclusion = "completed", "success"
	writer.Runs(pending)
	check(false, false)
	writer.Suite(cieventstest.Suite{Repo: repo, SHA: head, ID: 12, Count: 2})
	check(true, true)

	apitest.SeedExec(t, db, "the same pull closes", `
		update pull_request_heads set state = 'closed', event_at = now()
		where repo = $1 and number = 7`, repo)
	writer.Runs(cieventstest.Run{
		Repo: repo, SHA: head, Name: "new suite", ID: 21, SuiteID: 22, Status: "in_progress",
	})
	horizontest.PollInProcess(t, "the state and CI changes share a batch", db, func() bool {
		ci, pulls := api.QueuedGitHubHeadForTest(notices, key)
		return ci && len(pulls) == 1
	})
	api.FlushGitHubHeadForTest(notices, key)
	frames := testwait.Receive(t, "the combined state and CI notice", feed)
	if len(frames) != 1 || api.GitHubHeadFrameForTest(frames[0]).State != "closed" {
		t.Fatalf("got frames %+v, want one with state closed", frames)
	}
	wire, err := json.Marshal(api.GitHubHeadFrameForTest(frames[0]))
	if err != nil {
		t.Fatalf("encode the combined notice: %v", err)
	}
	if !bytes.Contains(wire, []byte(`"whole":false`)) {
		t.Errorf("the combined notice %s must say the record is now incomplete", wire)
	}
}

func TestGitHubHeadNoticesFindThePullAddressTheCardAccepts(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const url = "https://github.com/" + repo + "/pull/7"
	head := strings.Repeat("b", 40)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Relay: true}, nil)
	db := rig.Database
	issue := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	apitest.SeedExec(t, db, "a pull linked only from its external URL", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at)
		values ($1, 7, $2, 'work', 'main', 'open', now())`, repo, head)
	apitest.SeedExec(t, db, "the external link", `insert into issue_external_links (issue_key, url, kind)
		values ($1, $2, 'github_pr')`, issue, url)
	for _, address := range []string{
		url,
		url + "/",
		"https://github.com/Acme/WidGets/pull/7",
		url + "?tab=checks",
		url + "/#discussion",
	} {
		t.Run(address, func(t *testing.T) {
			apitest.SeedExec(t, db, "write the link as a reader supplied it", `
				update issue_external_links set url = $2 where issue_key = $1`, issue, address)
			for _, batch := range []struct {
				ci    bool
				pulls []int
			}{{ci: true}, {pulls: []int{7}}} {
				heads, err := api.LinkedGitHubHeadsForTest(rig.Served, t.Context(), api.NewGitHubHeadKeyForTest(repo, head), batch.ci, batch.pulls)
				if err != nil || len(heads) != 1 || heads[0].Number != 7 || heads[0].Head != head {
					t.Errorf("lookup of %s with %+v returned %+v, %v, want one frame for pull seven at %s", address, batch, heads, err, head)
				}
			}
		})
	}
}

func TestAClosingPullStillReceivesAChangedCIVerdict(t *testing.T) {
	t.Parallel()
	const repo = "acme/post-merge-ci"
	head := strings.Repeat("c", 40)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Clock: clocktest.Held(), Relay: true}, nil)
	db := rig.Database
	issue := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	notices := api.ServerGitHubHeadNoticesForTest(rig.Served)
	feed, unsubscribe := api.SubscribeGitHubHeadsForTest(notices)
	defer unsubscribe()
	key := api.NewGitHubHeadKeyForTest(repo, head)
	apitest.SeedExec(t, db, "the linked pull has already merged", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, issue_key)
		values ($1, 7, $2, 'work', 'main', 'merged', now(), $3),
		       ($1, 8, $2, 'work', 'main', 'closed', now(), $3)`, repo, head, issue)
	horizontest.PollInProcess(t, "both pull notices reach the listener", db, func() bool {
		_, pulls := api.QueuedGitHubHeadForTest(notices, key)
		return len(pulls) == 2
	})
	api.FlushGitHubHeadForTest(notices, key)
	if frames := testwait.Receive(t, "both pull-state frames", feed); len(frames) != 2 {
		t.Fatalf("got %+v, want both numbered state notices before the CI write", frames)
	}
	cieventstest.New(t, db.Pool).Head(cieventstest.Run{
		Repo: repo, SHA: head, Name: "late check", ID: 11, SuiteID: 12, Conclusion: "failure",
	})
	horizontest.PollInProcess(t, "the late CI notice reaches the listener", db, func() bool {
		ci, _ := api.QueuedGitHubHeadForTest(notices, key)
		return ci
	})
	api.FlushGitHubHeadForTest(notices, key)
	select {
	case frames := <-feed:
		if len(frames) != 2 || api.GitHubHeadFrameForTest(frames[0]).Number != 7 || api.GitHubHeadFrameForTest(frames[1]).Number != 8 {
			t.Errorf("got %+v, want CI notices for the linked merged and closed pulls", frames)
		}
	default:
		t.Error("the check finished after merge and Dispatch sent neither linked pull a CI notice")
	}
}

func TestGitHubNoticeGapsEndTheLiveFeed(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"the listener reconnects", "access changes before delivery", "the linked-head lookup fails", "the CI verdict lookup fails"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var sql string
			switch name {
			case "the linked-head lookup fails":
				sql = "with spellings as materialized"
			case "the CI verdict lookup fails":
				sql = "from ci_check_runs where lower(repo) = lower(asked.repo) and head_sha = asked.sha"
			}
			probe := &failedGitHubNoticeLookup{sql: sql}
			options := testserver.TestServerOptions{Relay: true, Clock: clocktest.Held()}
			if sql != "" {
				options.Store = storetest.TracedStore(t, storetest.Open(t), probe)
			}
			rig := testserver.NewLiveSocketRig(t, options, nil)
			const repo = "acme/verdict"
			head := strings.Repeat("e", 40)
			if name == "the CI verdict lookup fails" {
				issue := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
				apitest.SeedExec(t, rig.Database, "link one pull on the head", `
					insert into pull_request_heads
						(repo, number, head_sha, head_ref, base_ref, state, event_at, issue_key)
					values ($1, 7, $2, 'work', 'main', 'open', now(), $3)`, repo, head, issue)
			}
			client := rig.DialBuild(t, "dev", apitest.AsUser("alice")).ServedBy(rig.Database)
			testserver.SubscribeEvents(t, client, "feed", nil)
			notices := api.ServerGitHubHeadNoticesForTest(rig.Served)
			switch name {
			case "the listener reconnects":
				api.ResetGitHubHeadsForTest(notices)
			case "the linked-head lookup fails":
				head := strings.Repeat("a", 40)
				api.ChangeGitHubHeadForTest(notices, `{"repo":"acme/widgets","head":"`+head+`"}`)
				api.FlushGitHubHeadForTest(notices, api.NewGitHubHeadKeyForTest("acme/widgets", head))
				if !probe.failed.Load() {
					t.Fatal("the failed lookup control was not reached")
				}
			case "the CI verdict lookup fails":
				api.ChangeGitHubHeadForTest(notices, `{"repo":"`+repo+`","head":"`+head+`"}`)
				api.FlushGitHubHeadForTest(notices, api.NewGitHubHeadKeyForTest(repo, head))
				if !probe.failed.Load() {
					t.Fatal("the failed CI verdict control was not reached")
				}
			case "access changes before delivery":
				epoch := api.ServerSocketAccessForTest(rig.Served).Epoch()
				api.ServerSocketAccessForTest(rig.Served).Invalidate()
				api.SendGitHubHeadsForTest(notices, epoch, nil, api.LiveGitHubHeadChanged{})
			}
			frame := testserver.EventFeedFrame(t, client, "the feed to end after the notice gap")
			if frame != (api.LiveEnded{Type: "ended", Sub: "feed", Reason: "behind"}) {
				t.Fatalf("got %+v, want the feed to end behind", frame)
			}
			testserver.SubscribeEvents(t, client, "feed", new(int64))
		})
	}
}

type failedGitHubNoticeLookup struct {
	sql    string
	failed atomic.Bool
}

func (p *failedGitHubNoticeLookup) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if p.sql == "" || !strings.Contains(data.SQL, p.sql) {
		return ctx
	}
	p.failed.Store(true)
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	return stopped
}

func (*failedGitHubNoticeLookup) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
