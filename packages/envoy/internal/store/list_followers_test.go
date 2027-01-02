package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	widgetsJob      = "notifications.github.acme.widgets.ci.workflow_job.completed"
	widgetsCI       = "notifications.github.acme.widgets.ci.>"
	widgetsConflict = "notifications.github.acme.widgets.pr.7.merge_state"
	widgetsPull     = "notifications.github.acme.widgets.pr.7.>"
	everyWidget     = "notifications.github.acme.widgets.>"
	widgetsReviews  = "notifications.github.acme.widgets.pr.7.review"
)

type sessionLists struct {
	server *testnats.Granted
	client *bus.Client
	js     jetstream.JetStream
	clock  *clocktest.Fake
	known  *ListFollowers
	said   logtest.Buffer
}

func newSessionLists(t *testing.T) *sessionLists {
	t.Helper()
	grant := natsgrant.WebhookListener("follower-index", natslayout.StoreAccountWords())
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	lists := newSessionListsOn(t, server.AdminURL, server.URL(), bus.WithEnvironment(testnats.SeedOnly(seed)))
	lists.server = server
	return lists
}

func newSessionListsOn(t *testing.T, operatorURL, url string, options ...bus.ConnectOption) *sessionLists {
	t.Helper()
	lists := &sessionLists{clock: clocktest.New(time.Now())}
	lists.operate(t, operatorURL)
	if _, err := lists.js.CreateStream(testwait.Context(t), jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{everySessionList, widgetsReviews}}); err != nil {
		t.Fatal(err)
	}
	client, err := bus.Connect([]string{url}, options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	lists.client = client
	return lists
}

func refusesStreamInfo(t *testing.T, url string, bySubject bool) (refusing string, refuses *atomic.Bool) {
	t.Helper()
	refuses = &atomic.Bool{}
	return testnats.ChangeAnswersOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream, func(request []byte, answer map[string]any) error {
		if refuses.Load() && bytes.Contains(request, []byte("subjects_filter")) == bySubject {
			answer["error"] = map[string]any{"code": 500, "err_code": 10051, "description": "the stream cannot be read"}
		}
		return nil
	}), refuses
}

func failsStoredReads(t *testing.T, url, session string) (failing string, fails *atomic.Bool) {
	t.Helper()
	fails = &atomic.Bool{}
	return testnats.ChangeAnswersOn(t, url, "$JS.API.STREAM.MSG.GET."+bus.Stream, func(request []byte, answer map[string]any) error {
		if fails.Load() && bytes.Contains(request, []byte(session)) {
			answer["error"] = map[string]any{"code": 500, "err_code": 10049, "description": "the message cannot be read"}
		}
		return nil
	}), fails
}

func holdsStoredAnswer(t *testing.T, url string) (holding string, next *atomic.Bool, named <-chan struct{}, release func()) {
	t.Helper()
	next = &atomic.Bool{}
	held, released := make(chan struct{}), make(chan struct{})
	return testnats.ChangeAnswersOn(t, url, "$JS.API.STREAM.MSG.GET."+bus.Stream, func(request []byte, _ map[string]any) error {
		if bytes.Contains(request, []byte("last_by_subj")) && next.CompareAndSwap(true, false) {
			close(held)
			select {
			case <-released:
			case <-t.Context().Done():
			}
		}
		return nil
	}), next, held, func() { close(released) }
}

func answersFromTheFirstMessage(t *testing.T, url string) (old string, answersOld *atomic.Bool) {
	t.Helper()
	answersOld = &atomic.Bool{}
	return testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.MSG.GET."+bus.Stream, func(request []byte) ([]byte, error) {
		if answersOld.Load() {
			return []byte(`{"seq":1}`), nil
		}
		return request, nil
	}).URL(), answersOld
}

func changesReader(t *testing.T, url string, change func(config map[string]any)) string {
	t.Helper()
	return testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.CONSUMER.CREATE."+bus.Stream+".>", func(data []byte) ([]byte, error) {
		var create struct {
			Stream string         `json:"stream_name"`
			Config map[string]any `json:"config"`
			Action string         `json:"action"`
		}
		if err := json.Unmarshal(data, &create); err != nil {
			return nil, err
		}
		change(create.Config)
		return json.Marshal(create)
	}).URL()
}

func pausesReader(config map[string]any) { config["pause_until"] = time.Now().Add(time.Hour) }

func listsBeforeTheReadersMinute(t *testing.T, url string) string {
	t.Helper()
	return changesReader(t, url, func(config map[string]any) {
		delete(config, "opt_start_seq")
		config["deliver_policy"] = "new"
	})
}

func (l *sessionLists) operate(t *testing.T, url string) {
	t.Helper()
	operator := testnats.Connect(t, url)
	t.Cleanup(operator.Close)
	js, err := jetstream.New(operator)
	if err != nil {
		t.Fatal(err)
	}
	l.js = js
}

func (l *sessionLists) reading() (reading *listReading, place uint64) {
	l.known.mu.Lock()
	defer l.known.mu.Unlock()
	if l.known.reading == nil {
		return nil, 0
	}
	return l.known.reading, l.known.reading.reached
}

func (l *sessionLists) open(t *testing.T) {
	t.Helper()
	l.known = OpenListFollowers(t.Context(), l.client, l.clock, slog.New(slog.NewTextHandler(&l.said, nil)))
}

func (l *sessionLists) store(t *testing.T, session string, list listentry.List) []byte {
	t.Helper()
	scope, err := native.EncodeTokenAnswer(native.TokenAnswer{
		Scope: native.RoleScopeNamed, Projects: []string{"INFRA"}, Owner: "fleet", BindingGeneration: 1,
		OnBehalfOf: "person:fleet@example.com", Member: native.TokenMemberFull,
	})
	if err != nil {
		t.Fatal(err)
	}
	list.ContextID, list.ListID, list.Scope, list.TakenOff = strings.Repeat("c", 64), "list", scope, map[string][]string{}
	if list.Topics == nil && list.Handover == nil {
		list.Topics = []string{}
	}
	header, body, err := listentry.Encode(listentry.Entry{Write: strings.Repeat("a", 32), Count: 1, List: list})
	if err != nil {
		t.Fatalf("encode the list of %s: %v", session, err)
	}
	l.publish(t, session, header, body)
	return body
}

func (l *sessionLists) publish(t *testing.T, session string, header natsgo.Header, body []byte) uint64 {
	t.Helper()
	stored, err := l.js.PublishMsg(testwait.Context(t), &natsgo.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body})
	if err != nil {
		t.Fatalf("store the list of %s: %v", session, err)
	}
	return stored.Sequence
}

