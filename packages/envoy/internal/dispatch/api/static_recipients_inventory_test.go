package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/recipients/recipientstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Delivered and refused leavers must match senderTestSessions; atCommitRoleHolder must
// match the holder claimedRole returns.
const (
	atCommitRouted     = "session-routed"
	atCommitMoved      = "session-moved"
	atCommitClaimant   = "session-claimant"
	atCommitCredited   = "session-credited"
	atCommitEditor     = "session-editor"
	atCommitWriter     = "session-writer"
	atCommitLeaver     = "session-leaver"
	atCommitAsker      = "session-asker"
	atCommitFollower   = "session-follower"
	atCommitNamed      = "session-named"
	atCommitAuthor     = "session-author"
	atCommitPrevious   = "session-previous"
	atCommitParty      = "session-party"
	atCommitUnrouted   = "session-unrouted"
	atCommitDelivered  = "s1"
	atCommitRefused    = "s2"
	atCommitRole       = "reviewer"
	atCommitRoleHolder = "role-holder"
)

type atCommitAddressee struct {
	kind, id string
}

func (a atCommitAddressee) String() string { return "(" + a.kind + " " + a.id + ")" }

func sessionAddressee(id string) atCommitAddressee { return atCommitAddressee{kind: "session", id: id} }

func roleAddressee(name string) atCommitAddressee { return atCommitAddressee{kind: "role", id: name} }

type atCommitWrite struct {
	event int64
	want  map[atCommitAddressee]string
}

type atCommitCase struct {
	world     *atCommitWorld
	writes    []atCommitWrite
	byDesign  string
	afterRows func(t *testing.T)
}

// No outbox runs unless a driver starts one; waits read the database without starting a relay.
type atCommitWorld struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	served   *server
}

func newAtCommitWorld(t *testing.T, options testServerOptions) *atCommitWorld {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, options)
	w := &atCommitWorld{handler: handler, database: database, deps: deps, served: served}
	w.must(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "INV", "name": "Inventory"}, "alice")
	return w
}

func (w *atCommitWorld) send(t *testing.T, method, target string, body map[string]any, actor string) *httptest.ResponseRecorder {
	t.Helper()
	if strings.HasPrefix(actor, "session-") || actor == atCommitDelivered || actor == atCommitRefused {
		if body == nil {
			body = map[string]any{}
		}
		body["actor"] = answersActor(actor)
		return sessionRequest(t, w.handler, method, target, body)
	}
	if body == nil {
		return dispatchRequest(t, w.handler, method, target, nil, actor)
	}
	return dispatchRequest(t, w.handler, method, target, body, actor)
}

func (w *atCommitWorld) must(t *testing.T, method, target string, body map[string]any, actor string) *httptest.ResponseRecorder {
	t.Helper()
	response := w.send(t, method, target, body, actor)
	if response.Code < 200 || response.Code > 299 {
		t.Fatalf("%s %s as %s: status=%d body=%s", method, target, actor, response.Code, response.Body.String())
	}
	return response
}

func (w *atCommitWorld) id(t *testing.T, method, target string, body map[string]any, actor string) string {
	t.Helper()
	id := decodeBody[struct {
		ID string `json:"id"`
	}](t, w.must(t, method, target, body, actor)).ID
	if id == "" {
		t.Fatalf("%s %s as %s answered no id", method, target, actor)
	}
	return id
}

func (w *atCommitWorld) issue(t *testing.T) (key, spec string) {
	t.Helper()
	created := decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, w.must(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "INV", "title": "Where the copies go", "spec": "# Spec\n\nbefore\n",
	}, "alice"))
	if created.Key == "" || created.PrimaryArtifactID == "" {
		t.Fatalf("the issue answered no key or spec: %+v", created)
	}
	return created.Key, created.PrimaryArtifactID
}

func (w *atCommitWorld) route(t *testing.T, key, route string) {
	t.Helper()
	w.must(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"route": route}, "alice")
}

func (w *atCommitWorld) claim(t *testing.T, key, session string) {
	t.Helper()
	w.must(t, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{}, session)
}

func (w *atCommitWorld) credit(t *testing.T, key, session string) {
	t.Helper()
	w.must(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts/spec/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "A line " + session + " wrote."}},
		"summary": session + "'s line",
	}, session)
}

func (w *atCommitWorld) projectDocument(t *testing.T, session string) string {
	t.Helper()
	created := decodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, w.must(t, http.MethodPost, "/api/v1/projects/INV/artifacts", map[string]any{
		"name": "guide.md", "content": "# Guide\n\nbefore\n",
	}, session))
	if created.Artifact.ID == "" {
		t.Fatal("the project document answered no id")
	}
	return created.Artifact.ID
}

func (w *atCommitWorld) comment(t *testing.T, target string, body map[string]any, actor string) string {
	t.Helper()
	return w.id(t, http.MethodPost, target, body, actor)
}

func (w *atCommitWorld) ask(t *testing.T, key, actor string) string {
	t.Helper()
	return w.id(t, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": "Should we ship?",
		"options":  []map[string]string{{"label": "Ship"}, {"label": "Hold"}},
	}, actor)
}

func (w *atCommitWorld) message(t *testing.T, key string, body map[string]any, actor string) string {
	t.Helper()
	return w.id(t, http.MethodPost, "/api/v1/issues/"+key+"/messages", body, actor)
}

func (w *atCommitWorld) leave(t *testing.T, comment, session string) {
	t.Helper()
	w.must(t, http.MethodDelete, "/api/v1/comments/"+comment+"/followers/"+session, nil, session)
}

func (w *atCommitWorld) requestApproval(t *testing.T, spec, requester string) string {
	t.Helper()
	opened := decodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, w.must(t, http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests", map[string]any{
		"summary": "Approve the spec.",
	}, requester))
	if opened.Ask.ID == "" {
		t.Fatal("the approval request answered no ask")
	}
	return opened.Ask.ID
}

