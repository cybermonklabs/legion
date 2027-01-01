//go:build testhooks

package rest_test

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

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution/roleresolutiontest"
)

// Neither route validation nor a role's name bounds an addressee's length, and a stored follower can
// have a longer id than a new one may. A session's update notifies nobody, so only a comment
// exercises the route arm for an oversized stored address.
func TestARecipientWithinItsBoundGetsItsRowAndCopyAndOnePastItHoldsNothingBack(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), where the test server's broker warns.
	published := &apitest.RecordingOutboxPublisher{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{OutboxPublisher: published, Relay: true, RecipientsAtCommit: true})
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

// longRoles drives an issue's events to its route's role through a real outbox, its stream and
// its kept lanes.
type longRoles struct {
	handler  http.Handler
	database *store.Store
	client   *envoybustest.Client
	issue    string
	logs     *logtest.Buffer
	// held resolves every role to one live holder, and unheld to none that lives.
	held, unheld outbox.Deps
	claims       *roleresolutiontest.Registry
	sessions     *roleresolutiontest.SessionRegistry
}

func newLongRoles(t *testing.T) *longRoles {
	t.Helper()
	_, url := testnats.Start(t)
	client, err := envoybustest.ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect the bus client: %v", err)
	}
	testcleanup.Add(t, func() { envoybustest.Close(t, client) })
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{RecipientsAtCommit: true})
	rig := &longRoles{handler: handler, database: database, client: client, logs: &logtest.Buffer{},
		issue: apitest.CreateInteractionIssue(t, handler, "TEST", "A role past the subject bound", "A spec").Key}
	rig.held = outbox.Deps{
		Store: database, Publisher: client, Broker: deps.Events, Listen: database.Pool.Listener,
		RoleClaims: apitest.ClaimedRole{}, Sessions: apitest.ClaimedRole{}, KeptLanes: client, Intents: api.ServerBackgroundForTest(served).RelayIntent,
		Undelivered: api.ServerBackgroundForTest(served).Undelivered,
		Logger:      slog.New(slog.NewTextHandler(rig.logs, nil)),
	}
	rig.unheld = rig.held
	holders := roleresolution.NewBuckets(client, roleresolution.Windows{})
	rig.unheld.RoleClaims, rig.unheld.Sessions = holders, holders
	conn := testnats.Connect(t, url)
	envoybustest.Fixture(conn)
	rig.claims = roleresolutiontest.OpenRoleRegistry(t, conn)
	rig.sessions = roleresolutiontest.OpenSessionRegistry(t, conn, roleresolutiontest.WithSessionClock(func() time.Time {
		return time.Now().Add(-roleresolution.GoneHorizon - time.Minute)
	}))
	return rig
}

