package asof_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type postSide struct{ name, table, column string }

var (
	messageSide = postSide{name: "message", table: "messages", column: "message_id"}
	commentSide = postSide{name: "comment", table: "comments", column: "comment_id"}
)

var mapped = asof.Schema{PostMapping: true}

var mappedHistoryRows = map[postSide]func(cut string) string{
	messageSide: mapped.MessageHistoryRowsAtCut,
	commentSide: mapped.CommentHistoryRowsAtCut,
}

func bindMapped(statement string, cut asof.Cut) (string, error) {
	parsed, err := asof.Parse(statement)
	if err != nil {
		return "", err
	}
	return parsed.Bind(cut, mapped), nil
}

const (
	importedPost   = "00000000-0000-4000-8000-0000000000d1"
	mirroredPost   = "00000000-0000-4000-8000-0000000000c1"
	release1Answer = "00000000-0000-4000-8000-0000000000c2"
	baseAnswer     = "00000000-0000-4000-8000-0000000000d2"
)

type twoSidedPost struct {
	id, body, target          string
	issue                     *string
	author                    model.Actor
	created                   time.Time
	edited, deleted, resolved *time.Time
}

func (p *twoSidedPost) owner() owner { return owner{issue: p.issue} }

func (p *twoSidedPost) payload(side postSide) any {
	var deletedBy *model.Actor
	if p.deleted != nil {
		deletedBy = &alice
	}
	if side == messageSide {
		return messagePayload(model.Message{
			ID: p.id, IssueKey: p.issue, Author: p.author, Body: p.body, CreatedAt: p.created,
			EditedAt: p.edited, DeletedAt: p.deleted, DeletedBy: deletedBy, Deliveries: []model.MessageDelivery{},
		})
	}
	comment := model.Comment{
		ID: p.id, IssueKey: p.issue, Author: p.author, Body: p.body, CreatedAt: p.created,
		DeletedAt: p.deleted, DeletedBy: deletedBy,
		Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
	}
	if p.edited != nil {
		comment.EditedAt = new(p.edited.Format(time.RFC3339Nano))
	}
	if p.resolved != nil {
		comment.Resolved, comment.ResolvedBy = true, &alice
		comment.ResolvedAt = new(p.resolved.Format(time.RFC3339Nano))
	}
	return commentPayload(comment)
}

type postWorld struct {
	world
	issue, other string
}

func newPostWorld(t *testing.T, database *store.Store) postWorld {
	t.Helper()
	w := postWorld{world: world{t: t, database: database}, issue: "BOTH-1", other: "BOTH-2"}
	made := w.at("08:00")
	w.exec(`update schema_migrations set applied_at = $1 where version = 20261110224508`, made)
	w.project("BOTH", "carol", made)
	for index, key := range []string{w.issue, w.other} {
		issue := newIssue(key, "BOTH", index+1, "Posts of two sides", made)
		w.insertIssue(issue)
		w.issueEvent("issue.created", issue, made)
	}
	return w
}

func newMovedThread(t *testing.T) (postWorld, *twoSidedPost) {
	t.Helper()
	w := newPostWorld(t, storetest.OpenRelease1Mapping(t))
	root := w.message(importedPost, &w.issue, "Who takes the release?", "session:s1", w.at("09:00"))
	w.carry(root)
	return w, root
}

func (w postWorld) at(clock string) time.Time { return when(w.t, "2026-11-10T"+clock+":00Z") }

func (w postWorld) message(id string, issue *string, body, target string, at time.Time) *twoSidedPost {
	w.t.Helper()
	post := &twoSidedPost{id: id, body: body, target: target, issue: issue, author: alice, created: at}
	w.exec(`insert into messages (id, issue_key, author, body, target, created_at) values ($1, $2, $3, $4, $5, $6)`,
		id, issue, w.encode(alice), body, target, at)
	w.event(post.owner(), "message.created", alice, post.payload(messageSide), at)
	return post
}

func (w postWorld) attemptBeforeTheMapping(post *twoSidedPost, mode string) {
	w.t.Helper()
	w.exec(`insert into message_deliveries (message_id, attempt, delivery, session_id, state, created_at) values ($1, 1, $2, 's1', 'sent', $3)`,
		post.id, mode, post.created)
}

func (w postWorld) carry(posts ...*twoSidedPost) {
	w.t.Helper()
	ids := make([]string, len(posts))
	for index, post := range posts {
		ids[index] = post.id
	}
	storetest.ArmRelease1Mapping(w.t, w.database)
	storetest.CarryRelease1Posts(w.t, w.database, ids...)
}

func (w postWorld) comment(id, kind string, root, answered *twoSidedPost, author model.Actor, body string, at time.Time, targets ...string) *twoSidedPost {
	w.t.Helper()
	post := &twoSidedPost{id: id, body: body, issue: root.issue, author: author, created: at}
	w.event(post.owner(), kind, author, post.payload(commentSide), at)
	w.exec(`insert into comments (id, issue_key, author, body, reply_to, answers, created_at) values ($1, $2, $3, $4, $5, $6, $7)`,
		id, post.issue, w.encode(author), body, root.id, answered.id, at.Add(2*time.Millisecond))
	for _, target := range targets {
		w.exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, id, target)
	}
	return post
}

func (w postWorld) messageAnswer(id string, answered *twoSidedPost, author model.Actor, body string, at time.Time) *twoSidedPost {
	w.t.Helper()
	post := &twoSidedPost{id: id, body: body, issue: answered.issue, author: author, created: at}
	w.exec(`insert into messages (id, issue_key, author, body, in_reply_to, created_at) values ($1, $2, $3, $4, $5, $6)`,
		id, post.issue, w.encode(author), body, answered.id, at)
	w.event(post.owner(), "message.answered", author, post.payload(messageSide), at)
	return post
}

func (w postWorld) edit(post *twoSidedPost, side postSide, body string, at time.Time) {
	w.t.Helper()
	replaced := post.body
	post.body, post.edited = body, &at
	w.exec(`update `+side.table+` set body = $2, edited_at = $3 where id = $1`, post.id, body, at)
	w.keepReplacedBody(side.column, post.id, replaced, at)
	w.event(post.owner(), side.name+".edited", alice, post.payload(side), at)
}

