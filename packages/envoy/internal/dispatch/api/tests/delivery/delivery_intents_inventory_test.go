//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestEveryWriterOfADeliveryCommitsItsIntentsInItsOwnTransaction is the inventory of the writes
// that make a delivery (dispatch://INFRA-7343, R1; plan v9, W1 and W3). Its predicate
// (deliveryWriteRoutes) walks every route the table mounts and selects each write route whose
// request type declares a member named mentions, target or session_ids, whose path names a
// session's messages, or whose request is a comment's create or edit (a comment's body names
// parties, text.ExtractAt), and the four Retry routes by their patterns. Each route it selects is
// a row of this test or an exemption with its reason, and one that is neither fails by name, as
// does a row or an exemption of a route it does not select.
//
// Each row writes through its route on a server whose beforeDeliveryCommit reads, inside the
// write's own transaction and before its commit, the delivery intents that transaction holds and
// the committed ones do not: one per addressee, each with the columns of the plan's W2 and the
// dedupe id of its D2, its event that write's own event (the post's first event for a Retry), and
// the claim its attempt row holds. The row is then written again and rolled back at that seam,
// and none of what the second run held is there after. While each request runs the listener
// stand-in takes no send and no role lookup, and for every row but the broadcast's, whose reads
// of its sessions stay before its transaction (the plan's D3), no call at all.
//
// Three more rows repeat a keyed write - a comment, a message, a broadcast - under its key: the
// repeat answers the first run's answer, commits no intent and no attempt, and calls nothing of
// the listener.
func TestEveryWriterOfADeliveryCommitsItsIntentsInItsOwnTransaction(t *testing.T) {
	t.Parallel()
	rig := newInventoryRig(t)
	rows := rig.Rows()
	exempt := map[string]string{
		"POST /api/v1/comments/{id}/reply": "a session's reply to a mention: its target names the attempt it answers, " +
			"and it opens no attempt and makes no delivery",
		"POST /api/v2/comments/{id}/replies": "a session's reply to a mention: its target names the attempt it answers, " +
			"and it opens no attempt and makes no delivery",
		"POST /api/v2/issues/{key}/notice-comments": "a daemon's notice comment: mentions is declared only to refuse it, " +
			"and the route escapes every party reference in the body so it opens no attempt and makes no delivery",
	}
	selected := deliveryWriteRoutes()
	covered := map[string][]string{}
	for _, row := range rows {
		for _, route := range row.routes {
			covered[route] = append(covered[route], row.name)
		}
	}
	for _, route := range slices.Sorted(maps.Keys(selected)) {
		if _, exempted := exempt[route]; len(covered[route]) == 0 && !exempted {
			t.Errorf("%s makes a delivery (%s) and is neither a row of this test nor an exemption with its reason", route, selected[route])
		}
	}
	for _, route := range slices.Sorted(maps.Keys(covered)) {
		if _, ok := selected[route]; !ok {
			t.Errorf("the rows %q name %s, which the predicate does not select as a write that makes a delivery", covered[route], route)
		}
	}
	for _, route := range slices.Sorted(maps.Keys(exempt)) {
		if _, ok := selected[route]; !ok {
			t.Errorf("%s is exempt (%s), and the predicate does not select it", route, exempt[route])
		}
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) { rig.Check(t, row) })
	}
	for _, keyed := range rig.keyedRows() {
		t.Run(keyed.name, func(t *testing.T) { rig.checkRepeat(t, keyed) })
	}
}

