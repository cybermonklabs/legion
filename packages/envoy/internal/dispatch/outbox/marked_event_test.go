package outbox

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients/recipientstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/lockwaittest"
)

func TestTheOutboxRunsNoRecipientLookupForAMarkedEvent(t *testing.T) {
	t.Parallel()
	for _, recorded := range []struct {
		name       string
		mark       func(testing.TB, *store.Store, int64, string, []storetest.RecipientRow)
		unreadable bool
	}{
		{name: "its write recorded its rows", mark: storetest.MarkWithRows},
		{name: "its write recorded its rows and its payload cannot be read", mark: storetest.MarkWithRows, unreadable: true},
		{name: "an outbox recorded its rows after the commit", mark: storetest.SettleWithRows},
	} {
		t.Run(recorded.name, func(t *testing.T) {
			t.Parallel()
			requireNoRecipientLookup(t, recorded.mark, recorded.unreadable)
		})
	}
}

func requireNoRecipientLookup(t *testing.T, mark func(testing.TB, *store.Store, int64, string, []storetest.RecipientRow), unreadable bool) {
	t.Helper()
	ctx := t.Context()
	database := storetest.Open(t)
	w := seedStaticWorld(t, database)[0]
	alice := model.Actor{Kind: "user", ID: "alice"}
	recorded := map[int64][]storetest.RecipientRow{}
	var ids []int64
	for _, eventType := range listedTypes() {
		event := insertUnmarkedEvent(t, database, model.Event{
			IssueKey: new(w.key), Type: eventType, Actor: alice, Payload: worldPayloads(eventType, w)[0].payload,
		})
		rows := listedRowsOf(eventType)
		mark(t, database, event.ID, model.PersonWordsEventTypesSQL, rows)
		if unreadable {
			makePayloadUnreadable(t, database, event.ID)
		}
		recorded[event.ID] = rows
		ids = append(ids, event.ID)
	}
	moveTheRouting(t, database, w)

	deps := withHeldRoles(Deps{Store: database})
	pending, _, _, err := readBatch(ctx, deps, holding(t, deps).instance)
	if err != nil {
		t.Fatalf("read the batch: %v", err)
	}
	if len(pending) != len(ids) {
		t.Fatalf("the batch read %d events, want the %d marked ones", len(pending), len(ids))
	}
	for _, read := range pending {
		item := &batchEvent{pendingEvent: read, delivered: recordedSetOf(read.destinations)}
		if item.item, err = envelope(read.event, read.slug, read.record); err != nil {
			t.Fatalf("the envelope of event %d: %v", read.event.ID, err)
		}
		selected, err := eventDestinations(item, markedEventLookups{t: t, event: read.event})
		if err != nil {
			t.Errorf("the destinations of marked %s event %d: %v", read.event.Type, read.event.ID, err)
			continue
		}
		var got []string
		for _, dest := range selected.list {
			got = append(got, dest.subject)
		}
		want := slices.Clone(ownerSubjects(read.event, item.item))
		for _, row := range recorded[read.event.ID] {
			want = append(want, recipientSubject(row))
		}
		if !slices.Equal(got, want) {
			t.Errorf("marked %s event %d goes to %v, want its owner subjects and then its rows, %v",
				read.event.Type, read.event.ID, got, want)
		}
	}

	if unreadable {
		return
	}
	answers, err := SelectWriteDestinations(ctx, t.Context, deps, ids)
	if err != nil {
		t.Fatalf("the write's recipients answer of the marked events: %v", err)
	}
	for _, answer := range answers {
		item, err := envelope(answer.Event, "", nil)
		if err != nil {
			t.Fatalf("the envelope of event %d: %v", answer.Event.ID, err)
		}
		if want := ownerSubjects(answer.Event, item); !slices.Equal(answer.Subjects, want) {
			t.Errorf("the answer for marked %s event %d names the subjects %v, want %v", answer.Event.Type, answer.Event.ID, answer.Subjects, want)
		}
		var got, want []recipientKey
		for _, recipient := range answer.Items {
			got = append(got, recipientKey{recipient.Kind, recipient.ID})
		}
		for _, row := range recorded[answer.Event.ID] {
			want = append(want, recipientKey{row.Kind, row.Addressee})
		}
		if answer.Event.Type == "message.created" || answer.Event.Type == "message.answered" {
			want = append(want, recipientKey{model.RecipientKindSession, worldMessenger})
		}
		if !slices.Equal(got, want) {
			t.Errorf("the answer for marked %s event %d names %v, want its rows, %v", answer.Event.Type, answer.Event.ID, got, want)
		}
	}
}

// A later build can write a payload that this build does not decode, of a type that it does not declare or in another form, and record
// the event's recipients at the commit. This build sends the event to them, and not to the route that its issue has by now. An event
// of an undeclared type with no recorded recipients goes to that route.
func TestAnUndecodedEventReachesItsRecordedRecipients(t *testing.T) {
	t.Parallel()
	const recorded, present = "session-recorded", "session-present-route"
	for name, written := range map[string]struct {
		kind, payload string
		marked        bool
		reached       string
	}{
		"an undeclared type with recorded recipients":                            {"future.event", `{"future":"kept"}`, true, recorded},
		"a declared type in a form it does not decode, with recorded recipients": {"issue.updated", `{"title":7}`, true, recorded},
		"an undeclared type with none recorded":                                  {"future.event", `{"future":"kept"}`, false, present},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", new("session:"+recorded))
			event := insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "comment.edited",
				Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{"id": uuid.NewString()}}).ID
			if _, err := database.Pool.Exec(t.Context(), `update events set type = $2, payload = $3::jsonb, notify = true where id = $1`,
				event, written.kind, written.payload); err != nil {
				t.Fatalf("make the event a %s of a later build: %v", written.kind, err)
			}
			if written.marked {
				storetest.MarkWithRows(t, database, event, model.PersonWordsEventTypesSQL, []storetest.RecipientRow{
					{Kind: model.RecipientKindSession, Addressee: recorded, Reason: model.RecipientReasonRoute, Place: 1},
				})
			}
			if _, err := database.Pool.Exec(t.Context(), `update issues set route = $1 where key = 'T-1'`, "session:"+present); err != nil {
				t.Fatalf("move the route: %v", err)
			}

			deps := Deps{Store: database, Publisher: &recordingPublisher{}, Broker: events.NewBroker(), ControllerDeliveryGate: true}
			if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
				t.Fatalf("scan the batch: %v", err)
			}
			want := []string{
				contracts.DispatchIssueSubject("TT", "T-1", written.kind),
				contracts.LegacyAgentSubject(written.reached),
			}
			if row := readEventRow(t, database, event); row.publishedAt == nil || !slices.Equal(row.destinations, want) {
				t.Errorf("the %s has published_at %v and reached %v, want it published to %v", written.kind, row.publishedAt, row.destinations, want)
			}
			answers, err := SelectWriteDestinations(t.Context(), t.Context, deps, []int64{event})
			if (err == nil) != written.marked {
				t.Errorf("the write's answer for the %s gives the error %v, want one only where no recipients are recorded", written.kind, err)
			}
			named := []model.WriteRecipient{{Kind: model.RecipientKindSession, ID: written.reached, State: "routed"}}
			if len(answers) != 1 || !reflect.DeepEqual(answers[0].Items, named) {
				t.Errorf("the write's answers for the %s are %+v, want one that names %+v", written.kind, answers, named)
			}
		})
	}
}