func (w postWorld) remove(post *twoSidedPost, side postSide, at time.Time) {
	w.t.Helper()
	replaced := post.body
	post.body, post.deleted = "", &at
	w.exec(`update `+side.table+` set body = '', deleted_at = $2, deleted_by = $3 where id = $1`, post.id, at, w.encode(alice))
	w.keepReplacedBody(side.column, post.id, replaced, at)
	w.event(post.owner(), side.name+".deleted", alice, post.payload(side), at)
}

func (w postWorld) attempt(side postSide, post *twoSidedPost, target, mode string, created time.Time, wantLegacy, wantLocal int) {
	w.t.Helper()
	ctx := context.Background()
	var legacy, local int
	if err := pgx.BeginFunc(ctx, w.database.Pool, func(tx pgx.Tx) error {
		active, err := store.EnterPostAttemptWrite(ctx, tx, []string{post.id})
		if err != nil {
			return err
		}
		if !active {
			return errors.New("the mapping is not armed")
		}
		if err := tx.QueryRow(ctx, `select post_attempt, comment_attempt from public.reserve_post_attempt($1, $2)`,
			post.id, target).Scan(&legacy, &local); err != nil {
			return err
		}
		if side == commentSide {
			_, err = tx.Exec(ctx, `
				insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, state, created_at)
				values ($1, $2, $3, $4, $5, 'pending', $6)`, post.id, target, local, legacy, mode, created)
			return err
		}
		_, err = tx.Exec(ctx, `
			insert into message_deliveries (message_id, attempt, comment_target, comment_attempt, delivery, session_id, state, created_at)
			values ($1, $2, $3, $4, $5, '', 'pending', $6)`, post.id, legacy, target, local, mode, created)
		return err
	}); err != nil {
		w.t.Fatalf("open an attempt of %s at %s through the %s side: %v", post.id, target, side.name, err)
	}
	if legacy != wantLegacy || local != wantLocal {
		w.t.Fatalf("the attempt of %s at %s took (k=%d, n=%d), want (k=%d, n=%d)", post.id, target, legacy, local, wantLegacy, wantLocal)
	}
}

type outcome struct {
	state, session, cause string
	duplicate             bool
	reply                 string
}

func (w postWorld) settle(post *twoSidedPost, legacy int, now outcome) {
	w.t.Helper()
	w.exec(`update message_deliveries set state = $3, session_id = $4, error = nullif($5, ''), duplicate = $6, reply_id = nullif($7, '')::uuid
		where message_id = $1 and attempt = $2`, post.id, legacy, now.state, now.session, now.cause, now.duplicate, now.reply)
}

func (w postWorld) messageReceipt(of owner, post *twoSidedPost, legacy int, mode string, told outcome, at time.Time) {
	w.t.Helper()
	w.event(of, "message.delivery", alice, model.MessageDeliveryEventPayload{
		MessageID: post.id, Attempt: legacy, Delivery: mode, SessionID: told.session, Target: post.target,
		State: told.state, Duplicate: told.duplicate, Error: told.cause,
	}, at)
}

func (w postWorld) commentReceipt(of owner, post *twoSidedPost, target string, local int, mode string, told outcome, at time.Time) {
	w.t.Helper()
	payload := model.CommentDeliveryEventPayload{
		CommentID: post.id, Target: target, Attempt: local, Delivery: mode,
		State: told.state, Duplicate: told.duplicate, Error: told.cause,
	}
	if told.session != "" {
		payload.SessionID = &told.session
	}
	w.event(of, "comment.delivery", alice, payload, at)
}

type attemptReading struct {
	Legacy                      int
	Mode, State, Session, Error string
	Duplicate                   bool
	Reply                       string
}

func undated(legacy int) attemptReading { return attemptReading{Legacy: legacy} }

type postReading struct {
	Body, Edited, Deleted string
	History               []string
	Attempts              []attemptReading
}

func (r *postReading) equal(other *postReading) bool {
	if r == nil || other == nil {
		return r == other
	}
	return r.Body == other.Body && r.Edited == other.Edited && r.Deleted == other.Deleted &&
		slices.Equal(r.History, other.History) && slices.Equal(r.Attempts, other.Attempts)
}

func (r *postReading) String() string {
	if r == nil {
		return "no post"
	}
	return fmt.Sprintf("body %q edited %q deleted %q history %q attempts %+v", r.Body, r.Edited, r.Deleted, r.History, r.Attempts)
}

const (
	messageAttempts = `
		select d.attempt, d.delivery, d.state, coalesce(d.session_id, ''), coalesce(d.error, ''), d.duplicate, coalesce(d.reply_id::text, '')
		from message_deliveries d where d.message_id = $1 order by d.attempt`
	commentAttempts = `
		select stored.post_attempt, d.delivery, d.state, coalesce(d.session_id, ''), coalesce(d.error, ''), d.duplicate, coalesce(d.reply_id::text, '')
		from comment_deliveries d join public.comment_deliveries stored using (comment_id, target, attempt)
		where d.comment_id = $1 order by stored.post_attempt`
)

func (w postWorld) read(t *testing.T, side postSide, post *twoSidedPost, at time.Time) *postReading {
	t.Helper()
	cut := asof.CutAt(at)
	ctx := asof.WithCut(context.Background(), cut)
	var got postReading
	err := w.database.Pool.QueryRow(ctx, `
		select p.body, coalesce(to_char(p.edited_at at time zone 'UTC', 'HH24:MI'), ''),
			coalesce(to_char(p.deleted_at at time zone 'UTC', 'HH24:MI'), ''),
			array(
				select case when p.deleted_at is null then kept.body else '' end
				from (
					select h.body, row_number() over (order by h.edited_at, h.id) as place
					from post_body_history h where h.`+side.column+` = p.id
				) kept
				where kept.place <= `+mappedHistoryRows[side](cut.Literal())+`
				order by kept.place
			)
		from `+side.table+` p where p.id = $1`, post.id).Scan(&got.Body, &got.Edited, &got.Deleted, &got.History)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the %s side of %s at %s: %v", side.name, post.id, cut, err)
	}
	statement := messageAttempts
	if side == commentSide {
		statement = commentAttempts
	}
	rows, err := w.database.Pool.Query(ctx, statement, post.id)
	if err != nil {
		t.Fatalf("read the %s side's attempts of %s at %s: %v", side.name, post.id, cut, err)
	}
	if got.Attempts, err = pgx.CollectRows(rows, pgx.RowToStructByPos[attemptReading]); err != nil {
		t.Fatalf("read the %s side's attempts of %s at %s: %v", side.name, post.id, cut, err)
	}
	return &got
}

