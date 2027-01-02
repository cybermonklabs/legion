//go:build testhooks

package writes_test

import (
	"context"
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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Neither route validation nor a role's name bounds an addressee's length, and a stored follower can
// have a longer id than a new one may. A session's update notifies nobody, so only a comment
// exercises the route arm for an oversized stored address.
func TestARecipientWithinItsBoundGetsItsRowAndCopyAndOnePastItHoldsNothingBack(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), where the test server's broker warns.
	published := &apitest.RecordingOutboxPublisher{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{OutboxPublisher: published, Relay: true})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A route past the bound", "A spec")
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	comment := func(body map[string]any) string {
		t.Helper()
		commented := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", body, "alice")
		if commented.Code != http.StatusCreated {
			t.Fatalf("a person's comment on the issue: status=%d body=%s, with the errors %.2000q",
				commented.Code, strings.TrimSpace(commented.Body.String()), logs.Lines("level=ERROR"))
		}
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, commented).ID
	}
	routeTo := func(route string) {
		t.Helper()
		if patched := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
			"route": route, "actor": apitest.SessionActor(),
		}); patched.Code != http.StatusOK {
			t.Fatalf("a session routes the issue: status=%d body=%s", patched.Code, patched.Body.String())
		}
	}
	commentOn := func(route string) int64 {
		t.Helper()
		routeTo(route)
		return boundEventOf(t, database, "comment.created", comment(map[string]any{"body": "Who reads this?"}))
	}

	route := "session:" + apitest.RandText(3000)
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
		id := apitest.RandText(session.bytes)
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

	follower, longFollower := apitest.RandText(native.NativeSessionIDMaxBytes), apitest.RandText(native.NativeSessionIDMaxBytes+1)
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	for _, session := range []string{follower, longFollower} {
		apitest.SeedExec(t, database, "a stored follower past the bound of a new one", `insert into ask_followers (ask_id, session_id) values ($1, $2)`, ask.ID, session)
	}
	routeTo("session:" + apitest.RandText(32))
	reply := comment(map[string]any{"body": "Which pool size do you need?", "ask_id": ask.ID})
	replied := boundEventOf(t, database, "comment.created", reply)
	if reason := recordedReasonOf(t, database, replied, model.RecipientKindSession, follower); reason != model.RecipientReasonFollower {
		t.Errorf("the reply's event records the follower of %d bytes with the reason %q, want %q", len(follower), reason, model.RecipientReasonFollower)
	}
	requireNoSessionPastTheBound(t, database)
	requireOneLeftOutWarning(t, logs, replied, model.RecipientReasonFollower, longFollower)
	testwait.Until(t, "the outbox to publish the reply's event", func() (published, done bool) {
		if err := database.Pool.QueryRow(t.Context(), `select published_at is not null from event_delivery where id = $1`, replied).Scan(&published); err != nil {
			t.Fatalf("read whether event %d is published: %v", replied, err)
		}
		return published, published
	})
	if _, sent := published.CopiesOf(t, "comment.created", reply)[contracts.LegacyAgentSubject(follower)]; !sent {
		t.Errorf("the reply was handed on no copy to the follower of %d bytes", len(follower))
	}
	answers := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/"+follower+"/answers", nil, "alice")
	if answers.Code != http.StatusOK {
		t.Fatalf("read the answers of the follower of %d bytes: status=%d body=%.300s", len(follower), answers.Code, answers.Body.String())
	}
	if listed := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, answers); listed.Total != 1 || len(listed.Items) != 1 ||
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

// longRoles drives an issue's events to its route's role through a real outbox and the role service's stand-in.
type longRoles struct {
	handler  http.Handler
	database *store.Store
	issue    string
	roles    *envoytest.Envoy
	deps     outbox.Deps
}

