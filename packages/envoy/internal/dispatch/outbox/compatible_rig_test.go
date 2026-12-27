package outbox

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const compatibleClaimant = "s-claimant"

type compatibleRig struct {
	*relayRig
	copies *rolePublisher
	box    *Outbox
}

func newCompatibleRig(t *testing.T, answers, holders map[string]string) *compatibleRig {
	t.Helper()
	rig := newRelayRigOn(t, storetest.OpenRelease1Mapping(t), newStandInListener(t, answers, holders))
	claimIssue(t, rig.database, relayIssue, model.Actor{Kind: "session", ID: compatibleClaimant})
	copies := &rolePublisher{lanePublisher: rig.published}
	deps := rig.deps(t)
	deps.Publisher = copies
	return &compatibleRig{relayRig: rig, copies: copies, box: holding(t, deps)}
}

func (rig *compatibleRig) scan(t *testing.T) {
	t.Helper()
	rig.box.scan(testwait.Context(t), unfenced{})
	rig.pass(t)
}

func (rig *compatibleRig) pass(t *testing.T) {
	t.Helper()
	if _, failed, fenced, _ := rig.box.relayDueIntents(testwait.Context(t), unfenced{}, false); failed || fenced {
		t.Fatalf("the intent pass failed=%t fenced=%t", failed, fenced)
	}
}

func (rig *compatibleRig) scanWithEachCopyRefused(t *testing.T) {
	t.Helper()
	rig.published.setRefuse(func(item contracts.Envelope) error {
		if strings.HasPrefix(item.Topic, contracts.AgentTopicPrefix) {
			return bus.ErrNotAcknowledged
		}
		return nil
	})
	rig.box.scan(testwait.Context(t), unfenced{})
	rig.published.setRefuse(nil)
}

func (rig *compatibleRig) dueEvent(t *testing.T, event int64) {
	t.Helper()
	laterExec(t, rig.database, "the event's next try, due", `update events set next_attempt_at = null where id = $1`, event)
}

func (rig *compatibleRig) moved(t *testing.T, messages ...map[string]any) []string {
	t.Helper()
	posts := make([]string, len(messages))
	for index, message := range messages {
		posts[index] = createdID(t, "a message before the move", dispatchAs(t, rig.handler, http.MethodPost,
			"/api/v1/issues/"+relayIssue+"/messages", message))
	}
	rig.scan(t)
	storetest.ArmRelease1Mapping(t, rig.database)
	storetest.CarryRelease1Posts(t, rig.database, posts...)
	return posts
}

func (rig *compatibleRig) asSession(t *testing.T, session, method, path string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	sent := maps.Clone(body)
	sent["actor"] = map[string]any{"kind": "session", "id": session}
	encoded, err := json.Marshal(sent)
	if err != nil {
		t.Fatalf("encode the body of %s %s: %v", method, path, err)
	}
	request := httptest.NewRequest(method, path, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	return response
}

func (rig *compatibleRig) edit(t *testing.T, post, body string) int64 {
	t.Helper()
	return rig.edited(t, post, dispatchAs(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+post, map[string]any{"body": body}))
}

func (rig *compatibleRig) edited(t *testing.T, post string, response *httptest.ResponseRecorder) int64 {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("the edit of %s answered %d %s, want 200", post, response.Code, response.Body.String())
	}
	var event int64
	if err := rig.database.Pool.QueryRow(testwait.Context(t), `
		select max(id) from events where type = 'comment.edited' and payload ->> 'id' = $1
	`, post).Scan(&event); err != nil {
		t.Fatalf("read the edit's event of %s: %v", post, err)
	}
	return event
}

