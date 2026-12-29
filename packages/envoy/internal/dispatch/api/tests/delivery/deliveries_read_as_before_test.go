//go:build testhooks

package delivery_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var readAsBeforeGolden = filepath.Join("../../testdata", "deliveries-read-as-before.json")

const readAsBeforeRewrite = "go -C packages/envoy test -count=1 -run '^TestTheDeliveriesOfACommentAndAMessageReadAsBefore$' ./internal/dispatch/api -update"

// TestTheDeliveriesOfACommentAndAMessageReadAsBefore holds what a comment mention's and a
// targeted message's delivery reads say for each outcome of the outcome table of
// dispatch://INFRA-7343's plan (v9, W4) that this build's senders produce, to the bytes recorded
// at the base, before the change that moves those sends to the outbox's relay. For each outcome
// row it drives a write to that outcome through a stand-in listener, waits until no attempt is
// pending (awaitNoPendingAttempt), and holds the row's deliveries as GET
// /api/v1/issues/{key}/comments and GET /api/v2/issues/{key}/comments read them, or as GET
// /api/v1/messages/{id} and GET /api/v2/messages/{id} do, and the actor and the payload of every
// comment.delivery or message.delivery receipt of the post. It holds too the comment create's
// 201 answer and the comment.created payload of a role: mention whose lookup the listener did not
// answer, and of a session: mention whose lookup pinned its session; the second answer is held
// through requireTheSessionMentionAnswerAsRecorded. The reads' mentions are not held. The file's
// Retry rows (readAsBeforeRetries), a Retry's whole 201 answer for each outcome, recorded at the
// base, are TestAMessageAndARetryAnswerTheOutcomeTheRelaySettled's to hold: a Retry's answer
// waits for the relay's settle notice, which this test's servers, relaying only in
// awaitNoPendingAttempt and hearing no notice (no testServerOptions.relay), never get.
//
// The outcome rows are driven with session: mentions and with role: mentions whose lookup the
// listener holds past the create's bound, so no row's outcome rests on a session the create's
// lookup pinned. Every comment is on an issue with no route, no claimant and no session credit,
// so no mention's resolution decides the comment's other routes (mentions_decide_routes).
//
// Rows of that table this build cannot produce, and so this test does not hold:
//   - a role_not_kept answer inside the role holder wait: the attempt stays pending for the
//     role's next holder, which is no settled outcome to read (the row past the wait is held);
//   - a transport failure that is a connection refused or reset, and an account token Dispatch
//     could not present: the first's text names the stand-in's address and the operating
//     system's words, which differ between runs, and every test server writes a live token file
//     (testEnvoyAccountTokenFile); the outage status, maybe_stored and the receipt timeout are
//     held;
//   - a mention an edit removed: no route of this build removes a comment_mentions row, so the
//     delivery sweep's settle of one (undeliverableMentionGone) has no write that leads to it;
//   - a document gone: this build's sweep cannot settle such an attempt, its owner being gone
//     (settleUndeliverable), so the attempt stays pending;
//   - an attempt a session's reply settled before its send: a session answers only an attempt
//     that names it, which is a pin the create's lookup made, and the head names no session on
//     an attempt until its relay sends it.
//
// Every value that differs between runs - an id, a time, an envelope Dispatch minted, an event id
// a write's answer names - is a placeholder of its own form, numbered within its entry
// (normalizeReadAsBefore, normalizeEventIDs), so a changed state, error text, field or field order
// still changes the entry. An attempt that its intent ended unsent also holds the intent's
// first_tried_at and stopped_at, which the base did not serve.
//
// `go -C packages/envoy test -count=1 -run '^TestTheDeliveriesOfACommentAndAMessageReadAsBefore$' ./internal/dispatch/api -update`
// writes the file without its Retry rows and with the create answer's recorded session_id null: both
// go back in by hand.
func TestTheDeliveriesOfACommentAndAMessageReadAsBefore(t *testing.T) {
	t.Parallel()
	steer := []string{"steer"}
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		"s-connected":              {Title: "connected", Capabilities: steer},
		"s-role-holder":            {Title: "role holder", Capabilities: steer},
		"s-no-receiver":            {Title: "no receiver", Capabilities: steer, Answer: apitest.ReadAsBeforeNoReceiver},
		"s-stopped":                {Title: "stopped", Capabilities: steer, Registry: apitest.ReadAsBeforeStopped, Answer: apitest.ReadAsBeforeAnswersStopped},
		"s-duplicate":              {Title: "duplicate", Capabilities: steer, Answer: apitest.ReadAsBeforeDuplicate},
		"s-duplicate-stopped":      {Title: "duplicate stopped", Capabilities: steer, Registry: apitest.ReadAsBeforeStopped, Answer: apitest.ReadAsBeforeDuplicateStopped},
		"s-kept":                   {Title: "kept", Capabilities: steer, Answer: apitest.ReadAsBeforeKept},
		"s-gone":                   {Title: "gone", Capabilities: steer, Registry: apitest.ReadAsBeforeGone},
		"s-vanished":               {Title: "vanished", Capabilities: steer, Answer: apitest.ReadAsBeforeNoLiveSession},
		"s-unkept":                 {Title: "unkept", Capabilities: steer, Answer: apitest.ReadAsBeforeRoleNotKept},
		"s-outage":                 {Title: "outage", Capabilities: steer, Answer: apitest.ReadAsBeforeOutage},
		"s-maybe-stored":           {Title: "maybe stored", Capabilities: steer, Answer: apitest.ReadAsBeforeMaybeStored},
		"s-mode-refused":           {Title: "mode refused", Capabilities: steer, Answer: apitest.ReadAsBeforeModeRefused},
		"s-btw-only":               {Title: "btw only", Capabilities: []string{"btw"}},
		"s-other":                  {Title: "other", Capabilities: steer, Answer: apitest.ReadAsBeforeOtherAnswer},
		"s-comment-deleted":        {Title: "comment deleted", Capabilities: steer},
		"s-superseded":             {Title: "superseded", Capabilities: steer},
		"s-message-deleted":        {Title: "message deleted", Capabilities: steer},
		"s-message-retried":        {Title: "message retried", Capabilities: steer, Answer: apitest.ReadAsBeforeOncePerKey},
		"s-connected-only-gone":    {Title: "connected only gone", Capabilities: steer, Registry: apitest.ReadAsBeforeGone},
		"s-connected-only-stopped": {Title: "connected only stopped", Capabilities: steer, Registry: apitest.ReadAsBeforeStopped, Answer: apitest.ReadAsBeforeAnswersStopped},
	}, map[string]string{
		"mention-holder": "s-role-holder", "message-holder": "s-role-holder",
		"mention-kept": "s-kept", "message-kept": "s-kept",
		"mention-unkept": "s-unkept", "message-unkept": "s-unkept",
	})
	rig := newReadAsBeforeRig(t, "GLD", listener, nil)
	var rows []readAsBeforeRow
	comment := func(name, target string) (string, *httptest.ResponseRecorder) {
		t.Helper()
		var id string
		var created *httptest.ResponseRecorder
		if strings.HasPrefix(target, "role:") {
			id, created = rig.UnansweredMention(t, name, target)
		} else {
			id, created = rig.Mention(t, name, target)
		}
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, comment: id})
		return id, created
	}
	message := func(name, session string, input map[string]any) {
		t.Helper()
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, message: rig.DirectMessage(t, name, session, input)})
	}
	roleMessage := func(name, target string) {
		t.Helper()
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, message: rig.IssueMessage(t, name, target)})
	}

	sessionMention, sessionAnswer := comment("a mention answered 200 connected", "session:s-connected")
	roleMention, roleAnswer := comment("a role mention whose holder answered 200 connected", "role:mention-holder")
	comment("a mention answered 200 no_receiver", "session:s-no-receiver")
	comment("a mention of a stopped session answered 200 stopped", "session:s-stopped")
	comment("a mention answered 200 duplicate", "session:s-duplicate")
	comment("a mention of a stopped session answered 200 duplicate", "session:s-duplicate-stopped")
	comment("a role mention answered 202 kept by the role-marked send", "role:mention-kept")
	comment("a mention of a session the listener has no record of, past the take-over window", "session:s-gone")
	comment("a mention whose send the listener answered 404 no live session, past the take-over window", "session:s-vanished")
	comment("a mention answered a listener outage 503, past the take-over window", "session:s-outage")
	comment("a mention answered 503 maybe_stored, past the take-over window", "session:s-maybe-stored")
	comment("a mention answered 403 for its delivery mode", "session:s-mode-refused")
	comment("a mention of a session that does not advertise its delivery mode", "session:s-btw-only")
	comment("a mention answered 400 by the listener", "session:s-other")

	{
		const name = "a role mention answered 404 role_not_kept past the role holder wait"
		release := listener.HoldLookups(t, apitest.ListenerLookupPath("role:mention-unkept"))
		id, _ := rig.Mention(t, name, "role:mention-unkept")
		testserver.AgeAttemptPastTheRoleHolderWait(t, rig.Database, "comment_deliveries", "comment_id", id)
		release()
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, comment: id})
	}
	{
		const name = "a mention whose comment was deleted before its send"
		release := listener.HoldLookups(t, apitest.ListenerLookupPath("session:s-comment-deleted"))
		id, _ := rig.Mention(t, name, "session:s-comment-deleted")
		rig.DeleteAs(t, "/api/v1/comments/"+id)
		release()
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, comment: id})
	}
	{
		const name = "a mention's older attempt whose mention a Retry's attempt delivered"
		const holder = "An earlier comment that holds the superseded session's lane."
		releaseLane := listener.Stall(t, holder, 0)
		rig.Mention(t, holder, "session:s-superseded")
		id, _ := rig.Mention(t, name, "session:s-superseded")
		retried := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/comments/"+id+"/deliveries",
			map[string]any{"delivery": "steer"}, "bob")
		if retried.Code != http.StatusCreated {
			t.Fatalf("retry the mention: status=%d body=%s", retried.Code, retried.Body.String())
		}
		releaseLane()
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, comment: id})
	}

	message("a direct message answered 200 connected", "s-connected", nil)
	roleMessage("a role message whose holder answered 200 connected", "role:message-holder")
	message("a direct message answered 200 no_receiver", "s-no-receiver", nil)
	message("a direct message to a stopped session answered 200 stopped", "s-stopped", nil)
	message("a direct message answered 200 duplicate", "s-duplicate", nil)
	message("a direct message to a stopped session answered 200 duplicate", "s-duplicate-stopped", nil)
	roleMessage("a role message answered 202 kept by the role-marked send", "role:message-kept")
	message("a direct message to a session the listener has no record of, queued by Dispatch itself", "s-gone", nil)
	message("a direct message whose send the listener answered 404 no live session, queued by Dispatch itself", "s-vanished", nil)
	message("a direct message asking for a running session the listener has no record of, past the take-over window",
		"s-connected-only-gone", map[string]any{"connected_only": true})
	message("a direct message answered a listener outage 503, past the take-over window", "s-outage", nil)
	message("a direct message answered 503 maybe_stored, past the take-over window", "s-maybe-stored", nil)
	message("a direct message answered 403 for its delivery mode", "s-mode-refused", nil)
	message("a direct message to a session that does not advertise its delivery mode", "s-btw-only", nil)
	message("a direct message asking for a running session answered 409 the session is stopped",
		"s-connected-only-stopped", map[string]any{"connected_only": true})
	message("a direct message answered 400 by the listener", "s-other", nil)

	{
		const name = "a role message answered 404 role_not_kept past the role holder wait"
		release := listener.HoldLookups(t, apitest.ListenerLookupPath("role:message-unkept"))
		answered := rig.IssueMessageInBackground(t, name, "role:message-unkept")
		id := rig.MessageWithFirstAttempt(t, name, false)
		testserver.AgeAttemptPastTheRoleHolderWait(t, rig.Database, "message_deliveries", "message_id", id)
		release()
		rig.RequireMessageCreated(t, name, id, testwait.Receive(t, "the message "+name+" to answer", answered))
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, message: id})
	}
	{
		const name = "an issue message deleted before its send"
		release := listener.HoldLookups(t, apitest.ListenerLookupPath("session:s-message-deleted"))
		answered := rig.IssueMessageInBackground(t, name, "session:s-message-deleted")
		id := rig.MessageWithFirstAttempt(t, name, false)
		rig.DeleteAs(t, "/api/v1/messages/"+id)
		release()
		rig.RequireMessageCreated(t, name, id, testwait.Receive(t, "the message "+name+" to answer", answered))
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, message: id})
	}
	{
		const name = "a message's older attempt sent after a Retry's attempt of the same mode landed"
		releaseFirst := listener.Stall(t, name, 1)
		answered := rig.IssueMessageInBackground(t, name, "session:s-message-retried")
		id := rig.MessageWithFirstAttempt(t, name, true)
		retried := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+id+"/deliveries",
			map[string]any{"delivery": "steer"}, "bob")
		if retried.Code != http.StatusCreated {
			t.Fatalf("retry the message: status=%d body=%s", retried.Code, retried.Body.String())
		}
		releaseFirst()
		rig.RequireMessageCreated(t, name, id, testwait.Receive(t, "the message "+name+" to answer", answered))
		rows = append(rows, readAsBeforeRow{name: name, rig: rig, message: id})
	}

	silentMessage := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		"s-silent": {Title: "silent", Capabilities: steer, Answer: apitest.ReadAsBeforeSilent},
	}, nil)
	messageTimeouts := newReadAsBeforeRig(t, "SIL", silentMessage, clocktest.New(time.Now()))
	{
		const name = "a direct message whose send the listener never answered, past the take-over window"
		answered := messageTimeouts.InBackground(t, http.MethodPost, "/api/v1/agents/s-silent/messages",
			map[string]any{"body": name, "delivery": "steer"})
		created := apitest.AnswerWhileCallsAreHeld(t, messageTimeouts.Clock, &silentMessage.Calls, answered)
		rows = append(rows, readAsBeforeRow{name: name, rig: messageTimeouts, message: messageTimeouts.CreatedMessage(t, name, created)})
	}
	silentMention := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		"s-silent": {Title: "silent", Capabilities: steer, Answer: apitest.ReadAsBeforeSilent},
	}, nil)
	mentionTimeouts := newReadAsBeforeRig(t, "SILM", silentMention, clocktest.New(time.Now()))
	{
		const name = "a mention whose send the listener never answered, past the take-over window"
		id, _ := mentionTimeouts.Mention(t, name, "session:s-silent")
		rows = append(rows, readAsBeforeRow{name: name, rig: mentionTimeouts, comment: id})
	}

	unconfigured := newReadAsBeforeRig(t, "OFF", nil, nil)
	{
		const name = "a mention on a server with no listener configured"
		id, _ := unconfigured.Mention(t, name, "session:s-nowhere")
		rows = append(rows, readAsBeforeRow{name: name, rig: unconfigured, comment: id})
	}
	{
		const name = "an issue message to a session on a server with no listener configured"
		rows = append(rows, readAsBeforeRow{name: name, rig: unconfigured, message: unconfigured.IssueMessage(t, name, "session:s-nowhere")})
	}

	for _, settled := range []*testserver.ReadAsBeforeRig{rig, messageTimeouts, mentionTimeouts, unconfigured} {
		awaitNoPendingAttempt(t, settled)
	}
	assertReadAsBeforeIntentStates(t, rows)

	var entries []readAsBeforeEntry
	reads := map[*testserver.ReadAsBeforeRig]apitest.ReadAsBeforeCommentReads{}
	for _, row := range rows {
		if _, read := reads[row.rig]; !read {
			reads[row.rig] = row.rig.CommentReads(t)
		}
		entries = append(entries, readAsBeforeEntry{name: row.name, bytes: encodeReadAsBefore(t, row.Read(t, reads[row.rig]))})
	}
	entries = append(entries,
		readAsBeforeEntry{
			name:  "the comment create's 201 answer for a role mention whose lookup the listener did not answer",
			bytes: encodeReadAsBefore(t, readAsBeforeShape{Row: "the comment create's 201 answer for a role mention whose lookup the listener did not answer", Body: roleAnswer.Body.Bytes()}),
		},
		readAsBeforeEntry{
			name:  "the comment.created payload of a role mention whose lookup the listener did not answer",
			bytes: encodeReadAsBefore(t, readAsBeforeShape{Row: "the comment.created payload of a role mention whose lookup the listener did not answer", Body: commentCreatedPayload(t, rig.Database, roleMention)}),
		},
		readAsBeforeEntry{
			name:  "the comment.created payload of a session mention whose lookup pinned its session",
			bytes: encodeReadAsBefore(t, readAsBeforeShape{Row: "the comment.created payload of a session mention whose lookup pinned its session", Body: commentCreatedPayload(t, rig.Database, sessionMention)}),
		},
		readAsBeforeEntry{
			name:    "the comment create's 201 answer for a session mention whose lookup pinned its session",
			bytes:   encodeReadAsBefore(t, readAsBeforeShape{Row: "the comment create's 201 answer for a session mention whose lookup pinned its session", Body: sessionAnswer.Body.Bytes()}),
			compare: requireTheSessionMentionAnswerAsRecorded,
		},
	)

	if *apitest.UpdateFixtures {
		var file bytes.Buffer
		file.WriteString("[\n")
		for index, entry := range entries {
			if index > 0 {
				file.WriteString(",\n")
			}
			file.WriteString("  ")
			file.Write(entry.bytes)
		}
		file.WriteString("\n]\n")
		if err := os.WriteFile(readAsBeforeGolden, file.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", readAsBeforeGolden)
		return
	}
	recorded, err := os.ReadFile(readAsBeforeGolden)
	if err != nil {
		t.Fatalf("read %s (%s writes it): %v", readAsBeforeGolden, readAsBeforeRewrite, err)
	}
	var held []json.RawMessage
	if err := json.Unmarshal(recorded, &held); err != nil {
		t.Fatalf("decode %s: %v", readAsBeforeGolden, err)
	}
	heldNames := make([]string, 0, len(held))
	byName := make(map[string][]byte, len(held))
	for _, raw := range held {
		var named struct {
			Row string `json:"row"`
		}
		if err := json.Unmarshal(raw, &named); err != nil {
			t.Fatalf("decode an entry of %s: %v", readAsBeforeGolden, err)
		}
		heldNames = append(heldNames, named.Row)
		byName[named.Row] = raw
	}
	gotNames := make([]string, 0, len(entries))
	for _, entry := range entries {
		gotNames = append(gotNames, entry.name)
	}
	expected := slices.DeleteFunc(slices.Clone(heldNames), func(name string) bool {
		return slices.ContainsFunc(readAsBeforeRetries(), func(retry readAsBeforeRetry) bool { return retry.name == name })
	})
	if len(expected) != len(heldNames)-len(readAsBeforeRetries()) {
		t.Fatalf("%s holds the rows %q, which lack a Retry row of %+v", readAsBeforeGolden, heldNames, readAsBeforeRetries())
	}
	if !slices.Equal(expected, gotNames) {
		t.Fatalf("%s holds the rows %q besides its Retry rows, and this run read the rows %q", readAsBeforeGolden, expected, gotNames)
	}
	for _, entry := range entries {
		if entry.compare != nil {
			entry.compare(t, byName[entry.name], entry.bytes)
			continue
		}
		if !bytes.Equal(byName[entry.name], entry.bytes) {
			t.Errorf("%q reads otherwise than %s recorded it at the base:\nrecorded: %s\nread:     %s",
				entry.name, readAsBeforeGolden, byName[entry.name], entry.bytes)
		}
	}
}