func makePayloadUnreadable(t *testing.T, database *store.Store, eventID int64) {
	t.Helper()
	var kind string
	var payload map[string]json.RawMessage
	if err := database.Pool.QueryRow(t.Context(), `select type, payload from events where id = $1`, eventID).Scan(&kind, &payload); err != nil {
		t.Fatalf("read the payload of event %d: %v", eventID, err)
	}
	for _, member := range slices.Sorted(maps.Keys(payload)) {
		stored := payload[member]
		payload[member] = json.RawMessage(`[7]`)
		unreadable, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("encode the payload of event %d: %v", eventID, err)
		}
		if _, err := model.DecodeEventPayload(kind, unreadable); err != nil {
			if _, err := database.Pool.Exec(t.Context(), `update events set payload = $2 where id = $1`, eventID, unreadable); err != nil {
				t.Fatalf("make the payload of event %d unreadable: %v", eventID, err)
			}
			return
		}
		payload[member] = stored
	}
	t.Fatalf("the payload of %s event %d decodes whichever member has a wrong type", kind, eventID)
}

func listedTypes() []string {
	var types []string
	for _, row := range recipientstest.Rows {
		if !slices.Contains(types, row.Type) {
			types = append(types, row.Type)
		}
	}
	return types
}

// Each fixture recipient must differ from every lookup recipient.
func listedRowsOf(eventType string) []storetest.RecipientRow {
	var rows []storetest.RecipientRow
	for _, entry := range recipientstest.Rows {
		if entry.Route == "" || entry.Type != eventType {
			continue
		}
		place := int64(len(rows) + 1)
		row := storetest.RecipientRow{Kind: "session", Addressee: "session-recorded-" + strconv.FormatInt(place, 10), Reason: entry.Reason, Place: place}
		if entry.Case == "route role" || entry.Reason == model.RecipientReasonController {
			row.Kind, row.Addressee = "role", worldRole
		}
		rows = append(rows, row)
	}
	return rows
}

func recipientSubject(row storetest.RecipientRow) string {
	if row.Kind == "role" {
		return subjectnamestest.RoleTopic(row.Addressee)
	}
	return contracts.LegacyAgentSubject(row.Addressee)
}

func moveTheRouting(t *testing.T, database *store.Store, w worldIssue) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `update issues set route = 'session:session-new-route' where key = $1`, w.key); err != nil {
		t.Fatalf("route %s anew: %v", w.key, err)
	}
	claimIssue(t, database, w.key, model.Actor{Kind: "session", ID: "session-new-claimant"})
	seedFollower(t, database, w.ask, "session-new-follower")
	for _, document := range []string{w.spec, w.notes} {
		if _, err := database.Pool.Exec(t.Context(), `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, 2, 'Text, again.', '[{"kind":"session","id":"session-new-credit"}]')
		`, document); err != nil {
			t.Fatalf("credit a new session in document %s: %v", document, err)
		}
	}
}

// A read of the event's intents is no recipient lookup.
type markedEventLookups struct {
	t     *testing.T
	event model.Event
}

func (l markedEventLookups) asked(read, id string) error {
	l.t.Errorf("the destinations of marked %s event %d asked %s(%s), a recipient read", l.event.Type, l.event.ID, read, id)
	return fmt.Errorf("a marked event asked %s(%s)", read, id)
}

func (l markedEventLookups) followers(askID string) ([]string, error) {
	return nil, l.asked("followers", askID)
}

func (l markedEventLookups) askAuthor(askID string) string {
	_ = l.asked("askAuthor", askID)
	return ""
}

func (l markedEventLookups) carriedApprovalAnswer(eventID int64) (bool, error) {
	return false, l.asked("carriedApprovalAnswer", strconv.FormatInt(eventID, 10))
}

func (markedEventLookups) answeredCommentAuthor(string) (string, error) { return "", nil }

func (markedEventLookups) rootComment(string) (threadRoot, error) { return threadRoot{}, nil }

func (markedEventLookups) messageAuthor(string) (model.Actor, bool, error) {
	return model.Actor{}, false, nil
}

func (markedEventLookups) rootMessageAuthor(string) (string, error) { return "", nil }

func (l markedEventLookups) documentAuthors(artifactID string) ([]string, error) {
	return nil, l.asked("documentAuthors", artifactID)
}

func (l markedEventLookups) commentRecipients(commentID string) ([]threadRecipient, error) {
	return nil, l.asked("commentRecipients", commentID)
}

func (l markedEventLookups) primaryDocumentAuthors(issueKey string) ([]string, error) {
	return nil, l.asked("primaryDocumentAuthors", issueKey)
}

func (markedEventLookups) issueArchitect(string, string, string, ...string) (architectRoute, error) {
	return architectRoute{}, nil
}

func (markedEventLookups) reofferArchitect(string, string, []architectReoffer, []string) (architectRoute, *architectReoffer) {
	return architectRoute{}, nil
}

func (l markedEventLookups) mentionOutcomes(commentID string) (mentionOutcomes, error) {
	return mentionOutcomes{}, l.asked("mentionOutcomes", commentID)
}

func (markedEventLookups) threadLeaves(string) ([]string, error) { return nil, nil }

func (markedEventLookups) intentsOfEvent(int64) []eventIntent { return nil }

func TestAMarkedEventWhosePayloadDoesNotDecodeGoesToItsRecordedRecipients(t *testing.T) {
	t.Parallel()
	event := model.Event{ID: 42, Type: "issue.updated", IssueKey: new("TEST-1"), Project: "TEST", Notify: true,
		Payload: model.UndecodedEventPayload(`{"title":7,"future":1e400}`)}
	item, err := envelope(event, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := eventDestinations(&batchEvent{item: item, pendingEvent: pendingEvent{
		event: event, routing: routing{route: new("session:router"), claimant: "claimant"}, marked: true,
		recipients: []eventRecipient{
			{Kind: model.RecipientKindRole, Addressee: "reviewer", Reason: model.RecipientReasonRoute},
			{Kind: model.RecipientKindSession, Addressee: "planner", Reason: model.RecipientReasonClaimant},
		},
	}}, &lookups{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, dest := range selected.list {
		got = append(got, dest.subject)
	}
	want := append(ownerSubjects(event, item), subjectnamestest.RoleTopic("reviewer"), contracts.LegacyAgentSubject("planner"))
	if !slices.Equal(got, want) {
		t.Fatalf("destinations = %q, want the owner's subjects and the recorded recipients %q", got, want)
	}
}

func TestAnEventAnOlderBuildWroteReachesTheRecipientsTheLookupsName(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	writer := model.Actor{Kind: "session", ID: "session-writer"}
	ask := seedAsk(t, database, "T-1", alice, "Ship it?")
	seedFollower(t, database, ask, "session-first-follower")
	seedFollower(t, database, ask, "session-second-follower")
	root := seedThreadComment(t, database, "T-1", "", writer, nil)
	reply := seedThreadComment(t, database, "T-1", "", alice, &root)
	checks := []struct {
		event model.Event
		want  []storetest.RecipientRow
	}{
		{
			event: insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "ask.answered", Actor: alice,
				Payload: map[string]any{"id": ask}}),
			want: []storetest.RecipientRow{
				{Kind: "session", Addressee: "session-first-follower", Reason: "follower"},
				{Kind: "session", Addressee: "session-second-follower", Reason: "follower"},
			},
		},
		{
			event: insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
				Payload: map[string]any{"id": reply, "reply_to": root}}),
			want: []storetest.RecipientRow{{Kind: "session", Addressee: writer.ID, Reason: "author"}},
		},
	}

	stop := runGuarded(t, database, &recordingPublisher{}, events.NewBroker())
	ids := make([]int64, len(checks))
	for index, check := range checks {
		ids[index] = check.event.ID
		waitFor(t, fmt.Sprintf("the outbox publishing the %s", check.event.Type), func() bool {
			return publishedAt(t, database, check.event.ID) != nil
		})
	}
	stop()
	for _, check := range checks {
		var reached []string
		for _, row := range check.want {
			reached = append(reached, contracts.LegacyAgentSubject(row.Addressee))
		}
		if got := agentTopics(readEventRow(t, database, check.event.ID).destinations); !slices.Equal(got, reached) {
			t.Fatalf("the %s reached %v, want the sessions the lookups name, %v", check.event.Type, got, reached)
		}
	}

	recorded := storetest.ReadRecipientRows(t, database, ids)
	for _, check := range checks {
		var got []storetest.RecipientRow
		for _, row := range recorded[check.event.ID] {
			if row.AtCommit {
				t.Errorf("the %s's row %+v reads written at the commit, which its build did not write", check.event.Type, row)
			}
			got = append(got, storetest.RecipientRow{Kind: row.Kind, Addressee: row.Addressee, Reason: row.Reason})
		}
		if !slices.Equal(got, check.want) {
			t.Errorf("the %s has the rows %+v, want %+v", check.event.Type, got, check.want)
		}
	}
}