func TestCommentRedeliveryReturnsItsProvenRequester(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	requester := testserver.NewBrokerCaller(t)
	recipient := testserver.NewBrokerCaller(t)
	const requesterToken = "comment-redelivery-requester"
	const recipientToken = "comment-redelivery-recipient"
	const recipientSession = "ses_112233445566"
	const target = "session:" + recipientSession
	const otherTarget = "session:ses_223344556677"
	const wrongAttempt = 41
	rig.Broker.Says(requesterToken, apitest.PersonScopedTokenAnswer(requester.Jkt))
	answer := apitest.PersonScopedTokenAnswer(recipient.Jkt)
	answer.Session = recipientSession
	rig.Broker.Says(recipientToken, answer)

	issue := apitest.CreateInteractionIssue(t, rig.Handler, "BRQ", "Comment redelivery", "# Spec\n")
	comment := testserver.SeededID(t, rig, "comment", "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A comment with two mention targets.",
		"mentions": []map[string]any{
			{"target": target, "delivery": "steer"},
			{"target": otherTarget, "delivery": "steer"},
		},
	})
	path := "/api/v1/comments/" + comment
	refused := rig.Serve(recipient.Presenting(t, http.MethodPost, path+"/deliveries", recipientToken, map[string]any{
		"target": target, "delivery": "aside", "actor": map[string]string{"kind": "session", "id": apitest.BrokerTestSession},
	}))
	apitest.RequireTaken(t, "the recipient cannot request as the other session", refused, http.StatusForbidden)
	if got := apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code; got != "ACTOR_SESSION_MISMATCH" {
		t.Fatalf("forged actor refusal = %q, want ACTOR_SESSION_MISMATCH", got)
	}

	response := rig.Serve(requester.Presenting(t, http.MethodPost, path+"/deliveries", requesterToken, map[string]any{
		"target": target, "delivery": "aside", "attempt": wrongAttempt,
		"requested_by": map[string]string{"kind": "session", "id": recipientSession},
	}))
	apitest.RequireTaken(t, "redelivery", response, http.StatusCreated)
	type deliveryRow struct {
		model.CommentDelivery
		RequestedBy json.RawMessage `json:"requested_by"`
	}
	post := apitest.DecodeBody[deliveryRow](t, response)
	if post.CommentID != comment || post.Target != target || post.Attempt != 2 || post.Delivery != "aside" || post.State != "pending" {
		t.Fatalf("redelivery should return the pending next attempt for %s and %s: %s", comment, target, response.Body.String())
	}

	ctx := t.Context()
	var stored []byte
	if err := rig.Database.Pool.QueryRow(ctx, `
		select requested_by from comment_deliveries where comment_id = $1 and target = $2 and attempt = 2
	`, comment, target).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var actor struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
		Act  struct {
			Session       string          `json:"session"`
			SessionProven bool            `json:"session_proven"`
			TokenID       json.RawMessage `json:"token_id"`
		} `json:"act"`
	}
	if err := json.Unmarshal(stored, &actor); err != nil {
		t.Fatalf("decode persisted requester %s: %v", stored, err)
	}
	if actor.Kind != "session" || actor.ID != apitest.BrokerTestSession ||
		actor.Act.Session != apitest.BrokerTestSession || !actor.Act.SessionProven || actor.Act.TokenID != nil {
		t.Fatalf("persisted requester = %s, want the proven broker session %s without a personal token ID", stored, apitest.BrokerTestSession)
	}
	if len(post.RequestedBy) == 0 || !apitest.SameJSON(t, post.RequestedBy, stored) {
		t.Errorf("pending POST requested_by = %s, want persisted requester %s", post.RequestedBy, stored)
	}

	wrong := rig.Serve(recipient.Presenting(t, http.MethodPost, path+"/reply", recipientToken, map[string]any{
		"target": target, "attempt": wrongAttempt, "error": "Wrong attempt.",
	}))
	apitest.RequireTaken(t, "the recipient cannot answer a nonexistent attempt", wrong, http.StatusNotFound)
	recipientError := rig.Serve(recipient.Presenting(t, http.MethodPost, path+"/reply", recipientToken, map[string]any{
		"target": target, "attempt": 2, "error": "The recipient declined.",
	}))
	apitest.RequireTaken(t, "the recipient reports an error for its attempt", recipientError, http.StatusOK)
	var eventActor string
	if err := rig.Database.Pool.QueryRow(ctx, `
		select actor->>'id' from events
		where type = 'comment.delivery' and payload->>'comment_id' = $1 and payload->>'target' = $2 and payload->>'attempt' = '2'
	`, comment, target).Scan(&eventActor); err != nil || eventActor != recipientSession {
		t.Fatalf("delivery event actor = %q (%v), want recipient %s", eventActor, err, recipientSession)
	}

	read := rig.Serve(requester.Presenting(t, http.MethodGet, path, requesterToken, nil))
	apitest.RequireTaken(t, "read the comment", read, http.StatusOK)
	deliveries := apitest.DecodeBody[struct {
		Comment struct {
			Deliveries []deliveryRow `json:"deliveries"`
		} `json:"comment"`
	}](t, read).Comment.Deliveries
	if len(deliveries) != 3 {
		t.Fatalf("read %d delivery rows, want two original attempts and one redelivery: %s", len(deliveries), read.Body.String())
	}
	for _, row := range deliveries {
		if row.Attempt == 1 && (row.Target == target || row.Target == otherTarget) {
			if row.RequestedBy != nil {
				t.Errorf("attempt 1 for %s has requested_by %s, want it omitted for the older row", row.Target, row.RequestedBy)
			}
			continue
		}
		if row.CommentID != comment || row.Target != target || row.Attempt != 2 || row.Delivery != "aside" || row.State != "failed" {
			t.Errorf("read-back row = %+v, want the failed redelivery for %s and %s", row.CommentDelivery, comment, target)
		}
		if len(row.RequestedBy) == 0 || !apitest.SameJSON(t, row.RequestedBy, stored) {
			t.Errorf("GET requested_by = %s, want persisted requester %s", row.RequestedBy, stored)
		}
	}
}

var deliveryRetryRoutes = []string{
	"POST /api/v1/comments/{id}/deliveries", "POST /api/v2/comments/{id}/deliveries",
	"POST /api/v1/messages/{id}/deliveries", "POST /api/v2/messages/{id}/deliveries",
}

