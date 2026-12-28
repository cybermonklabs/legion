package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Neither route validation, a role's name nor a follow bounds an addressee's length. A session's
// update notifies nobody, so only a comment exercises the route arm for an oversized stored address.
func TestARecipientWithinItsBoundGetsItsRowAndCopyAndOnePastItHoldsNothingBack(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), where the test server's broker warns.
	published := &recordingOutboxPublisher{}
	handler, database, _ := newTestServer(t, testServerOptions{outboxPublisher: published, relay: true})
	issue := createInteractionIssue(t, handler, "TEST", "A route past the bound", "A spec")
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	comment := func(body map[string]any) string {
		t.Helper()
		commented := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", body, "alice")
		if commented.Code != http.StatusCreated {
			t.Fatalf("a person's comment on the issue: status=%d body=%s, with the errors %.2000q",
				commented.Code, strings.TrimSpace(commented.Body.String()), logs.Lines("level=ERROR"))
		}
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, commented).ID
	}
	routeTo := func(route string) {
		t.Helper()
		if patched := sessionRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
			"route": route, "actor": sessionActor(),
		}); patched.Code != http.StatusOK {
			t.Fatalf("a session routes the issue: status=%d body=%s", patched.Code, patched.Body.String())
		}
	}
	commentOn := func(route string) int64 {
		t.Helper()
		routeTo(route)
		return boundEventOf(t, database, "comment.created", comment(map[string]any{"body": "Who reads this?"}))
	}

	route := "session:" + randText(3000)
	event := commentOn(route)
	if reasons := recordedReasons(t, database, event); slices.Contains(reasons, model.RecipientReasonRoute) {
		t.Errorf("the comment's event records rows of the reasons %v, want no row of its route", reasons)
	}
	requireNoSessionPastTheBound(t, database)
	requireOneLeftOutWarning(t, logs, event, model.RecipientReasonRoute, strings.TrimPrefix(route, "session:"))

	for _, session := range []struct {
		bytes    int
		recorded bool
	}{{native.NativeSessionIDMaxBytes, true}, {native.NativeSessionIDMaxBytes + 1, false}} {
		id := randText(session.bytes)
		event := commentOn("session:" + id)
		if reasons := recordedReasons(t, database, event); slices.Contains(reasons, model.RecipientReasonRoute) != session.recorded {
			t.Errorf("routed to a session of %d bytes, the comment's event records rows of the reasons %v, want its route's %t",
				session.bytes, reasons, session.recorded)
		}
		if !session.recorded {
			requireOneLeftOutWarning(t, logs, event, model.RecipientReasonRoute, id)
		} else if lines := leftOutWarnings(logs, event); len(lines) != 0 {
			t.Errorf("a session of %d bytes gets its row, and the log names it left out: %.300q", session.bytes, lines)
		}
	}
	requireNoSessionPastTheBound(t, database)

	follower, longFollower := randText(native.NativeSessionIDMaxBytes), randText(native.NativeSessionIDMaxBytes+1)
	ask := createChangeableAsk(t, handler, issue.Key)
	for _, session := range []string{follower, longFollower} {
		if followed := sessionRequest(t, handler, http.MethodPut, "/api/v1/asks/"+ask.ID+"/followers/"+session, map[string]any{
			"actor": map[string]any{"kind": "session", "id": session},
		}); followed.Code != http.StatusNoContent {
			t.Fatalf("a session of %d bytes follows the ask: status=%d body=%.300s", len(session), followed.Code, followed.Body.String())
		}
	}
	routeTo("session:" + randText(32))
	reply := comment(map[string]any{"body": "Which pool size do you need?", "ask_id": ask.ID})
	replied := boundEventOf(t, database, "comment.created", reply)
	if reason := recordedReasonOf(t, database, replied, model.RecipientKindSession, follower); reason != model.RecipientReasonFollower {
		t.Errorf("the reply's event records the follower of %d bytes with the reason %q, want %q", len(follower), reason, model.RecipientReasonFollower)
	}
	requireNoSessionPastTheBound(t, database)
	requireOneLeftOutWarning(t, logs, replied, model.RecipientReasonFollower, longFollower)
	testwait.Until(t, "the outbox to publish the reply's event", func() (published, done bool) {
		if err := database.Pool.QueryRow(t.Context(), `select published_at is not null from events where id = $1`, replied).Scan(&published); err != nil {
			t.Fatalf("read whether event %d is published: %v", replied, err)
		}
		return published, published
	})
	if _, sent := published.copiesOf(t, "comment.created", reply)[contracts.LegacyAgentSubject(follower)]; !sent {
		t.Errorf("the reply was handed on no copy to the follower of %d bytes", len(follower))
	}
	answers := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/"+follower+"/answers", nil, "alice")
	if answers.Code != http.StatusOK {
		t.Fatalf("read the answers of the follower of %d bytes: status=%d body=%.300s", len(follower), answers.Code, answers.Body.String())
	}
	if listed := decodeBody[displaymodel.SessionAnswersResponse](t, answers); listed.Total != 1 || len(listed.Items) != 1 ||
		listed.Items[0].ID != reply || listed.Items[0].Relation != model.SessionAnswerRelationRepliedOnYourAsk {
		t.Errorf("the follower's answers hold %d item(s) %+v, want the reply %s on the ask it follows", listed.Total, listed.Items, reply)
	}
}

