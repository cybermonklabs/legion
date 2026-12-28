package outbox

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func dispatchForm(t *testing.T, project, session string) string {
	t.Helper()
	subject, err := native.DispatchAgentSubject(project, session)
	if err != nil {
		t.Fatalf("build Dispatch's form of %s under %s: %v", session, project, err)
	}
	return subject
}

func TestTheOutboxReadsDispatchsFormAsItsSessionAndEveryOtherFormAsBefore(t *testing.T) {
	t.Parallel()
	s1 := contracts.LegacyAgentSubject("s1")
	subagent := contracts.TaskSubagentPrefix + "czE~task1"
	topic := "notifications.dispatch.issue.T-1.comment.created"
	session := func(id string) model.WriteRecipient {
		return model.WriteRecipient{Kind: "session", ID: id, State: "routed"}
	}
	for _, row := range []struct {
		subject, key, recorded, node string
		routed                       []model.WriteRecipient
		ownTopicOfS1                 bool
	}{
		{subject: s1, key: s1, recorded: s1, node: "session s1", routed: []model.WriteRecipient{session("s1")}, ownTopicOfS1: true},
		{subject: dispatchForm(t, contracts.NoProject, "s1"), key: s1, recorded: s1, node: "session s1",
			routed: []model.WriteRecipient{session("s1")}, ownTopicOfS1: true},
		{subject: dispatchForm(t, "TT", "s1"), key: s1, recorded: s1, node: "session s1",
			routed: []model.WriteRecipient{session("s1")}, ownTopicOfS1: true},
		{subject: contracts.AgentSubject("TT", "s1"), key: contracts.AgentSubject("TT", "s1"), recorded: contracts.AgentSubject("TT", "s1"),
			node: "session TT.s1", routed: []model.WriteRecipient{session("TT.s1")}},
		{subject: contracts.AgentSubject(contracts.NoProject, "s1"), key: contracts.AgentSubject(contracts.NoProject, "s1"),
			recorded: contracts.AgentSubject(contracts.NoProject, "s1"), node: "session _.s1", routed: []model.WriteRecipient{session("_.s1")}},
		{subject: contracts.LegacyAgentSubject(subagent), key: contracts.LegacyAgentSubject(subagent), recorded: contracts.LegacyAgentSubject(subagent),
			node: "session " + subagent, routed: []model.WriteRecipient{session(subagent)}},
		{subject: contracts.AgentTopicPrefix, key: contracts.AgentTopicPrefix, recorded: contracts.AgentTopicPrefix},
		{subject: topic, key: ownerTopicKey, recorded: topic},
		{subject: contracts.RoleTopicPrefix + "reviewer", key: contracts.RoleTopicPrefix + "reviewer", recorded: contracts.RoleTopicPrefix + "reviewer",
			node: "role reviewer"},
	} {
		t.Run(row.subject, func(t *testing.T) {
			t.Parallel()
			if got := destinationKey(row.subject); got != row.key {
				t.Errorf("destinationKey = %q, want %q", got, row.key)
			}
			if got := recordedKey(row.subject); got != row.recorded {
				t.Errorf("recordedKey = %q, want %q", got, row.recorded)
			}
			node := ""
			if kind, id, ok := nodeOfSubject(row.subject); ok {
				node = kind + " " + id
			}
			if node != row.node {
				t.Errorf("nodeOfSubject = %q, want %q", node, row.node)
			}
			if row.node != "role reviewer" {
				var answer model.WriteEventDestinations
				routedTo(&answer, row.subject)
				if !reflect.DeepEqual(answer.Items, row.routed) {
					t.Errorf("routedTo lists %+v, want %+v", answer.Items, row.routed)
				}
			}
			held := fallbackCopy{destination: row.subject, key: "s1", kind: sessionMentions}
			if got := held.ofASessionsOwnTopic(); got != row.ownTopicOfS1 {
				t.Errorf("a row of s1 on it is of s1's own topic: %t, want %t", got, row.ownTopicOfS1)
			}
		})
	}
}

