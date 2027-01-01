package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

const keptCopiesDirectory = "packages/envoy/cmd/listener/testdata/dispatch-kept-copies"

type keptCopiesEntry struct {
	Copies []contracts.Envelope `json:"copies"`
	Keys   map[string]string    `json:"keys,omitempty"`
}

var normalizedMoment = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

func keptCopiesFile(test string) string { return strings.ReplaceAll(test, "/", ".") + ".json" }

func holdKeptCopies(t *testing.T, eventIDs []int64, entry keptCopiesEntry) {
	t.Helper()
	encoded, err := json.MarshalIndent(normalizedKeptCopies(t, eventIDs, entry), "", "  ")
	if err != nil {
		t.Fatalf("encode the copies the outbox kept: %v", err)
	}
	written := append(encoded, '\n')
	fixture := keptCopiesDirectory + "/" + keptCopiesFile(t.Name())
	file := filepath.Join(testcheckout.RepositoryRoot(t), fixture)
	if *update {
		if err := os.WriteFile(file, written, 0o644); err != nil {
			t.Fatalf("write %s: %v", fixture, err)
		}
		return
	}
	held, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s (-update writes it): %v", fixture, err)
	}
	if !bytes.Equal(held, written) {
		t.Fatalf("%s holds\n%s\nand the outbox kept\n%s\nwrite it again with -update and run the listener's test of this name", fixture, held, written)
	}
}

func normalizedKeptCopies(t *testing.T, eventIDs []int64, entry keptCopiesEntry) keptCopiesEntry {
	t.Helper()
	numbers := make(map[int64]int64, len(eventIDs))
	for i, id := range eventIDs {
		numbers[id] = int64(i + 1)
	}
	keys, sources := map[string]string{}, map[string]string{}
	uuids := map[string]string{}
	var renames []string
	payloads := make([]string, len(entry.Copies))
	for i, item := range entry.Copies {
		var event struct {
			model.Event
			Quiet bool `json:"quiet"`
		}
		decoder := json.NewDecoder(strings.NewReader(item.Payload))
		decoder.UseNumber()
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&event); err != nil {
			t.Fatalf("decode the event the kept copy %s carries: %v", item.EventID, err)
		}
		number, ok := numbers[event.ID]
		if !ok {
			t.Fatalf("the kept copy %s carries event %d, none of %v", item.EventID, event.ID, eventIDs)
		}
		keys[fmt.Sprintf("dispatch-%d", event.ID)] = fmt.Sprintf("dispatch-%d", number)
		sources[strconv.FormatInt(event.ID, 10)] = strconv.FormatInt(number, 10)
		event.ID, event.CreatedAt = number, normalizedMoment
		fields, ok := event.Payload.(map[string]any)
		if !ok {
			t.Fatalf("the event the kept copy %s carries has the payload %T, want an object", item.EventID, event.Payload)
		}
		if id, ok := fields["id"].(string); ok {
			if _, seen := uuids[id]; !seen {
				uuids[id] = fmt.Sprintf("00000000-0000-4000-8000-%012d", len(uuids)+1)
				renames = append(renames, id, uuids[id])
			}
			fields["id"] = uuids[id]
		}
		if _, ok := fields["created_at"].(string); ok {
			fields["created_at"] = normalizedMoment.Format(time.RFC3339)
		}
		encoded, err := json.Marshal(event)
		if err != nil {
			t.Fatalf("encode the event the kept copy %s carries: %v", item.EventID, err)
		}
		payloads[i] = string(encoded)
	}
	named := strings.NewReplacer(renames...)
	key := func(value string) string {
		original, forwarded := strings.CutPrefix(value, contracts.RoleForwardDedupePrefix)
		if fixed, ok := keys[original]; ok && forwarded {
			return contracts.RoleForwardDedupePrefix + fixed
		} else if ok {
			return fixed
		}
		return named.Replace(value)
	}
	namedKeys := func(byName map[string]string) map[string]string {
		if byName == nil {
			return nil
		}
		fixed := make(map[string]string, len(byName))
		for name, value := range byName {
			fixed[name] = key(value)
		}
		return fixed
	}
	normalized := keptCopiesEntry{Copies: make([]contracts.Envelope, len(entry.Copies)), Keys: namedKeys(entry.Keys)}
	for i, item := range entry.Copies {
		item.EventID, item.TraceID, item.DedupeKey = key(item.EventID), key(item.TraceID), key(item.DedupeKey)
		if fixed, ok := sources[item.SourceEventID]; ok {
			item.SourceEventID = fixed
		}
		item.MentionDedupeKeys = namedKeys(item.MentionDedupeKeys)
		if item.KeptAt != nil {
			item.KeptAt = new(normalizedMoment.UnixMilli())
		}
		item.IssuedAt, item.Payload = 0, payloads[i]
		normalized.Copies[i] = item
	}
	return normalized
}

