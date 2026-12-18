package asof_test

import (
	"crypto/md5"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The rows of the posts' histories (comments, messages and their deliveries) share one world:
// the project POSTS, its issues POSTS-1 and POSTS-2 and its document posts.md, each with its
// creating event, and the posts of the rows, all of 2026-11-10.
const (
	postsProject  = "POSTS"
	postsIssue    = "POSTS-1"
	postsIssueTwo = "POSTS-2"
	postsDocument = "00000000-0000-4000-8000-000000000a01"
	postA         = "00000000-0000-4000-8000-000000000a11"
	postB         = "00000000-0000-4000-8000-000000000a12"
	postC         = "00000000-0000-4000-8000-000000000a13"
	postD         = "00000000-0000-4000-8000-000000000a14"
)

// postsLong is a body past an event's cut, of which an event carries the first part alone
// (model.EventBody, body_truncated).
var postsLong = strings.Repeat("The whole body runs past the event's cut. ", 900)

// postsMade is when each post of the rows is created, unless a row says otherwise.
const postsMade = "08:00:00"

func postsClock(clock string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, "2026-11-10T"+clock+"Z")
	if err != nil {
		panic(err)
	}
	return at
}

func postsCut(clock string) string { return "2026-11-10T" + clock + "Z" }

// seedPostsOwners writes the project, its two issues and its document at 07:00, each with the
// event its writer appends.
func seedPostsOwners(w world) {
	w.t.Helper()
	made := postsClock("07:00:00")
	w.project(postsProject, "carol", made)
	for index, key := range []string{postsIssue, postsIssueTwo} {
		issue := newIssue(key, postsProject, index+1, "Posts", made)
		w.insertIssue(issue)
		w.issueEvent("issue.created", issue, made)
	}
	w.exec(`insert into artifacts (id, project_key, slug, name, kind, created_by, created_at)
		values ($1, $2, 'posts', 'posts.md', 'doc', $3, $4)`, postsDocument, postsProject, w.encode(alice), made)
	w.event(artifactOwned(postsDocument), "artifact.created", alice, map[string]any{"artifact_id": postsDocument}, made)
}

// postHistoryBeganAt is the time post_body_history began (postHistoryBegan) set to clock, as
// TestTheShadowsGiveAPostsPresentDeletedAtAndItsBodyAtTheCut sets it.
func postHistoryBeganAt(clock string) historyStep {
	return func(w world) {
		w.exec(`update schema_migrations set applied_at = $1 where version = 20261110224508`, postsClock(clock))
	}
}

// historyPost writes a comment or an issue message as its routes write it, and reads its body at a
// cut. rewrites are the post's edit and delete types.
type historyPost struct {
	table, kind, column string
	states, rewrites    []string
}

var (
	commentPost = historyPost{"comments", "comment", "comment_id", asof.CommentStateTypes(), []string{"comment.edited", "comment.deleted"}}
	messagePost = historyPost{"messages", "message", "message_id", asof.MessageStateTypes(), []string{"message.edited", "message.deleted"}}
)

func (p historyPost) history() string { return p.table + "_history" }

// payload is the payload of an event of the post id that o owns, made at postsMade, with body,
// edited at edited and deleted at deleted where they are not zero (model.CommentEventPayload,
// model.MessageEventPayload).
func (p historyPost) payload(id string, o owner, body string, edited, deleted time.Time) any {
	made := postsClock(postsMade)
	if p.table == "comments" {
		comment := model.Comment{ID: id, IssueKey: o.issue, ArtifactID: o.artifact, Author: alice, Body: body, CreatedAt: made,
			Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{}}
		if !edited.IsZero() {
			stamp := edited.Format(time.RFC3339Nano)
			comment.EditedAt = &stamp
		}
		if !deleted.IsZero() {
			comment.DeletedAt, comment.DeletedBy = &deleted, &alice
		}
		return commentPayload(comment)
	}
	message := model.Message{ID: id, IssueKey: o.issue, Author: alice, Body: body, CreatedAt: made, Deliveries: []model.MessageDelivery{}}
	if o.issue == nil {
		target := "session:reader"
		message.Target = &target
	}
	if !edited.IsZero() {
		message.EditedAt = &edited
	}
	if !deleted.IsZero() {
		message.DeletedAt, message.DeletedBy = &deleted, &alice
	}
	return messagePayload(message)
}