// The lookup path reaches a session past Envoy's bound on a session id and writes no row for it, and
// the record that first counts it reached says so once, by the reason and the length: a later batch
// that tries the event again for another destination says nothing more.
func TestTheLookupPathNamesASessionItLeavesOutOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	ask := seedAsk(t, database, "T-1", alice, "Ship it?")
	long := strings.Repeat("f", native.NativeSessionIDMaxBytes+1)
	seedFollower(t, database, ask, long)
	seedFollower(t, database, ask, "session-refused")
	event := insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "ask.answered", Actor: alice,
		Payload: map[string]any{"id": ask}})
	logs := &logtest.Buffer{}
	publisher := &recordingPublisher{failTopic: contracts.LegacyAgentSubject("session-refused")}
	stop := runDeps(t, withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: events.NewBroker(), Listen: database.Pool.Listener, ControllerDeliveryGate: true,
		Logger: slog.New(slog.NewTextHandler(logs, nil))}))
	testwait.Until(t, "two batches to record the event", func() (int, bool) {
		attempts := readEventRow(t, database, event.ID).attempts
		return attempts, attempts >= 2
	})
	stop()
	lines := slices.Collect(strings.Lines(logs.Lines("past Envoy's bound")))
	if len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf("event_id=%d reason=follower bytes=%d", event.ID, len(long))) ||
		strings.Contains(lines[0], long[:64]) {
		t.Errorf("the log names the left-out session in %.600q, want one line with the event, the reason and the length", lines)
	}
	for _, row := range storetest.ReadRecipientRows(t, database, []int64{event.ID})[event.ID] {
		if row.Addressee == long {
			t.Error("the record wrote a row for the session past the bound")
		}
	}
}

// The lookup path writes a session's row of an event an older build wrote once the event reached
// that session: a batch that reaches one follower of the ask and fails to reach the other backs the
// event off with the reached follower's row alone, and the next batch, which reaches the other,
// publishes the event and adds that follower's row.
func TestTheLookupPathWritesARowForEachSessionTheEventReached(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	ask := seedAsk(t, database, "T-1", alice, "Ship it?")
	seedFollower(t, database, ask, "session-reached")
	seedFollower(t, database, ask, "session-later")
	event := insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "ask.answered", Actor: alice,
		Payload: map[string]any{"id": ask}}).ID
	reached, later := contracts.LegacyAgentSubject("session-reached"), contracts.LegacyAgentSubject("session-later")
	publisher := &countingPublisher{failTopics: map[string]error{later: errors.New("the stream answered that its storage is full")}}
	deps := withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: events.NewBroker(), ControllerDeliveryGate: true})
	instance := holding(t, deps).instance
	rows := func() []storetest.RecipientRow {
		var rows []storetest.RecipientRow
		for _, row := range storetest.ReadRecipientRows(t, database, []int64{event})[event] {
			rows = append(rows, storetest.RecipientRow{Kind: row.Kind, Addressee: row.Addressee, Reason: row.Reason})
		}
		slices.SortFunc(rows, func(a, b storetest.RecipientRow) int { return strings.Compare(a.Addressee, b.Addressee) })
		return rows
	}

	if _, err := scanBatch(ctx, deps, unfenced{}, instance); err != nil {
		t.Fatalf("scan the first batch: %v", err)
	}
	if row := readEventRow(t, database, event); row.publishedAt != nil || row.attempts != 1 ||
		!slices.Contains(row.destinations, reached) || slices.Contains(row.destinations, later) {
		t.Fatalf("after the first batch the event is %+v, want it backed off once, having reached %s and not %s", row, reached, later)
	}
	want := []storetest.RecipientRow{{Kind: "session", Addressee: "session-reached", Reason: "follower"}}
	if got := rows(); !slices.Equal(got, want) {
		t.Fatalf("the backed-off event has the rows %+v, want the reached follower's alone, %+v", got, want)
	}

	publisher.mu.Lock()
	publisher.failTopics = nil
	publisher.mu.Unlock()
	if _, err := database.Pool.Exec(ctx, `update event_delivery_state set next_attempt_at = now() where id = $1`, event); err != nil {
		t.Fatalf("make the backed-off event due: %v", err)
	}
	if _, err := scanBatch(ctx, deps, unfenced{}, instance); err != nil {
		t.Fatalf("scan the second batch: %v", err)
	}
	if row := readEventRow(t, database, event); row.publishedAt == nil || !slices.Contains(row.destinations, later) {
		t.Fatalf("after the second batch the event is %+v, want it published, having reached %s", row, later)
	}
	want = append(want, storetest.RecipientRow{Kind: "session", Addressee: "session-later", Reason: "follower"})
	slices.SortFunc(want, func(a, b storetest.RecipientRow) int { return strings.Compare(a.Addressee, b.Addressee) })
	if got := rows(); !slices.Equal(got, want) {
		t.Fatalf("the published event has the rows %+v, want both followers', %+v", got, want)
	}
}

