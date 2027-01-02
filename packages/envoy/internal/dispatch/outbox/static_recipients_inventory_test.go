package outbox

import (
	"encoding/json"
	"fmt"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/recipients/recipientstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type typeArm struct{ eventType, arm string }

// The API's tests drive each case of recipientstest.Rows with the recipients that it must record, so
// an arm with no case there has no test of whom it tells.
func TestEveryArmAnEventTypeTakesHasItsCase(t *testing.T) {
	t.Parallel()
	broker := events.NewBroker()
	taken := map[typeArm]string{}
	for _, eventType := range contracts.DispatchEventTypes {
		for _, actor := range []struct {
			name  string
			actor model.Actor
		}{
			{"a person's", model.Actor{Kind: "user", ID: "alice"}},
			{"an agent's", model.Actor{Kind: "session", ID: "probe-actor"}},
		} {
			for _, variant := range declaredVariants(t, eventType) {
				event := model.Event{ID: 1, IssueKey: new("T-1"), Project: "TT", Type: eventType, Actor: actor.actor, Payload: variant.payload}
				event.Notify = broker.Notify(event)
				walked := fmt.Sprintf("%s %s with %s", actor.name, eventType, variant.name)
				admitted := admittedArms(t, event)
				for arm := range admitted {
					taken[typeArm{eventType, arm}] = walked
				}
				if want := event.Notify && !targetedMessage(event) && eventType != model.ControllerFeedEventType; admitted["1"] != want {
					t.Errorf("%s (notifies: %t) takes the route arm: %t, want %t", walked, event.Notify, admitted["1"], want)
				}
			}
		}
	}
	listed := map[typeArm]string{}
	for _, row := range recipientstest.Rows {
		if row.Route != "" {
			listed[typeArm{row.Type, row.Route}] = row.Case
		}
	}
	for pair, walked := range taken {
		if _, ok := listed[pair]; !ok && pair.arm != "1" {
			t.Errorf("%s takes arm %s, which recipientstest.Rows does not list for %s", walked, pair.arm, pair.eventType)
		}
	}
	for pair, name := range listed {
		if _, ok := taken[pair]; !ok {
			t.Errorf("recipientstest.Rows lists %q, arm %s, which no %s of the walk takes", name, pair.arm, pair.eventType)
		}
	}
}

type namedPayload struct {
	name    string
	payload any
}

func declaredPayload(t *testing.T, eventType string, payload any) (any, error) {
	t.Helper()
	members, ok := payload.(map[string]any)
	if !ok {
		return payload, nil
	}
	raw, err := json.Marshal(members)
	if err != nil {
		t.Fatalf("encode the members of a %s: %v", eventType, err)
	}
	stored, err := model.DecodeEventPayload(eventType, raw)
	if err != nil {
		return nil, fmt.Errorf("the members %s of a %s: %w", raw, eventType, err)
	}
	return model.DecodedEventPayload(model.Event{Type: eventType, Payload: stored}), nil
}

// declaredVariants are payloads that between them hold each key an arm reads, as far as eventType
// decodes them.
func declaredVariants(t *testing.T, eventType string) []namedPayload {
	t.Helper()
	const (
		id       = "00000000-0000-0000-0000-00000000e001"
		thread   = "00000000-0000-0000-0000-00000000e002"
		document = "00000000-0000-0000-0000-00000000e003"
		message  = "00000000-0000-0000-0000-00000000e004"
		ask      = "00000000-0000-0000-0000-00000000e005"
	)
	with := func(key string, value any) map[string]any { return map[string]any{"id": id, key: value} }
	var declared []namedPayload
	for _, variant := range []namedPayload{
		{"no key a route reads", map[string]any{"id": id}},
		{"ask_id", with("ask_id", ask)},
		{"reply_to", with("reply_to", thread)},
		{"anchor.artifact_id", with("anchor", map[string]any{"artifact_id": document})},
		{"in_reply_to", with("in_reply_to", message)},
		{"session_id", with("session_id", "probe-named-session")},
		{"check-in sessions", map[string]any{
			"check_in_id": id, "thread_id": thread, "session_id": "probe-current-session",
			"previous_session_id": "probe-previous-session", "state": "active", "change": "agent",
		}},
		{"named_targets", with("named_targets", []any{"session:probe-answer-party", "role:probe-role"})},
		{"previous_claim", with("previous_claim", map[string]any{"actor": map[string]any{"kind": "session", "id": "probe-previous-claimant"}})},
		{"artifact_id", with("artifact_id", document)},
		{"target", with("target", "session:probe-target")},
		{"quiet", with("quiet", true)},
		{"under", with("under", "dispatch://T-1")},
		{"under and asked_of", map[string]any{"id": id, "under": "dispatch://T-1", "asked_of": "bob"}},
		{"nodes a person changed", map[string]any{
			"by_person": true,
			"nodes":     []any{map[string]any{"author": map[string]any{"kind": "session", "id": "probe-node-author"}}},
		}},
	} {
		if payload, err := declaredPayload(t, eventType, variant.payload); err == nil {
			declared = append(declared, namedPayload{variant.name, payload})
		}
	}
	return declared
}

func admittedArms(t *testing.T, event model.Event) map[string]bool {
	t.Helper()
	raw, err := json.Marshal(event.Payload)
	if err != nil {
		t.Fatalf("encode the %s's payload: %v", event.Type, err)
	}
	payload, err := recipients.DecodePayload(raw)
	if err != nil {
		t.Fatalf("decode the %s's payload %s: %v", event.Type, raw, err)
	}
	bound := 0
	bind := func(any) string {
		bound++
		return "$" + strconv.Itoa(bound)
	}
	arms, err := recipients.Arms(recipients.Event{
		Type: event.Type, Notify: event.Notify, ActorKind: event.Actor.Kind, ActorID: event.Actor.ID,
		IssueKey: event.IssueKey, ArtifactID: event.ArtifactID, Payload: payload,
	}, events.StaticRecipientsRules, bind)
	if err != nil {
		t.Fatalf("the arms of the %s: %v", event.Type, err)
	}
	routes := map[string]bool{}
	for _, arm := range arms {
		routes[arm.Route] = true
	}
	return routes
}

type recipientKey struct{ kind, addressee string }

func (k recipientKey) String() string { return k.kind + " " + k.addressee }

func sortedRecipients[V any](recipients map[recipientKey]V) []recipientKey {
	return slices.SortedFunc(maps.Keys(recipients), func(a, b recipientKey) int {
		return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.addressee, b.addressee))
	})
}