func deliveryWriteRoutes() map[string]string {
	selected := map[string]string{}
	for _, route := range api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})) {
		if route.Method == http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		var why []string
		for _, request := range routeRequestTypes(route) {
			if request == reflect.TypeFor[core.CommentInputForTest]() || request == reflect.TypeFor[api.EditCommentInputForTest]() {
				why = append(why, "its request is "+request.Name())
			}
			for _, member := range deliveryMembersOf(request) {
				why = append(why, "its request "+request.Name()+" declares "+member)
			}
		}
		if strings.Contains(route.Pattern, "{session_id}") && strings.HasSuffix(route.Pattern, "/messages") {
			why = append(why, "its path names a session's messages")
		}
		if slices.Contains(deliveryRetryRoutes, name) {
			why = append(why, "it is a Retry")
		}
		if len(why) > 0 {
			selected[name] = strings.Join(why, "; ")
		}
	}
	return selected
}

func routeRequestTypes(route core.ApiRouteForTest) []reflect.Type {
	var requests []any
	switch route.Body.Kind {
	case core.BodyStateUnionForTest, core.BodyKindUnionForTest:
		for _, arm := range slices.Sorted(maps.Keys(route.Body.Arms)) {
			requests = append(requests, route.Body.Arms[arm])
		}
	default:
		requests = append(requests, core.ApiRouteShapeForTest(route).Request)
	}
	var types []reflect.Type
	for _, request := range requests {
		if request != nil {
			types = append(types, reflect.TypeOf(request))
		}
	}
	return types
}

func deliveryMembersOf(request reflect.Type) []string {
	for request.Kind() == reflect.Pointer {
		request = request.Elem()
	}
	if request.Kind() != reflect.Struct {
		return nil
	}
	var members []string
	for index := range request.NumField() {
		field := request.Field(index)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if field.Anonymous && name == "" {
			members = append(members, deliveryMembersOf(field.Type)...)
			continue
		}
		if name == "" {
			name = field.Name
		}
		if name == "mentions" || name == "target" || name == "session_ids" {
			members = append(members, name)
		}
	}
	return members
}

type inventoryRig struct {
	*intentRig
	document string
	commits  *deliveryCommits
}

func newInventoryRig(t *testing.T) *inventoryRig {
	t.Helper()
	steer := []string{"steer"}
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-alpha": {title: "alpha", capabilities: steer},
		"s-beta":  {title: "beta", capabilities: steer},
	}, map[string]string{"r-alpha": "s-alpha"})
	rig := &inventoryRig{intentRig: newIntentRig(t, "INV", listener, nil, testserver.TestServerOptions{})}
	rig.document = testserver.CreateProjectDocument(t, rig.handler, "INV", "Inventory notes", "# Inventory notes\n").ID
	rig.commits = &deliveryCommits{database: rig.database}
	(*api.ServerBeforeDeliveryCommitForTest(rig.served)) = rig.commits.beforeCommit
	return rig
}

type deliveryCommits struct {
	database *store.Store

	mu       sync.Mutex
	reading  bool
	rollback bool
	held     []heldDeliveryWrite
}

type heldDeliveryWrite struct {
	write   core.DeliveryWriteForTest
	intents []model.DeliveryIntent
	events  map[int64]heldIntentEvent
	claims  map[string]*time.Time
	err     error
}

type heldIntentEvent struct {
	kind string
	seq  int64
	post string
}

func (c *deliveryCommits) beforeCommit(ctx context.Context, tx pgx.Tx, write core.DeliveryWriteForTest) error {
	c.mu.Lock()
	reading, rollback := c.reading, c.rollback
	c.mu.Unlock()
	if !reading {
		return nil
	}
	held := c.Read(ctx, tx, write)
	c.mu.Lock()
	c.held = append(c.held, held)
	c.mu.Unlock()
	switch {
	case held.err != nil:
		return held.err
	case rollback:
		return core.ErrorfForTest(apicode.DatabaseUnavailable, "the test rolls this write back at its seam before the commit")
	}
	return nil
}