func TestARetryRepeatsNoCopyToALongSubject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const author = "session-author"
	role := randRole(3000 - len(subjectnamestest.RoleTopic("")))
	claimant := randRole(3000 - len(contracts.AgentTopicPrefix))
	seedIssue(t, database, "T-1", new("role:"+role))
	claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: claimant})
	alice := model.Actor{Kind: "user", ID: "alice"}
	root := seedThreadComment(t, database, "T-1", "", model.Actor{Kind: "session", ID: author}, nil)
	reply := seedThreadComment(t, database, "T-1", "", alice, &root)
	event := insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: map[string]any{"id": reply, "reply_to": root}}).ID
	publisher := &recordingPublisher{failTopic: contracts.LegacyAgentSubject(author)}
	deps := withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()})
	instance := holding(t, deps).instance

	if _, err := scanBatch(ctx, deps, unfenced{}, instance); err != nil {
		t.Fatalf("scan the first batch: %v", err)
	}
	if row := readEventRow(t, database, event); row.publishedAt != nil || row.attempts != 1 {
		t.Fatalf("after the first batch the comment has published_at %v and %d attempts, want it backed off once", row.publishedAt, row.attempts)
	}
	publisher.setFailTopic("")
	dueNow(t, database, event)
	if _, err := scanBatch(ctx, deps, unfenced{}, instance); err != nil {
		t.Fatalf("scan the retry: %v", err)
	}

	row := readEventRow(t, database, event)
	if row.publishedAt == nil || !slices.Contains(row.destinations, contracts.LegacyAgentSubject(author)) {
		t.Fatalf("after the retry the comment has published_at %v, want it published, having reached %s", row.publishedAt, author)
	}
	for _, long := range []struct{ name, subject string }{
		{"role", subjectnamestest.RoleTopic(role)},
		{"claimant", contracts.LegacyAgentSubject(claimant)},
	} {
		if !slices.Contains(row.destinations, long.subject) {
			t.Errorf("the comment does not record the %s's subject of %d bytes", long.name, len(long.subject))
		}
		copies := slices.DeleteFunc(publisher.all(), func(item contracts.Envelope) bool { return item.Topic != long.subject })
		if len(copies) != 1 {
			t.Errorf("the %s was sent the comment %d times, want once", long.name, len(copies))
		}
	}
}