var keptForwardRows = map[string]bool{"immediate=false": false, "immediate=true": true}

// TestEachKeptCopiesFileIsWrittenByATestOfThisPackage fails on a file that no test in writers writes. Each file stands
// beside the function of its test, so a deleted test stops the build until its line goes too.
func TestEachKeptCopiesFileIsWrittenByATestOfThisPackage(t *testing.T) {
	t.Parallel()
	writers := map[string]func(*testing.T){
		keptCopiesFile("TestAKeptCopyOfAFailedMentionReachesThatSessionUnderTheMentionsKey"):  TestAKeptCopyOfAFailedMentionReachesThatSessionUnderTheMentionsKey,
		keptCopiesFile("TestAKeptCopyReachingASecondMentionedHolderCarriesItsOwnMentionsKey"): TestAKeptCopyReachingASecondMentionedHolderCarriesItsOwnMentionsKey,
		keptCopiesFile("TestARealKeylessListenerExpiryMakesTheKeyedOutboxKeepTheEventAgain"):  TestARealKeylessListenerExpiryMakesTheKeyedOutboxKeepTheEventAgain,
		keptCopiesFile("TestAnEventDispatchRoutedToAnUnheldRoleReachesTheRolesNextHolder"):    TestAnEventDispatchRoutedToAnUnheldRoleReachesTheRolesNextHolder,
		keptCopiesFile("TestTheActualOutboxAndKeyedListenerShareKeepAndForwardSequences"):     TestTheActualOutboxAndKeyedListenerShareKeepAndForwardSequences,
		keptCopiesFile("TestTheOutboxHandsACopyOverPastTheCursorTheListenersDrainWrote"):      TestTheOutboxHandsACopyOverPastTheCursorTheListenersDrainWrote,
	}
	for row := range keptForwardRows {
		writers[keptCopiesFile("TestKeptRoleForwardsExposeOnlyTheReadersMentionKey/"+row)] = TestKeptRoleForwardsExposeOnlyTheReadersMentionKey
	}
	files, err := os.ReadDir(filepath.Join(testcheckout.RepositoryRoot(t), keptCopiesDirectory))
	if err != nil {
		t.Fatalf("list %s: %v", keptCopiesDirectory, err)
	}
	for _, file := range files {
		if writers[file.Name()] == nil {
			t.Errorf("writers names no test that writes %s/%s: add the test that does, or, if that test is gone, delete the file and the listener's test that reads it",
				keptCopiesDirectory, file.Name())
		}
	}
}

func (r *roleRig) runOutboxOn(t *testing.T, deps Deps) {
	t.Helper()
	deps.Listen = r.database.Pool.Listener
	t.Cleanup(runDeps(t, deps))
}

func (r *roleRig) issueMessage(t *testing.T, issue, messageID, body string) model.Event {
	t.Helper()
	return appendEvent(t, r.database, r.broker, model.Event{
		IssueKey: new(issue), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: messageID, IssueKey: new(issue), Body: body}},
	})
}

func (r *roleRig) awaitPublished(t *testing.T, what string, event model.Event) {
	t.Helper()
	testwait.Eventually(t, "Dispatch's outbox to publish "+what, func() bool {
		return publishedAt(t, r.database, event.ID) != nil
	})
}

func (r *roleRig) keptCopyNamed(t *testing.T, role, eventID string) contracts.Envelope {
	t.Helper()
	return testwait.Until(t, "role "+role+"'s kept lane to hold "+eventID, func() (contracts.Envelope, bool) {
		for _, kept := range keptCopies(t, r.client, role) {
			if kept.EventID == eventID {
				return kept, true
			}
		}
		return contracts.Envelope{}, false
	})
}