func TestAPendingCopyOnDispatchsFormHoldsBackNoOwnersChain(t *testing.T) {
	t.Parallel()
	const owner = "issue:T-1"
	topic := "notifications.dispatch.issue.T-1.message.created"
	for _, project := range []string{contracts.NoProject, "TT"} {
		t.Run("under "+project, func(t *testing.T) {
			t.Parallel()
			form := dispatchForm(t, project, "s1")
			retry := time.Now().Add(time.Minute)
			pending := &batchEvent{
				pendingEvent:   pendingEvent{event: model.Event{ID: 1}, owner: owner, nextAttempt: &retry},
				delivered:      recordedSetOf([]string{topic}),
				destinationsOf: []destination{{subject: topic}, {subject: form}},
			}
			later := &batchEvent{
				pendingEvent:   pendingEvent{event: model.Event{ID: 2}, owner: owner, due: true},
				delivered:      recordedSet{},
				destinationsOf: []destination{{subject: topic}},
			}
			toTheSession := &batchEvent{
				pendingEvent:   pendingEvent{event: model.Event{ID: 3}, owner: owner, due: true},
				delivered:      recordedSet{},
				destinationsOf: []destination{{subject: contracts.LegacyAgentSubject("s1")}},
			}
			chains := planChains([]*batchEvent{pending, later, toTheSession})
			if len(later.held) != 0 || len(later.sends) != 1 {
				t.Fatalf("the later event is held by %d blocker(s) with %d send(s), want its topic send alone and nothing held: %s is s1's, no owner's",
					len(later.held), len(later.sends), form)
			}
			if len(toTheSession.sends) != 0 || len(toTheSession.held) != 1 || toTheSession.held[0].until != &retry {
				t.Fatalf("control: the event bound for s1 has %d send(s) and is held by %+v, want it held behind the earlier event's copy on %s alone",
					len(toTheSession.sends), toTheSession.held, form)
			}

			publisher := &recordingPublisher{}
			sendChains(context.Background(), Deps{}, nil, uuid.Nil, publisher, chains, func(string) {})
			if got := topicsOf(publisher.all()); !slices.Equal(got, []string{topic}) || later.sends[0].state != reached {
				t.Fatalf("the batch published %v and left the later event's topic send in state %d, want %s published", got, later.sends[0].state, topic)
			}
		})
	}
}

// A session's copy is one copy under either of its two subjects: an event that reached the session
// on one of them plans it no send on the other.
func TestAnEventPlansNoSecondSendToASessionItReachedUnderEitherSubject(t *testing.T) {
	t.Parallel()
	topic := "notifications.dispatch.issue.T-1.message.created"
	legacy, form := contracts.LegacyAgentSubject("s1"), dispatchForm(t, "TT", "s1")
	for _, row := range []struct {
		name     string
		recorded []string
		listed   string
		want     []string
	}{
		{name: "reached on the form, listed on it", recorded: []string{form}, listed: form, want: []string{topic}},
		{name: "reached on the agent subject, listed on the form", recorded: []string{legacy}, listed: form, want: []string{topic}},
		{name: "reached on the form, listed on the agent subject", recorded: []string{form}, listed: legacy, want: []string{topic}},
		{name: "control: not reached", listed: form, want: []string{topic, form}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			event := &batchEvent{
				pendingEvent:   pendingEvent{event: model.Event{ID: 1}, owner: "issue:T-1", due: true},
				delivered:      recordedSetOf(row.recorded),
				destinationsOf: []destination{{subject: topic}, {subject: row.listed}},
			}
			planChains([]*batchEvent{event})
			var planned []string
			for _, send := range event.sends {
				planned = append(planned, send.dest.subject)
			}
			if !slices.Equal(planned, row.want) {
				t.Fatalf("planned sends to %v, want %v", planned, row.want)
			}
		})
	}
}