func (l *sessionLists) holds(t *testing.T, when string, want ...Interest) {
	t.Helper()
	got, err := l.known.List(t.Context())
	if err != nil {
		t.Fatalf("%s: list the followers: %v", when, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: the sessions follow %+v, want %+v", when, got, want)
	}
}

func (l *sessionLists) follows(t *testing.T, when string, want bool, subjects ...string) {
	t.Helper()
	if got := l.known.Follows(t.Context(), subjects...); got != want {
		t.Fatalf("%s: a session follows %v: %t, want %t", when, subjects, got, want)
	}
}

func (l *sessionLists) warned(t *testing.T, when string, pause time.Duration, want int) {
	t.Helper()
	l.clock.AwaitArmedAt(t, "the pause after "+when, l.clock.Now().Add(pause))
	if got := strings.Count(l.said.String(), "level=WARN"); got != want {
		t.Fatalf("%s: the index gave %d warnings, want %d:\n%s", when, got, want, &l.said)
	}
}

func (l *sessionLists) ask(t *testing.T, settles func(context.Context) bool) (answered <-chan bool) {
	t.Helper()
	l.known.change(func() {})
	answer := make(chan bool, 1)
	go func() { answer <- settles(t.Context()) }()
	return answer
}

func (l *sessionLists) reader(t *testing.T) (name string) {
	t.Helper()
	stream, err := l.js.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	for info := range stream.ListConsumers(testwait.Context(t)).Info() {
		name = info.Name
	}
	return name
}

func (l *sessionLists) pauseReader(t *testing.T) {
	t.Helper()
	reader := l.reader(t)
	if _, err := l.js.PauseConsumer(testwait.Context(t), bus.Stream, reader, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("pause the reader %q: %v", reader, err)
	}
}

func (l *sessionLists) resumeReader(t *testing.T) {
	t.Helper()
	reader := l.reader(t)
	if _, err := l.js.ResumeConsumer(testwait.Context(t), bus.Stream, reader); err != nil {
		t.Fatalf("resume the reader %q: %v", reader, err)
	}
}

func (l *sessionLists) breakReader(t *testing.T) {
	t.Helper()
	reader := l.reader(t)
	if err := l.js.DeleteConsumer(testwait.Context(t), bus.Stream, reader); err != nil {
		t.Fatalf("delete the reader %q: %v", reader, err)
	}
	l.clock.AwaitArmedAt(t, "the pause before the new reading", l.clock.Now().Add(time.Second))
}

func (l *sessionLists) loseNewest(t *testing.T) {
	t.Helper()
	stream, err := l.js.Stream(testwait.Context(t), bus.Stream)
	if err == nil {
		err = stream.DeleteMsg(testwait.Context(t), stream.CachedInfo().State.LastSeq)
	}
	if err != nil {
		t.Fatalf("delete the last message of the log: %v", err)
	}
}

func (l *sessionLists) purge(t *testing.T) {
	t.Helper()
	stream, err := l.js.Stream(testwait.Context(t), bus.Stream)
	if err == nil {
		err = stream.Purge(testwait.Context(t))
	}
	if err != nil {
		t.Fatalf("drop each message of the log: %v", err)
	}
}

func (l *sessionLists) hideNewest(t *testing.T, later listentry.List) {
	t.Helper()
	l.loseNewest(t)
	l.store(t, "ses_later", later)
	l.resumeReader(t)
}

func (l *sessionLists) questions() map[string]func(context.Context) (settled bool) {
	return map[string]func(context.Context) bool{
		"Follows": func(ctx context.Context) bool { return !l.known.Follows(ctx, widgetsJob) },
		"Following": func(ctx context.Context) bool {
			_, err := l.known.Following(ctx, widgetsConflict)
			return !errors.Is(err, ErrListsBehind)
		},
		"List": func(ctx context.Context) bool {
			_, err := l.known.List(ctx)
			return !errors.Is(err, ErrListsBehind)
		},
	}
}

type clockWithEnd struct {
	*clocktest.Fake
	ended func()
}

func (c clockWithEnd) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := c.Fake.WithTimeout(ctx, d)
	return ctx, func() {
		cancel()
		c.ended()
	}
}

func awaitQuestion(t *testing.T, lists *sessionLists, name string, answered <-chan bool) {
	t.Helper()
	testwait.Until(t, name+" to wait for the list", func() (bool, bool) {
		if len(answered) > 0 {
			t.Fatalf("%s answered with %v before the list was read", name, <-answered)
		}
		lists.known.mu.Lock()
		defer lists.known.mu.Unlock()
		return lists.known.changed != nil, lists.known.changed != nil
	})
}

func (l *sessionLists) proveNothing(t *testing.T, why string) {
	t.Helper()
	testwait.Until(t, "the first comparison to wait or to end", func() (string, bool) {
		reading, _ := l.reading()
		l.known.mu.Lock()
		defer l.known.mu.Unlock()
		return l.said.String(), l.known.changed != nil || reading != nil && reading.compared
	})
	l.follows(t, why, true, widgetsJob)
	l.clock.Advance(time.Second)
	l.warned(t, "the first comparison", time.Minute, 0)
	for name, settles := range l.questions() {
		answered := l.ask(t, settles)
		awaitQuestion(t, l, name, answered)
		l.clock.Advance(time.Second)
		if testwait.Receive(t, name+" to answer", answered) {
			t.Fatalf("%s: %s answered as if each list was read", why, name)
		}
	}
}

func following(session string, topics ...string) Interest {
	return Interest{SessionID: session, Topics: topics}
}

func TestTheNewestListOfASessionSaysWhatItFollows(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	lists.store(t, "ses_ci", listentry.List{Topics: []string{"notifications.dispatch.issue.INFRA.INFRA-1", widgetsCI}})
	lists.store(t, "ses_wide", listentry.List{Topics: []string{everyWidget}})
	lists.open(t)
	lists.holds(t, "a list from before the start", following("ses_ci", widgetsCI))
	lists.follows(t, "a list from before the start", true, widgetsJob)
	lists.follows(t, "a list from before the start", false, widgetsConflict)
	lists.store(t, "ses_pull", listentry.List{Topics: []string{widgetsPull, everyWidget}})
	lists.holds(t, "a list after the start", following("ses_ci", widgetsCI), following("ses_pull", widgetsPull))

	const renamed = "notifications.github.acme.gadgets.pr.7.merge_state"
	for _, asked := range []struct {
		subjects []string
		want     []Interest
	}{
		{[]string{widgetsConflict, ""}, []Interest{following("ses_pull", widgetsPull)}},
		{[]string{renamed, widgetsConflict}, []Interest{following("ses_pull", widgetsPull)}},
		{[]string{widgetsConflict, widgetsJob}, []Interest{following("ses_ci", widgetsCI), following("ses_pull", widgetsPull)}},
		{[]string{renamed}, nil},
	} {
		got, err := lists.known.Following(t.Context(), asked.subjects...)
		if err != nil || !reflect.DeepEqual(got, asked.want) {
			t.Fatalf("%v is followed by %+v, %v, want %+v", asked.subjects, got, err, asked.want)
		}
	}

	change := uint64(1)
	lists.store(t, "ses_ci", listentry.List{Ended: "session"})
	lists.holds(t, "the end of a session", following("ses_pull", widgetsPull))
	lists.follows(t, "the end of a session", false, widgetsJob)
	lists.store(t, "ses_pull", listentry.List{Topics: []string{widgetsPull}, Handover: &listentry.HandoverTo{To: "ses_heir", Since: 1, OfList: 1}})
	lists.holds(t, "a handover")
	lists.store(t, "ses_heir", listentry.List{Topics: []string{widgetsPull}})
	lists.holds(t, "the successor's own list", following("ses_heir", widgetsPull))
	lists.store(t, "ses_heir", listentry.List{Topics: []string{widgetsPull}, Ended: "move", LeftBy: &change})
	lists.holds(t, "the end of a move")
	lists.follows(t, "the end of a move", true, widgetsConflict)
}

