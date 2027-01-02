package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
)

func metricValue(t testing.TB, registry *metrics.Registry, series string) float64 {
	t.Helper()
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.SplitSeq(response.Body.String(), "\n") {
		name, value, found := strings.Cut(line, " ")
		if !found || name != series {
			continue
		}
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil {
			t.Fatalf("the sample %q: %v", line, err)
		}
		return parsed
	}
	return 0
}

func sendSeries(t testing.TB, registry *metrics.Registry, destination, le string) (count, sum, under float64) {
	t.Helper()
	label := `destination="` + destination + `"`
	return metricValue(t, registry, SendTimeMetric+"_count{"+label+"}"),
		metricValue(t, registry, SendTimeMetric+"_sum{"+label+"}"),
		metricValue(t, registry, SendTimeMetric+`_bucket{`+label+`,le="`+le+`"}`)
}

func publishedCounter() (*metrics.Registry, *metrics.Counter) {
	registry := metrics.New()
	return registry, registry.NewCounter(EventsPublishedMetric, "the events the outbox published")
}

func publishedTotal(t *testing.T, registry *metrics.Registry) float64 {
	t.Helper()
	return metricValue(t, registry, EventsPublishedMetric)
}

type timedRig struct {
	clock    clock.Clock
	registry *metrics.Registry
	broker   *events.Broker
	deps     Deps
}

func newTimedRig(c clock.Clock) timedRig {
	registry := metrics.New()
	broker := events.NewBroker()
	deps := Deps{Broker: broker, SendTimes: NewSendTimes(registry), clock: c.Now}
	return timedRig{clock: c, registry: registry, broker: broker, deps: deps}
}

func eventCreated(id int64, at time.Time) *batchEvent {
	key := fmt.Sprintf("dispatch-%d", id)
	return &batchEvent{pendingEvent: pendingEvent{event: model.Event{ID: id, CreatedAt: at}},
		item: contracts.Envelope{EventID: key, SourceEventID: strconv.FormatInt(id, 10), DedupeKey: key, IssuedAt: at.UnixMilli()}}
}

type heldSender struct {
	envoybustest.NoBatches
	mu      sync.Mutex
	pending map[string]chan error
	refuse  map[string]bool
	sent    chan string
}

func newHeldSender() *heldSender {
	return &heldSender{pending: map[string]chan error{}, refuse: map[string]bool{}, sent: make(chan string, 16)}
}

func (s *heldSender) take(subject string) <-chan error {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer := make(chan error, 1)
	if s.refuse[subject] {
		delete(s.refuse, subject)
		answer <- fmt.Errorf("%w: too large", envoybustest.ErrRefused)
		return answer
	}
	s.pending[subject] = answer
	s.sent <- subject
	return answer
}

func (s *heldSender) answer(t testing.TB, subject string, err error) {
	t.Helper()
	s.mu.Lock()
	answer, ok := s.pending[subject]
	delete(s.pending, subject)
	s.mu.Unlock()
	if !ok {
		t.Fatalf("no send to %s is held", subject)
	}
	answer <- err
}

func (s *heldSender) PublishAsync(item contracts.Envelope) <-chan error { return s.take(item.Topic) }

func (s *heldSender) PublishStoredAsync(subject string, _ contracts.Envelope, _ string, _ *envoybustest.KeptCopyIdentity) <-chan error {
	return s.take(subject)
}

func (s *heldSender) Request(subject string, _ contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	return s.take(subject)
}

func (*heldSender) AcknowledgedAt(<-chan error) time.Time { return time.Time{} }

func (s *heldSender) Probe(time.Duration) error { return nil }

func awaitObserved(t testing.TB, rig timedRig, destination string, want float64) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%v sends observed under %s", want, destination), func() bool {
		count, _, _ := sendSeries(t, rig.registry, destination, "1")
		return count == want
	})
}

var sendKinds = []string{sendOwnerTopic, sendSession, sendTaskDependency, sendRoleForward, sendRoleKept, sendOther}

func runChains(deps Deps, sender envoybustest.Sender, chains []*chain) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		sendChains(context.Background(), deps, nil, uuid.Nil, sender, chains, func([]string) {})
	}()
	return done
}

func oneSend(event *batchEvent, dest destination) *chain {
	return &chain{owner: "owner", sends: []*chainSend{{event: event, dest: dest}}}
}

// Each send that reaches a destination is observed once, under its destination's kind: the owner's
// topic family, each session's agent subject in every form of its name - one whose first send NATS
// refused is observed once, when its stand-in reaches it - another issue's wake, and a role's forward
// to its holder. A send that fails is not.
func TestOutboxCountsEachReachedDestinationByKind(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC))
	rig := newTimedRig(fake)
	event := eventCreated(1, rig.clock.Now())
	const topic, first, second, failing = "notifications.dispatch.issue.TT.T-1.message.created", "notifications.agent.s1", "notifications.agent.s2", "notifications.agent.s3"
	wake := laneWakeSubject()
	holder := contracts.LegacyAgentSubject(roleHolder)
	sender := newHeldSender()
	sender.refuse[second] = true
	forms := append(slices.Clone(sessionForms),
		contracts.AgentSubject(contracts.NoProject, namedSession), dispatchForm(t, contracts.NoProject, namedSession))
	chains := []*chain{
		oneSend(event, destination{subject: topic}),
		oneSend(event, destination{subject: first}),
		oneSend(event, destination{subject: second}),
		oneSend(event, destination{subject: failing}),
		oneSend(event, destination{subject: wake}),
		oneSend(event, destination{subject: roleTopic, role: "reviewer", forward: &roleForward{holder: roleHolder, resolvedAt: rig.clock.Now()}}),
	}
	for _, form := range forms {
		chains = append(chains, oneSend(event, destination{subject: form}))
	}
	done := runChains(rig.deps, sender, chains)
	for range chains {
		testwait.Receive(t, "each send to be made", sender.sent)
	}
	fake.Advance(time.Second)
	for _, subject := range append([]string{topic, first, second, wake, holder}, forms...) {
		sender.answer(t, subject, nil)
	}
	sender.answer(t, failing, fmt.Errorf("%w: no", envoybustest.ErrNotAcknowledged))
	testwait.Receive(t, "the chains to finish", done)
	for _, want := range []struct {
		destination string
		count       float64
	}{{sendOwnerTopic, 1}, {sendSession, 2 + float64(len(forms))}, {sendTaskDependency, 1}, {sendRoleForward, 1}, {sendRoleKept, 0}, {sendOther, 0}} {
		if count, sum, _ := sendSeries(t, rig.registry, want.destination, "1"); count != want.count || sum != want.count {
			t.Errorf("destination %s observed %v sends summing %v s, want %v of 1 s each", want.destination, count, sum, want.count)
		}
	}
}