func (w *atCommitWorld) handBack(t *testing.T, key, spec, requester string) int64 {
	t.Helper()
	w.credit(t, key, atCommitEditor)
	since := w.since(t)
	w.must(t, http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests", map[string]any{}, requester)
	return w.written(t, "ask.handed_back", since)
}

func (w *atCommitWorld) since(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := w.database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&id); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	return id
}

func (w *atCommitWorld) written(t *testing.T, eventType string, since int64) int64 {
	t.Helper()
	rows, err := w.database.Pool.Query(context.Background(),
		`select id from events where id > $1 and type = $2 order by id`, since, eventType)
	if err != nil {
		t.Fatalf("read the %s events after event %d: %v", eventType, since, err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("read a %s event: %v", eventType, err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s events after event %d: %v", eventType, since, err)
	}
	if len(ids) != 1 {
		t.Fatalf("the write appended %s events %v, want one", eventType, ids)
	}
	return ids[0]
}

func (w *atCommitWorld) brokerAppend(t *testing.T, event model.Event) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the append of a %s: %v", event.Type, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	appended, err := w.deps.Events.Append(ctx, tx, event)
	if err != nil {
		t.Fatalf("append a %s: %v", event.Type, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the append of a %s: %v", event.Type, err)
	}
	return appended.ID
}

func (w *atCommitWorld) actOnComment(t *testing.T, eventType string, create func() string) int64 {
	t.Helper()
	if eventType == "comment.created" {
		since := w.since(t)
		create()
		return w.written(t, eventType, since)
	}
	id := create()
	if eventType == "comment.reopened" {
		w.must(t, http.MethodPost, "/api/v1/comments/"+id+"/resolve", map[string]any{}, "alice")
	}
	since := w.since(t)
	switch eventType {
	case "comment.edited":
		w.must(t, http.MethodPatch, "/api/v1/comments/"+id, map[string]any{"body": "Edited."}, "alice")
	case "comment.deleted":
		w.must(t, http.MethodDelete, "/api/v1/comments/"+id, nil, "alice")
	case "comment.resolved":
		w.must(t, http.MethodPost, "/api/v1/comments/"+id+"/resolve", map[string]any{}, "alice")
	case "comment.reopened":
		w.must(t, http.MethodPost, "/api/v1/comments/"+id+"/reopen", map[string]any{}, "alice")
	default:
		t.Fatalf("no act on a comment writes %s", eventType)
	}
	return w.written(t, eventType, since)
}

func mentionLink(target string) string {
	if role, ok := strings.CutPrefix(target, "role:"); ok {
		return "[@" + role + "](dispatch://role/" + role + ")"
	}
	session := strings.TrimPrefix(target, "session:")
	return "[@" + session + "](dispatch://agent/" + session + ")"
}

func (w *atCommitWorld) mention(t *testing.T, target string, body map[string]any, mentioned string, edit bool) int64 {
	t.Helper()
	body["body"] = "Can you look at this?"
	if !edit {
		body["mentions"] = []map[string]any{{"target": mentioned}}
		since := w.since(t)
		w.comment(t, target, body, "alice")
		return w.written(t, "comment.created", since)
	}
	id := w.comment(t, target, body, "alice")
	since := w.since(t)
	w.must(t, http.MethodPatch, "/api/v1/comments/"+id, map[string]any{
		"body": "Can you look at this, " + mentionLink(mentioned) + "?",
	}, "alice")
	return w.written(t, "comment.edited", since)
}

func (w *atCommitWorld) mentionSettled(t *testing.T, comment, target, state string) {
	t.Helper()
	var got string
	if err := w.database.Pool.QueryRow(context.Background(), `
		select state from comment_deliveries where comment_id = $1::uuid and target = $2
		order by attempt desc limit 1
	`, comment, target).Scan(&got); err != nil {
		t.Fatalf("read the attempt of comment %s's mention of %s: %v", comment, target, err)
	}
	if got != state {
		t.Fatalf("comment %s's mention of %s is %s, want %s", comment, target, got, state)
	}
}

func (w *atCommitWorld) sendEditNotice(t *testing.T, document string) {
	t.Helper()
	ctx := context.Background()
	tag, err := w.database.Pool.Exec(ctx,
		`update document_edit_notices set due_at = now() - interval '1 second' where artifact_id = $1`, document)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make the edit notice of %s due: %v (rows %d, want 1)", document, err, tag.RowsAffected())
	}
	service, ok := w.deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the server's document service is a %T, which runs no edit notice sweep", w.deps.Docs)
	}
	leases := storetest.Leases(t, w.database.Pool)
	sweep, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.RunEditNotices(sweep, leases, nil, 0)
	}()
	defer func() {
		stop()
		<-done
	}()
	testwait.Until(t, "the edit notice sweep to append artifact.human_edited of "+document, func() (int, bool) {
		var sent int
		if err := w.database.Pool.QueryRow(ctx, `
			select count(*) from events where type = 'artifact.human_edited' and payload->>'artifact_id' = $1
		`, document).Scan(&sent); err != nil {
			t.Fatalf("count the artifact.human_edited events of %s: %v", document, err)
		}
		return sent, sent > 0
	})
}

func (w *atCommitWorld) single(t *testing.T, eventType string, since int64, want map[atCommitAddressee]string) atCommitCase {
	t.Helper()
	return atCommitCase{world: w, writes: []atCommitWrite{{event: w.written(t, eventType, since), want: want}}}
}

func (w *atCommitWorld) of(event int64, want map[atCommitAddressee]string) atCommitCase {
	return atCommitCase{world: w, writes: []atCommitWrite{{event: event, want: want}}}
}

