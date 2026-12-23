package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

// This file is Dispatch's half of the checks that a copy Dispatch's outbox keeps on a role's kept
// lane reaches the role's next holder through the listener's drain. The listener's half of each is
// the test of the same name in cmd/listener (dispatch_kept_role_test.go and
// dispatch_kept_second_mention_test.go): it puts on a lane the copies this half's outbox kept, as
// keptCopiesFixture holds them, and has its own drain hand them over.

// keptCopiesFixture holds the copies the outbox kept in each test of this file, by the test's name,
// for the listener's half of that test.
const keptCopiesFixture = "packages/envoy/cmd/listener/testdata/dispatch-kept-copies.json"

// keptCopiesEntry is one test's entry of keptCopiesFixture: the copies the outbox kept, in the
// order the lane holds them, and the dedupe keys of the mentions they repeat, by name.
type keptCopiesEntry struct {
	Copies []contracts.Envelope `json:"copies"`
	Keys   map[string]string    `json:"keys,omitempty"`
}

// keptCopiesRun is what the tests of this file kept in this run, which TestMain holds
// keptCopiesFixture to once they have all run (holdKeptCopiesFixture): each test's entry by its
// name, and the fixture's path, which the tests find from the repository root
// (testcheckout.RepositoryRoot) and TestMain has no test to find it with.
var keptCopiesRun struct {
	sync.Mutex
	file    string
	entries map[string]keptCopiesEntry
}

// normalizedMoment is every moment keptCopiesFixture holds.
var normalizedMoment = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// holdKeptCopies records entry, as keptCopiesFixture holds it (normalizedKeptCopies), as t's
// test's entry of this run, and fails t unless keptCopiesFixture holds it under t's name. Under
// -update it compares nothing: TestMain writes the file once every test has run.
func holdKeptCopies(t *testing.T, eventIDs []int64, entry keptCopiesEntry) {
	t.Helper()
	normalized := normalizedKeptCopies(t, eventIDs, entry)
	name := strings.SplitN(t.Name(), "/", 2)[0]
	file := filepath.Join(testcheckout.RepositoryRoot(t), keptCopiesFixture)
	keptCopiesRun.Lock()
	if keptCopiesRun.entries == nil {
		keptCopiesRun.entries = map[string]keptCopiesEntry{}
	}
	keptCopiesRun.file, keptCopiesRun.entries[name] = file, normalized
	keptCopiesRun.Unlock()
	if *update {
		return
	}
	held, err := readKeptCopies(file)
	if err != nil {
		t.Fatalf("read %s (-update writes it): %v", keptCopiesFixture, err)
	}
	if want, ok := held[name]; !ok || !reflect.DeepEqual(want, normalized) {
		t.Fatalf("%s holds %+v under %s, and the outbox kept %+v: write it again with -update and run the listener's test of this name",
			keptCopiesFixture, want, name, normalized)
	}
}

// normalizedKeptCopies is entry as keptCopiesFixture holds it, the same file at every run, each
// value read from the field that holds it. The database id of each of eventIDs is written as 1, 2
// and on in their order: in each copy's event id, source event id, trace id and dedupe key, and in
// the id of the event its payload carries, which is the outbox's envelope payload (model.Event and
// quiet). The id of the message or comment that event carries is written as a uuid of its own in
// the order of the copies, there and in each dedupe key that names it. The event's created_at and
// its payload's, and each copy's issued_at, are written as one fixed moment. The listener's drain
// reads none of these.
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
		if fixed, ok := keys[value]; ok {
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
		item.IssuedAt, item.Payload = 0, payloads[i]
		normalized.Copies[i] = item
	}
	return normalized
}

// readKeptCopies is the file of keptCopiesFixture at file, by test name.
func readKeptCopies(file string) (map[string]keptCopiesEntry, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var held map[string]keptCopiesEntry
	return held, json.Unmarshal(data, &held)
}

