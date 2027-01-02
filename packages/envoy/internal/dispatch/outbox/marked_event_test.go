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
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func TestAnEventGoesToItsRecordedRecipientsWhateverItsRoutingIsNow(t *testing.T) {
	t.Parallel()
	for name, unreadable := range map[string]bool{"a payload that decodes": false, "a payload that does not decode": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireRecordedRecipients(t, unreadable)
		})
	}
}

func requireRecordedRecipients(t *testing.T, unreadable bool) {
	t.Helper()
	ctx := t.Context()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	recorded := map[int64][]storetest.RecipientRow{}
	var ids []int64
	for _, eventType := range listedTypes() {
		event := insertUnmarkedEvent(t, database, model.Event{
			IssueKey: new("T-1"), Type: eventType, Actor: alice, Payload: declaredVariants(t, eventType)[0].payload,
		})
		rows := listedRowsOf(eventType)
		storetest.MarkWithRows(t, database, event.ID, model.PersonWordsEventTypesSQL, rows)
		if unreadable {
			makePayloadUnreadable(t, database, event.ID)
		}
		recorded[event.ID] = rows
		ids = append(ids, event.ID)
	}
	setRoute(t, database, "session:session-new-route")
	claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "session-new-claimant"})

	deps := withHeldRoles(Deps{Store: database})
	pending, _, _, err := readBatch(ctx, deps, holding(t, deps).instance)
	if err != nil {
		t.Fatalf("read the batch: %v", err)
	}
	if len(pending) != len(ids) {
		t.Fatalf("the batch read %d events, want the %d written ones", len(pending), len(ids))
	}
	for _, read := range pending {
		item := &batchEvent{pendingEvent: read, delivered: recordedSetOf(read.destinations)}
		if item.item, err = envelope(read.event, read.slug, read.record); err != nil {
			t.Fatalf("the envelope of event %d: %v", read.event.ID, err)
		}
		var got []string
		for _, dest := range eventDestinations(item).list {
			got = append(got, dest.subject)
		}
		want := slices.Clone(ownerSubjects(read.event, item.item))
		for _, row := range recorded[read.event.ID] {
			want = append(want, recipientSubject(row))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s event %d goes to %v, want its owner subjects and then its rows, %v",
				read.event.Type, read.event.ID, got, want)
		}
	}

	if unreadable {
		return
	}
	answers, err := SelectWriteDestinations(ctx, t.Context, deps, ids)
	if err != nil {
		t.Fatalf("the write's recipients answer of the events: %v", err)
	}
	for _, answer := range answers {
		item, err := envelope(answer.Event, "", nil)
		if err != nil {
			t.Fatalf("the envelope of event %d: %v", answer.Event.ID, err)
		}
		if want := ownerSubjects(answer.Event, item); !slices.Equal(answer.Subjects, want) {
			t.Errorf("the answer for %s event %d names the subjects %v, want %v", answer.Event.Type, answer.Event.ID, answer.Subjects, want)
		}
		var got, want []recipientKey
		for _, recipient := range answer.Items {
			got = append(got, recipientKey{recipient.Kind, recipient.ID})
		}
		for _, row := range recorded[answer.Event.ID] {
			want = append(want, recipientKey{row.Kind, row.Addressee})
		}
		if !slices.Equal(got, want) {
			t.Errorf("the answer for %s event %d names %v, want its rows, %v", answer.Event.Type, answer.Event.ID, got, want)
		}
	}
}

