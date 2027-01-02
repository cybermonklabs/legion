package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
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
	said   bytes.Buffer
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
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: the sessions follow %+v, want %+v", when, got, want)
	}
}

func (l *sessionLists) follows(t *testing.T, when string, want bool, subjects ...string) {
	t.Helper()
	got, err := l.known.Follows(t.Context(), subjects...)
	if err != nil || got != want {
		t.Fatalf("%s: a session follows %v: %t, %v, want %t", when, subjects, got, err, want)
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

func awaitQuestion[T any](t *testing.T, lists *sessionLists, name string, answered <-chan T) {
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
	testwait.Until(t, "the list to be forgotten once the log dropped it", func() (error, bool) {
		followed, err := lists.known.Follows(t.Context(), widgetsJob)
		return err, err == nil && !followed
	})
}

func TestNoAnswerLacksAListThatIsNotReadYet(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	lists.open(t)
	lists.holds(t, "no list")
	lists.pauseReader(t)
	lists.store(t, "ses_late", listentry.List{Topics: []string{widgetsCI, widgetsPull}})
	for name, ask := range map[string]func(context.Context) (any, error){
		"Follows":   func(ctx context.Context) (any, error) { return lists.known.Follows(ctx, widgetsJob) },
		"Following": func(ctx context.Context) (any, error) { return lists.known.Following(ctx, widgetsConflict) },
		"List":      func(ctx context.Context) (any, error) { return lists.known.List(ctx) },
	} {
		lists.known.change(func() {})
		answered := make(chan error, 1)
		go func() {
			_, err := ask(t.Context())
			answered <- err
		}()
		awaitQuestion(t, lists, name, answered)
		lists.clock.Advance(time.Second)
		if err := testwait.Receive(t, name+" to answer", answered); !errors.Is(err, ErrListsBehind) {
			t.Fatalf("%s answered with %v beside a list that is not read, want ErrListsBehind", name, err)
		}
	}
	before, _ := lists.reading()
	testwait.Until(t, "a new reading in place of the one that stands still", func() (uint64, bool) {
		lists.clock.Advance(10 * time.Second)
		begun, place := lists.reading()
		return place, begun != nil && begun != before
	})
	lists.holds(t, "the list is read", following("ses_late", widgetsCI, widgetsPull))
}

func TestAListThatTheReaderPassesOverCountsAsFollowingEachTopic(t *testing.T) {
	t.Parallel()
	lists := newSessionLists(t)
	lists.store(t, "ses_passed", listentry.List{Topics: []string{widgetsPull}})
	lists.open(t)
	lists.holds(t, "an earlier list", following("ses_passed", widgetsPull))
	reader := lists.pauseReader(t)
	lists.store(t, "ses_passed", listentry.List{Topics: []string{widgetsCI}})
	log, err := lists.js.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	lists.known.change(func() {})
	answered := make(chan string, 1)
	go func() {
		followed, err := lists.known.Follows(t.Context(), widgetsJob)
		answered <- fmt.Sprintf("%t, %v", followed, err)
	}()
	awaitQuestion(t, lists, "Follows", answered)
	if err := log.DeleteMsg(testwait.Context(t), log.CachedInfo().State.LastSeq); err != nil {
		t.Fatal(err)
	}
	lists.store(t, "ses_later", listentry.List{Topics: []string{widgetsPull}})
	if _, err := lists.js.ResumeConsumer(testwait.Context(t), bus.Stream, reader); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "Follows to answer", answered); got != "true, <nil>" {
		t.Fatalf("a session follows the topic of a list that the reader passed over: %s, want true", got)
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
	lists.store(t, "ses_read", listentry.List{Topics: []string{widgetsPull}})
	damaged := lists.store(t, "ses_damaged", listentry.List{Topics: []string{everyWidget}})
	if _, err := lists.js.Publish(testwait.Context(t), widgetsReviews, nil); err != nil {
		t.Fatal(err)
	}
	lists.open(t)
	lists.holds(t, "each list is read", following("ses_read", widgetsPull))
	lists.follows(t, "each list is read", false, widgetsJob)

	before, _ := lists.reading()
	lists.server.FlipStored(t, bus.Stream, damaged)
	lists.operate(t, lists.server.AdminURL)
	lists.follows(t, "the newest list cannot be read", true, widgetsJob)
	if got, err := lists.known.Following(t.Context(), widgetsConflict); !errors.Is(err, ErrListsBehind) {
		t.Fatalf("beside a newest list that cannot be read the topic is followed by %+v, %v, want ErrListsBehind", got, err)
	}

	lists.clock.AwaitArmedAt(t, "the pause before the new reading", lists.clock.Now().Add(time.Second))
	lists.clock.Advance(time.Second)
	testwait.Until(t, "the list before the damaged one to be read anew", func() (uint64, bool) {
		begun, place := lists.reading()
		return place, begun != nil && begun != before && place == 1
	})
	lists.store(t, "ses_later", listentry.List{})
	lists.holds(t, "a readable list after the damaged one", following("ses_read", widgetsPull))
	lists.follows(t, "a readable list after the damaged one", true, widgetsJob)
	lists.clock.AwaitArmedAt(t, "the next comparison", lists.clock.Now().Add(time.Minute))
	if got := strings.Count(lists.said.String(), "ses_damaged"); got != 1 {
		t.Fatalf("the index named the session of the damaged list %d times, want once:\n%s", got, &lists.said)
	}
	lists.store(t, "ses_damaged", listentry.List{})
	lists.holds(t, "a readable list of the same session", following("ses_read", widgetsPull))
	lists.follows(t, "a readable list of the same session", false, widgetsJob)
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
		lists.clock.AwaitArmedAt(t, "the pause before the next reading, "+when, lists.clock.Now().Add(time.Second))
		if got := strings.Count(lists.said.String(), "level=WARN"); got != want {
			t.Fatalf("%s: the index said %d times why it reads anew, want %d:\n%s", when, got, want, &lists.said)
		}
		lists.clock.Advance(time.Second)
	}
	if err := lists.js.DeleteStream(testwait.Context(t), bus.Stream); err != nil {
		t.Fatal(err)
	}
	lists.open(t)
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