func (rig *compatibleRig) retry(t *testing.T, route, post string, body map[string]any) int {
	t.Helper()
	return createdAttempt(t, "a person's Retry through the "+route+" route",
		dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/"+route+"/"+post+"/deliveries", body))
}

func (rig *compatibleRig) laterCopyReachesS(t *testing.T) {
	t.Helper()
	created := eventOfPost(t, rig.database, "comment.created", rig.mention(t, "A later comment on the issue.", nil))
	rig.scan(t)
	if got := countOfCopies(rig.listener.lanes.of(compatibleClaimant), envelopeKey(created)); got != 1 {
		t.Errorf("S was handed %d copies of a later comment, want one", got)
	}
}

func (rig *compatibleRig) intent(t *testing.T, kind, post, target string, attempt int) model.DeliveryIntent {
	t.Helper()
	for _, intent := range intentsOfPost(t, rig.database, post) {
		if intent.PostKind == kind && intent.Target == target && intent.Attempt == attempt {
			return intent
		}
	}
	t.Fatalf("%s has no %s intent of attempt %d to %s", post, kind, attempt, target)
	return model.DeliveryIntent{}
}

type compatibleAttempt struct{ state, failure string }

func (rig *compatibleRig) sides(t *testing.T, post, target string, attempt int) (comment, message compatibleAttempt) {
	t.Helper()
	if err := rig.database.Pool.QueryRow(testwait.Context(t), `
		select c.state, coalesce(c.error, ''), m.state, coalesce(m.error, '')
		from comment_deliveries c
		join message_deliveries m on m.message_id = c.comment_id
		  and m.comment_target = c.target and m.comment_attempt = c.attempt and m.attempt = c.post_attempt
		where c.comment_id = $1 and c.target = $2 and c.attempt = $3
	`, post, target, attempt).Scan(&comment.state, &comment.failure, &message.state, &message.failure); err != nil {
		t.Fatalf("read attempt %d of %s to %s on both sides: %v", attempt, post, target, err)
	}
	return comment, message
}

func (rig *compatibleRig) lapse(t *testing.T, post, target string, attempt int) {
	t.Helper()
	laterExec(t, rig.database, "an attempt whose claim has lapsed", `
		update comment_deliveries set claimed_at = now() - interval '2 hours', created_at = now() - interval '2 hours'
		where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
	`, post, target, attempt)
	laterExec(t, rig.database, "its intents' claims, free", `
		update delivery_intents set claimed_at = null where post_id = $1 and target = $2 and state = 'pending'
	`, post, target)
}

const supersededByMode = "superseded by a retry in another mode; it may already have been delivered"

type release1Retry struct {
	post, target, mode string
	event              *int64
	supersedes         int
	connectedOnly      bool
}

func (rig *compatibleRig) release1Retry(t *testing.T, retry release1Retry) int {
	t.Helper()
	ctx := testwait.Context(t)
	var attempt int
	if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		if err := rig.broker.LockOwners(ctx, tx, model.Event{IssueKey: new(relayIssue)}); err != nil {
			return err
		}
		if _, err := store.EnterPostAttemptWrite(ctx, tx, []string{retry.post}); err != nil {
			return err
		}
		if retry.supersedes > 0 {
			for _, statement := range []string{
				`update comment_deliveries set state = 'failed', error = $4
				 where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'`,
				`update delivery_intents set state = 'failed', last_error = $4, settled_at = now(), next_attempt_at = null
				 where post_kind = 'comment' and post_id = $1 and target = $2 and attempt = $3 and state = 'pending'`,
			} {
				tag, err := tx.Exec(ctx, statement, retry.post, retry.target, retry.supersedes, supersededByMode)
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					return fmt.Errorf("superseded %d rows, want one", tag.RowsAffected())
				}
			}
		}
		if err := tx.QueryRow(ctx, `
			insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, state, claimed_at,
			                                requested_by, connected_only, person_retry)
			select $1, $2, reserved.comment_attempt, reserved.post_attempt, $3, 'pending', now(),
			       '{"kind":"user","id":"alice"}', $4, true
			from public.reserve_post_attempt($1, $2) reserved
			returning attempt
		`, retry.post, retry.target, retry.mode, model.ConnectedOnlyColumn(retry.connectedOnly)).Scan(&attempt); err != nil {
			return err
		}
		return rig.commentIntent(t, tx, retry.post, retry.target, attempt, retry.event)
	}); err != nil {
		t.Fatalf("write release 1's comment Retry of %s to %s in %s: %v", retry.post, retry.target, retry.mode, err)
	}
	return attempt
}

func (rig *compatibleRig) commentIntent(t *testing.T, tx pgx.Tx, post, target string, attempt int, event *int64) error {
	t.Helper()
	_, err := tx.Exec(testwait.Context(t), `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason,
		                              delivery, connected_only, dedupe_id, claimed_at)
		select 'comment', d.comment_id, d.target, d.attempt, $4,
		       coalesce('issue:' || c.issue_key, 'agent:' || split_part(d.target, ':', 2)),
		       coalesce((select e.seq from events e where e.id = $4), 0), split_part(d.target, ':', 2), 'mention', d.delivery,
		       d.connected_only is not null, d.comment_id::text || ':' || d.delivery, d.claimed_at
		from comment_deliveries d join comments c on c.id = d.comment_id
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3
	`, post, target, attempt, event)
	return err
}

