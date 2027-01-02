//go:build testhooks

package legion_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	olderSaveOfAText = `insert into workflow_launch_task_texts (issue_key, run_id, launch, text, plan_id, plan_version)
		values ($1, $2, $3, $4, $5, $6) returning bound_at`
	olderReadOfAText = `select text, bound_at, read_at from workflow_launch_task_texts
		where issue_key = $1 and run_id = $2 and launch = $3`
	olderFirstRead = `update workflow_launch_task_texts set read_at = coalesce(read_at, now())
		where issue_key = $1 and run_id = $2 and launch = $3 returning text, read_at`
	olderSessionList = `select l.issue_key, l.run_id::text, l.launch, l.binding_id::text, l.retired,
			exists (select from workflow_run_reports r
				where r.issue_key = l.issue_key and r.run_id = l.run_id and r.launch = l.launch and r.state <> 'returned'),
			t.bound_at, l.worker_key_thumbprint, coalesce(a.team_project, '')
		from workflow_run_launches l
		left join workflow_launch_task_texts t using (issue_key, run_id, launch)
		left join workflow_task_attempts a on a.issue_key = l.issue_key and a.id = l.run_id
		where l.session = $1 and l.session <> '' and l.kind = 'task'
		order by t.read_at nulls last, t.bound_at nulls last, l.issue_key, l.run_id, l.launch`
	olderLockOfAClaim = `select request_digest from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null
		for update`
	olderKeepOfARefusal = `insert into workflow_run_report_refusals
			(key_owner, request_key, request_digest, issue_key, run_id, launch, submitter_session, status, code, reason)
		select login, idempotency_key, request_digest, $4, $5, $6, $7, $8, $9, $10
		from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $11 and status is null`
	olderKeepOfAReceipt = `insert into workflow_run_report_acceptances
			(key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply)
		select login, idempotency_key, request_digest, $4, $5, $6
		from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $7 and status is null`
	olderReadOfAnAnswer = `select issue_key, run_id::text, launch, submitter_session, request_digest, status, code, reason, '', null::bytea
		from workflow_run_report_refusals where key_owner = $1 and request_key = $2
		union all
		select receipt.issue_key, receipt.run_id::text, receipt.launch, accepted.submitter_session,
		       accepted.request_digest, 0, '', '', receipt.id::text, accepted.original_reply
		from workflow_run_report_acceptances accepted
		join workflow_run_reports receipt on receipt.id = accepted.receipt_id
		where accepted.key_owner = $1 and accepted.request_key = $2`
	olderFirstReplyOfAReceipt = `select original_reply from workflow_run_report_acceptances
		where receipt_id = $1
		order by (convert_from(original_reply, 'UTF8')::jsonb->>'status' = 'accepted') desc nulls last
		limit 1`
	olderHoldOfAnAnswer = `select
		exists (select from workflow_run_report_refusals where key_owner = $1 and request_key = $2) or
		exists (select from workflow_run_report_acceptances where key_owner = $1 and request_key = $2)`
	digestKeepOfARefusal = `insert into workflow_run_report_refusals
			(key_owner, request_key, request_digest, issue_key, run_id, launch, submitter_session, status, code, reason, submission_digest)
		select login, idempotency_key, request_digest, $4, $5, $6, $7, $8, $9, $10, $12
		from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $11 and status is null`
	digestKeepOfAReceipt = `insert into workflow_run_report_acceptances
			(key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply, submission_digest)
		select login, idempotency_key, request_digest, $4, $5, $6, $8
		from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $7 and status is null`
	digestReadOfAnAnswer = `select code, receipt, submission_digest, pending
		from (
			select issue_key, run_id::text, launch, submitter_session, request_digest, status, code, reason,
				'' as receipt, null::bytea as reply, submission_digest, false as pending
			from workflow_run_report_refusals where key_owner = $1 and request_key = $2
			union all
			select receipt.issue_key, receipt.run_id::text, receipt.launch, accepted.submitter_session,
				accepted.request_digest, 0, '', '', receipt.id::text, accepted.original_reply, accepted.submission_digest, false
			from workflow_run_report_acceptances accepted
			join workflow_run_reports receipt on receipt.id = accepted.receipt_id
			where accepted.key_owner = $1 and accepted.request_key = $2
			union all
			select issue_key, run_id::text, launch, submitter_session, '', 0, '', '', '', null::bytea, submission_digest, true
			from workflow_run_report_notices where key_owner = $1 and request_key = $2 and pending
		) original order by pending limit 1`
)