// Only a session's row has a bound, Envoy's on a session id. The session past it gets its copy and no
// row, and the role of the same length gets both.
func TestTheLookupPathRecordsEachRecipientWithinItsBoundAndHoldsNothingBackPastIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	far := randRole(3000)
	seedIssue(t, database, "T-1", new("session:"+far))
	claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "session-claimant"})
	alice := model.Actor{Kind: "user", ID: "alice"}
	var ids []int64
	for _, eventType := range []string{"comment.created", "comment.edited"} {
		ids = append(ids, insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: eventType, Actor: alice,
			Payload: map[string]any{"id": uuid.NewString()}}).ID)
	}
	role := randRole(3000)
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		values ('T-2', 'TT', 2, 'A routed issue', $1, '{"kind":"user","id":"alice"}', 'W2')
	`, "role:"+role); err != nil {
		t.Fatalf("route T-2 to a role of %d bytes: %v", len(role), err)
	}
	var routed []int64
	for _, eventType := range []string{"comment.created", "comment.created", "comment.edited"} {
		routed = append(routed, insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-2"), Type: eventType, Actor: alice,
			Payload: map[string]any{"id": uuid.NewString()}}).ID)
	}

	publisher := &recordingPublisher{}
	deps := withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: events.NewBroker(), ControllerDeliveryGate: true})
	if _, err := scanBatch(ctx, deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}
	reached := []string{contracts.LegacyAgentSubject(far), contracts.LegacyAgentSubject("session-claimant")}
	slices.Sort(reached)
	recorded := storetest.ReadRecipientRows(t, database, ids)
	for _, id := range ids {
		row := readEventRow(t, database, id)
		if row.publishedAt == nil {
			t.Fatalf("the batch did not publish event %d: %+v", id, row)
		}
		got := agentTopics(row.destinations)
		slices.Sort(got)
		if !slices.Equal(got, reached) {
			t.Errorf("event %d reached %v, want the route's session and the claimant, %v", id, got, reached)
		}
		var rows []storetest.RecipientRow
		for _, recipient := range recorded[id] {
			rows = append(rows, storetest.RecipientRow{Kind: recipient.Kind, Addressee: recipient.Addressee, Reason: recipient.Reason})
		}
		if want := []storetest.RecipientRow{{Kind: "session", Addressee: "session-claimant", Reason: "claimant"}}; !slices.Equal(rows, want) {
			t.Errorf("event %d has the rows %+v, want the claimant's alone, %+v", id, rows, want)
		}
	}

	for _, id := range routed {
		row := readEventRow(t, database, id)
		if row.publishedAt == nil {
			t.Errorf("the batch did not publish event %d on the issue of the role of %d bytes", id, len(role))
			continue
		}
		if !slices.Contains(row.destinations, subjectnamestest.RoleTopic(role)) {
			t.Errorf("event %d records no subject of the role of %d bytes among its destinations", id, len(role))
		}
		requireRows(t, database, id, fmt.Sprintf("event %d on the role's issue", id), routeRow(role))
		if !roleForwarded(publisher, id) {
			t.Errorf("event %d was forwarded to no holder of the role of %d bytes", id, len(role))
		}
	}
}

<<<<<<< HEAD
// A session's subject past model.MaxRecordedSubjectBytes stays out of the record of a person's
// comment, with one warning, and holds back no later event of the issue. The session gets its copy of
// both events.
func TestASessionWhoseSubjectIsPastTheRecordsBoundHoldsBackNoLaterEvent(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		bytes    int
		recorded bool
	}{
		{"a subject at the bound", model.MaxRecordedSubjectBytes, true},
		{"a subject a byte past it", model.MaxRecordedSubjectBytes + 1, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := storetest.Open(t)
			session := randRole(tt.bytes - len(contracts.AgentTopicPrefix))
			subject := contracts.LegacyAgentSubject(session)
			seedIssue(t, database, "T-1", new("session:"+session))
			write := func(eventType string) int64 {
				return insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: eventType,
					Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{"id": uuid.NewString()}}).ID
			}
			comment, later := write("comment.created"), write("comment.edited")
			logs := &logtest.Buffer{}
			publisher := &countingPublisher{}
			deps := withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: events.NewBroker(), Logger: slog.New(slog.NewTextHandler(logs, nil)), ControllerDeliveryGate: true})
			if _, err := scanBatch(ctx, deps, unfenced{}, holding(t, deps).instance); err != nil {
				t.Fatalf("scan the batch: %v", err)
			}

			first, second := readEventRow(t, database, comment), readEventRow(t, database, later)
			if first.publishedAt == nil || second.publishedAt == nil {
				t.Fatalf("the comment has published_at %v and the later edit %v, want both published", first.publishedAt, second.publishedAt)
			}
			if got := slices.Contains(first.destinations, subject); got != tt.recorded {
				t.Errorf("the comment records the session's subject of %d bytes: %t, want %t", len(subject), got, tt.recorded)
			}
			if !slices.Contains(second.destinations, subject) {
				t.Errorf("the edit, which the index does not key, records no subject of the session")
			}
			if sent := len(slices.DeleteFunc(publisher.attempted(), func(topic string) bool { return topic != subject })); sent != 2 {
				t.Errorf("the session was sent %d copies, want one of each event", sent)
			}
			lines := slices.Collect(strings.Lines(logs.Lines("too long for published_destinations")))
			if tt.recorded {
				if len(lines) != 0 {
					t.Errorf("the log names a left-out subject in %.600q, want none at the bound", lines)
				}
				return
			}
			if want := fmt.Sprintf("event_id=%d kind=session reason=route bytes=%d copy=sent", comment, len(subject)); len(lines) != 1 || !strings.Contains(lines[0], want) {
				t.Errorf("the log names the left-out subject in %.600q, want one line with %q", lines, want)
			}
		})
	}
}

// The batch that reaches a role past model.MaxRecordedSubjectBytes logs the subject, though it backs the
// event off: the batch that publishes the event can skip the role, whose new holder has the comment
// by its own mention. Each batch that reaches the role logs it, so one such batch gives one line.
func TestTheBatchThatReachesARoleLogsTheSubjectItLeavesOut(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	const next, claimant = "session-next-holder", "session-claimant"
	role := randRole(model.MaxRecordedSubjectBytes - len(subjectnamestest.RoleTopic("")) + 1)
	roleSubject, claimantSubject := subjectnamestest.RoleTopic(role), contracts.LegacyAgentSubject(claimant)
	comment := uuid.NewString()
	seedMentionDelivery(t, database, comment, next, "sent")
	event := insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "comment.created",
		Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{"id": comment, "mentions": []any{map[string]any{"target": "session:" + next, "delivery": "steer", "session_id": next}}}})
	storetest.MarkWithRows(t, database, event.ID, model.PersonWordsEventTypesSQL, []storetest.RecipientRow{
		{Kind: "role", Addressee: role, Reason: model.RecipientReasonRoute, Place: 1},
		{Kind: "session", Addressee: claimant, Reason: model.RecipientReasonClaimant, Place: 2},
	})
	insertPendingMentionIntent(t, database, event, comment, next)
	if _, err := database.Pool.Exec(ctx, `update delivery_intents set state = 'sent', settled_at = now() where event_id = $1`, event.ID); err != nil {
		t.Fatalf("settle the mention of %s: %v", next, err)
	}
	logs := &logtest.Buffer{}
	publisher := &countingPublisher{failTopics: map[string]error{claimantSubject: errors.New("the stream answered that its storage is full")}}
	deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker(), Logger: slog.New(slog.NewTextHandler(logs, nil)), ControllerDeliveryGate: true}
	instance := holding(t, deps).instance
	scanWithRoleHeldBy := func(holder string) {
		t.Helper()
		deps.RoleClaims, deps.Sessions = liveClaim(holder), liveClaim(holder)
		if _, err := scanBatch(ctx, deps, unfenced{}, instance); err != nil {
			t.Fatalf("scan the batch with the role held by %s: %v", holder, err)
		}
	}

	scanWithRoleHeldBy("session-first-holder")
	if row := readEventRow(t, database, event.ID); row.publishedAt != nil || row.attempts != 1 || !slices.Contains(publisher.attempted(), roleSubject) {
		t.Fatalf("after the first batch the comment has published_at %v and %d attempts, want it backed off once, having reached the role",
			row.publishedAt, row.attempts)
	}
	publisher.mu.Lock()
	publisher.failTopics = nil
	publisher.mu.Unlock()
	dueNow(t, database, event.ID)
	scanWithRoleHeldBy(next)

	row := readEventRow(t, database, event.ID)
	if row.publishedAt == nil || !slices.Contains(row.destinations, claimantSubject) {
		t.Fatalf("after the second batch the comment has published_at %v, want it published, having reached %s", row.publishedAt, claimant)
	}
	if slices.Contains(row.destinations, roleSubject) {
		t.Errorf("the comment records the role's subject of %d bytes among its destinations, want it left out", len(roleSubject))
	}
	if reached := len(slices.DeleteFunc(publisher.attempted(), func(topic string) bool { return topic != roleSubject })); reached != 1 {
		t.Fatalf("the role was sent the comment %d times, want the first batch's copy alone", reached)
	}
	lines := slices.Collect(strings.Lines(logs.Lines(fmt.Sprintf("bytes=%d", len(roleSubject)))))
	if len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf("event_id=%d ", event.ID)) || !strings.Contains(lines[0], "copy=sent") {
		t.Errorf("the log names the left-out subject in %.600q, want one line with the event, the subject's length and its copy sent", lines)
	}
}

func TestTheLogSaysThatALeftOutRoleNobodyClaimsGotNoCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	role := randRole(model.MaxRecordedSubjectBytes - len(subjectnamestest.RoleTopic("")) + 1)
	roleSubject := subjectnamestest.RoleTopic(role)
	seedIssue(t, database, "T-1", new("role:"+role))
	event := insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "message.created",
		Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{"id": "message-1", "issue_key": "T-1", "body": "Next"}})
	logs := &logtest.Buffer{}
	publisher := &countingPublisher{}
	deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker(), RoleClaims: unclaimedRoles, Sessions: unclaimedRoles,
		Logger: slog.New(slog.NewTextHandler(logs, nil))}
	if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan the batch: %v", err)
	}

	if row := readEventRow(t, database, event.ID); row.publishedAt == nil || slices.Contains(row.destinations, roleSubject) {
		t.Fatalf("the message has published_at %v and records the role's subject: %t, want it published without that subject",
			row.publishedAt, slices.Contains(row.destinations, roleSubject))
	}
	if slices.Contains(publisher.attempted(), roleSubject) {
		t.Fatal("the role that nobody claims was sent a copy")
	}
	lines := slices.Collect(strings.Lines(logs.Lines("too long for published_destinations")))
	if want := `copy="not sent: the role has no claim"`; len(lines) != 1 || !strings.Contains(lines[0], want) {
		t.Errorf("the log names the left-out subject in %.600q, want one line with %s", lines, want)
	}
}

// The row of a role past model.MaxRecordedSubjectBytes is all that the event's record holds of the role's
// copy, so a batch that lost the hold writes it though it records nothing else of the event: the next
// holder's batch reads the route as it stands then and writes the row of its addressee alone.
func TestALostHoldKeepsTheRowOfARoleItsRecordLeavesOut(t *testing.T) {
=======
// A batch that lost the hold still records the copy that the role got by a single send, its row and its
// subject, and counts no attempt. The next holder's batch reads the route as it stands then and adds the
// row of its addressee alone.
func TestALostHoldKeepsTheRowAndSubjectOfARoleItReached(t *testing.T) {
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const movedTo = "session-the-route-moved-to"
	role := randRole(3000)
	roleSubject := subjectnamestest.RoleTopic(role)
	owners := []string{
		contracts.DispatchIssueSubject("TT", "T-1", "message.created"),
	}
	seedIssue(t, database, "T-1", new("role:"+role))
	event := insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "message.created",
		Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{"id": "message-1", "issue_key": "T-1", "body": "Next"}})
	publisher := &countingPublisher{failTopics: map[string]error{}}
	for _, subject := range owners {
		publisher.failTopics[subject] = errors.New("the stream answered that its storage is full")
	}
	deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker(), RoleClaims: liveClaim("session-holder"), Sessions: liveClaim("session-holder"), ControllerDeliveryGate: true}
	lost, next := holding(t, deps).instance, uuid.New()
	publisher.published = func(topic string) {
		if topic != roleSubject {
			return
		}
		if err := writePublisherHold(ctx, database, next); err != nil {
			t.Errorf("give the hold to the next holder once the role has its copy: %v", err)
		}
	}
	if _, err := scanBatch(ctx, deps, unfenced{}, lost); err != nil {
		t.Fatalf("scan the batch that loses the hold: %v", err)
	}
	if row := readEventRow(t, database, event.ID); row.publishedAt != nil || row.attempts != 0 || !slices.Equal(row.destinations, []string{roleSubject}) {
		t.Fatalf("after the lost hold the message has published_at %v, %d attempts and %d destinations, want it open and uncounted, with the role's subject alone",
			row.publishedAt, row.attempts, len(row.destinations))
	}
	requireRows(t, database, event.ID, "after the lost hold the message", routeRow(role))

	if _, err := database.Pool.Exec(ctx, `update issues set route = $1 where key = 'T-1'`, "session:"+movedTo); err != nil {
		t.Fatalf("move the route to %s: %v", movedTo, err)
	}
	publisher.mu.Lock()
	publisher.failTopics = nil
	publisher.mu.Unlock()
	if _, err := scanBatch(ctx, deps, unfenced{}, next); err != nil {
		t.Fatalf("scan the next holder's batch: %v", err)
	}
	row := readEventRow(t, database, event.ID)
	want := slices.Concat([]string{roleSubject}, owners, []string{contracts.LegacyAgentSubject(movedTo)})
	if row.publishedAt == nil || !slices.Equal(row.destinations, want) {
		t.Fatalf("after the next holder's batch the message has published_at %v and the destinations %v, want it published to %v", row.publishedAt, row.destinations, want)
	}
	moved := routeRow(role)
	moved.Kind, moved.Addressee = "session", movedTo
	requireRows(t, database, event.ID, "after the next holder's batch the message", routeRow(role), moved)
}

func TestABatchThatLosesItsTakeRecordsNoNewLegacySessionRecipients(t *testing.T) {
	t.Parallel()
	for _, marked := range []bool{false, true} {
		t.Run(fmt.Sprintf("marked=%t", marked), func(t *testing.T) {
			t.Parallel()
			scene := newLaneScene(t)
			scene.routeToReader(t)
			written := make([]model.Event, 5)
			comments := make([]string, len(written))
			ids := make([]int64, len(written))
			for index := range written {
				comments[index] = uuid.NewString()
				written[index] = insertUnmarkedEvent(t, scene.database, model.Event{
					IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
					Payload: map[string]any{"id": comments[index], "body": "copied"},
				})
				ids[index] = written[index].ID
				if marked {
					storetest.MarkWithRows(t, scene.database, written[index].ID, model.PersonWordsEventTypesSQL,
						[]storetest.RecipientRow{{Kind: "session", Addressee: laneReader, Reason: "route", Place: 1}})
				}
			}
			snapshot := func() string {
				t.Helper()
				var rows string
				if err := scene.database.Pool.QueryRow(t.Context(), `
					select coalesce(jsonb_agg(to_jsonb(r) order by event_id, place), '[]'::jsonb)::text
					from event_recipients r where event_id = any($1::bigint[]) and at_commit
				`, ids).Scan(&rows); err != nil {
					t.Fatalf("read the committed recipient snapshot: %v", err)
				}
				return rows
			}
			before := snapshot()
			last := scene.proxy.Withhold(laneReaderSubject(), laneEventKey(written[4]))
			defer last.Drop()
			run := scene.scanToTheCopies(t, laneReads(), written, func() {})
			testwait.Receive(t, "the session batch's commit held at the proxy", last.Held())
			pings := scene.proxy.Withhold("", "")
			defer pings.Drop()
			lapseHold(t, scene.database, scene.outbox.instance)
			last.Release()
			pings.Release()
			testwait.Receive(t, "the pass whose take expired", run.done)
			calls, _ := scene.publisher.snapshot()
			if !run.end.fenced || len(calls) != 2 || len(calls[1].items) != 4 || calls[1].outcome.Stored != 4 {
				t.Fatalf("the pass ended %+v with batches %+v, want it fenced after four covered session copies", run.end, calls)
			}
			for _, item := range calls[1].items {
				if item.Topic != laneReaderSubject() {
					t.Fatalf("the session batch contains %s, want %s", item.Topic, laneReaderSubject())
				}
			}
			rows := storetest.ReadRecipientRows(t, scene.database, ids)
			for index, event := range written {
				want := []storetest.RecipientRow{}
				if marked {
					want = append(want, storetest.RecipientRow{
						Kind: "session", Addressee: laneReader, Reason: "route", Place: 1, PersonWords: true, AtCommit: true,
					})
				} else if index == 0 {
					want = append(want, storetest.RecipientRow{
						Kind: "session", Addressee: laneReader, Reason: "route", Place: 2, PersonWords: true,
					})
				}
				if !slices.Equal(rows[event.ID], want) {
					t.Errorf("event %d after take loss has recipient rows %+v, want %+v", event.ID, rows[event.ID], want)
				}
				row := readEventRow(t, scene.database, event.ID)
				wantDestinations := []string{}
				if index == 0 {
					wantDestinations = append(wantDestinations, laneReaderSubject())
				}
				if row.publishedAt != nil || row.attempts != 0 || row.nextAttempt != nil || !slices.Equal(row.destinations, wantDestinations) {
					t.Errorf("event %d after take loss is %+v, want it unpublished and unscheduled with destinations %v", event.ID, row, wantDestinations)
				}
				deliveries := history(t, scene.database, graphstore.KindComment, comments[index], graphstore.TupleDeliveredTo)
				if want := map[bool]int{true: 1, false: 0}[index == 0]; len(deliveries) != want {
					t.Errorf("event %d after take loss has deliveries %+v, want %d", event.ID, deliveries, want)
				}
			}
			if got := snapshot(); got != before {
				t.Fatalf("take loss changed the committed recipient snapshot from %s to %s", before, got)
			}

			next := New(scene.outbox.deps)
			hold := takeHold(t, next)
			if end := next.readPriorSends(t.Context()); end != "" {
				t.Fatalf("read the events before the next take: %q", end)
			}
			since := scene.mark()
			if end := next.scan(t.Context(), hold); end != (scanEnd{}) {
				t.Fatalf("the next holder's scan ended %+v", end)
			}
			calls, singles := scene.publisher.snapshot()
			if len(calls) != since.calls {
				t.Fatalf("the next holder made %d fast batches, want none", len(calls)-since.calls)
			}
			rows = storetest.ReadRecipientRows(t, scene.database, ids)
			for index, event := range written {
				want := storetest.RecipientRow{
					Kind: "session", Addressee: laneReader, Reason: "route", Place: 2, PersonWords: true,
				}
				if marked {
					want.Place, want.AtCommit = 1, true
				}
				if !slices.Equal(rows[event.ID], []storetest.RecipientRow{want}) {
					t.Errorf("recovered event %d has recipient rows %+v, want %+v", event.ID, rows[event.ID], want)
				}
				destinations := append(laneSubjectsOf("comment.created"), laneReaderSubject())
				row := readEventRow(t, scene.database, event.ID)
				if row.publishedAt == nil || row.attempts != 0 || len(row.destinations) != len(destinations) {
					t.Errorf("recovered event %d is %+v, want it published once to %v", event.ID, row, destinations)
				}
				for _, subject := range destinations {
					if !slices.Contains(row.destinations, subject) {
						t.Errorf("recovered event %d has no recorded destination %s", event.ID, subject)
					}
					if index == 0 && subject == laneReaderSubject() {
						continue
					}
					if !slices.ContainsFunc(singles[since.singles:], func(item contracts.Envelope) bool {
						return item.SourceEventID == fmt.Sprint(event.ID) && item.Topic == subject
					}) {
						t.Errorf("the next holder did not send event %d alone to %s", event.ID, subject)
					}
				}
				deliveries := history(t, scene.database, graphstore.KindComment, comments[index], graphstore.TupleDeliveredTo)
				if len(deliveries) != 1 || deliveries[0].ToKind != graphstore.KindSession || deliveries[0].ToID != laneReader || deliveries[0].SourceEvent != event.ID {
					t.Errorf("recovered event %d has deliveries %+v, want one to %s", event.ID, deliveries, laneReader)
				}
			}
			if got := snapshot(); got != before {
				t.Fatalf("recovery changed the committed recipient snapshot from %s to %s", before, got)
			}
			scene.assertStoredOn(t, written, append(laneSubjectsOf("comment.created"), laneReaderSubject())...)
		})
	}
}

func routeRow(role string) storetest.RecipientRow {
	const placeAfterTheOwnersTopic = 2
	return storetest.RecipientRow{Kind: "role", Addressee: role, Reason: "route", Place: placeAfterTheOwnersTopic}
}

func requireRows(t *testing.T, database *store.Store, event int64, what string, want ...storetest.RecipientRow) {
	t.Helper()
	var got []storetest.RecipientRow
	for _, row := range storetest.ReadRecipientRows(t, database, []int64{event})[event] {
		got = append(got, storetest.RecipientRow{Kind: row.Kind, Addressee: row.Addressee, Reason: row.Reason, Place: row.Place})
	}
	slices.SortFunc(got, func(a, b storetest.RecipientRow) int {
		return cmp.Or(cmp.Compare(a.Place, b.Place), strings.Compare(a.Kind, b.Kind))
	})
	if slices.Equal(got, want) {
		return
	}
	brief := func(rows []storetest.RecipientRow) (said []string) {
		for _, row := range rows {
			said = append(said, fmt.Sprintf("%s %.24s of %d bytes at %d for %s", row.Kind, row.Addressee, len(row.Addressee), row.Place, row.Reason))
		}
		return said
	}
	t.Errorf("%s has the rows %q, want %q", what, brief(got), brief(want))
}

func roleForwarded(publisher *recordingPublisher, event int64) bool {
	return slices.ContainsFunc(publisher.all(), func(item contracts.Envelope) bool {
		return item.SourceEventID == fmt.Sprint(event) && strings.HasPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix)
	})
}

// A try on the lookup path records a row of each recipient it reached, and the catch-up pass one of
// each session an older outbox reached. Once a holder has settled the event, those rows stand
// beside the settled ones, and only the settled recipients that nothing reached get a copy. The
// try's own record can also come after the settling, from a holder that lost the hold as it sent.
func TestAnEventSettledAroundAPartialTrySendsOnlyToWhomNothingReached(t *testing.T) {
	t.Parallel()
	for _, settledBeforeTheRecord := range []bool{false, true} {
		t.Run(fmt.Sprintf("settled before the try's record=%t", settledBeforeTheRecord), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := storetest.Open(t)
			const reached, claimant, movedTo, caughtUp = "session-reached", "session-claimant", "session-moved-to", "session-caught-up"
			seedIssue(t, database, "T-1", new("session:"+reached))
			claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: claimant})
			event := insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "comment.created",
				Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{"id": uuid.NewString()}})
			settle := func() {
				if _, err := database.Pool.Exec(ctx, `update issues set route = $1 where key = 'T-1'`, "session:"+movedTo); err != nil {
					t.Errorf("move the route: %v", err)
				}
				if err := storetest.SettleRowsIn(ctx, database.Pool, event.ID, model.PersonWordsEventTypesSQL, []storetest.RecipientRow{
					{Kind: model.RecipientKindSession, Addressee: movedTo, Reason: model.RecipientReasonRoute, Place: 1},
					{Kind: model.RecipientKindSession, Addressee: claimant, Reason: model.RecipientReasonClaimant, Place: 2},
				}); err != nil {
					t.Error(err)
				}
			}

			first := &countingPublisher{failTopics: map[string]error{contracts.LegacyAgentSubject(claimant): errors.New("publisher unavailable")}}
			if settledBeforeTheRecord {
				first.published = func(topic string) {
					if topic == contracts.LegacyAgentSubject(reached) {
						settle()
					}
				}
			}
			deps := Deps{Store: database, Publisher: first, Broker: events.NewBroker(), ControllerDeliveryGate: true}
			holder := holding(t, deps).instance
			if _, err := scanBatch(ctx, deps, unfenced{}, holder); err != nil {
				t.Fatalf("scan the event on the lookup path: %v", err)
			}
			if !settledBeforeTheRecord {
				settle()
			}
			recorded := map[string]storetest.RecipientRow{}
			for _, row := range storetest.ReadRecipientRows(t, database, []int64{event.ID})[event.ID] {
				recorded[row.Addressee] = row
			}
			if row, ok := recorded[reached]; len(recorded) != 3 || !ok || row.Reason != model.RecipientReasonRoute || row.AtCommit {
				t.Fatalf("control: the event has the rows %+v, want the two settled ones and the row of the try's reached route", recorded)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at, follows_thread)
				select id, 'session', $2, 'published', 3, true, false, created_at, false from events where id = $1
			`, event.ID, caughtUp); err != nil {
				t.Fatalf("write the catch-up pass's row: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `update event_delivery_state set next_attempt_at = null where id = $1`, event.ID); err != nil {
				t.Fatalf("make the event due: %v", err)
			}

			second := &countingPublisher{}
			deps.Publisher = second
			if _, err := scanBatch(ctx, deps, unfenced{}, holder); err != nil {
				t.Fatalf("scan the settled event: %v", err)
			}
			var sessions []string
			for _, topic := range second.attempted() {
				if session, ok := subjectnames.AgentSession(topic); ok {
					sessions = append(sessions, session)
				}
			}
			slices.Sort(sessions)
			if want := []string{claimant, movedTo}; !slices.Equal(sessions, want) {
				t.Errorf("the settled event goes to the sessions %v, want %v", sessions, want)
			}
		})
	}
}