func TestAListThatCannotBeDecodedCountsAsFollowingEachTopicUntilTheLogDropsIt(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	lists.open(t)
	lists.publish(t, "ses_a", nil, []byte(`{}`))
	lists.holds(t, "a list that cannot be decoded")
	lists.follows(t, "a list that cannot be decoded", true, widgetsJob)
	lists.store(t, "ses_a", listentry.List{Topics: []string{everyWidget}})
	lists.holds(t, "a readable list after it")
	lists.follows(t, "a readable list after it", false, widgetsJob)

	place := lists.publish(t, "ses_a", nil, []byte(`{}`))
	lists.holds(t, "a second one that cannot be decoded")
	stream, err := lists.js.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Purge(testwait.Context(t), jetstream.WithPurgeSequence(place+1)); err != nil {
		t.Fatal(err)
	}
	lists.clock.AwaitArmedAt(t, "the check of each minute", lists.clock.Now().Add(time.Minute))
	lists.clock.Advance(time.Minute)
	testwait.Until(t, "the list to be forgotten once the log dropped it", func() (followed, forgotten bool) {
		followed = lists.known.Follows(t.Context(), widgetsJob)
		return followed, !followed
	})
}

func TestNoAnswerLacksAListThatIsNotReadYet(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	lists.open(t)
	lists.holds(t, "no list")
	comparison := lists.clock.Now().Add(time.Minute)
	lists.clock.AwaitArmedAt(t, "the pause after the first comparison", comparison)
	lists.pauseReader(t)
	lists.store(t, "ses_late", listentry.List{Topics: []string{widgetsCI, widgetsPull}})
	for name, settles := range lists.questions() {
		answered := lists.ask(t, settles)
		awaitQuestion(t, lists, name, answered)
		lists.clock.Advance(time.Second)
		if testwait.Receive(t, name+" to answer", answered) {
			t.Fatalf("%s answered as if each list was read, beside one that is not", name)
		}
	}
	for _, next := range []struct {
		name  string
		pause time.Duration
	}{
		{"the pause after a comparison that waited in vain", time.Minute},
		{"the pause before the new reading", time.Second},
	} {
		lists.known.change(func() {})
		lists.clock.Advance(comparison.Sub(lists.clock.Now()))
		awaitQuestion(t, lists, "the comparison", nil)
		lists.clock.Advance(time.Second)
		comparison = lists.clock.Now().Add(next.pause)
		lists.clock.AwaitArmedAt(t, next.name, comparison)
	}
	lists.clock.Advance(time.Second)
	lists.holds(t, "the list is read", following("ses_late", widgetsCI, widgetsPull))
}

func TestNoAnswerComesFromTheReadingAfterTheProvenOne(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
	lists.open(t)
	for name, settles := range lists.questions() {
		lists.holds(t, "before "+name, following("ses_a", widgetsPull))
		lists.clock.AwaitArmedAt(t, "the pause after the first comparison", lists.clock.Now().Add(time.Minute))
		proven, _ := lists.reading()
		next := &listReading{log: proven.log, end: func(error) {}, compared: true, owed: map[uint64]string{}}
		lists.known.clock = clockWithEnd{lists.clock, func() {
			lists.known.change(func() { lists.known.reading = next })
			proven.end(errors.New("the reading broke"))
		}}
		if settles(t.Context()) {
			t.Fatalf("%s answered from the reading after the one that showed it each list", name)
		}
		lists.clock.AwaitArmedAt(t, "the pause before the new reading", lists.clock.Now().Add(time.Second))
		lists.known.clock = lists.clock
		lists.clock.Advance(time.Second)
		testwait.Until(t, "the new reading", func() (place uint64, begun bool) {
			reading, place := lists.reading()
			return place, reading != next
		})
	}
}

func TestALogThatLostItsNewestListIsReadAnewBeforeANo(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsCI}})
	lists.store(t, "ses_a", listentry.List{})
	lists.open(t)
	lists.holds(t, "the newest list names no topic")
	lists.follows(t, "the newest list names no topic", false, widgetsJob)
	lists.loseNewest(t)
	if _, err := lists.js.Publish(testwait.Context(t), widgetsReviews, nil); err != nil {
		t.Fatal(err)
	}
	lists.follows(t, "the log lost that list and grew on", true, widgetsJob)
	lists.clock.AwaitArmedAt(t, "the pause before the new reading", lists.clock.Now().Add(time.Second))
	lists.clock.Advance(time.Second)
	lists.holds(t, "the list before it is the newest again", following("ses_a", widgetsCI))
}

func TestAListThatTheReaderPassesOverCountsAsFollowingEachTopic(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	lists.store(t, "ses_passed", listentry.List{Topics: []string{widgetsPull}})
	lists.open(t)
	lists.holds(t, "an earlier list", following("ses_passed", widgetsPull))
	lists.pauseReader(t)
	lists.store(t, "ses_passed", listentry.List{Topics: []string{widgetsCI}})
	answered := lists.ask(t, lists.questions()["Follows"])
	awaitQuestion(t, lists, "Follows", answered)
	lists.hideNewest(t, listentry.List{Topics: []string{widgetsPull}})
	if testwait.Receive(t, "Follows to answer", answered) {
		t.Fatal("no session follows the topic of a list that the reader passed over, want that one may")
	}
	lists.holds(t, "a list that the reader passed over", following("ses_later", widgetsPull))
	testwait.Until(t, "the line that names the session of that list", func() (string, bool) {
		said := lists.said.String()
		return said, strings.Contains(said, "session_id=ses_passed")
	})
	lists.store(t, "ses_passed", listentry.List{})
	lists.holds(t, "the next list of the same session", following("ses_later", widgetsPull))
	lists.follows(t, "the next list of the same session", false, widgetsJob)
}

func TestAListThatAQuestionWaitedForInVainIsNotForgottenBehindALaterOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		identity, newest bool
		says             string
		pause            time.Duration
	}{
		{name: "the reader does not bring it within the second", says: "session_id=ses_a", pause: time.Minute},
		{name: "the identity of the log cannot be read", identity: true, says: "session_id=ses_a", pause: time.Minute},
		{name: "the leader does not return it either", identity: true, newest: true, says: "reads the session lists of the log anew", pause: time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			leader := bustest.StartUnreadableReads(t, url)
			refusing, refuses := refusesStreamInfo(t, leader.URL(), false)
			lists := newSessionListsOn(t, url, refusing)
			lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
			lists.open(t)
			lists.holds(t, "an earlier list", following("ses_a", widgetsPull))
			lists.warned(t, "the first comparison", time.Minute, 0)

			lists.pauseReader(t)
			lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsCI}})
			refuses.Store(row.identity)
			if row.newest {
				leader.Fail(bustest.LastRead, everySessionList, -1)
			}
			answered := lists.ask(t, lists.questions()["Follows"])
			if !row.identity {
				awaitQuestion(t, lists, "Follows", answered)
				lists.clock.Advance(time.Second)
			}
			if testwait.Receive(t, "Follows to answer", answered) {
				t.Fatal("no session follows the topic of a list that is not read, want that one may")
			}

			leader.Heal()
			refuses.Store(false)
			lists.hideNewest(t, listentry.List{})
			lists.follows(t, "another session's list after the one that the reader passed over", true, widgetsJob)
			lists.clock.Advance(time.Minute)
			testwait.Until(t, "the line about that list", func() (string, bool) {
				said := lists.said.String()
				return said, strings.Contains(said, row.says)
			})
			lists.warned(t, "the next comparison", row.pause, 1)
			lists.follows(t, "the next comparison", true, widgetsJob)
		})
	}
}