type readingAtCut struct {
	name string
	at   time.Time
	want *postReading
}

func (w postWorld) requireReadings(post *twoSidedPost, readings []readingAtCut) {
	w.t.Helper()
	for _, side := range []postSide{messageSide, commentSide} {
		for _, reading := range readings {
			w.t.Run("the "+side.name+" side "+reading.name, func(t *testing.T) {
				if got := w.read(t, side, post, reading.at); !got.equal(reading.want) {
					t.Errorf("at %s the %s side reads\n  %v\nwant\n  %v", asof.CutAt(reading.at), side.name, got, reading.want)
				}
			})
		}
	}
}

func redacted(readings []readingAtCut, deleted string) []readingAtCut {
	after := make([]readingAtCut, len(readings))
	for index, reading := range readings {
		reading.name += ", once it is deleted"
		if reading.want != nil {
			want := *reading.want
			want.Body, want.Deleted, want.History = "", deleted, make([]string, len(want.History))
			reading.want = &want
		}
		after[index] = reading
	}
	return after
}

func TestAnImportedMessageReadsBothBuildsRecordsAtACut(t *testing.T) {
	t.Parallel()
	w := newPostWorld(t, storetest.OpenRelease1Mapping(t))
	post := w.message(importedPost, &w.issue, "First words.", "session:s1", w.at("09:00"))
	w.attemptBeforeTheMapping(post, "btw")
	w.messageReceipt(post.owner(), post, 1, "btw", outcome{state: "queued", session: "s1"}, w.at("09:10"))
	w.messageReceipt(post.owner(), post, 1, "btw", outcome{state: "sent", session: "s1"}, w.at("09:20"))
	w.edit(post, messageSide, "Second words.", w.at("09:30"))
	w.carry(post)

	w.attempt(commentSide, post, "session:s1", "steer", w.at("10:00"), 2, 2)
	w.commentReceipt(post.owner(), post, "session:s1", 2, "steer", outcome{state: "failed", cause: "no listener took it"}, w.at("10:10"))
	w.settle(post, 2, outcome{state: "failed", cause: "no listener took it"})
	w.attempt(commentSide, post, "session:s1", "btw", w.at("10:20"), 3, 3)
	w.commentReceipt(post.owner(), post, "session:s1", 3, "btw", outcome{state: "sent", session: "s1", duplicate: true}, w.at("10:30"))
	w.comment(release1Answer, "comment.answered", post, post, sessionActor("s1"), "I take it.", w.at("10:40"))
	w.settle(post, 3, outcome{state: "sent", session: "s1", duplicate: true, reply: release1Answer})
	w.edit(post, commentSide, "Third words.", w.at("11:00"))
	w.edit(post, messageSide, "Fourth words.", w.at("11:30"))

	queued := attemptReading{Legacy: 1, Mode: "btw", State: "queued", Session: "s1"}
	sent := attemptReading{Legacy: 1, Mode: "btw", State: "sent", Session: "s1"}
	failed := attemptReading{Legacy: 2, Mode: "steer", State: "failed", Error: "no listener took it"}
	duplicate := attemptReading{Legacy: 3, Mode: "btw", State: "sent", Session: "s1", Duplicate: true}
	answered := duplicate
	answered.Reply = release1Answer
	first, second, third := "First words.", "Second words.", "Third words."
	readings := []readingAtCut{
		{"before the message", w.at("08:30"), nil},
		{"before a receipt", w.at("09:05"), &postReading{Body: first, Attempts: []attemptReading{undated(1)}}},
		{"after the base's queued receipt", w.at("09:15"), &postReading{Body: first, Attempts: []attemptReading{queued}}},
		{"after the base's sent receipt", w.at("09:25"), &postReading{Body: first, Attempts: []attemptReading{sent}}},
		{"after the edit before the mapping", w.at("09:35"), &postReading{
			Body: second, Edited: "09:30", History: []string{first}, Attempts: []attemptReading{sent}}},
		{"before release 1's receipt", w.at("10:05"), &postReading{
			Body: second, Edited: "09:30", History: []string{first}, Attempts: []attemptReading{sent, undated(2)}}},
		{"after release 1's failed receipt", w.at("10:15"), &postReading{
			Body: second, Edited: "09:30", History: []string{first}, Attempts: []attemptReading{sent, failed}}},
		{"before release 1's duplicate receipt", w.at("10:25"), &postReading{
			Body: second, Edited: "09:30", History: []string{first}, Attempts: []attemptReading{sent, failed, undated(3)}}},
		{"after release 1's duplicate receipt", w.at("10:35"), &postReading{
			Body: second, Edited: "09:30", History: []string{first}, Attempts: []attemptReading{sent, failed, duplicate}}},
		{"at the answer's own event", w.at("10:40"), &postReading{
			Body: second, Edited: "09:30", History: []string{first}, Attempts: []attemptReading{sent, failed, answered}}},
		{"between the two builds' edits", w.at("11:15"), &postReading{
			Body: third, Edited: "11:00", History: []string{first, second}, Attempts: []attemptReading{sent, failed, answered}}},
		{"after both builds' edits", w.at("11:45"), &postReading{
			Body: "Fourth words.", Edited: "11:30", History: []string{first, second, third}, Attempts: []attemptReading{sent, failed, answered}}},
	}
	w.requireReadings(post, readings)

	w.remove(post, commentSide, w.at("12:00"))
	w.requireReadings(post, append(redacted(readings, "12:00"), readingAtCut{"after release 1's delete", w.at("12:30"), &postReading{
		Edited: "11:30", Deleted: "12:00", History: []string{"", "", "", ""}, Attempts: []attemptReading{sent, failed, answered},
	}}))
}

