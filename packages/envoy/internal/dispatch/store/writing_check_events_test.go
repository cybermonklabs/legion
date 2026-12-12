package store

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func agentComment(outcome string) WritingCheckEvent {
	return WritingCheckEvent{Route: "/api/v1/issues/{key}/comments", Method: "POST", ActorKind: "session", ActorID: "fixture-session", Reader: "alice", Outcome: outcome}
}

// Compatibility-retained rows and emitted metrics are different inventories.
func TestTheWritingCheckSweepKeepsEachRowTheCountsReadForItsRetention(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	ctx := t.Context()
	var definition string
	if err := db.Pool.QueryRow(ctx, `select pg_get_constraintdef(oid) from pg_constraint where conname='writing_check_events_outcome_check'`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	var outcomes []string
	for _, m := range regexp.MustCompile(`'([a-z_]+)'::text`).FindAllStringSubmatch(definition, -1) {
		outcomes = append(outcomes, m[1])
	}
	if !slices.Contains(outcomes, "clean") || !slices.Contains(outcomes, "rewrite_requested") {
		t.Fatalf("outcomes = %v", outcomes)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	aged, past, fresh := now.Add(-WritingCheckRetention-48*time.Hour), now.Add(-WritingCheckCountedRetention-48*time.Hour), now.Add(-time.Hour)
	const withRules = "reviewed_after_with_rules"
	for _, at := range []time.Time{aged, past, fresh} {
		for _, outcome := range outcomes {
			e := agentComment(outcome)
			e.Project = outcome
			e.At = at
			if err := db.InsertWritingCheckEvent(ctx, e); err != nil {
				t.Fatal(err)
			}
		}
		e := agentComment("reviewed_after")
		e.Project = withRules
		e.Rules = []string{"noslop"}
		e.At = at
		if err := db.InsertWritingCheckEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	keptOutcomes := []string{"findings", "held", "passed", "posted_as_written", "posted_unreviewed", withRules, "rewrite_posted", "rewrite_requested"}
	slices.Sort(keptOutcomes)
	assertMetrics := func() {
		t.Helper()
		counts, err := db.CountWritingCheck(ctx, aged, aged, 200, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		want := []WritingCheckRow{{Day: aged.Format(time.DateOnly), Project: "rewrite_requested", Person: "alice", RewriteUses: 1}}
		if !slices.Equal(counts.Items, want) {
			t.Errorf("only Rewrite should emit a metric: %+v", counts.Items)
		}
	}
	assertMetrics()
	every := len(outcomes) + 1
	deleted, err := db.SweepWritingCheckEvents(ctx)
	if err != nil || deleted != int64(2*every-len(keptOutcomes)) {
		t.Fatalf("sweep = %d %v", deleted, err)
	}
	rows, err := db.Pool.Query(ctx, `select created_at,project from writing_check_events`)
	if err != nil {
		t.Fatal(err)
	}
	kept := map[time.Time][]string{}
	for rows.Next() {
		var at time.Time
		var project string
		if err := rows.Scan(&at, &project); err != nil {
			t.Fatal(err)
		}
		kept[at.UTC()] = append(kept[at.UTC()], project)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(kept[aged])
	if !slices.Equal(kept[aged], keptOutcomes) || len(kept[past]) != 0 || len(kept[fresh]) != every {
		t.Errorf("kept aged=%v past=%v fresh=%d", kept[aged], kept[past], len(kept[fresh]))
	}
	assertMetrics()
	counts, err := db.CountWritingCheck(ctx, aged, aged, 200, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Days[0].Outcomes["held"] != 1 || counts.Days[0].Outcomes["findings"] != 1 {
		t.Errorf("raw day outcomes dropped compatibility rows: %+v", counts.Days)
	}
}

func planOf(t *testing.T, tx pgx.Tx, statement string, args ...any) string {
	t.Helper()
	rows, err := tx.Query(t.Context(), `explain (costs off) `+statement, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		out.WriteString(line + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func genericPlanOf(t *testing.T, tx pgx.Tx, statement string) string {
	t.Helper()
	results, err := tx.Conn().PgConn().Exec(t.Context(), `explain (generic_plan,costs off) `+statement).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, result := range results {
		if result.Err != nil {
			t.Fatal(result.Err)
		}
		for _, row := range result.Rows {
			out.WriteString(string(row[0]) + "\n")
		}
	}
	return out.String()
}

func TestTheWritingCheckSweepAndCountsReadTheirRowsByIndex(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	ctx := t.Context()
	if _, err := db.Pool.Exec(ctx, `
		insert into writing_check_events(created_at,route,method,actor_kind,actor_id,outcome,rules)
		select now()-(91+g%270)*interval '1 day','/comments','POST','session','fixture',
			(array['findings','held','posted_as_written','reviewed_after'])[1+g%4],'{noslop}' from generate_series(1,4000) g;
		insert into writing_check_events(created_at,route,method,actor_kind,actor_id,outcome)
		select now()-(g%89)*interval '1 day','/comments','POST','session','fixture','clean' from generate_series(1,1000) g;
		insert into writing_check_events(created_at,route,method,actor_kind,actor_id,outcome)
		select now()-(91+g)*interval '1 day','/comments','POST','session','fixture','clean' from generate_series(1,20) g;
		insert into writing_check_events(created_at,route,method,actor_kind,actor_id,outcome)
		select now()-g*interval '1 day','/rewrites','POST','user','alice','rewrite_requested' from generate_series(1,1000) g;
		insert into word_questions(source,text_key,event_id,person,written_at,day,state,verdict,words)
		select 'event','fixture:'||g,g,'reader-'||g,now()-g*interval '1 day',(now()-g*interval '1 day')::date,'done','asks_word_meaning','{lane}' from generate_series(1,5000) g;
		insert into word_questions(source,text_key,event_id,written_at,day) values ('event','pending:1',6000,now(),current_date);
		analyze writing_check_events; analyze word_questions`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for what, plan := range map[string]string{
		"custom":  planOf(t, tx, sweepUncountedRows, fmt.Sprintf("%d seconds", int64(WritingCheckRetention/time.Second))),
		"generic": genericPlanOf(t, tx, sweepUncountedRows),
	} {
		if !strings.Contains(plan, "writing_check_events_uncounted_idx") {
			t.Errorf("%s uncounted delete misses its index:\n%s", what, plan)
		}
	}
	if plan := planOf(t, tx, sweepPastCountedRetention, fmt.Sprintf("%d seconds", int64(WritingCheckCountedRetention/time.Second))); !strings.Contains(plan, "writing_check_events_created_at_idx") {
		t.Errorf("age delete misses its index:\n%s", plan)
	}
	day := time.Now().UTC().AddDate(0, 0, -100).Truncate(24 * time.Hour)
	if plan := planOf(t, tx, countWritingCheckRows, day, day, day, day.AddDate(0, 0, 1)); !strings.Contains(plan, "word_questions_day") || !strings.Contains(plan, "writing_check_events_created_at_idx") {
		t.Errorf("day counts miss their indexes:\n%s", plan)
	}
	for _, q := range []struct {
		sql, index string
		args       []any
	}{
		{`select id from word_questions where state <> 'done' and next_attempt_at <= $1 order by next_attempt_at,id limit 100`, "word_questions_due", []any{time.Now()}},
		{`select words from word_questions where person=$1 and state='done' order by written_at desc`, "word_questions_person", []any{"reader-1"}},
	} {
		if plan := planOf(t, tx, q.sql, q.args...); !strings.Contains(plan, q.index) {
			t.Errorf("%s missing:\n%s", q.index, plan)
		}
	}
}

func TestAnswerCountsUseTheWritersCanonicalLogin(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	day := time.Now().UTC().Truncate(24 * time.Hour)
	logins := []string{
		"Alice@example.test", "alice@EXAMPLE.test", " \t\r\nAlice@example.test\v\f ",
		"k@example.test", "K@example.test", "i@example.test", "İ@example.test",
		"s@example.test", "ſ@example.test", "Ä@example.test", "ä@example.test",
		"\u200bAlice@example.test\u200b", "\ufeffAlice@example.test\ufeff",
	}
	for _, span := range unicode.White_Space.R16 {
		for r := rune(span.Lo); r <= rune(span.Hi); r += rune(span.Stride) {
			logins = append(logins, string(r)+"ALICE@example.test"+string(r))
		}
	}
	for _, span := range unicode.White_Space.R32 {
		for r := rune(span.Lo); r <= rune(span.Hi); r += rune(span.Stride) {
			logins = append(logins, string(r)+"ALICE@example.test"+string(r))
		}
	}
	want := map[string]int{}
	for index, login := range logins {
		want[model.CanonicalLogin(login)]++
		if _, err := db.Pool.Exec(t.Context(), `
			insert into events (seq, type, actor, payload, notify, created_at)
			values ($1, 'ask.answered', jsonb_build_object('kind', 'user', 'id', $2::text),
				jsonb_build_object('id', $3::text), false, $4)`,
			index+1, login, fmt.Sprintf("answer-login-%d", index), day.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := db.InsertWritingCheckEvent(t.Context(), WritingCheckEvent{
			Route: "/rewrites", Method: "POST", ActorKind: "user", ActorID: login,
			Reader: login, Outcome: WritingCheckRewriteRequested, At: day.Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}
	counts, err := db.CountWritingCheck(t.Context(), day, day, 200, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(counts.Items) != len(want) || counts.Total != len(want) {
		t.Fatalf("grouped %d items of total %d, want %d: %+v", len(counts.Items), counts.Total, len(want), counts.Items)
	}
	for _, row := range counts.Items {
		n, held := want[row.Person]
		if !held || row.AsksAnswered != n {
			t.Errorf("answer row %+v, want %d answers, known canonical person %t", row, n, held)
		}
		if row.RewriteUses != n {
			t.Errorf("rewrite row %+v, want %d uses", row, n)
		}
		delete(want, row.Person)
	}
	if len(want) != 0 {
		t.Errorf("missing canonical people: %v", want)
	}
}

func approvalCountAsk(t *testing.T, database *Store) string {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('REV', 'Reviews', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('REV-1', 'REV', 1, 'Review these documents', '{"kind":"session","id":"writer"}', 'U')`); err != nil {
		t.Fatal(err)
	}
	return insertReturningID(t, database, `
		insert into asks (issue_key, author, question, options, kind, approval)
		values ('REV-1', '{"kind":"session","id":"writer"}', 'Approve these documents?',
			'[{"label":"Approve"},{"label":"Request changes"}]', 'approval',
			'{"artifact_id":"7c1e8a52-3f4b-4d6e-9a0b-1c2d3e4f5a6b","name":"spec.md","version":2,"requested_version":2}')
		returning id::text`)
}

func TestCarriedApprovalsCountNoAnsweredAsk(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ask := approvalCountAsk(t, database)
	at := time.Now().UTC().Truncate(24 * time.Hour).Add(time.Hour)
	actor := map[string]any{"kind": "user", "id": "alice"}
	for _, kind := range []string{"ask.answered", "ask.resolved"} {
		insertLogEvent(t, database, kind, actor, map[string]any{
			"id": ask, "kind": "approval", "answer": "Carried forward from the approval of version 1.",
		}, at)
	}
	insertLogEvent(t, database, "artifact.approved", actor, map[string]any{
		"ask_id": ask, "carries_version": 1, "reason": "The same text.",
	}, at)
	counts, err := database.CountWritingCheck(t.Context(), at, at, 50, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(counts.Items) != 0 || counts.Total != 0 {
		t.Errorf("a carried approval counted as a person's answer: %+v", counts)
	}
}

func TestAPersonsReviewCountsItsApprovalAskOnce(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"artifact.approved", "artifact.changes_requested"} {
		t.Run(kind, func(t *testing.T) {
			database := openTestStore(t)
			ask := approvalCountAsk(t, database)
			at := time.Now().UTC().Truncate(24 * time.Hour).Add(time.Hour)
			if _, err := database.Pool.Exec(t.Context(), `
				insert into comments (issue_key, ask_id, author, body, created_at)
				values ('REV-1', $1, '{"kind":"user","id":"alice"}', 'Explain the retry limit.', $2),
					('REV-1', $1, '{"kind":"user","id":"alice"}', 'Then I can decide.', $2)`,
				ask, at.Add(-time.Minute)); err != nil {
				t.Fatal(err)
			}
			for _, document := range []string{"spec.md", "plan.md"} {
				if _, err := database.Pool.Exec(t.Context(), `
					insert into events (seq, type, issue_key, actor, payload, notify, created_at)
					values ((select coalesce(max(seq), 0) + 1 from events), $1, 'REV-1',
						'{"kind":"user","id":" Alice "}',
						jsonb_build_object('ask_id', $2::text, 'carries_version', null, 'name', $3::text), false, $4)`,
					kind, ask, document, at); err != nil {
					t.Fatal(err)
				}
			}
			counts, err := database.CountWritingCheck(t.Context(), at, at, 50, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			want := []WritingCheckRow{{
				Day: at.Format(time.DateOnly), Project: "REV", Person: "alice",
				AsksAnswered: 1, AsksRepliedBeforeAnswer: 1,
			}}
			if !slices.Equal(counts.Items, want) || counts.Total != 1 {
				t.Errorf("two documents reviewed for one ask = %+v, want %+v", counts, want)
			}
		})
	}
}

func TestOnlyAPersonsDirectReviewOfAnAskCountsAnAnswer(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ask := approvalCountAsk(t, database)
	at := time.Now().UTC().Truncate(24 * time.Hour).Add(time.Hour)
	for _, review := range []struct {
		actor   map[string]any
		payload map[string]any
	}{
		{map[string]any{"kind": "session", "id": "reviewer"}, map[string]any{"ask_id": ask}},
		{map[string]any{"kind": "user", "id": "alice", "act": map[string]any{"session": "reviewer"}}, map[string]any{"ask_id": ask}},
		{map[string]any{"kind": "user", "id": "alice"}, map[string]any{"ask_id": nil}},
		{map[string]any{"kind": "user", "id": "alice"}, map[string]any{"ask_id": ask, "carries_version": 1}},
	} {
		insertLogEvent(t, database, "artifact.approved", review.actor, review.payload, at)
	}
	counts, err := database.CountWritingCheck(t.Context(), at, at, 50, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(counts.Items) != 0 || counts.Total != 0 {
		t.Errorf("a review outside a person's direct answer counted: %+v", counts)
	}
}
