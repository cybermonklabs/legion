//go:build testhooks

package issues_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/checkins"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

const silenceHistoryAnswered = 2000

const silentSinceAntiJoinSQL = `(select min((r.payload->>'recorded_at')::timestamptz)
	from public.events r
	where r.type = 'check_in.reminded' and r.payload->>'check_in_id' = ci.id::text
	  and r.payload->>'session_id' = ci.session_id and (r.payload->>'inserted_at')::timestamptz >= ci.session_since
	  and not exists (
		select from public.comments c
		where (c.id = ci.thread_id or c.reply_to = ci.thread_id)
		  and c.author->>'kind' = 'session' and c.author->>'id' = ci.session_id
		  and c.created_at > (r.payload->>'inserted_at')::timestamptz
	  ))`

// TestSilentSinceReadsALongHistoryOnce seeds one check-in with 2000 reminders, each answered by a
// post of its session one minute later, then three more reminders: the session's last post comes
// at the same instant as the first of the three, and nothing of the session follows. A post at the
// instant of a reminder does not answer it, so the check-in is silent since the first of the three.
// The history also holds what must not move that answer: a person's post, another session's post
// and the session's post in another thread, each after every reminder, and a reminder to another
// session after the last post.
//
// GET /issues/{key}/check-in must answer that time, and SilentSinceSQL must agree with the first
// form. Its plan must handle rows in number linear in the history and read only the reminders after
// the session's last post. The first form fails the plan check: it holds each reminder against the
// posts, so its rows grow with the square of the history.
func TestSilentSinceReadsALongHistoryOnce(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here every two hours.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	elsewhere := f.thread(t, "Another thread of the issue.")
	ctx := t.Context()

	posted := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	recorded := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	reminders := silenceHistoryAnswered + 3
	insertedAt := func(n int) time.Time { return posted.Add(time.Duration(n) * 10 * time.Minute) }
	recordedAt := func(n int) time.Time { return recorded.Add(time.Duration(n) * 2 * time.Hour) }
	after := insertedAt(reminders + 1)

	apitest.SeedExec(t, f.Database, "the session's assignment before the history", `update check_ins set session_since = $2 where id = $1::uuid`, view.ID, posted)
	apitest.SeedExec(t, f.Database, "the reminders", `insert into events (type, actor, notify, seq, payload)
		select 'check_in.reminded', jsonb_build_object('kind', 'session', 'id', $2::text), false, 0,
			jsonb_build_object('check_in_id', $1::text, 'session_id', $2::text, 'issue', $6::text, 'thread_id', $7::text,
				'due_at', $3::timestamptz + n * interval '2 hours', 'recorded_at', $3::timestamptz + n * interval '2 hours',
				'inserted_at', to_char(($4::timestamptz + n * interval '10 minutes') at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
				'text', 'Report.')
		from generate_series(0, $5::int - 1) n`, view.ID, apitest.AnswersSession, recorded, posted, reminders, f.Issue, thread)
	apitest.SeedExec(t, f.Database, "the session's answers", `insert into comments (issue_key, author, body, reply_to, created_at)
		select $1, jsonb_build_object('kind', 'session', 'id', $2::text), 'Answer ' || n, $3::uuid,
			$4::timestamptz + n * interval '10 minutes' + interval '1 minute'
		from generate_series(0, $5::int - 1) n`, f.Issue, apitest.AnswersSession, thread, posted, silenceHistoryAnswered)
	apitest.SeedExec(t, f.Database, "the session's post at the instant of a reminder", `insert into comments (issue_key, author, body, reply_to, created_at)
		values ($1, jsonb_build_object('kind', 'session', 'id', $2::text), 'Answer at the instant.', $3::uuid, $4)`,
		f.Issue, apitest.AnswersSession, thread, insertedAt(silenceHistoryAnswered))
	apitest.SeedExec(t, f.Database, "the posts that answer nothing", `insert into comments (issue_key, author, body, reply_to, created_at) values
		($1, '{"kind":"user","id":"alice"}', 'A person posts.', $2::uuid, $5),
		($1, jsonb_build_object('kind', 'session', 'id', $3::text), 'Another session posts.', $2::uuid, $5),
		($1, jsonb_build_object('kind', 'session', 'id', $4::text), 'The session posts elsewhere.', $6::uuid, $5)`,
		f.Issue, thread, apitest.AnswersOther, apitest.AnswersSession, after, elsewhere)
	apitest.SeedExec(t, f.Database, "a reminder to another session", `insert into events (type, actor, notify, seq, payload)
		values ('check_in.reminded', jsonb_build_object('kind', 'session', 'id', $2::text), false, 0,
			jsonb_build_object('check_in_id', $1::text, 'session_id', $2::text, 'issue', $5::text, 'thread_id', $6::text,
				'due_at', $3::timestamptz, 'recorded_at', $3::timestamptz,
				'inserted_at', to_char($4::timestamptz at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'), 'text', 'Report.'))`,
		view.ID, apitest.AnswersOther, recorded.Add(-time.Hour), insertedAt(silenceHistoryAnswered+1), f.Issue, thread)
	apitest.SeedExec(t, f.Database, "the planner's statistics", `analyze events, comments`)

	want := recordedAt(silenceHistoryAnswered)
	if got := f.issueCheckIn(t, f.Issue, thread); got.Mark.Kind != model.CheckInMarkSilent || got.Mark.Since == nil || !got.Mark.Since.Equal(want) {
		t.Fatalf("the check-in reads %+v, want silent since %s, the reminder at the instant of the last post", got.Mark, want)
	}
	var current, first *time.Time
	if err := f.Database.Pool.QueryRow(ctx, `select `+checkins.SilentSinceSQL+`, `+silentSinceAntiJoinSQL+` from check_ins ci where ci.id = $1`,
		view.ID).Scan(&current, &first); err != nil {
		t.Fatalf("read both forms: %v", err)
	}
	if current == nil || first == nil || !current.Equal(*first) || !current.Equal(want) {
		t.Fatalf("SilentSinceSQL answers %v and the first form %v, want both %s", current, first, want)
	}

	rows := reminders + 1 + silenceHistoryAnswered + 1 + 3
	check := func(plan json.RawMessage) func(testing.TB) {
		return func(t testing.TB) {
			t.Helper()
			nodes := explaintest.Nodes(t, plan)
			if handled := explaintest.RowsHandled(nodes); handled > float64(3*rows) {
				t.Errorf("the read handles %.0f rows of a history of %d, more than 3 a row:\n%s", handled, rows, explaintest.Outline(t, plan))
			}
			for _, read := range explaintest.ScanReads(t, plan) {
				if read.Relation == "events" && read.RowsRead > 3 {
					t.Errorf("%s, more than the 3 reminders after the session's last post:\n%s", read, explaintest.Outline(t, plan))
				}
			}
		}
	}
	plan, _ := explaintest.AnalyzedPlan(t, ctx, f.Database.Pool, `select `+checkins.SilentSinceSQL+` from check_ins ci where ci.id = $1`, view.ID)
	explaintest.LogPlan(t, "SilentSinceSQL", plan)
	check(plan)(t)

	control, _ := explaintest.AnalyzedPlan(t, ctx, f.Database.Pool, `select `+silentSinceAntiJoinSQL+` from check_ins ci where ci.id = $1`, view.ID)
	explaintest.RequireControlFails(t, "the first form", "which holds each reminder against the posts", "a read that grows with the square of the history", control, check(control))
}