// leftOutWarnings are the log's warnings of an addressee that event gets no row for.
func leftOutWarnings(logs *logtest.Buffer, event int64) []string {
	var lines []string
	for line := range strings.Lines(logs.Lines("level=WARN")) {
		if strings.Contains(line, "event_id="+strconv.FormatInt(event, 10)+" ") && strings.Contains(line, " bytes=") {
			lines = append(lines, line)
		}
	}
	return lines
}

// requireOneLeftOutWarning holds the log to one warning of event's left-out session, which gives the
// reason it goes there and the id's length, and not the id.
func requireOneLeftOutWarning(t *testing.T, logs *logtest.Buffer, event int64, reason, session string) {
	t.Helper()
	lines := leftOutWarnings(logs, event)
	if len(lines) != 1 {
		t.Fatalf("the log holds %d warnings of a session event %d leaves out, want one: %.600q", len(lines), event, lines)
	}
	for _, attribute := range []string{"reason=" + reason, "bytes=" + strconv.Itoa(len(session))} {
		if !strings.Contains(lines[0], attribute) {
			t.Errorf("the warning %.300q does not hold %s", lines[0], attribute)
		}
	}
	if strings.Contains(lines[0], session[:64]) {
		t.Errorf("the warning %.300q holds the session's id", lines[0])
	}
}

// longRoles drives an issue's events to its route's role through a real outbox, its stream and
// its kept lanes.
type longRoles struct {
	handler  http.Handler
	database *store.Store
	client   *bus.Client
	issue    string
	logs     *logtest.Buffer
	// held resolves every role to one live holder, and unheld to none.
	held, unheld outbox.Deps
}

func newLongRoles(t *testing.T) *longRoles {
	t.Helper()
	_, url := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect the bus client: %v", err)
	}
	testcleanup.Add(t, func() { bustest.Close(t, client) })
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	rig := &longRoles{handler: handler, database: database, client: client, logs: &logtest.Buffer{},
		issue: createInteractionIssue(t, handler, "TEST", "A role past the subject bound", "A spec").Key}
	rig.held = outbox.Deps{
		Store: database, Publisher: client, Broker: deps.Events, Listen: database.Pool.Listener,
		RoleClaims: claimedRole{}, Sessions: claimedRole{}, KeptLanes: client, Intents: served.background().RelayIntent,
		QueueSystemComment: served.background().QueueSystemComment,
		Logger:             slog.New(slog.NewTextHandler(rig.logs, nil)),
	}
	rig.unheld = rig.held
	holders := roles.NewBuckets(client, roles.Windows{})
	rig.unheld.RoleClaims, rig.unheld.Sessions = holders, holders
	return rig
}

func (rig *longRoles) routeTo(t *testing.T, role string) {
	t.Helper()
	if patched := sessionRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+rig.issue, map[string]any{
		"route": "role:" + role, "actor": sessionActor(),
	}); patched.Code != http.StatusOK {
		t.Fatalf("a session routes the issue to a role of %d bytes: status=%d body=%.300s", len(role), patched.Code, patched.Body.String())
	}
}

// comment is the event of a person's comment on the issue.
func (rig *longRoles) comment(t *testing.T) int64 {
	t.Helper()
	commented := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{"body": "Who reads this?"}, "alice")
	if commented.Code != http.StatusCreated {
		t.Fatalf("a person's comment on the issue: status=%d body=%.300s", commented.Code, commented.Body.String())
	}
	return boundEventOf(t, rig.database, "comment.created", decodeBody[struct {
		ID string `json:"id"`
	}](t, commented).ID)
}

