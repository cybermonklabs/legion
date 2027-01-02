package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestCopyShiftsTimesSoAgesAreKept checks source and replica ages through the guarded copy path.
// Times written by the copy's server after the recovery point stay unchanged.
func TestCopyShiftsTimesSoAgesAreKept(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "AGE", 1)
	var issueBefore, commentBefore time.Time
	if err := database.Pool.QueryRow(ctx, `select created_at from issues where key = 'AGE-1'`).Scan(&issueBefore); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select created_at from comments where issue_key = 'AGE-1'`).Scan(&commentBefore); err != nil {
		t.Fatal(err)
	}
	first := time.Now().Add(-240 * time.Hour).UTC().Truncate(time.Microsecond)
	unkeyed := map[string]string{
		"session_projects":         `insert into session_projects (session_id, project_key, first_at) values ('ses-age', 'AGE', $1)`,
		"session_reached_projects": `insert into session_reached_projects (session_id, project_key, first_at) values ('ses-age', 'AGE', $1)`,
		"session_owners":           `insert into session_owners (session_id, login, first_at) values ('ses-age', 'alice', $1)`,
		"doc_ask_block_authors": `insert into doc_ask_block_authors (artifact_id, block_id, actor, recorded_at)
			select id, 'b-age', '{"kind":"user","id":"alice"}', $1 from artifacts where issue_key = 'AGE-1' limit 1`,
	}
	for table, insert := range unkeyed {
		if tag, err := database.Pool.Exec(ctx, insert, first); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("seed a row of %s: %v, %d rows", table, err, tag.RowsAffected())
		}
	}
	recovery := time.Now().Add(-72 * time.Hour).UTC()
	stored, embedded := recovery.Add(-time.Hour).Truncate(time.Microsecond), recovery.Add(71*time.Hour).Truncate(time.Microsecond)
	if tag, err := database.Pool.Exec(ctx, `update embeddings set created_at = $1, embedded_at = $2 where kind = 'issue' and id = 'AGE-1'`, stored, embedded); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("date AGE-1's vector: %v (%s)", err, tag)
	}
	if _, err := database.Pool.Exec(ctx, `update embeddings_rate_limit set last_refill_at = $1`, embedded); err != nil {
		t.Fatal(err)
	}
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: recovery,
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	shift := rec.StartedAt.Sub(recovery)
	var refilled time.Time
	if err := database.Pool.QueryRow(ctx, `select last_refill_at from embeddings_rate_limit`).Scan(&refilled); err != nil || !refilled.Equal(embedded) {
		t.Errorf("the embedder's budget was refilled at %s (%v), want the time of the copy's own server kept, %s: one ahead of now stops every embedding until then", refilled, err, embedded)
	}
	for _, key := range []string{"AGE-1", "AGE-2"} {
		var storedAfter, embeddedAfter time.Time
		if err := database.Pool.QueryRow(ctx, `select created_at, embedded_at from embeddings where kind = 'issue' and id = $1`, key).Scan(&storedAfter, &embeddedAfter); err != nil {
			t.Fatalf("read %s's vector: %v", key, err)
		}
		if !embeddedAfter.Equal(embedded) || (storedAfter.Sub(stored)-shift).Abs() > time.Millisecond {
			t.Errorf("%s's row of an hour before the recovery point is dated %s and its vector, made on the copy, %s; want the row moved with the source's times and the vector kept at %s",
				key, storedAfter, embeddedAfter, embedded)
		}
	}
	if d := time.Duration(rec.TimeShiftSeconds*float64(time.Second)) - shift; d.Abs() > time.Millisecond {
		t.Errorf("copy.json time_shift_seconds = %f, want %f", rec.TimeShiftSeconds, shift.Seconds())
	}
	for table, read := range map[string]string{
		"session_projects":         `select first_at from session_projects where session_id like 'ses-age%'`,
		"session_reached_projects": `select first_at from session_reached_projects where session_id like 'ses-age%'`,
		"session_owners":           `select first_at from session_owners where session_id like 'ses-age%'`,
		"doc_ask_block_authors":    `select recorded_at from doc_ask_block_authors where block_id = 'b-age'`,
	} {
		rows, err := database.Pool.Query(ctx, read)
		if err != nil {
			t.Fatal(err)
		}
		times, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
		if err != nil {
			t.Fatal(err)
		}
		if len(times) != 2 {
			t.Errorf("%s holds %d rows of the seeded one after the copy at multiple 2, want the source's and its replica's", table, len(times))
		}
		for _, at := range times {
			if d := at.Sub(first) - shift; d.Abs() > time.Millisecond {
				t.Errorf("a row of %s, source or replica, moved %s, want the shift %s", table, at.Sub(first), shift)
			}
		}
	}
	for _, key := range []string{"AGE-1", "AGE-2"} {
		var storedAfter, embeddedAfter time.Time
		if err := database.Pool.QueryRow(ctx, `select created_at, embedded_at from embeddings where kind = 'issue' and id = $1`, key).Scan(&storedAfter, &embeddedAfter); err != nil {
			t.Fatalf("read %s's vector: %v", key, err)
		}
		if !embeddedAfter.Equal(embedded) || (storedAfter.Sub(stored)-shift).Abs() > time.Millisecond {
			t.Errorf("%s's row of an hour before the recovery point is dated %s and its vector, made on the copy, %s; want the row moved with the source's times and the vector kept at %s",
				key, storedAfter, embeddedAfter, embedded)
		}
	}
	for _, key := range []string{"AGE-1", "AGE-2"} {
		var issueAfter, commentAfter time.Time
		if err := database.Pool.QueryRow(ctx, `select created_at from issues where key = $1`, key).Scan(&issueAfter); err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		if err := database.Pool.QueryRow(ctx, `select created_at from comments where issue_key = $1`, key).Scan(&commentAfter); err != nil {
			t.Fatalf("read the comment of %s: %v", key, err)
		}
		for _, c := range []struct {
			name          string
			before, after time.Time
		}{{"issue", issueBefore, issueAfter}, {"comment", commentBefore, commentAfter}} {
			ageAtRecovery := recovery.Sub(c.before)
			ageAtStart := rec.StartedAt.Sub(c.after)
			if (ageAtStart - ageAtRecovery).Abs() > time.Millisecond {
				t.Errorf("%s of %s: age at the copy's start %s, at the recovery point %s", c.name, key, ageAtStart, ageAtRecovery)
			}
		}
	}
	var sourceFirst, replicaFirst time.Time
	if err := database.Pool.QueryRow(ctx, `select
			(select first_at from session_projects where session_id = 'ses-age' and project_key = 'AGE'),
			(select first_at from session_projects where session_id = 'ses-age-r1' and project_key = 'AGE')`).Scan(&sourceFirst, &replicaFirst); err != nil {
		t.Fatalf("read the session's first act in AGE and in its replica: %v", err)
	}
	if moved := sourceFirst.Sub(first); (moved - shift).Abs() > time.Millisecond {
		t.Errorf("session_projects' first_at of the source moved by %s, want the shift %s", moved, shift)
	}
	if !replicaFirst.Equal(sourceFirst) {
		t.Errorf("session_projects' first_at of the replica is %s, its source's %s (%s apart; the shift is %s)", replicaFirst, sourceFirst, replicaFirst.Sub(sourceFirst), shift)
	}
}

// No table marked OwnTimes currently holds an actor, so this fixture adds one after the schema guard.
func TestOwnTimesShiftScrubsAnActorsOriginWithoutMovingItsServerTime(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"embeddings", "embeddings_rate_limit"} {
		t.Run(table, func(t *testing.T) {
			database := storetest.Open(t)
			ctx := t.Context()
			writeSmallCopySource(t, database, "ORGT", 1)
			failures, err := copyCatalogRuleFailures(ctx, database.Pool, false)
			if err != nil || len(failures) != 0 {
				t.Fatalf("schema guard: %v, %v", failures, err)
			}
			recovery := time.Now().Add(-72 * time.Hour).UTC().Truncate(time.Microsecond)
			written := recovery.Add(71 * time.Hour)
			column := "embedded_at"
			if table == "embeddings_rate_limit" {
				column = "last_refill_at"
			}
			if _, err := database.Pool.Exec(ctx, `alter table `+quoteIdent(table)+` add column made_by jsonb`); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `update `+quoteIdent(table)+` set made_by = '{"kind":"session","id":"ses-age","origin":{"cwd":"/home/alice/ledger"}}', `+quoteIdent(column)+` = $1`, written); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `create schema loadtest_copy; set check_function_bodies = off; `+copyFunctionsSQL+`; set check_function_bodies = on`, pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatal(err)
			}
			progress := copyProgress{pool: database.Pool, copyID: "origin-shift"}
			if err := progress.ensure(ctx); err != nil {
				t.Fatal(err)
			}
			meta, err := loadCopyTableMeta(ctx, database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			mp := copyMultiplier{db: database, progress: progress, meta: meta,
				rec: &copyRecord{TimeShiftSeconds: (72 * time.Hour).Seconds(), Clone: copyClone{RecoveryPoint: recovery}}}
			if _, err := mp.maskTable(ctx, table); err != nil {
				t.Fatal(err)
			}
			if _, err := mp.shiftTable(ctx, table); err != nil {
				t.Fatal(err)
			}
			var rows, unchanged, scrubbed int
			if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where `+quoteIdent(column)+` = $1),
				count(*) filter (where made_by = '{"kind":"session","id":"ses-age","origin":{"cwd":"xxxxxxxxxxxxxxxxxx"}}'::jsonb)
				from `+quoteIdent(table), written).Scan(&rows, &unchanged, &scrubbed); err != nil {
				t.Fatal(err)
			}
			if rows == 0 || unchanged != rows || scrubbed != rows {
				t.Errorf("own-times rows=%d unchanged timestamps=%d scrubbed actors=%d", rows, unchanged, scrubbed)
			}
		})
	}
}