func (rig *longRoles) claimForAGoneHolder(t *testing.T, role string) {
	t.Helper()
	const holder = "long-role-holder-gone"
	if _, _, err := rig.claims.SetRole(holder, "test-machine", role, false); err != nil {
		t.Fatalf("claim the role of %d bytes: %v", len(role), err)
	}
	if err := rig.sessions.Put(holder, roleresolution.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register the role's holder as gone: %v", err)
	}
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

func (rig *longRoles) Publish(t *testing.T, deps outbox.Deps, events ...int64) {
	t.Helper()
	rig.runOutbox(t, deps, fmt.Sprintf("the outbox to publish the events %v", events), func() (string, bool) {
		var left int
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select count(*) from event_delivery where id = any($1) and published_at is null`, events).Scan(&left); err != nil {
			t.Fatalf("read the unpublished events: %v", err)
		}
		return fmt.Sprintf("%d unpublished", left), left == 0
	})
}

// copies is every copy of event the stream holds on subject.
func (rig *longRoles) Copies(t *testing.T, subject string, event int64) []envoybustest.StoredMessage {
	t.Helper()
	ctx := testwait.Context(t)
	var copies []envoybustest.StoredMessage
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

func (rig *longRoles) envelope(t *testing.T, stored envoybustest.StoredMessage) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatalf("decode the copy at %d: %v", stored.Sequence, err)
	}
	return item
}

// recorded is whether event's record names subject reached, and whether it names it refused.
func (rig *longRoles) Recorded(t *testing.T, event int64, subject string) (reached, refused bool) {
	t.Helper()
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select $2 = any(published_destinations), coalesce(refused_destinations ? $2, false) from event_delivery where id = $1
	`, event, subject).Scan(&reached, &refused); err != nil {
		t.Fatalf("read event %d's record: %v", event, err)
	}
	return reached, refused
}

// expireKeptCopy stores the listener's notice that role's kept copy of event expired.
func (rig *longRoles) expireKeptCopy(t *testing.T, role string, event int64) {
	t.Helper()
	copies := rig.Copies(t, envoybustest.KeptRoleSubject(role), event)
	if len(copies) != 1 {
		t.Fatalf("the lane of the role of %d bytes holds %d copies of event %d, want one", len(role), len(copies), event)
	}
	item := rig.envelope(t, copies[0])
	if err := rig.client.PublishKeptCopyExpiry(testwait.Context(t), envoybustest.KeptCopyExpiry{
		EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role,
		Attempt:   envoybustest.KeptCopyAttempt(copies[0].MsgID, item.DedupeKey, role),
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

// A route bounds no role's name, so a role's subject can be longer than
// model.MaxRecordedSubjectBytes. Such a role gets its row and its copy, its subject alone stays out of
// the published_destinations of a person's event, and nothing waits behind it: a repeat of the batch
// gives the holder no second copy, the owner's next event goes out, and the notice that its kept copy
// expired is passed over and leaves the next role's notice handled. Such a copy is kept only while a
// claim of the role stands.
func TestARolePastTheSubjectBoundGetsItsCopyAndHoldsNothingBack(t *testing.T) {
	t.Parallel()
	rig := newLongRoles(t)
	holder := contracts.LegacyAgentSubject("role-holder")
	for _, tc := range []struct {
		name     string
		bytes    int
		recorded bool
	}{
		{"a role whose subject is at the bound", model.MaxRecordedSubjectBytes - len(subjectnamestest.RoleTopic("")), true},
		{"a role whose subject is a byte past it", model.MaxRecordedSubjectBytes - len(subjectnamestest.RoleTopic("")) + 1, false},
		{"a role of 3,000 bytes", 3000, false},
	} {
		role := apitest.RandText(tc.bytes)
		subject := subjectnamestest.RoleTopic(role)
		rig.routeTo(t, role)
		event := rig.Comment(t)
		if reason := recordedReasonOf(t, rig.database, event, model.RecipientKindRole, role); reason != model.RecipientReasonRoute {
			t.Errorf("%s: the comment's event records the role with the reason %q, want %q", tc.name, reason, model.RecipientReasonRoute)
		}
		rig.Publish(t, rig.held, event)
		if copies := rig.Copies(t, holder, event); len(copies) != 1 {
			t.Errorf("%s: the holder has %d copies of the comment's event, want one", tc.name, len(copies))
		}
		if reached, _ := rig.Recorded(t, event, subject); reached != tc.recorded {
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
			update event_delivery_state set published_at = null, next_attempt_at = null, published_destinations = '{}' where id = $1
		`, event); err != nil {
			t.Fatalf("leave the event as a batch that never recorded it: %v", err)
		}
		next := rig.Comment(t)
		rig.Publish(t, rig.held, event, next)
		for _, sent := range []int64{event, next} {
			if copies := rig.Copies(t, holder, sent); len(copies) != 1 {
				t.Errorf("%s: after the repeated batch the holder has %d copies of event %d, want one", tc.name, len(copies), sent)
			}
		}
	}

	long, other := apitest.RandText(3000), "the-next-role"
	rig.claimForAGoneHolder(t, long)
	rig.routeTo(t, long)
	persons, agents := rig.Comment(t), rig.childAdded(t)
	rig.Publish(t, rig.unheld, persons, agents)
	if reached, _ := rig.Recorded(t, agents, subjectnamestest.RoleTopic(long)); !reached {
		t.Error("the agent's event, which the bounded index does not hold, does not record the role's subject")
	}
	rig.expireKeptCopy(t, long, persons)
	rig.expireKeptCopy(t, long, agents)
	rig.routeTo(t, other)
	last := rig.Comment(t)
	rig.Publish(t, rig.unheld, last)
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
	unsendable := apitest.RandText(contracts.SubjectMaxBytes + 100)
	rig.routeTo(t, unsendable)
	refused := rig.Comment(t)
	rig.routeTo(t, other)
	after := rig.Comment(t)
	rig.Publish(t, rig.unheld, refused, after)
	if reached, refused := rig.Recorded(t, refused, subjectnamestest.RoleTopic(unsendable)); reached || !refused {
		t.Errorf("a role no subject can name reads reached: %t and refused: %t, want it refused for good", reached, refused)
	}
	if copies := rig.Copies(t, envoybustest.KeptRoleSubject(other), after); len(copies) != 1 {
		t.Errorf("the next role's lane has %d copies of the owner's next event, want one", len(copies))
	}
}

// An answer's parties are the references its text cites, and a party's target id, its name, is at
// most text.MaxTargetBytes, so the longest role an answer can name gets its row.
func TestAnAnswerNamingTheLongestRoleItsTextCanCiteRecordsItsRow(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{RecipientsAtCommit: true})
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
				OutboxPublisher: &apitest.RecordingOutboxPublisher{}, Relay: true, RecipientsAtCommit: true,
			})
			apitest.SeedExec(t, database, "name who asked", `update messages set author = $2::text::jsonb where id = $1`, asked.ID, asker)
			answered := reply("It is on the wiki.")
			if answered.Code != http.StatusCreated {
				t.Fatalf("the session answers: status=%d body=%s", answered.Code, answered.Body.String())
			}
			event := boundEventOf(t, database, "message.answered", apitest.DecodeBody[model.Message](t, answered).ID)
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
