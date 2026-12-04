package api

// route_sweep_sockets_test.go holds the sweep's socket rows (sweepSockets): each view of GET
// /ws/live and GET /ws/doc/{room}, subscribed by rlsOwner, who reads TGT, and by rlsMember, who does
// not, in each order, each judged by what the sweep asks of a frame and a replayed event.

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
)

// sweepSocketBuilders is the socket row of each view GET /ws/live serves, by its kind, and of
// GET /ws/doc/{room}: the subscriptions each row makes, its control and the writes it judges.
func sweepSocketBuilders() map[string]sweepSocketRow {
	view := func(view LiveView) sweepSocketTarget { return sweepSocketTarget{view: &view} }
	delivery := func(kind string) sweepSocketRow {
		return func(_ *testing.T, w *sweepWorld) sweepSocketCall {
			at := w.clock.Now()
			window := timelineRange(at.Add(-48*time.Hour), at.Add(time.Hour), "")
			gone := timelineRange(at.Add(-400*24*time.Hour), at.Add(-399*24*time.Hour), "")
			if kind == deliveryLivePipeline {
				window, gone = livePipelineView(&at), livePipelineView(new(at.Add(-400*24*time.Hour)))
			}
			window.Kind, gone.Kind = kind, kind
			numbers := &atomic.Int64{}
			return sweepSocketCall{
				control: w.alice,
				hidden:  view(LiveView{DeliveryLiveView: window}), listed: view(LiveView{DeliveryLiveView: window}),
				missing: view(LiveView{DeliveryLiveView: gone}),
				hiddenWrite: func(t *testing.T) string {
					n := 200 + int(numbers.Add(1))
					if kind == deliveryLivePipeline {
						sweepDeployRun(t, w.database.Pool, sweepTargetRepo, int64(9000+n), at.Add(-30*time.Minute), "build / unit")
						return strconv.Itoa(9000 + n)
					}
					return w.sweepPullRequest(t, n, w.hidden.issues[0], at.Add(-time.Hour))
				},
				witness: func(t *testing.T) string {
					return w.sweepPullRequest(t, 300+int(numbers.Add(1)), w.visible.listIssues[0], at.Add(-time.Hour))
				},
			}
		}
	}
	legion := func(kind string, of func(w *sweepWorld) (hidden, listed, missing string)) sweepSocketRow {
		return func(_ *testing.T, w *sweepWorld) sweepSocketCall {
			hidden, listed, missing := of(w)
			at := func(name string) sweepSocketTarget {
				if kind == legionBoardView {
					return view(LiveView{DeliveryLiveView: legionView(name)})
				}
				return view(LiveView{DeliveryLiveView: DeliveryLiveView{Kind: legionIssueView, Issue: json.RawMessage(strconv.Quote(name))}})
			}
			return sweepSocketCall{control: w.alice, hidden: at(hidden), listed: at(listed), missing: at(missing)}
		}
	}
	return map[string]sweepSocketRow{
		liveEventsView: func(_ *testing.T, w *sweepWorld) sweepSocketCall {
			events := view(eventsView())
			retitles, turns := &atomic.Int64{}, &atomic.Int64{}
			return sweepSocketCall{
				control: w.alice, hidden: events, listed: events, missing: events,
				hiddenWrite: func(t *testing.T) string {
					return w.retitleIssue(t, w.hidden.issues[0], fmt.Sprintf("The %sissue %s issue, retitled for the live sweep %d", sweepWord, rlsCommonWord, retitles.Add(1)))
				},
				// The witness hands the LIST ask to rlsMember and back in turn: each is an ask.asked_of
				// event of LIST-1, whose payload carries the ask's id and its read-time counts.
				witness: func(t *testing.T) string {
					askedOf := rlsMember
					if turns.Add(1)%2 == 0 {
						askedOf = rlsOwner
					}
					w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/asks/"+w.visible.ask+"/asked-of", map[string]any{"asked_of": askedOf}, http.StatusOK)
					return w.visible.ask
				},
			}
		},
		liveAgentView: func(_ *testing.T, w *sweepWorld) sweepSocketCall {
			// agentStreamSessionID accepts only session UUIDs, so the agent view row gives its
			// target, witness and missing sessions UUIDs of their own (tied to TGT and LIST in
			// agentSocket), without changing the non-UUID session ids every other row uses.
			hidden, listed, missing := uuid.NewString(), uuid.NewString(), uuid.NewString()
			frames := &atomic.Int64{}
			publish := func(session string) func(t *testing.T) string {
				return func(*testing.T) string {
					marker := fmt.Sprintf("the sweep's batch %d of %s", frames.Add(1), session)
					w.stream.Publish(session, agentstream.Frame(`{"v":1,"kind":"turn","from":`+strconv.Quote(marker)+`}`))
					return marker
				}
			}
			return sweepSocketCall{
				control: w.alice,
				hidden:  view(agentView(hidden)), listed: view(agentView(listed)),
				missing:     view(agentView(missing)),
				hiddenWrite: publish(hidden), witness: publish(listed),
			}
		},
		deliveryLiveTimeline: delivery(deliveryLiveTimeline),
		deliveryLiveMeasures: delivery(deliveryLiveMeasures),
		deliveryLivePipeline: delivery(deliveryLivePipeline),
		legionBoardView: legion(legionBoardView, func(*sweepWorld) (string, string, string) {
			return sweepTarget, sweepListed, rlsMissingProject
		}),
		legionIssueView: legion(legionIssueView, func(w *sweepWorld) (string, string, string) {
			return w.hidden.issues[0], w.visible.listIssues[0], rlsMissingIssue
		}),
		sweepDocumentSocketPattern: func(_ *testing.T, w *sweepWorld) sweepSocketCall {
			return sweepSocketCall{
				control: w.alice,
				hidden:  sweepSocketTarget{room: w.hidden.notes}, listed: sweepSocketTarget{room: w.visible.guide},
				missing: sweepSocketTarget{room: missingUUID()},
			}
		},
	}
}