func walkTheWholeSet(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	world := seedStaticWorld(t, database)
	broker := events.NewBroker()
	type written struct {
		event  model.Event
		walked string
	}
	var appended []written
	var ids []int64
	for _, w := range world {
		for _, eventType := range contracts.DispatchEventTypes {
			for _, variant := range worldPayloads(eventType, w) {
				for _, actor := range worldActors {
					walked := fmt.Sprintf("%s (%s) by %s %s on %s", eventType, variant.name, actor.Kind, actor.ID, w.key)
					event := appendWorldEvent(t, database, broker, walked, model.Event{IssueKey: new(w.key), Type: eventType, Actor: actor, Payload: variant.payload})
					appended = append(appended, written{event: event, walked: walked})
					ids = append(ids, event.ID)
				}
			}
		}
	}

	recorded := storetest.ReadRecipientRows(t, database, ids)
	storetest.ForgetRecipients(t, database, ids...)
	answers, err := SelectWriteDestinations(ctx, t.Context, withHeldRoles(Deps{Store: database}), ids)
	if err != nil {
		t.Fatalf("the lookup path's answer for the whole set's events: %v", err)
	}
	answered := make(map[int64]model.WriteEventDestinations, len(answers))
	for _, answer := range answers {
		answered[answer.Event.ID] = answer
	}
	chosen := lookupPathDestinations(t, database, ids)

	reached, said := map[staticPair]bool{}, map[bool]bool{}
	for _, item := range appended {
		rows, follows := map[recipientKey]string{}, map[recipientKey]bool{}
		var inPlace []recipientKey
		for _, row := range recorded[item.event.ID] {
			rows[recipientKey{row.Kind, row.Addressee}] = row.Reason
			follows[recipientKey{row.Kind, row.Addressee}] = row.FollowsThread
			inPlace = append(inPlace, recipientKey{row.Kind, row.Addressee})
		}
		named := map[recipientKey]bool{}
		for _, recipient := range answered[item.event.ID].Items {
			named[recipientKey{recipient.Kind, recipient.ID}] = true
		}
		for _, key := range sortedRecipients(rows) {
			if !named[key] {
				t.Errorf("%s: its write recorded the %s, which the lookup path does not name", item.walked, key)
			}
		}
		for _, key := range sortedRecipients(named) {
			if _, ok := rows[key]; !ok {
				t.Errorf("%s: the lookup path names the %s, which its write did not record", item.walked, key)
			}
		}
		admitted := admittedArms(t, item.event)
		var inList []recipientKey
		for _, dest := range chosen[item.event.ID] {
			kind, addressee, ok := staticAddressee(dest)
			if !ok {
				continue
			}
			key := recipientKey{kind, addressee}
			inList = append(inList, key)
			reason, ok := rows[key]
			if !ok {
				continue
			}
			arm, ok := armOf(dest, admitted)
			if !ok {
				t.Errorf("%s: the lookup path chose the %s by the label %q, which names no arm recipients.Arms admits", item.walked, key, dest.label)
				continue
			}
			if reason != dest.reason {
				t.Errorf("%s: its write recorded the %s for the reason %q, where the lookup path chose it by route %s for %q",
					item.walked, key, reason, arm, dest.reason)
			}
			if follows[key] != dest.followsThread {
				t.Errorf("%s: its write recorded that the %s follows the thread: %t, where the lookup path says %t",
					item.walked, key, follows[key], dest.followsThread)
			}
			said[dest.followsThread] = true
			reached[staticPair{arm, dest.reason, item.event.Type}] = true
		}
		if !slices.Equal(inPlace, inList) {
			t.Errorf("%s: its write recorded its rows in the place order %q, where the lookup path lists them %q", item.walked, inPlace, inList)
		}
	}
	listed := listedPairs()
	for _, pair := range sortedPairs(listed) {
		if !reached[pair] {
			t.Errorf("recipientstest.Rows lists %q, %s, and no event of the whole set has a row of it", listed[pair], pair)
		}
	}
	if !said[true] || !said[false] {
		t.Errorf("the whole set's rows say of follows_thread only %v, want rows that say each", said)
	}
}

