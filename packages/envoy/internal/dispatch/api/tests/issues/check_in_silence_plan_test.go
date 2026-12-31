//go:build testhooks

package issues_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// silenceHistoryAnswered is how many of the seeded reminders the session answered, each with a
// post one minute after it.
const silenceHistoryAnswered = 2000

// silentSinceAntiJoinSQL is the first form of checkins.SilentSinceSQL: each reminder held against
// every post of the session in the thread. It states the rule the read must keep, and it is the
// control the plan check must fail.
const silentSinceAntiJoinSQL = `(select min(r.recorded_at)
	from public.check_in_reminders r
	where r.check_in_id = ci.id and r.session_id = ci.session_id and r.inserted_at >= ci.session_since
	  and not exists (
		select from public.comments c
		where (c.id = ci.thread_id or c.reply_to = ci.thread_id)
		  and c.author->>'kind' = 'session' and c.author->>'id' = ci.session_id
		  and c.created_at > r.inserted_at
	  ))`

// TestSilentSinceReadsALongHistoryOnce seeds one check-in with 2000 reminders, each answered by a
// post of its session one minute later, then three more reminders: the session's last post comes
// at the same instant as the first of the three, and nothing of the session follows. A post at the
// instant of a reminder does not answer it, so the check-in is silent since the first of the three.
// The history also holds what must not move that answer: a person's post, another session's post
// and the session's post in another thread, each after every reminder, and a reminder to another
// session after the last post.
//
// GET /issues/{key}/check-ins must answer that time, and SilentSinceSQL must agree with the first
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

	// inserted_at and created_at are times of the database's clock; recorded_at is a time of the
	// check-in clock, in another year, so a read that answers inserted_at fails.
	posted := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	recorded := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	reminders := silenceHistoryAnswered + 3
	insertedAt := func(n int) time.Time { return posted.Add(time.Duration(n) * 10 * time.Minute) }
	recordedAt := func(n int) time.Time { return recorded.Add(time.Duration(n) * 2 * time.Hour) }
	after := insertedAt(reminders + 1)

	apitest.SeedExec(t, f.Database, "the session's assignment before the history", `update check_ins set session_since = $2 where id = $1::uuid`, view.ID, posted)
	apitest.SeedExec(t, f.Database, "the reminders", `insert into check_in_reminders (check_in_id, session_id, due_at, recorded_at, inserted_at, text, event_id)
		select $1::uuid, $2, $3::timestamptz + n * interval '2 hours', $3::timestamptz + n * interval '2 hours',
			$4::timestamptz + n * interval '10 minutes', 'Report.', 0
		from generate_series(0, $5::int - 1) n`, view.ID, apitest.AnswersSession, recorded, posted, reminders)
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
	apitest.SeedExec(t, f.Database, "a reminder to another session", `insert into check_in_reminders (check_in_id, session_id, due_at, recorded_at, inserted_at, text, event_id)
		values ($1::uuid, $2, $3, $3, $4, 'Report.', 0)`, view.ID, apitest.AnswersOther, recorded.Add(-time.Hour), insertedAt(silenceHistoryAnswered+1))
	apitest.SeedExec(t, f.Database, "the planner's statistics", `analyze check_in_reminders, comments`)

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
				if read.Relation == "check_in_reminders" && read.RowsRead > 3 {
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