// TestCopyShiftKeepsThePriorityMembersEventHour copies issues that advance a priority from a recovery
// point 72 h 25 min old. The server's priorities read finds the rows of the newest hour by equality,
// so newest_event_hour is, on each row of the source and of its replica, the whole UTC hour of the
// member issue's newest event after the shift, as the server's own census of the table reads it, and
// null on the row of an issue whose stored event pair is behind.
func TestCopyShiftKeepsThePriorityMembersEventHour(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"HOUR","name":"Event hours"}`)
		copyTestPost(t, handler, "/api/v1/priorities", `{"id":"keep-hours","title":"Keep hours","description":"Date each priority by its newest event.","owner":"alice"}`)
		for _, title := range copySmallTitles[:3] {
			copyTestPost(t, handler, "/api/v1/issues", `{"project":"HOUR","title":"`+title+`","advances":["keep-hours"],"force":true}`)
		}
	})
	if tag, err := database.Pool.Exec(ctx, `update issues set last_event_at_seq = last_seq - 1 where key = 'HOUR-3'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("leave HOUR-3's event pair behind: %v (%s)", err, tag)
	}
	hours := func() (whole, behind, wrong int, newest time.Time) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select count(m.newest_event_hour), count(*) - count(m.newest_event_hour),
				count(*) filter (where m.newest_event_hour is distinct from case when i.last_seq > 0 and i.last_event_at_seq = i.last_seq
					then date_bin('1 hour', i.last_event_at, timestamptz '2000-01-01 00:00:00+00') end),
				max(m.newest_event_hour)
			from priority_members m join issues i on i.key = m.issue_key`).Scan(&whole, &behind, &wrong, &newest); err != nil {
			t.Fatal(err)
		}
		return whole, behind, wrong, newest
	}
	whole, behind, wrong, before := hours()
	if whole != 2 || behind != 1 || wrong != 0 {
		t.Fatalf("the source holds %d rows with their event's hour, %d with none and %d with a wrong one, want 2, 1 and 0", whole, behind, wrong)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72*time.Hour - 25*time.Minute).UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	whole, behind, wrong, after := hours()
	if whole != 4 || behind != 2 || wrong != 0 {
		t.Errorf("the copy holds %d rows with an hour, %d with none and %d whose hour is not their newest event's, want 4, 2 and 0; the newest is %s", whole, behind, wrong, after)
	}
	if moved := after.Sub(before); moved != 72*time.Hour && moved != 73*time.Hour {
		t.Errorf("the newest event's hour moved by %s, want 72 or 73 whole hours", moved)
	}
}

// TestCopyShiftsAnIssueSessionPairOnce copies a clone whose issue holds two events of one session,
// with the issue_sessions pair 20261204124951's insert trigger keeps for them, from a recovery
// point three days old, and finds the pair's first_at equal to the earliest created_at of its
// session's events on the issue after the shift, for the clone's pair and for its replica's, SES-2
// and ses-shift-r1: the shift moves first_at once, by issue_sessions' own update, and no trigger
// of events moves it again from the shifted events.
func TestCopyShiftsAnIssueSessionPairOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "SES", 1)
	const session = "ses-shift"
	earliest := time.Now().Add(-5 * 24 * time.Hour).UTC().Truncate(time.Microsecond)
	for i, at := range []time.Time{earliest.Add(24 * time.Hour), earliest} {
		if _, err := database.Pool.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ('SES-1', $1, 'issue.updated', jsonb_build_object('kind', 'session', 'id', $2::text), '{}'::jsonb, false, $3)
		`, 1000+i, session, at); err != nil {
			t.Fatalf("insert a session event: %v", err)
		}
	}
	pair := func(key, session string) (firstAt, eventsMin time.Time) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			select s.first_at,
			       (select min(e.created_at) from events e
			         where e.issue_key = s.issue_key and e.actor->>'kind' = 'session' and e.actor->>'id' = s.session_id)
			from issue_sessions s
			where s.issue_key = $1 and s.session_id = $2
		`, key, session).Scan(&firstAt, &eventsMin); err != nil {
			t.Fatalf("read the issue_sessions pair of %s and %s: %v", key, session, err)
		}
		return firstAt, eventsMin
	}
	if firstAt, _ := pair("SES-1", session); !firstAt.Equal(earliest) {
		t.Fatalf("the clone's pair holds first_at %s before the copy, want its earliest event's %s", firstAt, earliest)
	}
	recovery := time.Now().Add(-72 * time.Hour).UTC()
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: recovery,
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	shift := time.Duration(rec.TimeShiftSeconds * float64(time.Second))
	for _, p := range []struct{ key, session string }{{"SES-1", session}, {"SES-2", session + "-r1"}} {
		key := p.key
		firstAt, eventsMin := pair(key, p.session)
		if moved := eventsMin.Sub(earliest); (moved - shift).Abs() > time.Millisecond {
			t.Errorf("%s: the earliest session event moved by %s, want the shift %s", key, moved, shift)
		}
		if !firstAt.Equal(eventsMin) {
			t.Errorf("%s: the pair's first_at is %s, its session's earliest event %s (%s apart; the shift is %s)", key, firstAt, eventsMin, firstAt.Sub(eventsMin), shift)
		}
	}
}

// TestEachReplicaSessionHoldsItsOwnHistory copies, at multiple 3, a source where the session
// ses-copied wrote events, an ask, a message and a comment, and people answered it through the outbox's
// topics, message and comment deliveries, a mention and fallback copies, beside the Legion daemon
// of the project. Each replica names ses-copied-r<k> wherever its source names ses-copied: the
// events' actor, an act's session and agent topics, issue_sessions, the session: targets, the
// authors, the role holders, the graph's session nodes and tuples and session_projects. The
// daemon's legion-daemon:SID, the shared person node and the columns the copy keeps stay as their
// source holds them, so the original session holds its history once, and the answers read
// (sessionanswers.List) returns for ses-copied-r<k> the replica's items, as many and with the same
// relations as ses-copied's.
func TestEachReplicaSessionHoldsItsOwnHistory(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "SID", 1)
	const (
		session  = "ses-copied"
		daemon   = "legion-daemon:SID"
		askID    = "5e5a0000-0000-4000-8000-00000000000a"
		topicC   = "5e5a0000-0000-4000-8000-0000000000c1"
		mention  = "5e5a0000-0000-4000-8000-0000000000c2"
		toS      = "5e5a0000-0000-4000-8000-0000000000d1"
		fromS    = "5e5a0000-0000-4000-8000-0000000000d2"
		replyToS = "5e5a0000-0000-4000-8000-0000000000d3"
		ofS      = "5e5a0000-0000-4000-8000-0000000000c3"
		issueTop = "notifications.dispatch.issue.SID.SID-1."
	)
	at := time.Now().Add(-30 * time.Minute).UTC().Truncate(time.Microsecond)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", strings.TrimSpace(firstLine(query)), err)
		}
	}
	seq := 1000
	event := func(eventType, actor, payload string, published []string, refused string) int64 {
		t.Helper()
		seq++
		var id int64
		if err := database.Pool.QueryRow(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at, published_destinations, refused_destinations)
			values ('SID-1', $1, $2, $3::jsonb, $4::jsonb, false, $5, $5, $6, $7::jsonb) returning id`,
			seq, eventType, actor, payload, at, append([]string{issueTop + eventType}, published...), refused).Scan(&id); err != nil {
			t.Fatalf("insert the %s event %d: %v", eventType, seq, err)
		}
		return id
	}
	const (
		self      = `{"kind":"session","id":"ses-copied","proven":true,"act":{"session":"ses-copied","session_proven":true}}`
		delegated = `{"kind":"session","id":"ses-copied","proven":true,"act":{"session":"legion-daemon:SID","session_proven":true}}`
		throughS  = `{"kind":"user","id":"alice","act":{"session":"ses-copied"}}`
		bySession = `{"kind":"session","id":"ses-copied"}`
		byDaemon  = `{"kind":"session","id":"legion-daemon:SID"}`
		alice     = `{"kind":"user","id":"alice"}`
	)
	event("issue.updated", self, `{"write_id":"5e5a0000-0000-4000-8000-0000000000e1"}`, []string{"notifications.agent.ses-copied"}, `{"notifications.agent.SID.ses-copied":"no responders"}`)
	event("issue.updated", delegated, `{}`, nil, `{}`)
	exec(`insert into asks (id, issue_key, author, question, created_at) values ($1, 'SID-1', $2::jsonb, 'Ship the copy?', $3)`, askID, bySession, at)
	event("ask.opened", bySession, `{"id":"`+askID+`"}`, nil, `{}`)
	answer := `{"user":"alice","selected":[],"text":"Yes","at":"` + at.Format(time.RFC3339Nano) + `","act":{"session":"ses-copied"}}`
	exec(`update asks set state = 'answered', answer = $2::jsonb where id = $1`, askID, answer)
	event("ask.answered", alice, `{"id":"`+askID+`"}`, []string{"notifications.agent.ses-copied"}, `{}`)
	exec(`insert into comments (id, issue_key, author, body, created_at) values ($1, 'SID-1', $3::jsonb, 'Read through the topic.', $2), ($4, 'SID-1', $3::jsonb, 'Read through the mention.', $2)`,
		topicC, at, alice, mention)
	event("comment.created", alice, `{"id":"`+topicC+`"}`, []string{"notifications.agent.ses-copied"}, `{}`)
	mentionEvent := event("comment.created", alice, `{"id":"`+mention+`"}`, nil, `{}`)
	exec(`insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, 'session:ses-copied', 'steer', 'ses-copied')`, mention)
	exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
		values ($1, 'session:ses-copied', 1, 'steer', 'ses-copied', 'sent', $3), ($2, 'session:legion-daemon:SID', 1, 'steer', 'legion-daemon:SID', 'sent', $3)`, mention, topicC, at)
	exec(`insert into comment_fallback_copies (comment_id, destination, event_id, session_id, target)
		values ($1, 'notifications.agent.ses-copied', $2, null, 'session:ses-copied'), ($1, 'notifications.agent.SID.ses-copied', $2, 'ses-copied', null)`, mention, mentionEvent)
	exec(`insert into messages (id, issue_key, author, body, target, in_reply_to, created_at)
		values ($1, 'SID-1', $4::jsonb, 'Sent to the session.', 'session:ses-copied', null, $6),
		       ($2, 'SID-1', $5::jsonb, 'The session asks.', null, null, $6),
		       ($3, 'SID-1', $4::jsonb, 'A reply to the session.', null, $2, $6)`, toS, fromS, replyToS, alice, bySession, at)
	event("message.created", alice, `{"id":"`+toS+`"}`, nil, `{}`)
	event("message.created", bySession, `{"id":"`+fromS+`"}`, nil, `{}`)
	event("message.answered", alice, `{"id":"`+replyToS+`"}`, nil, `{}`)
	exec(`insert into message_deliveries (message_id, attempt, delivery, session_id, state, created_at) values ($1, 1, 'steer', 'ses-copied', 'sent', $3), ($2, 1, 'steer', 'ses-copied', 'sent', $3)`, toS, replyToS, at)
	event("issue.updated", throughS, `{}`, nil, `{}`)
	event("issue.updated", byDaemon, `{}`, []string{"notifications.agent.legion-daemon:SID", "notifications.agent.SID.legion-daemon:SID"}, `{}`)
	exec(`insert into comments (id, issue_key, author, body, created_at) values ($1, 'SID-1', $2::jsonb, 'The session comments.', $3)`, ofS, bySession, at)
	event("comment.created", bySession, `{"id":"`+ofS+`"}`, nil, `{}`)
	exec(`insert into issue_role_holders (issue_key, role, session) values ('SID-1', 'implementer', 'ses-copied'), ('SID-1', 'architect', 'legion-daemon:SID')`)
	exec(`insert into session_projects (session_id, project_key, first_at) values ('ses-copied', 'SID', $1), ('legion-daemon:SID', 'SID', $1)`, at)
	exec(`insert into near_copy_checks (project_key, actor_kind, actor_id, outcome, force, title, spec_sha256, issue_key, refuse_score, nudge_score)
		values ('SID', 'session', 'ses-copied', 'passed', false, 'Near copy', 'sha', 'SID-1', 0, 0)`)
	exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('session', 'ses-copied', 'session', 'project', 'live', $1, $2::jsonb, 0), ('page', 'session/ses-copied', 'page', 'project', 'live', $1, $2::jsonb, 0),
		       ('person', 'alice', 'person', 'project', 'live', $1, $2::jsonb, 0)
		on conflict (kind, id) do update set made_by = excluded.made_by`, at, bySession)
	exec(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('ask', $1, 'authored_by', 'session', 'ses-copied', $2, $3::jsonb, 0), ('page', 'session/ses-copied', 'part_of', 'session', 'ses-copied', $2, $3::jsonb, 0)`, askID, at, bySession)

	since := at.Add(-24 * time.Hour)
	answers := func(sid string) []string {
		t.Helper()
		items, err := sessionanswers.List(ctx, database.Pool, *model.ServerViewer, sid, since, false)
		if err != nil {
			t.Fatalf("list the answers of %s: %v", sid, err)
		}
		out := make([]string, 0, len(items))
		for _, item := range items {
			out = append(out, item.Kind+" "+item.ID+" "+item.Relation)
		}
		slices.Sort(out)
		return out
	}
	want := func(uid func(string) string) []string {
		out := []string{
			"answer " + uid(askID) + " answered_your_ask",
			"comment " + uid(topicC) + " commented_on_an_issue",
			"comment " + uid(mention) + " mentioned_you",
			"message " + uid(toS) + " sent_you_a_message",
			"message " + uid(replyToS) + " replied_to_your_message",
		}
		slices.Sort(out)
		return out
	}
	same := func(id string) string { return id }
	if got := answers(session); !slices.Equal(got, want(same)) {
		t.Fatalf("the source's answers of %s are\n%s\nwant\n%s", session, strings.Join(got, "\n"), strings.Join(want(same), "\n"))
	}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}

	// Dispatch keeps a write_id unique over all events (events_write_id).
	exec(`create unique index on events (lower(payload->>'write_id')) where payload->>'write_id' is not null`)
	var statusWrites int
	if err := database.Pool.QueryRow(ctx, `select count(*) from events where payload->>'write_id' is not null`).Scan(&statusWrites); err != nil || statusWrites != copyTestMultiple {
		t.Errorf("the copy holds %d events of the status write (%v), want %d", statusWrites, err, copyTestMultiple)
	}

	one := func(query string, args ...any) string {
		t.Helper()
		var out *string
		if err := database.Pool.QueryRow(ctx, query, args...).Scan(&out); err != nil {
			t.Fatalf("%s: %v", strings.TrimSpace(firstLine(query)), err)
		}
		if out == nil {
			return "<null>"
		}
		return *out
	}
	for _, c := range []struct{ name, query, want string }{
		{"the session's events", `select count(*)::text from events where actor->>'kind' = 'session' and actor->>'id' = 'ses-copied'`, "5"},
		{"the events published to the session's topic", `select count(*)::text from events where published_destinations @> array['notifications.agent.ses-copied']`, "3"},
		{"the events refused at the session's topic", `select count(*)::text from events where refused_destinations ? 'notifications.agent.SID.ses-copied'`, "1"},
		{"the asks of the session", `select count(*)::text from asks where author->>'id' = 'ses-copied'`, "1"},
		{"the comments of the session", `select count(*)::text from comments where author->>'id' = 'ses-copied'`, "1"},
		{"the comment deliveries to the session's target", `select count(*)::text from comment_deliveries where target = 'session:ses-copied'`, "1"},
		{"the messages sent to the session's target", `select count(*)::text from messages where target = 'session:ses-copied'`, "1"},
		{"the daemon's session_projects rows", `select count(*)::text from session_projects where session_id = 'legion-daemon:SID'`, "1"},
		{"the shared person node's maker", `select made_by->>'id' from graph_nodes where kind = 'person' and id = 'alice'`, session},
	} {
		if got := one(c.query); got != c.want {
			t.Errorf("on the copy, %s: %s, want %s", c.name, got, c.want)
		}
	}
	for r := range copyTestMultiple {
		issue, sid, uid := "SID-1", session, same
		if r > 0 {
			issue, sid = replicaKey(t, "SID-1", 1, r), fmt.Sprintf("%s-r%d", session, r)
			uid = func(id string) string { return replicaUUID(t, ctx, database.Pool, id, r) }
		}
		for _, c := range []struct {
			name, query string
			args        []any
			want        string
		}{
			{"the session's events", `select count(*)::text from events where issue_key = $1 and actor->>'kind' = 'session' and actor->>'id' = $2`, []any{issue, sid}, "5"},
			{"the events published to the session's topic", `select count(*)::text from events where issue_key = $1 and published_destinations @> array[$2::text]`, []any{issue, "notifications.agent." + sid}, "3"},
			{"the events refused at the session's topic", `select count(*)::text from events where issue_key = $1 and refused_destinations ? $2`, []any{issue, "notifications.agent.SID." + sid}, "1"},
			{"the self-acting actor's id and act", `select (actor->>'id') || ' ' || (actor->'act'->>'session') from events where issue_key = $1 and seq = 1001`, []any{issue}, sid + " " + sid},
			{"the daemon-delegated actor's id and act", `select (actor->>'id') || ' ' || (actor->'act'->>'session') from events where issue_key = $1 and seq = 1002`, []any{issue}, sid + " " + daemon},
			{"the person's actor acting through the session", `select (actor->>'id') || ' ' || (actor->'act'->>'session') from events where issue_key = $1 and seq = 1010`, []any{issue}, "alice " + sid},
			{"the daemon's event", `select (actor->>'id') || ' ' || array_to_string(published_destinations[2:], ' ') from events where issue_key = $1 and seq = 1011`, []any{issue},
				daemon + " notifications.agent." + daemon + " notifications.agent.SID." + daemon},
			{"issue_sessions", `select string_agg(session_id, ' ' order by session_id collate "C") from issue_sessions where issue_key = $1`, []any{issue}, daemon + " " + sid},
			{"the ask's author", `select author->>'id' from asks where id = $1`, []any{uid(askID)}, sid},
			{"the act of the ask's answer, which the copy keeps", `select answer->'act'->>'session' from asks where id = $1`, []any{uid(askID)}, session},
			{"the message to the session", `select target from messages where id = $1`, []any{uid(toS)}, "session:" + sid},
			{"the session's message", `select author->>'id' from messages where id = $1`, []any{uid(fromS)}, sid},
			{"the session's comment", `select author->>'id' from comments where id = $1`, []any{uid(ofS)}, sid},
			{"the comment deliveries", `select string_agg(target || ' ' || session_id, ', ' order by target collate "C") from comment_deliveries where comment_id in ($1, $2)`, []any{uid(topicC), uid(mention)},
				"session:" + daemon + " " + daemon + ", session:" + sid + " " + sid},
			{"the mention", `select target || ' ' || resolved_session_id from comment_mentions where comment_id = $1`, []any{uid(mention)}, "session:" + sid + " " + sid},
			{"the fallback copies", `select string_agg(destination || ' ' || coalesce(target, '-') || ' ' || coalesce(session_id, '-'), ', ' order by destination collate "C") from comment_fallback_copies where comment_id = $1`,
				[]any{uid(mention)}, "notifications.agent.SID." + sid + " - " + sid + ", notifications.agent." + sid + " session:" + sid + " -"},
			{"the role holders", `select string_agg(role || ' ' || session, ', ' order by role) from issue_role_holders where issue_key = $1`, []any{issue}, "architect " + daemon + ", implementer " + sid},
			{"the near copy check's actor, which the copy keeps", `select string_agg(actor_id, ' ') from near_copy_checks where issue_key = $1 and actor_kind = 'session'`, []any{issue}, session},
			{"the session's session_projects rows", `select count(*)::text from session_projects where session_id = $1`, []any{sid}, "1"},
			{"the session's graph node and page", `select count(*)::text from graph_nodes where (kind, id) in (('session', $1), ('page', 'session/' || $1))`, []any{sid}, "2"},
			{"the graph tuples naming the session", `select string_agg(from_kind || ' ' || from_id || ' ' || kind || ' ' || (who->>'id'), ', ' order by from_kind) from graph_tuples where to_kind = 'session' and to_id = $1`,
				[]any{sid}, "ask " + uid(askID) + " authored_by " + sid + ", page session/" + sid + " part_of " + sid},
		} {
			if got := one(c.query, c.args...); got != c.want {
				t.Errorf("replica %d, %s: %s, want %s", r, c.name, got, c.want)
			}
		}
		if got := answers(sid); !slices.Equal(got, want(uid)) {
			t.Errorf("replica %d: the answers of %s are\n%s\nwant\n%s", r, sid, strings.Join(got, "\n"), strings.Join(want(uid), "\n"))
		}
	}
}

// TestCopyKeepsNextNumberPastEveryIssue copies a project of three issues at m = 3 and finds its
// next_number past the nine issues, and a new issue in it numbered 10.
func TestCopyKeepsNextNumberPastEveryIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "NXT", 3)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: copyTestMultiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	var next, most, count int
	if err := database.Pool.QueryRow(ctx, `select p.next_number, max(i.number), count(*) from projects p join issues i on i.project_key = p.key where p.key = 'NXT' group by p.next_number`).Scan(&next, &most, &count); err != nil {
		t.Fatal(err)
	}
	if count != 9 || most != 9 || next != 10 {
		t.Fatalf("NXT after the copy: %d issues, largest number %d, next_number %d; want 9, 9, 10", count, most, next)
	}
	handler := newCopyTestServer(t, database)
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(copyTestPost(t, handler, "/api/v1/issues", `{"project":"NXT","title":"After the copy"}`), &created); err != nil {
		t.Fatal(err)
	}
	if created.Key != "NXT-10" {
		t.Fatalf("new issue after the copy = %s, want NXT-10", created.Key)
	}
}

// TestTheCopyKeepsRoleHolderRevisionsAndNoLegionFence copies a public and a private issue whose sets
// of role holders stand at a revision, and a fence of each project. The server refuses a daemon's
// write that names no epoch once its project has a fence, and the load's daemon writes name none, so
// the copy holds no fence. Each replica stands at the revision of its source.
func TestTheCopyKeepsRoleHolderRevisionsAndNoLegionFence(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "HOLD", 1)
	writeSmallCopySource(t, database, "QUOKKA", 1)
	for _, statement := range []string{
		`update projects set visibility = 'private' where key = 'QUOKKA'`,
		`insert into issue_role_holders (issue_key, role, session) values ('HOLD-1', 'implementer', 'ses-hold'), ('QUOKKA-1', 'implementer', 'ses-quokka')`,
		`update issue_role_holder_revisions set revision = 7`,
		`insert into legion_fences (project_key, epoch, raised_by) values ('HOLD', 3, 'legion-daemon:HOLD'), ('QUOKKA', 3, 'legion-daemon:QUOKKA')`,
		`insert into server_process_fence_protocols (instance, fence_protocol) values (gen_random_uuid(), 1)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	record, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: copyTestMultiple, SkipMigrate: true, RecoveryPoint: time.Now().UTC()})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if len(record.PrivateProjects) != 1 {
		t.Fatalf("the copy names the private projects %v, want one", record.PrivateProjects)
	}
	for _, project := range []string{"HOLD", record.PrivateProjects[0]} {
		var issues, revisions int
		var least int64
		if err := database.Pool.QueryRow(ctx, `select count(*), count(distinct revision), coalesce(min(revision), 0)
			from issue_role_holder_revisions where issue_key like $1 || '-%'`, project).Scan(&issues, &revisions, &least); err != nil {
			t.Fatal(err)
		}
		if issues != copyTestMultiple || revisions != 1 || least < 7 || project == "HOLD" && least != 7 {
			t.Errorf("%s: %d issues hold a revision of their role holders, %d different ones from %d, want %d issues at their source's", project, issues, revisions, least, copyTestMultiple)
		}
	}
	for _, table := range []string{"legion_fences", "server_process_fence_protocols"} {
		if rows := countTable(t, ctx, database.Pool, table); rows != 0 {
			t.Errorf("the copy holds %d rows of %s, want none", rows, table)
		}
	}
}