func TestAListThatTheReaderPassesOverBeforeTheLeadersAnswerCountsAsFollowingEachTopic(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	holding, next, named, release := holdsStoredAnswer(t, url)
	lists := newSessionListsOn(t, url, holding)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
	lists.open(t)
	lists.holds(t, "an earlier list", following("ses_a", widgetsPull))
	lists.warned(t, "the first comparison", time.Minute, 0)
	lists.pauseReader(t)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsCI}})
	next.Store(true)
	answered := lists.ask(t, lists.questions()["Follows"])
	testwait.Receive(t, "the leader to name the newest list", named)
	lists.hideNewest(t, listentry.List{})
	testwait.Until(t, "the later list to be read", func() (uint64, bool) {
		_, reached := lists.reading()
		return reached, reached == 3
	})
	release()
	if testwait.Receive(t, "Follows to answer", answered) {
		t.Fatal("no session follows the topic of a list that the reader had passed over when the leader named it, want that one may")
	}
}

func TestEachListThatAQuestionWaitedForIsOwed(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
	lists.open(t)
	lists.holds(t, "an earlier list", following("ses_a", widgetsPull))
	lists.warned(t, "the first comparison", time.Minute, 0)
	lists.pauseReader(t)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsCI}})
	first := lists.ask(t, lists.questions()["Follows"])
	awaitQuestion(t, lists, "the first question", first)
	lists.loseNewest(t)
	lists.store(t, "ses_later", listentry.List{})
	lists.store(t, "ses_a", listentry.List{})
	second := lists.ask(t, lists.questions()["Follows"])
	testwait.Until(t, "the leader to give the second question its list", func() (given, done bool) {
		lists.known.mu.Lock()
		defer lists.known.mu.Unlock()
		_, given = lists.known.reading.owed[4]
		return given, given
	})
	lists.loseNewest(t)
	lists.resumeReader(t)
	if testwait.Receive(t, "the first question to be answered", first) {
		t.Fatal("no session follows the topic of the first of two lists that the reader did not bring, want that one may")
	}
	testwait.Until(t, "the line about the first list", func() (string, bool) {
		said := lists.said.String()
		return said, strings.Contains(said, "session_id=ses_a")
	})
	lists.warned(t, "the reader passed over the first list", time.Minute, 1)
	lists.clock.Advance(time.Second)
	if testwait.Receive(t, "the second question to be answered", second) {
		t.Fatal("no session follows the topic after the reader passed over a list, want that one may")
	}
}

func TestAListThatAQuestionOfTheReadingBeforeWasGivenIsOwedByTheNewOne(t *testing.T) {
	t.Parallel()
	begins := func(lists *sessionLists, t *testing.T) {
		t.Helper()
		lists.clock.Advance(time.Second)
		lists.clock.AwaitArmedAt(t, "the pause after the new reading's first comparison", lists.clock.Now().Add(time.Minute))
	}
	pauses, breaks, resumes := (*sessionLists).pauseReader, (*sessionLists).breakReader, (*sessionLists).resumeReader
	const limit = 2 * listReadPause
	type steps []func(*sessionLists, *testing.T)
	for name, row := range map[string]struct{ asked, then steps }{
		"the leader names it before the reading ends":      {asked: steps{pauses}, then: steps{breaks, begins}},
		"the leader names it between the two readings":     {asked: steps{breaks}, then: steps{begins}},
		"the leader names it once the new reading goes on": {asked: steps{breaks, begins, pauses}, then: steps{resumes}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lists := newSessionLists(t)
			lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
			lists.open(t)
			lists.holds(t, "an earlier list", following("ses_a", widgetsPull))
			lists.warned(t, "the first comparison", time.Minute, 0)
			before, _ := lists.reading()
			for _, step := range row.asked {
				step(lists, t)
			}
			lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsCI}})
			answered := lists.ask(t, func(ctx context.Context) bool {
				ctx, cancel := lists.clock.WithTimeout(ctx, limit)
				defer cancel()
				newest, err := lists.known.reach(ctx, before)
				return err == nil && !newest.behind
			})
			awaitQuestion(t, lists, "the question of the reading before", answered)
			lists.loseNewest(t)
			lists.store(t, "ses_later", listentry.List{})
			for _, step := range row.then {
				step(lists, t)
			}
			testwait.Until(t, "the new reading to bring the later list", func() (uint64, bool) {
				reading, reached := lists.reading()
				return reached, reading != before && reached == 3
			})
			lists.clock.Advance(limit)
			if testwait.Receive(t, "the question of the reading before to be answered", answered) {
				t.Fatal("the reading before counts as read up to a list that it did not bring")
			}
			lists.holds(t, "the new reading")
			lists.follows(t, "the new reading passed over a list that the leader had named", true, widgetsJob)
		})
	}
}

func TestAListThatTheReadingBeforeOwesIsNotMissedBeforeTheNewOneAskedForIt(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	holding, next, named, release := holdsStoredAnswer(t, url)
	lists := newSessionListsOn(t, url, listsBeforeTheReadersMinute(t, holding))
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
	lists.open(t)
	lists.holds(t, "an earlier list", following("ses_a", widgetsPull))
	lists.warned(t, "the first comparison", time.Minute, 0)
	before, _ := lists.reading()
	lists.breakReader(t)
	lists.clock.Advance(time.Second / 2)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsCI}})
	awaitQuestion(t, lists, "Follows", lists.ask(t, lists.questions()["Follows"]))
	next.Store(true)
	lists.clock.Advance(time.Second / 2)
	testwait.Receive(t, "the leader to answer the new reading with that list", named)
	lists.store(t, "ses_later", listentry.List{})
	testwait.Until(t, "the later list to be read", func() (uint64, bool) {
		reading, reached := lists.reading()
		return reached, reading != before && reached == 3
	})
	release()
	lists.holds(t, "the new reading", following("ses_a", widgetsCI))
	lists.follows(t, "the new reading", false, widgetsConflict)
}

func TestANewestListThatAQuestionOfTheReadingBeforeDidNotGetCountsInTheNewOne(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	leader := bustest.StartUnreadableReads(t, url)
	lists := newSessionListsOn(t, url, leader.URL())
	lists.store(t, "ses_a", listentry.List{})
	lists.open(t)
	lists.holds(t, "a list without a topic")
	lists.warned(t, "the first comparison", time.Minute, 0)
	before, _ := lists.reading()
	lists.breakReader(t)
	lists.clock.Advance(time.Second)
	testwait.Until(t, "the new reading", func() (*listReading, bool) {
		reading, _ := lists.reading()
		return reading, reading != before
	})
	lists.holds(t, "the new reading")
	lists.follows(t, "the new reading", false, widgetsJob)
	leader.Fail(bustest.LastRead, everySessionList, -1)
	if _, err := lists.known.reach(t.Context(), before); err != nil {
		t.Fatalf("a question of the reading before: %v", err)
	}
	leader.Heal()
	lists.follows(t, "the leader did not return the newest list to a question of the reading before", true, widgetsJob)
}