func (c *deliveryCommits) Read(ctx context.Context, tx pgx.Tx, write core.DeliveryWriteForTest) heldDeliveryWrite {
	held := heldDeliveryWrite{write: write, events: map[int64]heldIntentEvent{}, claims: map[string]*time.Time{}}
	inTransaction, err := testserver.ReadDeliveryIntents(ctx, tx, `true`)
	if err != nil {
		held.err = fmt.Errorf("read delivery_intents through the write's own transaction: %w", err)
		return held
	}
	committed, err := testserver.ReadDeliveryIntents(context.Background(), c.database.Pool, `true`)
	if err != nil {
		held.err = fmt.Errorf("read the committed delivery_intents: %w", err)
		return held
	}
	for _, intent := range inTransaction {
		if !slices.ContainsFunc(committed, func(before model.DeliveryIntent) bool { return before.ID == intent.ID }) {
			held.intents = append(held.intents, intent)
		}
	}
	for _, intent := range held.intents {
		if intent.EventID != nil {
			var event heldIntentEvent
			if err := tx.QueryRow(ctx, `
				select type, seq, coalesce(payload ->> 'id', '') from events where id = $1
			`, *intent.EventID).Scan(&event.kind, &event.seq, &event.post); err != nil {
				held.err = fmt.Errorf("read event %d of intent %s through the write's transaction: %w", *intent.EventID, intent.ID, err)
				return held
			}
			held.events[*intent.EventID] = event
		}
		var claimed *time.Time
		if intent.PostKind == model.IntentPostComment {
			err = tx.QueryRow(ctx, `
				select claimed_at from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3
			`, intent.PostID, intent.Target, intent.Attempt).Scan(&claimed)
		} else {
			err = tx.QueryRow(ctx, `
				select claimed_at from message_deliveries where message_id = $1 and attempt = $2
			`, intent.PostID, intent.Attempt).Scan(&claimed)
		}
		if err != nil {
			held.err = fmt.Errorf("read the attempt row of intent %s (%s %s attempt %d) through the write's transaction: %w",
				intent.ID, intent.PostID, intent.Target, intent.Attempt, err)
			return held
		}
		held.claims[intent.ID] = claimed
	}
	return held
}

func (rig *inventoryRig) during(rollback bool, send func() *httptest.ResponseRecorder) (*httptest.ResponseRecorder, []heldDeliveryWrite, []listenerRequest) {
	c := rig.commits
	c.mu.Lock()
	c.reading, c.rollback = true, rollback
	mark := len(c.held)
	c.mu.Unlock()
	heard := rig.listened.Mark()
	response := send()
	c.mu.Lock()
	c.reading, c.rollback = false, false
	held := slices.Clone(c.held[mark:])
	c.mu.Unlock()
	return response, held, rig.listened.Since(heard)
}

type inventoryRow struct {
	name      string
	routes    []string
	prepare   func(t *testing.T) inventoryWrite
	status    int
	broadcast bool
}

type inventoryWrite struct {
	send   func() *httptest.ResponseRecorder
	expect func(t *testing.T, response *httptest.ResponseRecorder) inventoryExpectation
}

type inventoryExpectation struct {
	postKind, postID string
	intents          []wantIntent
}

type wantIntent struct {
	postKind, postID, target string
	attempt                  int
	addressee, reason        string
	dedupeID                 string
	eventType, eventPost     string
	eventOwner               string
}

func mentionIntent(comment, target string, attempt int, eventType, owner string) wantIntent {
	return wantIntent{
		postKind: model.IntentPostComment, postID: comment, target: target, attempt: attempt,
		addressee: addresseeOf(target), reason: model.IntentReasonMention,
		dedupeID:  model.CommentMentionIdempotencyKey(comment, target, "steer", attempt),
		eventType: eventType, eventPost: comment, eventOwner: owner,
	}
}

func messageIntent(kind, message, target string, attempt int, reason, owner string) wantIntent {
	return wantIntent{
		postKind: kind, postID: message, target: target, attempt: attempt,
		addressee: addresseeOf(target), reason: reason, dedupeID: message + ":steer",
		eventType: "message.created", eventPost: message, eventOwner: owner,
	}
}

func addresseeOf(target string) string {
	if role, ok := strings.CutPrefix(target, "role:"); ok {
		return role
	}
	return strings.TrimPrefix(target, "session:")
}

func (rig *inventoryRig) Rows() []inventoryRow {
	issueOwner, documentOwner := "issue:"+rig.issue, "artifact:"+rig.document
	var rows []inventoryRow
	for _, owner := range []struct {
		name, pattern, path, owner string
	}{
		{"an issue", "/issues/{key}/comments", "/issues/" + rig.issue + "/comments", issueOwner},
		{"a document", "/artifacts/{id}/comments", "/artifacts/" + rig.document + "/comments", documentOwner},
	} {
		for _, version := range []string{"v1", "v2"} {
			for _, target := range []string{"session:s-alpha", "role:r-alpha"} {
				rows = append(rows, inventoryRow{
					name:    fmt.Sprintf("a comment on %s mentioning %s (%s)", owner.name, target, version),
					routes:  []string{"POST /api/" + version + owner.pattern},
					prepare: rig.CommentCreate("/api/"+version+owner.path, target, owner.owner),
					status:  http.StatusCreated,
				})
			}
		}
	}
	for _, version := range []string{"v1", "v2"} {
		rows = append(rows,
			inventoryRow{
				name: "the edit of a comment that adds a mention (" + version + ")", routes: []string{"PATCH /api/" + version + "/comments/{id}"},
				prepare: rig.commentEdit(version), status: http.StatusOK,
			},
			inventoryRow{
				name: "a message to a session on the agents route (" + version + ")", routes: []string{"POST /api/" + version + "/agents/{session_id}/messages"},
				prepare: rig.agentMessage(version), status: http.StatusCreated,
			},
			inventoryRow{
				name: "a message to a role on the issue route (" + version + ")", routes: []string{"POST /api/" + version + "/issues/{key}/messages"},
				prepare: rig.roleMessage(version), status: http.StatusCreated,
			},
			inventoryRow{
				name: "a broadcast to two sessions (" + version + ")", routes: []string{"POST /api/" + version + "/broadcasts"},
				prepare: rig.broadcast(version), status: http.StatusCreated, broadcast: true,
			},
			inventoryRow{
				name: "a Retry of a mention (" + version + ")", routes: []string{"POST /api/" + version + "/comments/{id}/deliveries"},
				prepare: rig.mentionRetry(version), status: http.StatusCreated,
			},
			inventoryRow{
				name: "a Retry of a message (" + version + ")", routes: []string{"POST /api/" + version + "/messages/{id}/deliveries"},
				prepare: rig.messageRetry(version), status: http.StatusCreated,
			},
		)
	}
	return rows
}