// TestAFlattenedCopyFailsTheSizeCheck holds a clone's distributions and finds that a copy holding
// m times each with the same quantiles passes the size check, and that a copy whose counts are
// right and whose sizes are even (every issue the mean) fails it.
func TestAFlattenedCopyFailsTheSizeCheck(t *testing.T) {
	t.Parallel()
	clone := copySizeDistributions{
		IssueBytes:          copyDistribution{Count: 1000, P50: 2400, P90: 9100, P95: 15000, P99: 61000, Max: 240000},
		VersionsPerDocument: copyDistribution{Count: 2000, P50: 3, P90: 9, P95: 14, P99: 30, Max: 88},
		BacklinksPerIssue:   copyDistribution{Count: 1000, P50: 1, P90: 6, P95: 9, P99: 25, Max: 140},
		AgeBands:            []copyAgeBand{{BelowDays: 7, Count: 120}, {BelowDays: 30, Count: 380}, {BelowDays: 0, Count: 500}},
	}
	times := func(d copyDistribution, m int64) copyDistribution { d.Count *= m; return d }
	good := copySizeDistributions{
		IssueBytes:          times(clone.IssueBytes, 3),
		VersionsPerDocument: times(clone.VersionsPerDocument, 3),
		BacklinksPerIssue:   times(clone.BacklinksPerIssue, 3),
		AgeBands:            []copyAgeBand{{BelowDays: 7, Count: 360}, {BelowDays: 30, Count: 1140}, {BelowDays: 0, Count: 1500}},
	}
	rec := &copyRecord{Multiple: 3, Census: copyCensus{Sizes: copySizes{Clone: clone, Copy: good}}}
	if err := checkCopySizes(rec); err != nil {
		t.Fatalf("a copy with the clone's sizes fails the check: %v", err)
	}
	flat := good
	flat.IssueBytes.P50, flat.IssueBytes.P90, flat.IssueBytes.P95, flat.IssueBytes.P99, flat.IssueBytes.Max = 6100, 6100, 6100, 6100, 6100
	rec.Census.Sizes.Copy = flat
	if err := checkCopySizes(rec); err == nil || !strings.Contains(err.Error(), "issue_bytes") {
		t.Fatalf("a flattened copy passes the size check: %v", err)
	}
}