// childAdded is the event the issue gets where an agent moves another issue under it, which
// notifies its route.
func (rig *longRoles) childAdded(t *testing.T) int64 {
	t.Helper()
	created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "A child an agent moves", "spec": "A spec",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue to move: status=%d body=%.300s", created.Code, created.Body.String())
	}
	child := decodeBody[struct {
		Key string `json:"key"`
	}](t, created)
	if moved := sessionRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{
		"parent": rig.issue, "actor": sessionActor(),
	}); moved.Code != http.StatusOK {
		t.Fatalf("a session moves an issue under the issue: status=%d body=%.300s", moved.Code, moved.Body.String())
	}
	var event int64
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select id from events where issue_key = $1 and type = 'child.added' and actor->>'kind' = 'session'
	`, rig.issue).Scan(&event); err != nil {
		t.Fatalf("read the issue's event of the agent's child: %v", err)
	}
	return event
}

func (rig *longRoles) runOutbox(t *testing.T, deps outbox.Deps, what string, done func() (string, bool)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(deps).Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the outbox to stop once cancelled", stopped)
	}()
	testwait.Until(t, what, done)
}

func (rig *longRoles) publish(t *testing.T, deps outbox.Deps, events ...int64) {
	t.Helper()
	rig.runOutbox(t, deps, fmt.Sprintf("the outbox to publish the events %v", events), func() (string, bool) {
		var left int
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select count(*) from events where id = any($1) and published_at is null`, events).Scan(&left); err != nil {
			t.Fatalf("read the unpublished events: %v", err)
		}
		return fmt.Sprintf("%d unpublished", left), left == 0
	})
}

// copies is every copy of event the stream holds on subject.
func (rig *longRoles) copies(t *testing.T, subject string, event int64) []bus.StoredMessage {
	t.Helper()
	ctx := testwait.Context(t)
	var copies []bus.StoredMessage
	for seq := uint64(1); ; {
		stored, err := rig.client.NextStoredMessage(ctx, subject, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return copies
		}
		if err != nil {
			t.Fatalf("read the stream after %d: %v", seq, err)
		}
		if rig.envelope(t, stored).SourceEventID == strconv.FormatInt(event, 10) {
			copies = append(copies, stored)
		}
		seq = stored.Sequence + 1
	}
}

func (rig *longRoles) envelope(t *testing.T, stored bus.StoredMessage) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatalf("decode the copy at %d: %v", stored.Sequence, err)
	}
	return item
}

// recorded is whether event's record names subject reached, and whether it names it refused.
func (rig *longRoles) recorded(t *testing.T, event int64, subject string) (reached, refused bool) {
	t.Helper()
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select $2 = any(published_destinations), coalesce(refused_destinations ? $2, false) from events where id = $1
	`, event, subject).Scan(&reached, &refused); err != nil {
		t.Fatalf("read event %d's record: %v", event, err)
	}
	return reached, refused
}

// expireKeptCopy stores the listener's notice that role's kept copy of event expired.
func (rig *longRoles) expireKeptCopy(t *testing.T, role string, event int64) {
	t.Helper()
	copies := rig.copies(t, bus.KeptRoleSubject(role), event)
	if len(copies) != 1 {
		t.Fatalf("the lane of the role of %d bytes holds %d copies of event %d, want one", len(role), len(copies), event)
	}
	item := rig.envelope(t, copies[0])
	if err := rig.client.PublishKeptCopyExpiry(testwait.Context(t), bus.KeptCopyExpiry{
		EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role,
		Attempt:   bus.KeptCopyAttempt(copies[0].MsgID, item.DedupeKey, role),
		DedupeKey: item.DedupeKey, Sequence: copies[0].Sequence,
		KeptAt: copies[0].Time.UnixMilli(), DroppedAt: copies[0].Time.Add(time.Hour).UnixMilli(),
	}); err != nil {
		t.Fatalf("store the expiry notice of the kept copy: %v", err)
	}
}

func (rig *longRoles) expiries(t *testing.T, event int64) int {
	t.Helper()
	var count int
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select count(*) from outbox_role_copy_expiries where event_id = $1`, event).Scan(&count); err != nil {
		t.Fatalf("count the expiries of event %d: %v", event, err)
	}
	return count
}

