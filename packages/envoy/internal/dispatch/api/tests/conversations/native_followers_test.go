//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime/pprof"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/fanout/followers"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

const (
	listedFollower  = "ses_listed"
	nativeFollower  = "ses_native"
	bothFollower    = "ses_both"
	widerFollower   = "ses_wider"
	hiddenFollower  = "ses_hidden"
	unnamedFollower = "ses_unnamed"

	everySliceAnswers = "notifications.example.everyslice"
)

// fanoutMemory is fan-out's memory of what each session follows. doubtful is the slice of the session that
// nobody names.
type fanoutMemory struct {
	follows            map[string][]string
	doubtful           int
	unresolved, silent bool
	heard              atomic.Int64
	topic              string
}

func (m *fanoutMemory) Slices() []int {
	owned := make([]int, native.FanoutSlices)
	for slice := range owned {
		owned[slice] = slice
	}
	return owned
}

func (m *fanoutMemory) Owned(slice int) bool {
	return !m.silent || slice != m.doubtful || m.topic == everySliceAnswers
}

func (m *fanoutMemory) Read(slice int, topic string) followers.Reading {
	m.topic = topic
	if slice == 0 {
		m.heard.Add(1)
	}
	reading := followers.Reading{LogID: "log-1", LogSeq: 1, Unresolved: m.unresolved && slice == m.doubtful}
	for session, topics := range m.follows {
		if matched := apitest.ListenerTopicsMatching(topics, topic); len(matched) > 0 && topology.FanoutSliceOf(session) == slice {
			reading.Followers = append(reading.Followers, followers.Follower{Session: session, Topics: matched})
		}
	}
	return reading
}

func (m *fanoutMemory) PrivateList() visible.PrivateList {
	return visible.PrivateList{State: visible.ListWhole}
}

type nativeFollowersRig struct {
	unsubscribeRig
	memory *fanoutMemory
	fanout *envoybus.DispatchFanout
	clock  *clocktest.Fake
}