// sweepPullRequest stores sweepTargetRepo's pull request n, merged at merged, as issue's, and
// answers its id.
func (w *sweepWorld) sweepPullRequest(t *testing.T, n int, issue string, merged time.Time) string {
	t.Helper()
	pr := hubPR(n, merged)
	pr.Repo, pr.IssueKey = sweepTargetRepo, &issue
	upsertPR(t, w.database, pr)
	return fmt.Sprintf("%s#%d", sweepTargetRepo, n)
}

// sockets is the world's server on a listener of its own, as the socket rows' helpers read it: its
// one issue of TGT and of LIST, and TGT's spec.
func (w *sweepWorld) sockets(t *testing.T) *socketWorld {
	t.Helper()
	url, held := serveSockets(t, w.rlsServer)
	return &socketWorld{
		rlsServer: w.rlsServer, url: url, held: held, stream: w.stream,
		issue: map[string]string{sweepTarget: w.hidden.issues[0], sweepListed: w.visible.listIssues[0]},
		spec:  map[string]string{sweepTarget: w.hidden.spec},
	}
}

// sweepOrders are the two orders the two subscribers of a socket row subscribe in.
var sweepOrders = []struct {
	name       string
	aliceFirst bool
}{{"alice first", true}, {"bob first", false}}

// sweepSocketRows is the subtest of each socket row (sweepSockets), each on a world of its own, all
// at once, as many as slots holds, each world's access service account service.
func sweepSocketRows(t *testing.T, slots sweepSlots, service *sweepAccessService) {
	var rows sync.WaitGroup
	for _, key := range slices.Sorted(maps.Keys(sweepSockets)) {
		rows.Go(func() {
			slots.run(t, key, func(t *testing.T) {
				world := newSweepWorld(t, true, service)
				call := sweepSockets[key](t, world)
				judge := &sweepJudge{world: world, markers: world.sweepMarkers()}
				sockets := world.sockets(t)
				switch key {
				case liveEventsView:
					judge.eventsSocket(t, sockets, call)
				case liveAgentView:
					judge.agentSocket(t, sockets, call)
				case deliveryLiveTimeline, deliveryLiveMeasures, deliveryLivePipeline:
					judge.deliverySocket(t, sockets, key, call)
				case legionBoardView, legionIssueView:
					judge.legionSocket(t, sockets, key, call)
				case sweepDocumentSocketPattern:
					judge.documentSocket(t, sockets, call)
				default:
					t.Fatalf("sweepSockets holds %s, which no socket judge reads", key)
				}
			})
		})
	}
	rows.Wait()
}