func requireConstraint(t *testing.T, what string, err error, code, name string) {
	t.Helper()
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != code || refused.ConstraintName != name {
		t.Errorf("%s: got %v, want %s of the constraint %s", what, err, code, name)
	}
}

func inTx(t *testing.T, database *store.Store, do func(tx pgx.Tx) error) error {
	t.Helper()
	return pgx.BeginFunc(t.Context(), database.Pool, do)
}

type startText struct {
	Text    string
	BoundAt time.Time
	ReadAt  *time.Time
}

func (text startText) is(other startText) bool {
	return text.Text == other.Text && text.BoundAt.Equal(other.BoundAt) && (text.ReadAt == nil) == (other.ReadAt == nil) &&
		(text.ReadAt == nil || text.ReadAt.Equal(*other.ReadAt))
}

func requireStartText(t *testing.T, rig testserver.TaskTextRig, launch int64, want startText) {
	t.Helper()
	ctx := t.Context()
	var older, stored startText
	if err := rig.Database.Pool.QueryRow(ctx, olderReadOfAText, rig.Issue.Key, rig.Attempt, launch).Scan(&older.Text, &older.BoundAt, &older.ReadAt); err != nil {
		t.Fatalf("the older build reads the text of start %d: %v", launch, err)
	}
	if err := rig.Database.Pool.QueryRow(ctx, `select task_text, task_text_bound_at, task_text_read_at from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = $3`, rig.Issue.Key, rig.Attempt, launch).Scan(&stored.Text, &stored.BoundAt, &stored.ReadAt); err != nil {
		t.Fatalf("read the row of start %d: %v", launch, err)
	}
	saved, err := workflowstore.ReadTaskText(ctx, rig.Database.Pool, rig.Issue.Key, rig.Attempt, launch)
	if err != nil || saved.BoundAt == nil {
		t.Fatalf("this build reads the text of start %d as %+v: %v", launch, saved, err)
	}
	for what, got := range map[string]startText{
		"the older build reads": older, "the row of the start holds": stored,
		"this build reads": {Text: saved.Text, BoundAt: *saved.BoundAt, ReadAt: saved.ReadAt},
	} {
		if !got.is(want) {
			t.Errorf("%s %+v for start %d, want %+v", what, got, launch, want)
		}
	}
}

func TestAnOlderBuildAndThisOneShareEachTextAndAnswer(t *testing.T) {
	t.Parallel()
	for name, olderFirst := range map[string]bool{"the older build writes first": true, "this build writes first": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run("the texts of two starts", func(t *testing.T) { shareTheTextsOfTwoStarts(t, olderFirst) })
			t.Run("the starts of a session", func(t *testing.T) { shareTheStartsOfASession(t, olderFirst) })
			t.Run("the answers to reports", func(t *testing.T) { shareTheAnswersToReports(t, olderFirst) })
		})
	}
}