func TestTheIndexAsksForTheNewestListOfEachSessionAtItsStart(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	lists := newSessionListsOn(t, url, listsBeforeTheReadersMinute(t, url))
	var want []Interest
	for i := range 3 {
		session := fmt.Sprintf("ses_%02d", i)
		lists.store(t, session, listentry.List{Topics: []string{widgetsPull}})
		lists.store(t, session, listentry.List{Topics: []string{widgetsCI}})
		want = append(want, following(session, widgetsCI))
	}
	if _, err := lists.js.Publish(testwait.Context(t), widgetsReviews, nil); err != nil {
		t.Fatal(err)
	}
	lists.open(t)
	lists.holds(t, "lists from long before the start", want...)
	lists.follows(t, "lists from long before the start", false, widgetsConflict)
	lists.store(t, "ses_00", listentry.List{Topics: []string{widgetsPull}})
	want[0] = following("ses_00", widgetsPull)
	lists.holds(t, "a list after the start", want...)
	lists.follows(t, "a list after the start", true, widgetsConflict)
}

func TestAnEarlierListThatComesAfterALaterOneDoesNotCount(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	holding, next, named, release := holdsStoredAnswer(t, url)
	lists := newSessionListsOn(t, url, listsBeforeTheReadersMinute(t, holding))
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
	next.Store(true)
	lists.open(t)
	testwait.Receive(t, "the leader to answer with the list from before the start", named)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsCI}})
	testwait.Until(t, "the list after the start to be read", func() (uint64, bool) {
		_, reached := lists.reading()
		return reached, reached == 2
	})
	release()
	lists.holds(t, "the list from before the start came last", following("ses_a", widgetsCI))
	lists.follows(t, "the list from before the start came last", false, widgetsConflict)
}

func TestAReadThatFailsIsAskedAgainByItself(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	leader := bustest.StartUnreadableReads(t, url)
	failing, fails := failsStoredReads(t, leader.URL(), "ses_b")
	fails.Store(true)
	lists := newSessionListsOn(t, url, listsBeforeTheReadersMinute(t, failing))
	for _, session := range []string{"ses_a", "ses_b", "ses_c"} {
		lists.store(t, session, listentry.List{Topics: []string{widgetsPull}})
	}
	asked := func(when string, want map[string]int) {
		t.Helper()
		got := map[string]int{}
		for _, read := range leader.Reads() {
			if read.Kind == bustest.LastRead && read.Subject != everySessionList {
				got[strings.TrimPrefix(read.Subject, native.SessionListPrefix)]++
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: the newest lists were asked for %v times, want %v", when, got, want)
		}
	}
	lists.open(t)
	lists.warned(t, "a list that is not read", time.Second, 1)
	asked("a list that is not read", map[string]int{"ses_a": 1, "ses_b": 1})
	lists.follows(t, "a list that is not read", true, widgetsJob)
	first, _ := lists.reading()
	fails.Store(false)
	lists.clock.Advance(time.Second)
	lists.holds(t, "each list is read", following("ses_a", widgetsPull), following("ses_b", widgetsPull), following("ses_c", widgetsPull))
	lists.follows(t, "each list is read", false, widgetsJob)
	if now, _ := lists.reading(); now != first {
		t.Fatal("the index reads all lists anew after one read failed, want it to go on")
	}
	asked("each list is read", map[string]int{"ses_a": 1, "ses_b": 2, "ses_c": 1})
}

func TestAListThatAServerWithAnOldStateLacksIsReadBeforeANo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		reader func(config map[string]any)
	}{
		{"both lists are from the reader's minute", pausesReader},
		{"the earlier list is from before the reader's minute", func(config map[string]any) {
			pausesReader(config)
			config["opt_start_seq"] = 2
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			old, answersOld := answersFromTheFirstMessage(t, changesReader(t, url, row.reader))
			answersOld.Store(true)
			lists := newSessionListsOn(t, url, old)
			lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
			lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsCI}})
			lists.open(t)
			lists.proveNothing(t, "the reader has not brought the later list")
			answersOld.Store(false)
			lists.resumeReader(t)
			lists.holds(t, "the reader has brought the later list", following("ses_a", widgetsCI))
			lists.follows(t, "the reader has brought the later list", false, widgetsConflict)
		})
	}
}

func TestNoAnswerStandsWhileTheServerCountsListsBehindTheLeadersNewest(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	counting := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.MSG.GET."+bus.Stream)
	counting.OvercountPending(true)
	lists := newSessionListsOn(t, url, counting.URL())
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
	lists.open(t)
	testwait.Until(t, "the list to be read", func() (uint64, bool) {
		_, reached := lists.reading()
		return reached, reached == 1
	})
	lists.proveNothing(t, "lists wait for the reader behind the newest one that the leader names")
	counting.OvercountPending(false)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsCI}})
	lists.holds(t, "no list waits", following("ses_a", widgetsCI))
	lists.follows(t, "no list waits", false, widgetsConflict)
}

func TestTheReaderBeginsAMinuteBeforeTheLastMessage(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	later := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.MSG.GET."+bus.Stream)
	later.ShiftTimes(func(stored time.Time) time.Time { return stored.Add(listReaderLead) })
	lists := newSessionListsOn(t, url, later.URL())
	for _, session := range []string{"ses_a", "ses_b", "ses_c"} {
		lists.store(t, session, listentry.List{Topics: []string{widgetsPull}})
	}
	follower := testnats.Connect(t, url)
	t.Cleanup(follower.Close)
	creates := testnats.FollowConsumerCreates(t, follower, bus.Stream)
	lists.open(t)
	lists.holds(t, "the first reading", following("ses_a", widgetsPull), following("ses_b", widgetsPull), following("ses_c", widgetsPull))
	if made := creates.Take(t); len(made) != 1 || made[0].OptStartSeq != 3 {
		t.Fatalf("the index made the readers %+v, want one that begins at message 3, the only one of the last minute", made)
	}
}

func TestAnOwedListThatTheLogDroppedNoLongerCounts(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
	lists.open(t)
	lists.holds(t, "an earlier list", following("ses_a", widgetsPull))
	lists.warned(t, "the first comparison", time.Minute, 0)
	lists.pauseReader(t)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsCI}})
	answered := lists.ask(t, lists.questions()["Follows"])
	awaitQuestion(t, lists, "Follows", answered)
	lists.clock.Advance(time.Second)
	if testwait.Receive(t, "Follows to answer", answered) {
		t.Fatal("no session follows the topic of a list that is not read, want that one may")
	}
	lists.purge(t)
	lists.clock.Advance(time.Minute)
	lists.warned(t, "a comparison after the log dropped its lists", time.Minute, 0)
	lists.store(t, "ses_later", listentry.List{})
	lists.resumeReader(t)
	testwait.Until(t, "the later list to be read", func() (uint64, bool) {
		_, reached := lists.reading()
		return reached, reached == 3
	})
	lists.follows(t, "a list that the log dropped before it was read", false, widgetsJob)
	lists.warned(t, "a list that the log dropped before it was read", time.Minute, 0)
}