// A later build can write a payload that this build does not decode, of a type that it does not declare or in another form, and record
// the event's recipients at the commit. This build sends the event to them, and not to the route that its issue has by now.
func TestAnUndecodedEventReachesItsRecordedRecipients(t *testing.T) {
	t.Parallel()
	const recorded = "session-recorded"
	for name, written := range map[string]struct{ kind, payload string }{
		"an undeclared type":                       {"future.event", `{"future":"kept"}`},
		"a declared type in a form it cannot read": {"issue.updated", `{"title":7}`},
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
			storetest.MarkWithRows(t, database, event, model.PersonWordsEventTypesSQL, []storetest.RecipientRow{
				{Kind: model.RecipientKindSession, Addressee: recorded, Reason: model.RecipientReasonRoute, Place: 1},
			})
			setRoute(t, database, "session:session-present-route")

			deps := Deps{Store: database, Publisher: &recordingPublisher{}, Broker: events.NewBroker()}
			if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
				t.Fatalf("scan the batch: %v", err)
			}
			want := []string{
				contracts.DispatchIssueSubject("TT", "T-1", written.kind),
				contracts.LegacyAgentSubject(recorded),
			}
			if row := readEventRow(t, database, event); row.publishedAt == nil || !slices.Equal(row.destinations, want) {
				t.Errorf("the %s has published_at %v and reached %v, want it published to %v", written.kind, row.publishedAt, row.destinations, want)
			}
			answers, err := SelectWriteDestinations(t.Context(), t.Context, deps, []int64{event})
			if err != nil {
				t.Errorf("the write's answer for the %s: %v", written.kind, err)
			}
			named := []model.WriteRecipient{{Kind: model.RecipientKindSession, ID: recorded, State: "routed"}}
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

func listedRowsOf(eventType string) []storetest.RecipientRow {
	var rows []storetest.RecipientRow
	for _, entry := range recipientstest.Rows {
		if entry.Route == "" || entry.Type != eventType {
			continue
		}
		place := int64(len(rows) + 1)
		row := storetest.RecipientRow{Kind: "session", Addressee: "session-recorded-" + strconv.FormatInt(place, 10), Reason: entry.Reason, Place: place}
		if entry.Case == "route role" || entry.Reason == model.RecipientReasonController {
			row.Kind, row.Addressee = "role", "recorded-role"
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

func TestAnEventWhosePayloadDoesNotDecodeGoesToItsRecordedRecipients(t *testing.T) {
	t.Parallel()
	event := model.Event{ID: 42, Type: "issue.updated", IssueKey: new("TEST-1"), Project: "TEST", Notify: true,
		Payload: model.UndecodedEventPayload(`{"title":7,"future":1e400}`)}
	item, err := envelope(event, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	selected := eventDestinations(&batchEvent{item: item, pendingEvent: pendingEvent{
		event: event,
		recipients: []eventRecipient{
			{Kind: model.RecipientKindRole, Addressee: "reviewer", Reason: model.RecipientReasonRoute},
			{Kind: model.RecipientKindSession, Addressee: "planner", Reason: model.RecipientReasonClaimant},
		},
	}})
	var got []string
	for _, dest := range selected.list {
		got = append(got, dest.subject)
	}
	want := append(ownerSubjects(event, item), subjectnamestest.RoleTopic("reviewer"), contracts.LegacyAgentSubject("planner"))
	if !slices.Equal(got, want) {
		t.Fatalf("destinations = %q, want the owner's subjects and the recorded recipients %q", got, want)
	}
}

func TestARetryRepeatsNoCopyToALongSubject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const author = "session-author"
	role := randRole(3000 - len(subjectnamestest.RoleTopic("")))
	roleSubject := subjectnamestest.RoleTopic(role)
	seedIssue(t, database, "T-1", new("role:"+role))
	alice := model.Actor{Kind: "user", ID: "alice"}
	root := seedThreadComment(t, database, "T-1", "", model.Actor{Kind: "session", ID: author}, nil)
	reply := seedThreadComment(t, database, "T-1", "", alice, &root)
	event := writeEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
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
	if !slices.Contains(row.destinations, roleSubject) {
		t.Errorf("the comment does not record the role's subject of %d bytes", len(roleSubject))
	}
	copies := slices.DeleteFunc(publisher.all(), func(item contracts.Envelope) bool { return item.Topic != roleSubject })
	if len(copies) != 1 {
		t.Errorf("the role was sent the comment %d times, want once", len(copies))
	}
}

// A batch that lost the hold still records the copy that the role got by a single send, with its subject, and
// counts no attempt, so the next holder's batch sends the role nothing.
func TestALostHoldKeepsTheRowAndSubjectOfARoleItReached(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	role := randRole(3000)
	roleSubject, owner := subjectnamestest.RoleTopic(role), contracts.DispatchIssueSubject("TT", "T-1", "message.created")
	seedIssue(t, database, "T-1", new("role:"+role))
	event := writeEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "message.created",
		Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{"id": "message-1", "issue_key": "T-1", "body": "Next"}})
	publisher := &countingPublisher{failTopics: map[string]error{owner: errors.New("the stream answered that its storage is full")}}
	deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker(), RoleClaims: liveClaim("session-holder"), Sessions: liveClaim("session-holder")}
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

	publisher.mu.Lock()
	publisher.failTopics = nil
	publisher.mu.Unlock()
	if _, err := scanBatch(ctx, deps, unfenced{}, next); err != nil {
		t.Fatalf("scan the next holder's batch: %v", err)
	}
	if row := readEventRow(t, database, event.ID); row.publishedAt == nil || !slices.Equal(row.destinations, []string{roleSubject, owner}) {
		t.Fatalf("after the next holder's batch the message has published_at %v and the destinations %v, want it published to the role and then its topic", row.publishedAt, row.destinations)
	}
	if sent := len(slices.DeleteFunc(publisher.attempted(), func(topic string) bool { return topic != roleSubject })); sent != 1 {
		t.Errorf("the role was sent the message %d times, want once", sent)
	}
}

func TestAnEventWhoseWriteRecordedNoRecipientsIsNamedOnceItIsPublished(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const routed = "session-route"
	seedIssue(t, database, "T-1", new("session:"+routed))
	message := func(id string) model.Event {
		return model.Event{IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: map[string]any{"id": id, "issue_key": "T-1", "body": "Next"}}
	}
	unrecorded := insertUnmarkedEvent(t, database, message("message-1")).ID
	recorded := writeEvent(t, database, message("message-2")).ID
	logs := &logtest.Buffer{}
	publisher := &recordingPublisher{}
	deps := Deps{Store: database, Publisher: publisher, Broker: events.NewBroker(), Logger: slog.New(slog.NewTextHandler(logs, nil))}
	if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan the batch: %v", err)
	}

	for _, id := range []int64{unrecorded, recorded} {
		if row := readEventRow(t, database, id); row.publishedAt == nil {
			t.Fatalf("the batch did not publish event %d: %+v", id, row)
		}
	}
	var told []string
	for _, item := range publisher.all() {
		if item.Topic == contracts.LegacyAgentSubject(routed) {
			told = append(told, item.SourceEventID)
		}
	}
	if want := []string{strconv.FormatInt(recorded, 10)}; !slices.Equal(told, want) {
		t.Errorf("the route's session got the events %v, want %v alone", told, want)
	}
	lines := slices.Collect(strings.Lines(logs.Lines("recorded no recipients")))
	if len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf("event_id=%d\n", unrecorded)) {
		t.Errorf("the log holds the lines %q, want one that names event %d", lines, unrecorded)
	}
}