func shareTheTextsOfTwoStarts(t *testing.T, olderFirst bool) {
	t.Parallel()
	ctx := t.Context()
	rig := testserver.NewTaskTextRig(t)
	pool, issue, plan := rig.Database.Pool, rig.Issue.Key, rig.PlanID(t)
	second, secondBinding := rig.Worker(t, "session-of-the-second-start"), uuid.NewString()
	rig.Saved(t, "bind the first start", rig.Bound.Token, nil)

	olderSaves := func(launch int64, text string) (time.Time, error) {
		var boundAt time.Time
		err := pool.QueryRow(ctx, olderSaveOfAText, issue, rig.Attempt, launch, text, plan, 0).Scan(&boundAt)
		return boundAt, err
	}
	putSecond := func(given map[string]any) *report.SavedTaskText {
		t.Helper()
		body := map[string]any{"team_run": rig.Team, "binding_id": secondBinding, "session": second.Token, "readiness_revision": rig.LaunchRevision(t, rig.Attempt)}
		if given != nil {
			body["task_text"] = given
		}
		return apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the second start",
			rig.Call(t, http.MethodPut, "/runs/"+rig.Attempt+"/launches/2"+apitest.DurableReportBind, rig.Daemon, body), http.StatusOK)).TaskText
	}

	first := startText{Text: "The first start's text."}
	var err error
	if olderFirst {
		if first.BoundAt, err = olderSaves(1, first.Text); err != nil {
			t.Fatalf("the older build saves a text: %v", err)
		}
	} else {
		first.BoundAt = *rig.Saved(t, "save the first text", rig.Bound.Token, map[string]any{"text": first.Text, "plan_id": plan}).BoundAt
	}
	requireStartText(t, rig, 1, first)
	if kept := rig.Saved(t, "this build saves a second text", rig.Bound.Token, map[string]any{"text": "Another text.", "plan_id": plan}); kept.Text != first.Text || !kept.BoundAt.Equal(first.BoundAt) {
		t.Errorf("a second text was answered with %+v, want the first one %+v", kept, first)
	}
	_, err = olderSaves(1, "Another text.")
	requireConstraint(t, "the older build saves a second text", err, pgerrcode.UniqueViolation, "workflow_launch_task_texts_pkey")
	_, err = olderSaves(2, "A text with no start.")
	requireConstraint(t, "the older build saves a text with no start", err, pgerrcode.ForeignKeyViolation, "workflow_launch_task_texts_issue_key_run_id_launch_fkey")

	read := map[bool]func() (string, time.Time){
		true: func() (text string, at time.Time) {
			if err := pool.QueryRow(ctx, olderFirstRead, issue, rig.Attempt, 1).Scan(&text, &at); err != nil {
				t.Fatalf("the older build records the read of a text: %v", err)
			}
			return text, at
		},
		false: func() (string, time.Time) {
			got := apitest.DecodeBody[report.AgentTask](t, apitest.WantStatus(t, "the worker reads its text", rig.AgentTask(t, rig.Bound.Token, rig.Bound), http.StatusOK))
			return got.Text, got.ReadAt
		},
	}
	text, at := read[olderFirst]()
	repeatedText, repeatedAt := read[!olderFirst]()
	if text != first.Text || repeatedText != first.Text || !repeatedAt.Equal(at) {
		t.Errorf("the two builds read %q at %s and then %q at %s, want %q and the time of the first read", text, at, repeatedText, repeatedAt, first.Text)
	}
	first.ReadAt = &at
	requireStartText(t, rig, 1, first)

	apitest.WantStatus(t, "retire the first start", rig.Call(t, http.MethodDelete, "/runs/"+rig.Attempt+"/launches/1?cancel=true", rig.Daemon, nil), http.StatusOK)
	next := startText{Text: "The second start's text."}
	if olderFirst {
		next.BoundAt = *putSecond(map[string]any{"text": next.Text, "plan_id": plan}).BoundAt
	} else {
		putSecond(nil)
		if next.BoundAt, err = olderSaves(2, next.Text); err != nil {
			t.Fatalf("the older build saves the second start's text: %v", err)
		}
	}
	requireStartText(t, rig, 1, first)
	requireStartText(t, rig, 2, next)
}