// holdKeptCopiesFixture holds keptCopiesFixture whole to what the tests of this file kept in this
// run (keptCopiesRun), once code, the run's exit code, says every test passed, and answers the
// exit code to end with. Each test held its own entry (holdKeptCopies); this refuses a row of a
// test the run selected (selectedByTheRun) that no test kept: its test is gone, and the listener's
// half would go on reading the row with nothing here to keep it true. Under -update it writes the
// file as the run kept it, without those rows, and with the rows of the tests the run did not
// select left as they were. A run that kept nothing, none of these tests selected or each skipped
// for want of a database, holds nothing.
func holdKeptCopiesFixture(code int) int {
	keptCopiesRun.Lock()
	defer keptCopiesRun.Unlock()
	if code != 0 || len(keptCopiesRun.entries) == 0 {
		return code
	}
	held, err := readKeptCopies(keptCopiesRun.file)
	if err != nil && !(*update && errors.Is(err, fs.ErrNotExist)) {
		fmt.Fprintf(os.Stderr, "read %s (-update writes it): %v\n", keptCopiesFixture, err)
		return 1
	}
	var gone []string
	for name := range held {
		if _, kept := keptCopiesRun.entries[name]; !kept && selectedByTheRun(name) {
			gone = append(gone, name)
		}
	}
	slices.Sort(gone)
	if !*update {
		if len(gone) == 0 {
			return 0
		}
		fmt.Fprintf(os.Stderr, "%s holds the rows %q, which no test of this run kept: write it again with -update, and delete the listener's half of each\n",
			keptCopiesFixture, gone)
		return 1
	}
	written := map[string]keptCopiesEntry{}
	for name, entry := range held {
		if !slices.Contains(gone, name) {
			written[name] = entry
		}
	}
	maps.Copy(written, keptCopiesRun.entries)
	encoded, err := json.MarshalIndent(written, "", "  ")
	if err == nil {
		err = os.WriteFile(keptCopiesRun.file, append(encoded, '\n'), 0o644)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "write %s: %v\n", keptCopiesFixture, err)
		return 1
	}
	return 0
}

// selectedByTheRun is whether this run selects the top-level test named name: its -test.run and
// -test.skip, each matched whole against the name, as cmd/dispatch's early builds match them
// (selectedTopLevel), and, in one shard of a go_test with shards, the shard's own list. A test the
// binary declares in another shard is not this run's; a name the binary does not declare, a test
// that is gone, is every shard's, so each shard refuses its row (bazel/go/wrapper.sh --shard
// writes both lists before the binary runs).
func selectedByTheRun(name string) bool {
	if run := flag.Lookup("test.run").Value.String(); run != "" {
		if matched, err := regexp.MatchString(run, name); err != nil || !matched {
			return false
		}
	}
	if skip := flag.Lookup("test.skip").Value.String(); skip != "" {
		if matched, err := regexp.MatchString(skip, name); err != nil || matched {
			return false
		}
	}
	if shard := os.Getenv("GO_TEST_SHARD_TESTS"); shard != "" {
		return !listedIn(os.Getenv("GO_TEST_DECLARED_TESTS"), name) || listedIn(shard, name)
	}
	return true
}

// listedIn is whether file, one test name a line, lists name. A file it cannot read lists nothing.
func listedIn(file, name string) bool {
	data, err := os.ReadFile(file)
	return err == nil && slices.Contains(strings.Split(strings.TrimSpace(string(data)), "\n"), name)
}

// runOutboxOn runs the outbox on deps until the test ends, as cmd/dispatch runs it, woken by the
// LISTEN connection on the rig's database.
func (r *roleRig) runOutboxOn(t *testing.T, deps Deps) {
	t.Helper()
	deps.Listen = r.database.Pool.Listener
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		New(deps).Run(ctx)
		close(stopped)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "Dispatch's outbox to stop", stopped)
	})
}

// issueMessage appends one message event on the issue key names, committed as Dispatch's API
// commits it, so the outbox reads it on its LISTEN wake.
func (r *roleRig) issueMessage(t *testing.T, key, messageID, body string) model.Event {
	t.Helper()
	return appendEvent(t, r.database, r.broker, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: messageID, IssueKey: new(key), Body: body},
	})
}

// awaitPublished waits until the outbox marked event published.
func (r *roleRig) awaitPublished(t *testing.T, what string, event model.Event) {
	t.Helper()
	testwait.Eventually(t, "Dispatch's outbox to publish "+what, func() bool {
		return publishedAt(t, r.database, event.ID) != nil
	})
}