func TestAMirroredReplyReadsEachAttemptAtItsOwnAddressAtACut(t *testing.T) {
	t.Parallel()
	w, root := newMovedThread(t)
	const body = "Can you both look?"
	reply := w.comment(mirroredPost, "comment.created", root, root, alice, body, w.at("10:00"), "session:s1", "role:reviewer")
	w.attempt(commentSide, reply, "session:s1", "steer", w.at("10:00"), 1, 1)
	w.attempt(commentSide, reply, "role:reviewer", "steer", w.at("10:00"), 2, 1)
	receipt := func(of owner, target string, local int, told outcome, clock string) {
		w.commentReceipt(of, reply, target, local, "steer", told, w.at(clock))
	}
	receipt(reply.owner(), "role:reviewer", 1, outcome{state: "queued"}, "10:10")
	receipt(reply.owner(), "role:reviewer", 1, outcome{state: "sent", session: "s1"}, "10:20")
	receipt(issueOwned(w.other), "role:reviewer", 1, outcome{state: "failed", session: "s1", cause: "another issue's receipt"}, "10:25")
	receipt(reply.owner(), "session:s1", 1, outcome{state: "failed", session: "s1", cause: "it is stopped"}, "10:30")
	w.settle(reply, 1, outcome{state: "failed", session: "s1", cause: "it is stopped"})
	w.attempt(commentSide, reply, "session:s1", "steer", w.at("10:35"), 3, 2)
	receipt(reply.owner(), "session:s1", 2, outcome{state: "sent", session: "s1"}, "10:40")
	w.settle(reply, 3, outcome{state: "sent", session: "s1"})
	w.comment(release1Answer, "comment.answered", root, reply, sessionActor("s1"), "Looking.", w.at("10:50"))
	w.settle(reply, 2, outcome{state: "sent", session: "s1", reply: release1Answer})
	receipt(reply.owner(), "role:reviewer", 1, outcome{state: "failed", session: "s1", cause: "a late failure"}, "10:55")

	queued := attemptReading{Legacy: 2, Mode: "steer", State: "queued"}
	sent := attemptReading{Legacy: 2, Mode: "steer", State: "sent", Session: "s1"}
	answered := sent
	answered.Reply = release1Answer
	failed := attemptReading{Legacy: 1, Mode: "steer", State: "failed", Session: "s1", Error: "it is stopped"}
	retried := attemptReading{Legacy: 3, Mode: "steer", State: "sent", Session: "s1"}
	at := func(name, clock string, attempts ...attemptReading) readingAtCut {
		return readingAtCut{name, w.at(clock), &postReading{Body: body, Attempts: attempts}}
	}
	w.requireReadings(reply, []readingAtCut{
		{"before the reply", w.at("09:55"), nil},
		at("at the reply's own event", "10:00", undated(1), undated(2)),
		at("after the role's queued receipt names no session", "10:15", undated(1), queued),
		at("after the role's sent receipt", "10:22", undated(1), sent),
		at("after another issue's receipt", "10:27", undated(1), sent),
		at("after the session's failed receipt", "10:32", failed, sent),
		at("before the Retry's receipt", "10:37", failed, sent, undated(3)),
		at("after the Retry's receipt", "10:45", failed, sent, retried),
		at("after the role's answer", "10:52", failed, answered, retried),
		at("after a failed receipt behind the answer", "10:57", failed, answered, retried),
	})
}

func TestALegacyReceiptDatesNoAttemptOfItsLocalNumberAtACut(t *testing.T) {
	t.Parallel()
	w, root := newMovedThread(t)
	const body, removed, kept = "Can one of you look?", "session:s-alpha", "session:s-beta"
	reply := w.comment(mirroredPost, "comment.created", root, root, alice, body, w.at("10:00"), removed, kept)
	w.attempt(commentSide, reply, removed, "steer", w.at("10:00"), 1, 1)
	w.attempt(commentSide, reply, kept, "steer", w.at("10:00"), 2, 1)
	w.commentReceipt(reply.owner(), reply, removed, 1, "steer", outcome{state: "sent", session: "s-alpha"}, w.at("10:10"))
	w.settle(reply, 1, outcome{state: "sent", session: "s-alpha"})
	w.commentReceipt(reply.owner(), reply, kept, 1, "steer", outcome{state: "sent", session: "s-beta"}, w.at("10:20"))
	w.settle(reply, 2, outcome{state: "sent", session: "s-beta"})

	w.exec(`delete from comment_mentions where comment_id = $1 and target = $2`, reply.id, removed)
	if err := w.database.Pool.QueryRow(context.Background(), `select coalesce(target, '') from messages where id = $1`, reply.id).Scan(&reply.target); err != nil || reply.target != kept {
		t.Fatalf("the message side's target is %q (%v), want %q, the one mention left", reply.target, err, kept)
	}

	w.attempt(messageSide, reply, kept, "steer", w.at("11:00"), 3, 2)
	w.messageReceipt(reply.owner(), reply, 3, "steer", outcome{state: "sent", session: "s-beta"}, w.at("11:10"))
	w.settle(reply, 3, outcome{state: "sent", session: "s-beta"})
	w.attempt(messageSide, reply, kept, "steer", w.at("11:20"), 4, 3)
	w.messageReceipt(reply.owner(), reply, 4, "steer", outcome{state: "failed", session: "s-beta", cause: "it is stopped"}, w.at("11:40"))

	alpha := attemptReading{Legacy: 1, Mode: "steer", State: "sent", Session: "s-alpha"}
	beta := attemptReading{Legacy: 2, Mode: "steer", State: "sent", Session: "s-beta"}
	retried := attemptReading{Legacy: 3, Mode: "steer", State: "sent", Session: "s-beta"}
	failed := attemptReading{Legacy: 4, Mode: "steer", State: "failed", Session: "s-beta", Error: "it is stopped"}
	at := func(name, clock string, attempts ...attemptReading) readingAtCut {
		return readingAtCut{name, w.at(clock), &postReading{Body: body, Attempts: attempts}}
	}
	w.requireReadings(reply, []readingAtCut{
		at("before the first Retry's receipt", "11:05", alpha, beta, undated(3)),
		at("after the first Retry's receipt", "11:15", alpha, beta, retried),
		at("while the second Retry is pending", "11:30", alpha, beta, retried, undated(4)),
		at("after the second Retry's receipt", "11:50", alpha, beta, retried, failed),
	})
}

