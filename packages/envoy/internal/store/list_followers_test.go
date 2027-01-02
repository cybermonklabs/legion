package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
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

	listsStillOnTheirWayAtTheFirstComparison = 2 * listsInOnePull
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
	if !reflect.DeepEqual(l.undated(t, got), want) {
		t.Fatalf("%s: the sessions follow %+v, want %+v", when, got, want)
	}
}

func (l *sessionLists) undated(t *testing.T, rows []Interest) []Interest {
	t.Helper()
	log, err := l.js.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	for i, row := range rows {
		stored, err := log.GetLastMsgForSubject(testwait.Context(t), native.SessionListPrefix+row.SessionID)
		if err != nil {
			t.Fatalf("read the newest list of %s: %v", row.SessionID, err)
		}
		if row.UpdatedAt != stored.Time.UnixMilli() {
			t.Fatalf("%s has a list of %d, want %d", row.SessionID, row.UpdatedAt, stored.Time.UnixMilli())
		}
		rows[i].UpdatedAt = 0
	}
	return rows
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

func (l *sessionLists) pauseReader(t *testing.T) (reader string) {
	t.Helper()
	stream, err := l.js.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	for info := range stream.ListConsumers(testwait.Context(t)).Info() {
		reader = info.Name
	}
	if _, err := l.js.PauseConsumer(testwait.Context(t), bus.Stream, reader, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("pause the reader %q: %v", reader, err)
	}
	return reader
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

func (l *sessionLists) questions() map[string]func(context.Context) (settled bool) {
	return map[string]func(context.Context) bool{
		"Follows": func(ctx context.Context) bool { return !l.known.Follows(ctx, widgetsJob) },
		"Lists": func(ctx context.Context) bool {
			_, err := l.known.Lists(ctx)
			return err == nil
		},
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
		if err != nil || !reflect.DeepEqual(lists.undated(t, got), asked.want) {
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

func TestTheProgramCallIndexKeepsTopicsOutsideCIAndPullRequests(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	const topic = "notifications.team.widgets.all"
	lists.store(t, "ses_team", listentry.List{Topics: []string{topic, widgetsCI}})
	lists.known = OpenListFollowers(t.Context(), lists.client, lists.clock,
		slog.New(slog.NewTextHandler(&lists.said, nil)), WithAllListTopics())
	lists.holds(t, "topics from before the start", following("ses_team", topic, widgetsCI))
	got, err := lists.known.Following(t.Context(), topic)
	if err != nil || !reflect.DeepEqual(lists.undated(t, got), []Interest{following("ses_team", topic, widgetsCI)}) {
		t.Fatalf("team followers = %+v, %v", got, err)
	}
	lists.store(t, "ses_team", listentry.List{Topics: []string{"notifications.team.gadgets.>"}})
	lists.holds(t, "a changed list", following("ses_team", "notifications.team.gadgets.>"))
	lists.follows(t, "a changed list drops its former topic", false, topic)
	lists.follows(t, "a changed list keeps a wildcard", true, "notifications.team.gadgets.all")
	lists.store(t, "ses_team", listentry.List{Ended: "session"})
	lists.holds(t, "an ended list follows no topic")
}

func TestTheProgramCallIndexKeepsTheProjectsOfEachSessionThatHasAList(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	lists.store(t, "ses_team", listentry.List{Topics: []string{widgetsCI}})
	lists.store(t, "ses_silent", listentry.List{})
	lists.store(t, "ses_ended", listentry.List{Ended: "session"})
	lists.publish(t, "ses_garbled", nil, []byte(`{}`))
	lists.known = OpenListFollowers(t.Context(), lists.client, lists.clock,
		slog.New(slog.NewTextHandler(&lists.said, nil)), WithAllListTopics())

	got, err := lists.known.Lists(t.Context())
	projects := []string{"INFRA"}
	want := map[string]SessionList{
		"ses_team":    {Topics: []string{widgetsCI}, Projects: projects, Decoded: true},
		"ses_silent":  {Projects: projects, Decoded: true},
		"ses_ended":   {Projects: projects, Decoded: true},
		"ses_garbled": {},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("the lists are %+v, %v, want %+v", got, err, want)
	}
	lists.holds(t, "the sessions that follow a topic", following("ses_team", widgetsCI))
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
		lists.known.change(func() {})
		answered := make(chan bool, 1)
		go func() { answered <- settles(t.Context()) }()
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
		next := &listReading{log: proven.log, end: func(error) {}, compared: true}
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
	reader := lists.pauseReader(t)
	lists.store(t, "ses_passed", listentry.List{Topics: []string{widgetsCI}})
	lists.known.change(func() {})
	answered := make(chan bool, 1)
	go func() { answered <- lists.known.Follows(t.Context(), widgetsJob) }()
	awaitQuestion(t, lists, "Follows", answered)
	lists.loseNewest(t)
	lists.store(t, "ses_later", listentry.List{Topics: []string{widgetsPull}})
	if _, err := lists.js.ResumeConsumer(testwait.Context(t), bus.Stream, reader); err != nil {
		t.Fatal(err)
	}
	if !testwait.Receive(t, "Follows to answer", answered) {
		t.Fatal("no session follows the topic of a list that the reader passed over, want that one may")
	}
	lists.holds(t, "a list that the reader passed over", following("ses_later", widgetsPull))
	if got := strings.Count(lists.said.String(), "ses_passed"); got != 1 {
		t.Fatalf("the index named the session of that list %d times, want once:\n%s", got, &lists.said)
	}
	lists.store(t, "ses_passed", listentry.List{})
	lists.holds(t, "the next list of the same session", following("ses_later", widgetsPull))
	lists.follows(t, "the next list of the same session", false, widgetsJob)
}

func TestAListThatTheLeaderCannotReadCountsAsFollowingEachTopic(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	for session := range listsStillOnTheirWayAtTheFirstComparison {
		lists.store(t, fmt.Sprintf("ses_%d", session), listentry.List{})
	}
	lists.store(t, "ses_read", listentry.List{Topics: []string{widgetsPull}})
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
	if got := strings.Count(lists.said.String(), "session_id="); got != 1 || !strings.Contains(lists.said.String(), "session_id=ses_damaged") {
		t.Fatalf("the index named a session %d times, want ses_damaged once and no other:\n%s", got, &lists.said)
	}
	lists.store(t, "ses_damaged", listentry.List{})
	lists.holds(t, "a readable list of the same session", following("ses_read", widgetsPull))
	lists.follows(t, "a readable list of the same session", false, widgetsJob)
}

func TestAComparisonThatFailsIsNamedOnceUntilOneSucceeds(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	var fails atomic.Bool
	fails.Store(true)
	lists := newSessionListsOn(t, url, testnats.ChangeAnswersOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream, func(request []byte, answer map[string]any) error {
		if fails.Load() && bytes.Contains(request, []byte("subjects_filter")) {
			answer["error"] = map[string]any{"code": 500, "err_code": 10051, "description": "the subjects cannot be listed"}
		}
		return nil
	}))
	lists.open(t)
	testwait.Until(t, "the reason why the first comparison failed", func() (string, bool) {
		said := lists.said.String()
		return said, strings.Contains(said, "level=WARN") && strings.Contains(said, "the subjects cannot be listed")
	})
	lists.follows(t, "no comparison succeeded", true, widgetsJob)
	lists.warned(t, "the first comparison", time.Second, 1)
	fails.Store(false)
	lists.clock.Advance(time.Second)
	lists.warned(t, "a comparison that succeeds", time.Minute, 1)
	lists.follows(t, "a comparison succeeded", false, widgetsJob)
	fails.Store(true)
	for range 2 {
		lists.clock.Advance(time.Minute)
		lists.warned(t, "a comparison that fails again", time.Minute, 2)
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
	reader := lists.pauseReader(t)
	lists.store(t, "ses_a", listentry.List{Topics: []string{widgetsCI}})
	leader.Fail(bustest.LastRead, everySessionList, -1)
	for range 2 {
		lists.clock.Advance(time.Minute)
		lists.warned(t, "a comparison beside a newest list that the leader does not return", time.Minute, 1)
	}
	lists.follows(t, "the leader does not return the newest list", true, widgetsJob)

	lists.loseNewest(t)
	lists.store(t, "ses_later", listentry.List{})
	leader.Heal()
	if _, err := lists.js.ResumeConsumer(testwait.Context(t), bus.Stream, reader); err != nil {
		t.Fatal(err)
	}
	lists.follows(t, "another session's list after the one that the reader passed over", true, widgetsJob)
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
		{"a third log without a list", widgetsJob, nil},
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