func appendWorldEvent(t *testing.T, database *store.Store, broker *events.Broker, walked string, event model.Event) model.Event {
	t.Helper()
	ctx := t.Context()
	payload, err := declaredPayload(t, event.Type, event.Payload)
	if err != nil {
		t.Fatalf("%s: %v", walked, err)
	}
	event.Payload = payload
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the append of %s: %v", walked, err)
	}
	defer tx.Rollback(context.Background())
	var appended model.Event
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		return broker.QueueAppend(batch, event, func(written model.Event) { appended = written })
	}); err != nil {
		t.Fatalf("append %s: %v", walked, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", walked, err)
	}
	return appended
}

func lookupPathDestinations(t *testing.T, database *store.Store, ids []int64) map[int64][]destination {
	t.Helper()
	items := readLookupPathEvents(t, database, ids)
	want := newWanted()
	for _, item := range items {
		_, _ = eventDestinations(item, want)
	}
	found, err := loadLookups(t.Context(), database.Pool, nil, want)
	if err != nil {
		t.Fatalf("read the lookups of %d events: %v", len(items), err)
	}
	chosen := make(map[int64][]destination, len(items))
	for _, item := range items {
		selected, err := eventDestinations(item, found)
		if err != nil {
			t.Errorf("select the destinations of %s event %d: %v", item.event.Type, item.event.ID, err)
		}
		chosen[item.event.ID] = selected.list
	}
	return chosen
}

func requireRecordedAsLookedUp(t *testing.T, database *store.Store, event model.Event, want []string) {
	t.Helper()
	event = appendWorldEvent(t, database, events.NewBroker(), "the case's "+event.Type, event)
	ids := []int64{event.ID}
	type choice struct {
		recipient recipientKey
		reason    string
	}
	var recorded, chosen []choice
	for _, row := range storetest.ReadRecipientRows(t, database, ids)[event.ID] {
		recorded = append(recorded, choice{recipientKey{row.Kind, row.Addressee}, row.Reason})
	}
	storetest.ForgetRecipients(t, database, ids...)
	for _, dest := range lookupPathDestinations(t, database, ids)[event.ID] {
		if kind, addressee, ok := staticAddressee(dest); ok {
			chosen = append(chosen, choice{recipientKey{kind, addressee}, dest.reason})
		}
	}
	if !slices.Equal(recorded, chosen) {
		t.Errorf("the write of the %s recorded %v, where the lookup path chooses %v", event.Type, recorded, chosen)
	}
	for _, topic := range want {
		session, ok := strings.CutPrefix(topic, contracts.AgentTopicPrefix)
		if ok && !slices.ContainsFunc(recorded, func(c choice) bool { return c.recipient == recipientKey{model.RecipientKindSession, session} }) {
			t.Errorf("the write of the %s recorded %v, without the session %s", event.Type, recorded, session)
		}
	}
}