func TestAMirroredReplyReadsABaseRetryEditAndDeleteAtACut(t *testing.T) {
	t.Parallel()
	w, root := newMovedThread(t)
	const body, edited = "Can you look?", "Can you look today?"
	reply := w.comment(mirroredPost, "comment.created", root, root, alice, body, w.at("10:00"), "session:s1")
	reply.target = "session:s1"
	w.attempt(commentSide, reply, "session:s1", "steer", w.at("10:00"), 1, 1)
	w.commentReceipt(reply.owner(), reply, "session:s1", 1, "steer", outcome{state: "sent", session: "s1"}, w.at("10:10"))
	w.settle(reply, 1, outcome{state: "sent", session: "s1"})
	w.attempt(messageSide, reply, "session:s1", "btw", w.at("11:00"), 2, 2)
	w.messageReceipt(reply.owner(), reply, 2, "btw", outcome{state: "queued"}, w.at("11:05"))
	w.messageReceipt(reply.owner(), reply, 2, "btw", outcome{state: "sent", session: "s1", duplicate: true}, w.at("11:10"))
	w.messageAnswer(baseAnswer, reply, sessionActor("s1"), "Yes.", w.at("11:20"))
	w.settle(reply, 2, outcome{state: "sent", session: "s1", duplicate: true, reply: baseAnswer})
	w.edit(reply, messageSide, edited, w.at("11:30"))

	sent := attemptReading{Legacy: 1, Mode: "steer", State: "sent", Session: "s1"}
	queued := attemptReading{Legacy: 2, Mode: "btw", State: "queued"}
	duplicate := attemptReading{Legacy: 2, Mode: "btw", State: "sent", Session: "s1", Duplicate: true}
	answered := duplicate
	answered.Reply = baseAnswer
	at := func(name, clock string, attempts ...attemptReading) readingAtCut {
		return readingAtCut{name, w.at(clock), &postReading{Body: body, Attempts: attempts}}
	}
	readings := []readingAtCut{
		at("before release 1's receipt", "10:05", undated(1)),
		at("after release 1's receipt", "10:15", sent),
		at("before the base's receipt", "11:02", sent, undated(2)),
		at("after the base's queued receipt", "11:07", sent, queued),
		at("after the base's duplicate receipt", "11:15", sent, duplicate),
		at("after the base's answer", "11:25", sent, answered),
		{"after the base's edit", w.at("11:35"), &postReading{
			Body: edited, Edited: "11:30", History: []string{body}, Attempts: []attemptReading{sent, answered}}},
	}
	w.requireReadings(reply, readings)

	w.remove(reply, messageSide, w.at("12:00"))
	w.requireReadings(reply, append(redacted(readings, "12:00"), readingAtCut{"after the base's delete", w.at("12:30"), &postReading{
		Edited: "11:30", Deleted: "12:00", History: []string{"", ""}, Attempts: []attemptReading{sent, answered},
	}}))
}

func TestADirectPostsReceiptsAreEventsOfNoOwnerAtACut(t *testing.T) {
	t.Parallel()
	w := newPostWorld(t, storetest.OpenRelease1Mapping(t))
	const body = "Can you look at the build?"
	post := w.message(importedPost, nil, body, "session:s1", w.at("09:00"))
	w.attemptBeforeTheMapping(post, "steer")
	w.messageReceipt(post.owner(), post, 1, "steer", outcome{state: "sent", session: "s1"}, w.at("09:10"))
	posted := w.message(baseAnswer, &w.issue, "The build is green.", "session:s1", w.at("09:00"))
	w.carry(post, posted)
	w.attempt(commentSide, post, "session:s1", "steer", w.at("10:00"), 2, 2)
	w.commentReceipt(issueOwned(w.issue), post, "session:s1", 2, "steer", outcome{state: "sent", session: "s1"}, w.at("10:05"))
	w.commentReceipt(post.owner(), post, "session:s1", 2, "steer", outcome{state: "failed", session: "s1", cause: "it is stopped"}, w.at("10:10"))
	w.settle(post, 2, outcome{state: "failed", session: "s1", cause: "it is stopped"})
	w.attempt(messageSide, post, "session:s1", "steer", w.at("10:20"), 3, 3)
	w.messageReceipt(issueOwned(w.issue), post, 3, "steer", outcome{state: "sent", session: "s1"}, w.at("10:25"))
	w.messageReceipt(post.owner(), post, 3, "steer", outcome{state: "queued", session: "s1"}, w.at("10:30"))

	sent := attemptReading{Legacy: 1, Mode: "steer", State: "sent", Session: "s1"}
	failed := attemptReading{Legacy: 2, Mode: "steer", State: "failed", Session: "s1", Error: "it is stopped"}
	queued := attemptReading{Legacy: 3, Mode: "steer", State: "queued", Session: "s1"}
	at := func(name, clock string, attempts ...attemptReading) readingAtCut {
		return readingAtCut{name, w.at(clock), &postReading{Body: body, Attempts: attempts}}
	}
	w.requireReadings(post, []readingAtCut{
		at("after the base's receipt", "09:15", sent),
		at("after an issue's comment receipt", "10:07", sent, undated(2)),
		at("after release 1's receipt", "10:15", sent, failed),
		at("after an issue's message receipt", "10:27", sent, failed, undated(3)),
		at("after the base Retry's receipt", "10:35", sent, failed, queued),
	})

	for _, row := range []struct {
		name string
		post *twoSidedPost
		want bool
	}{
		{"a direct post holds no search vector", post, false},
		{"an issue's post holds its search vector", posted, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var held bool
			if err := w.database.Pool.QueryRow(asof.WithCut(context.Background(), asof.CutAt(w.at("10:35"))),
				`select search @@ plainto_tsquery('english', 'build') is true from comments where id = $1`, row.post.id).Scan(&held); err != nil {
				t.Fatalf("read the comment's search at the cut: %v", err)
			}
			if held != row.want {
				t.Errorf("the comment's search finds its body at the cut: %t, want %t", held, row.want)
			}
		})
	}
}