func newNativeFollowersRig(t *testing.T, on bool, memory *fanoutMemory) nativeFollowersRig {
	t.Helper()
	user := func(grant natsgrant.Permissions) (string, testnats.GrantedUser) {
		seed, public := testnats.User(t)
		return seed, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
			Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
		}}
	}
	askerSeed, asker := user(natsgrant.Dispatch("dispatch", natslayout.StoreAccountWords()))
	answererSeed, answerer := user(natsgrant.FanoutAnswer())
	hub := testnats.StartGranted(t, asker, answerer)
	rig := nativeFollowersRig{memory: memory, clock: clocktest.New(time.Now())}
	var err error
	if rig.fanout, err = envoybus.ConnectDispatchFanout(t.Name(), []string{hub.URL()}, testnats.SeedOnly(askerSeed), bus.WithClock(rig.clock)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rig.fanout.Close)
	var options testserver.TestServerOptions
	if on {
		options.NativeFollowers = rig.fanout
	}
	rig.unsubscribeRig = newUnsubscribeRig(t, options)

	rig.register(bothFollower, "planner", 1_900_000_000_000)
	memory.follows, memory.doubtful = map[string][]string{}, topology.FanoutSliceOf(unnamedFollower)
	listed := map[string][]string{}
	for _, place := range rig.removals {
		for _, session := range []string{listedFollower, bothFollower} {
			listed[session] = append(listed[session], place.topic)
		}
		for session, topic := range map[string]string{
			nativeFollower: place.topic, bothFollower: place.second, widerFollower: place.broader, hiddenFollower: place.topic,
		} {
			memory.follows[session] = append(memory.follows[session], topic)
		}
	}
	for session, topics := range listed {
		rig.Follow(session, topics...)
	}
	for session := range memory.follows {
		if topology.FanoutSliceOf(session) == memory.doubtful {
			t.Fatalf("control: %s is in the slice that the test keeps back", session)
		}
	}

	if created := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "HIDDEN", "name": "Hidden"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the private project: status=%d body=%s", created.Code, created.Body.String())
	}
	apitest.SeedExec(t, rig.database, "the sessions act", `
		insert into session_projects (session_id, project_key)
		select session, case session when 'ses_hidden' then 'HIDDEN' else 'TEST' end
		from unnest(array['ses_listed', 'ses_native', 'ses_both', 'ses_wider', 'ses_hidden', 'ses_unnamed']) as session
	`)
	apitest.SeedExec(t, rig.database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	apitest.SeedExec(t, rig.database, "make HIDDEN another person's", `update projects set owner = 'bob', visibility = 'private' where key = 'HIDDEN'`)

	conn, err := testnats.AwaitConnectSeed(t, hub.URL(), answererSeed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	served, err := followers.Serve(conn, memory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(served.Close)
	return rig
}

// ask sends alice's request. Where a slice keeps silent, it ends the half second of each question, and
// not before Dispatch has read what the other slices answered: a later question's answers come behind the
// first ones' on the connection.
func (rig nativeFollowersRig) ask(t *testing.T, place unsubscribePlace, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	if !rig.memory.silent {
		return apitest.DispatchRequest(t, rig.handler, method, path, nil, "alice")
	}
	const label, waiting = "silent_slice", ".requestCoreOn("
	questions := 1
	if place.own.IssueKey != nil {
		questions = 2
	}
	heard, ends := rig.memory.heard.Load()+int64(questions), rig.clock.Now().Add(500*time.Millisecond)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go pprof.Do(t.Context(), pprof.Labels(label, t.Name()), func(context.Context) {
		answered <- apitest.DispatchRequest(t, rig.handler, method, path, nil, "alice")
	})
	testwait.Eventually(t, "fan-out to hear each question", func() bool { return rig.memory.heard.Load() == heard })
	if _, err := rig.fanout.Followers(testwait.Context(t), everySliceAnswers); err != nil {
		t.Fatalf("a question that every slice answers: %v", err)
	}
	testwait.Eventually(t, "each question to wait for the silent slice alone", func() bool {
		asking := goroutinetest.Labelled(label, t.Name(), waiting)
		return len(asking) == questions && !slices.ContainsFunc(asking, func(trace string) bool {
			return !goroutinetest.ParkedAt(trace, "select", waiting)
		})
	})
	rig.clock.AwaitArmedCountAt(t, "the end of each question", ends, questions)
	rig.clock.Set(ends)
	return testwait.Receive(t, "the answer", answered)
}

// commented is what the answer to a comment of alice's says of who follows. Whom a write reaches is resolved
// for this one alone, since a press that asked fan-out once more would spoil the count that ask waits for. A
// silent slice is given up at the write's own second, which no clock of the rig moves.
func (rig nativeFollowersRig) commented(t *testing.T, place unsubscribePlace) (known bool, subscribed []string) {
	t.Helper()
	deps := api.ServerDepsForTest(rig.served)
	before := deps.ResolveWriteDestinations
	defer func() { deps.ResolveWriteDestinations = before }()
	deps.ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: rig.database}, ids)
	}
	path := strings.TrimSuffix(place.removePath, "/subscribers") + "/comments"
	response := apitest.DispatchRequest(t, rig.handler, http.MethodPost, path, map[string]any{"body": "A word to who follows."}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("a comment on the %s: status=%d body=%s", place.name, response.Code, response.Body.String())
	}
	answer := apitest.DecodeBody[struct {
		Recipients model.WriteRecipients `json:"write_recipients"`
	}](t, response).Recipients
	for _, item := range answer.Items {
		if item.State == "subscribed" {
			subscribed = append(subscribed, item.ID)
		}
	}
	slices.Sort(subscribed)
	return answer.Known, subscribed
}