func newLongRoles(t *testing.T) *longRoles {
	t.Helper()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	rig := &longRoles{handler: handler, database: database, roles: envoytest.New(t),
		issue: apitest.CreateInteractionIssue(t, handler, "TEST", "A role past the subject bound", "A spec").Key}
	rig.deps = outbox.Deps{
		Store: database, Publisher: apitest.AcceptingPublisher{}, Broker: deps.Events, Listen: database.Pool.Listener,
		RoleHolders: rig.roles.Roles(nil), Sessions: rig.roles.Direct(), RoleSender: rig.roles.RoleSends(nil, time.Minute),
		Intents:     api.ServerBackgroundForTest(served).RelayIntent,
		Undelivered: api.ServerBackgroundForTest(served).Undelivered,
	}
	return rig
}

func (rig *longRoles) routeTo(t *testing.T, role string) {
	t.Helper()
	if patched := apitest.SessionRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+rig.issue, map[string]any{
		"route": "role:" + role, "actor": apitest.SessionActor(),
	}); patched.Code != http.StatusOK {
		t.Fatalf("a session routes the issue to a role of %d bytes: status=%d body=%.300s", len(role), patched.Code, patched.Body.String())
	}
}

// comment is the event of a person's comment on the issue.
func (rig *longRoles) Comment(t *testing.T) int64 {
	t.Helper()
	commented := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{"body": "Who reads this?"}, "alice")
	if commented.Code != http.StatusCreated {
		t.Fatalf("a person's comment on the issue: status=%d body=%.300s", commented.Code, commented.Body.String())
	}
	return boundEventOf(t, rig.database, "comment.created", apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, commented).ID)
}

// childAdded is the event the issue gets where an agent moves another issue under it, which
// notifies its route.
func (rig *longRoles) childAdded(t *testing.T) int64 {
	t.Helper()
	created := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "A child an agent moves", "spec": "A spec",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue to move: status=%d body=%.300s", created.Code, created.Body.String())
	}
	child := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created)
	if moved := apitest.SessionRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{
		"parent": rig.issue, "actor": apitest.SessionActor(),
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

func (rig *longRoles) Publish(t *testing.T, events ...int64) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(rig.deps).Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the outbox to stop once cancelled", stopped)
	}()
	testwait.Until(t, fmt.Sprintf("the outbox to publish the events %v", events), func() (string, bool) {
		var left int
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select count(*) from event_delivery where id = any($1) and published_at is null`, events).Scan(&left); err != nil {
			t.Fatalf("read the unpublished events: %v", err)
		}
		return fmt.Sprintf("%d unpublished", left), left == 0
	})
}

// requireOneCopy reads what the role service stored: one message of event for role, which holder has, or which is kept where
// holder is empty.
func (rig *longRoles) requireOneCopy(t *testing.T, role, holder string, event int64) {
	t.Helper()
	copies := slices.DeleteFunc(rig.roles.Sends(), func(send envoytest.Send) bool {
		return send.Role != role || send.Post != strconv.FormatInt(event, 10) || send.Duplicate
	})
	if len(copies) != 1 || copies[0].Session != holder {
		t.Errorf("the role of %d bytes got %d messages of event %d, want one with the session %q", len(role), len(copies), event, holder)
	}
	if !rig.Recorded(t, event, subjectnamestest.RoleTopic(role)) {
		t.Errorf("event %d does not record the role's subject", event)
	}
}

func (rig *longRoles) Recorded(t *testing.T, event int64, subject string) bool {
	t.Helper()
	var reached bool
	if err := rig.database.Pool.QueryRow(t.Context(),
		`select $2 = any(published_destinations) from event_delivery where id = $1`, event, subject).Scan(&reached); err != nil {
		t.Fatalf("read event %d's record: %v", event, err)
	}
	return reached
}

// A route bounds no role's name. A role of 3,000 bytes gets its row and its message, the event records its
// subject, and nothing waits behind it: a repeat of the batch brings the holder no second message, and the
// owner's next event goes out, also where the role is kept for its next holder.
func TestALongRoleGetsItsCopyAndHoldsNothingBack(t *testing.T) {
	t.Parallel()
	rig := newLongRoles(t)
	const holder = "role-holder"
	role := apitest.RandText(3000)
	rig.roles.Set(envoytest.Live(holder, "Holder"))
	rig.roles.Hold(role, holder)
	rig.routeTo(t, role)
	event := rig.Comment(t)
	if reason := recordedReasonOf(t, rig.database, event, model.RecipientKindRole, role); reason != model.RecipientReasonRoute {
		t.Errorf("the comment's event records the role with the reason %q, want %q", reason, model.RecipientReasonRoute)
	}
	rig.Publish(t, event)
	rig.requireOneCopy(t, role, holder, event)

	// A process that dies between the role service's answer and its record leaves the event as it was
	// read, and the next one sends it again.
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update event_delivery_state set published_at = null, next_attempt_at = null, published_destinations = '{}' where id = $1
	`, event); err != nil {
		t.Fatalf("leave the event as a batch that never recorded it: %v", err)
	}
	next := rig.Comment(t)
	rig.Publish(t, event, next)
	for _, sent := range []int64{event, next} {
		rig.requireOneCopy(t, role, holder, sent)
	}

	kept := apitest.RandText(3000)
	rig.roles.Hold(kept, "long-role-holder-gone")
	rig.routeTo(t, kept)
	persons, agents := rig.Comment(t), rig.childAdded(t)
	rig.Publish(t, persons, agents)
	for _, sent := range []int64{persons, agents} {
		rig.requireOneCopy(t, kept, "", sent)
	}
}