func TestSendsToAnUnknownSubjectAreTimedApartFromSessions(t *testing.T) {
	t.Parallel()
	const sessionSends, unknownSends, misnamedSends = 4, 3, 3
	for _, row := range []struct {
		name   string
		window int
		answer func(t *testing.T, sender *laneStateSender)
	}{
		{"one at a time", 1, func(t *testing.T, sender *laneStateSender) {
			for range sessionSends {
				synctest.Wait()
				sender.answerSingles()
			}
			synctest.Wait()
			if len(sender.batches) != 0 || len(sender.plain) != sessionSends+unknownSends+misnamedSends {
				t.Fatalf("the pass opened %d batches and sent %d alone, want no batch and all %d alone",
					len(sender.batches), len(sender.plain), sessionSends+unknownSends+misnamedSends)
			}
		}},
		{"in fast batches", DefaultLaneWindow, func(t *testing.T, sender *laneStateSender) {
			synctest.Wait()
			if len(sender.batches) != 3 || len(sender.plain) != 0 {
				t.Fatalf("the pass opened %d batches and sent %d alone, want a batch for each of the 3 subjects and none alone",
					len(sender.batches), len(sender.plain))
			}
			for range 3 {
				batch := <-sender.batches
				batch.answer <- envoybustest.BatchOutcome{Sent: len(batch.items), Stored: len(batch.items)}
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rig := newTimedRig(clocktest.New(time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)))
				rig.deps.LaneWindow = row.window
				sender := newLaneStateSender(t, 3)
				to := func(owner, subject string, count int) *chain {
					return laneStateChainOf(owner, slices.Repeat([]destination{{subject: subject}}, count)...)
				}
				chains := []*chain{
					to("T-1", contracts.LegacyAgentSubject("s1"), sessionSends),
					to("T-2", "notifications.legion.TT.T-2", unknownSends),
					to("T-3", "notifications.agent.TT.s1.extra", misnamedSends),
				}
				done := runChains(rig.deps, sender, chains)
				row.answer(t, sender)
				<-done
				for _, c := range chains {
					for index, send := range c.sends {
						if send.state != reached {
							t.Errorf("send %d to %s settled in state %d (%v), want it reached", index, send.dest.subject, send.state, send.err)
						}
					}
				}
				want := map[string]float64{sendSession: sessionSends, sendOther: unknownSends + misnamedSends}
				for _, kind := range sendKinds {
					if count, _, _ := sendSeries(t, rig.registry, kind, "1"); count != want[kind] {
						t.Errorf("%v sends are timed as %s, want %v", count, kind, want[kind])
					}
				}
			})
		})
	}
}

func TestASendOfAnUnforeseenKindIsTimedAsOther(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	rig := newTimedRig(clocktest.New(begin))
	rig.deps.observeSend("unforeseen", begin, begin.Add(time.Second))
	want := map[string]float64{sendOther: 1}
	for _, kind := range sendKinds {
		if count, sum, _ := sendSeries(t, rig.registry, kind, "1"); count != want[kind] || sum != want[kind] {
			t.Errorf("destination %s observed %v sends summing %v s, want %v of 1 s", kind, count, sum, want[kind])
		}
	}
}

func TestEveryPlainDestinationTheOutboxProducesHasAStatedKind(t *testing.T) {
	t.Parallel()
	t.Run("every event type on every owner", func(t *testing.T) {
		t.Parallel()
		walkEveryTypeOnEveryOwner(t)
	})
	t.Run("a pass over stored events", func(t *testing.T) {
		t.Parallel()
		timeAPassOverStoredEvents(t)
	})
}

const (
	ownerTopicLabel = "publish owner topic"
	taskWakeLabel   = "publish task dependency wake"
)

var sessionLabels = []string{
	"publish route",
	"publish claimant route to",
	"publish primary document author route to",
	"publish author route to",
	"publish follower route to",
	"publish answer party route to",
	"publish claim change to",
	"publish check-in change to",
	"publish unsubscribe request to",
}

var controllerSessionLabels = []string{
	"publish addressed ask reply to",
	"publish addressed reply to",
	"publish issue architect notice to",
}

func statedKind(dest destination) (kind string, stated bool) {
	switch {
	case dest.label == ownerTopicLabel:
		return sendOwnerTopic, true
	case dest.label == taskWakeLabel:
		return sendTaskDependency, true
	case slices.Contains(sessionLabels, dest.label), slices.Contains(controllerSessionLabels, dest.label):
		return sendSession, true
	}
	return "", false
}

type distinctLookup struct{}

func (distinctLookup) followers(string) ([]string, error) { return []string{"probe-follower"}, nil }

func (distinctLookup) askAuthor(string) string { return "probe-ask-author" }

func (distinctLookup) carriedApprovalAnswer(int64) (bool, error) { return false, nil }

func (distinctLookup) answeredCommentAuthor(string) (string, error) {
	return "probe-answered-author", nil
}

func (distinctLookup) rootComment(string) (threadRoot, error) {
	return threadRoot{author: json.RawMessage(`{"kind":"session","id":"probe-root-author"}`)}, nil
}

func (distinctLookup) messageAuthor(string) (model.Actor, bool, error) {
	return model.Actor{Kind: "session", ID: "probe-message-author"}, true, nil
}

func (distinctLookup) rootMessageAuthor(string) (string, error) {
	return "probe-message-root-author", nil
}

func (distinctLookup) documentAuthors(string) ([]string, error) {
	return []string{"probe-document-credit"}, nil
}