func inventoryBody(what string) string {
	return what + " (" + uuid.NewString() + ")"
}

func writtenPostID(t *testing.T, what string, response *httptest.ResponseRecorder, want int) string {
	t.Helper()
	if response.Code != want {
		t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), want)
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
}

func (rig *inventoryRig) CommentCreate(path, target, owner string) func(*testing.T) inventoryWrite {
	return func(t *testing.T) inventoryWrite {
		body := inventoryBody("An inventory comment with a mention")
		return inventoryWrite{
			send: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.handler, http.MethodPost, path,
					map[string]any{"body": body, "mentions": []map[string]any{{"target": target}}}, "alice")
			},
			expect: func(t *testing.T, response *httptest.ResponseRecorder) inventoryExpectation {
				comment := writtenPostID(t, "the comment's create", response, http.StatusCreated)
				return inventoryExpectation{postKind: model.IntentPostComment, postID: comment,
					intents: []wantIntent{mentionIntent(comment, target, 1, "comment.created", owner)}}
			},
		}
	}
}

func (rig *inventoryRig) MentionedComment(t *testing.T, what, target string) string {
	t.Helper()
	return writtenPostID(t, "set up "+what, apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
		map[string]any{"body": inventoryBody(what), "mentions": []map[string]any{{"target": target}}}, "alice"), http.StatusCreated)
}

func (rig *inventoryRig) commentEdit(version string) func(*testing.T) inventoryWrite {
	return func(t *testing.T) inventoryWrite {
		comment := rig.MentionedComment(t, "An inventory comment an edit adds a mention to", "session:s-alpha")
		return inventoryWrite{
			send: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.handler, http.MethodPatch, "/api/"+version+"/comments/"+comment,
					map[string]any{"body": inventoryBody("Now for [beta](dispatch://agent/s-beta) as well")}, "alice")
			},
			expect: func(t *testing.T, response *httptest.ResponseRecorder) inventoryExpectation {
				if response.Code != http.StatusOK {
					t.Fatalf("the comment's edit: status=%d body=%s, want 200", response.Code, response.Body.String())
				}
				return inventoryExpectation{postKind: model.IntentPostComment, postID: comment,
					intents: []wantIntent{mentionIntent(comment, "session:s-beta", 1, "comment.edited", "issue:"+rig.issue)}}
			},
		}
	}
}

func (rig *inventoryRig) agentMessage(version string) func(*testing.T) inventoryWrite {
	return func(t *testing.T) inventoryWrite {
		body := inventoryBody("An inventory message to a session")
		return inventoryWrite{
			send: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/agents/s-alpha/messages",
					map[string]any{"body": body, "delivery": "steer"}, "alice")
			},
			expect: func(t *testing.T, response *httptest.ResponseRecorder) inventoryExpectation {
				message := writtenPostID(t, "the message's create", response, http.StatusCreated)
				return inventoryExpectation{postKind: model.IntentPostMessage, postID: message, intents: []wantIntent{
					messageIntent(model.IntentPostMessage, message, "session:s-alpha", 1, model.IntentReasonDirect, "agent:s-alpha"),
				}}
			},
		}
	}
}

func (rig *inventoryRig) roleMessage(version string) func(*testing.T) inventoryWrite {
	return func(t *testing.T) inventoryWrite {
		body := inventoryBody("An inventory message to a role")
		return inventoryWrite{
			send: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/issues/"+rig.issue+"/messages",
					map[string]any{"body": body, "target": "role:r-alpha", "delivery": "steer"}, "alice")
			},
			expect: func(t *testing.T, response *httptest.ResponseRecorder) inventoryExpectation {
				message := writtenPostID(t, "the message's create", response, http.StatusCreated)
				return inventoryExpectation{postKind: model.IntentPostMessage, postID: message, intents: []wantIntent{
					messageIntent(model.IntentPostMessage, message, "role:r-alpha", 1, model.IntentReasonDirect, "issue:"+rig.issue),
				}}
			},
		}
	}
}

type broadcastAnswer struct {
	ID         string `json:"id"`
	Recipients []struct {
		SessionID string `json:"session_id"`
		Message   struct {
			ID string `json:"id"`
		} `json:"message"`
	} `json:"recipients"`
}