// TestCopyMultipliesEachKindByTheMultiple copies the fixture at m = 3 and finds each kind of R1
// three times in the copy, both as copy.json counts it and by its table's own count, and each
// project's issues in each status three times. A Legion daemon's session rows stand once, since
// every replica of a project's issue names the project's daemon as its source does.
func TestCopyMultipliesEachKindByTheMultiple(t *testing.T) {
	t.Parallel()
	database, facts := openCopiedFixture(t)
	ctx := context.Background()
	recorded := map[string]copyKindCount{}
	for _, k := range facts.Record.Kinds {
		recorded[k.Kind] = k
	}
	for _, kind := range copyTestKinds {
		before := facts.Kinds[kind]
		if before == 0 {
			t.Fatalf("fixture holds no %s", kind)
		}
		after := countTable(t, ctx, database.Pool, kind)
		daemon := facts.DaemonSessions[kind]
		if want := copyTestMultiple*(before-daemon) + daemon; after != want {
			t.Errorf("%s: copy holds %d, want %d x (%d - %d of a daemon) + %d = %d", kind, after, copyTestMultiple, before, daemon, daemon, want)
		}
		if got := recorded[kind]; got.Clone != before || got.Copy != after {
			t.Errorf("copy.json %s = clone %d copy %d, want clone %d copy %d", kind, got.Clone, got.Copy, before, after)
		}
	}
	for _, s := range facts.Record.Census.IssuesByProjectStatus {
		if s.Copy != copyTestMultiple*s.Clone {
			t.Errorf("issues of %s in %s: copy %d, want %d", s.Project, s.Status, s.Copy, copyTestMultiple*s.Clone)
		}
	}
	if facts.Record.Multiple != copyTestMultiple || facts.Record.KeyRule != copyKeyRule || facts.Record.IDRule != copyIDRule {
		t.Errorf("copy.json multiple %d key rule %q id rule %q", facts.Record.Multiple, facts.Record.KeyRule, facts.Record.IDRule)
	}
}