// An answer's parties are the references its text cites, and a party's target id, its name, is at
// most text.MaxTargetBytes, so the longest role an answer can name gets its row.
func TestAnAnswerNamingTheLongestRoleItsTextCanCiteRecordsItsRow(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An answer party at the bound", "A spec")
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	role := apitest.RandText(text.MaxTargetBytes)
	apitest.AnswerWithText(t, handler, ask.ID, "Ship it. [@Long](dispatch://role/"+role+") confirms.", nil)
	if recorded := apitest.AnsweredParties(t, database, ask.ID); len(recorded) != 1 || !slices.Equal(recorded[0].Targets, []string{"role:" + role}) {
		t.Fatalf("the answer records the parties %.300v, want the role of %d bytes it names", recorded, len(role))
	}
	event := boundEventOf(t, database, "ask.answered", ask.ID)
	if reasons := recordedReasons(t, database, event); !slices.Contains(reasons, model.RecipientReasonAnswerParty) {
		t.Errorf("the answer's event records rows of the reasons %v, want its party's", reasons)
	}
}

// A session's answer in a direct conversation records no recipient, neither the person who asked nor
// another session that did.
func TestAnAnswerInADirectConversationRecordsNoRecipient(t *testing.T) {
	t.Parallel()
	for name, asker := range map[string]string{
		"a person asked":        `{"kind": "user", "id": "alice"}`,
		"another session asked": `{"kind": "session", "id": "s2"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, database, asked, reply, _ := testserver.DirectConversationOn(t, "alice", testserver.TestServerOptions{
				OutboxPublisher: &apitest.RecordingOutboxPublisher{}, Relay: true,
			})
			apitest.SeedExec(t, database, "name who asked", `update comments set author = $2::text::jsonb where id = $1`, asked.ID, asker)
			answered := reply("It is on the wiki.")
			if answered.Code != http.StatusCreated {
				t.Fatalf("the session answers: status=%d body=%s", answered.Code, answered.Body.String())
			}
			event := boundEventOf(t, database, "comment.answered", apitest.DecodeBody[model.Message](t, answered).ID)
			if reasons := recordedReasons(t, database, event); len(reasons) != 0 {
				t.Errorf("the answer records rows of the reasons %v, want none", reasons)
			}
		})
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