func (rig *inventoryRig) broadcast(version string) func(*testing.T) inventoryWrite {
	return func(t *testing.T) inventoryWrite {
		body := inventoryBody("An inventory broadcast")
		return inventoryWrite{
			send: func() *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/broadcasts",
					map[string]any{"body": body, "delivery": "steer", "session_ids": []string{"s-alpha", "s-beta"}}, "alice", uuid.NewString())
			},
			expect: func(t *testing.T, response *httptest.ResponseRecorder) inventoryExpectation {
				if response.Code != http.StatusCreated {
					t.Fatalf("the broadcast's create: status=%d body=%s, want 201", response.Code, response.Body.String())
				}
				answer := apitest.DecodeBody[broadcastAnswer](t, response)
				expectation := inventoryExpectation{postKind: model.IntentPostBroadcast, postID: answer.ID}
				for _, recipient := range answer.Recipients {
					expectation.intents = append(expectation.intents, messageIntent(model.IntentPostBroadcast, recipient.Message.ID,
						"session:"+recipient.SessionID, 1, model.IntentReasonBroadcast, "agent:"+recipient.SessionID))
				}
				if len(expectation.intents) != 2 {
					t.Fatalf("the broadcast answered %d recipients, want s-alpha and s-beta: %s", len(expectation.intents), response.Body.String())
				}
				return expectation
			},
		}
	}
}

func (rig *inventoryRig) mentionRetry(version string) func(*testing.T) inventoryWrite {
	return func(t *testing.T) inventoryWrite {
		comment := rig.MentionedComment(t, "An inventory comment whose mention is retried", "session:s-alpha")
		return inventoryWrite{
			send: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/comments/"+comment+"/deliveries",
					map[string]any{"delivery": "steer", "target": "session:s-alpha"}, "alice")
			},
			expect: func(t *testing.T, response *httptest.ResponseRecorder) inventoryExpectation {
				if response.Code != http.StatusCreated {
					t.Fatalf("the mention's Retry: status=%d body=%s, want 201", response.Code, response.Body.String())
				}
				attempt := apitest.DecodeBody[model.CommentDelivery](t, response).Attempt
				return inventoryExpectation{postKind: model.IntentPostComment, postID: comment,
					intents: []wantIntent{mentionIntent(comment, "session:s-alpha", attempt, "comment.created", "issue:"+rig.issue)}}
			},
		}
	}
}

func (rig *inventoryRig) messageRetry(version string) func(*testing.T) inventoryWrite {
	return func(t *testing.T) inventoryWrite {
		message := writtenPostID(t, "set up the message to retry", apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/agents/s-alpha/messages",
			map[string]any{"body": inventoryBody("An inventory message that is retried"), "delivery": "steer"}, "alice"), http.StatusCreated)
		return inventoryWrite{
			send: func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/messages/"+message+"/deliveries",
					map[string]any{"delivery": "steer"}, "alice")
			},
			expect: func(t *testing.T, response *httptest.ResponseRecorder) inventoryExpectation {
				if response.Code != http.StatusCreated {
					t.Fatalf("the message's Retry: status=%d body=%s, want 201", response.Code, response.Body.String())
				}
				attempt := apitest.DecodeBody[model.MessageDelivery](t, response).Attempt
				return inventoryExpectation{postKind: model.IntentPostMessage, postID: message, intents: []wantIntent{
					messageIntent(model.IntentPostMessage, message, "session:s-alpha", attempt, model.IntentReasonDirect, "agent:s-alpha"),
				}}
			},
		}
	}
}

func (rig *inventoryRig) Check(t *testing.T, row inventoryRow) {
	for _, rollback := range []bool{false, true} {
		ending := map[bool]string{false: "the committed run", true: "the run rolled back at the seam"}[rollback]
		write := row.prepare(t)
		response, held, heard := rig.during(rollback, write.send)
		if len(held) != 1 {
			t.Fatalf("%s: the write ran beforeDeliveryCommit %d times before its commit, want once (answered %d %s): "+
				"a writer of a delivery runs it once its write batch has run (dispatch://INFRA-7343, plan v9 Decision 2; its W3 makes each writer commit its intents there)",
				ending, len(held), response.Code, response.Body.String())
		}
		if held[0].err != nil {
			t.Fatalf("%s: the write's transaction holds no delivery intents to read before its commit (dispatch://INFRA-7343's W2 adds delivery_intents): %v",
				ending, held[0].err)
		}
		requireListenerUntouched(t, ending, row.broadcast, heard)
		if rollback {
			if response.Code >= 200 && response.Code < 300 {
				t.Fatalf("%s: the write answered %d %s, want the seam's failure", ending, response.Code, response.Body.String())
			}
			requireRolledBack(t, rig.database, held[0])
			continue
		}
		if response.Code != row.status {
			t.Fatalf("%s: the write answered %d %s, want %d", ending, response.Code, response.Body.String(), row.status)
		}
		requireHeldIntents(t, held[0], write.expect(t, response))
	}
}