type readAsBeforeRetry struct {
	name    string
	session string
	mention bool
}

func readAsBeforeRetries() []readAsBeforeRetry {
	return []readAsBeforeRetry{
		{name: "a Retry's 201 answer for a mention answered 200 connected", session: "s-connected", mention: true},
		{name: "a Retry's 201 answer for a mention of a stopped session answered 200 stopped", session: "s-stopped", mention: true},
		{name: "a Retry's 201 answer for a mention of a session that does not advertise its delivery mode", session: "s-btw-only", mention: true},
		{name: "a Retry's 201 answer for a direct message answered 200 connected", session: "s-connected"},
		{name: "a Retry's 201 answer for a direct message to a stopped session answered 200 stopped", session: "s-stopped"},
		{name: "a Retry's 201 answer for a direct message to a session that does not advertise its delivery mode", session: "s-btw-only"},
	}
}

func awaitNoPendingAttempt(t *testing.T, rig *testserver.ReadAsBeforeRig) {
	t.Helper()
	if rig.Served == nil {
		t.Fatal("readAsBeforeRig has no server to relay delivery intents")
	}
	testserver.RequireRelay(t, rig.Served)
	outboxClock := clocktest.New(time.Now())
	deps := outbox.Deps{
		Store:   rig.Database,
		Broker:  events.NewBroker(),
		Listen:  rig.Database.Pool.Listener,
		Intents: api.ServerBackgroundForTest(rig.Served).RelayIntent,
		Clock:   outboxClock,
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(deps).Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-stopped
	})
	allPosts := slices.Concat(rig.Comments, rig.Messages)
	testwait.Until(t, "no delivery attempt or intent of the rig's posts to be pending", func() (string, bool) {
		if rig.Clock != nil {
			apitest.StepListenerWaits(rig.Clock, &rig.Listener.Calls)
		}
		if _, err := rig.Database.Pool.Exec(context.Background(), `
			update delivery_intents
			set created_at = created_at - interval '25 hours',
			    first_tried_at = first_tried_at - interval '25 hours',
			    next_attempt_at = now()
			where post_id = any($1::uuid[])
			  and state = 'pending'
			  and attempt_count >= 1
			  and next_attempt_at is not null
			  and created_at > now() - interval '24 hours'
		`, allPosts); err != nil {
			t.Fatalf("advance backed-off delivery intents: %v", err)
		}
		outboxClock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 {
				return now, false
			}
			return slices.MaxFunc(armed, func(a, b time.Time) int { return a.Compare(b) }), true
		})
		var pending, unattempted, pendingIntents int
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select
				(select count(*) from comment_deliveries where comment_id = any($1::uuid[]) and state = 'pending') +
				(select count(*) from message_deliveries where message_id = any($2::uuid[]) and state = 'pending'),
				(select count(*) from unnest($1::uuid[]) as c(id)
				 where not exists (select from comment_deliveries d where d.comment_id = c.id)) +
				(select count(*) from unnest($2::uuid[]) as m(id)
				 where not exists (select from message_deliveries d where d.message_id = m.id)),
				(select count(*) from delivery_intents where post_id = any($3::uuid[]) and state = 'pending')
		`, rig.Comments, rig.Messages, allPosts).Scan(&pending, &unattempted, &pendingIntents); err != nil {
			t.Fatalf("read the rig's pending attempts: %v", err)
		}
		return fmt.Sprintf("%d attempts pending, %d posts with no attempt, %d intents pending", pending, unattempted, pendingIntents),
			pending == 0 && unattempted == 0 && pendingIntents == 0
	})
}

func assertReadAsBeforeIntentStates(t *testing.T, rows []readAsBeforeRow) {
	t.Helper()
	wantStates := map[string][]string{
		"a mention answered 200 connected":                                                                       {model.IntentSent},
		"a role mention whose holder answered 200 connected":                                                     {model.IntentSent},
		"a mention answered 200 no_receiver":                                                                     {model.IntentSent},
		"a mention of a stopped session answered 200 stopped":                                                    {model.IntentQueued},
		"a mention answered 200 duplicate":                                                                       {model.IntentSent},
		"a mention of a stopped session answered 200 duplicate":                                                  {model.IntentQueued},
		"a role mention answered 202 kept by the role-marked send":                                               {model.IntentKept},
		"a mention of a session the listener has no record of, past the take-over window":                        {model.IntentFailed},
		"a mention whose send the listener answered 404 no live session, past the take-over window":              {model.IntentFailed},
		"a mention answered a listener outage 503, past the take-over window":                                    {model.IntentFailed},
		"a mention answered 503 maybe_stored, past the take-over window":                                         {model.IntentFailed},
		"a mention answered 403 for its delivery mode":                                                           {model.IntentFailed},
		"a mention of a session that does not advertise its delivery mode":                                       {model.IntentFailed},
		"a mention answered 400 by the listener":                                                                 {model.IntentFailed},
		"a role mention answered 404 role_not_kept past the role holder wait":                                    {model.IntentFailed},
		"a mention whose comment was deleted before its send":                                                    {model.IntentFailed},
		"a mention's older attempt whose mention a Retry's attempt delivered":                                    {model.IntentRefused, model.IntentSent},
		"a direct message answered 200 connected":                                                                {model.IntentSent},
		"a role message whose holder answered 200 connected":                                                     {model.IntentSent},
		"a direct message answered 200 no_receiver":                                                              {model.IntentSent},
		"a direct message to a stopped session answered 200 stopped":                                             {model.IntentQueued},
		"a direct message answered 200 duplicate":                                                                {model.IntentSent},
		"a direct message to a stopped session answered 200 duplicate":                                           {model.IntentQueued},
		"a role message answered 202 kept by the role-marked send":                                               {model.IntentKept},
		"a direct message to a session the listener has no record of, queued by Dispatch itself":                 {model.IntentQueued},
		"a direct message whose send the listener answered 404 no live session, queued by Dispatch itself":       {model.IntentQueued},
		"a direct message asking for a running session the listener has no record of, past the take-over window": {model.IntentFailed},
		"a direct message answered a listener outage 503, past the take-over window":                             {model.IntentFailed},
		"a direct message answered 503 maybe_stored, past the take-over window":                                  {model.IntentFailed},
		"a direct message answered 403 for its delivery mode":                                                    {model.IntentFailed},
		"a direct message to a session that does not advertise its delivery mode":                                {model.IntentFailed},
		"a direct message asking for a running session answered 409 the session is stopped":                      {model.IntentFailed},
		"a direct message answered 400 by the listener":                                                          {model.IntentFailed},
		"a role message answered 404 role_not_kept past the role holder wait":                                    {model.IntentFailed},
		"an issue message deleted before its send":                                                               {model.IntentFailed},
		"a message's older attempt sent after a Retry's attempt of the same mode landed":                         {model.IntentSent, model.IntentSent},
		"a direct message whose send the listener never answered, past the take-over window":                     {model.IntentFailed},
		"a mention whose send the listener never answered, past the take-over window":                            {model.IntentFailed},
		"a mention on a server with no listener configured":                                                      {model.IntentFailed},
		"an issue message to a session on a server with no listener configured":                                  {model.IntentFailed},
	}
	for _, row := range rows {
		want, ok := wantStates[row.name]
		if !ok {
			t.Errorf("no expected delivery_intents.state declared for row %q", row.name)
			continue
		}
		postID := row.comment
		if postID == "" {
			postID = row.message
		}
		intents := testserver.IntentsOf(t, row.rig.Database, postID)
		got := make([]string, len(intents))
		for i, intent := range intents {
			got[i] = intent.State
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q: delivery_intents.state = %v, want %v", row.name, got, want)
		}
	}
}

func requireTheSessionMentionAnswerAsRecorded(t *testing.T, recorded, read []byte) {
	t.Helper()
	at := bytes.Index(recorded, []byte(`"deliveries":`))
	if at < 0 {
		t.Fatalf("%s holds no deliveries member in the session mention answer", readAsBeforeGolden)
	}
	want := append(append([]byte(nil), recorded[:at]...),
		bytes.Replace(recorded[at:], []byte(`"session_id": "s-connected"`), []byte(`"session_id": null`), 1)...)
	if !bytes.Equal(want, read) {
		t.Errorf("the comment create's 201 answer for a session mention reads otherwise than %s recorded it at the base (with deliveries[].session_id null):\nwant: %s\nread: %s",
			readAsBeforeGolden, want, read)
	}
}

type readAsBeforeRow struct {
	name             string
	rig              *testserver.ReadAsBeforeRig
	comment, message string
}

type readAsBeforeDeliveries struct {
	Row      string            `json:"row"`
	V1       json.RawMessage   `json:"v1_deliveries"`
	V2       json.RawMessage   `json:"v2_deliveries"`
	Receipts []json.RawMessage `json:"receipts"`
}

type readAsBeforeShape struct {
	Row  string          `json:"row"`
	Body json.RawMessage `json:"body"`
}

type readAsBeforeEntry struct {
	name    string
	bytes   []byte
	compare func(t *testing.T, recorded, read []byte)
}

func (row readAsBeforeRow) Read(t *testing.T, reads apitest.ReadAsBeforeCommentReads) readAsBeforeDeliveries {
	t.Helper()
	entry := readAsBeforeDeliveries{Row: row.name}
	if row.comment != "" {
		entry.V1, entry.V2 = reads.V1[row.comment], reads.V2[row.comment]
		if entry.V1 == nil || entry.V2 == nil {
			t.Fatalf("%s: comment %s is missing from the issue's comment lists", row.name, row.comment)
		}
		entry.Receipts = readAsBeforeReceipts(t, row.rig.Database, "comment.delivery", "comment_id", row.comment)
		return entry
	}
	entry.V1 = apitest.ReadDecoded[struct {
		Message struct {
			Deliveries json.RawMessage `json:"deliveries"`
		} `json:"message"`
	}](t, row.rig.Handler, "/api/v1/messages/"+row.message).Message.Deliveries
	entry.V2 = apitest.ReadDecoded[struct {
		Deliveries json.RawMessage `json:"deliveries"`
	}](t, row.rig.Handler, "/api/v2/messages/"+row.message).Deliveries
	entry.Receipts = readAsBeforeReceipts(t, row.rig.Database, "message.delivery", "message_id", row.message)
	return entry
}

func readAsBeforeReceipts(t *testing.T, database *store.Store, eventType, field, id string) []json.RawMessage {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select jsonb_build_object('actor', actor, 'payload', payload)::text from events
		where type = $1 and payload ->> $2 = $3
		order by (payload ->> 'attempt')::int, id
	`, eventType, field, id)
	if err != nil {
		t.Fatalf("read the %s receipts of %s: %v", eventType, id, err)
	}
	payloads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (json.RawMessage, error) {
		var payload string
		err := row.Scan(&payload)
		return json.RawMessage(payload), err
	})
	if err != nil {
		t.Fatalf("read the %s receipts of %s: %v", eventType, id, err)
	}
	return append([]json.RawMessage{}, payloads...)
}