// A holder can lose the hold between a send and its record, and the next one can settle the event
// meanwhile. The late record then says what it reached and leaves the event to the settled rows,
// also when the settling commits while the record waits for the event's row.
func TestALateRecordLeavesAnEventSettledSinceItsReadOpen(t *testing.T) {
	t.Parallel()
	for _, recordWaits := range []bool{false, true} {
		t.Run(fmt.Sprintf("the record waits for the settling=%t", recordWaits), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			const reached, settled = "session-reached", "session-settled"
			seedIssue(t, database, "T-1", new("session:"+reached))
			event := insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "comment.created",
				Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{"id": uuid.NewString()}})
			successor := uuid.New()
			settling, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the settling: %v", err)
			}
			defer func() { _ = settling.Rollback(ctx) }()
			commit := func() {
				if err := settling.Commit(ctx); err != nil {
					t.Errorf("commit the settling: %v", err)
				}
			}

			former := &countingPublisher{published: func(topic string) {
				if topic != contracts.LegacyAgentSubject(reached) {
					return
				}
				if err := writePublisherHold(ctx, database, successor); err != nil {
					t.Errorf("pass the hold to the successor: %v", err)
				}
				if err := storetest.SettleRowsIn(ctx, settling, event.ID, model.PersonWordsEventTypesSQL, []storetest.RecipientRow{
					{Kind: model.RecipientKindSession, Addressee: settled, Reason: model.RecipientReasonRoute, Place: 1},
				}); err != nil {
					t.Error(err)
				}
				if !recordWaits {
					commit()
				}
			}}
			deps := Deps{Store: database, Publisher: former, Broker: events.NewBroker(), prior: &priorSends{unmarked: map[int64]struct{}{}}, ControllerDeliveryGate: true}
			holder := holding(t, deps).instance
			scanned := make(chan error, 1)
			go func() {
				_, err := scanBatch(ctx, deps, unfenced{}, holder)
				scanned <- err
			}()
			if recordWaits {
				testwait.Until(t, "the late record to wait for the event's row", func() (bool, bool) {
					var waits bool
					if err := database.Pool.QueryRow(ctx, `
						select exists (select from pg_stat_activity where datname = current_database() and `+lockwaittest.Waiting+`)
					`).Scan(&waits); err != nil {
						t.Fatalf("read whether the record waits: %v", err)
					}
					return waits, waits
				})
				commit()
			}
			if err := testwait.Receive(t, "the former holder's batch", scanned); err != nil {
				t.Fatalf("scan as the holder that loses the hold: %v", err)
			}
			var open bool
			var published []string
			if err := database.Pool.QueryRow(ctx, `select published_at is null, published_destinations from event_delivery where id = $1`,
				event.ID).Scan(&open, &published); err != nil {
				t.Fatalf("read the event after the late record: %v", err)
			}
			if !open || !slices.Contains(published, contracts.LegacyAgentSubject(reached)) {
				t.Fatalf("after the late record the event is open=%t with the destinations %v, want it open with %s among them", open, published, reached)
			}
			if !deps.prior.mayInclude(event.ID) {
				t.Error("the open event counts as recorded, so a fast batch could send again what it already sent")
			}

			next := &countingPublisher{}
			deps.Publisher = next
			if _, err := scanBatch(ctx, deps, unfenced{}, successor); err != nil {
				t.Fatalf("scan as the successor: %v", err)
			}
			if got, want := next.attempted(), []string{contracts.LegacyAgentSubject(settled)}; !slices.Equal(got, want) {
				t.Errorf("the successor sends to %v, want the settled recipient alone, %v", got, want)
			}
			if err := database.Pool.QueryRow(ctx, `select published_at is null from event_delivery where id = $1`, event.ID).Scan(&open); err != nil {
				t.Fatalf("read the event after the successor's batch: %v", err)
			}
			if open {
				t.Error("the event is open after its settled recipient got its copy, want it published")
			}
		})
	}
}