func (distinctLookup) commentRecipients(string) ([]threadRecipient, error) {
	return []threadRecipient{{sessionID: "probe-thread-member", fromThread: true}, {sessionID: "probe-thread-credit"}}, nil
}

func (distinctLookup) primaryDocumentAuthors(string) ([]string, error) {
	return []string{"probe-primary-credit"}, nil
}

func (distinctLookup) issueArchitect(string, string, string, ...string) (architectRoute, error) {
	return architectRoute{}, nil
}

func (distinctLookup) reofferArchitect(string, string, []architectReoffer, []string) (architectRoute, *architectReoffer) {
	return architectRoute{}, nil
}

func (distinctLookup) mentionOutcomes(string) (mentionOutcomes, error) {
	return mentionOutcomes{}, nil
}

func (distinctLookup) threadLeaves(string) ([]string, error) { return nil, nil }

func (distinctLookup) intentsOfEvent(int64) []eventIntent { return nil }

type walkedPayload struct {
	name    string
	payload map[string]any
}

func walkedPayloads() []walkedPayload {
	const (
		id       = "00000000-0000-0000-0000-00000000e001"
		thread   = "00000000-0000-0000-0000-00000000e002"
		document = "00000000-0000-0000-0000-00000000e003"
		message  = "00000000-0000-0000-0000-00000000e004"
		ask      = "00000000-0000-0000-0000-00000000e005"
	)
	with := func(key string, value any) map[string]any { return map[string]any{"id": id, key: value} }
	return []walkedPayload{
		{"no key a route reads", map[string]any{"id": id}},
		{"ask_id", with("ask_id", ask)},
		{"reply_to", with("reply_to", thread)},
		{"anchor.artifact_id", with("anchor", map[string]any{"artifact_id": document})},
		{"in_reply_to", with("in_reply_to", message)},
		{"session_id", with("session_id", "probe-named-session")},
		{"named_targets", with("named_targets", []any{"session:probe-answer-party", "role:probe-role"})},
		{"previous_claim", with("previous_claim", map[string]any{"actor": map[string]any{"kind": "session", "id": "probe-previous-claimant"}})},
		{"artifact_id", with("artifact_id", document)},
		{"target", with("target", "session:probe-target")},
		{"quiet", with("quiet", true)},
	}
}

func walkedPayloadOf(t *testing.T, eventType string, members map[string]any) any {
	t.Helper()
	raw, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	return storedPayload(Deps{}, model.Event{ID: 1, Type: eventType}, raw)
}

var walkedActors = []struct {
	name  string
	actor model.Actor
}{
	{"a person's", model.Actor{Kind: "user", ID: "alice"}},
	{"an agent's", model.Actor{Kind: "session", ID: "probe-actor"}},
}

var walkedRoutings = []struct {
	name    string
	routing routing
}{
	{"routed to a session and claimed by another", routing{route: new("session:probe-route"), claimant: "probe-claimant"}},
	{"neither routed nor claimed", routing{}},
}

type producedKinds struct {
	sends    map[string]float64
	labels   map[string]bool
	reported map[string]bool
}

func newProducedKinds() producedKinds {
	return producedKinds{sends: map[string]float64{}, labels: map[string]bool{}, reported: map[string]bool{}}
}

func (p producedKinds) add(t *testing.T, walked string, list []destination) {
	t.Helper()
	for _, dest := range list {
		if dest.intent != nil || dest.role != "" {
			continue
		}
		p.labels[dest.label] = true
		want, stated := statedKind(dest)
		p.sends[want]++
		got := plainSendKind(dest.subject)
		if (stated && got == want) || p.reported[dest.label] {
			continue
		}
		p.reported[dest.label] = true
		t.Errorf("%s goes to %s (%q), which is timed as %q, want the kind its producer states, %q (stated: %t)",
			walked, dest.subject, dest.label, got, want, stated)
	}
}

func walkEveryTypeOnEveryOwner(t *testing.T) {
	broker := events.NewBroker()
	produced := newProducedKinds()
	for _, owner := range []struct {
		name   string
		event  model.Event
		slug   string
		record *recordIssue
	}{
		{name: "an issue", event: model.Event{IssueKey: new("T-1"), Project: "TT"}},
		{name: "a document", event: model.Event{ArtifactID: new("00000000-0000-0000-0000-00000000e003"), Project: "TT"}, slug: "guide"},
		{name: "a project", event: model.Event{ProjectKey: new("TT"), Project: "TT"}},
		{name: "no owner, as a record of an issue", record: &recordIssue{key: "T-1", project: "TT"}},
	} {
		for _, eventType := range contracts.DispatchEventTypes {
			if owner.record != nil && !slices.Contains(model.RecordEventTypes, eventType) {
				continue
			}
			for _, actor := range walkedActors {
				for _, variant := range walkedPayloads() {
					event := owner.event
					event.ID, event.Type, event.Actor = 1, eventType, actor.actor
					event.Payload = walkedPayloadOf(t, eventType, variant.payload)
					event.Notify = broker.Notify(event)
					walked := fmt.Sprintf("%s %s with %s on %s", actor.name, eventType, variant.name, owner.name)
					published, asksUnfollow := asPublished(event)
					carried, err := envelope(published, owner.slug, owner.record)
					if err != nil {
						t.Fatalf("%s: build its envelope: %v", walked, err)
					}
					for _, routed := range walkedRoutings {
						item := &batchEvent{item: carried, delivered: recordedSet{}, pendingEvent: pendingEvent{
							event: published, asksUnfollow: asksUnfollow, record: owner.record, routing: routed.routing,
						}}
						selected, err := eventDestinations(item, distinctLookup{})
						if err != nil {
							t.Fatalf("%s, %s: select its destinations: %v", walked, routed.name, err)
						}
						produced.add(t, walked+", "+routed.name, selected.list)
					}
				}
			}
		}
	}
	for _, label := range append(slices.Clone(sessionLabels), ownerTopicLabel) {
		if !produced.labels[label] {
			t.Errorf("no event of the walk takes the producer labelled %q, so its subjects go unchecked", label)
		}
	}
}