type rolePublisher struct {
	*lanePublisher
	kept []keptPublish
}

func (p *rolePublisher) WindowUntil(deadline func() time.Time) bus.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *rolePublisher) Request(subject string, item contracts.Envelope, _ bus.RequestOptions) <-chan error {
	item.Topic = subject
	return p.PublishAsync(item)
}

func (p *rolePublisher) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.kept = append(p.kept, keptPublish{subject: subject, item: item, msgID: msgID})
	return answered(nil)
}

func (p *rolePublisher) keeps() []keptPublish {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.kept)
}

func (rig *compatibleRig) endKeep(t *testing.T, post, role, envelope string, sequence int) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		_, held, err := settleKeptDelivery(ctx, rig.box.deps, tx,
			listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: post},
			bus.KeptCopyExpiry{EventID: envelope, Role: role, Sequence: uint64(sequence)})
		if err == nil && !held {
			t.Errorf("the notice of %s's kept copy at %d was passed over", post, sequence)
		}
		return err
	}); err != nil {
		t.Fatalf("settle the notice of %s's kept copy at %d: %v", post, sequence, err)
	}
}

func (rig *compatibleRig) handedSince(session string, from int) []string {
	lane := rig.listener.lanes.of(session)[from:]
	names := make([]string, len(lane))
	for index, stored := range lane {
		names[index] = stored.what
	}
	return names
}

func copySends(t *testing.T, item contracts.Envelope) (sends []contracts.DispatchCommentSend, listed bool) {
	t.Helper()
	var payload struct {
		CommentSends *[]contracts.DispatchCommentSend `json:"comment_sends"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
		t.Fatalf("decode the copy %s: %v", item.EventID, err)
	}
	if payload.CommentSends == nil {
		return nil, false
	}
	return *payload.CommentSends, true
}

func (rig *compatibleRig) copyTo(t *testing.T, session string, event int64) contracts.Envelope {
	t.Helper()
	rig.published.mu.Lock()
	defer rig.published.mu.Unlock()
	var found []contracts.Envelope
	for _, item := range rig.published.items {
		if item.Topic == contracts.LegacyAgentSubject(session) && item.EventID == envelopeKey(event) {
			found = append(found, item)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s was published %d copies of event %d, want one", session, len(found), event)
	}
	return found[0]
}

type wantedMark struct {
	post, target, mode string
	attempt            int
	firstEvent         int64
	retry              bool
}

func markID(t *testing.T, prefix string, parts ...any) string {
	t.Helper()
	tuple, err := json.Marshal(parts)
	if err != nil {
		t.Fatal(err)
	}
	return prefix + base64.RawURLEncoding.EncodeToString(tuple)
}

func (rig *compatibleRig) requireMarkedFrame(t *testing.T, send standInSend, want wantedMark) {
	t.Helper()
	var frame struct {
		Event struct {
			ID   int64  `json:"id"`
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		} `json:"event"`
		Delivery contracts.DispatchCommentDelivery `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(send.frame), &frame); err != nil {
		t.Fatalf("decode the frame of %v: %v", send, err)
	}
	if frame.Event.Type != "comment.created" || frame.Event.ID != 0 || frame.Event.Seq != 0 {
		t.Errorf("the frame's event = %+v, want comment.created with id and seq 0", frame.Event)
	}
	version := laterString(t, rig.database, "the comment's edit time", `
		select coalesce((extract(epoch from edited_at) * 1000000)::bigint::text, '') from comments where id = $1
	`, want.post)
	eventKey := envelopeKey(want.firstEvent)
	delivery := contracts.DispatchCommentDelivery{
		Attempt: want.attempt, Mode: want.mode, CommentID: want.post, Target: want.target, EventKey: eventKey,
		EventID: markID(t, "dispatch-comment:v1:", want.post, want.target, want.attempt, want.mode, version),
	}
	if want.retry {
		delivery.Retry = true
		delivery.RetryKey = markID(t, "dispatch-retry:v1:", eventKey, want.target, want.mode, version, nil)
	}
	if frame.Delivery != delivery {
		t.Errorf("the frame's delivery part = %+v, want %+v", frame.Delivery, delivery)
	}
}