// insertRow is the row a create of the post inserts at at: a comment's created_at is its insert's
// clock_timestamp(), a moment after its event began; a message's is its event's.
func (p historyPost) insertRow(w world, id string, o owner, body string, at time.Time) {
	w.t.Helper()
	if p.table == "comments" {
		w.exec(`insert into comments (id, issue_key, artifact_id, author, body, created_at) values ($1, $2, $3::uuid, $4, $5, $6)`,
			id, o.issue, o.artifact, w.encode(alice), body, at.Add(time.Millisecond))
		return
	}
	var target *string
	if o.issue == nil {
		session := "session:reader"
		target = &session
	}
	w.exec(`insert into messages (id, issue_key, author, body, target, created_at) values ($1, $2, $3, $4, $5, $6)`,
		id, o.issue, w.encode(alice), body, target, at)
}

// create writes the post id, owned by o, as its create does: its row, then its creating event at
// clock.
func (p historyPost) create(id string, o owner, body, clock string) historyStep {
	return func(w world) {
		at := postsClock(clock)
		p.insertRow(w, id, o, body, at)
		w.event(o, p.kind+".created", alice, p.payload(id, o, body, time.Time{}, time.Time{}), at)
	}
}

// edit is an edit of POSTS-1's post id to body, begun at clock, as its route writes it
// (editCommentAs, editMessageAs): from the time post_body_history began, the row keeping the body
// it replaces, whose edited_at is kept (clock_timestamp() as the row is written, after each edit
// committed before it), with kept empty for an edit made before that time; then the post's new
// body; then its event.
func (p historyPost) edit(id, body, clock, kept string) historyStep {
	return func(w world) {
		w.t.Helper()
		at := postsClock(clock)
		if kept != "" {
			w.exec(`insert into post_body_history (`+p.column+`, body, edited_by, edited_at)
				select id, body, $2, $3 from public.`+p.table+` where id = $1`, id, w.encode(alice), postsClock(kept))
		}
		w.exec(`update public.`+p.table+` set body = $2, edited_at = $3 where id = $1`, id, body, at)
		w.event(issueOwned(postsIssue), p.kind+".edited", alice, p.payload(id, issueOwned(postsIssue), body, at, time.Time{}), at)
	}
}

// remove is the delete of POSTS-1's post id at clock, as its route writes it
// (clearDeletedPostBody): the row keeping the body it clears, the post emptied and marked
// deleted, then its event.
func (p historyPost) remove(id, clock string) historyStep {
	return func(w world) {
		w.t.Helper()
		at := postsClock(clock)
		w.exec(`insert into post_body_history (`+p.column+`, body, edited_by, edited_at)
			select id, body, $2, $3 from public.`+p.table+` where id = $1`, id, w.encode(alice), at.Add(time.Millisecond))
		cleared := ""
		if p.table == "comments" {
			cleared = ", suggestion = null"
		}
		w.exec(`update public.`+p.table+` set body = ''`+cleared+`, deleted_at = $2, deleted_by = $3 where id = $1`, id, at, w.encode(alice))
		w.event(issueOwned(postsIssue), p.kind+".deleted", alice, p.payload(id, issueOwned(postsIssue), "", time.Time{}, at), at)
	}
}

// postBodyShown is how a pin of a post's body shows it: a body of up to 40 bytes as it is, a
// longer one by its md5, so a failure names a long body in a line.
const postBodyShown = `case when octet_length(body) <= 40 then body else 'md5 ' || md5(body) end`

func shownBody(body string) string {
	if len(body) <= 40 {
		return body
	}
	sum := md5.Sum([]byte(body))
	return "md5 " + hex.EncodeToString(sum[:])
}

// bodyAt pins the body of the post id at clock.
func (p historyPost) bodyAt(id, clock, body string) historyPin {
	return historyPin{cut: postsCut(clock), read: `select ` + postBodyShown + ` from ` + p.table + ` where id = $1`,
		args: []any{id}, want: shownBody(body)}
}