func TestSilentSinceSkipsOlderEventsWhileItsIndexIsOwed(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	apitest.SeedExec(t, f.Database, "older events of other types", `
		with written as (
			insert into events (type, actor, notify, seq, payload)
			select 'priority.updated', '{"kind":"system","id":"dispatch"}', false, 0, '{}'
			from generate_series(1, $1::int)
			returning id
		)
		insert into event_delivery_state (id, published_at) select id, now() from written`, silenceHistoryAnswered)
	apitest.SeedExec(t, f.Database, "the reminder index is owed", `drop index if exists events_check_in_reminded`)
	thread := f.thread(t, "Report here every two hours.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	f.clock.Advance(2 * time.Hour)
	reminder := f.recorded(t, "a reminder while the index is owed", f.Issue, view.ID, apitest.AnswersSession).Reminder
	if got := f.readIssue(t, f.Issue, "alice").CheckIn; got == nil || got.Mark.Kind != model.CheckInMarkSilent ||
		got.Mark.Since == nil || !got.Mark.Since.Equal(reminder.RecordedAt) {
		t.Fatalf("issue check-in reads %+v, want silent since %s", got, reminder.RecordedAt)
	}
	if reminders := f.readReminders(t, f.Issue, "alice"); len(reminders) != 1 || reminders[0].ID != reminder.ID {
		t.Fatalf("the issue's history reads %+v, want only reminder %s", reminders, reminder.ID)
	}
	check := func(plan json.RawMessage) func(testing.TB) {
		return func(t testing.TB) {
			t.Helper()
			for _, scan := range explaintest.ScanReads(t, plan) {
				if scan.Relation == "events" && scan.RowsRead <= 10 {
					return
				}
			}
			t.Errorf("the event scan must skip the history before the check-in existed:\n%s", explaintest.Outline(t, plan))
		}
	}
	ctx := t.Context()
	control, _ := explaintest.AnalyzedPlan(t, ctx, f.Database.Pool, `select `+silentSinceAntiJoinSQL+` from check_ins ci where ci.id = $1`, view.ID)
	explaintest.RequireControlFails(t, "the read with no event ID bound", "which reads the history before the check-in existed", "a scan of the earlier events", control, check(control))
	plan, _ := explaintest.AnalyzedPlan(t, ctx, f.Database.Pool, `select `+checkins.SilentSinceSQL+` from check_ins ci where ci.id = $1`, view.ID)
	check(plan)(t)
}