func requireListenerUntouched(t *testing.T, ending string, broadcast bool, heard []listenerRequest) {
	t.Helper()
	var refused []string
	for _, call := range heard {
		if !broadcast || call.method != http.MethodGet || strings.HasPrefix(call.path, "/v1/roles/") {
			refused = append(refused, call.String())
		}
	}
	if len(refused) > 0 {
		t.Fatalf("%s: the request called the listener while it ran: %q; a write that makes a delivery sends nothing and resolves no role holder (dispatch://INFRA-7343, R1; its W3)",
			ending, refused)
	}
}

func requireHeldIntents(t *testing.T, held heldDeliveryWrite, want inventoryExpectation) {
	t.Helper()
	if held.write.PostKind != want.postKind || held.write.PostID != want.postID {
		t.Errorf("the seam named the write %s %s, want %s %s", held.write.PostKind, held.write.PostID, want.postKind, want.postID)
	}
	var ids []string
	for _, intent := range held.intents {
		ids = append(ids, intent.ID)
	}
	if named := slices.Sorted(slices.Values(held.write.IntentIDs)); !slices.Equal(named, slices.Sorted(slices.Values(ids))) {
		t.Errorf("the seam named the intents %q, and the write's transaction holds %q of its own", named, ids)
	}
	if len(held.intents) != len(want.intents) {
		t.Fatalf("the write's transaction holds %d delivery intents of its own before its commit, want %d, one per addressee (dispatch://INFRA-7343's W3): %+v",
			len(held.intents), len(want.intents), held.intents)
	}
	for _, expected := range want.intents {
		index := slices.IndexFunc(held.intents, func(intent model.DeliveryIntent) bool {
			return intent.PostID == expected.postID && intent.Target == expected.target
		})
		if index < 0 {
			t.Errorf("the write's transaction holds no intent of %s to %s: %+v", expected.postID, expected.target, held.intents)
			continue
		}
		intent := held.intents[index]
		got := wantIntent{
			postKind: intent.PostKind, postID: intent.PostID, target: intent.Target, attempt: intent.Attempt,
			addressee: intent.Addressee, reason: intent.Reason, dedupeID: intent.DedupeID, eventOwner: intent.EventOwner,
		}
		if intent.EventID != nil {
			event := held.events[*intent.EventID]
			got.eventType, got.eventPost = event.kind, event.post
			if intent.EventSeq != event.seq {
				t.Errorf("intent %s orders by seq %d, and its event %d is seq %d of its owner", intent.ID, intent.EventSeq, *intent.EventID, event.seq)
			}
		}
		if got != expected {
			t.Errorf("the write's intent of %s is\n  %+v\nwant\n  %+v", expected.target, got, expected)
		}
		if intent.Delivery != "steer" || intent.ConnectedOnly {
			t.Errorf("intent %s goes in mode %q, connected_only %t, want steer with no ask for a running session", intent.ID, intent.Delivery, intent.ConnectedOnly)
		}
		if intent.State != model.IntentPending || intent.AttemptCount != 0 || intent.NextAttemptAt != nil || intent.LastError != nil || intent.SettledAt != nil {
			t.Errorf("intent %s is %s with %d tries (next %v, last error %v, settled %v), want pending and untried",
				intent.ID, intent.State, intent.AttemptCount, intent.NextAttemptAt, intent.LastError, intent.SettledAt)
		}
		claim := held.claims[intent.ID]
		if intent.ClaimedAt == nil || claim == nil || !intent.ClaimedAt.Equal(*claim) {
			t.Errorf("intent %s holds the claim %v and its attempt row %v, want the one claim on both (plan v9, Decision 1)", intent.ID, intent.ClaimedAt, claim)
		}
	}
}

func requireRolledBack(t *testing.T, database *store.Store, held heldDeliveryWrite) {
	t.Helper()
	if len(held.intents) == 0 {
		t.Fatalf("the rolled-back write's transaction held no delivery intent before its commit, want its intents there (dispatch://INFRA-7343's W3)")
	}
	ids := make([]string, 0, len(held.intents))
	for _, intent := range held.intents {
		ids = append(ids, intent.ID)
	}
	left, err := testserver.ReadDeliveryIntents(context.Background(), database.Pool, `id = any($1::uuid[])`, ids)
	if err != nil {
		t.Fatalf("read the rolled-back write's intents: %v", err)
	}
	if len(left) > 0 {
		t.Errorf("the write rolled back, and its intents are still there: %+v", left)
	}
	for _, intent := range held.intents {
		var attempts int
		var err error
		if intent.PostKind == model.IntentPostComment {
			err = database.Pool.QueryRow(context.Background(), `
				select count(*) from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3
			`, intent.PostID, intent.Target, intent.Attempt).Scan(&attempts)
		} else {
			err = database.Pool.QueryRow(context.Background(), `
				select count(*) from message_deliveries where message_id = $1 and attempt = $2
			`, intent.PostID, intent.Attempt).Scan(&attempts)
		}
		if err != nil {
			t.Fatalf("read the attempt row of the rolled-back intent %s: %v", intent.ID, err)
		}
		if attempts != 0 {
			t.Errorf("the write rolled back, and attempt %d of %s %s is still there", intent.Attempt, intent.PostID, intent.Target)
		}
	}
}