// requireEditRow holds the history row of POSTS-1's post id's event at clock to the full body
// it left, its payload's part of it and the payload's body_truncated, and to replaced, the body
// it copied from post_body_history (empty for none).
func (p historyPost) requireEditRow(w world, id, clock, body, replaced string) {
	w.t.Helper()
	var full, part, copied *string
	var truncated bool
	if err := w.database.Pool.QueryRow(w.t.Context(), `select body, payload_body, body_truncated, replaced_body
		from public.`+p.history()+` where `+p.column+` = $1 and created_at = $2`, id, postsClock(clock)).Scan(&full, &part, &truncated, &copied); err != nil {
		w.t.Fatalf("%s: read the history row of the event at %s: %v", p.table, clock, err)
	}
	wantPart, wantTruncated := model.EventBody(body)
	got := func(value *string) string {
		if value == nil {
			return "null"
		}
		return shownBody(*value)
	}
	if got(full) != shownBody(body) || got(part) != shownBody(wantPart) || truncated != wantTruncated || got(copied) != shownBody(replaced) && (replaced != "" || copied != nil) {
		w.t.Errorf("%s: the history row of the event at %s holds body %s, payload_body %s, body_truncated %t, replaced_body %s; want %s, %s, %t, %s",
			p.table, clock, got(full), got(part), truncated, got(copied), shownBody(body), shownBody(wantPart), wantTruncated, shownBody(replaced))
	}
}

// requireHistoryRows holds the post's history to want rows of the events that where (alias h)
// selects.
func (p historyPost) requireHistoryRows(w world, what, where string, want int) {
	w.t.Helper()
	var count int
	if err := w.database.Pool.QueryRow(w.t.Context(), `select count(*) from public.`+p.history()+` h where `+where).Scan(&count); err != nil {
		w.t.Fatalf("%s: count the history rows of %s: %v", p.table, what, err)
	}
	if count != want {
		w.t.Errorf("%s: the history holds %d rows of %s, want %d", p.table, count, what, want)
	}
}