func timeAPassOverStoredEvents(t *testing.T) {
	const routed = "session-routed"
	ctx := t.Context()
	database := storetest.Open(t)
	rig := newTimedRig(clocktest.New(fixtureTime))
	seedIssue(t, database, "T-1", new("session:"+routed))
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('T-2', 'TT', 2, 'The parent', '{"kind":"user","id":"alice"}', 'V'),
			('T-3', 'TT', 3, 'The team that holds the task', '{"kind":"user","id":"alice"}', 'W'),
			('T-4', 'TT', 4, 'The joined pull request', '{"kind":"user","id":"alice"}', 'X');
		update issues set parent_key = 'T-2' where key = 'T-1';
		insert into workflow_task_slots (issue_key, task_key, task_id, attempt)
		values ('T-1', 'default/work', 'work', '00000000-0000-0000-0000-00000000a001');
		insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
		values ('T-1', '00000000-0000-0000-0000-00000000a001', 'default/work', 'work', gen_random_uuid(), 'TT', 'plan', 1,
			'{"id":"work","role":"implementer","team_issue":"T-3"}');
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, merge_commit_sha, merged_at,
			pull_repository_id, pull_request_id)
		values ('acme/widgets', 1, repeat('a', 40), 'legion/input', 'main', 'merged', 'T-4', repeat('b', 40), now(), 7, 71),
			('acme/widgets', 2, repeat('b', 40), 'legion/joined', 'main', 'merged', 'T-1', repeat('c', 40), now(), 7, 72);
	`); err != nil {
		t.Fatalf("seed the issues T-1's events wake: %v", err)
	}
	alice, daemon := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "session", ID: "legion-daemon:TT"}
	guide := seedDocument(t, database, nil, "guide", alice)
	message := func() model.Event {
		return model.Event{IssueKey: new("T-1"), Type: "message.created", Actor: alice, Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString()}}}
	}
	written := appendEvents(t, database, rig.broker,
		message(),
		model.Event{ArtifactID: &guide, Type: "artifact.version", Actor: alice, Payload: model.ArtifactVersionEventPayload{ArtifactID: guide}},
		model.Event{ProjectKey: new("TT"), Type: "project.updated", Actor: alice, Payload: model.ProjectUpdatedEventPayload{}},
		model.Event{Type: model.PlanRecordedEventType, Actor: daemon, Payload: model.PlanRecordedEventPayload{
			PlanRecord: model.PlanRecord{ID: recordPlanID, Issue: "T-1", Generation: 1, Source: "default",
				Tasks: []model.PlanTask{{ID: "default", Steps: []string{"implement"}}}},
			Changed: []string{"issue", "generation", "source", "tasks"},
		}},
		model.Event{IssueKey: new("T-1"), Type: report.TaskChangedEvent, Actor: daemon, Payload: report.TaskChanged{Task: "work"}},
		model.Event{IssueKey: new("T-1"), Type: "pull_request.finalized", Actor: daemon, Payload: model.PullRequestFinalizedEventPayload{
			Repository: "acme/widgets", Number: 2, State: "merged", Base: "main",
			Head: strings.Repeat("b", 40), Merge: strings.Repeat("c", 40),
		}},
	)

	rig.deps.Store, rig.deps.Publisher, rig.deps.ControllerDeliveryGate = database, &recordingPublisher{}, true
	outbox := holding(t, rig.deps)
	pending, stopped, _, err := readBatch(ctx, rig.deps, outbox.instance)
	if err != nil || stopped || len(pending) != len(written) {
		t.Fatalf("read %d events (stopped: %t, %v), want the %d written in one batch", len(pending), stopped, err, len(written))
	}
	batch := make([]*batchEvent, len(pending))
	for index, item := range pending {
		batch[index] = &batchEvent{pendingEvent: item, delivered: recordedSetOf(item.destinations)}
	}
	if err := resolveDestinations(ctx, rig.deps, batch); err != nil {
		t.Fatalf("resolve the batch's destinations: %v", err)
	}
	produced := newProducedKinds()
	reaches := map[string]bool{}
	for _, event := range batch {
		if event.resolveErr != nil {
			t.Fatalf("resolve the destinations of the stored %s: %v", event.event.Type, event.resolveErr)
		}
		produced.add(t, "a stored "+event.event.Type, event.destinationsOf)
		for _, dest := range event.destinationsOf {
			reaches[dest.subject] = true
		}
	}
	want := []string{
		contracts.DispatchIssueSubject("TT", "T-1", "message.created"),
		"notifications.dispatch.document.TT.guide.artifact.version",
		"notifications.dispatch.project.TT.project.updated",
		contracts.DispatchRecordSubject("TT", "T-1", model.PlanRecordedEventType),
		contracts.LegacyAgentSubject(routed),
	}
	for _, issue := range []string{"T-1", "T-2", "T-3", "T-4"} {
		want = append(want, contracts.DispatchIssueSubject("TT", issue, report.TaskDependencyChangedEvent))
	}
	for _, subject := range want {
		if !reaches[subject] {
			t.Errorf("no stored event goes to %s, so its producer goes unchecked", subject)
		}
	}

	outbox.scan(ctx, unfenced{})
	for _, event := range written {
		if publishedAt(t, database, event.ID) == nil {
			t.Errorf("the pass left the %s, event %d, unpublished", event.Type, event.ID)
		}
	}
	for _, kind := range sendKinds {
		if count, _, _ := sendSeries(t, rig.registry, kind, "1"); count != produced.sends[kind] {
			t.Errorf("the pass timed %v sends as %s, want the %v its producers state", count, kind, produced.sends[kind])
		}
	}
}

// A send's time is the moment the outbox reads its answer, less its own event's created_at: of two
// sends issued together, the second answered at once and the first held 5 s past it, each is
// observed from its own event to its own answer, and the second does not carry the first's wait.
// The held send is a topic send in one row and a role's kept copy in the other, whose answer is
// the stream's store of the copy. A forward the stream stored too late for its fence did reach the
// stream, so it is observed though the outbox sends the event again.
func TestOutboxSendTimeIsTakenWhenItsAnswerIsRead(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	const topic, prompt = "notifications.dispatch.issue.TT.T-1.message.created", "notifications.dispatch.issue.TT.T-2.message.created"
	for _, row := range []struct {
		name, subject, kind string
		dest                destination
		count, sum          float64
	}{
		{"a topic send", topic, sendOwnerTopic, destination{subject: topic}, 2, 9},
		{"a role's kept copy", envoybustest.KeptRoleSubject("reviewer"), sendRoleKept, destination{subject: roleTopic, role: "reviewer", forward: &roleForward{keptFor: "reviewer"}}, 1, 8},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(begin)
			rig := newTimedRig(fake)
			early, late := eventCreated(1, begin), eventCreated(2, begin.Add(2*time.Second))
			sender := newHeldSender()
			done := runChains(rig.deps, sender, []*chain{oneSend(early, row.dest), oneSend(late, destination{subject: prompt})})
			testwait.Receive(t, "the first send", sender.sent)
			testwait.Receive(t, "the second send", sender.sent)
			fake.Set(begin.Add(3 * time.Second))
			sender.answer(t, prompt, nil)
			awaitObserved(t, rig, sendOwnerTopic, 1)
			if _, sum, _ := sendSeries(t, rig.registry, sendOwnerTopic, "1"); sum != 1 {
				t.Fatalf("the prompt send was observed at %v s, want 1 s, its own event to its own answer", sum)
			}
			fake.Set(begin.Add(8 * time.Second))
			sender.answer(t, row.subject, nil)
			testwait.Receive(t, "the chains to finish", done)
			if count, sum, _ := sendSeries(t, rig.registry, row.kind, "1"); count != row.count || sum != row.sum {
				t.Fatalf("%s is observed %v times summing %v s, want %v summing %v with the held send at 8 s", row.kind, count, sum, row.count, row.sum)
			}
		})
	}
	t.Run("a stored forward rejected by its application fence", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(begin)
		rig := newTimedRig(fake)
		event := eventCreated(1, begin)
		sender := newHeldSender()
		forward := &roleForward{holder: roleHolder, resolvedAt: begin}
		answer := forward.forward(rig.deps, sender, event.item)
		subject := testwait.Receive(t, "the holder's forward to be sent", sender.sent)
		fake.StepWall(roleresolution.ForwardFenceAge + roleForwardAckTimeout + time.Minute)
		sender.answer(t, subject, nil)
		if err := testwait.Receive(t, "the late forward's refusal", answer); !errors.Is(err, roleresolution.ErrForwardStoredTooLate) {
			t.Fatalf("the forward answered %v, want the application fence refusal", err)
		}
		if count, _, _ := sendSeries(t, rig.registry, sendRoleForward, "1"); count != 1 {
			t.Fatalf("the stored forward observed %v sends, want one", count)
		}
	})
	for outcome, kind := range map[rolesend.Outcome]string{
		rolesend.Delivered: sendRoleForward, rolesend.Stored: sendRoleKept, rolesend.Unavailable: "", rolesend.Refused: "",
	} {
		t.Run("a copy that the role service answers "+string(outcome), func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(begin)
			rig := newTimedRig(fake)
			rig.deps.RoundTrips = NewRoundTrips(rig.registry, metrics.DefaultBuckets)
			fake.Set(begin.Add(3 * time.Second))
			rig.deps.RoleSender = sendsRoles(func(rolesend.Request) rolesend.Answer {
				fake.Set(begin.Add(8 * time.Second))
				return rolesend.Answer{Outcome: outcome}
			})
			forward := &roleForward{holder: roleHolder, resolvedAt: begin, service: &serviceSend{role: "reviewer"}}
			testwait.Receive(t, "the role service's answer", forward.send(t.Context(), rig.deps, nil, eventCreated(1, begin).item, nil))
			for _, series := range sendKinds {
				want := 0.0
				if series == kind {
					want = 1
				}
				if count, sum, _ := sendSeries(t, rig.registry, series, "1"); count != want || sum != want*8 {
					t.Errorf("%s is observed %v times summing %v s, want %v at 8 s", series, count, sum, want)
				}
				label := `{destination="` + series + `"}`
				if count, sum := metricValue(t, rig.registry, RoundTripMetric+"_count"+label), metricValue(t, rig.registry, RoundTripMetric+"_sum"+label); count != want || sum != want*5 {
					t.Errorf("%s took %v round trips summing %v s, want %v of 5 s", series, count, sum, want)
				}
			}
		})
	}
}

type sendsRoles func(rolesend.Request) rolesend.Answer

func (f sendsRoles) Send(_ context.Context, request rolesend.Request) rolesend.Answer {
	return f(request)
}

// A send is timed from its event's created_at on the database's clock to the outbox's own clock, and
// a process whose clock is behind the database's observes 0, never a time below it.
func TestOutboxSendTimeIsNeverBelowZero(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	const topic = "notifications.dispatch.issue.TT.T-1.message.created"
	for _, row := range []struct {
		name    string
		created time.Time
		sum     float64
	}{
		{"an event created 10 s before", begin.Add(-10 * time.Second), 10},
		{"an event whose created_at is ahead of the outbox's clock", begin.Add(2 * time.Second), 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newTimedRig(clocktest.New(begin))
			sender := newHeldSender()
			done := runChains(rig.deps, sender, []*chain{oneSend(eventCreated(1, row.created), destination{subject: topic})})
			testwait.Receive(t, "the send", sender.sent)
			sender.answer(t, topic, nil)
			testwait.Receive(t, "the chain to finish", done)
			if count, sum, _ := sendSeries(t, rig.registry, sendOwnerTopic, "1"); count != 1 || sum != row.sum {
				t.Fatalf("observed %v sends summing %v s, want one of %v s", count, sum, row.sum)
			}
		})
	}
}

func TestIntentSendTimeUsesItsDestinationAckBeforeSettlement(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	for _, kind := range []string{sendSession, sendRoleForward, sendRoleKept} {
		for _, settleFails := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/settlement fails %v", kind, settleFails), func(t *testing.T) {
				t.Parallel()
				fake := clocktest.New(begin)
				rig := newTimedRig(fake)
				rig.deps.RoundTrips = NewRoundTrips(rig.registry, metrics.DefaultBuckets)
				event := eventCreated(1, begin)
				intent := model.DeliveryIntent{ID: "intent", EventID: new(int64(1)), EventCreatedAt: &begin}
				sent, release := make(chan struct{}), make(chan struct{})
				releaseSend := sync.OnceFunc(func() { close(release) })
				t.Cleanup(releaseSend)
				var answered atomic.Int32
				setAfterIntentSend(t, &rig.deps, func(model.DeliveryIntent) { answered.Add(1) })
				rig.deps.Intents = func(
					ctx context.Context, _ model.DeliveryIntent, turn *model.SendTurn, fence model.Fence,
				) (model.IntentOutcome, error) {
					if err := turn.Await(ctx); err != nil {
						return model.IntentOutcome{}, err
					}
					fake.Advance(time.Second)
					fence.Delivered(kind)
					fence.Acknowledged(250 * time.Millisecond)
					fence.RunAfterAnswered()
					close(sent)
					<-release
					if settleFails {
						return model.IntentOutcome{}, fmt.Errorf("settlement failed after the destination acknowledged")
					}
					return model.IntentOutcome{Settled: true, State: model.IntentSent}, nil
				}
				done := runChains(rig.deps, newHeldSender(), []*chain{oneSend(event, destination{
					subject: intentSubject(intent.ID), intent: &intent,
				})})
				testwait.Receive(t, "the destination acknowledgement", sent)
				count, sum, _ := sendSeries(t, rig.registry, kind, "1")
				fake.Advance(20 * time.Second)
				releaseSend()
				testwait.Receive(t, "the intent settlement", done)
				if count != 1 || sum != 1 {
					t.Fatalf("before settlement %s observed %v sends summing %v s, want once at its 1 s acknowledgement", kind, count, sum)
				}
				if count, sum, _ := sendSeries(t, rig.registry, kind, "1"); count != 1 || sum != 1 {
					t.Fatalf("after settlement %s observed %v sends summing %v s, want once at 1 s", kind, count, sum)
				}
				if count := metricValue(t, rig.registry, RoundTripMetric+`_count{destination="delivery_intent"}`); count != 1 {
					t.Fatalf("the intent's round trip was observed %v times, want once however it settled", count)
				}
				if answered.Load() != 1 {
					t.Fatalf("the listener-answer kill point ran %d times, want 1 independently of delivery timing", answered.Load())
				}
				for _, other := range sendKinds {
					if other != kind {
						if count, _, _ := sendSeries(t, rig.registry, other, "1"); count != 0 {
							t.Errorf("the %s send also observed %v sends under %s", kind, count, other)
						}
					}
				}
			})
		}
	}
}

func TestIntentSettlementWithoutASendObservesNoDestination(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name    string
		outcome model.IntentOutcome
		err     error
	}{
		{name: "already sent", outcome: model.IntentOutcome{Settled: true, State: model.IntentSent}},
		{name: "held by another sender"},
		{name: "fenced", err: errIntentFenced},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newTimedRig(clocktest.New(begin))
			event := eventCreated(1, begin)
			intent := model.DeliveryIntent{ID: "no-send", EventID: new(int64(1)), EventCreatedAt: &begin}
			rig.deps.Intents = func(
				_ context.Context, _ model.DeliveryIntent, _ *model.SendTurn, _ model.Fence,
			) (model.IntentOutcome, error) {
				return row.outcome, row.err
			}
			testwait.Receive(t, "the no-send intent settlement", runChains(rig.deps, newHeldSender(), []*chain{
				oneSend(event, destination{subject: intentSubject(intent.ID), intent: &intent}),
			}))
			for _, kind := range sendKinds {
				if count, _, _ := sendSeries(t, rig.registry, kind, "1"); count != 0 {
					t.Errorf("settlement without a send observed %v sends under %s", count, kind)
				}
			}
		})
	}
}

func TestIntentSendTimeRejectsUnknownDestinationKinds(t *testing.T) {
	t.Parallel()
	begin := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	rig := newTimedRig(clocktest.New(begin))
	fence := intentFence(rig.deps, uuid.Nil, model.DeliveryIntent{EventID: new(int64(1)), EventCreatedAt: &begin})
	fence.Delivered("notifications.agent.unbounded")
	for _, kind := range sendKinds {
		if count, _, _ := sendSeries(t, rig.registry, kind, "1"); count != 0 {
			t.Errorf("an unknown destination kind observed %v sends under %s", count, kind)
		}
	}
}

func TestIntentWithNoEventObservesNoSend(t *testing.T) {
	t.Parallel()
	rig := newTimedRig(clocktest.New(time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)))
	fence := intentFence(rig.deps, uuid.Nil, model.DeliveryIntent{ID: "adopted-no-event"})
	fence.Delivered(sendSession)
	for _, kind := range sendKinds {
		if count, _, _ := sendSeries(t, rig.registry, kind, "1"); count != 0 {
			t.Errorf("an intent with no event observed %v sends under %s", count, kind)
		}
	}
}

// An intent can be written long after its event: an adoption writes one for an attempt an older
// build left. Both reads of an intent, the event's batch and the intent pass, give the event's
// created_at beside the intent's own, and the send is timed from the event's.
func TestAnIntentNewerThanItsEventIsTimedFromTheEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "left by an older build"}},
	})
	var created time.Time
	if err := database.Pool.QueryRow(ctx, `
		update events set created_at = now() - interval '1 hour' where id = $1 returning created_at
	`, event.ID).Scan(&created); err != nil {
		t.Fatalf("age the event: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update event_delivery_state set published_at = now() where id = $1`, event.ID); err != nil {
		t.Fatalf("publish the event: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason, delivery, connected_only, dedupe_id, state)
		values ('message', gen_random_uuid(), 'session:s1', 1, $1, 'T-1', $2, 's1', 'direct', 'steer', false, 'newer-than-its-event', 'pending')
	`, event.ID, event.Seq); err != nil {
		t.Fatalf("write the intent: %v", err)
	}
	rig := newTimedRig(clocktest.New(created.Add(time.Hour)))
	rig.deps.Store = database
	found := &lookups{eventIntents: map[int64][]eventIntent{}}
	if err := loadEventIntents(ctx, database.Pool, nil, []int64{event.ID}, found); err != nil {
		t.Fatalf("load the event's intents: %v", err)
	}
	due, err := New(rig.deps).loadDuePassIntents(ctx, false, nil)
	if err != nil {
		t.Fatalf("load the pass's intents: %v", err)
	}
	batch := found.eventIntents[event.ID]
	if len(batch) != 1 || len(due) != 1 {
		t.Fatalf("the batch read %d intents and the pass %d, want one each", len(batch), len(due))
	}
	for reader, intent := range map[string]model.DeliveryIntent{"the event's batch": batch[0].intent, "the intent pass": due[0]} {
		if intent.EventCreatedAt == nil || !intent.EventCreatedAt.Equal(created) || !intent.CreatedAt.After(created.Add(time.Minute)) {
			t.Fatalf("%s read the event's created_at as %v and the intent's as %v, want %v and one an hour later", reader, intent.EventCreatedAt, intent.CreatedAt, created)
		}
		intentFence(rig.deps, uuid.Nil, intent).Delivered(sendSession)
	}
	if count, sum, _ := sendSeries(t, rig.registry, sendSession, "1"); count != 2 || sum != 2*time.Hour.Seconds() {
		t.Fatalf("the two sends were observed %v times summing %v s, want 2 of an hour each", count, sum)
	}
}

func TestPostIntentCopiesThatSendNothingObserveNoDestination(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, attempt string
		want          sendState
	}{
		{name: "delivered mention", attempt: "sent", want: skipped},
		{name: "pending mention", attempt: "pending", want: waiting},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			const comment = "00000000-0000-0000-0009-000000000002"
			const session = "s-post-intent"
			const target = "session:" + session
			seedDelivery(t, database, comment, target, session, row.attempt)
			rig := newTimedRig(clocktest.New(fixtureTime))
			rig.deps.Store = database
			c := oneSend(eventCreated(1, fixtureTime), destination{
				subject: contracts.LegacyAgentSubject(session), postIntentComment: comment,
				postIntentTargets: []string{target},
			})
			testwait.Receive(t, "the post-intent copy decision", runChains(rig.deps, newHeldSender(), []*chain{c}))
			if send := c.sends[0]; send.state != row.want || send.sent() {
				t.Fatalf("the copy was settled %v and counted sent %v, want %v and no send", send.state, send.sent(), row.want)
			}
			for _, kind := range sendKinds {
				if count, _, _ := sendSeries(t, rig.registry, kind, "1"); count != 0 {
					t.Errorf("a copy sent to nobody observed %v sends under %s", count, kind)
				}
			}
		})
	}
}

// A batch that publishes two events adds 2 to the count of events the outbox published, and one
// whose one event backs off, its send having failed, adds nothing.
func TestTheOutboxCountsEachEventItPublishes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	message := func(body string) model.Event {
		return appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: body}},
		})
	}
	first, second := message("first"), message("second")
	registry, counter := publishedCounter()
	publisher := &recordingPublisher{}
	outbox := holding(t, withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: broker, EventsPublished: counter}))
	outbox.scan(ctx, unfenced{})
	if publishedAt(t, database, first.ID) == nil || publishedAt(t, database, second.ID) == nil {
		t.Fatal("the batch left an event unpublished")
	}
	if got := publishedTotal(t, registry); got != 2 {
		t.Fatalf("a batch that published two events counted %v, want 2", got)
	}
	publisher.setFailTopic("notifications.dispatch.issue.TT.T-1.message.created")
	third := message("third")
	outbox.scan(ctx, unfenced{})
	if publishedAt(t, database, third.ID) != nil {
		t.Fatal("the event whose send failed was marked published")
	}
	if got := publishedTotal(t, registry); got != 2 {
		t.Fatalf("a batch whose one event backed off moved the count to %v, want it still 2", got)
	}
}

// A record that moves an event to published counts it, and a later record of the same event, by
// another process, counts nothing. Two records of one event that overlap - a third connection holds
// the event's row until both wait on it - count it once between them.
func TestARecordOfAnEventAlreadyClosedAddsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	message := func(body string) model.Event {
		return appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: body}},
		})
	}
	record := func(event model.Event, counter *metrics.Counter) error {
		_, _, err := recordBatch(ctx, Deps{Store: database, EventsPublished: counter}, []outcome{{id: event.ID, state: published}}, uuid.New(), graphWrite{})
		return err
	}
	closed := message("closed")
	firstRegistry, firstCounter := publishedCounter()
	secondRegistry, secondCounter := publishedCounter()
	if err := record(closed, firstCounter); err != nil {
		t.Fatalf("the first record: %v", err)
	}
	if err := record(closed, secondCounter); err != nil {
		t.Fatalf("the second record: %v", err)
	}
	if first, second := publishedTotal(t, firstRegistry), publishedTotal(t, secondRegistry); first != 1 || second != 0 {
		t.Fatalf("the first record counted %v and the later one %v, want 1 and 0", first, second)
	}

	overlapped := message("overlapped")
	locker, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the row's holder: %v", err)
	}
	defer locker.Rollback(ctx)
	if _, err := locker.Exec(ctx, `select 1 from events where id = $1 for update`, overlapped.ID); err != nil {
		t.Fatalf("lock the event's row: %v", err)
	}
	registries := make([]*metrics.Registry, 2)
	errs := make(chan error, 2)
	for index := range registries {
		var counter *metrics.Counter
		registries[index], counter = publishedCounter()
		go func() { errs <- record(overlapped, counter) }()
	}
	testwait.Until(t, "both records to wait on the event's row", func() (int, bool) {
		waiting, err := storetest.CountLockWaits(ctx, database, "%")
		if err != nil {
			t.Fatalf("count the lock waits: %v", err)
		}
		return waiting, waiting >= 2
	})
	if err := locker.Commit(ctx); err != nil {
		t.Fatalf("release the event's row: %v", err)
	}
	for range registries {
		if err := testwait.Receive(t, "an overlapping record to return", errs); err != nil {
			t.Fatalf("an overlapping record: %v", err)
		}
	}
	if total := publishedTotal(t, registries[0]) + publishedTotal(t, registries[1]); total != 1 {
		t.Fatalf("the two overlapping records counted %v and %v, want 1 between them", publishedTotal(t, registries[0]), publishedTotal(t, registries[1]))
	}
}

// An event that went out in a batch and also alone to a session counts once, by the record that
// marks it published: a record made after the hold was lost keeps the send that went alone and
// leaves the event open, so the next holder's record is the one that counts it.
func TestAnEventOfABatchWhoseHoldIsLostCountsOnceMarked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "batched"}},
	})
	registry, counter := publishedCounter()
	deps := Deps{Store: database, EventsPublished: counter}
	former := holding(t, deps).instance
	current := holding(t, deps).instance
	const topic, session = "notifications.dispatch.issue.TT.T-1.message.created", "notifications.agent.s1"
	sent := []outcome{{id: event.ID, state: published, reached: []string{topic, session}, whileHeld: []string{topic}}}

	if held, _, err := recordBatch(ctx, deps, sent, former, graphWrite{}); err != nil || held {
		t.Fatalf("the former holder's record: held %t, %v; want it to find the hold another's", held, err)
	}
	if _, _, reached := eventState(t, database, event.ID); !slices.Equal(reached, []string{session}) || publishedAt(t, database, event.ID) != nil {
		t.Fatalf("the former holder's record left %v reached and published_at %v, want %s alone and the event open", reached, publishedAt(t, database, event.ID), session)
	}
	if got := publishedTotal(t, registry); got != 0 {
		t.Fatalf("the former holder's record counted %v events published, want 0 while the event is open", got)
	}
	if held, _, err := recordBatch(ctx, deps, sent, current, graphWrite{}); err != nil || !held {
		t.Fatalf("the current holder's record: held %t, %v", held, err)
	}
	if got := publishedTotal(t, registry); got != 1 || publishedAt(t, database, event.ID) == nil {
		t.Fatalf("the current holder's record brought the count to %v with published_at %v, want 1 and the event marked", got, publishedAt(t, database, event.ID))
	}
}

// The publisher keeps its hold and its oldest-unsent gauge while its sends to NATS are held, so a
// stalled delivery shows twice: the gauge served on /metrics rises past 10 while the send waits,
// and once the send goes through it is observed at more than 10 s from its event's created_at, to
// the moment the outbox reads its answer.
func TestOutboxSendTimeShowsAStalledDelivery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	var began time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	fake := clocktest.New(began)
	registry := metrics.New()
	broker := events.NewBroker()
	publisher := &heldPublisher{}
	outbox := New(withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener,
		Metrics: registry, SendTimes: NewSendTimes(registry), clock: fake.Now}))
	outbox.unsent.clock = fake
	stop := runOn(t, outbox)
	defer stop()
	waitFor(t, "the outbox taking the publisher hold", outbox.Publishing)
	tick := began.Add(oldestUnsentReadEvery)
	fake.AwaitArmedAt(t, "the gauge's tick after its read at the hold's start", tick)

	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "stalled"}},
	})
	waitFor(t, "the event's sends made and held unanswered", func() bool { return len(publisher.sent()) > 0 })
	gauge := float64(0)
	for {
		fake.Set(tick)
		fake.AwaitArmedAt(t, "the gauge's tick after its read at "+tick.Format(time.RFC3339Nano), tick.Add(oldestUnsentReadEvery))
		gauge = metricValue(t, registry, OldestUnsentMetric)
		if tick.Sub(event.CreatedAt) >= 10*time.Second && gauge >= 11 {
			break
		}
		if tick.Sub(event.CreatedAt) > 35*time.Second {
			t.Fatalf("the send held %s: /metrics serves %s at %v, want it at 11 or more while the send waits", tick.Sub(event.CreatedAt), OldestUnsentMetric, gauge)
		}
		tick = tick.Add(oldestUnsentReadEvery)
	}
	answered := 0
	waitFor(t, "the event marked published once its sends were answered", func() bool {
		sent := len(publisher.sent())
		publisher.accept(answered, sent)
		answered = sent
		return publishedAt(t, database, event.ID) != nil
	})
	count, _, under := sendSeries(t, registry, sendOwnerTopic, "10")
	if count == 0 || under != 0 {
		t.Fatalf("the stalled sends were observed %v times, %v of them at or under 10 s, want every one past 10 s (the gauge read %v)", count, under, gauge)
	}
}

// A copy whose hour on a role's kept lane ended is kept again by the expiry pass, an hour or more
// after its event, and that keep is observed under role_kept at the event's whole age, not at the
// short time since the pass read it.
func TestAnExpiredKeptCopysKeepIsTimedFromItsEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-timed"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	created := time.Now().Add(-61 * time.Minute).Truncate(time.Millisecond)
	if _, err := rig.database.Pool.Exec(ctx, `update events set created_at = $2 where id = $1`, event.ID, created); err != nil {
		t.Fatalf("age the event: %v", err)
	}
	registry := metrics.New()
	deps := rig.deps()
	deps.SendTimes = NewSendTimes(registry)
	outbox := holding(t, deps)
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies after the scan, want 1", role, len(lane))
	}
	beforeCount, beforeSum, _ := sendSeries(t, registry, sendRoleKept, "60")
	expire(t, rig.client, role, lane[0])
	outbox.passKeptExpiries(ctx, unfenced{})
	if lane := keptLane(t, rig.client, role); len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies after the expiry pass, want the copy kept again", role, len(lane))
	}
	count, sum, _ := sendSeries(t, registry, sendRoleKept, "60")
	if took, age := sum-beforeSum, time.Since(created).Seconds(); count-beforeCount != 1 || took < 61*60 || took > age {
		t.Fatalf("the keep again was observed %v times at %v s, want once at its event's age, between %v and %v s", count-beforeCount, took, 61*60, age)
	}
}