// keptCopyNamed waits until role's kept lane holds a copy carrying eventID, and answers it.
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

// An event Dispatch routes to a role no session holds reaches the role's next holder, once: the
// outbox keeps the copy on that role's kept lane rather than counting the route reached with
// nothing sent, which is the one path such an event has to a session. The copy carries the envelope
// Dispatch published, on its own role topic and under its own key. The listener's half of this test
// has its drain hand that copy to the session that claims the role afterwards.
func TestAnEventDispatchRoutedToAnUnheldRoleReachesTheRolesNextHolder(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role, key = "kept-from-the-outbox", "T-1"
	route := "role:" + role
	seedIssue(t, rig.database, key, &route)
	event := rig.issueMessage(t, key, "3b2f4a6d-7c18-4a52-9e0b-1d5c7a9f2e34", "for whoever takes the role")
	rig.runOutboxOn(t, rig.deps())

	rig.awaitPublished(t, "the event of an unheld role", event)
	kept := rig.keptCopyNamed(t, role, fmt.Sprintf("dispatch-%d", event.ID))
	if kept.Topic != contracts.RoleTopicPrefix+role || kept.DedupeKey != fmt.Sprintf("dispatch-%d", event.ID) {
		t.Fatalf("the kept copy is topic %q dedupe key %q, want the role topic Dispatch published it on under its own key", kept.Topic, kept.DedupeKey)
	}
	holdKeptCopies(t, []int64{event.ID}, keptCopiesEntry{Copies: []contracts.Envelope{kept}})
}

// heldRoleComment writes a comment on the issue key names that mentions sessionID - the session the
// issue's route resolved to when the comment was written, so the comment suppresses that route for
// it - with the attempt its sender died with in flight: pending under a claim that lapsed, which
// Dispatch's delivery sweep resends and the outbox waits no longer on (model.MentionResumedSQL), so
// the outbox holds the route's copy as a comment_fallback_copies row rather than publishing it. It
// appends the comment.created event as Dispatch's API appends it, and returns the comment's id,
// that event and the dedupe key the mention's send goes under, which is the key the held copy
// carries (contracts.AgentSendDedupeKey).
func heldRoleComment(t *testing.T, database *store.Store, broker *events.Broker, key, role, sessionID string) (string, model.Event, string) {
	t.Helper()
	ctx := context.Background()
	body := "@" + sessionID + " are you there?"
	var commentID string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body)
		values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text
	`, key, body).Scan(&commentID); err != nil {
		t.Fatalf("create the comment: %v", err)
	}
	target := "session:" + sessionID
	if _, err := database.Pool.Exec(ctx, `
		insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
	`, commentID, target); err != nil {
		t.Fatalf("create the mention of %s: %v", target, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at, claimed_at)
		values ($1, $2, 1, 'steer', $3, 'pending', now() - interval '2 minutes', now() - interval '2 minutes')
	`, commentID, target, sessionID); err != nil {
		t.Fatalf("create the mention's attempt: %v", err)
	}
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new(key), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID: commentID, IssueKey: new(key), Body: body,
				Mentions: []model.Mention{{Target: target, Delivery: "steer", SessionID: new(sessionID)}},
			},
			SuppressRoute: true, SuppressedRoute: "role:" + role, SuppressedRouteSessionID: new(sessionID),
		},
	})
	return commentID, event, contracts.AgentSendDedupeKey(sessionID, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
}

