package outbox

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type smallCopyPublisher struct{ *recordingPublisher }

func (p smallCopyPublisher) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p smallCopyPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	if !strings.Contains(item.Payload, "payload_omitted") {
		return answered(envoybustest.ErrTooLarge)
	}
	return p.recordingPublisher.PublishAsync(item)
}

func (p smallCopyPublisher) Request(subject string, item contracts.Envelope, opts envoybustest.RequestOptions) <-chan error {
	if !strings.Contains(item.Payload, "payload_omitted") {
		return answered(envoybustest.ErrTooLarge)
	}
	return p.recordingPublisher.Request(subject, item, opts)
}

func setStoredEvent(t *testing.T, database *store.Store, id int64, columns string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update events set `+columns+` where id = $1`, id)
		return err
	}); err != nil {
		t.Fatalf("set %s of event %d: %v", columns, id, err)
	}
}

func payloadsByTopic(publisher *recordingPublisher) map[string]string {
	payloads := map[string]string{}
	for _, item := range publisher.all() {
		payloads[item.Topic] = item.Payload
	}
	return payloads
}

func TestOnlyACopyForOneAgentOrOneRoleNamesTheHiddenProjects(t *testing.T) {
	t.Parallel()
	const (
		otherPrivate   = `update projects set visibility = 'private', owner = 'alice' where key = 'OTHER'`
		otherPreparing = `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('OTHER', 1, 'preparing', 'alice', now())`
		otherCancelled = `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('OTHER', 2, 'cancelled', 'alice', now())`
		namesOther     = `target_project_keys = '{OTHER}', copied_project_keys = '{}'`
	)
	for _, test := range []struct {
		name, keys string
		states     []string
		small      bool
		recorded   bool
		member     string
	}{
		{name: "every project is public", keys: namesOther},
		{name: "both projects are private", keys: namesOther, states: []string{projectClosed, otherPrivate}, member: `,"protected_projects":["OTHER","TT"]`},
		{name: "both projects are private and only a small copy fits", keys: namesOther, states: []string{projectClosed, otherPrivate}, small: true, member: `,"protected_projects":["OTHER","TT"]`},
		{name: "both projects are private and the write recorded who gets a copy", keys: namesOther, states: []string{projectClosed, otherPrivate}, recorded: true, member: `,"protected_projects":["OTHER","TT"]`},
		{name: "another project is being prepared", keys: namesOther, states: []string{otherPreparing}, member: `,"protected_projects":["OTHER"]`},
		{name: "its preparation was cancelled", keys: namesOther, states: []string{otherPreparing, otherCancelled}},
		{name: "the event is for readers of every project", keys: `target_project_keys = '{*}', copied_project_keys = '{}'`, states: []string{otherPrivate}, member: `,"protected_projects":["OTHER"]`},
		{name: "the event's second projects are undecided", keys: `target_project_keys = null, copied_project_keys = '{OTHER}'`, states: []string{otherPrivate}, member: `,"protected_projects":["OTHER"]`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", new("role:reviewer"))
			seedOtherProject(t, database, "public")
			placeSessions(t, database, map[string][]string{"follower": {tieToMember}})
			alice := model.Actor{Kind: "user", ID: "alice"}
			root := seedThreadComment(t, database, "T-1", "", alice, nil)
			chooseThread(t, database, root, "follower", true)
			reply := seedThreadComment(t, database, "T-1", "", alice, &root)
			broker := events.NewBroker()
			if test.recorded {
				broker.RecordRecipients()
			}
			event := appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: reply, ReplyTo: &root})
			setStoredEvent(t, database, event.ID, test.keys)
			execAll(t, database, test.states...)

			publisher := &recordingPublisher{}
			deps := withHeldRoles(Deps{Store: database, Publisher: publisher})
			if test.small {
				deps.Publisher = smallCopyPublisher{publisher}
			}
			if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
				t.Fatalf("scan the batch: %v", err)
			}
			sent := payloadsByTopic(publisher)
			onIssue := sent[contracts.DispatchIssueSubject("TT", "T-1", event.Type)]
			if onIssue == "" || strings.Contains(onIssue, "protected_projects") || strings.Contains(onIssue, "payload_omitted") != test.small {
				t.Fatalf("the issue's subject took %q, want the event with its payload left out %t and without the hidden projects", onIssue, test.small)
			}
			with := func(members string) string { return strings.TrimSuffix(onIssue, "}") + members + "}" }
			for topic, want := range map[string]string{
				roleTopic:                                with(test.member),
				contracts.LegacyAgentSubject("follower"): with(`,"follows_thread":true` + test.member),
			} {
				if sent[topic] != want {
					t.Errorf("%s took\n%s\nwant\n%s", topic, sent[topic], want)
				}
			}
		})
	}
}

func TestTheFrameOfATaskRunNamesTheHiddenProjectOfItsAgents(t *testing.T) {
	t.Parallel()
	const member = `,"protected_projects":["OTHER"]`
	for _, test := range []struct {
		name, visibility string
		agents           *string
		member           string
	}{
		{name: "the agents of a hidden project", visibility: "private", agents: new("OTHER"), member: member},
		{name: "a run that names two projects", visibility: "private", agents: new(""), member: member},
		{name: "the agents of the issue's project", visibility: "private", agents: new("TT")},
		{name: "a run that a step write alone holds", visibility: "private"},
		{name: "every project is public", visibility: "public", agents: new("OTHER")},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			seedOtherProject(t, database, test.visibility)
			appendEvent(t, database, events.NewBroker(), model.StepRecorded.New(model.Event{}, model.Actor{Kind: "system", ID: "legion-launch-execution"},
				model.StepRecordedEventPayload{StepRecord: model.StepRecord{ID: "a-run", Issue: "T-1"}, AgentProject: test.agents, Changed: []string{"issue"}}))
			publisher := &recordingPublisher{}
			deps := Deps{Store: database, Publisher: publisher}
			if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
				t.Fatalf("scan the batch: %v", err)
			}
			frame := payloadsByTopic(publisher)[contracts.DispatchRecordSubject("TT", "T-1", model.StepRecordedEventType)]
			if frame == "" || strings.Contains(frame, "protected_projects") != (test.member != "") || !strings.HasSuffix(frame, test.member+"}") {
				t.Errorf("the record's subject took %q, want a frame that ends with %q", frame, test.member)
			}
		})
	}
}

func TestAReferenceToAHiddenItemLeavesNoKeyInTheFrame(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", new("session:reader"))
	seedOtherProject(t, database, "private")
	placeSessions(t, database, map[string][]string{"reader": {tieToMember}})
	event := appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "8f14e45f-ceea-467a-9c1e-000000000001", IssueKey: new("T-1"), Body: "See the other item."}},
	})
	setStoredEvent(t, database, event.ID, `target_project_keys = '{OTHER}', copied_project_keys = '{}',
		payload = payload || '{"references_changed_truncated_projects": {"issue": {"OTHER": 101}}}'`)

	publisher := &recordingPublisher{}
	deps := Deps{Store: database, Publisher: publisher}
	if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan the batch: %v", err)
	}
	sent := payloadsByTopic(publisher)
	onIssue := sent[contracts.DispatchIssueSubject("TT", "T-1", event.Type)]
	if onIssue == "" || strings.Contains(onIssue, "OTHER") {
		t.Errorf("the issue's subject took %q, want the event without the key of the other project", onIssue)
	}
	if copied, want := sent[contracts.LegacyAgentSubject("reader")], strings.TrimSuffix(onIssue, "}")+`,"protected_projects":["OTHER"]}`; copied != want {
		t.Errorf("the session took\n%s\nwant the other project in the member alone\n%s", copied, want)
	}
}