func commentCreatedPayload(t *testing.T, database *store.Store, commentID string) json.RawMessage {
	t.Helper()
	var payload string
	if err := database.Pool.QueryRow(context.Background(), `
		select payload::text from events where type = 'comment.created' and payload ->> 'id' = $1
	`, commentID).Scan(&payload); err != nil {
		t.Fatalf("read the comment.created payload of %s: %v", commentID, err)
	}
	return json.RawMessage(payload)
}

func encodeReadAsBefore(t *testing.T, entry any) []byte {
	t.Helper()
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("  ", "  ")
	if err := encoder.Encode(entry); err != nil {
		t.Fatalf("encode a golden entry: %v", err)
	}
	return normalizeEventIDs(normalizeReadAsBefore(bytes.TrimSuffix(encoded.Bytes(), []byte("\n"))))
}

var (
	readAsBeforeEventIDs = regexp.MustCompile(`"event_ids": \[([^\]]*)\]`)
	readAsBeforeNumber   = regexp.MustCompile(`\d+`)
)

func normalizeEventIDs(encoded []byte) []byte {
	places := map[string]int{}
	return readAsBeforeEventIDs.ReplaceAllFunc(encoded, func(list []byte) []byte {
		return readAsBeforeNumber.ReplaceAllFunc(list, func(id []byte) []byte {
			place, seen := places[string(id)]
			if !seen {
				place = len(places) + 1
				places[string(id)] = place
			}
			return fmt.Appendf(nil, "%d", place)
		})
	})
}