func TestADeliveryRecordedOnDispatchsFormCountsOnceForItsSession(t *testing.T) {
	t.Parallel()
	s1 := contracts.LegacyAgentSubject("s1")
	topic := "notifications.dispatch.issue.T-1.message.created"
	for _, row := range []struct {
		name     string
		recorded func(t *testing.T) []string
		owed     []string
		sent     bool
	}{
		{name: "recorded on Dispatch's form with no project", recorded: func(t *testing.T) []string {
			return []string{dispatchForm(t, contracts.NoProject, "s1")}
		}, owed: []string{model.OwedTopicFamily}},
		{name: "recorded on Dispatch's form under a project", recorded: func(t *testing.T) []string {
			return []string{dispatchForm(t, "TT", "s1")}
		}, owed: []string{model.OwedTopicFamily}},
		{name: "control: nothing recorded for s1", recorded: func(*testing.T) []string { return []string{} },
			owed: []string{model.OwedTopicFamily, s1}, sent: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			broker := events.NewBroker()
			route := "session:s1"
			seedIssue(t, database, "T-1", &route)
			alice := model.Actor{Kind: "user", ID: "alice"}
			earlier := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "message.created", Actor: alice,
				Payload: model.Message{ID: "6b1b1c5e-0d3a-4c38-9b7e-0a5f8a0c0300", IssueKey: new("T-1"), Body: "earlier"},
			})
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "message.created", Actor: alice,
				Payload: model.Message{ID: "6b1b1c5e-0d3a-4c38-9b7e-0a5f8a0c0301", IssueKey: new("T-1"), Body: "for s1"},
			})
			if _, err := database.Pool.Exec(ctx, `update events set published_destinations = $2 where id = $1`,
				earlier.ID, []string{contracts.DispatchIssueSubject("TT", "T-1", "message.created"), s1}); err != nil {
				t.Fatalf("record the earlier event owing its topic alone: %v", err)
			}
			recorded := row.recorded(t)
			if _, err := database.Pool.Exec(ctx, `update events set published_destinations = $2 where id = $1`, event.ID, recorded); err != nil {
				t.Fatalf("record the event's destinations as %v: %v", recorded, err)
			}

			publisher := &recordingPublisher{failTopic: topic}
			deps := Deps{Store: database, Publisher: publisher, Broker: broker}
			holding(t, deps).scan(ctx, unfenced{})
			owed, _, _, _ := eventRecord(t, database, event.ID)
			var published bool
			if err := database.Pool.QueryRow(ctx, `select published_at is not null from events where id = $1`, event.ID).Scan(&published); err != nil {
				t.Fatalf("read whether the event is published: %v", err)
			}
			if published || !slices.Equal(owed, row.owed) {
				t.Fatalf("after a pass whose topic send failed, the event is published %t owing %v, want it held owing %v", published, owed, row.owed)
			}

			publisher.setFailTopic("")
			dueNow(t, database, earlier.ID)
			dueNow(t, database, event.ID)
			holding(t, deps).scan(ctx, unfenced{})
			if err := database.Pool.QueryRow(ctx, `select published_at is not null from events where id = $1`, event.ID).Scan(&published); err != nil {
				t.Fatalf("read whether the event is published: %v", err)
			}
			owed, _, _, _ = eventRecord(t, database, event.ID)
			topics := topicsOf(publisher.all())
			t.Logf("recorded %v: the passes published %v; the event is published %t, owing %v", recorded, topics, published, owed)
			if !published || len(owed) != 0 {
				t.Fatalf("after the second pass the event is published %t owing %v, want it published owing nothing", published, owed)
			}
			if sent := slices.Contains(topics, s1); sent != row.sent {
				t.Fatalf("the passes sent to %s: %t, want %t", s1, sent, row.sent)
			}
		})
	}
}

func TestTheCopyDecisionReadsDispatchsFormAsItsSession(t *testing.T) {
	t.Parallel()
	const comment = "00000000-0000-0000-0009-000000000002"
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	seedDelivery(t, database, comment, "session:s1", "s1", "sent")
	deps := Deps{Store: database}
	for _, row := range []struct {
		subject string
		want    sendState
	}{
		{subject: contracts.LegacyAgentSubject("s1"), want: skipped},
		{subject: dispatchForm(t, contracts.NoProject, "s1"), want: skipped},
		{subject: dispatchForm(t, "TT", "s1"), want: skipped},
		{subject: contracts.AgentSubject("TT", "s1"), want: unsent},
	} {
		t.Run(row.subject, func(t *testing.T) {
			send := &chainSend{event: &batchEvent{}, dest: destination{subject: row.subject, postIntentComment: comment, postIntentTargets: []string{"session:s1"}}}
			state, err := decideIntentCopy(ctx, deps, send)
			if err != nil {
				t.Fatalf("decide the copy on %s: %v", row.subject, err)
			}
			if state != row.want {
				t.Fatalf("the copy on %s is decided %v, want %v", row.subject, state, row.want)
			}
		})
	}
}