func TestAReadingThatFindsNoBeginningOfTheLastMinuteBeginsAnew(t *testing.T) {
	t.Parallel()
	for name, answers := range map[string]bool{"the leader gives no message": true, "no server answers": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			var nothing atomic.Bool
			nothing.Store(answers)
			finding := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.MSG.GET."+bus.Stream, func(request []byte) ([]byte, error) {
				since := bytes.Contains(request, []byte("start_time"))
				if since && bytes.Contains(request, []byte("by_subj")) {
					t.Errorf("the index asks %s, want a question without a subject, for which the server does not search the log", request)
				}
				if since && nothing.Load() {
					return []byte(`{"start_time":"2200-01-01T00:00:00Z"}`), nil
				}
				return request, nil
			})
			if !answers {
				finding.DropCarrying("start_time", 0)
				finding.Misdirect(0, math.MaxInt, natsgo.NewInbox())
			}
			lists := newSessionListsOn(t, url, finding.URL())
			lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
			lists.open(t)
			for range 2 {
				lists.warned(t, "a start without a beginning", time.Second, 1)
				lists.follows(t, "a start without a beginning", true, widgetsJob)
				lists.clock.Advance(time.Second)
			}
			lists.clock.AwaitArmedAt(t, "the pause after the third start", lists.clock.Now().Add(time.Second))
			nothing.Store(false)
			finding.Arm(0)
			lists.clock.Advance(time.Second)
			testwait.Until(t, "the log to be read", func() (error, bool) {
				_, err := lists.known.List(t.Context())
				return err, err == nil
			})
			lists.holds(t, "the fourth start", following("ses_a", widgetsPull))
			lists.follows(t, "the fourth start", false, widgetsJob)
		})
	}
}

func TestAReadingBeginsOnALogWhoseMessagesAreAllGone(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
	lists.purge(t)
	lists.open(t)
	lists.holds(t, "a log whose messages are all gone")
	lists.store(t, "ses_b", listentry.List{Topics: []string{widgetsCI}})
	lists.holds(t, "the next list", following("ses_b", widgetsCI))
	lists.follows(t, "the next list", false, widgetsConflict)
}

func TestAListThatTheLogDropsBeforeItsDeliveryHoldsNoAnswerBack(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	lists := newSessionListsOn(t, url, changesReader(t, url, pausesReader))
	lists.store(t, "ses_a", listentry.List{})
	lists.store(t, "ses_b", listentry.List{})
	lists.open(t)
	awaitQuestion(t, lists, "the first comparison", nil)
	lists.purge(t)
	lists.store(t, "ses_later", listentry.List{Topics: []string{widgetsCI}})
	lists.resumeReader(t)
	lists.holds(t, "the log dropped both lists before the reader brought them", following("ses_later", widgetsCI))
}

func TestASessionThatTheLeaderNamesCountsUntilTheLeaderAnswersForIt(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	var names atomic.Bool
	naming := testnats.ChangeAnswersOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream, func(request []byte, answer map[string]any) error {
		state, _ := answer["state"].(map[string]any)
		if subjects, listed := state["subjects"].(map[string]any); listed && names.Load() && !bytes.Contains(request, []byte("ses_gone")) {
			subjects[native.SessionListPrefix+"ses_gone"] = 1
		}
		return nil
	})
	failing, fails := failsStoredReads(t, naming, "ses_gone")
	lists := newSessionListsOn(t, url, failing)
	lists.store(t, "ses_a", listentry.List{})
	lists.open(t)
	lists.holds(t, "a list without a topic")
	lists.warned(t, "the first comparison", time.Minute, 0)
	names.Store(true)
	fails.Store(true)
	lists.clock.Advance(time.Minute)
	lists.warned(t, "a comparison that got no answer for a session", time.Minute, 1)
	lists.follows(t, "a comparison that got no answer for a session", true, widgetsJob)
	fails.Store(false)
	lists.clock.Advance(time.Minute)
	lists.warned(t, "the leader holds no list of it", time.Minute, 1)
	lists.follows(t, "the leader holds no list of it", false, widgetsJob)
}

func TestNoAnswerStandsBesideANewestListThatAnotherQuestionDidNotGet(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Follows", "List"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			leader := bustest.StartUnreadableReads(t, url)
			lists := newSessionListsOn(t, url, leader.URL())
			lists.open(t)
			lists.holds(t, "no list")
			lists.warned(t, "the first comparison", time.Minute, 0)
			lists.pauseReader(t)
			lists.store(t, "ses_a", listentry.List{})
			answered := lists.ask(t, lists.questions()[name])
			awaitQuestion(t, lists, name, answered)
			leader.Fail(bustest.LastRead, everySessionList, -1)
			lists.follows(t, "another question, to which the leader does not return the newest list", true, widgetsJob)
			lists.resumeReader(t)
			if testwait.Receive(t, name+" to answer", answered) {
				t.Fatalf("%s answered as if each list was read, beside a newest one that the leader does not return", name)
			}
		})
	}
}

func TestAReaderThatStaysBehindIsNamedOnce(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	lists.open(t)
	lists.holds(t, "no list")
	lists.warned(t, "the first comparison", time.Minute, 0)
	for before := range 3 {
		lists.pauseReader(t)
		lists.store(t, "ses_a", listentry.List{})
		lists.known.change(func() {})
		lists.clock.Advance(time.Minute)
		awaitQuestion(t, lists, "the comparison", nil)
		lists.clock.Advance(time.Second)
		lists.warned(t, "a comparison that waited in vain", time.Minute, min(before, 1))
		lists.resumeReader(t)
		lists.holds(t, "the reader goes on")
	}
}

func TestEachTopicCountsAsFollowedAtOnceWhileTheReaderCannotBeginAgain(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	refusing, refuses := refusesStreamInfo(t, url, false)
	lists := newSessionListsOn(t, url, refusing)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
	lists.open(t)
	lists.holds(t, "the first reading", following("ses_a", widgetsPull))
	lists.warned(t, "the first comparison", time.Minute, 0)
	lists.breakReader(t)
	lists.follows(t, "a break, and no list since", false, widgetsJob)
	refuses.Store(true)
	lists.clock.Advance(time.Second)
	lists.warned(t, "a reading that cannot begin", time.Second, 2)
	refuses.Store(false)
	lists.follows(t, "a reading that cannot begin", true, widgetsJob)
	lists.clock.Advance(time.Second)
	lists.holds(t, "the next reading", following("ses_a", widgetsPull))
	lists.follows(t, "the next reading", false, widgetsJob)
}