func shareTheStartsOfASession(t *testing.T, olderFirst bool) {
	t.Parallel()
	ctx := t.Context()
	rig := testserver.NewTaskWorkflowRig(t)
	pool, issue := rig.Database.Pool, rig.Issue.Key
	tasks := []string{"one", "two", "three", "four"}
	plan := make([]map[string]any, len(tasks))
	for i, task := range tasks {
		plan[i] = map[string]any{"id": task, "role": "implementer"}
	}
	rig.SetPlan(t, plan...)
	team, worker := uuid.NewString(), rig.Worker(t, "session-of-four-starts")
	starts := make([]testserver.TaskTextRig, len(tasks))
	for i, task := range tasks {
		starts[i] = testserver.TaskTextRig{TaskWorkflowRig: rig, Attempt: rig.Take(t, task, team), Team: team, Binding: uuid.NewString(), Bound: worker}
		starts[i].Saved(t, "bind "+task, worker.Token, nil)
	}
	planID := starts[0].PlanID(t)
	for i, older := range []bool{olderFirst, !olderFirst, olderFirst} {
		if !older {
			starts[i].Saved(t, "save the text of "+tasks[i], worker.Token, map[string]any{"text": tasks[i], "plan_id": planID})
			continue
		}
		if _, err := pool.Exec(ctx, olderSaveOfAText, issue, starts[i].Attempt, 1, tasks[i], planID, 0); err != nil {
			t.Fatalf("the older build saves the text of %s: %v", tasks[i], err)
		}
	}
	if olderFirst {
		if _, err := pool.Exec(ctx, olderFirstRead, issue, starts[2].Attempt, 1); err != nil {
			t.Fatalf("the older build records the read of %s: %v", tasks[2], err)
		}
	} else if err := inTx(t, rig.Database, func(tx pgx.Tx) error {
		_, _, err := workflowstore.RecordTaskTextRead(ctx, tx, issue, starts[2].Attempt, 1)
		return err
	}); err != nil {
		t.Fatalf("this build records the read of %s: %v", tasks[2], err)
	}

	want := []string{starts[2].Attempt, starts[0].Attempt, starts[1].Attempt, starts[3].Attempt}
	rows, err := pool.Query(ctx, olderSessionList, worker.Token)
	if err != nil {
		t.Fatal(err)
	}
	older, err := pgx.CollectRows(rows, pgx.RowToStructByPos[workflowstore.SessionTaskLaunch])
	if err != nil {
		t.Fatal(err)
	}
	listed, err := workflowstore.SessionTaskLaunches(ctx, pool, worker.Token)
	if err != nil {
		t.Fatal(err)
	}
	attempts := func(launches []workflowstore.SessionTaskLaunch) []string {
		found := make([]string, len(launches))
		for i, launch := range launches {
			found[i] = launch.Attempt
		}
		return found
	}
	if got := attempts(older); !slices.Equal(got, want) {
		t.Errorf("the older build lists the starts of the session as %v, want %v: the one that was read, then by the time of each text, then the one with no text", got, want)
	}
	if !slices.EqualFunc(listed, older, func(a, b workflowstore.SessionTaskLaunch) bool {
		same := (a.BoundAt == nil) == (b.BoundAt == nil) && (a.BoundAt == nil || a.BoundAt.Equal(*b.BoundAt))
		a.BoundAt, b.BoundAt = nil, nil
		return same && a == b
	}) {
		t.Errorf("this build lists the starts of the session as %+v, and the older one as %+v", listed, older)
	}
	if got := apitest.DecodeBody[report.AgentTask](t, apitest.WantStatus(t, "the session reads its task", rig.AgentTask(t, worker.Token, worker), http.StatusOK)); got.Attempt != want[0] || got.Text != tasks[2] {
		t.Errorf("the session read %+v, want the start that it has read before", got)
	}
}

type reportAnswers struct {
	testserver.TaskTextRig
	owner, digest string
}

func (rig reportAnswers) claim(t *testing.T, key string) workflowstore.ReportKey {
	t.Helper()
	claimed := workflowstore.ReportKey{Owner: rig.owner, Key: key}
	if err := rig.Database.Pool.QueryRow(t.Context(), `insert into request_keys (login, idempotency_key, request_digest, method, path)
		values ($1, $2, $3, 'PUT', $4) returning attempt, created_at`, rig.owner, key, rig.digest, "/api/v2/issues/"+rig.Issue.Key+"/runs/"+rig.Attempt+"/reports").
		Scan(&claimed.Attempt, &claimed.CreatedAt); err != nil {
		t.Fatalf("claim the report key %s: %v", key, err)
	}
	return claimed
}