// TestEachReplicaKeepsItsSourcesSizesAndBacklinks finds, for every clone issue and each of its
// replicas, the same versions per document, the same backlinks, the same age and bytes within 10%
// (a reference the copy rewrites names a longer key), and the copy's size distributions the
// clone's times m.
func TestEachReplicaKeepsItsSourcesSizesAndBacklinks(t *testing.T) {
	t.Parallel()
	database, facts := openCopiedFixture(t)
	ctx := context.Background()
	after, err := readCopyIssueFacts(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	shift := time.Duration(facts.Record.TimeShiftSeconds * float64(time.Second))
	failures := 0
	for key, src := range facts.Issues {
		for r := range copyTestMultiple {
			rk := replicaKey(t, key, facts.NP[src.Project], r)
			got, ok := after[rk]
			switch {
			case !ok:
				t.Errorf("replica %d of %s (%s) is not in the copy", r, key, rk)
			case got.Backlinks != src.Backlinks:
				t.Errorf("%s holds %d backlinks, its source %s %d", rk, got.Backlinks, key, src.Backlinks)
			case got.Versions != src.Versions:
				t.Errorf("%s documents' versions %q, its source %s %q", rk, got.Versions, key, src.Versions)
			case got.Bytes*10 > src.Bytes*11 || got.Bytes*10 < src.Bytes*9:
				t.Errorf("%s holds %d bytes, its source %s %d", rk, got.Bytes, key, src.Bytes)
			case got.CreatedAt.Sub(src.CreatedAt.Add(shift)).Abs() > time.Millisecond:
				t.Errorf("%s was made at %s, its source %s at %s shifted by %s", rk, got.CreatedAt, key, src.CreatedAt, shift)
			default:
				continue
			}
			if failures++; failures > 20 {
				t.FailNow()
			}
		}
	}
	if err := checkCopySizes(facts.Record); err != nil {
		t.Errorf("the copy fails its size check: %v", err)
	}
}

// TestACrossProjectLinkStaysInItsReplica follows a comment of one project's issue that names an
// issue of another project: each replica of the comment names the target's replica of the same
// replica, in its reference rows and in its text, and never the clone's target.
func TestACrossProjectLinkStaysInItsReplica(t *testing.T) {
	t.Parallel()
	database, facts := openCopiedFixture(t)
	ctx := context.Background()
	link := facts.CrossLink
	for r := 1; r < copyTestMultiple; r++ {
		comment := replicaUUID(t, ctx, database.Pool, link.Comment, r)
		target := replicaKey(t, link.Target, facts.NP[projectOf(link.Target)], r)
		issue := replicaKey(t, link.Issue, facts.NP[projectOf(link.Issue)], r)
		var issueKey, body string
		if err := database.Pool.QueryRow(ctx, `select issue_key, body from comments where id = $1::uuid`, comment).Scan(&issueKey, &body); err != nil {
			t.Fatalf("replica %d of comment %s (%s): %v", r, link.Comment, comment, err)
		}
		if issueKey != issue {
			t.Errorf("replica %d of comment %s is on %s, want %s", r, link.Comment, issueKey, issue)
		}
		var toReplica, toClone int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) filter (where to_id = $2), count(*) filter (where to_id = $3)
			from refs where from_kind = 'comment' and from_id = $1 and to_kind = 'issue'`, comment, target, link.Target).Scan(&toReplica, &toClone); err != nil {
			t.Fatal(err)
		}
		if toReplica != 1 || toClone != 0 {
			t.Errorf("replica %d of comment %s: %d references to %s and %d to the clone's %s; want 1 and 0", r, link.Comment, toReplica, target, toClone, link.Target)
		}
		if link.BodyNamesTarget && (!strings.Contains(body, target) || strings.Contains(body+" ", link.Target+" ")) {
			t.Errorf("replica %d of comment %s: text %q does not name %s in place of %s", r, link.Comment, body, target, link.Target)
		}
	}
}

// TestNoKeyOrIdIsInTheCopyTwice finds every issue key, document reference key, stored session,
// event id and uuid id of the copy once, and every issue number inside its project's m*N_P.
func TestNoKeyOrIdIsInTheCopyTwice(t *testing.T) {
	t.Parallel()
	database, facts := openCopiedFixture(t)
	ctx := context.Background()
	for _, q := range []struct{ name, sql string }{
		{"issue keys", `select count(*) - count(distinct key) from issues`},
		{"issue numbers", `select count(*) - count(distinct (project_key, number)) from issues`},
		{"document reference keys", `select count(*) - count(distinct ref_key) from artifacts`},
		{"event ids", `select count(*) - count(distinct id) from events`},
		{"stored sessions", `select count(*) - count(distinct session_id) from session_titles`},
		{"uuid ids", `select count(*) - count(distinct id) from (
			select id from artifacts union all select id from artifact_versions union all select id from comments
			union all select id from asks union all select id from messages union all select id from check_results
			union all select id from handoffs) ids`},
	} {
		var twice int64
		if err := database.Pool.QueryRow(ctx, q.sql).Scan(&twice); err != nil {
			t.Fatalf("%s: %v", q.name, err)
		}
		if twice != 0 {
			t.Errorf("%s: %d held twice", q.name, twice)
		}
	}
	for project, np := range facts.NP {
		var most int
		if err := database.Pool.QueryRow(ctx, `select coalesce(max(number), 0) from issues where project_key = $1`, project).Scan(&most); err != nil {
			t.Fatal(err)
		}
		if most > copyTestMultiple*np {
			t.Errorf("%s holds issue number %d past %d x %d", project, most, copyTestMultiple, np)
		}
	}
}

// TestTheCensusCountsEventsByTypeAtTheDumpAndTheCopy copies a small source holding four
// check.state_changed events beside the events its writes made, at multiple 3: the census holds
// each type's count and the total at the dump and, three times each, at the copy's multiple, and
// the report's check.state_changed line names its count and share at both. A census with no such
// count leaves the line unmeasured.
func TestTheCensusCountsEventsByTypeAtTheDumpAndTheCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "EVT", 2)
	for i, key := range []string{"EVT-1", "EVT-1", "EVT-1", "EVT-2"} {
		if _, err := database.Pool.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, $2, 'check.state_changed', '{"kind":"user","id":"alice"}'::jsonb, '{}'::jsonb, false, now())
		`, key, 900+i); err != nil {
			t.Fatalf("insert a check.state_changed event: %v", err)
		}
	}
	source := map[string]int64{}
	rows, err := database.Pool.Query(ctx, `select type, count(*)::bigint from events group by type`)
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for rows.Next() {
		var typ string
		var n int64
		if err := rows.Scan(&typ, &n); err != nil {
			t.Fatal(err)
		}
		source[typ], total = n, total+n
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 3, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), OutDir: out,
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	got := rec.Census.EventTypes
	if got.Clone.ByType["check.state_changed"] != 4 || got.Copy.ByType["check.state_changed"] != 12 {
		t.Errorf("the census counts %d check.state_changed events at the dump and %d at the copy, want 4 and 12",
			got.Clone.ByType["check.state_changed"], got.Copy.ByType["check.state_changed"])
	}
	if got.Clone.Total != total || got.Copy.Total != 3*total || len(got.Clone.ByType) != len(source) || len(got.Copy.ByType) != len(source) {
		t.Errorf("the census's totals are %d and %d over %d and %d types, want %d and %d over the source's %d", got.Clone.Total, got.Copy.Total,
			len(got.Clone.ByType), len(got.Copy.ByType), total, 3*total, len(source))
	}
	for typ, n := range source {
		if got.Clone.ByType[typ] != n || got.Copy.ByType[typ] != 3*n {
			t.Errorf("the census counts %d %s events at the dump and %d at the copy, want %d and %d", got.Clone.ByType[typ], typ, got.Copy.ByType[typ], n, 3*n)
		}
	}
	facts, err := readStepCopyFacts(out)
	if err != nil {
		t.Fatal(err)
	}
	m := checkStateChangedMeasure(facts)
	share := 12 / float64(3*total)
	if m.Gated || m.State != measurePass || m.Value == nil || *m.Value != share || m.Unit != unitRatio {
		t.Errorf("the check.state_changed line is %+v, want a reported pass of the copy's share %g", m, share)
	}
	for _, want := range []string{"check.state_changed", "4 of the dump's", "12 of the copy's", "multiple 3"} {
		if !strings.Contains(m.Reason, want) {
			t.Errorf("the line's reason %q does not say %q", m.Reason, want)
		}
	}
	facts.EventTypes = nil
	if m := checkStateChangedMeasure(facts); m.State != measureUnmeasured || m.Value != nil || m.Gated {
		t.Errorf("with no count of events by type the line is %+v, want reported and unmeasured", m)
	}
}