// requireNoMarkerIn fails t for each of frames that holds a marker of a hidden item once sent, the
// values the subscription itself named, are masked.
func (j *sweepJudge) requireNoMarkerIn(t *testing.T, what string, sent []string, frames ...any) {
	t.Helper()
	for _, frame := range frames {
		encoded, err := json.Marshal(frame)
		if err != nil {
			t.Fatalf("encode %T: %v", frame, err)
		}
		if found := j.markerIn(sweepMask(string(encoded), append(slices.Clone(sent), sweepPublicValues()...))); found != "" {
			t.Errorf("%s: a frame holds a marker of a hidden item: %s", what, found)
		}
	}
}

// eventsSocket is the events view's row: rlsOwner and rlsMember subscribe, in each order; TGT's
// write reaches rlsOwner, and the later LIST write, the witness, reaches both, with nothing of TGT
// before it in rlsMember's feed; each resumes from before both, and the replay is judged the same
// way. The witness is an event of an ask of LIST-1 that a remark of TGT cites, and each subscriber's
// frame of it equals the same event in its own GET /api/v2/events, its referenced_by_count among
// it, which counts the citation for rlsOwner alone. Then each resumes from before the world's
// remarks on LIST-3 that cite hidden rows (guideCite, fileCite), and the replay serves rlsMember
// their events with no marker of a hidden item, and rlsOwner the same events holding one.
func (j *sweepJudge) eventsSocket(t *testing.T, sockets *socketWorld, call sweepSocketCall) {
	w := j.world
	createThreadComment(t, w.handler, w.hidden.issues[0], map[string]any{
		"body": "The " + sweepWord + "count remark cites dispatch://" + w.visible.listIssues[0] + "/ask/" + w.visible.ask + ".",
	}, rlsOwner)
	w.awaitWork(t)
	for _, order := range sweepOrders {
		t.Run(order.name, func(t *testing.T) {
			alice, bob := sockets.dial(t, rlsOwner), sockets.dial(t, rlsMember)
			var aliceSince, bobSince int64
			if order.aliceFirst {
				aliceSince, bobSince = subscribeEvents(t, alice, "e", nil), subscribeEvents(t, bob, "e", nil)
			} else {
				bobSince = subscribeEvents(t, bob, "e", nil)
				aliceSince = subscribeEvents(t, alice, "e", nil)
			}
			hidden := call.hiddenWrite(t)
			witness := call.witness(t)
			requireMarker(t, "alice's feed to TGT's write", feedUntil(t, alice, "e", hidden))
			aliceWitness := feedUntil(t, alice, "e", witness)
			requireMarker(t, "alice's feed to the witness", aliceWitness)
			bobRead := feedUntil(t, bob, "e", witness)
			requireMarker(t, "bob's feed to the witness", bobRead)
			sockets.requireNoneOf(t, "bob's feed", bobRead.events, sweepTarget)
			j.requireNoMarkerIn(t, "bob's feed", nil, sweepEventsAsAny(bobRead.events)...)
			aliceCount := j.requireFrameIsLogged(t, "alice", w.alice, aliceWitness.events[len(aliceWitness.events)-1])
			bobCount := j.requireFrameIsLogged(t, "bob", w.readers[sweepReaderRoles[0]], bobRead.events[len(bobRead.events)-1])
			if aliceCount != bobCount+1 {
				t.Errorf("the witness's frame counts %d citations of the ask for alice and %d for bob, want one more for alice: TGT's remark cites it, so the comparison proves nothing",
					aliceCount, bobCount)
			}
			t.Logf("%s: TGT's write reached alice and not bob; the witness reached both, its referenced_by_count %d for alice and %d for bob, each as its own GET /api/v2/events gives it",
				order.name, aliceCount, bobCount)

			subscribeEventsStart(t, alice, "e", &aliceSince)
			requireMarker(t, "alice's replay to TGT's write", feedUntil(t, alice, "e", hidden))
			sockets.requireNothingOfAfterResubscribe(t, bob, "e", bobSince, sweepTarget, sweepListed, "the sweep's "+order.name)
			t.Logf("%s: alice's resume from %d replayed TGT's write; bob's resume from %d replayed nothing of TGT's", order.name, aliceSince, bobSince)
		})
	}
	t.Run("the remarks citing hidden rows, replayed", func(t *testing.T) {
		remarks := []string{w.hidden.guideCite, w.hidden.fileCite}
		var since int64
		if err := w.database.Pool.QueryRow(t.Context(),
			`select min(id) - 1 from events where type like 'comment.%' and payload->>'id' = any($1)`, remarks).Scan(&since); err != nil {
			t.Fatalf("read the id before the first event of the remarks citing hidden rows: %v", err)
		}
		alice, bob := sockets.dial(t, rlsOwner), sockets.dial(t, rlsMember)
		for name, client := range map[string]*socketClient{"alice": alice, "bob": bob} {
			if start := subscribeEventsStart(t, client, "c", &since); !start.ReplayComplete {
				t.Fatalf("%s's resume from %d is replayed nothing (replay_complete false), so the row proves nothing", name, since)
			}
		}
		witness := call.witness(t)
		aliceRead, bobRead := feedUntil(t, alice, "c", witness), feedUntil(t, bob, "c", witness)
		requireMarker(t, "alice's replay of the remarks to the witness", aliceRead)
		requireMarker(t, "bob's replay of the remarks to the witness", bobRead)
		j.requireNoMarkerIn(t, "bob's replay of the remarks", nil, sweepEventsAsAny(bobRead.events)...)
		// ofRemarks is how many of events are the remarks', and how many of those hold a marker
		// of a hidden item.
		ofRemarks := func(events []socketEvent) (remarked, marked int) {
			for _, event := range events {
				var header struct {
					ID string `json:"id"`
				}
				if err := json.Unmarshal(event.Payload, &header); err != nil || !slices.Contains(remarks, header.ID) {
					continue
				}
				remarked++
				if j.markerIn(sweepMask(string(event.Payload), sweepPublicValues())) != "" {
					marked++
				}
			}
			return remarked, marked
		}
		bobs, _ := ofRemarks(bobRead.events)
		alices, marked := ofRemarks(aliceRead.events)
		if bobs == 0 || bobs != alices {
			t.Errorf("bob's replay holds %d events of the remarks citing hidden rows and alice's %d, want the same number, more than none", bobs, alices)
		}
		if marked == 0 {
			t.Errorf("alice's replay holds no event of the remarks citing hidden rows that holds a marker of a hidden item, so bob's proves nothing")
		}
		t.Logf("a resume from %d replays bob %d events of the remarks citing hidden rows, none holding a marker, and alice %d, %d holding one",
			since, bobs, alices, marked)
	})
}