func TestAResolvedPostStaysResolvedPastAMessageEditAtACut(t *testing.T) {
	t.Parallel()
	w := newPostWorld(t, storetest.OpenRelease1Mapping(t))
	post := w.message(importedPost, &w.issue, "First words.", "session:s1", w.at("09:00"))
	w.carry(post)
	post.resolved = new(w.at("10:00"))
	w.exec(`update comments set resolved = true, resolved_by = $2, resolved_at = $3 where id = $1`, post.id, w.encode(alice), *post.resolved)
	w.event(post.owner(), "comment.resolved", alice, post.payload(commentSide), *post.resolved)
	w.edit(post, messageSide, "Second words.", w.at("11:00"))
	post.resolved = nil
	w.exec(`update comments set resolved = false, resolved_by = null, resolved_at = null where id = $1`, post.id)
	w.event(post.owner(), "comment.reopened", alice, post.payload(commentSide), w.at("12:00"))

	for _, row := range []struct{ clock, want string }{
		{"09:30", "false by  at  First words."},
		{"10:30", "true by alice at 10:00 First words."},
		{"11:30", "true by alice at 10:00 Second words."},
		{"12:30", "false by  at  Second words."},
	} {
		t.Run(row.clock, func(t *testing.T) {
			var got string
			if err := w.database.Pool.QueryRow(asof.WithCut(context.Background(), asof.CutAt(w.at(row.clock))), `
				select format('%s by %s at %s %s', resolved::text, resolved_by->>'id', to_char(resolved_at at time zone 'UTC', 'HH24:MI'), body)
				from comments where id = $1`, post.id).Scan(&got); err != nil {
				t.Fatalf("read the comment at the cut: %v", err)
			}
			if got != row.want {
				t.Errorf("the comment reads %q at the cut, want %q", got, row.want)
			}
		})
	}
}

func TestAnAttemptKeepsItsActsUnderTheOtherBuildsReceiptAtACut(t *testing.T) {
	t.Parallel()
	w := newPostWorld(t, storetest.OpenRelease1Mapping(t))
	post := w.message(importedPost, nil, "Run the build.", "session:s1", w.at("09:00"))
	w.carry(post)
	w.attempt(commentSide, post, "session:s1", "steer", w.at("10:00"), 1, 1)
	w.commentReceipt(post.owner(), post, "session:s1", 1, "steer", outcome{state: "sent", session: "s1"}, w.at("10:10"))
	w.exec(`
		update message_deliveries set state = 'sent', session_id = 's1', envelope_id = 'envelope-1', requested_by = $2, urgency = 'high',
			connected_only = 'connected_only', accepted_at = $3, accepted_as = 'user_turn', withdrawn_at = $4, command_outcome = 'ran', command_outcome_at = $5
		where message_id = $1`, post.id, w.encode(alice), w.at("10:20"), w.at("10:30"), w.at("10:40"))

	for _, row := range []struct{ name, clock, want string }{
		{"before the receipt", "10:05", " by  high connected_only took  as  withdrew  ran  at "},
		{"after the receipt", "10:15", "envelope-1 by alice high connected_only took  as  withdrew  ran  at "},
		{"after the take", "10:25", "envelope-1 by alice high connected_only took 10:20 as user_turn withdrew  ran  at "},
		{"after the withdrawal", "10:35", "envelope-1 by alice high connected_only took 10:20 as user_turn withdrew 10:30 ran  at "},
		{"after the outcome", "10:45", "envelope-1 by alice high connected_only took 10:20 as user_turn withdrew 10:30 ran ran at 10:40"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var got string
			if err := w.database.Pool.QueryRow(asof.WithCut(context.Background(), asof.CutAt(w.at(row.clock))), `
				select format('%s by %s %s %s took %s as %s withdrew %s ran %s at %s', envelope_id, requested_by->>'id', urgency, connected_only,
					to_char(accepted_at at time zone 'UTC', 'HH24:MI'), accepted_as, to_char(withdrawn_at at time zone 'UTC', 'HH24:MI'),
					command_outcome, to_char(command_outcome_at at time zone 'UTC', 'HH24:MI'))
				from message_deliveries where message_id = $1`, post.id).Scan(&got); err != nil {
				t.Fatalf("read the attempt at the cut: %v", err)
			}
			if got != row.want {
				t.Errorf("the attempt reads %q at the cut, want %q", got, row.want)
			}
		})
	}
}

func TestTheMappedAttemptShadowsAnswerTheirAddressesAndNoSendFacts(t *testing.T) {
	t.Parallel()
	w, root := newMovedThread(t)
	reply := w.comment(mirroredPost, "comment.created", root, root, alice, "Can you both look?", w.at("10:00"), "session:s1", "role:reviewer")
	w.attempt(commentSide, reply, "session:s1", "steer", w.at("10:00"), 1, 1)
	w.attempt(commentSide, reply, "role:reviewer", "steer", w.at("10:00"), 2, 1)
	w.commentReceipt(reply.owner(), reply, "session:s1", 1, "steer", outcome{state: "queued"}, w.at("10:10"))
	w.exec(`
		update comment_deliveries set text_version = $2, text_version_set = true, person_retry = true, error_session_id = 's1',
			shown_as_comment = true, kept_sequence = 7, unknown_result = true, retry_number = 1
		where comment_id = $1`, reply.id, w.at("10:00"))

	for _, clock := range []string{"10:05", "10:15"} {
		ctx := asof.WithCut(context.Background(), asof.CutAt(w.at(clock)))
		for _, read := range []struct {
			name, statement string
			want            []string
		}{
			{
				name:      "the comment side's aliases at " + clock,
				statement: `select format('%s/%s=%s', d.target, d.attempt, d.post_attempt) from comment_deliveries d where d.comment_id = $1 order by d.post_attempt`,
				want:      []string{"session:s1/1=1", "role:reviewer/1=2"},
			},
			{
				name:      "the message side's witnesses at " + clock,
				statement: `select format('%s/%s=%s', d.comment_target, d.comment_attempt, d.attempt) from message_deliveries d where d.message_id = $1 order by d.attempt`,
				want:      []string{"session:s1/1=1", "role:reviewer/1=2"},
			},
			{
				name: "the send facts at " + clock,
				statement: `
					select format('%s held of %s', num_nonnulls(text_version, text_version_set, person_retry, error_session_id, shown_as_comment, kept_sequence, unknown_result, retry_number),
						concat_ws(' ', pg_typeof(text_version), pg_typeof(text_version_set), pg_typeof(person_retry), pg_typeof(error_session_id),
							pg_typeof(shown_as_comment), pg_typeof(kept_sequence), pg_typeof(unknown_result), pg_typeof(retry_number)))
					from comment_deliveries where comment_id = $1 order by target`,
				want: slices.Repeat([]string{"0 held of timestamp with time zone boolean boolean text boolean bigint boolean bigint"}, 2),
			},
		} {
			t.Run(read.name, func(t *testing.T) {
				rows, err := w.database.Pool.Query(ctx, read.statement, reply.id)
				if err != nil {
					t.Fatalf("read %s: %v", read.name, err)
				}
				got, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("read %s: %v", read.name, err)
				}
				if !slices.Equal(got, read.want) {
					t.Errorf("%s are %q, want %q", read.name, got, read.want)
				}
			})
		}
	}
}