// postWorkload are the design's workload rows 3 (i) to (vi), 6, 7, 8 and 11 that apply to the
// post: 3 (v) to a message, which a row can hold with no creating event, and 11 to a comment, whose
// comment.created an issue or a document owns.
func (p historyPost) postWorkload() []historyWorkloadRow {
	issue := issueOwned(postsIssue)
	written := func(began string, more ...historyStep) []historyStep {
		return append([]historyStep{seedPostsOwners, postHistoryBeganAt(began), p.create(postA, issue, "A", postsMade)}, more...)
	}
	everyType := written("09:00:00", p.create(postB, issue, "first", "10:00:00"))
	for index, kind := range p.states {
		at := postsClock("10:00:01").Add(time.Duration(index) * time.Second)
		clock := at.Format("15:04:05")
		switch kind {
		case p.kind + ".edited":
			everyType = append(everyType, p.editOf(postB, "edited", clock))
		case p.kind + ".deleted":
			continue
		default:
			everyType = append(everyType, func(w world) {
				w.event(issue, kind, alice, p.payload(postB, issue, "first", time.Time{}, time.Time{}), at)
			})
		}
	}
	if p.table == "comments" {
		// The anchor orphaned and its block pinned with no event (undated_writes_test.go).
		everyType = append(everyType, func(w world) {
			w.exec(`update comments set anchor = '{"quote": "first", "orphaned": true, "block_id": "b-1"}' where id = $1`, postB)
		})
	}
	everyType = append(everyType, p.remove(postB, "11:00:00"))
	rows := []historyWorkloadRow{
		{
			name:     "3 (i) a truncated edit whose whole body a later edit kept, then the post deleted",
			steps:    written("09:00:00", p.edit(postA, postsLong, "10:00:00", "10:00:00.001"), p.edit(postA, "C", "11:00:00", "11:00:00.001")),
			straddle: 4,
			pins:     []historyPin{p.bodyAt(postA, "10:30:00", postsLong), p.bodyAt(postA, "09:30:00", "A"), p.bodyAt(postA, "11:30:00", "C")},
			then:     p.remove(postA, "12:00:00"),
			thenPins: []historyPin{p.bodyAt(postA, "10:30:00", ""), p.bodyAt(postA, "09:30:00", "")},
			check: func(w world) {
				p.requireEditRow(w, postA, "10:00:00", postsLong, "A")
				p.requireEditRow(w, postA, "11:00:00", "C", postsLong)
			},
		},
		{
			name:     "3 (ii) edits whose later one began first: the count of edits at 10:20, the present at 11:00",
			steps:    written("09:00:00", p.edit(postA, "B", "10:30:00", "10:30:00.001"), p.edit(postA, "C", "10:10:00", "10:30:00.002")),
			straddle: 4,
			pins:     []historyPin{p.bodyAt(postA, "10:20:00", "B"), p.bodyAt(postA, "11:00:00", "C"), p.bodyAt(postA, "10:05:00", "A")},
		},
		{
			name:  "3 (iii) a truncated edit and a later edit, both before the history began, leave no body (reason T)",
			steps: written("12:00:00", p.edit(postA, postsLong, "10:00:00", ""), p.edit(postA, "C", "11:00:00", "")),
			pins:  []historyPin{p.bodyAt(postA, "10:30:00", ""), p.bodyAt(postA, "09:30:00", "A"), p.bodyAt(postA, "11:30:00", "C")},
		},
		{
			name:  "3 (iv) a truncated edit whose body the post still holds at the fill, then an edit after the fill",
			steps: written("09:00:00", p.edit(postA, postsLong, "10:00:00", "10:00:00.001")),
			pins:  []historyPin{p.bodyAt(postA, "10:30:00", postsLong)},
			then: func(w world) {
				p.requireEditRow(w, postA, "10:00:00", postsLong, "A")
				p.edit(postA, "C", "11:00:00", "11:00:00.001")(w)
			},
			thenPins: []historyPin{p.bodyAt(postA, "10:30:00", postsLong), p.bodyAt(postA, "11:30:00", "C")},
			check:    func(w world) { p.requireEditRow(w, postA, "11:00:00", "C", postsLong) },
		},
		{
			name:     "3 (vi) before the history began, edits whose later one began first and holds a truncated body",
			steps:    written("12:00:00", p.edit(postA, "B", "10:30:00", ""), p.edit(postA, postsLong, "10:10:00", "")),
			straddle: 4,
			pins:     []historyPin{p.bodyAt(postA, "10:20:00", ""), p.bodyAt(postA, "11:00:00", postsLong), p.bodyAt(postA, "10:05:00", "A")},
			check:    func(w world) { p.requireEditRow(w, postA, "10:10:00", postsLong, "") },
		},
		{
			// Row 6: each type of the when list, the edit keeping what it replaced, and the writes
			// that append no event.
			name:  "6 an event of each type of the when list, and the post's writes that append none",
			steps: everyType,
		},
		{
			// Row 7: written after the trigger, each write is the release before's, which writes no
			// history row; the trigger alone records it (historyRun.applyFill).
			name:  "7 edits and a delete as the release before writes them",
			steps: written("09:00:00", p.edit(postA, "B", "10:00:00", "10:00:00.001"), p.edit(postA, "C", "11:00:00", "11:00:00.001"), p.remove(postA, "12:00:00")),
			pins:  []historyPin{p.bodyAt(postA, "10:30:00", "")},
		},
		{
			// Row 8: one transaction start, two events, the second written after the trigger in the
			// straddling run.
			name:     "8 two edits of the post at one created_at",
			steps:    written("09:00:00", p.edit(postA, "B", "10:00:00", "10:00:00.001"), p.edit(postA, "C", "10:00:00", "10:00:00.002")),
			straddle: 4,
			pins:     []historyPin{p.bodyAt(postA, "09:59:59", "A"), p.bodyAt(postA, "10:00:00", "C")},
			check: func(w world) {
				p.requireHistoryRows(w, "the two edits at 10:00", `h.`+p.column+` = '`+postA+`' and h.created_at = '2026-11-10T10:00:00Z'`, 2)
			},
		},
	}
	if p.table == "messages" {
		rows = append(rows, historyWorkloadRow{
			name: "3 (v) a message written with no creating event reads the body its first edit replaced",
			steps: []historyStep{seedPostsOwners, postHistoryBeganAt("09:00:00"),
				func(w world) { p.insertRow(w, postA, issue, "A", postsClock(postsMade)) },
				p.edit(postA, "B", "10:00:00", "10:00:00.001")},
			pins: []historyPin{p.bodyAt(postA, "09:30:00", "A"), p.bodyAt(postA, "10:30:00", "B")},
		})
	} else {
		rows = append(rows, historyWorkloadRow{
			name:  "11 comment.created on the issue and on the project's document",
			steps: written("09:00:00", p.create(postB, artifactOwned(postsDocument), "On the document", "10:00:00")),
			pins:  []historyPin{p.bodyAt(postB, "10:00:00", "On the document"), p.bodyAt(postA, "10:00:00", "A")},
			check: func(w world) {
				p.requireHistoryRows(w, "the issue's comment", `h.kind = 'comment.created' and h.issue_key = '`+postsIssue+`' and h.comment_id = '`+postA+`'`, 1)
				p.requireHistoryRows(w, "the document's comment", `h.kind = 'comment.created' and h.artifact_id = '`+postsDocument+`' and h.comment_id = '`+postB+`'`, 1)
			},
		})
	}
	return rows
}