func (rig reportAnswers) olderKeepsARefusal(t *testing.T, key workflowstore.ReportKey, refusal workflowstore.ReportRefusal) error {
	t.Helper()
	ctx := t.Context()
	return inTx(t, rig.Database, func(tx pgx.Tx) error {
		if held, err := tx.Exec(ctx, olderLockOfAClaim, key.Owner, key.Key, key.Attempt, key.CreatedAt); err != nil || held.RowsAffected() != 1 {
			t.Fatalf("the older build locks its claim: %v (%d rows)", err, held.RowsAffected())
		}
		kept, err := tx.Exec(ctx, olderKeepOfARefusal, key.Owner, key.Key, key.Attempt, rig.Issue.Key, rig.Attempt, 1, rig.Bound.Token, refusal.Status, refusal.Code, refusal.Reason, key.CreatedAt)
		if err == nil && kept.RowsAffected() != 1 {
			t.Fatalf("the older build kept %d refusals, want 1", kept.RowsAffected())
		}
		return err
	})
}

func (rig reportAnswers) olderKeepsAReceipt(t *testing.T, key workflowstore.ReportKey, receipt string, reply []byte) error {
	t.Helper()
	ctx := t.Context()
	return inTx(t, rig.Database, func(tx pgx.Tx) error {
		kept, err := tx.Exec(ctx, olderKeepOfAReceipt, key.Owner, key.Key, key.Attempt, rig.Bound.Token, receipt, reply, key.CreatedAt)
		if err == nil && kept.RowsAffected() != 1 {
			t.Fatalf("the older build kept %d receipts, want 1", kept.RowsAffected())
		}
		return err
	})
}