func (r *roleRig) requireOneKept(t *testing.T, role string) {
	t.Helper()
	if kept := keptCopies(t, r.client, role); len(kept) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the one the outbox kept: %+v", role, len(kept), kept)
	}
}

func TestAnEventDispatchRoutedToAnUnheldRoleReachesTheRolesNextHolder(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, issue = "kept-from-the-outbox", "T-1"
	route := "role:" + role
	seedIssue(t, rig.database, issue, &route)
	event := rig.issueMessage(t, issue, "3b2f4a6d-7c18-4a52-9e0b-1d5c7a9f2e34", "for whoever takes the role")
	rig.runOutboxOn(t, rig.deps())

	rig.awaitPublished(t, "the event of an unheld role", event)
	kept := rig.keptCopyNamed(t, role, fmt.Sprintf("dispatch-%d", event.ID))
	if kept.Topic != subjectnamestest.RoleTopic(role) || kept.DedupeKey != fmt.Sprintf("dispatch-%d", event.ID) {
		t.Fatalf("the kept copy is topic %q dedupe key %q, want the role topic Dispatch published it on under its own key", kept.Topic, kept.DedupeKey)
	}
	rig.requireOneKept(t, role)
	holdKeptCopies(t, []int64{event.ID}, keptCopiesEntry{Copies: []contracts.Envelope{kept}})
}

type failedMention struct{ target, session string }

func failedRoleComment(
	t *testing.T, database *store.Store, broker *events.Broker, issue, role string, mentioned ...failedMention,
) (model.Event, []string) {
	t.Helper()
	ctx := context.Background()
	body := "are you there?"
	for _, mention := range slices.Backward(mentioned) {
		body = "@" + mention.target[strings.Index(mention.target, ":")+1:] + " " + body
	}
	var commentID string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body)
		values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text
	`, issue, body).Scan(&commentID); err != nil {
		t.Fatalf("create the comment: %v", err)
	}
	var mentions []model.Mention
	var keys []string
	for _, mention := range mentioned {
		if _, err := database.Pool.Exec(ctx, `
			insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
		`, commentID, mention.target); err != nil {
			t.Fatalf("create the mention of %s: %v", mention.target, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, created_at)
			values ($1, $2, 1, 'steer', $3, 'failed',
			        'the listener did not answer within the send window', now() - interval '2 minutes')
		`, commentID, mention.target, mention.session); err != nil {
			t.Fatalf("create the failed attempt of %s: %v", mention.target, err)
		}
		mentions = append(mentions, model.Mention{Target: mention.target, Delivery: "steer", SessionID: new(mention.session)})
		keys = append(keys, contracts.AgentSendDedupeKey(mention.session, model.CommentMentionIdempotencyKey(commentID, mention.target, "steer", 1)))
	}
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new(issue), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID: commentID, IssueKey: new(issue), Body: body, Mentions: mentions,
			},
			SuppressRoute: true, SuppressedRoute: "role:" + role, SuppressedRouteSessionID: new(mentioned[0].session),
		},
	})
	if _, err := database.Pool.Exec(ctx, `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
			addressee, reason, delivery, dedupe_id, state, settled_at)
		select 'comment', comment_id, target, attempt, $2, 'issue:' || $3::text, $4,
		       session_id, 'mention', delivery, comment_id::text || ':' || target || ':' || delivery, state, now()
		from comment_deliveries where comment_id = $1
	`, commentID, event.ID, issue, event.Seq); err != nil {
		t.Fatalf("give the comment its delivery intents: %v", err)
	}
	return event, keys
}

func TestAKeptCopyOfAFailedMentionReachesThatSessionUnderTheMentionsKey(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const (
		role   = "kept-for-the-mentioned-session"
		holder = "ses_mentioned_by_the_held_comment"
		issue  = "T-1"
	)
	roleTopic := subjectnamestest.RoleTopic(role)
	route := "role:" + role
	seedIssue(t, rig.database, issue, &route)
	event, mentionKeys := failedRoleComment(t, rig.database, rig.broker, issue, role, failedMention{"session:" + holder, holder})
	mentionKey := mentionKeys[0]
	rig.runOutboxOn(t, rig.deps())

	kept := rig.keptCopyNamed(t, role, fmt.Sprintf("dispatch-%d", event.ID))
	if kept.Topic != roleTopic || kept.MentionDedupeKeys[holder] != mentionKey {
		t.Fatalf("the kept copy is on topic %q with the mention keys %v, want the role topic with %s's own key %q",
			kept.Topic, kept.MentionDedupeKeys, holder, mentionKey)
	}
	rig.requireOneKept(t, role)
	holdKeptCopies(t, []int64{event.ID}, keptCopiesEntry{Copies: []contracts.Envelope{kept}, Keys: map[string]string{"mention": mentionKey}})
}