func TestAReadOfATwoSidedPostGoesThroughBothStateIndexes(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	seedIndexedReads(t, w)
	for _, statement := range postEditStatistics {
		w.exec(statement)
	}
	keys := explaintest.NewIndexKeys(w.database.Pool)
	const post = "00000000-0000-4000-8000-000000000007"
	for _, at := range []string{"2026-11-01T00:00:35Z", "2026-11-01T01:40:00Z", "2026-11-01T03:20:00Z"} {
		cut := mustCut(t, at)
		for _, side := range []postSide{messageSide, commentSide} {
			for _, read := range []struct{ name, statement, argument string }{
				{"body", `select p.body, p.edited_at from ` + side.table + ` p where p.id = $1`, post},
				{"history rows", `select ` + mappedHistoryRows[side](cut.Literal()) + ` from ` + side.table + ` p where p.id = $1`, post},
				{"bodies on an issue", `select p.id, p.body from ` + side.table + ` p where p.issue_key = $1 order by p.created_at`, "IDX-7"},
			} {
				subject := "the " + side.name + " side's " + read.name
				t.Run(subject+" at "+at, func(t *testing.T) {
					bound, err := bindMapped(read.statement, cut)
					if err != nil {
						t.Fatalf("bind %q: %v", read.statement, err)
					}
					plan := planWithoutSequentialScans(t, w, bound, read.argument)
					requireEventsReadThrough(t, keys, plan, subject+" at "+at, "events_comment_state", "events_message_state")
				})
			}
		}
	}
}

type cutQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
}

type cutRead func(ctx context.Context, q cutQuerier, sql string, args ...any) (string, error)

func readRow(ctx context.Context, q cutQuerier, sql string, args ...any) (got string, err error) {
	err = q.QueryRow(ctx, sql, args...).Scan(&got)
	return got, err
}

func readCursor(ctx context.Context, q cutQuerier, sql string, args ...any) (string, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return "", err
	}
	return pgx.CollectExactlyOneRow(rows, pgx.RowTo[string])
}

func readBatch(ctx context.Context, q cutQuerier, sql string, args ...any) (got string, err error) {
	batch := &pgx.Batch{}
	batch.Queue(sql, args...)
	results := q.SendBatch(ctx, batch)
	err = results.QueryRow().Scan(&got)
	return got, errors.Join(err, results.Close())
}

type cutCommand func(ctx context.Context, sql string, args ...any) (int64, error)

func (run cutCommand) read(ctx context.Context, q cutQuerier, sql string, args ...any) (string, error) {
	if _, err := run(ctx, sql, args...); err != nil {
		return "", err
	}
	got, err := readRow(ctx, q, sql, args...)
	if err != nil {
		return "", err
	}
	found, err := run(ctx, `select from (`+sql+`) read(value) where value = '`+got+`'`, args...)
	if err == nil && found != 1 {
		err = fmt.Errorf("a command finds %d rows that read %q, want one", found, got)
	}
	return got, err
}

func forEachCutRead(t *testing.T, pool *store.Pool, at time.Time, check func(t *testing.T, read func(sql string, args ...any) (string, error))) {
	t.Helper()
	ctx := asof.WithCut(context.Background(), asof.CutAt(at))
	begin := func(t *testing.T) pgx.Tx {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin at the cut: %v", err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	for _, row := range []struct {
		name string
		read cutRead
	}{
		{"a row", readRow},
		{"a cursor", readCursor},
		{"a batch", readBatch},
	} {
		t.Run(row.name, func(t *testing.T) {
			check(t, func(sql string, args ...any) (string, error) { return row.read(ctx, pool, sql, args...) })
		})
		t.Run(row.name+" of a transaction", func(t *testing.T) {
			tx := begin(t)
			check(t, func(sql string, args ...any) (string, error) { return row.read(ctx, tx, sql, args...) })
		})
		t.Run(row.name+" of a savepoint", func(t *testing.T) {
			savepoint, err := begin(t).Begin(ctx)
			if err != nil {
				t.Fatalf("open a savepoint at the cut: %v", err)
			}
			check(t, func(sql string, args ...any) (string, error) { return row.read(ctx, savepoint, sql, args...) })
		})
	}
	t.Run("a command", func(t *testing.T) {
		command := cutCommand(func(ctx context.Context, sql string, args ...any) (int64, error) {
			tag, err := pool.Exec(ctx, sql, args...)
			return tag.RowsAffected(), err
		})
		check(t, func(sql string, args ...any) (string, error) { return command.read(ctx, pool, sql, args...) })
	})
	t.Run("a command of a transaction", func(t *testing.T) {
		tx := begin(t)
		command := cutCommand(func(ctx context.Context, sql string, args ...any) (int64, error) {
			tag, err := tx.Exec(ctx, sql, args...)
			return tag.RowsAffected(), err
		})
		check(t, func(sql string, args ...any) (string, error) { return command.read(ctx, tx, sql, args...) })
	})
}

type statementTracer func(ctx context.Context, sql string) context.Context

func (trace statementTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return trace(ctx, data.SQL)
}