type keyedRepeatRow struct {
	name  string
	write func(t *testing.T, key string) *httptest.ResponseRecorder
	posts func(t *testing.T, response *httptest.ResponseRecorder) []string
}

func (rig *inventoryRig) keyedRows() []keyedRepeatRow {
	comment := inventoryBody("An inventory comment repeated under its key")
	message := inventoryBody("An inventory message repeated under its key")
	broadcast := inventoryBody("An inventory broadcast repeated under its key")
	return []keyedRepeatRow{
		{
			name: "the repeat of a keyed comment",
			write: func(t *testing.T, key string) *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
					map[string]any{"body": comment, "mentions": []map[string]any{{"target": "session:s-alpha"}}}, "alice", key)
			},
			posts: func(t *testing.T, response *httptest.ResponseRecorder) []string {
				return []string{writtenPostID(t, "the keyed comment", response, http.StatusCreated)}
			},
		},
		{
			name: "the repeat of a keyed message",
			write: func(t *testing.T, key string) *httptest.ResponseRecorder {
				return apitest.PostAgentMessageKeyed(t, rig.handler, "s-alpha", map[string]any{"body": message, "delivery": "steer"}, "alice", key)
			},
			posts: func(t *testing.T, response *httptest.ResponseRecorder) []string {
				return []string{writtenPostID(t, "the keyed message", response, http.StatusCreated)}
			},
		},
		{
			name: "the repeat of a keyed broadcast",
			write: func(t *testing.T, key string) *httptest.ResponseRecorder {
				return apitest.PostBroadcastKeyed(t, rig.handler,
					map[string]any{"body": broadcast, "delivery": "steer", "session_ids": []string{"s-alpha", "s-beta"}}, "alice", key)
			},
			posts: func(t *testing.T, response *httptest.ResponseRecorder) []string {
				if response.Code != http.StatusCreated {
					t.Fatalf("the keyed broadcast: status=%d body=%s, want 201", response.Code, response.Body.String())
				}
				var copies []string
				for _, recipient := range apitest.DecodeBody[broadcastAnswer](t, response).Recipients {
					copies = append(copies, recipient.Message.ID)
				}
				return copies
			},
		},
	}
}

func (rig *inventoryRig) checkRepeat(t *testing.T, row keyedRepeatRow) {
	key := uuid.NewString()
	first := row.write(t, key)
	posts := row.posts(t, first)
	intents := testserver.IntentsOf(t, rig.database, posts...)
	if len(intents) != len(posts) {
		t.Fatalf("the first run of the keyed write committed %d delivery intents, want one for each of %v (dispatch://INFRA-7343's W3): %+v",
			len(intents), posts, intents)
	}
	attempts := attemptRowsOf(t, rig.database, posts)
	repeat, held, heard := rig.during(false, func() *httptest.ResponseRecorder { return row.write(t, key) })
	if repeat.Code != first.Code || !apitest.SameJSON(t, first.Body.Bytes(), repeat.Body.Bytes()) {
		t.Errorf("the repeat under the key answered %d %s, want the first run's answer %d %s",
			repeat.Code, repeat.Body.String(), first.Code, first.Body.String())
	}
	for _, write := range held {
		if write.err != nil || len(write.intents) > 0 || len(write.write.IntentIDs) > 0 {
			t.Errorf("the repeat under the key committed a write holding %+v (%v), want none", write.intents, write.err)
		}
	}
	if len(heard) > 0 {
		t.Errorf("the repeat under the key called the listener: %q, want nothing sent and nothing resolved (dispatch://INFRA-7343, R1)", heard)
	}
	if after := testserver.IntentsOf(t, rig.database, posts...); !reflect.DeepEqual(after, intents) {
		t.Errorf("the repeat under the key left the intents\n  %+v\nwhere the first run committed\n  %+v", after, intents)
	}
	if after := attemptRowsOf(t, rig.database, posts); !slices.Equal(after, attempts) {
		t.Errorf("the repeat under the key left the attempts %q, where the first run committed %q", after, attempts)
	}
}

func attemptRowsOf(t *testing.T, database *store.Store, posts []string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select comment_id::text || ' ' || target || ' ' || attempt || ' ' || state from comment_deliveries
		where comment_id = any($1::uuid[])
		union all
		select message_id::text || ' ' || attempt || ' ' || state from message_deliveries
		where message_id = any($1::uuid[])
		order by 1
	`, posts)
	if err != nil {
		t.Fatalf("read the attempts of %v: %v", posts, err)
	}
	attempts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the attempts of %v: %v", posts, err)
	}
	return attempts
}