var readAsBeforeVarying = regexp.MustCompile(`([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})` +
	`|\b([0-9a-f]{32})\b` +
	`|(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))`)

var readAsBeforeVaryingKinds = []string{1: "uuid", 2: "envelope", 3: "time"}

func normalizeReadAsBefore(encoded []byte) []byte {
	epoch := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	placeholders := map[string]string{}
	counts := map[string]int{}
	var normalized []byte
	last := 0
	for _, match := range readAsBeforeVarying.FindAllSubmatchIndex(encoded, -1) {
		for group := 1; group < len(readAsBeforeVaryingKinds); group++ {
			start, end := match[2*group], match[2*group+1]
			if start < 0 {
				continue
			}
			kind, value := readAsBeforeVaryingKinds[group], string(encoded[start:end])
			stand, known := placeholders[kind+" "+value]
			if !known {
				counts[kind]++
				switch kind {
				case "uuid":
					stand = fmt.Sprintf("00000000-0000-4000-8000-%012d", counts[kind])
				case "envelope":
					stand = fmt.Sprintf("%032d", counts[kind])
				default:
					stand = epoch.Add(time.Duration(counts[kind]) * time.Second).Format(time.RFC3339)
				}
				placeholders[kind+" "+value] = stand
			}
			normalized = append(normalized, encoded[last:start]...)
			normalized = append(normalized, stand...)
			last = end
			break
		}
	}
	return append(normalized, encoded[last:]...)
}

func newReadAsBeforeRig(t *testing.T, project string, listener *apitest.ReadAsBeforeListener, fake *clocktest.Fake) *testserver.ReadAsBeforeRig {
	t.Helper()
	options := testserver.TestServerOptions{}
	if listener != nil {
		options.EnvoyURL = listener.Url
		if fake == nil {
			options.EnvoyTimeout = apitest.PastAnyRun
		} else {
			listener.Calls.On(fake)
		}
	}
	if fake != nil {
		options.Clock = fake
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	issue := apitest.CreateInteractionIssue(t, handler, project, "Deliveries read as before", "before")
	return &testserver.ReadAsBeforeRig{Handler: handler, Database: database, Served: served, Listener: listener, Clock: fake, Issue: issue.Key}
}