func TestAKeptCopyReachingASecondMentionedHolderCarriesItsOwnMentionsKey(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const (
		role   = "kept-for-two-mentioned-sessions"
		first  = "ses_a_mentioned_first"
		second = "ses_b_mentioned_second"
		issue  = "T-1"
	)
	route := "role:" + role
	seedIssue(t, rig.database, issue, &route)
	event, mentionKeys := failedRoleComment(t, rig.database, rig.broker, issue, role,
		failedMention{"session:" + first, first}, failedMention{"session:" + second, second})
	firstKey, secondKey := mentionKeys[0], mentionKeys[1]
	rig.runOutboxOn(t, rig.deps())

	rig.awaitPublished(t, "the comment of an unheld role", event)
	kept := rig.keptCopyNamed(t, role, fmt.Sprintf("dispatch-%d", event.ID))
	if kept.Topic != subjectnamestest.RoleTopic(role) {
		t.Fatalf("the kept copy's topic is %q, want the role topic Dispatch published it on", kept.Topic)
	}
	if stored, err := rig.client.NextStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(second), 1); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("%s's agent subject holds %s (%v), want nothing: the outbox sends a session the comment only mentions no copy, so its host is handed the comment by the drain's forward under %q alone",
			second, stored.Data, err, secondKey)
	}
	rig.requireOneKept(t, role)
	holdKeptCopies(t, []int64{event.ID}, keptCopiesEntry{Copies: []contracts.Envelope{kept}, Keys: map[string]string{"first": firstKey, "second": secondKey}})
}

func TestKeptRoleForwardsExposeOnlyTheReadersMentionKey(t *testing.T) {
	t.Parallel()
	for name, immediate := range keptForwardRows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			const (
				role   = "recipient-metadata"
				reader = "ses_recipient_metadata_reader"
				other  = "ses_recipient_metadata_other"
				issue  = "TT-1"
			)
			route := "role:" + role
			seedIssue(t, rig.database, issue, &route)
			event, mentionKeys := failedRoleComment(t, rig.database, rig.broker, issue, role,
				failedMention{"role:reviewer", reader}, failedMention{"role:tester", other})
			deps, forwards := rig.deps(), rig.receiver(t, reader)
			if immediate {
				deps.Publisher = claimedUnderTheKeep(rig.client, func() {
					if err := rig.registerThenClaim(reader, role); err != nil {
						t.Errorf("take the role under the keep: %v", err)
					}
				})
			}
			rig.runOutboxOn(t, deps)

			sent := rig.keptCopyNamed(t, role, fmt.Sprintf("dispatch-%d", event.ID))
			if immediate {
				sent = handedNow(t, forwards, "the outbox's handover of the copy it kept")
				if sent.DedupeKey != mentionKeys[0] {
					t.Fatalf("the outbox handed the holder the copy under %q, want the key %q of its own mention", sent.DedupeKey, mentionKeys[0])
				}
			}
			if len(sent.MentionDedupeKeys) != 2 || sent.MentionDedupeKeys[reader] != mentionKeys[0] || sent.MentionDedupeKeys[other] != mentionKeys[1] {
				t.Fatalf("the outbox's copy carries the mention keys %v, want both mentions' keys %v", sent.MentionDedupeKeys, mentionKeys)
			}
			holdKeptCopies(t, []int64{event.ID}, keptCopiesEntry{Copies: []contracts.Envelope{sent}, Keys: map[string]string{"reader": mentionKeys[0]}})
		})
	}
}