func (statementTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func readsTheColumnCatalog(sql string) bool { return strings.Contains(sql, "pg_catalog.pg_attribute") }

const attemptStateAtCut = `select d.state from message_deliveries d where d.message_id = $1 and d.attempt = $2`

func TestAnUnmigratedDatabaseIsSentNoMappingColumnAtACut(t *testing.T) {
	t.Parallel()
	w := newPostWorld(t, storetest.Open(t))
	message := w.message(importedPost, &w.issue, "First words.", "session:s1", w.at("09:00"))
	w.attemptBeforeTheMapping(message, "btw")
	w.messageReceipt(message.owner(), message, 1, "btw", outcome{state: "queued", session: "s1"}, w.at("09:10"))
	comment := &twoSidedPost{id: mirroredPost, issue: &w.issue, body: "A comment.", author: alice, created: w.at("09:00")}
	w.exec(`insert into comments (id, issue_key, author, body, created_at) values ($1, $2, $3, $4, $5)`,
		comment.id, comment.issue, w.encode(alice), comment.body, comment.created)
	w.event(comment.owner(), "comment.created", alice, comment.payload(commentSide), comment.created)
	w.exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, state, created_at) values ($1, 'session:s1', 1, 'btw', 'sent', $2)`,
		comment.id, comment.created)
	w.commentReceipt(comment.owner(), comment, "session:s1", 1, "btw", outcome{state: "failed", cause: "it is stopped"}, w.at("09:10"))

	var named atomic.Pointer[string]
	pool := storetest.Traced(t, w.database.Pool, statementTracer(func(ctx context.Context, sql string) context.Context {
		for _, column := range []string{"comment_target", "comment_attempt", "post_attempt"} {
			if strings.Contains(sql, column) {
				named.Store(&sql)
			}
		}
		return ctx
	}), nil)
	forEachCutRead(t, pool, w.at("09:30"), func(t *testing.T, read func(sql string, args ...any) (string, error)) {
		for _, row := range []struct{ statement, id, want string }{
			{`select p.body from messages p where p.id = $1`, message.id, "First words."},
			{`select p.body from comments p where p.id = $1`, comment.id, "A comment."},
			{`select d.state from message_deliveries d where d.message_id = $1`, message.id, "queued"},
			{`select d.state from comment_deliveries d where d.comment_id = $1`, comment.id, "failed"},
		} {
			if got, err := read(row.statement, row.id); err != nil || got != row.want {
				t.Errorf("%s reads %q, %v; want %q", row.statement, got, err, row.want)
			}
		}
	})
	if sql := named.Load(); sql != nil {
		t.Errorf("an unmigrated database was sent a statement that names a column it does not hold:\n%s", *sql)
	}
}

func TestAPoolDiscoversTheMappingAtACut(t *testing.T) {
	t.Parallel()
	w := newPostWorld(t, storetest.Open(t))
	post := w.message(importedPost, &w.issue, "First words.", "session:s1", w.at("09:00"))
	w.attemptBeforeTheMapping(post, "btw")
	w.messageReceipt(post.owner(), post, 1, "btw", outcome{state: "queued", session: "s1"}, w.at("09:10"))
	serving := storetest.SingleConnection(t, w.database)
	require := func(what string, legacy int, clock, want string) {
		t.Run(what, func(t *testing.T) {
			forEachCutRead(t, serving.Pool, w.at(clock), func(t *testing.T, read func(sql string, args ...any) (string, error)) {
				if got, err := read(attemptStateAtCut, post.id, legacy); err != nil || got != want {
					t.Errorf("attempt %d reads %q, %v; want %q", legacy, got, err, want)
				}
			})
		})
	}
	require("before the mapping", 1, "09:30", "queued")
	storetest.InstallRelease1Mapping(t, w.database)
	require("before the arm", 1, "09:30", "queued")
	w.carry(post)
	w.attempt(commentSide, post, "session:s1", "btw", w.at("10:00"), 2, 2)
	w.commentReceipt(post.owner(), post, "session:s1", 2, "btw", outcome{state: "failed", cause: "it is stopped"}, w.at("10:10"))
	require("after release 1's receipt", 2, "10:30", "failed")
}

func TestAFailedCatalogReadFailsTheReadAtACut(t *testing.T) {
	t.Parallel()
	w := newPostWorld(t, storetest.Open(t))
	post := w.message(importedPost, &w.issue, "First words.", "session:s1", w.at("09:00"))
	w.attemptBeforeTheMapping(post, "btw")
	pool := storetest.Traced(t, w.database.Pool, statementTracer(func(ctx context.Context, sql string) context.Context {
		if !readsTheColumnCatalog(sql) {
			return ctx
		}
		ended, end := context.WithCancel(ctx)
		end()
		return ended
	}), nil)
	forEachCutRead(t, pool, w.at("09:30"), func(t *testing.T, read func(sql string, args ...any) (string, error)) {
		if got, err := read(attemptStateAtCut, post.id, 1); !errors.Is(err, context.Canceled) {
			t.Errorf("the read answers %q, %v; want the catalog read's failure", got, err)
		}
	})
}

func TestAReadAtACutAsksTheCatalogUntilTheMappingIsThere(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		open func(testing.TB) *store.Store
		asks bool
	}{
		{"an unmigrated database is asked again", storetest.Open, true},
		{"a mapped database is asked once on a connection", storetest.OpenRelease1Mapping, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var asked atomic.Int64
			pool := storetest.Traced(t, row.open(t).Pool, statementTracer(func(ctx context.Context, sql string) context.Context {
				if readsTheColumnCatalog(sql) {
					asked.Add(1)
				}
				return ctx
			}), nil)
			ctx := atCut(t, "2026-11-10T09:00:00Z")
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin at the cut: %v", err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			for _, read := range []struct {
				name, statement string
				asks            bool
			}{
				{"a read of no post", `select count(*) from issues`, false},
				{"the first read of a post", `select count(*) from messages`, true},
				{"the next read of a post", `select count(*) from messages`, row.asks},
			} {
				before := asked.Load()
				var count int
				if err := tx.QueryRow(ctx, read.statement).Scan(&count); err != nil {
					t.Fatalf("%s: %v", read.name, err)
				}
				if asks := asked.Load() > before; asks != read.asks {
					t.Errorf("%s asks the catalog: %t, want %t", read.name, asks, read.asks)
				}
			}
		})
	}
}

func TestAnEndedTransactionAtACutSendsNothing(t *testing.T) {
	t.Parallel()
	var asked atomic.Int64
	pool := storetest.Traced(t, storetest.Open(t).Pool, statementTracer(func(ctx context.Context, sql string) context.Context {
		if readsTheColumnCatalog(sql) {
			asked.Add(1)
		}
		return ctx
	}), nil)
	ctx := atCut(t, "2026-11-10T09:00:00Z")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin at the cut: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("end the transaction: %v", err)
	}
	var count int
	if err := tx.QueryRow(ctx, `select count(*) from messages`).Scan(&count); !errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("a read of an ended transaction answers %v, want %v", err, pgx.ErrTxClosed)
	}
	if sent := asked.Load(); sent != 0 {
		t.Errorf("a read of an ended transaction asked the catalog %d times on a connection it had given back", sent)
	}
}