// editOf is an edit after the history began, which keeps what it replaced a millisecond after it
// began.
func (p historyPost) editOf(id, body, clock string) historyStep {
	kept := postsClock(clock).Add(time.Millisecond).Format("15:04:05.000")
	return p.edit(id, body, clock, kept)
}

// postRules are the rules of the post's shadow that read a source other than its events, each
// source set after the fill, where the history reader still reads it live, or before the trigger,
// for post_body_history, whose rows the history copies (B4, B6).
func (p historyPost) postRules() []historyRuleRow {
	issue := issueOwned(postsIssue)
	nothing := func(world) {}
	// edited writes the post A at 08:00, edited to B at 10:00 and to C at 11:00 after the history
	// began at 09:00, each edit keeping what it replaced.
	edited := func(w world) {
		w.t.Helper()
		for _, step := range []historyStep{seedPostsOwners, postHistoryBeganAt("09:00:00"), p.create(postA, issue, "A", postsMade),
			p.editOf(postA, "B", "10:00:00"), p.editOf(postA, "C", "11:00:00")} {
			step(w)
		}
	}
	body := `select ` + postBodyShown + ` from ` + p.table + ` where id = $1`
	set := func(statement string, args ...any) historyStep {
		return func(w world) { w.exec(statement, args...) }
	}
	began := func(clock string) historyStep { return postHistoryBeganAt(clock) }
	rules := []historyRuleRow{
		{
			name: "a post deleted at any time has no body at every cut (B1)",
			seed: edited, cut: postsCut("10:30:00"), read: body, args: []any{postA},
			variants: []historyRuleVariant{
				{name: "standing", vary: nothing, want: "B"},
				{name: "deleted after the cut", vary: set(`update `+p.table+` set deleted_at = '2026-11-10T13:00:00Z', deleted_by = '{"kind":"user","id":"alice"}' where id = $1`, postA), want: ""},
			},
		},
		{
			name: "with no edit after the cut the body is the row's (B2)",
			seed: edited, cut: postsCut("11:30:00"), read: body, args: []any{postA},
			variants: []historyRuleVariant{
				{name: "as the edit left it", vary: nothing, want: "C"},
				{name: "changed with no event", vary: set(`update `+p.table+` set body = 'Q' where id = $1`, postA), want: "Q"},
			},
		},
		{
			name: "the search vector is the body's at the cut",
			seed: edited, cut: postsCut("11:30:00"), read: `select (search @@ plainto_tsquery('english', 'zebra'))::text from ` + p.table + ` where id = $1`, args: []any{postA},
			variants: []historyRuleVariant{
				{name: "as the edit left it", vary: nothing, want: "false"},
				{name: "changed with no event", vary: set(`update `+p.table+` set body = 'A zebra' where id = $1`, postA), want: "true"},
			},
		},
		{
			name: "an edit after the cut that began after the history did reads its kept body, else the newest payload's (B3)",
			seed: edited, cut: postsCut("10:45:00"), read: body, args: []any{postA},
			variants: []historyRuleVariant{
				{name: "began before the edit", vary: began("10:30:00"), want: "A"},
				{name: "began after the edit", vary: began("11:30:00"), want: "B"},
			},
		},
		{
			name: "the kept bodies before the one an edit replaced are counted from when the history began (B5)",
			seed: edited, cut: postsCut("10:30:00"), read: body, args: []any{postA},
			variants: []historyRuleVariant{
				{name: "began before both edits", vary: began("09:00:00"), want: "B"},
				{name: "began between the first edit and the cut", vary: began("10:15:00"), want: "A"},
			},
		},
		{
			name: "the kept body, by its edited_at and id, is the body at the cut (B4)",
			seed: edited, cut: postsCut("10:30:00"), read: body, args: []any{postA},
			variants: []historyRuleVariant{
				{name: "as kept", vary: nothing, beforeTheTrigger: true, want: "B"},
				{name: "its body another", vary: set(`update post_body_history set body = 'H' where `+p.column+` = $1 and body = 'B'`, postA), beforeTheTrigger: true, want: "H"},
				{name: "kept first", vary: set(`update post_body_history set edited_at = '2026-11-10T09:30:00Z' where `+p.column+` = $1 and body = 'B'`, postA), beforeTheTrigger: true, want: "A"},
			},
		},
		{
			name: "no kept body at the count leaves no body (B6)",
			seed: edited, cut: postsCut("10:30:00"), read: body, args: []any{postA},
			variants: []historyRuleVariant{
				{name: "kept", vary: nothing, beforeTheTrigger: true, want: "B"},
				{name: "its row gone", vary: set(`delete from post_body_history where `+p.column+` = $1 and body = 'B'`, postA), beforeTheTrigger: true, want: ""},
			},
		},
		{
			name: "a post whose row is gone is in no shadow",
			seed: edited, cut: postsCut("10:30:00"), read: `select count(*)::text from ` + p.table + ` where id = $1`, args: []any{postA},
			variants: []historyRuleVariant{
				{name: "kept", vary: nothing, want: "1"},
				{name: "removed", vary: set(`delete from `+p.table+` where id = $1`, postA), want: "0"},
			},
		},
	}
	return append(rules, p.rowRules(edited)...)
}