// A role's name has no bound, so its subject can be longer than events_person_words_destinations
// takes (model.MaxRoleSubjectBytes). Such a role gets its row and its copy, its subject alone stays
// out of the published_destinations of a person's event, and nothing waits behind it: a repeat of
// the batch gives the holder no second copy, the owner's next event goes out, and the notice that
// its kept copy expired is passed over and leaves the next role's notice handled.
func TestARolePastTheSubjectBoundGetsItsCopyAndHoldsNothingBack(t *testing.T) {
	t.Parallel()
	rig := newLongRoles(t)
	holder := contracts.LegacyAgentSubject("role-holder")
	for _, tc := range []struct {
		name     string
		bytes    int
		recorded bool
	}{
		{"a role whose subject is at the bound", model.MaxRoleSubjectBytes - len(contracts.RoleTopicPrefix), true},
		{"a role whose subject is a byte past it", model.MaxRoleSubjectBytes - len(contracts.RoleTopicPrefix) + 1, false},
		{"a role of 3,000 bytes", 3000, false},
	} {
		role := randText(tc.bytes)
		subject := contracts.RoleTopicPrefix + role
		rig.routeTo(t, role)
		event := rig.comment(t)
		if reason := recordedReasonOf(t, rig.database, event, model.RecipientKindRole, role); reason != model.RecipientReasonRoute {
			t.Errorf("%s: the comment's event records the role with the reason %q, want %q", tc.name, reason, model.RecipientReasonRoute)
		}
		rig.publish(t, rig.held, event)
		if copies := rig.copies(t, holder, event); len(copies) != 1 {
			t.Errorf("%s: the holder has %d copies of the comment's event, want one", tc.name, len(copies))
		}
		if reached, _ := rig.recorded(t, event, subject); reached != tc.recorded {
			t.Errorf("%s: the comment's event records the role's subject: %t, want %t", tc.name, reached, tc.recorded)
		}
		warnings := leftOutWarnings(rig.logs, event)
		if tc.recorded {
			if len(warnings) != 0 {
				t.Errorf("%s: the log names the recorded subject left out: %.300q", tc.name, warnings)
			}
			continue
		}
		if len(warnings) != 1 || !strings.Contains(warnings[0], "reason="+model.RecipientReasonRoute) ||
			!strings.Contains(warnings[0], "bytes="+strconv.Itoa(len(subject))) || strings.Contains(warnings[0], role[:64]) {
			t.Errorf("%s: the log holds the warnings %.600q, want one that gives the reason and the length and not the name", tc.name, warnings)
		}

		// A process that dies between the stream's answers and its record leaves the event as it was
		// read, and the next one sends every copy again.
		if _, err := rig.database.Pool.Exec(t.Context(), `
			update events set published_at = null, next_attempt_at = null, published_destinations = '{}' where id = $1
		`, event); err != nil {
			t.Fatalf("leave the event as a batch that never recorded it: %v", err)
		}
		next := rig.comment(t)
		rig.publish(t, rig.held, event, next)
		for _, sent := range []int64{event, next} {
			if copies := rig.copies(t, holder, sent); len(copies) != 1 {
				t.Errorf("%s: after the repeated batch the holder has %d copies of event %d, want one", tc.name, len(copies), sent)
			}
		}
	}

	long, other := randText(3000), "the-next-role"
	rig.routeTo(t, long)
	persons, agents := rig.comment(t), rig.childAdded(t)
	rig.publish(t, rig.unheld, persons, agents)
	if reached, _ := rig.recorded(t, agents, contracts.RoleTopicPrefix+long); !reached {
		t.Error("the agent's event, which the bounded index does not hold, does not record the role's subject")
	}
	rig.expireKeptCopy(t, long, persons)
	rig.expireKeptCopy(t, long, agents)
	rig.routeTo(t, other)
	last := rig.comment(t)
	rig.publish(t, rig.unheld, last)
	rig.expireKeptCopy(t, other, last)
	rig.runOutbox(t, rig.unheld, "the outbox to handle the next role's expiry notice", func() (string, bool) {
		handled := rig.expiries(t, last)
		return fmt.Sprintf("%d expiries recorded", handled), handled == 1
	})
	for _, event := range []int64{persons, agents} {
		if recorded := rig.expiries(t, event); recorded != 0 {
			t.Errorf("the long role's notice of event %d recorded %d expiries, want it passed over", event, recorded)
		}
	}

	// Past NATS's own limit on a subject no lookup or keep can name the role, which refuses it for
	// good.
	unsendable := randText(contracts.SubjectMaxBytes + 100)
	rig.routeTo(t, unsendable)
	refused := rig.comment(t)
	rig.routeTo(t, other)
	after := rig.comment(t)
	rig.publish(t, rig.unheld, refused, after)
	if reached, refused := rig.recorded(t, refused, contracts.RoleTopicPrefix+unsendable); reached || !refused {
		t.Errorf("a role no subject can name reads reached: %t and refused: %t, want it refused for good", reached, refused)
	}
	if copies := rig.copies(t, bus.KeptRoleSubject(other), after); len(copies) != 1 {
		t.Errorf("the next role's lane has %d copies of the owner's next event, want one", len(copies))
	}
}