func TestAListThatTheLeaderCannotReadCountsAsFollowingEachTopic(t *testing.T) {
	t.Parallel()
	for name, earlier := range map[string]bool{"the session's only list": false, "after an earlier list of the session": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lists := newSessionLists(t)
			lists.store(t, "ses_read", listentry.List{Topics: []string{widgetsPull}})
			if earlier {
				lists.store(t, "ses_damaged", listentry.List{Topics: []string{widgetsPull}})
			}
			damaged := lists.store(t, "ses_damaged", listentry.List{Topics: []string{everyWidget}})
			if _, err := lists.js.Publish(testwait.Context(t), widgetsReviews, nil); err != nil {
				t.Fatal(err)
			}
			lists.open(t)
			lists.holds(t, "each list is read", following("ses_read", widgetsPull))
			lists.follows(t, "each list is read", false, widgetsJob)

			first, place := lists.reading()
			readsAnewUpToTheDamagedOne := func(before *listReading) (begun *listReading) {
				t.Helper()
				lists.clock.AwaitArmedAt(t, "the pause before a new reading", lists.clock.Now().Add(time.Second))
				lists.clock.Advance(time.Second)
				testwait.Until(t, "each list before the damaged one to be read anew", func() (reached uint64, done bool) {
					begun, reached = lists.reading()
					return reached, begun != nil && begun != before && reached >= place-1
				})
				return begun
			}
			lists.server.FlipStored(t, bus.Stream, damaged)
			lists.operate(t, lists.server.AdminURL)
			lists.follows(t, "the newest list cannot be read", true, widgetsJob)
			if got, err := lists.known.Following(t.Context(), widgetsConflict); !errors.Is(err, ErrListsBehind) {
				t.Fatalf("beside a newest list that cannot be read the topic is followed by %+v, %v, want ErrListsBehind", got, err)
			}

			beside := readsAnewUpToTheDamagedOne(first)
			lists.clock.AwaitArmedAt(t, "the pause after the comparison beside the damaged list", lists.clock.Now().Add(time.Minute))
			lists.store(t, "ses_later", listentry.List{})
			lists.follows(t, "a readable list after the damaged one", true, widgetsJob)
			if got, err := lists.known.List(t.Context()); !errors.Is(err, ErrListsBehind) {
				t.Fatalf("with a readable list after the damaged one the followers are %+v, %v, want ErrListsBehind until all lists are read anew", got, err)
			}
			readsAnewUpToTheDamagedOne(beside)
			lists.store(t, "ses_last", listentry.List{})
			lists.holds(t, "a new reading with readable lists after the damaged one", following("ses_read", widgetsPull))
			lists.follows(t, "a new reading with readable lists after the damaged one", true, widgetsJob)
			lists.clock.AwaitArmedAt(t, "the pause after the first comparison", lists.clock.Now().Add(time.Minute))
			for range 2 {
				lists.clock.Advance(time.Minute)
				lists.clock.AwaitArmedAt(t, "the pause after a further comparison", lists.clock.Now().Add(time.Minute))
			}
			lists.follows(t, "two more comparisons", true, widgetsJob)
			said := lists.said.String()
			if all, damaged := strings.Count(said, "session_id="), strings.Count(said, "session_id=ses_damaged"); all != 2 || damaged != 2 {
				t.Fatalf("the index named a session %d times and ses_damaged %d times, want ses_damaged once in each of two readings and no other:\n%s", all, damaged, said)
			}
			lists.store(t, "ses_damaged", listentry.List{})
			lists.holds(t, "a readable list of the same session", following("ses_read", widgetsPull))
			lists.follows(t, "a readable list of the same session", false, widgetsJob)
		})
	}
}

func TestAListThatTheLeaderDoesNotReturnIsAskedForAgainByEachComparison(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	leader := bustest.StartUnreadableReads(t, url)
	leader.Fail(bustest.LastRead, native.SessionListPrefix+"ses_a", -1)
	lists := newSessionListsOn(t, url, changesReader(t, leader.URL(), pausesReader))
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
	lists.open(t)
	awaitQuestion(t, lists, "the first comparison", nil)
	lists.clock.Advance(time.Second)
	lists.warned(t, "a list that the leader does not return", time.Minute, 1)
	lists.resumeReader(t)
	testwait.Until(t, "the reader to bring a list from before that answer", func() (uint64, bool) {
		_, reached := lists.reading()
		return reached, reached == 1
	})
	lists.follows(t, "a list that the leader does not return", true, widgetsJob)
	leader.Heal()
	lists.clock.Advance(time.Minute)
	lists.warned(t, "the leader returns it again", time.Minute, 1)
	lists.holds(t, "the leader returns it again", following("ses_a", widgetsPull))
	lists.follows(t, "the leader returns it again", false, widgetsJob)
}

func TestAListAfterOneThatTheLeaderDidNotReturnIsNotLostWhereTheComparisonFails(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	leader := bustest.StartUnreadableReads(t, url)
	holding, next, named, release := holdsStoredAnswer(t, leader.URL())
	failing, fails := failsStoredReads(t, holding, "ses_b")
	leader.Fail(bustest.LastRead, native.SessionListPrefix+"ses_a", -1)
	fails.Store(true)
	lists := newSessionListsOn(t, url, failing)
	lists.store(t, "ses_a", listentry.List{})
	lists.store(t, "ses_b", listentry.List{})
	lists.open(t)
	lists.warned(t, "a comparison that fails after the list that the leader does not return", time.Second, 2)
	leader.Heal()
	fails.Store(false)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
	next.Store(true)
	lists.clock.Advance(time.Second)
	testwait.Receive(t, "the leader to answer the next comparison with that list", named)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsCI}})
	lists.store(t, "ses_later", listentry.List{})
	testwait.Until(t, "the later lists to be brought", func() (uint64, bool) {
		_, reached := lists.reading()
		return reached, reached == 5
	})
	release()
	lists.clock.AwaitArmedAt(t, "the pause after the next comparison", lists.clock.Now().Add(time.Minute))
	lists.follows(t, "a list that came while the leader answered with the one before", true, widgetsJob)
	lists.holds(t, "a list that came while the leader answered with the one before", following("ses_a", widgetsCI))
}

func TestAComparisonThatFailsIsNamedOnceUntilOneSucceeds(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	refusing, refuses := refusesStreamInfo(t, url, true)
	refuses.Store(true)
	lists := newSessionListsOn(t, url, refusing)
	lists.open(t)
	testwait.Until(t, "the reason why the first comparison failed", func() (string, bool) {
		said := lists.said.String()
		return said, strings.Contains(said, "level=WARN") && strings.Contains(said, "the stream cannot be read")
	})
	lists.follows(t, "no comparison succeeded", true, widgetsJob)
	lists.warned(t, "the first comparison", time.Second, 1)
	refuses.Store(false)
	lists.clock.Advance(time.Second)
	lists.warned(t, "a comparison that succeeds", time.Minute, 1)
	lists.follows(t, "a comparison succeeded", false, widgetsJob)
	refuses.Store(true)
	for range 2 {
		lists.clock.Advance(time.Minute)
		lists.warned(t, "a comparison that fails again", time.Minute, 2)
	}
	lists.breakReader(t)
	for range 3 {
		lists.clock.Advance(time.Second)
		lists.warned(t, "a comparison that fails in the next reading too", time.Second, 3)
	}
}