func (w *atCommitWorld) describe(t *testing.T, event int64) (string, string) {
	t.Helper()
	var eventType, kind, id string
	if err := w.database.Pool.QueryRow(context.Background(), `
		select type, actor->>'kind', actor->>'id' from events where id = $1
	`, event).Scan(&eventType, &kind, &id); err != nil {
		t.Fatalf("read event %d: %v", event, err)
	}
	return eventType, fmt.Sprintf("%s by %s %s (event %d)", eventType, kind, id, event)
}

func (w *atCommitWorld) recipientRows(t *testing.T, event int64, named string) map[atCommitAddressee]string {
	t.Helper()
	rows, err := w.database.Pool.Query(context.Background(),
		`select addressee_kind, addressee, reason from event_recipients where event_id = $1`, event)
	if err != nil {
		t.Fatalf("read the event_recipients rows of %s: %v", named, err)
	}
	defer rows.Close()
	held := map[atCommitAddressee]string{}
	for rows.Next() {
		var addressee atCommitAddressee
		var reason string
		if err := rows.Scan(&addressee.kind, &addressee.id, &reason); err != nil {
			t.Fatalf("read an event_recipients row of %s: %v", named, err)
		}
		held[addressee] = reason
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the event_recipients rows of %s: %v", named, err)
	}
	return held
}