func (rig reportAnswers) sweep(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "expire the report keys", `update request_keys set created_at = now() - interval '25 hours' where path like '%/reports'`)
	if err := platform.SweepRequestKeysForTest(t.Context(), rig.Database.Pool); err != nil {
		t.Fatalf("sweep the request keys: %v", err)
	}
	if left := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where path like '%/reports'`); left != 0 {
		t.Fatalf("the sweep left %d report keys", left)
	}
}

func (rig reportAnswers) requireRepeat(t *testing.T, what string, submission report.Submission, key string, first *httptest.ResponseRecorder) {
	t.Helper()
	again := rig.Serve(rig.ReportRequest(t, rig.Attempt, rig.Bound, submission, key))
	if again.Code != first.Code || again.Body.String() != first.Body.String() || !apitest.Replayed(again) {
		t.Errorf("%s: a repeat got %d %s (repeated answer: %t), want the first answer %d %s", what, again.Code, again.Body, apitest.Replayed(again), first.Code, first.Body)
	}
}

func shareTheAnswersToReports(t *testing.T, olderFirst bool) {
	t.Parallel()
	ctx := t.Context()
	rig := reportAnswers{TaskTextRig: testserver.NewTaskTextRig(t)}
	pool := rig.Database.Pool
	rig.Saved(t, "bind the worker", rig.Bound.Token, nil)
	facts := report.Facts{Summary: "Implemented the task", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	accepted := report.Submission{Launch: 1, BindingID: rig.Binding, Facts: facts}
	refused := accepted
	refused.AfterReceipt = uuid.NewString()

	var receipt string
	var receiptReply []byte
	for _, sent := range []struct {
		kind, otherKind string
		submission      report.Submission
		status          int
		refusedAs       string
	}{
		{"receipt", "refusal", accepted, http.StatusOK, "workflow_run_report_acceptance_key"},
		{"refusal", "receipt", refused, http.StatusConflict, "workflow_run_report_refusal_key"},
	} {
		kind := sent.kind
		routed := uuid.NewString()
		first := apitest.WantStatus(t, "this build answers the report with a "+kind, rig.Serve(rig.ReportRequest(t, rig.Attempt, rig.Bound, sent.submission, routed)), sent.status)
		if err := pool.QueryRow(ctx, `select key_owner, request_digest from workflow_run_report_answers where request_key = $1`, routed).Scan(&rig.owner, &rig.digest); err != nil {
			t.Fatalf("read the %s that this build kept: %v", kind, err)
		}
		want := apitest.DecodeBody[struct {
			ID, Code, Error string
		}](t, first)
		var wantReply []byte
		if kind == "receipt" {
			receipt = want.ID
			if err := pool.QueryRow(ctx, olderFirstReplyOfAReceipt, receipt).Scan(&receiptReply); err != nil {
				t.Fatalf("the older build reads the first reply of the receipt: %v", err)
			}
			wantReply = receiptReply
		}
		refusal := workflowstore.ReportRefusal{Status: http.StatusConflict, Code: cmp.Or(want.Code, "RUN_REPORT_CONFLICT"), Reason: cmp.Or(want.Error, "A conflict.")}
		olderKeeps := func(key workflowstore.ReportKey, kind string) error {
			if kind == "receipt" {
				return rig.olderKeepsAReceipt(t, key, receipt, receiptReply)
			}
			return rig.olderKeepsARefusal(t, key, refusal)
		}
		thisKeeps := func(key workflowstore.ReportKey, kind string) error {
			return inTx(t, rig.Database, func(tx pgx.Tx) error {
				var kept bool
				var err error
				if kind == "receipt" {
					kept, err = workflowstore.KeepReportReceipt(ctx, tx, key, nil, rig.Bound.Token, receipt, receiptReply)
				} else {
					kept, err = workflowstore.KeepReportRefusal(ctx, tx, key, nil,
						workflowstore.ReportedStart{Issue: rig.Issue.Key, Run: rig.Attempt, Launch: 1, Session: rig.Bound.Token}, refusal)
				}
				if err == nil && !kept {
					t.Fatalf("this build kept no %s for a claim that stands", kind)
				}
				return err
			})
		}
		keeps, keepsAfter := thisKeeps, olderKeeps
		if olderFirst {
			keeps, keepsAfter = olderKeeps, thisKeeps
		}

		shared := rig.claim(t, uuid.NewString())
		if err := keeps(shared, kind); err != nil {
			t.Fatalf("the first build keeps the %s: %v", kind, err)
		}
		for _, other := range []string{kind, sent.otherKind} {
			requireConstraint(t, "the other build keeps a "+other+" for the key of a "+kind, keepsAfter(shared, other), pgerrcode.UniqueViolation, "workflow_run_report_answers_pkey")
		}
		rig.sweep(t)
		for _, key := range []string{routed, shared.Key} {
			rig.requireRepeat(t, "this build repeats a "+kind, sent.submission, key, first)
			var answer workflowstore.ReportAnswer
			var kept workflowstore.ReportRefusal
			if err := pool.QueryRow(ctx, olderReadOfAnAnswer, rig.owner, key).Scan(&answer.Issue, &answer.Run, &answer.Launch, &answer.Session, &answer.Digest,
				&kept.Status, &kept.Code, &kept.Reason, &answer.Receipt, &answer.Reply); err != nil {
				t.Fatalf("the older build reads the %s: %v", kind, err)
			}
			if answer.Issue != rig.Issue.Key || answer.Run != rig.Attempt || answer.Launch != 1 || answer.Session != rig.Bound.Token || answer.Digest != rig.digest ||
				kept.Code != want.Code || kept.Reason != want.Error || answer.Receipt != want.ID || !slices.Equal(answer.Reply, wantReply) {
				t.Errorf("the older build reads the %s as %+v %+v, want the answer %s", kind, answer, kept, first.Body)
			}
			var held bool
			if err := pool.QueryRow(ctx, olderHoldOfAnAnswer, rig.owner, key).Scan(&held); err != nil || !held {
				t.Errorf("the older build finds an answer for the key of a %s: %t, %v, want true", kind, held, err)
			}
			_, err := pool.Exec(ctx, `insert into request_keys (login, idempotency_key, request_digest, method, path) values ($1, $2, $3, 'PUT', $4)`,
				rig.owner, key, rig.digest, "/api/v2/issues/"+rig.Issue.Key+"/runs/"+rig.Attempt+"/reports")
			requireConstraint(t, "the older build claims the key of a "+kind, err, pgerrcode.CheckViolation, sent.refusedAs)
		}
	}
}

// A repeat may carry another saved_at, and only the digest of the submission shows that the rest is the same. So the
// digest has to pass through the old names both ways, and an answer that was kept without one repeats for the same
// request alone.
func TestTheDigestOfASubmissionPassesBetweenTheBuilds(t *testing.T) {
	t.Parallel()
	rig := reportAnswers{TaskTextRig: testserver.NewTaskTextRig(t)}
	rig.Saved(t, "bind the worker", rig.Bound.Token, nil)
	accepted := report.Submission{Launch: 1, BindingID: rig.Binding, SavedAt: json.RawMessage(`"2027-01-01T10:00:00Z"`),
		Facts: report.Facts{Summary: "Implemented the task", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
	refused := accepted
	refused.AfterReceipt = uuid.NewString()
	for _, sent := range []struct {
		kind       string
		submission report.Submission
		status     int
	}{{"receipt", accepted, http.StatusOK}, {"refusal", refused, http.StatusConflict}} {
		t.Run(sent.kind, func(t *testing.T) { rig.shareTheDigest(t, sent.kind, sent.submission, sent.status) })
	}
}

func (rig reportAnswers) shareTheDigest(t *testing.T, kind string, submission report.Submission, status int) {
	ctx, pool := t.Context(), rig.Database.Pool
	savedLater := submission
	savedLater.SavedAt = json.RawMessage(`"2027-01-01T11:00:00Z"`)
	routed := uuid.NewString()
	first := apitest.WantStatus(t, "this build answers the report with a "+kind, rig.Serve(rig.ReportRequest(t, rig.Attempt, rig.Bound, submission, routed)), status)
	var digest, reply []byte
	if err := pool.QueryRow(ctx, `select key_owner, request_digest, submission_digest, original_reply from workflow_run_report_answers where request_key = $1`, routed).
		Scan(&rig.owner, &rig.digest, &digest, &reply); err != nil || len(digest) != 32 {
		t.Fatalf("this build kept the %s with the digest %x: %v", kind, digest, err)
	}
	want := apitest.DecodeBody[struct {
		ID, Code, Error string
	}](t, first)
	refusal := workflowstore.ReportRefusal{Status: status, Code: want.Code, Reason: want.Error}

	withDigest, without := rig.claim(t, uuid.NewString()), rig.claim(t, uuid.NewString())
	var err error
	if kind == "receipt" {
		_, err = pool.Exec(ctx, digestKeepOfAReceipt, withDigest.Owner, withDigest.Key, withDigest.Attempt, rig.Bound.Token, want.ID, reply, withDigest.CreatedAt, digest)
		if err == nil {
			err = rig.olderKeepsAReceipt(t, without, want.ID, reply)
		}
	} else {
		_, err = pool.Exec(ctx, digestKeepOfARefusal, withDigest.Owner, withDigest.Key, withDigest.Attempt, rig.Issue.Key, rig.Attempt, 1, rig.Bound.Token,
			refusal.Status, refusal.Code, refusal.Reason, withDigest.CreatedAt, digest)
		if err == nil {
			err = rig.olderKeepsARefusal(t, without, refusal)
		}
	}
	if err != nil {
		t.Fatalf("the builds before this one keep the %s: %v", kind, err)
	}
	rig.sweep(t)

	for what, key := range map[string]string{"this build": routed, "the build before": withDigest.Key} {
		var code, receipt string
		var kept []byte
		var pending bool
		if err := pool.QueryRow(ctx, digestReadOfAnAnswer, rig.owner, key).Scan(&code, &receipt, &kept, &pending); err != nil ||
			code != want.Code || receipt != want.ID || !bytes.Equal(kept, digest) || pending {
			t.Errorf("the build before reads the %s of %s as the code %q, the receipt %q and the digest %x: %v", kind, what, code, receipt, kept, err)
		}
		rig.requireRepeat(t, "the "+kind+" of "+what, submission, key, first)
		rig.requireRepeat(t, "the "+kind+" of "+what+" for a later saved_at", savedLater, key, first)
	}
	rig.requireRepeat(t, "the "+kind+" without a digest", submission, without.Key, first)
	apitest.RequireRefused(t, rig.Serve(rig.ReportRequest(t, rig.Attempt, rig.Bound, savedLater, without.Key)), http.StatusUnprocessableEntity, "KEY_REUSED")
}

func TestEachReportKeepsItsAnswerWithoutTheOldNames(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := reportAnswers{TaskTextRig: testserver.NewTaskTextRig(t)}
	pool := rig.Database.Pool
	apitest.SeedExec(t, rig.Database, "drop the old names", `drop view workflow_launch_task_texts, workflow_run_report_refusals, workflow_run_report_acceptances`)

	const text = "Implement the task."
	saved := rig.Saved(t, "the agent starts with its text", rig.Bound.Token, map[string]any{"text": text, "plan_id": rig.PlanID(t)})
	read := apitest.DecodeBody[report.AgentTask](t, apitest.WantStatus(t, "the agent reads its text", rig.AgentTask(t, rig.Bound.Token, rig.Bound), http.StatusOK))
	if read.Text != text {
		t.Errorf("the agent read %q, want the text of its start", read.Text)
	}

	accepted := report.Submission{Launch: 1, BindingID: rig.Binding, Facts: report.Facts{Summary: "Implemented the task", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
	refused := accepted
	refused.AfterReceipt = uuid.NewString()
	refusedKey, acceptedKey := uuid.NewString(), uuid.NewString()
	refusal := apitest.WantStatus(t, "Dispatch refuses a report", rig.Serve(rig.ReportRequest(t, rig.Attempt, rig.Bound, refused, refusedKey)), http.StatusConflict)
	receipt := apitest.WantStatus(t, "Dispatch takes a report", rig.Serve(rig.ReportRequest(t, rig.Attempt, rig.Bound, accepted, acceptedKey)), http.StatusOK)
	rig.sweep(t)
	rig.requireRepeat(t, "the refused report", refused, refusedKey, refusal)
	rig.requireRepeat(t, "the report that was taken", accepted, acceptedKey, receipt)
	for what, sent := range map[string]struct {
		submission report.Submission
		key        string
		first      *httptest.ResponseRecorder
	}{"the refused report": {refused, refusedKey, refusal}, "the report that was taken": {accepted, acceptedKey, receipt}} {
		request := rig.ReportRequest(t, rig.Attempt, rig.Bound, sent.submission, sent.key)
		request.Header.Set(contracts.GoingRunHeader, uuid.NewString())
		if again := rig.Serve(request); again.Code != sent.first.Code || again.Body.String() != sent.first.Body.String() || !apitest.Replayed(again) {
			t.Errorf("%s: a repeat for a Going run that Dispatch does not know got %d %s, want the first answer %d %s", what, again.Code, again.Body, sent.first.Code, sent.first.Body)
		}
	}

	var start startText
	if err := pool.QueryRow(ctx, `select task_text, task_text_bound_at, task_text_read_at
		from workflow_run_launches where issue_key = $1 and run_id = $2 and launch = 1`, rig.Issue.Key, rig.Attempt).
		Scan(&start.Text, &start.BoundAt, &start.ReadAt); err != nil {
		t.Fatalf("read the row of the start: %v", err)
	}
	if want := (startText{Text: text, BoundAt: *saved.BoundAt, ReadAt: &read.ReadAt}); !start.is(want) {
		t.Errorf("the row of the start holds %+v, want %+v", start, want)
	}

	apitest.SeedExec(t, rig.Database, "delete the kept answers", `delete from workflow_run_report_answers where request_key in ($1, $2)`, refusedKey, acceptedKey)
	for what, sent := range map[string]struct {
		submission report.Submission
		key        string
	}{"the refused report": {refused, refusedKey}, "the report that was taken": {accepted, acceptedKey}} {
		if again := rig.Serve(rig.ReportRequest(t, rig.Attempt, rig.Bound, sent.submission, sent.key)); apitest.Replayed(again) {
			t.Errorf("control: with its kept answer deleted, %s got %d %s as a repeated answer", what, again.Code, again.Body)
		}
	}
}