func TestANewestListThatTheLeaderDoesNotReturnIsNamedOnceAndLeadsToANewReading(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	leader := bustest.StartUnreadableReads(t, url)
	lists := newSessionListsOn(t, url, leader.URL())
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
	lists.open(t)
	lists.holds(t, "an earlier list", following("ses_a", widgetsPull))
	lists.warned(t, "the first comparison", time.Minute, 0)
	lists.pauseReader(t)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsCI}})
	leader.Fail(bustest.LastRead, everySessionList, -1)
	for range 2 {
		lists.clock.Advance(time.Minute)
		lists.warned(t, "a comparison beside a newest list that the leader does not return", time.Minute, 1)
	}
	lists.follows(t, "the leader does not return the newest list", true, widgetsJob)

	leader.Heal()
	lists.hideNewest(t, listentry.List{})
	lists.follows(t, "another session's list after the one that the reader passed over", true, widgetsJob)
	lists.clock.Advance(time.Minute)
	testwait.Until(t, "the line about the new reading", func() (string, bool) {
		said := lists.said.String()
		return said, strings.Contains(said, "reads the session lists of the log anew")
	})
	lists.clock.AwaitArmedAt(t, "the pause before the new reading", lists.clock.Now().Add(time.Second))
	lists.clock.Advance(time.Second)
	lists.holds(t, "a new reading", following("ses_a", widgetsPull))
	lists.follows(t, "a new reading", false, widgetsJob)
}

func TestTheIndexAsksAgainForTheLeaderOfTheLog(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	lists := newSessionListsOn(t, url, testnats.StartLeaderlessMember(t, url, bus.Stream).URL())
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsCI}})
	lists.open(t)
	lists.holds(t, "a server that knows no leader answers first", following("ses_a", widgetsCI))
	lists.follows(t, "a server that knows no leader answers first", false, widgetsConflict)
}

func TestAReplacedLogIsReadAnewBeforeAnAnswer(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	lists.open(t)
	for range 3 {
		lists.store(t, "ses_before", listentry.List{Topics: []string{widgetsPull}})
	}
	lists.holds(t, "the first log", following("ses_before", widgetsPull))
	for _, next := range []struct {
		name          string
		stillFollowed string
		lists         []Interest
	}{
		{"a second log", widgetsConflict, []Interest{following("ses_after", widgetsCI)}},
		{"a third log as long as the second", widgetsJob, []Interest{following("ses_third", widgetsPull)}},
		{"a fourth log without a list", widgetsConflict, nil},
	} {
		if err := lists.js.DeleteStream(testwait.Context(t), bus.Stream); err != nil {
			t.Fatal(err)
		}
		if _, err := lists.js.CreateStream(testwait.Context(t), jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{everySessionList}}); err != nil {
			t.Fatal(err)
		}
		for _, list := range next.lists {
			for range 4 {
				lists.store(t, list.SessionID, listentry.List{Topics: list.Topics})
			}
		}
		if got, err := lists.known.List(t.Context()); !errors.Is(err, ErrListsBehind) {
			t.Fatalf("the index of the log before answered %+v, %v for %s, want ErrListsBehind", got, err, next.name)
		}
		lists.clock.AwaitArmedAt(t, "the pause before the new reading", lists.clock.Now().Add(time.Second))
		lists.follows(t, next.name+" is not read yet", true, next.stillFollowed)
		lists.clock.Advance(time.Second)
		testwait.Until(t, next.name+" to be read", func() (error, bool) {
			_, err := lists.known.List(t.Context())
			return err, err == nil
		})
		lists.holds(t, next.name, next.lists...)
		lists.follows(t, next.name, false, next.stillFollowed)
	}
	if said := lists.said.String(); strings.Contains(said, "session_id=") {
		t.Fatalf("the index named a session beside a replaced log, want none:\n%s", said)
	}
}

func TestAListOfAReplacedLogDoesNotHideOneOfTheNewLog(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	leader := bustest.StartUnreadableReads(t, url)
	holding, next, named, release := holdsStoredAnswer(t, leader.URL())
	lists := newSessionListsOn(t, url, holding)
	leader.Fail(bustest.LastRead, native.SessionListPrefix+"ses_a", -1)
	for range 3 {
		lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsPull}})
	}
	lists.open(t)
	lists.warned(t, "a list that the leader does not return", time.Minute, 1)
	before, _ := lists.reading()
	leader.Heal()
	if err := lists.js.DeleteStream(testwait.Context(t), bus.Stream); err != nil {
		t.Fatal(err)
	}
	if _, err := lists.js.CreateStream(testwait.Context(t), jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{everySessionList}}); err != nil {
		t.Fatal(err)
	}
	if got, err := lists.known.List(t.Context()); !errors.Is(err, ErrListsBehind) {
		t.Fatalf("the index of the log before answered %+v, %v, want ErrListsBehind", got, err)
	}
	lists.clock.AwaitArmedAt(t, "the pause before the new reading", lists.clock.Now().Add(time.Second))
	next.Store(true)
	lists.clock.Advance(time.Second)
	testwait.Receive(t, "the first comparison to have the names and ask for the newest list", named)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsCI}})
	lists.store(t, "ses_later", listentry.List{})
	testwait.Until(t, "both lists of the new log to be brought", func() (uint64, bool) {
		reading, reached := lists.reading()
		return reached, reading != nil && reading != before && reached == 2
	})
	release()
	lists.clock.AwaitArmedAt(t, "the pause after the first comparison", lists.clock.Now().Add(time.Minute))
	lists.follows(t, "a list of the new log", true, widgetsJob)
	lists.holds(t, "a list of the new log", following("ses_a", widgetsCI))
	if said := lists.said.String(); strings.Count(said, "session_id=ses_a") != 1 {
		t.Fatalf("the index named ses_a again in the new log, want it named for the log before alone:\n%s", said)
	}
}

func TestAnIndexThatCannotBeginToReadSaysWhyOnce(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	requireSaid := func(when string, want int) {
		t.Helper()
		lists.warned(t, when, time.Second, want)
		lists.clock.Advance(time.Second)
	}
	if err := lists.js.DeleteStream(testwait.Context(t), bus.Stream); err != nil {
		t.Fatal(err)
	}
	lists.open(t)
	answered := make(chan bool, 1)
	go func() { answered <- lists.known.Follows(t.Context(), widgetsJob) }()
	if !testwait.Receive(t, "Follows to answer at once while no list is read", answered) {
		t.Fatal("no session follows a topic before any list was read, want that one may")
	}
	requireSaid("the first attempt without a log", 1)
	requireSaid("the second attempt without a log", 1)
	lists.clock.AwaitArmedAt(t, "the pause after the third attempt", lists.clock.Now().Add(time.Second))
	if _, err := lists.js.CreateStream(testwait.Context(t), jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{everySessionList}}); err != nil {
		t.Fatal(err)
	}
	lists.clock.Advance(time.Second)
	testwait.Until(t, "the log to be read", func() (error, bool) {
		_, err := lists.known.List(t.Context())
		return err, err == nil
	})
	if err := lists.js.DeleteStream(testwait.Context(t), bus.Stream); err != nil {
		t.Fatal(err)
	}
	requireSaid("the end of a reading", 2)
}