func TestTheSubscriberListShowsNativeFollowers(t *testing.T) {
	t.Parallel()
	refusedAs := func(t *testing.T, what string, response *httptest.ResponseRecorder, want apicode.Code) {
		t.Helper()
		if refused := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != want.Status() || refused.Code != want.Name() {
			t.Errorf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), want.Status(), want.Name())
		}
	}
	for _, row := range []struct {
		name               string
		off                bool
		unresolved, silent bool
		unnamed            apicode.Code
	}{
		{name: "each slice answers whole", unnamed: apicode.SubscriberNotFound},
		{name: "one slice is incomplete", unresolved: true, unnamed: apicode.EnvoyUnavailable},
		{name: "one slice is silent", silent: true, unnamed: apicode.EnvoyUnavailable},
		{name: "off", off: true, unnamed: apicode.SubscriberNotFound},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			memory := &fanoutMemory{unresolved: row.unresolved, silent: row.silent}
			rig := newNativeFollowersRig(t, !row.off, memory)
			joined := func(place unsubscribePlace) []string {
				if row.off || place.own.IssueKey == nil {
					return []string{place.topic}
				}
				return []string{place.topic, place.second}
			}

			for _, place := range rig.places {
				response, pages := rig.ask(t, place, http.MethodGet, place.path), strings.HasPrefix(place.path, "/api/v2/")
				if row.silent || row.unresolved && !pages {
					refusedAs(t, "the list of the "+place.name, response, apicode.EnvoyUnavailable)
					continue
				}
				if response.Code != http.StatusOK {
					t.Fatalf("the list of the %s: status=%d body=%s", place.name, response.Code, response.Body.String())
				}
				var list conversationkit.SubscriberPage
				if pages {
					rig.contract.Hold(t, place.list, response)
					list = apitest.DecodeBody[conversationkit.SubscriberPage](t, response)
				} else {
					list.Items = apitest.DecodeBody[[]conversationkit.SubscriberForTest](t, response)
				}
				want := []conversationkit.SubscriberForTest{
					{SessionID: bothFollower, Title: "planner", Live: true, State: envoy.StateLive, LastSeen: 1_900_000_000_000, Topics: joined(place), Removable: true},
					{SessionID: listedFollower, LastSeen: 1_700_000_000_000, Topics: []string{place.topic}, Removable: true},
				}
				if !row.off {
					want = append(want,
						conversationkit.SubscriberForTest{SessionID: nativeFollower, Topics: []string{place.topic}, Removable: true},
						conversationkit.SubscriberForTest{SessionID: widerFollower, Topics: []string{place.broader}, Via: place.broader})
				}
				if !reflect.DeepEqual(list.Items, want) {
					t.Errorf("the list of the %s holds %+v, want %+v", place.name, list.Items, want)
				}
				if list.Incomplete != row.unresolved {
					t.Errorf("the list of the %s says incomplete %t, want %t", place.name, list.Incomplete, row.unresolved)
				}
			}

			for _, place := range rig.removals {
				want, whole := []string{bothFollower, listedFollower}, !row.unresolved && !row.silent
				if !row.off {
					want = append(want, nativeFollower, widerFollower)
				}
				if known, subscribed := rig.commented(t, place); known != whole || !slices.Equal(subscribed, want) {
					t.Errorf("a comment on the %s names the followers %q with known %t, want %q with known %t", place.name, subscribed, known, want, whole)
				}
			}

			for _, place := range rig.removals {
				press := func(session string) *httptest.ResponseRecorder {
					return rig.ask(t, place, http.MethodDelete, place.removePath+"/"+session)
				}
				unnamed := press(unnamedFollower)
				refusedAs(t, "a press on a session that nobody names", unnamed, row.unnamed)
				if hidden := press(hiddenFollower); hidden.Code != unnamed.Code || hidden.Body.String() != unnamed.Body.String() {
					t.Errorf("a press on a hidden follower: status=%d body=%s, want the answer for a session that nobody names: status=%d body=%s",
						hidden.Code, hidden.Body.String(), unnamed.Code, unnamed.Body.String())
				}
				ended := len(rig.listener.UnsubscribeCalls())
				wider, pressed := apicode.NotRemovable, press(nativeFollower)
				if row.off {
					wider = row.unnamed
					refusedAs(t, "a press on a native follower", pressed, row.unnamed)
				} else {
					rig.requireUnsubscribeTaken(t, "a press on a native follower", place, nativeFollower, pressed)
					rig.requireRequests(t, place, nativeFollower, []string{place.topic})
				}
				refusedAs(t, "a press on a follower of a wider topic", press(widerFollower), wider)
				for _, session := range []string{unnamedFollower, hiddenFollower, widerFollower} {
					rig.requireRequests(t, place, session)
				}
				rig.requireUnsubscribeTaken(t, "a press on a follower that the listener names", place, listedFollower, press(listedFollower))
				rig.requireRequests(t, place, listedFollower, []string{place.topic})
				rig.requireUnsubscribeTaken(t, "a press on a follower that both name", place, bothFollower, press(bothFollower))
				rig.requireRequests(t, place, bothFollower, joined(place))
				want := []apitest.UnsubscribeCall{{SessionID: listedFollower, Topics: []string{place.topic}}, {SessionID: bothFollower, Topics: []string{place.topic}}}
				if calls := rig.listener.UnsubscribeCalls()[ended:]; !reflect.DeepEqual(calls, want) {
					t.Errorf("the listener was asked to end %+v, want the topics that it named alone: %+v", calls, want)
				}
			}
			if heard := memory.heard.Load(); (heard == 0) != row.off {
				t.Errorf("fan-out heard %d questions with the setting off: %t", heard, row.off)
			}
		})
	}
	t.Run("the listener does not answer", func(t *testing.T) {
		t.Parallel()
		rig := newNativeFollowersRig(t, true, &fanoutMemory{})
		unavailable := func(w http.ResponseWriter) { http.Error(w, "listener restarting", http.StatusServiceUnavailable) }
		rig.answerInterest(unavailable)
		rig.listener.Mu.Lock()
		rig.listener.RefuseList = func(w http.ResponseWriter, _ string) bool {
			unavailable(w)
			return true
		}
		rig.listener.Mu.Unlock()
		for _, place := range rig.places {
			refusedAs(t, "the list of the "+place.name, rig.ask(t, place, http.MethodGet, place.path), apicode.EnvoyUnavailable)
		}
		for _, place := range rig.removals {
			for _, session := range []string{unnamedFollower, hiddenFollower, widerFollower, nativeFollower} {
				refusedAs(t, "a press on "+session, rig.press(t, place, session), apicode.EnvoyUnavailable)
				rig.requireRequests(t, place, session)
			}
		}
	})
}