// TestTheCopyStepsHoldWhenEachStepEnded holds the multiply's progress to the time its work ended,
// not the start of its transaction, and keeps the census's time when its record is saved again.
func TestTheCopyStepsHoldWhenEachStepEnded(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	progress := copyProgress{pool: database.Pool, copyID: "steps"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := progress.mark(ctx, database.Pool, copyStepCensus, "", 0, &copyRecord{CopyID: "steps"}); err != nil {
		t.Fatal(err)
	}
	var census time.Time
	if err := database.Pool.QueryRow(ctx, `select done_at from public.loadtest_copy_progress where step = $1`, copyStepCensus).Scan(&census); err != nil {
		t.Fatal(err)
	}
	var began time.Time
	mp := &copyMultiplier{db: database, progress: progress}
	if _, err := mp.runStep(ctx, copyStepReplicate, "issues", 1, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select pg_sleep(0.3)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := progress.mark(ctx, database.Pool, copyStepCensus, "", 0, &copyRecord{CopyID: "steps", Multiple: 2}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := writeCopySteps(ctx, database.Pool, dir, "steps", log.New(io.Discard, "", 0)); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, copyStepsFile))
	if err != nil {
		t.Fatal(err)
	}
	var got copyStepsRecord
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Steps) != 2 || got.Steps[0].Step != copyStepCensus || got.Steps[1].Step != copyStepReplicate || got.Steps[1].Table != "issues" || got.Steps[1].Replica != 1 {
		t.Fatalf("copy-steps.json holds not the census then replica 1's issues, in the order they ended: %s", raw)
	}
	if !got.Steps[0].DoneAt.Equal(census) {
		t.Errorf("saving the census record again moved its time from %s to %s", census, got.Steps[0].DoneAt)
	}
	if ran := got.Steps[1].DoneAt.Sub(began); ran < 300*time.Millisecond {
		t.Errorf("the replicate step's row says it ended %s after its transaction began, before its 0.3 s of work ended", ran)
	}
}