func TestTheOutboxHandsACopyOverPastTheCursorTheListenersDrainWrote(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const (
		role   = "kept-past-the-drains-cursor"
		holder = "ses_past_the_drains_cursor"
		issue  = "T-1"
	)
	ctx := context.Background()
	forwards := rig.receiver(t, holder)

	deps := rig.deps()
	deps.Publisher = claimedUnderTheKeep(rig.client, func() {}, func() {
		if err := rig.registerThenClaim(holder, role); err != nil {
			t.Errorf("take the role under the keep: %v", err)
		}
	})
	route := "role:" + role
	seedIssue(t, rig.database, issue, &route)
	first := rig.issueMessage(t, issue, "3b2f4a6d-7c18-4a52-9e0b-1d5c7a9f2e34", "for whoever takes the role")
	rig.runOutboxOn(t, deps)
	rig.awaitPublished(t, "the first event of an unheld role", first)
	firstKey := fmt.Sprintf("dispatch-%d", first.ID)
	firstKept := rig.keptCopyNamed(t, role, firstKey)

	rig.claimRegisteredAt(t, role, holder, 0)
	walked, err := rig.client.NextStoredMessage(ctx, envoybustest.KeptRoleSubject(role), 1)
	if err != nil {
		t.Fatalf("read the first copy on role %s's kept lane: %v", role, err)
	}
	kept := walked.Sequence
	keptLanes{client: rig.client}.end(t, role, kept, 0)
	drained, err := rig.client.ReadKeptRoleCursor(ctx, role)
	if err != nil || drained.Cursor.Kept != kept || drained.Cursor.Claiming != 0 {
		t.Fatalf("role %s's drain cursor reads %+v (%v), want the first copy's sequence %d and no claim", role, drained, err, kept)
	}
	rig.release(t, role, holder)

	second := rig.issueMessage(t, issue, "9f2c6e18-40b7-4d35-8a91-5e07c3b8df42", "the issue's next event")
	rig.awaitPublished(t, "the issue's next event", second)
	secondKey := fmt.Sprintf("dispatch-%d", second.ID)
	var handed contracts.Envelope
	for handed.EventID != secondKey {
		handed = testwait.Receive(t, "a forward of "+secondKey+" to reach the holder on its agent subject", forwards.arrived)
	}
	if handed.DedupeKey != contracts.RoleForwardDedupePrefix+secondKey {
		t.Fatalf("the holder was handed event %q under dedupe key %q, want the role forward of the kept %q", handed.EventID, handed.DedupeKey, secondKey)
	}
	if handed.KeptAt == nil {
		t.Fatal("the copy reached the holder with no kept_at, want the time the outbox kept it")
	}
	after, err := rig.client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatalf("read role %s's drain cursor after the handover: %v", role, err)
	}
	if !reflect.DeepEqual(after, drained) {
		t.Fatalf("role %s's drain cursor is %+v after the handover, want the %+v the drain left: the cursor is the listener's to write", role, after, drained)
	}
	secondKept := rig.keptCopyNamed(t, role, secondKey)
	onTheLane := keptCopies(t, rig.client, role)
	if len(onTheLane) != 2 ||
		onTheLane[0].EventID != firstKept.EventID || onTheLane[0].DedupeKey != firstKept.DedupeKey || onTheLane[0].KeptAt != nil ||
		onTheLane[1].EventID != secondKey || onTheLane[1].DedupeKey != secondKey || onTheLane[1].KeptAt != nil {
		t.Fatalf("role %s's kept lane holds %+v, want the copy the drain walked (%s) and then the copy the outbox kept for %s, each as its sender sent it with no kept_at of its own",
			role, onTheLane, firstKept.EventID, secondKey)
	}
	holdKeptCopies(t, []int64{first.ID, second.ID}, keptCopiesEntry{Copies: []contracts.Envelope{firstKept, secondKept}})
}

// requireStoredAs proves the id that stored has: the stream takes item under logical as the message it
// holds. The listener's half of the test stores the recorded copy under that id.
func requireStoredAs(t *testing.T, keyed *envoybustest.Client, stored envoybustest.StoredMessage, item contracts.Envelope, logical string, keep envoybustest.Keep) {
	t.Helper()
	if !strings.HasPrefix(stored.MsgID, "envoy.storage.v1.") {
		t.Fatalf("%s holds a copy under the clear id %q, want an id of the message id key", stored.Subject, stored.MsgID)
	}
	ack, err := keyed.PublishStoredAckKeptFor(testwait.Context(t), stored.Subject, item, logical, keep)
	if err != nil || !ack.Duplicate || ack.Sequence != stored.Sequence {
		t.Fatalf("the stream took the copy of %s again under %q as %+v (%v), want the message %d that it holds", stored.Subject, logical, ack, err, stored.Sequence)
	}
}