// sweepEventsAsAny is events as frames requireNoMarkerIn reads.
func sweepEventsAsAny(events []socketEvent) []any {
	frames := make([]any, len(events))
	for at, event := range events {
		frames[at] = event
	}
	return frames
}

// requireFrameIsLogged fails t unless event, a live frame's event of who's, equals the same event in
// who's own GET /api/v2/events, payload whole, and answers the payload's referenced_by_count.
func (j *sweepJudge) requireFrameIsLogged(t *testing.T, name string, who sweepCredential, event socketEvent) int {
	t.Helper()
	target := fmt.Sprintf("/api/v2/events?after=%d&limit=1", event.ID-1)
	response := j.world.serve(t, who.present(t, sweepSend{method: http.MethodGet, target: target}))
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s answered %d %s", target, name, response.Code, cutBody(response.Body.String()))
	}
	page := decodeBody[struct {
		Items []struct {
			ID      int64           `json:"id"`
			Payload json.RawMessage `json:"payload"`
		} `json:"items"`
	}](t, response)
	if len(page.Items) != 1 || page.Items[0].ID != event.ID {
		t.Fatalf("GET %s as %s answered %s, want the event %d", target, name, cutBody(response.Body.String()), event.ID)
	}
	var live, logged map[string]any
	if err := json.Unmarshal(event.Payload, &live); err != nil {
		t.Fatalf("decode the live payload of event %d: %v", event.ID, err)
	}
	if err := json.Unmarshal(page.Items[0].Payload, &logged); err != nil {
		t.Fatalf("decode the logged payload of event %d: %v", event.ID, err)
	}
	if !reflect.DeepEqual(live, logged) {
		t.Errorf("%s's live frame of event %d (%s) differs from the same event in %s's GET /api/v2/events in %s:\nlive:   %s\nlogged: %s",
			name, event.ID, event.Type, name, strings.Join(sweepDifferingFields(live, logged), ", "), event.Payload, page.Items[0].Payload)
	}
	count, ok := logged["referenced_by_count"].(float64)
	if !ok {
		t.Fatalf("event %d (%s) in %s's GET /api/v2/events carries no referenced_by_count: %s", event.ID, event.Type, name, page.Items[0].Payload)
	}
	return int(count)
}