// Ignore stored recipient marks so the comparison exercises lookup selection.
func readLookupPathEvents(t *testing.T, database *store.Store, ids []int64) []*batchEvent {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select e.id, e.issue_key, e.artifact_id::text, e.project_key,
		       coalesce(e.project_key, i.project_key, ar.project_key, ''),
		       e.seq, e.type, e.actor, e.notify, e.created_at, e.payload,
		       coalesce(ar.slug, ''), coalesce(i.route, ai.route),
		       coalesce(case when i.claimed_by->>'kind' = 'session' then i.claimed_by->>'id' end, '')
		from events e
		left join issues i on i.key = e.issue_key
		left join artifacts ar on ar.id = e.artifact_id
		left join issues ai on ai.key = ar.issue_key
		where e.id = any($1::bigint[])
		order by e.id
	`, ids)
	if err != nil {
		t.Fatalf("read %d events: %v", len(ids), err)
	}
	defer rows.Close()
	var items []*batchEvent
	for rows.Next() {
		item := &batchEvent{delivered: map[string]struct{}{}}
		var actor, payload []byte
		if err := rows.Scan(&item.event.ID, &item.event.IssueKey, &item.event.ArtifactID, &item.event.ProjectKey,
			&item.event.Project, &item.event.Seq, &item.event.Type, &actor, &item.event.Notify,
			&item.event.CreatedAt, &payload, &item.slug, &item.routing.route, &item.routing.claimant); err != nil {
			t.Fatalf("read an event: %v", err)
		}
		if err := json.Unmarshal(actor, &item.event.Actor); err != nil {
			t.Fatalf("decode the actor of event %d: %v", item.event.ID, err)
		}
		if item.event.Payload, err = model.DecodeEventPayload(item.event.Type, payload); err != nil {
			t.Fatalf("decode the payload of event %d: %v", item.event.ID, err)
		}
		item.event, item.asksUnfollow = asPublished(item.event)
		if item.item, err = envelope(item.event, item.slug, nil); err != nil {
			t.Fatalf("the envelope of event %d: %v", item.event.ID, err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %d events: %v", len(ids), err)
	}
	if len(items) != len(ids) {
		t.Fatalf("read %d of %d events", len(items), len(ids))
	}
	return items
}

func walkACopyBehindAMentionIntent(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	w := seedStaticWorld(t, database)[0]
	alice := model.Actor{Kind: "user", ID: "alice"}
	mentions := []struct {
		eventType, session, route, reason string
	}{
		{"comment.created", worldWriter, "4a", "author"},
		{"comment.edited", worldClaimant, "2", "claimant"},
	}
	appended := make([]model.Event, len(mentions))
	ids := make([]int64, len(mentions))
	for index, mention := range mentions {
		appended[index] = insertUnmarkedEvent(t, database, model.Event{IssueKey: new(w.key), Type: mention.eventType, Actor: alice, Payload: map[string]any{
			"id": w.reply, "reply_to": w.root,
			"mentions": []any{map[string]any{"target": "session:" + mention.session, "delivery": "steer", "session_id": mention.session}},
		}})
		seedUnqueuedAttempt(t, database, w.reply, "session:"+mention.session, 1, model.DeliveryStatePending)
		insertPendingMentionIntent(t, database, appended[index], w.reply, mention.session)
		ids[index] = appended[index].ID
	}

	chosen := lookupPathDestinations(t, database, ids)
	for index, mention := range mentions {
		admitted := admittedArms(t, appended[index])
		copied := false
		for _, dest := range chosen[ids[index]] {
			kind, addressee, ok := staticAddressee(dest)
			if !ok {
				continue
			}
			arm, ok := armOf(dest, admitted)
			if !ok || dest.reason == "" {
				t.Errorf("the %s reaches the %s %s by no arm (label %q, reason %q)", mention.eventType, kind, addressee, dest.label, dest.reason)
			}
			if kind != "session" || addressee != mention.session {
				continue
			}
			copied = true
			if dest.postIntentComment != w.reply {
				t.Errorf("the %s's copy for %s is no copy behind its mention intent: %+v", mention.eventType, mention.session, dest)
			}
			if arm != mention.route || dest.reason != mention.reason {
				t.Errorf("the %s's copy for %s carries route %q for %q, want route %s for %q",
					mention.eventType, mention.session, arm, dest.reason, mention.route, mention.reason)
			}
		}
		if !copied {
			t.Errorf("the %s has no copy for %s, whom it mentions: %+v", mention.eventType, mention.session, chosen[ids[index]])
		}
	}

	deps := withHeldRoles(Deps{Store: database, Publisher: &recordingPublisher{}, Broker: events.NewBroker(),
		Intents: func(ctx context.Context, intent model.DeliveryIntent, _ *model.SendTurn, _ model.Fence) (model.IntentOutcome, error) {
			for _, end := range []string{
				`update comment_deliveries set state = $4, claimed_at = null where comment_id = $1 and target = $2 and attempt = $3`,
				`update delivery_intents set state = $4, settled_at = now() where post_id = $1 and target = $2 and attempt = $3`,
			} {
				if _, err := database.Pool.Exec(ctx, end, intent.PostID, intent.Target, intent.Attempt, model.IntentFailed); err != nil {
					return model.IntentOutcome{}, err
				}
			}
			return model.IntentOutcome{Settled: true, State: model.IntentFailed}, nil
		}})
	if _, err := scanBatch(ctx, deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}
	for index, mention := range mentions {
		if publishedAt(t, database, ids[index]) == nil {
			t.Fatalf("one batch did not publish the %s, event %d: %+v", mention.eventType, ids[index], readEventRow(t, database, ids[index]))
		}
	}
	recorded := storetest.ReadRecipientRows(t, database, ids)
	for index, mention := range mentions {
		type choice struct {
			reason  string
			follows bool
		}
		want := map[recipientKey]choice{}
		for _, dest := range chosen[ids[index]] {
			if kind, addressee, ok := staticAddressee(dest); ok {
				want[recipientKey{kind, addressee}] = choice{dest.reason, dest.followsThread}
			}
		}
		got := map[recipientKey]choice{}
		for _, row := range recorded[ids[index]] {
			if row.AtCommit {
				t.Errorf("the batch recorded the %s's row %+v as written at the commit, which its build did not write", mention.eventType, row)
			}
			got[recipientKey{row.Kind, row.Addressee}] = choice{row.Reason, row.FollowsThread}
		}
		if !maps.Equal(got, want) {
			t.Errorf("the batch recorded the %s's rows %v, want the recipients the lookups chose, %v", mention.eventType, got, want)
		}
	}
}

func insertPendingMentionIntent(t *testing.T, database *store.Store, event model.Event, comment, sessionID string) {
	t.Helper()
	target := "session:" + sessionID
	if _, err := database.Pool.Exec(t.Context(), `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
			addressee, reason, delivery, dedupe_id)
		values ('comment', $1, $2, 1, $3, 'issue:' || $4, $5, $6, 'mention', 'steer', $7)
	`, comment, target, event.ID, *event.IssueKey, event.Seq, sessionID,
		model.CommentMentionIdempotencyKey(comment, target, "steer", 1)); err != nil {
		t.Fatalf("write the pending intent of event %d's mention of %s: %v", event.ID, sessionID, err)
	}
}

// writeEvent writes event as the server does, with its recipients as the store names them now.
func writeEvent(t *testing.T, database *store.Store, event model.Event) model.Event {
	t.Helper()
	declared, err := declaredPayload(t, event.Type, event.Payload)
	if err != nil {
		t.Fatal(err)
	}
	event.Payload = declared
	return appendEvent(t, database, events.NewBroker(), event)
}

// insertUnmarkedEvent writes event with no recipients, for a test that gives it its own rows.
func insertUnmarkedEvent(t *testing.T, database *store.Store, event model.Event) model.Event {
	t.Helper()
	declared, err := declaredPayload(t, event.Type, event.Payload)
	if err != nil {
		t.Fatal(err)
	}
	event.Payload = declared
	event.Notify = events.NewBroker().Notify(event)
	actor, err := json.Marshal(event.Actor)
	if err != nil {
		t.Fatalf("encode the %s's actor: %v", event.Type, err)
	}
	payload, err := json.Marshal(event.Payload)
	if err != nil {
		t.Fatalf("encode the %s's payload: %v", event.Type, err)
	}
	if err := database.Pool.QueryRow(t.Context(), `
		with appended as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, (select last_seq + 1 from issues where key = $1), $2, $3, $4, $5)
			returning id, seq, created_at
		), owner as (
			update issues set last_seq = appended.seq from appended where issues.key = $1
		)
		select id, seq, created_at from appended
	`, *event.IssueKey, event.Type, actor, payload, event.Notify).Scan(&event.ID, &event.Seq, &event.CreatedAt); err != nil {
		t.Fatalf("insert the %s on %s: %v", event.Type, *event.IssueKey, err)
	}
	return event
}