// An answer's parties are the references its text cites, and a party's target id, its name, is at
// most text.MaxTargetBytes, so the longest role an answer can name gets its row.
func TestAnAnswerNamingTheLongestRoleItsTextCanCiteRecordsItsRow(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "An answer party at the bound", "A spec")
	ask := createChangeableAsk(t, handler, issue.Key)
	role := randText(text.MaxTargetBytes)
	answerWithText(t, handler, ask.ID, "Ship it. [@Long](dispatch://role/"+role+") confirms.", nil)
	if recorded := answeredParties(t, database, ask.ID); len(recorded) != 1 || !slices.Equal(recorded[0].targets, []string{"role:" + role}) {
		t.Fatalf("the answer records the parties %.300v, want the role of %d bytes it names", recorded, len(role))
	}
	event := boundEventOf(t, database, "ask.answered", ask.ID)
	if reasons := recordedReasons(t, database, event); !slices.Contains(reasons, model.RecipientReasonAnswerParty) {
		t.Errorf("the answer's event records rows of the reasons %v, want its party's", reasons)
	}
}

func boundEventOf(t *testing.T, database *store.Store, eventType, id string) int64 {
	t.Helper()
	var event int64
	var marked bool
	if err := database.Pool.QueryRow(context.Background(), `
		select e.id, exists (select 1 from event_recipients_written w where w.event_id = e.id)
		from events e where e.type = $1 and e.payload->>'id' = $2
	`, eventType, id).Scan(&event, &marked); err != nil {
		t.Fatalf("read the %s event of %s: %v", eventType, id, err)
	}
	if !marked {
		t.Fatalf("the %s event %d holds no mark, want the write's", eventType, event)
	}
	return event
}

func recordedReasons(t *testing.T, database *store.Store, event int64) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select reason from event_recipients where event_id = $1 order by place`, event)
	if err != nil {
		t.Fatalf("read the rows of event %d: %v", event, err)
	}
	defer rows.Close()
	var reasons []string
	for rows.Next() {
		var reason string
		if err := rows.Scan(&reason); err != nil {
			t.Fatalf("read a row of event %d: %v", event, err)
		}
		reasons = append(reasons, reason)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows of event %d: %v", event, err)
	}
	return reasons
}

func recordedReasonOf(t *testing.T, database *store.Store, event int64, kind, addressee string) string {
	t.Helper()
	var reason string
	err := database.Pool.QueryRow(context.Background(), `
		select reason from event_recipients where event_id = $1 and addressee_kind = $2 and addressee = $3
	`, event, kind, addressee).Scan(&reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("read the row of event %d for the %s of %d bytes: %v", event, kind, len(addressee), err)
	}
	return reason
}

func requireNoSessionPastTheBound(t *testing.T, database *store.Store) {
	t.Helper()
	var long int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from event_recipients where addressee_kind = $1 and octet_length(addressee) > $2`,
		model.RecipientKindSession, native.NativeSessionIDMaxBytes).Scan(&long); err != nil {
		t.Fatalf("count the sessions past the bound: %v", err)
	}
	if long != 0 {
		t.Errorf("event_recipients holds %d session row(s) past the %d-byte bound, want none", long, native.NativeSessionIDMaxBytes)
	}
}

func awaitOutboxSettled(t *testing.T, database *store.Store, issueKey, commentID string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the outbox to publish every event of %s and settle every copy of %s (unpublished, unsettled)", issueKey, commentID), func() ([2]int, bool) {
		var unpublished, unsettled int
		if err := database.Pool.QueryRow(context.Background(), `
			select (select count(*) from events where issue_key = $1 and published_at is null),
			       (select count(*) from comment_fallback_copies where comment_id = $2 and settled_at is null)
		`, issueKey, commentID).Scan(&unpublished, &unsettled); err != nil {
			t.Fatalf("count the outbox's work on %s: %v", issueKey, err)
		}
		return [2]int{unpublished, unsettled}, unpublished == 0 && unsettled == 0
	})
}