// sweepDifferingFields is the fields of the two payloads whose values differ, or that only one of
// them carries, sorted.
func sweepDifferingFields(live, logged map[string]any) []string {
	carried := map[string]any{}
	maps.Copy(carried, live)
	maps.Copy(carried, logged)
	fields := []string{}
	for _, field := range slices.Sorted(maps.Keys(carried)) {
		liveValue, inLive := live[field]
		loggedValue, inLogged := logged[field]
		if inLive != inLogged || !reflect.DeepEqual(liveValue, loggedValue) {
			fields = append(fields, field)
		}
	}
	return fields
}

// agentSocket is the agent view's row: rlsMember's subscription to sweepTargetSession's
// conversation, a session of TGT, answers as his subscription to a session nobody answers for, in
// each order beside rlsOwner's, which opens as a streaming session's and is sent the session's next
// batch; his subscription to sweepListedSession's, a session of LIST, opens as a streaming session's
// and is sent its next batch, the witness, with nothing of TGT's session before it.
func (j *sweepJudge) agentSocket(t *testing.T, sockets *socketWorld, call sweepSocketCall) {
	w := j.world
	hidden, listed, missing := *call.hidden.view.SessionID, *call.listed.view.SessionID, *call.missing.view.SessionID
	sockets.sessionActsIn(t, hidden, sweepTarget)
	sockets.sessionActsIn(t, listed, sweepListed)
	sockets.tieSession(t, hidden, rlsOwner)
	sockets.tieSession(t, listed, rlsMember)
	w.stream.SetReplay(hidden, agentstream.Frame(socketReplay))
	w.stream.SetReplay(listed, agentstream.Frame(socketReplay))
	for _, order := range sweepOrders {
		t.Run(order.name, func(t *testing.T) {
			alice, bob := sockets.dial(t, rlsOwner), sockets.dial(t, rlsMember)
			bob.subscribeAgent(t, "m", missing)
			want := bob.agentFrame(t, "m", agentEventResponder)
			if want != agentNotResponding {
				t.Fatalf("the view of a session nobody answers for opens with %s, want %s: the comparison proves nothing", want, agentNotResponding)
			}
			bobsHidden := func() {
				bob.subscribeAgent(t, "h", hidden)
				if got := bob.agentFrame(t, "h", agentEventResponder); got != want {
					t.Errorf("bob's view of %s, a session of TGT, opens with %s, want %s, as a session nobody answers for", hidden, got, want)
				}
			}
			if order.aliceFirst {
				requireAgentView(t, alice, "h", hidden)
				bobsHidden()
			} else {
				watchesBefore := w.stream.Watches(hidden)
				bobsHidden()
				if watches := w.stream.Watches(hidden) - watchesBefore; watches != 0 {
					t.Errorf("the relay told %s %d times that a viewer is attached once bob subscribed, want never", hidden, watches)
				}
				requireAgentView(t, alice, "h", hidden)
			}
			requireAgentView(t, bob, "l", listed)
			marker := call.hiddenWrite(t)
			if data := alice.agentFrame(t, "h", agentEventFrame); !strings.Contains(string(data), marker) {
				t.Errorf("alice's view of %s was sent %s, want the batch %q", hidden, data, marker)
			}
			witness := call.witness(t)
			switch frame := bob.next(t, "the witness's batch in bob's view of "+listed).(type) {
			case LiveAgentFrame:
				if frame.Sub != "l" || !strings.Contains(string(frame.Data), witness) {
					t.Errorf("bob's socket was sent %+v before the witness's batch %q of %s: his view of %s was sent a batch", frame, witness, listed, hidden)
				}
			default:
				t.Errorf("bob's socket was sent %+v, want the witness's batch of %s", frame, listed)
			}
			t.Logf("%s: bob's view of %s opened as the view of %s, a session nobody answers for (%s); alice's was sent its batch; bob's view of %s was sent the witness",
				order.name, hidden, missing, want, listed)
		})
	}
}