// A former holder's late record and its successor's can each end one of two events and add a send to
// the other. With event 2's row held, the successor's record waits first and the late one second, so
// locks taken in two orders end in a deadlock once the row is let go.
func TestTheRecordsOfTwoHoldersWithOppositeResultsAreBothWritten(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	var ids []int64
	for range 2 {
		ids = append(ids, insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "comment.created",
			Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{"id": uuid.NewString()}}).ID)
	}
	_, closed := publishedCounter()
	deps := Deps{Store: database, EventsPublished: closed}
	holder := holding(t, Deps{Store: database}).instance
	held, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold of event 2's row: %v", err)
	}
	defer func() { _ = held.Rollback(ctx) }()
	if _, err := held.Exec(ctx, `select from events where id = $1 for no key update`, ids[1]); err != nil {
		t.Fatalf("hold event 2's row: %v", err)
	}
	waiting := func(what string, want int) {
		testwait.Until(t, what, func() (int, bool) {
			var waits int
			if err := database.Pool.QueryRow(ctx, `
				select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.Waiting).Scan(&waits); err != nil {
				t.Fatalf("read which records wait: %v", err)
			}
			return waits, waits == want
		})
	}
	record := func(ended, open int64, holder uuid.UUID) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, _, err := recordBatch(ctx, deps, []outcome{
				{id: ended, state: published, reached: []string{fmt.Sprintf("notifications.agent.of-%d", ended)}, unmarked: true},
				{id: open, state: released, reached: []string{fmt.Sprintf("notifications.agent.beside-%d", ended)}, unmarked: true},
			}, holder, graphWrite{})
			done <- err
		}()
		return done
	}
	successor := record(ids[1], ids[0], holder)
	waiting("the successor's record to wait for event 2's row", 1)
	late := record(ids[0], ids[1], uuid.New())
	waiting("the late record to wait too", 2)
	if err := held.Rollback(ctx); err != nil {
		t.Fatalf("let go of event 2's row: %v", err)
	}
	if err := testwait.Receive(t, "the successor's record", successor); err != nil {
		t.Errorf("the successor's record: %v", err)
	}
	if err := testwait.Receive(t, "the late record", late); err != nil {
		t.Errorf("the late record: %v", err)
	}
	var ended int
	if err := database.Pool.QueryRow(ctx, `select count(*) from event_delivery where id = any($1) and published_at is not null`, ids).Scan(&ended); err != nil {
		t.Fatalf("read which events ended: %v", err)
	}
	if ended != 2 {
		t.Errorf("%d of the two events ended, want both: each record ends one", ended)
	}
}

type partialConn struct {
	net.Conn
	marker  []byte
	missing int
	thawed  <-chan struct{}
}

func (c partialConn) Write(p []byte) (int, error) {
	if !bytes.Contains(p, c.marker) {
		return c.Conn.Write(p)
	}
	sent, err := c.Conn.Write(p[:len(p)-c.missing])
	if err != nil {
		return sent, err
	}
	<-c.thawed
	return sent, net.ErrClosed
}

// A process can freeze, or its machine can be lost, once a part of its record is on its way: within
// the statement that writes, or before the message that ends the transaction. Its connection then
// carries nothing more and does not close, so the database must let go of the batch's events by
// itself for a successor to record them.
func TestARecordThatArrivesInPartLetsGoOfItsEvents(t *testing.T) {
	t.Parallel()
	const syncMessageBytes = 5
	for _, part := range []struct {
		name    string
		missing int
	}{
		{"cut within the statement that writes", 64},
		{"cut before the end of its transaction", syncMessageBytes},
	} {
		t.Run(part.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			event := insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "comment.created",
				Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{"id": uuid.NewString()}})
			const reached = "notifications.agent.session-of-the-frozen-process"
			thawed := make(chan struct{})
			frozen := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.MinConns, config.MinIdleConns = 0, 0
				dial := config.ConnConfig.DialFunc
				config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
					conn, err := dial(ctx, network, address)
					if err != nil {
						return nil, err
					}
					return partialConn{Conn: conn, marker: []byte(reached), missing: part.missing, thawed: thawed}, nil
				}
			})
			_, closed := publishedCounter()
			record := func(ctx context.Context, on *store.Store) error {
				_, _, err := recordBatch(ctx, Deps{Store: on, EventsPublished: closed},
					[]outcome{{id: event.ID, state: published, reached: []string{reached}, unmarked: true}}, uuid.New(), graphWrite{})
				return err
			}
			ended := make(chan error, 1)
			t.Cleanup(func() {
				close(thawed)
				if err := testwait.Receive(t, "the frozen process's record", ended); err == nil {
					t.Error("the frozen process's record answered no error, though its request never arrived whole")
				}
			})
			go func() {
				bounded, cancel := context.WithTimeout(ctx, recordTimeout)
				defer cancel()
				ended <- record(bounded, frozen)
			}()
			locked := func(what string, want bool) {
				testwait.Until(t, what, func() (bool, bool) {
					var free int
					if err := database.Pool.QueryRow(ctx, `
						with free as (select id from events where id = $1 for no key update skip locked)
						select count(*) from free`, event.ID).Scan(&free); err != nil {
						t.Fatalf("read whether the event is locked: %v", err)
					}
					return free == 0, free == 0 == want
				})
			}
			locked("the part of the record that arrived to lock its event", true)
			locked("the database to let go of the event", false)
			if err := record(ctx, database); err != nil {
				t.Fatalf("the successor's record: %v", err)
			}
			if row := readEventRow(t, database, event.ID); row.publishedAt == nil {
				t.Error("the successor's record did not end the event")
			}
		})
	}
}