// postsAsk and postsNode are an ask and a graph node a rule names in a comment's row.
const (
	postsAsk  = "00000000-0000-4000-8000-000000000a31"
	postsNode = "posts-node-1"
)

// rowRules are the rules of the columns the post's shadow takes from its row: each column no
// event records, which a rule changes all at once, the comment's suggestion, which a delete hides,
// and the message's row gate, which needs no event.
func (p historyPost) rowRules(edited historyStep) []historyRuleRow {
	nothing := func(world) {}
	bob := `{"kind":"user","id":"bob"}`
	if p.table == "comments" {
		return []historyRuleRow{
			{
				name: "every column of a comment no event records is the row's",
				seed: func(w world) {
					edited(w)
					w.exec(`insert into asks (id, issue_key, author, question, created_at) values ($1, $2, $3, 'Which?', $4)`,
						postsAsk, postsIssue, w.encode(alice), postsClock(postsMade))
					w.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
						values ('comment', $1, 'comment', 'public', 'live', $2, $3, 0)`, postsNode, postsClock(postsMade), w.encode(alice))
				},
				cut: postsCut("11:30:00"),
				read: `select concat_ws('|', coalesce(issue_key, '-'), coalesce(artifact_id::text, '-'), author->>'id', coalesce(reply_to::text, '-'),
					to_char(created_at at time zone 'UTC', 'HH24:MI:SS.MS'), coalesce(ask_id::text, '-'), coalesce(turn, '-'),
					coalesce(written_version::text, '-'), coalesce(replies_to_block, '-'), coalesce(answers::text, '-'), coalesce(node_kind, '-'),
					coalesce(node_address, '-'), coalesce(deleted_by->>'id', '-'), coalesce(replies_to_quote, '-'), coalesce(replies_to_occurrence::text, '-'))
					from comments where id = $1`,
				args: []any{postA},
				variants: []historyRuleVariant{
					{name: "as written", vary: nothing, want: postsIssue + "|-|alice|-|08:00:00.001|-|-|-|-|-|-|-|-|-|-"},
					{name: "changed with no event", vary: func(w world) {
						w.exec(`update comments set issue_key = null, artifact_id = $2, author = $3, reply_to = $1, created_at = '2026-11-10T08:30:00Z',
							ask_id = $4, turn = 'human', written_version = 3, replies_to_block = 'b-1', answers = $1, node_kind = 'comment',
							node_address = $5, deleted_by = $3, replies_to_quote = 'quoted', replies_to_occurrence = 2 where id = $1`,
							postA, postsDocument, bob, postsAsk, postsNode)
					}, want: "-|" + postsDocument + "|bob|" + postA + "|08:30:00.000|" + postsAsk + "|human|3|b-1|" + postA + "|comment|" + postsNode + "|bob|quoted|2"},
				},
			},
			{
				name: "a comment deleted at any time has no suggestion at every cut",
				seed: func(w world) {
					seedPostsOwners(w)
					at := postsClock(postsMade)
					commentPost.insertRow(w, postA, issueOwned(postsIssue), "A", at)
					comment := newComment(postA, postsIssue, alice, "A", at)
					comment.Suggestion = &model.Suggestion{ReplaceWith: "S"}
					w.event(issueOwned(postsIssue), "comment.created", alice, commentPayload(comment), at)
				},
				cut:  postsCut("09:00:00"),
				read: `select coalesce(suggestion->>'replace_with', '-') from comments where id = $1`, args: []any{postA},
				variants: []historyRuleVariant{
					{name: "standing", vary: nothing, want: "S"},
					{name: "deleted after the cut", vary: func(w world) {
						w.exec(`update comments set deleted_at = '2026-11-10T13:00:00Z', deleted_by = $2 where id = $1`, postA, bob)
					}, want: "-"},
				},
			},
		}
	}
	return []historyRuleRow{
		{
			name: "every column of a message no event records is the row's",
			seed: func(w world) {
				edited(w)
				p.insertRow(w, postB, issueOwned(postsIssue), "Earlier", postsClock("07:30:00"))
				w.exec(`insert into broadcasts (id, author, body, delivery, created_at) values ($1, $2, 'To all', 'btw', $3)`,
					postD, w.encode(alice), postsClock("07:30:00"))
			},
			cut: postsCut("11:30:00"),
			read: `select concat_ws('|', coalesce(issue_key, '-'), author->>'id', to_char(created_at at time zone 'UTC', 'HH24:MI:SS'),
				coalesce(in_reply_to::text, '-'), coalesce(target, '-'), coalesce(broadcast_id::text, '-'), coalesce(broadcast_position::text, '-'),
				coalesce(replies_to_block, '-'), coalesce(replies_to_quote, '-'), coalesce(replies_to_occurrence::text, '-'), coalesce(deleted_by->>'id', '-'))
				from messages where id = $1`,
			args: []any{postA},
			variants: []historyRuleVariant{
				{name: "as written", vary: nothing, want: postsIssue + "|alice|08:00:00|-|-|-|-|-|-|-|-"},
				{name: "changed with no event", vary: func(w world) {
					w.exec(`update messages set issue_key = $2, author = $3, created_at = '2026-11-10T08:30:00Z', in_reply_to = $4, target = 'session:other',
						broadcast_id = $5, broadcast_position = 1, replies_to_block = 'b-1', replies_to_quote = 'quoted', replies_to_occurrence = 2,
						deleted_by = $3 where id = $1`, postA, postsIssueTwo, bob, postB, postD)
				}, want: postsIssueTwo + "|bob|08:30:00|" + postB + "|session:other|" + postD + "|1|b-1|quoted|2|bob"},
			},
		},
		{
			name: "a message is in the shadow from its row's created_at, with no event",
			seed: func(w world) {
				seedPostsOwners(w)
				p.insertRow(w, postA, issueOwned(postsIssue), "A", postsClock(postsMade))
			},
			cut:  postsCut("09:30:00"),
			read: `select count(*)::text from messages where id = $1`, args: []any{postA},
			variants: []historyRuleVariant{
				{name: "written before the cut", vary: nothing, want: "1"},
				{name: "written after the cut", vary: func(w world) {
					w.exec(`update messages set created_at = '2026-11-10T10:00:00Z' where id = $1`, postA)
				}, want: "0"},
			},
		},
	}
}

// postEntity is the registry entry the comments and the messages share: L the post's state
// types, P the post's id in the payload, by which the shadow reads a post's events whatever owns
// them, and the rows the two posts share.
func (p historyPost) postEntity() historyEntity {
	issue := issueOwned(postsIssue)
	editedAt := postsClock("10:00:00")
	shapes := map[string][]historyShapeColumn{}
	for _, kind := range p.states {
		columns := []historyShapeColumn{{p.column, []string{"id"}}, {"payload_body", []string{"body"}}}
		if p.table == "comments" {
			columns = append(columns, historyShapeColumn{"anchor", []string{"anchor"}}, historyShapeColumn{"resolved", []string{"resolved"}},
				historyShapeColumn{"suggestion", []string{"suggestion"}}, historyShapeColumn{"resolved_by", []string{"resolved_by"}})
		}
		shapes[kind] = columns
	}
	return historyEntity{
		table:  p.table,
		types:  slices.Clone(p.states),
		owners: func(row string) string { return row + ".payload->>'id' is not null" },
		keys:   []string{"id"},
		times:  `select applied_at from public.schema_migrations where version = 20261110224508`,
		seed: func(w world) {
			w.t.Helper()
			for _, step := range []historyStep{seedPostsOwners, postHistoryBeganAt("09:00:00"), p.create(postA, issue, "A", postsMade),
				func(w world) { p.insertRow(w, postC, issue, postsLong, postsClock(postsMade)) }} {
				step(w)
			}
			w.exec(`insert into post_body_history (`+p.column+`, body, edited_by, edited_at) values ($1, 'Before', $2, $3)`,
				postC, w.encode(alice), postsClock("09:59:00"))
		},
		eventOf: func(kind string) historyWrite {
			return historyWrite{issue, kind, p.payload(postA, issue, "A", editedAt, time.Time{})}
		},
		commits: []historyCommitRow{
			{
				name:  "an event whose payload names no post records nothing",
				write: historyWrite{issue, p.kind + ".created", map[string]any{"body": "No id"}},
			},
			{
				name:     "an edit records the whole body its post holds and the body it replaced",
				write:    historyWrite{issue, p.kind + ".edited", p.payload(postC, issue, postsLong, editedAt, time.Time{})},
				recorded: true,
				columns: map[string]any{p.column: postC, "body": postsLong, "payload_body": func() string { part, _ := model.EventBody(postsLong); return part }(),
					"body_truncated": "true", "replaced_body": "Before"},
			},
			{
				// The shadow compared the payload's id with the post's as text, so an id in upper case
				// matched no post.
				name:     "an event whose post id is no uuid's own lower-case text names no post",
				write:    historyWrite{issue, p.kind + ".edited", p.payload(strings.ToUpper(postA), issue, "A", editedAt, time.Time{})},
				recorded: true,
				columns:  map[string]any{p.column: nil, "payload_body": "A", "replaced_body": nil},
				filled:   true,
			},
			p.invalidCommit("an event whose payload values fit no column records them as null"),
			p.invalidCommit("an event whose payload values fit no column records them as null again, on the plan the first one cached"),
		},
		reads: []historyReadRow{
			{"the edited_at of the newest event at the cut", func(w world) historyRead {
				id := w.event(issue, p.kind+".edited", alice, p.payload(postA, issue, "A", editedAt, time.Time{}), editedAt)
				return historyRead{
					event: id, change: `update ` + p.history() + ` set edited_at = '2026-11-10T10:05:00Z' where event_id = $1`,
					cut: postsCut("10:30:00"), read: `select to_char(edited_at at time zone 'UTC', 'HH24:MI:SS') from ` + p.table + ` where id = $1`,
					args: []any{postA}, payload: "10:00:00", history: "10:05:00",
				}
			}},
			{"the body an edit after the cut replaced", func(w world) historyRead {
				p.editOf(postA, "B", "10:00:00")(w)
				var id int64
				if err := w.database.Pool.QueryRow(w.t.Context(), `select max(id) from events`).Scan(&id); err != nil {
					w.t.Fatal(err)
				}
				return historyRead{
					event: id, change: `update ` + p.history() + ` set replaced_body = 'H' where event_id = $1`,
					cut: postsCut("09:30:00"), read: `select body from ` + p.table + ` where id = $1`,
					args: []any{postA}, payload: "A", history: "H",
				}
			}},
			{"the body of the newest event at the cut before an edit made before the history began", func(w world) historyRead {
				w.exec(`update schema_migrations set applied_at = '2026-11-10T12:00:00Z' where version = 20261110224508`)
				id := w.event(issue, p.kind+".edited", alice, p.payload(postA, issue, "B", editedAt, time.Time{}), editedAt)
				w.exec(`update `+p.table+` set body = 'C' where id = $1`, postA)
				w.event(issue, p.kind+".edited", alice, p.payload(postA, issue, "C", postsClock("11:00:00"), time.Time{}), postsClock("11:00:00"))
				return historyRead{
					event: id, change: `update ` + p.history() + ` set payload_body = 'P' where event_id = $1`,
					cut: postsCut("10:30:00"), read: `select body from ` + p.table + ` where id = $1`,
					args: []any{postA}, payload: "B", history: "P",
				}
			}},
		},
		workload: p.postWorkload(),
		rules:    p.postRules(),
		shapes:   shapes,
	}
}

// invalidCommit is a row of TestAHistoryRowCommitsWithItsWrite whose payload holds a value of no
// type its column takes in each member the history casts, and a time a cast would resolve as it
// runs, which the history records as null and which raise nothing.
func (p historyPost) invalidCommit(name string) historyCommitRow {
	payload := map[string]any{"id": "not-a-uuid", "body": "Odd", "body_truncated": "partly", "edited_at": "tomorrow 10:00"}
	columns := map[string]any{p.column: nil, "edited_at": nil, "body_truncated": "false", "payload_body": "Odd", "body": "Odd"}
	if p.table == "comments" {
		payload["resolved"], payload["resolved_at"] = "maybe", "someday"
		columns["resolved"], columns["resolved_at"] = nil, nil
	}
	return historyCommitRow{name: name, write: historyWrite{issueOwned(postsIssue), p.kind + ".edited", payload}, recorded: true, columns: columns}
}