// deliverySocket is a delivery view's row: rlsOwner and rlsMember subscribe one view, in each order,
// each holding TGT's pull request and LIST's, and each is sent its own GET route's body: alice's
// holds TGT's data and bob's does not. TGT's write and then LIST's, the witness, land on alice's
// view as her GET route answers it; once they have, bob subscribes the view again, and every frame
// before that new subscription's snapshot applied to his view lands on his GET route's body, as the
// new snapshot does, and holds nothing of TGT's.
func (j *sweepJudge) deliverySocket(t *testing.T, sockets *socketWorld, kind string, call sweepSocketCall) {
	w := j.world
	at := w.clock.Now()
	w.sweepPullRequest(t, 101, w.hidden.issues[0], at.Add(-3*time.Hour))
	w.sweepPullRequest(t, 102, w.visible.listIssues[0], at.Add(-2*time.Hour))
	view := call.hidden.view.DeliveryLiveView
	query := ""
	if kind == deliveryLivePipeline {
		query = "at=" + *view.At
	}
	own := func(t *testing.T, login string, body json.RawMessage) json.RawMessage {
		t.Helper()
		return json.RawMessage(w.asOK(t, login, http.MethodGet, windowTarget(t, kind, body, query), nil, http.StatusOK).Body.Bytes())
	}
	same := func(a, b json.RawMessage) bool {
		return reflect.DeepEqual(withoutComputedAt(t, a), withoutComputedAt(t, b))
	}
	for _, order := range sweepOrders {
		t.Run(order.name, func(t *testing.T) {
			alice, bob := sockets.dial(t, rlsOwner), sockets.dial(t, rlsMember)
			first, second := alice, bob
			if !order.aliceFirst {
				first, second = bob, alice
			}
			first.send(t, deliverySubscribe("d", view))
			firstHeld := snapshotOf(t, first, "d").Body
			second.send(t, deliverySubscribe("d", view))
			secondHeld := snapshotOf(t, second, "d").Body
			aliceHeld, bobHeld := firstHeld, secondHeld
			if !order.aliceFirst {
				aliceHeld, bobHeld = secondHeld, firstHeld
			}
			aliceOwn, bobOwn := own(t, rlsOwner, aliceHeld), own(t, rlsMember, bobHeld)
			if !same(aliceHeld, aliceOwn) {
				t.Errorf("alice's snapshot of the %s view differs from her GET route's body:\nlive: %s\nGET:  %s", kind, aliceHeld, aliceOwn)
			}
			if !same(bobHeld, bobOwn) {
				t.Errorf("bob's snapshot of the %s view differs from his GET route's body:\nlive: %s\nGET:  %s", kind, bobHeld, bobOwn)
			}
			if same(aliceOwn, bobOwn) {
				t.Errorf("the %s view's GET route answers alice and bob one body, though alice reads TGT's pull request: the comparison proves nothing: %s", kind, aliceOwn)
			}
			j.requireNoMarkerIn(t, "bob's snapshot of the "+kind+" view", nil, bobHeld)

			hidden := call.hiddenWrite(t)
			witness := call.witness(t)
			w.awaitWork(t)
			w.served.deliveryHub.catchUpNow()
			due := w.clock.Now().Add(viewQuiet)
			w.clock.AwaitArmedAt(t, "the delivery hub's quiet timer for "+kind, due)
			w.clock.Advance(viewQuiet)
			aliceAfter := own(t, rlsOwner, aliceHeld)
			for !same(aliceHeld, aliceAfter) {
				switch frame := alice.next(t, "alice's "+kind+" view to land on her GET route's body after "+hidden+" and "+witness).(type) {
				case DeliveryLiveDelta:
					aliceHeld = applyLiveDelta(t, kind, aliceHeld, frame)
				case DeliveryLiveFreshness:
				default:
					t.Fatalf("alice's %s view was sent %+v, want its deltas", kind, frame)
				}
			}
			bob.send(t, deliverySubscribe("w", view))
			var fresh json.RawMessage
			for fresh == nil {
				frame := bob.next(t, "bob's new subscription of the "+kind+" view, after "+hidden+" and "+witness)
				j.requireNoMarkerIn(t, "a frame of bob's "+kind+" view", nil, frame)
				switch frame := frame.(type) {
				case DeliveryLiveDelta:
					if frame.Sub == "d" {
						bobHeld = applyLiveDelta(t, kind, bobHeld, frame)
					}
				case DeliveryLiveSnapshot:
					if frame.Sub == "w" {
						fresh = frame.Body
					}
				case DeliveryLiveFreshness:
				default:
					t.Fatalf("bob's %s view was sent %+v, want its deltas and the new snapshot", kind, frame)
				}
			}
			bobAfter := own(t, rlsMember, fresh)
			if !same(fresh, bobAfter) {
				t.Errorf("bob's new snapshot of the %s view differs from his GET route's body:\nlive: %s\nGET:  %s", kind, fresh, bobAfter)
			}
			// bob's view and alice's are two views of two sights, recomputed apart, so alice's
			// landing says nothing of when bob's delta is sent: his old subscription takes its
			// deltas until it lands on his GET route's body, or the wait gives up and fails.
			for !same(bobHeld, bobAfter) {
				frame := bob.next(t, "bob's "+kind+" view to land on his GET route's body after "+hidden+" and "+witness)
				j.requireNoMarkerIn(t, "a frame of bob's "+kind+" view", nil, frame)
				switch frame := frame.(type) {
				case DeliveryLiveDelta:
					if frame.Sub == "d" {
						bobHeld = applyLiveDelta(t, kind, bobHeld, frame)
					}
				case DeliveryLiveFreshness:
				default:
					t.Fatalf("bob's %s view was sent %+v, want its deltas", kind, frame)
				}
			}
			t.Logf("%s: each subscriber of the %s view was sent its own GET route's body; after %s (TGT's) and %s (LIST's) alice's view landed on her body and bob's on his, with nothing of TGT's",
				order.name, kind, hidden, witness)
		})
	}
}