func requireKeptAs(t *testing.T, keyed *envoybustest.Client, stored envoybustest.StoredMessage, item contracts.Envelope, role string) {
	t.Helper()
	identity := &envoybustest.KeptCopyIdentity{Key: envoybustest.MsgIDKey(item).String(), Role: role, Attempt: 1}
	requireStoredAs(t, keyed, stored, item, identity.LogicalID(), envoybustest.Keep{WriterCopy: identity})
}

func TestTheActualOutboxAndKeyedListenerShareKeepAndForwardSequences(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	dispatch := *rig
	dispatch.client = keyedClient(t, rig.url)
	const keptRole, forwardRole, holder = "keyed-pair-kept", "keyed-pair-forward", "ses_keyed_pair_holder"
	rig.claimRegisteredAt(t, forwardRole, holder, 0)
	person := model.Actor{Kind: "user", ID: "alice"}
	keptEvent := rig.routedEvent(t, "T-1", keptRole, person)
	forwardEvent := rig.routedEvent(t, "T-2", forwardRole, person)
	rig.runOutboxOn(t, dispatch.deps())
	rig.awaitPublished(t, "the event of an unheld role", keptEvent)
	rig.awaitPublished(t, "the event of a held role", forwardEvent)

	subject := contracts.LegacyAgentSubject(holder)
	kept, forwarded := keptLane(t, rig.client, keptRole), storedOn(t, rig.client, subject)
	if len(kept) != 1 || len(forwarded) != 1 {
		t.Fatalf("the outbox kept %d copies and forwarded %d, want one of each", len(kept), len(forwarded))
	}
	keptItem, forwardItem := envelopeOf(t, kept[0]), envelopeOf(t, forwarded[0])
	requireKeptAs(t, dispatch.client, kept[0], keptItem, keptRole)
	requireStoredAs(t, dispatch.client, forwarded[0], forwardItem, envoybustest.ForwardMsgID(forwardItem.DedupeKey, subject), envoybustest.Keep{})
	holdKeptCopies(t, []int64{keptEvent.ID, forwardEvent.ID}, keptCopiesEntry{Copies: []contracts.Envelope{keptItem, forwardItem}})
}

// What the outbox does with the notice is TestAnExpiredOutboxCopyIsKeptAgainAndReachesAHolderThatClaimsTheRoleInTime.
func TestARealKeylessListenerExpiryMakesTheKeyedOutboxKeepTheEventAgain(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	dispatch := *rig
	dispatch.client = keyedClient(t, rig.url)
	const role = "keyed-listener-expiry"
	route := "role:" + role
	seedIssue(t, rig.database, "T-1", &route)
	event := rig.issueMessage(t, "T-1", "3b2f4a6d-7c18-4a52-9e0b-1d5c7a9f2e34", "for whoever takes the role")
	rig.runOutboxOn(t, dispatch.deps())
	rig.awaitPublished(t, "the event of an unheld role", event)
	first := keptLane(t, rig.client, role)
	if len(first) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the one the outbox kept", role, len(first))
	}
	item := envelopeOf(t, first[0])
	requireKeptAs(t, dispatch.client, first[0], item, role)

	expire(t, rig.client, role, first[0])
	rig.broker.Publish(event)
	again := testwait.Until(t, "the outbox to keep the event again after its copy's expiry", func() (envoybustest.StoredMessage, bool) {
		lane := keptLane(t, rig.client, role)
		return lane[len(lane)-1], len(lane) == 2
	})
	if notice := expiryNoticeOf(t, role, again); notice.Attempt != 2 || notice.SourceEventID != fmt.Sprint(event.ID) {
		t.Fatalf("a listener without the key reads %+v from the copy kept again, want attempt 2 of event %d", notice, event.ID)
	}
	holdKeptCopies(t, []int64{event.ID}, keptCopiesEntry{Copies: []contracts.Envelope{item}})
}