func TestABatchThatLosesItsTakeLeavesTheRecordedRecipientsToTheNext(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	scene.routeToReader(t)
	written := make([]model.Event, 5)
	comments := make([]string, len(written))
	ids := make([]int64, len(written))
	for index := range written {
		comments[index] = uuid.NewString()
		written[index] = writeEvent(t, scene.database, model.Event{
			IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: map[string]any{"id": comments[index], "body": "copied"},
		})
		ids[index] = written[index].ID
	}
	snapshot := func() string {
		t.Helper()
		var rows string
		if err := scene.database.Pool.QueryRow(t.Context(), `
			select coalesce(jsonb_agg(to_jsonb(r) order by event_id, place), '[]'::jsonb)::text
			from event_recipients r where event_id = any($1::bigint[])
		`, ids).Scan(&rows); err != nil {
			t.Fatalf("read the recipient snapshot: %v", err)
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
	for index, event := range written {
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
		t.Fatalf("take loss changed the recorded recipients from %s to %s", before, got)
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
	for index, event := range written {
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
		t.Fatalf("recovery changed the recorded recipients from %s to %s", before, got)
	}
	scene.assertStoredOn(t, written, append(laneSubjectsOf("comment.created"), laneReaderSubject())...)
}

func routeRow(role string) storetest.RecipientRow {
	return storetest.RecipientRow{Kind: "role", Addressee: role, Reason: "route", Place: 1}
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

// A try on the lookup path records a row of each recipient it reached, and an older release left a
// row of each session that an older outbox had reached. Once a holder has settled the event, those rows stand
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
			deps := Deps{Store: database, Publisher: first, Broker: events.NewBroker()}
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
				t.Fatalf("write the row that an older release left: %v", err)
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
			deps := Deps{Store: database, Publisher: former, Broker: events.NewBroker(), prior: &priorSends{unmarked: map[int64]struct{}{}}}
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
		ids = append(ids, writeEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "comment.created",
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
	if _, err := held.Exec(ctx, `select from event_delivery_state where id = $1 for no key update`, ids[1]); err != nil {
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
				{id: ended, state: published, reached: []string{fmt.Sprintf("notifications.agent.of-%d", ended)}},
				{id: open, state: released, reached: []string{fmt.Sprintf("notifications.agent.beside-%d", ended)}},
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

// A process can freeze, or its machine can be lost, before the message that ends its record's
// transaction is out. Its connection then carries nothing more and does not close, so the database
// must let go of the batch's events by itself for a successor to record them.
func TestARecordThatArrivesInPartLetsGoOfItsEvents(t *testing.T) {
	t.Parallel()
	const syncMessageBytes = 5
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	event := writeEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "comment.created",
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
			return partialConn{Conn: conn, marker: []byte(reached), missing: syncMessageBytes, thawed: thawed}, nil
		}
	})
	_, closed := publishedCounter()
	record := func(ctx context.Context, on *store.Store) error {
		_, _, err := recordBatch(ctx, Deps{Store: on, EventsPublished: closed},
			[]outcome{{id: event.ID, state: published, reached: []string{reached}}}, uuid.New(), graphWrite{})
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
				with free as (select id from event_delivery_state where id = $1 for no key update skip locked)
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
}