// legionSocket is a Legion view's row: rlsMember's subscription of TGT's view answers as his
// subscription of a view of a project or an issue nobody holds, and rlsOwner's is sent her GET
// route's body, in each order; then each subscribes LIST's, the witness, and is sent its own GET
// route's body, with nothing of TGT's in any frame bob was sent.
func (j *sweepJudge) legionSocket(t *testing.T, sockets *socketWorld, kind string, call sweepSocketCall) {
	w := j.world
	name := func(target sweepSocketTarget) string {
		if kind == legionBoardView {
			return *target.view.Project
		}
		unquoted, err := strconv.Unquote(string(target.view.Issue))
		if err != nil {
			t.Fatalf("the %s view names no issue: %s", kind, target.view.Issue)
		}
		return unquoted
	}
	hiddenName, missingName := name(call.hidden), name(call.missing)
	sent := []string{hiddenName}
	// The witness of the board row is LIST's board, which a project with no Legion daemon refuses
	// (LEGION_NOT_CONFIGURED) to every reader alike: LIST is given one, as the world gives TGT one
	// (seedSweepHidden), at an address that holds nothing of TGT's.
	if kind == legionBoardView {
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+sweepListed+"/legion/daemon",
			map[string]any{"state_url": "http://legion-listed.internal:13370"}, http.StatusOK)
	}
	ownBody := func(t *testing.T, login string, client *socketClient, sub string, target sweepSocketTarget) {
		t.Helper()
		client.send(t, deliverySubscribe(sub, target.view.DeliveryLiveView))
		answer := deliveryAnswer(t, client, sub)
		snapshot, ok := answer.(DeliveryLiveSnapshot)
		if !ok {
			t.Fatalf("%s's subscription of the %s view of %s was answered %+v, want its snapshot", login, kind, name(target), answer)
		}
		got := sweepViewBody(t, w, login, kind, snapshot.Body)
		if !reflect.DeepEqual(withoutComputedAt(t, snapshot.Body), withoutComputedAt(t, got)) {
			t.Errorf("%s's snapshot of the %s view of %s differs from the GET route's body:\nlive: %s\nGET:  %s", login, kind, name(target), snapshot.Body, got)
		}
		if login == rlsMember {
			j.requireNoMarkerIn(t, "bob's snapshot of the "+kind+" view of "+name(target), sent, snapshot)
		}
	}
	for _, order := range sweepOrders {
		t.Run(order.name, func(t *testing.T) {
			alice, bob := sockets.dial(t, rlsOwner), sockets.dial(t, rlsMember)
			bob.send(t, deliverySubscribe("m", call.missing.view.DeliveryLiveView))
			missing, ok := deliveryAnswer(t, bob, "m").(LiveError)
			if !ok {
				t.Fatalf("the %s view of %s was answered a snapshot, want a refusal: the comparison proves nothing", kind, missingName)
			}
			bobsHidden := func() {
				bob.send(t, deliverySubscribe("h", call.hidden.view.DeliveryLiveView))
				answer := deliveryAnswer(t, bob, "h")
				refused, ok := answer.(LiveError)
				want := strings.ReplaceAll(missing.Message, missingName, hiddenName)
				if !ok || refused.Code != missing.Code || refused.Message != want {
					t.Errorf("bob's %s view of %s answered %+v, want %s %q, as %s answers", kind, hiddenName, answer, missing.Code, want, missingName)
				}
				j.requireNoMarkerIn(t, "bob's answer to the "+kind+" view of "+hiddenName, sent, answer)
			}
			if order.aliceFirst {
				ownBody(t, rlsOwner, alice, "h", call.hidden)
				bobsHidden()
			} else {
				bobsHidden()
				ownBody(t, rlsOwner, alice, "h", call.hidden)
			}
			ownBody(t, rlsMember, bob, "l", call.listed)
			ownBody(t, rlsOwner, alice, "l", call.listed)
			t.Logf("%s: bob's %s view of %s answered %s %q, as %s does; alice's was sent her GET route's body; each was sent its own body of %s",
				order.name, kind, hiddenName, missing.Code, missing.Message, missingName, name(call.listed))
		})
	}
}