type fallbackBeforeRollback struct {
	Publisher
	bus.Sender
	destination string
	lose        func()
	sent        bool
}

func (p *fallbackBeforeRollback) WindowUntil(func() time.Time) bus.Sender { return p }

func (p *fallbackBeforeRollback) PublishAsync(item contracts.Envelope) <-chan error {
	if item.Topic != "notifications.agent.s1" && item.Topic != p.destination {
		return p.Sender.PublishAsync(item)
	}
	err := <-p.Sender.PublishAsync(item)
	if err == nil {
		p.sent = true
		p.lose()
	}
	return answered(err)
}

// TestADispatchFormFallbackReclaimedAfterRollbackIsStoredOnce holds a fallback row on Dispatch's
// form of s1's copy to one stored copy: the first pass publishes the copy through the bus client,
// which names its publication id, and loses its hold before it settles the row; the pass that
// reclaims the row publishes it again, and the stream holds the copy once, under the publication
// id of s1's own topic.
func TestADispatchFormFallbackReclaimedAfterRollbackIsStoredOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newRoleRig(t)
	deps := rig.deps()
	commentID := seedHeldFallbackCopy(ctx, t, deps)
	const destination = "notifications.dispatch.agent.TT.s1"
	if _, err := rig.database.Pool.Exec(ctx, `
			update comment_fallback_copies set destination = $2 where comment_id = $1
		`, commentID, destination); err != nil {
		t.Fatalf("record the future writer's fallback destination: %v", err)
	}
	next := uuid.New()
	beforeRollback := &fallbackBeforeRollback{
		Publisher: rig.client, Sender: rig.client.WindowUntil(nil), destination: destination,
		lose: func() { holdRow(t, rig.database, next) },
	}
	deps.Publisher = beforeRollback
	bareOutbox(deps, holdingProcess(t, rig.database)).publishFallbackCopies(ctx, unfenced{})
	if !beforeRollback.sent {
		t.Fatal("the writer stored no fallback before losing its hold")
	}
	if row := readHeldCopy(t, rig.database, commentID, destination); row.settled || row.published {
		t.Fatalf("the lost hold settled its fallback row: %+v", row)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
			update comment_fallback_copies set next_attempt_at = now() - interval '1 second' where comment_id = $1
		`, commentID); err != nil {
		t.Fatalf("expire the lost fallback claim: %v", err)
	}
	deps.Publisher = rig.client
	bareOutbox(deps, next).publishFallbackCopies(ctx, unfenced{})
	bareOutbox(deps, next).publishFallbackCopies(ctx, unfenced{})
	if row := readHeldCopy(t, rig.database, commentID, destination); !row.settled || !row.published {
		t.Fatalf("the reclaimed fallback row was not settled published: %+v", row)
	}
	wantID := contracts.AgentSendDedupeKey("s1",
		model.CommentMentionIdempotencyKey(commentID, "session:s1", "steer", 1)) + ":notifications.agent.s1"
	ids := append(storedMsgIDs(t, rig.conn, destination), storedMsgIDs(t, rig.conn, "notifications.agent.s1")...)
	if !slices.Equal(ids, []string{wantID}) {
		t.Fatalf("the rollback replay stored publication ids %v, want the legacy publication id once: %s", ids, wantID)
	}
}

// TestTheOutboxReadsEachFormAsTheSQLReadersDo holds the outbox's reading of a recorded subject
// (sessionOfSubject, which nodeOfSubject and recordedKey read) to model.SessionOfTopicSQL, which
// the answers window and the census read the outbox's records through: a session's own topic and
// Dispatch's form of its copy with no project, under keys of two, five and ten characters and one
// with a digit after its first letter, and for a session id with an equals sign, each name the one
// session both read; a malformed form, an owner's topic and the three other forms of a session's
// copy (the broker's wake, the listener's notice and the merge-state copy) name none in either.
func TestTheOutboxReadsEachFormAsTheSQLReadersDo(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	built := func(subject string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("build a form of s1: %v", err)
		}
		return subject
	}
	for _, row := range []struct{ subject, session string }{
		{contracts.LegacyAgentSubject("s1"), "s1"},
		{dispatchForm(t, contracts.NoProject, "s1"), "s1"},
		{dispatchForm(t, "TT", "s1"), "s1"},
		{dispatchForm(t, "INFRA", "s1"), "s1"},
		{dispatchForm(t, "ABCDEFGHIJ", "s1"), "s1"},
		{dispatchForm(t, "A1", "s1"), "s1"},
		{dispatchForm(t, "TT", "s=1"), "s=1"},
		{"notifications.dispatch.agent.ABCDEFGHIJK.s1", ""},
		{"notifications.dispatch.agent.T.s1", ""},
		{"notifications.dispatch.agent.1T.s1", ""},
		{"notifications.dispatch.agent.TT.s~1", ""},
		{"notifications.dispatch.issue.T-1.comment.created", ""},
		{built(native.BrokerWakeSubject("s1")), ""},
		{built(native.NoticeSubject("TT", "s1")), ""},
		{built(native.MergeStateSubject("acme", "widgets", "7", "s1")), ""},
	} {
		if outbox, ok := sessionOfSubject(row.subject); outbox != row.session || ok != (row.session != "") {
			t.Errorf("the outbox reads %s as session %q (%t), want %q", row.subject, outbox, ok, row.session)
		}
		var read *string
		if err := database.Pool.QueryRow(context.Background(), `select `+model.SessionOfTopicSQL("$1::text"), row.subject).Scan(&read); err != nil {
			t.Fatalf("read the session %s names: %v", row.subject, err)
		}
		named := ""
		if read != nil {
			named = *read
		}
		if named != row.session {
			t.Errorf("model.SessionOfTopicSQL reads %s as session %q, want %q", row.subject, named, row.session)
		}
	}
}

// TestARetryOfAnEventRefusedOnDispatchsFormSendsThatSessionNothing holds an event whose
// refused_destinations hold Dispatch's form of s1's copy under a project to sending s1 nothing
// again, on that form or on s1's own topic, which the session route names (the control: with
// nothing refused, the route sends s1 its copy).
func TestARetryOfAnEventRefusedOnDispatchsFormSendsThatSessionNothing(t *testing.T) {
	t.Parallel()
	form := dispatchForm(t, "TT", "s1")
	for _, row := range []struct {
		name    string
		refused map[string]string
		sent    bool
	}{
		{name: "refused on Dispatch's form under a project", refused: map[string]string{form: "refused"}},
		{name: "control: nothing refused", refused: map[string]string{}, sent: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			broker := events.NewBroker()
			route := "session:s1"
			seedIssue(t, database, "T-1", &route)
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.Message{ID: "6b1b1c5e-0d3a-4c38-9b7e-0a5f8a0c0302", IssueKey: new("T-1"), Body: "for s1"},
			})
			refused, err := json.Marshal(row.refused)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `update events set refused_destinations = $2 where id = $1`, event.ID, refused); err != nil {
				t.Fatalf("record the event's refused destinations as %s: %v", refused, err)
			}

			publisher := &recordingPublisher{}
			holding(t, Deps{Store: database, Publisher: publisher, Broker: broker}).scan(ctx, unfenced{})
			var published bool
			if err := database.Pool.QueryRow(ctx, `select published_at is not null from events where id = $1`, event.ID).Scan(&published); err != nil {
				t.Fatalf("read whether the event is published: %v", err)
			}
			topics := topicsOf(publisher.all())
			sent := slices.Contains(topics, contracts.LegacyAgentSubject("s1")) || slices.Contains(topics, form)
			if !published || sent != row.sent {
				t.Fatalf("the retry published the event %t and sent %v, sending s1 %t; want it published, sending s1 %t", published, topics, sent, row.sent)
			}
		})
	}
}