// heldFallbackCopies is how many comment_fallback_copies rows the comment has at destination.
func heldFallbackCopies(t *testing.T, database *store.Store, commentID, destination string) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from comment_fallback_copies where comment_id = $1 and destination = $2
	`, commentID, destination).Scan(&rows); err != nil {
		t.Fatalf("read the comment's held copies: %v", err)
	}
	return rows
}

// dueHeldCopy makes the comment's held copy due at once, and wakes the running outbox, when a
// fallback pass has held it back for the mention's attempt (mentionPendingDelay), and does nothing
// to a copy that is due already, settled, or claimed by a pass under way, whose record is fenced on
// that claim. The wake is a notify on the channel the outbox listens on (api.EventsChannel, which
// every event commit announces): it starts the outbox's next scan, whose fallback pass reads the
// attempt afresh.
func dueHeldCopy(t *testing.T, database *store.Store, commentID string) {
	t.Helper()
	ctx := context.Background()
	held, err := database.Pool.Exec(ctx, `
		update comment_fallback_copies set next_attempt_at = now() - interval '1 second'
		where comment_id = $1 and settled_at is null
			and next_attempt_at > now() and next_attempt_at <= now() + make_interval(secs => $2)
	`, commentID, mentionPendingDelay.Seconds())
	if err != nil {
		t.Fatalf("make the comment's held copy due: %v", err)
	}
	if held.RowsAffected() == 0 {
		return
	}
	if _, err := database.Pool.Exec(ctx, `select pg_notify($1, '')`, api.EventsChannel); err != nil {
		t.Fatalf("wake the outbox on %s: %v", api.EventsChannel, err)
	}
}

// A copy Dispatch held for a role route, whose mention of a session failed, is kept for the role
// under the mention's own key: the outbox's fallback pass finds the role unclaimed and keeps the
// copy on that role's kept lane, under the key of the failed mention of the session the route
// resolved to (publishFallbackCopies, roleForward.keep). The listener's half of this test has its
// drain forward that copy to that very session, once it claims the role, under that key alone.
//
// The outbox publishes the comment's event with the route's copy held back for the mention still
// being resent; the resend then fails for good, so the next fallback pass publishes that copy,
// which for a role route means keeping it for the role's next holder. The failure is a write the
// outbox is not woken by, and the pass that held the copy back left it waiting out the mention
// wait, so the copy is made due and the outbox woken (dueHeldCopy), again whenever a pass that read
// the attempt before the failure holds it back once more.
func TestAKeptCopyOfAFailedMentionReachesThatSessionUnderTheMentionsKey(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const (
		role   = "kept-for-the-mentioned-session"
		holder = "ses_mentioned_by_the_held_comment"
		key    = "T-1"
	)
	roleTopic := contracts.RoleTopicPrefix + role
	route := "role:" + role
	seedIssue(t, rig.database, key, &route)
	commentID, event, mentionKey := heldRoleComment(t, rig.database, rig.broker, key, role, holder)
	rig.runOutboxOn(t, rig.deps())

	testwait.Eventually(t, "Dispatch's outbox to hold the route's copy of the comment", func() bool {
		return heldFallbackCopies(t, rig.database, commentID, roleTopic) == 1
	})
	if _, err := rig.database.Pool.Exec(context.Background(),
		`update comment_deliveries set state = 'failed' where comment_id = $1`, commentID); err != nil {
		t.Fatalf("fail the mention's resend: %v", err)
	}
	kept := testwait.Until(t, "the fallback pass to keep the held copy for the role's next holder", func() (contracts.Envelope, bool) {
		for _, item := range keptCopies(t, rig.client, role) {
			if item.DedupeKey == mentionKey {
				return item, true
			}
		}
		dueHeldCopy(t, rig.database, commentID)
		return contracts.Envelope{}, false
	})
	if kept.Topic != roleTopic || kept.EventID != fmt.Sprintf("dispatch-%d", event.ID) {
		t.Fatalf("the kept copy is event %q on topic %q, want the comment's event on the role topic Dispatch held it for",
			kept.EventID, kept.Topic)
	}
	holdKeptCopies(t, []int64{event.ID}, keptCopiesEntry{Copies: []contracts.Envelope{kept}, Keys: map[string]string{"mention": mentionKey}})
}

// failedRoleComment writes a comment on the issue key names that mentions two sessions, each
// mention's send having landed and then been recorded failed - a receipt timeout, which is what a
// listener that answers past Dispatch's send window leaves - so each session's host holds the
// comment under that mention's own key already. The issue's route resolved to the first of them
// when the comment was written, so the comment names that route suppressed by it, and a failed
// mention suppresses nothing: the event's own publish carries the role route. It returns the
// event, and the dedupe key each mention's send went under.
func failedRoleComment(t *testing.T, database *store.Store, broker *events.Broker, key, role, first, second string) (model.Event, string, string) {
	t.Helper()
	ctx := context.Background()
	body := "@" + first + " @" + second + " are you there?"
	var commentID string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body)
		values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text
	`, key, body).Scan(&commentID); err != nil {
		t.Fatalf("create the comment: %v", err)
	}
	var mentions []model.Mention
	for _, sessionID := range []string{first, second} {
		target := "session:" + sessionID
		if _, err := database.Pool.Exec(ctx, `
			insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
		`, commentID, target); err != nil {
			t.Fatalf("create the mention of %s: %v", target, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, created_at)
			values ($1, $2, 1, 'steer', $3, 'failed',
			        'the listener did not answer within the send window', now() - interval '2 minutes')
		`, commentID, target, sessionID); err != nil {
			t.Fatalf("create the failed attempt of %s: %v", target, err)
		}
		mentions = append(mentions, model.Mention{Target: target, Delivery: "steer", SessionID: new(sessionID)})
	}
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new(key), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{
			Comment:       model.Comment{ID: commentID, IssueKey: new(key), Body: body, Mentions: mentions},
			SuppressRoute: true, SuppressedRoute: "role:" + role, SuppressedRouteSessionID: new(first),
		},
	})
	sendKey := func(sessionID string) string {
		return contracts.AgentSendDedupeKey(sessionID, model.CommentMentionIdempotencyKey(commentID, "session:"+sessionID, "steer"))
	}
	return event, sendKey(first), sendKey(second)
}

// A comment that mentions two sessions, both of whose mentions landed and were then recorded
// failed, is kept for the role nobody holds under one key, and the session that claims the role
// next may be either of them: the kept copy carries the lowest session's failed mention
// (roleFallbackKey, role.go). The listener's half of this test has the second mentioned session
// claim the role, and its drain forward that copy under that session's own mention's key, which
// this half names beside the copy. The outbox itself sends the second mentioned session no copy.
func TestAKeptCopyReachingASecondMentionedHolderCarriesItsOwnMentionsKey(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const (
		role   = "kept-for-two-mentioned-sessions"
		first  = "ses_a_mentioned_first"
		second = "ses_b_mentioned_second"
		key    = "T-1"
	)
	route := "role:" + role
	seedIssue(t, rig.database, key, &route)
	event, firstKey, secondKey := failedRoleComment(t, rig.database, rig.broker, key, role, first, second)
	rig.runOutboxOn(t, rig.deps())

	rig.awaitPublished(t, "the comment of an unheld role", event)
	kept := rig.keptCopyNamed(t, role, fmt.Sprintf("dispatch-%d", event.ID))
	if kept.Topic != contracts.RoleTopicPrefix+role {
		t.Fatalf("the kept copy's topic is %q, want the role topic Dispatch published it on", kept.Topic)
	}
	if kept.DedupeKey != firstKey {
		t.Fatalf("the kept copy carries %q, want the first mentioned session's failed mention's key %q", kept.DedupeKey, firstKey)
	}
	// A session the comment only mentions is no destination of the outbox's: the outbox sends a
	// session the event's copy only as the issue's route or claimant, an author of the thread or
	// document the comment is on, or a follower of its ask (selectEventDestinations, publisher.go),
	// and the second mentioned session is none of them. So its host is handed the comment by the
	// listener's drain forward of the kept copy alone (the listener's half), beside the mention's
	// own send. The outbox marks the event published once every copy it sends is stored, so the
	// stream holds any such copy by now.
	if stored, err := rig.client.NextStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(second), 1); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("%s's agent subject holds %s (%v), want nothing: the outbox sends a session the comment only mentions no copy, so its host is handed the comment by the drain's forward under %q alone",
			second, stored.Data, err, secondKey)
	}
	holdKeptCopies(t, []int64{event.ID}, keptCopiesEntry{Copies: []contracts.Envelope{kept}, Keys: map[string]string{"first": firstKey, "second": secondKey}})
}

// A copy Dispatch's outbox keeps on a lane the listener's drain has already walked is handed over
// past the cursor that drain wrote. The two writers of a role's kept lane read one cursor body
// (bus.KeptRoleCursor, bus.Client.ReadKeptRoleCursor): the listener's half of this test shows that
// its drain, having handed over the first copy, writes the cursor at that copy's sequence with no
// claim under way, and this half writes that cursor for the first copy the outbox kept here, as the
// drain does, and has the outbox's own handover read it, find the copy it has just kept to be the
// first past it, and forward it to the session holding the role.
//
// A cursor the outbox read as zero - a tag that drifted, a body of its own - would find the first
// copy at the head of the lane instead, whose dedupe key is another's, and the handover would
// decline and leave this copy to the listener's sweep, minutes later. The claim is made on the
// buckets under the second keep, as a claim that lands between the batch's resolution of the role
// and its keep does, so the outbox's handover is the one path the copy has to the holder.
func TestTheOutboxHandsACopyOverPastTheCursorTheListenersDrainWrote(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const (
		role   = "kept-past-the-drains-cursor"
		holder = "ses_past_the_drains_cursor"
		key    = "T-1"
	)
	ctx := context.Background()
	taken := make(chan contracts.Envelope, 16)
	sub, err := rig.conn.Subscribe(contracts.LegacyAgentSubject(holder), func(msg *natsgo.Msg) {
		var item contracts.Envelope
		if json.Unmarshal(msg.Data, &item) == nil {
			taken <- item
		}
	})
	if err != nil {
		t.Fatalf("subscribe to %s's agent subject: %v", holder, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := rig.conn.Flush(); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	// The role is claimed under the second keep the outbox makes, on the buckets alone.
	deps := rig.deps()
	deps.Publisher = claimedUnderTheKeep(rig.client, func() {}, func() {
		if err := rig.claimUnder(role, holder, session.SessionEntry{SelfSubscribed: true, UpdatedAt: roleRigNow().UnixMilli()}); err != nil {
			t.Errorf("claim %s for %s under the keep: %v", role, holder, err)
		}
	})
	route := "role:" + role
	seedIssue(t, rig.database, key, &route)
	first := rig.issueMessage(t, key, "3b2f4a6d-7c18-4a52-9e0b-1d5c7a9f2e34", "for whoever takes the role")
	rig.runOutboxOn(t, deps)
	rig.awaitPublished(t, "the first event of an unheld role", first)
	firstKey := fmt.Sprintf("dispatch-%d", first.ID)
	firstKept := rig.keptCopyNamed(t, role, firstKey)

	// The listener's drain, having handed the first copy over, writes the cursor at the first
	// copy's sequence with no claim under way (the listener's half of this test): written here as
	// that drain writes it, a compare-and-swap of the cursor subject's first write.
	stored, err := rig.client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), 1)
	if err != nil || stored.Sequence == 0 {
		t.Fatalf("read the first copy on role %s's kept lane: %v", role, err)
	}
	body, err := json.Marshal(bus.KeptRoleCursor{Kept: stored.Sequence})
	if err != nil {
		t.Fatalf("encode the drain's cursor: %v", err)
	}
	if _, err := rig.client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), body, 0); err != nil {
		t.Fatalf("write role %s's drain cursor: %v", role, err)
	}
	drained, err := rig.client.ReadKeptRoleCursor(ctx, role)
	if err != nil || drained.Cursor.Kept != stored.Sequence || drained.Cursor.Claiming != 0 {
		t.Fatalf("role %s's drain cursor reads %+v (%v), want the first copy's sequence %d and no claim", role, drained, err, stored.Sequence)
	}

	second := rig.issueMessage(t, key, "9f2c6e18-40b7-4d35-8a91-5e07c3b8df42", "the issue's next event")
	rig.awaitPublished(t, "the issue's next event", second)
	secondKey := fmt.Sprintf("dispatch-%d", second.ID)
	var handed contracts.Envelope
	for handed.EventID != secondKey {
		handed = testwait.Receive(t, "a forward of "+secondKey+" to reach the holder on its agent subject", taken)
	}
	if handed.DedupeKey != contracts.RoleForwardDedupePrefix+secondKey {
		t.Fatalf("the holder was handed event %q under dedupe key %q, want the role forward of the kept %q", handed.EventID, handed.DedupeKey, secondKey)
	}
	if handed.KeptAt == nil {
		t.Fatal("the copy reached the holder with no kept_at, want the time the outbox kept it")
	}
	// The handover reads the cursor and leaves it alone: the drain stays its only writer, and both
	// copies stay on the lane for a holder that claims later.
	after, err := rig.client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatalf("read role %s's drain cursor after the handover: %v", role, err)
	}
	if after != drained {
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