// sweepViewBody is login's GET route's body of the Legion view body answers.
func sweepViewBody(t *testing.T, w *sweepWorld, login, kind string, body json.RawMessage) json.RawMessage {
	t.Helper()
	return json.RawMessage(w.asOK(t, login, http.MethodGet, windowTarget(t, kind, body, ""), nil, http.StatusOK).Body.Bytes())
}

// documentSocket is the document socket's row: rlsMember's upgrade to the room of TGT-1's document
// answers as his upgrade to a room that does not exist; rlsOwner's is admitted and sent the room's
// update; and his own to LIST's project document is admitted.
func (j *sweepJudge) documentSocket(t *testing.T, sockets *socketWorld, call sweepSocketCall) {
	status, body := sockets.roomRefusal(t, rlsMember, call.hidden.room)
	wantStatus, wantBody := sockets.roomRefusal(t, rlsMember, call.missing.room)
	wantBody = strings.ReplaceAll(wantBody, call.missing.room, call.hidden.room)
	if status != wantStatus || body != wantBody {
		t.Errorf("bob's upgrade to the room of %s answered %d %q, and a room that does not exist %d %q, want one answer", call.hidden.room, status, body, wantStatus, wantBody)
	}
	if found := j.markerIn(sweepMask(body, []string{call.hidden.room})); found != "" {
		t.Errorf("bob's refused upgrade to the room of %s holds a marker of a hidden item: %s", call.hidden.room, found)
	}
	requireOpenRoom(t, "alice in the room of TGT-1's document", sockets.openRoom(t, rlsOwner, call.hidden.room))
	requireOpenRoom(t, "bob in the room of LIST's document", sockets.openRoom(t, rlsMember, call.listed.room))
	t.Logf("bob's upgrade to the room of %s answered %d %q, as a room that does not exist; alice was admitted to it and sent the room's update; bob was admitted to %s's",
		call.hidden.room, status, body, call.listed.room)
}