func (w *atCommitWorld) marked(t *testing.T, event int64, named string) bool {
	t.Helper()
	var marked bool
	if err := w.database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from event_recipients_written where event_id = $1)`, event).Scan(&marked); err != nil {
		t.Fatalf("read the mark of %s: %v", named, err)
	}
	return marked
}

func (c atCommitCase) check(t *testing.T, row recipientstest.Row) {
	t.Helper()
	w := c.world
	if len(c.writes) == 0 {
		t.Fatalf("the driver of %q wrote no event", row.Case)
	}
	if eventType, named := w.describe(t, c.writes[0].event); eventType != row.Type {
		t.Fatalf("the driver of %q wrote %s, want a %s", row.Case, named, row.Type)
	}
	if row.Route != "" {
		var reasons []string
		for _, reason := range c.writes[0].want {
			reasons = append(reasons, reason)
		}
		if !slices.Contains(reasons, row.Reason) {
			t.Fatalf("the driver of %q names no addressee of reason %s, its arm's, among %v", row.Case, row.Reason, c.writes[0].want)
		}
	}
	held := make([]map[atCommitAddressee]string, len(c.writes))
	for index, write := range c.writes {
		_, named := w.describe(t, write.event)
		held[index] = w.recipientRows(t, write.event, named)
		if !w.marked(t, write.event, named) {
			t.Errorf("%s has no row in event_recipients_written", named)
		}
		for addressee, reason := range held[index] {
			want, ok := write.want[addressee]
			switch {
			case !ok:
				t.Errorf("%s: event_recipients holds %s with reason %s, an addressee the write must not record", named, addressee, reason)
			case reason != want:
				t.Errorf("%s: event_recipients holds %s with reason %s, want %s", named, addressee, reason, want)
			}
		}
		for addressee, reason := range write.want {
			if _, ok := held[index][addressee]; !ok {
				t.Errorf("%s: event_recipients holds no %s, want it with reason %s", named, addressee, reason)
			}
		}
	}
	if c.afterRows != nil {
		c.afterRows(t)
	}
	if c.byDesign != "" {
		t.Logf("not held to the lookup path: %s", c.byDesign)
		return
	}
	ctx := context.Background()
	ids := make([]int64, len(c.writes))
	for index, write := range c.writes {
		ids[index] = write.event
	}
	if _, err := w.database.Pool.Exec(ctx, `delete from event_recipients_written where event_id = any($1)`, ids); err != nil {
		t.Fatalf("delete the marks of events %v: %v", ids, err)
	}
	if _, err := w.database.Pool.Exec(ctx, `delete from event_recipients where event_id = any($1)`, ids); err != nil {
		t.Fatalf("delete the event_recipients rows of events %v: %v", ids, err)
	}
	chosen, err := outbox.SelectWriteDestinations(ctx, outbox.Deps{
		Store: w.database, RoleClaims: claimedRole{}, Sessions: claimedRole{},
	}, ids)
	if err != nil {
		t.Fatalf("the lookup path's choice for events %v: %v", ids, err)
	}
	if len(chosen) != len(ids) {
		t.Fatalf("the lookup path chose for %d of events %v", len(chosen), ids)
	}
	for _, destinations := range chosen {
		index := slices.Index(ids, destinations.Event.ID)
		if index < 0 {
			t.Fatalf("the lookup path chose for event %d, which the case did not write", destinations.Event.ID)
		}
		_, named := w.describe(t, destinations.Event.ID)
		looked := map[atCommitAddressee]bool{}
		for _, item := range destinations.Items {
			looked[atCommitAddressee{kind: item.Kind, id: item.ID}] = true
		}
		for addressee := range looked {
			if _, ok := held[index][addressee]; !ok {
				t.Errorf("%s: the lookup path chooses %s, which event_recipients does not hold", named, addressee)
			}
		}
		for addressee := range held[index] {
			if !looked[addressee] {
				t.Errorf("%s: event_recipients holds %s, which the lookup path does not choose", named, addressee)
			}
		}
	}
}

func TestEveryEventThatHadARecipientLookupWritesItsRecipientsAtCommit(t *testing.T) {
	t.Parallel()
	drivers := atCommitDrivers()
	for _, row := range recipientstest.Rows {
		t.Run(row.Case, func(t *testing.T) {
			t.Parallel()
			drive, ok := drivers[row.Case]
			if !ok {
				t.Fatalf("no driver writes %q (route %q, %s)", row.Case, row.Route, row.Type)
			}
			drive(t).check(t, row)
		})
	}
	for name := range drivers {
		if !slices.ContainsFunc(recipientstest.Rows, func(row recipientstest.Row) bool { return row.Case == name }) {
			t.Errorf("the driver of %q drives no entry of recipientstest.Rows", name)
		}
	}
}

func requestedUnsubscribe(t *testing.T) (*atCommitWorld, int64) {
	t.Helper()
	listenerURL, listener := newFakeListener(t, nil, nil)
	w := newAtCommitWorld(t, testServerOptions{envoyURL: listenerURL})
	key, _ := w.issue(t)
	listener.mu.Lock()
	listener.interests[atCommitNamed] = []string{"notifications.dispatch.issue." + key, "notifications.dispatch.issue." + key + ".>"}
	listener.mu.Unlock()
	since := w.since(t)
	w.must(t, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/"+atCommitNamed, nil, "alice")
	return w, w.written(t, "subscription.remove_requested", since)
}

func atCommitDrivers() map[string]func(t *testing.T) atCommitCase {
	drivers := map[string]func(t *testing.T) atCommitCase{
		"route session": func(t *testing.T) atCommitCase {
			w := newAtCommitWorld(t, testServerOptions{})
			key, _ := w.issue(t)
			w.route(t, key, "session:"+atCommitRouted)
			since := w.since(t)
			w.comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Where does this stand?"}, "alice")
			return w.single(t, "comment.created", since, map[atCommitAddressee]string{sessionAddressee(atCommitRouted): "route"})
		},
		"route role": func(t *testing.T) atCommitCase {
			w := newAtCommitWorld(t, testServerOptions{})
			key, _ := w.issue(t)
			w.route(t, key, "role:"+atCommitRole)
			since := w.since(t)
			w.comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Where does this stand?"}, "alice")
			return w.single(t, "comment.created", since, map[atCommitAddressee]string{roleAddressee(atCommitRole): "route"})
		},
		"document author artifact.human_edited": func(t *testing.T) atCommitCase {
			w := newAtCommitWorld(t, testServerOptions{})
			key, spec := w.issue(t)
			w.credit(t, key, atCommitCredited)
			since := w.since(t)
			w.must(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts/spec/edits", map[string]any{
				"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "A line alice wrote."}},
				"summary": "alice's line",
			}, "alice")
			w.sendEditNotice(t, spec)
			return w.single(t, "artifact.human_edited", since, map[atCommitAddressee]string{sessionAddressee(atCommitCredited): "credit"})
		},
		"answer party ask.answered": func(t *testing.T) atCommitCase {
			w := newAtCommitWorld(t, testServerOptions{})
			key, _ := w.issue(t)
			ask := w.ask(t, key, atCommitAsker)
			since := w.since(t)
			answerWithText(t, w.handler, ask, "Ship it. "+mentionLink("session:"+atCommitParty)+" and "+
				mentionLink("role:"+atCommitRole)+" take it from here.", nil)
			return w.single(t, "ask.answered", since, map[atCommitAddressee]string{
				sessionAddressee(atCommitAsker): "follower",
				sessionAddressee(atCommitParty): "answer-party",
				roleAddressee(atCommitRole):     "answer-party",
			})
		},
		"named session subscription.removed": func(t *testing.T) atCommitCase {
			w := newAtCommitWorld(t, testServerOptions{})
			key, _ := w.issue(t)
			event := w.brokerAppend(t, issueOwner(key).event("subscription.removed",
				model.Actor{Kind: "user", ID: "alice"}, map[string]any{"session_id": atCommitNamed}))
			return w.of(event, map[atCommitAddressee]string{sessionAddressee(atCommitNamed): "author"})
		},
		"requested session subscription.remove_requested": func(t *testing.T) atCommitCase {
			w, request := requestedUnsubscribe(t)
			return w.of(request, map[atCommitAddressee]string{sessionAddressee(atCommitNamed): "author"})
		},
		"a program reports that it ended its subscription": func(t *testing.T) atCommitCase {
			w, request := requestedUnsubscribe(t)
			since := w.since(t)
			w.must(t, http.MethodPut, fmt.Sprintf("/api/v2/agents/%s/unsubscribe-requests/dispatch-%d/report", atCommitNamed, request), nil, atCommitNamed)
			reported := w.single(t, "subscription.removed", since, map[atCommitAddressee]string{})
			reported.afterRows = func(t *testing.T) {
				var published bool
				if err := w.database.Pool.QueryRow(context.Background(),
					`select published_at is not null from events where id = $1`, reported.writes[0].event).Scan(&published); err != nil {
					t.Fatalf("read the report's published_at: %v", err)
				}
				if !published {
					t.Error("the report is not stored as published, so the outbox would take it up")
				}
			}
			return reported
		},
		"named session ask.follower_added": func(t *testing.T) atCommitCase {
			w := newAtCommitWorld(t, testServerOptions{})
			key, _ := w.issue(t)
			ask := w.ask(t, key, atCommitAsker)
			since := w.since(t)
			w.must(t, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+atCommitNamed, nil, "alice")
			return w.single(t, "ask.follower_added", since, map[atCommitAddressee]string{sessionAddressee(atCommitNamed): "author"})
		},
		"named session ask.follower_removed": func(t *testing.T) atCommitCase {
			w := newAtCommitWorld(t, testServerOptions{})
			key, _ := w.issue(t)
			ask := w.ask(t, key, atCommitAsker)
			w.must(t, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+atCommitNamed, nil, "alice")
			since := w.since(t)
			w.must(t, http.MethodDelete, "/api/v1/asks/"+ask+"/followers/"+atCommitNamed, nil, "alice")
			return w.single(t, "ask.follower_removed", since, map[atCommitAddressee]string{sessionAddressee(atCommitNamed): "author"})
		},
		"named session thread.follower_added": func(t *testing.T) atCommitCase {
			w := newAtCommitWorld(t, testServerOptions{})
			key, _ := w.issue(t)
			root := w.comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Which day do we cut the release?"}, "alice")
			since := w.since(t)
			w.must(t, http.MethodPut, "/api/v1/comments/"+root+"/followers/"+atCommitNamed, nil, "alice")
			return w.single(t, "thread.follower_added", since, map[atCommitAddressee]string{sessionAddressee(atCommitNamed): "author"})
		},
		"named session thread.follower_removed": func(t *testing.T) atCommitCase {
			w := newAtCommitWorld(t, testServerOptions{})
			key, _ := w.issue(t)
			root := w.comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Which day do we cut the release?"}, "alice")
			w.must(t, http.MethodPut, "/api/v1/comments/"+root+"/followers/"+atCommitNamed, nil, "alice")
			since := w.since(t)
			w.must(t, http.MethodDelete, "/api/v1/comments/"+root+"/followers/"+atCommitNamed, nil, "alice")
			return w.single(t, "thread.follower_removed", since, map[atCommitAddressee]string{sessionAddressee(atCommitNamed): "author"})
		},
		"previous claimant issue.claimed": func(t *testing.T) atCommitCase {
			w := newAtCommitWorld(t, testServerOptions{})
			key, _ := w.issue(t)
			w.claim(t, key, atCommitPrevious)
			since := w.since(t)
			w.must(t, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{"force": true}, "alice")
			return w.single(t, "issue.claimed", since, map[atCommitAddressee]string{sessionAddressee(atCommitPrevious): "previous-claimant"})
		},
		"previous claimant issue.released": func(t *testing.T) atCommitCase {
			w := newAtCommitWorld(t, testServerOptions{})
			key, _ := w.issue(t)
			w.claim(t, key, atCommitPrevious)
			since := w.since(t)
			w.must(t, http.MethodDelete, "/api/v1/issues/"+key+"/claim", nil, "alice")
			return w.single(t, "issue.released", since, map[atCommitAddressee]string{sessionAddressee(atCommitPrevious): "previous-claimant"})
		},
		"project controller controller.feed": func(t *testing.T) atCommitCase {
			w := newAtCommitWorld(t, testServerOptions{})
			event := w.brokerAppend(t, model.Event{
				ProjectKey: new("INV"), Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
				Payload: model.ControllerFeedEventPayload{Project: "INV", Text: "Created INV-1: Where the copies go"},
			})
			return w.of(event, map[atCommitAddressee]string{roleAddressee("legion-inv-controller"): "controller"})
		},

		"a reply mentions a session that left the thread":                                     atCommitLeaverMentioned(false),
		"an edit adds a mention of a session that left the thread":                            atCommitLeaverMentioned(true),
		"a comment on a claimed issue's spec mentions a session only the spec credits":        atCommitCreditMentioned(false),
		"an edit on a claimed issue's spec adds a mention of a session only the spec credits": atCommitCreditMentioned(true),
		"an edit after a failed mention of a session that left the thread":                    atCommitEditAfterMention(atCommitRefused, "failed"),
		"an edit after a mention that reached a session that left the thread":                 atCommitEditAfterMention(atCommitDelivered, "sent"),
		"an issue whose route does not parse": func(t *testing.T) atCommitCase {
			w := newAtCommitWorld(t, testServerOptions{})
			key, _ := w.issue(t)
			if _, err := w.database.Pool.Exec(context.Background(), `update issues set route = 'garbage' where key = $1`, key); err != nil {
				t.Fatalf("set %s's route to garbage: %v", key, err)
			}
			since := w.since(t)
			w.comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Where does this go?"}, "alice")
			written := w.single(t, "comment.created", since, map[atCommitAddressee]string{})
			written.byDesign = "the lookup path refuses a route that does not parse, where the write records no route row"
			return written
		},
		"a route change between the commit and the publish": func(t *testing.T) atCommitCase {
			w := newAtCommitWorld(t, testServerOptions{})
			key, _ := w.issue(t)
			w.route(t, key, "session:"+atCommitRouted)
			since := w.since(t)
			comment := w.comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Where does this stand?"}, "alice")
			written := w.single(t, "comment.created", since, map[atCommitAddressee]string{sessionAddressee(atCommitRouted): "route"})
			w.route(t, key, "session:"+atCommitMoved)
			written.byDesign = "the lookup path reads the route the issue holds now, which changed after the commit"
			written.afterRows = func(t *testing.T) {
				published := runRelayBeside(t, w.served)
				event := written.writes[0].event
				testwait.Until(t, fmt.Sprintf("the outbox to publish comment.created event %d", event), func() (bool, bool) {
					var done bool
					if err := w.database.Pool.QueryRow(context.Background(),
						`select published_at is not null from events where id = $1`, event).Scan(&done); err != nil {
						t.Fatalf("read whether event %d is published: %v", event, err)
					}
					return done, done
				})
				copies := published.copiesOf(t, "comment.created", comment)
				if _, ok := copies[contracts.LegacyAgentSubject(atCommitRouted)]; !ok {
					t.Errorf("the outbox handed comment.created of %s on %v, none of them %s, the route at the commit", comment, atCommitTopics(copies), atCommitRouted)
				}
				if _, ok := copies[contracts.LegacyAgentSubject(atCommitMoved)]; ok {
					t.Errorf("the outbox handed comment.created of %s to %s, the route set after its commit", comment, atCommitMoved)
				}
			}
			return written
		},
		"a write that appends two events": func(t *testing.T) atCommitCase {
			w := newAtCommitWorld(t, testServerOptions{})
			key, _ := w.issue(t)
			w.route(t, key, "session:"+atCommitRouted)
			w.ask(t, key, atCommitAsker)
			since := w.since(t)
			w.must(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, "alice")
			return atCommitCase{world: w, writes: []atCommitWrite{
				{event: w.written(t, "issue.closed", since), want: map[atCommitAddressee]string{sessionAddressee(atCommitRouted): "route"}},
				{event: w.written(t, "ask.resolved", since), want: map[atCommitAddressee]string{
					sessionAddressee(atCommitRouted): "route",
					sessionAddressee(atCommitAsker):  "follower",
				}},
			}}
		},
		"the route session follows the ask and is mentioned": func(t *testing.T) atCommitCase {
			w := newAtCommitWorld(t, testServerOptions{})
			key, _ := w.issue(t)
			w.route(t, key, "session:"+atCommitRouted)
			ask := w.ask(t, key, atCommitRouted)
			event := w.mention(t, "/api/v1/issues/"+key+"/comments", map[string]any{"ask_id": ask}, "session:"+atCommitRouted, false)
			return w.of(event, map[atCommitAddressee]string{sessionAddressee(atCommitRouted): "route"})
		},
		"a comment mentions a session no static route names":                      atCommitMentioned("session:"+atCommitRouted, "session:"+atCommitUnrouted, false),
		"an edit adds a mention of a session no static route names":               atCommitMentioned("session:"+atCommitRouted, "session:"+atCommitUnrouted, true),
		"a comment mentions the session that holds the issue's role route":        atCommitMentioned("role:"+atCommitRole, "session:"+atCommitRoleHolder, false),
		"an edit adds a mention of the session that holds the issue's role route": atCommitMentioned("role:"+atCommitRole, "session:"+atCommitRoleHolder, true),
		"a comment mentions the role the issue is routed to":                      atCommitMentioned("role:"+atCommitRole, "role:"+atCommitRole, false),
		"an edit adds a mention of the role the issue is routed to":               atCommitMentioned("role:"+atCommitRole, "role:"+atCommitRole, true),
		"a comment mentions a role the issue is not routed to":                    atCommitMentioned("session:"+atCommitRouted, "role:"+atCommitRole, false),
		"an edit adds a mention of a role the issue is not routed to":             atCommitMentioned("session:"+atCommitRouted, "role:"+atCommitRole, true),
	}
	for _, eventType := range []string{
		"ask.answered", "ask.handed_back", "ask.resolved",
		"comment.created", "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened",
		"message.created", "message.answered", "message.edited", "message.deleted",
	} {
		drivers["claimant "+eventType] = atCommitClaimed(eventType)
	}
	for _, eventType := range []string{"comment.created", "comment.edited", "comment.deleted"} {
		drivers["primary document credits "+eventType] = atCommitPrimaryCredits(eventType)
		drivers["thread member "+eventType] = atCommitThreadMember(eventType)
		drivers["thread document credit "+eventType] = atCommitThreadDocumentCredit(eventType)
		drivers["document credit "+eventType] = atCommitDocumentCredit(eventType)
	}
	for _, eventType := range []string{"comment.resolved", "comment.reopened"} {
		drivers["root comment author "+eventType] = atCommitRootAuthor(eventType)
	}
	for _, eventType := range []string{"message.created", "message.answered", "message.edited", "message.deleted"} {
		drivers["replied message author "+eventType] = atCommitRepliedMessage(eventType)
	}
	for _, eventType := range []string{
		"ask.edited", "ask.resolved", "ask.answered", "ask.handed_back",
		"comment.created", "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened",
	} {
		drivers["ask follower "+eventType] = atCommitAskFollower(eventType)
	}
	return drivers
}

func atCommitTopics(copies map[string]contracts.Envelope) []string {
	topics := make([]string, 0, len(copies))
	for topic := range copies {
		topics = append(topics, topic)
	}
	slices.Sort(topics)
	return topics
}

func atCommitClaimed(eventType string) func(t *testing.T) atCommitCase {
	return func(t *testing.T) atCommitCase {
		w := newAtCommitWorld(t, testServerOptions{})
		key, spec := w.issue(t)
		w.claim(t, key, atCommitClaimant)
		want := map[atCommitAddressee]string{sessionAddressee(atCommitClaimant): "claimant"}
		comments := "/api/v1/issues/" + key + "/comments"
		var event int64
		switch eventType {
		case "ask.answered":
			ask := w.ask(t, key, atCommitAsker)
			since := w.since(t)
			answerWithText(t, w.handler, ask, "Ship it.", nil)
			event = w.written(t, eventType, since)
			want[sessionAddressee(atCommitAsker)] = "follower"
		case "ask.resolved":
			ask := w.ask(t, key, atCommitAsker)
			since := w.since(t)
			w.must(t, http.MethodPost, "/api/v1/asks/"+ask+"/resolve", map[string]any{"kind": "resolved", "reason": "Settled elsewhere."}, "alice")
			event = w.written(t, eventType, since)
			want[sessionAddressee(atCommitAsker)] = "follower"
		case "ask.handed_back":
			w.requestApproval(t, spec, "alice")
			event = w.handBack(t, key, spec, "alice")
		case "message.created":
			since := w.since(t)
			w.message(t, key, map[string]any{"body": "Status, please."}, "alice")
			event = w.written(t, eventType, since)
		case "message.answered":
			root := w.message(t, key, map[string]any{"body": "Status, please."}, "alice")
			since := w.since(t)
			w.message(t, key, map[string]any{"body": "And the date.", "in_reply_to": root}, "alice")
			event = w.written(t, eventType, since)
		case "message.edited":
			message := w.message(t, key, map[string]any{"body": "Status, please."}, "alice")
			since := w.since(t)
			w.must(t, http.MethodPatch, "/api/v1/messages/"+message, map[string]any{"body": "Status and date, please."}, "alice")
			event = w.written(t, eventType, since)
		case "message.deleted":
			message := w.message(t, key, map[string]any{"body": "Status, please."}, "alice")
			since := w.since(t)
			w.must(t, http.MethodDelete, "/api/v1/messages/"+message, nil, "alice")
			event = w.written(t, eventType, since)
		default:
			event = w.actOnComment(t, eventType, func() string {
				return w.comment(t, comments, map[string]any{"body": "Is this on track?"}, "alice")
			})
		}
		return w.of(event, want)
	}
}

func atCommitPrimaryCredits(eventType string) func(t *testing.T) atCommitCase {
	return func(t *testing.T) atCommitCase {
		w := newAtCommitWorld(t, testServerOptions{})
		key, _ := w.issue(t)
		w.credit(t, key, atCommitCredited)
		event := w.actOnComment(t, eventType, func() string {
			return w.comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Is the spec right?"}, "alice")
		})
		return w.of(event, map[atCommitAddressee]string{sessionAddressee(atCommitCredited): "credit"})
	}
}

func atCommitThreadMember(eventType string) func(t *testing.T) atCommitCase {
	return func(t *testing.T) atCommitCase {
		w := newAtCommitWorld(t, testServerOptions{})
		key, _ := w.issue(t)
		comments := "/api/v1/issues/" + key + "/comments"
		root := w.comment(t, comments, map[string]any{"body": "Here is the plan."}, atCommitWriter)
		event := w.actOnComment(t, eventType, func() string {
			return w.comment(t, comments, map[string]any{"body": "Looks right.", "reply_to": root}, "alice")
		})
		return w.of(event, map[atCommitAddressee]string{sessionAddressee(atCommitWriter): "author"})
	}
}

func atCommitThreadDocumentCredit(eventType string) func(t *testing.T) atCommitCase {
	return func(t *testing.T) atCommitCase {
		w := newAtCommitWorld(t, testServerOptions{})
		comments := "/api/v1/artifacts/" + w.projectDocument(t, atCommitCredited) + "/comments"
		root := w.comment(t, comments, map[string]any{"body": "On this guide."}, "alice")
		event := w.actOnComment(t, eventType, func() string {
			return w.comment(t, comments, map[string]any{"body": "And its second part.", "reply_to": root}, "alice")
		})
		return w.of(event, map[atCommitAddressee]string{sessionAddressee(atCommitCredited): "credit"})
	}
}

func atCommitDocumentCredit(eventType string) func(t *testing.T) atCommitCase {
	return func(t *testing.T) atCommitCase {
		w := newAtCommitWorld(t, testServerOptions{})
		comments := "/api/v1/artifacts/" + w.projectDocument(t, atCommitCredited) + "/comments"
		event := w.actOnComment(t, eventType, func() string {
			return w.comment(t, comments, map[string]any{"body": "On this guide."}, "alice")
		})
		return w.of(event, map[atCommitAddressee]string{sessionAddressee(atCommitCredited): "credit"})
	}
}

func atCommitRootAuthor(eventType string) func(t *testing.T) atCommitCase {
	return func(t *testing.T) atCommitCase {
		w := newAtCommitWorld(t, testServerOptions{})
		key, _ := w.issue(t)
		event := w.actOnComment(t, eventType, func() string {
			return w.comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Here is the plan."}, atCommitWriter)
		})
		return w.of(event, map[atCommitAddressee]string{sessionAddressee(atCommitWriter): "author"})
	}
}

// No route writes a replying message.created, so this fixture uses the server's broker.
func atCommitRepliedMessage(eventType string) func(t *testing.T) atCommitCase {
	return func(t *testing.T) atCommitCase {
		w := newAtCommitWorld(t, testServerOptions{})
		key, _ := w.issue(t)
		root := w.message(t, key, map[string]any{"body": "Status: green."}, atCommitAuthor)
		reply := map[string]any{"body": "Thanks.", "in_reply_to": root}
		var event int64
		switch eventType {
		case "message.created":
			alice := model.Actor{Kind: "user", ID: "alice"}
			message := model.Message{
				ID: uuid.NewString(), IssueKey: &key, Author: alice, Body: "Thanks.", InReplyTo: &root, CreatedAt: time.Now().UTC(),
			}
			event = w.brokerAppend(t, messageEvent(message, eventType, alice,
				messageReplyThread{ReplyBody: messageReplyPreview("Status: green.")}.payload(message, model.ReferenceChanges{})))
		case "message.answered":
			since := w.since(t)
			w.message(t, key, reply, "alice")
			event = w.written(t, eventType, since)
		case "message.edited":
			id := w.message(t, key, reply, "alice")
			since := w.since(t)
			w.must(t, http.MethodPatch, "/api/v1/messages/"+id, map[string]any{"body": "Thanks, noted."}, "alice")
			event = w.written(t, eventType, since)
		case "message.deleted":
			id := w.message(t, key, reply, "alice")
			since := w.since(t)
			w.must(t, http.MethodDelete, "/api/v1/messages/"+id, nil, "alice")
			event = w.written(t, eventType, since)
		}
		return w.of(event, map[atCommitAddressee]string{sessionAddressee(atCommitAuthor): "author"})
	}
}

// No route reopens an ask-thread comment, so the fixture uses the server's broker
// with the resolve event's actor and payload.
func atCommitAskFollower(eventType string) func(t *testing.T) atCommitCase {
	return func(t *testing.T) atCommitCase {
		w := newAtCommitWorld(t, testServerOptions{})
		key, spec := w.issue(t)
		want := map[atCommitAddressee]string{sessionAddressee(atCommitAsker): "follower"}
		var event int64
		switch eventType {
		case "ask.edited":
			ask := w.ask(t, key, atCommitAsker)
			since := w.since(t)
			w.must(t, http.MethodPatch, "/api/v1/asks/"+ask, map[string]any{"question": "Should we ship today?"}, "alice")
			event = w.written(t, eventType, since)
		case "ask.resolved":
			ask := w.ask(t, key, atCommitAsker)
			since := w.since(t)
			w.must(t, http.MethodPost, "/api/v1/asks/"+ask+"/resolve", map[string]any{"kind": "resolved", "reason": "Settled elsewhere."}, "alice")
			event = w.written(t, eventType, since)
		case "ask.answered":
			ask := w.ask(t, key, atCommitAsker)
			since := w.since(t)
			answerWithText(t, w.handler, ask, "Ship it.", nil)
			event = w.written(t, eventType, since)
		case "ask.handed_back":
			ask := w.requestApproval(t, spec, atCommitAsker)
			w.must(t, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+atCommitFollower, nil, "alice")
			event = w.handBack(t, key, spec, atCommitAsker)
			want = map[atCommitAddressee]string{sessionAddressee(atCommitFollower): "follower"}
		case "comment.reopened":
			ask := w.ask(t, key, atCommitAsker)
			comment := w.comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Which pool size?", "ask_id": ask}, "alice")
			since := w.since(t)
			w.must(t, http.MethodPost, "/api/v1/comments/"+comment+"/resolve", map[string]any{}, "alice")
			resolved := w.written(t, "comment.resolved", since)
			var actor model.Actor
			var payload map[string]any
			if err := w.database.Pool.QueryRow(context.Background(),
				`select actor, payload from events where id = $1`, resolved).Scan(&actor, &payload); err != nil {
				t.Fatalf("read comment.resolved event %d: %v", resolved, err)
			}
			event = w.brokerAppend(t, issueOwner(key).event(eventType, actor, payload))
		default:
			ask := w.ask(t, key, atCommitAsker)
			event = w.actOnComment(t, eventType, func() string {
				return w.comment(t, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Which pool size?", "ask_id": ask}, "alice")
			})
		}
		return w.of(event, want)
	}
}

func atCommitLeaverMentioned(edit bool) func(t *testing.T) atCommitCase {
	return func(t *testing.T) atCommitCase {
		w := newAtCommitWorld(t, testServerOptions{})
		key, _ := w.issue(t)
		comments := "/api/v1/issues/" + key + "/comments"
		root := w.comment(t, comments, map[string]any{"body": "Which day do we cut the release?"}, "alice")
		w.comment(t, comments, map[string]any{"body": "Friday.", "reply_to": root}, atCommitWriter)
		w.comment(t, comments, map[string]any{"body": "Thursday.", "reply_to": root}, atCommitLeaver)
		w.leave(t, root, atCommitLeaver)
		event := w.mention(t, comments, map[string]any{"reply_to": root}, "session:"+atCommitLeaver, edit)
		return w.of(event, map[atCommitAddressee]string{
			sessionAddressee(atCommitWriter): "author",
			sessionAddressee(atCommitLeaver): "author",
		})
	}
}

func atCommitCreditMentioned(edit bool) func(t *testing.T) atCommitCase {
	return func(t *testing.T) atCommitCase {
		w := newAtCommitWorld(t, testServerOptions{})
		key, _ := w.issue(t)
		w.claim(t, key, atCommitClaimant)
		w.credit(t, key, atCommitCredited)
		event := w.mention(t, "/api/v1/issues/"+key+"/comments", map[string]any{
			"anchor": map[string]any{"artifact": "spec", "quote": "before"},
		}, "session:"+atCommitCredited, edit)
		return w.of(event, map[atCommitAddressee]string{
			sessionAddressee(atCommitClaimant): "claimant",
			sessionAddressee(atCommitCredited): "credit",
		})
	}
}

// The stand-in listener refuses every send to atCommitRefused.
func atCommitEditAfterMention(leaver, state string) func(t *testing.T) atCommitCase {
	return func(t *testing.T) atCommitCase {
		listener, sends := newMentionListener(t)
		sends.mu.Lock()
		sends.refused[atCommitRefused] = struct{}{}
		sends.mu.Unlock()
		w := newAtCommitWorld(t, testServerOptions{envoyURL: listener.URL})
		key, _ := w.issue(t)
		comments := "/api/v1/issues/" + key + "/comments"
		root := w.comment(t, comments, map[string]any{"body": "Which day do we cut the release?"}, "alice")
		w.comment(t, comments, map[string]any{"body": "Friday.", "reply_to": root}, atCommitWriter)
		w.comment(t, comments, map[string]any{"body": "Thursday.", "reply_to": root}, leaver)
		w.leave(t, root, leaver)
		reply := w.comment(t, comments, map[string]any{
			"body": "Can you confirm?", "reply_to": root, "mentions": []map[string]any{{"target": "session:" + leaver}},
		}, "alice")
		relaySeededIntents(t, w.served, w.database, reply)
		w.mentionSettled(t, reply, "session:"+leaver, state)
		since := w.since(t)
		w.must(t, http.MethodPatch, "/api/v1/comments/"+reply, map[string]any{"body": "Can you confirm Friday?"}, "alice")
		want := map[atCommitAddressee]string{sessionAddressee(atCommitWriter): "author"}
		if state == "failed" {
			want[sessionAddressee(leaver)] = "author"
		}
		return w.single(t, "comment.edited", since, want)
	}
}

func atCommitMentioned(route, mentioned string, edit bool) func(t *testing.T) atCommitCase {
	return func(t *testing.T) atCommitCase {
		w := newAtCommitWorld(t, testServerOptions{})
		key, _ := w.issue(t)
		w.route(t, key, route)
		event := w.mention(t, "/api/v1/issues/"+key+"/comments", map[string]any{}, mentioned, edit)
		parsed, err := model.ParseRoute(route)
		if err != nil {
			t.Fatalf("parse the route %q: %v", route, err)
		}
		return w.of(event, map[atCommitAddressee]string{{kind: parsed.Kind, id: parsed.ID}: "route"})
	}
}
