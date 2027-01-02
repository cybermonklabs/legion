//go:build testhooks

package requests_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const keptItem = "00000000-0000-4000-8000-0000000000a1"

var keptDocument = "00000000-0000-4000-8000-0000000000a2"

type keptPoint interface {
	core.MessageRecovery | core.CommentRecovery | core.BroadcastRecovery | core.UploadRecovery | core.DefinitionRecovery |
		core.StatusChangeRecovery | core.IssueStateRecovery | core.IssueAdmissionRecovery | core.OutageRecovery | core.RunReportRecovery |
		core.NodeOperationsRecovery | core.AskRecovery | core.DecisionRecovery | core.InterruptRecovery
}

func requireListedPoint[T keptPoint]() {}

func bindPoint[T core.RecoveryPoint](point T) func(context.Context, pgx.Tx) error {
	requireListedPoint[T]()
	return func(ctx context.Context, tx pgx.Tx) error { return core.RecoveryHandle[T]{}.Bind(ctx, tx, point) }
}

// TestARequestKeyTakesTheProjectsOfTheRowsItsAnswerNames: whatever kind of recovery point a request binds to its key, the key
// stands in the project of the item that the answer names, and needs the project of each issue that the answer lists as changed. A kind that
// core.RecoveryPoint gains stops bindPoint from compiling until keptPoint lists it. List it together with a case here: a key whose
// point names nothing that the key's trigger finds belongs to the deployment, and no error says so. A stop's key belongs there on
// purpose: the messages that one stop withdraws can stand in several projects, and whoever stopped the turn must find the key again.
func TestARequestKeyTakesTheProjectsOfTheRowsItsAnswerNames(t *testing.T) {
	t.Parallel()
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := t.Context()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('ALPHA', 'ALPHA', 'alice'), ('BETA', 'BETA', 'alice')`,
		`insert into issues (key, project_key, number, title, rank, created_by) values
			('ALPHA-1', 'ALPHA', 1, 'named', 'a', '{"kind":"user","id":"alice"}'), ('BETA-1', 'BETA', 1, 'above', 'b', '{"kind":"user","id":"alice"}')`,
		`insert into messages (id, issue_key, author, body) values ('` + keptItem + `', 'ALPHA-1', '{"kind":"user","id":"alice"}', 'words')`,
		`insert into broadcasts (id, author, body, delivery) values ('` + keptItem + `', '{"kind":"user","id":"alice","project":"ALPHA"}', 'words', 'btw')`,
		`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by) values ('` + keptItem + `', 'ALPHA-1', 'ALPHA', 'kept', 'kept', 'doc', '{"kind":"user","id":"alice"}')`,
		`insert into artifact_versions (artifact_id, number, markdown, authors) values ('` + keptItem + `', 1, 'words', '[]')`,
		`insert into artifacts (id, project_key, slug, name, kind, created_by) values ('` + keptDocument + `', 'ALPHA', 'notes', 'notes', 'doc', '{"kind":"user","id":"alice"}')`,
		`insert into definitions (id, person, words, artifact_id) values ('` + keptItem + `', 'alice', '{word}', '` + keptItem + `')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, project_key)
			values ($1, 'ALPHA-1', $1, 1, 'done', 'pass', 'abc', '{}', 'ALPHA')`, keptItem)
		return err
	}); err != nil {
		t.Fatalf("store the report of a run: %v", err)
	}
	standing := func(t *testing.T, bind func(context.Context, pgx.Tx) error) (project, owner string, also []string) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		claim := *core.NewRequestKeyClaimForTest(core.RequestKeyClaimFieldsForTest{Login: "alice", Key: "kept", Attempt: 1})
		if err := tx.QueryRow(ctx, `insert into request_keys (login, idempotency_key, request_digest, method, path, attempt)
			values ($1, 'kept', 'digest', 'POST', '/path', 1) returning created_at`, core.RequestKeyClaimLoginForTest(&claim)).
			Scan(core.RequestKeyClaimCreatedAtForTest(&claim)); err != nil {
			t.Fatalf("claim the key: %v", err)
		}
		if err := bind(context.WithValue(ctx, core.RequestKeyClaimKeyForTest{}, claim), tx); err != nil {
			t.Fatalf("bind the point: %v", err)
		}
		if err := tx.QueryRow(ctx, `select coalesce(subject_project, ''), coalesce(owner, ''), target_project_keys from request_keys where idempotency_key = 'kept'`).
			Scan(&project, &owner, &also); err != nil {
			t.Fatal(err)
		}
		return project, owner, also
	}
	named := model.Issue{Key: "ALPHA-1"}
	for _, test := range []struct {
		name string
		bind func(context.Context, pgx.Tx) error
		also []string
	}{
		{"a message", bindPoint(core.MessageRecovery{MessageID: keptItem}), nil},
		{"a comment", bindPoint(core.CommentRecovery{CommentID: keptItem}), nil},
		{"a broadcast", bindPoint(core.BroadcastRecovery{BroadcastID: keptItem}), nil},
		{"an uploaded version", bindPoint(core.UploadRecovery{ArtifactID: keptItem, Version: 1}), nil},
		{"a definition", bindPoint(core.DefinitionRecovery{DefinitionID: keptItem}), nil},
		{"the end of a change of status", bindPoint(core.StatusChangeRecovery{Finished: true, Issue: &named}), nil},
		{"a close", bindPoint(core.IssueStateRecovery{Finished: true, Answer: core.StatusChangeAnswer{Issue: named}}), nil},
		{"a close that opened an issue above again", bindPoint(core.IssueStateRecovery{Finished: true, Answer: core.StatusChangeAnswer{
			Issue: named, Changed: []core.StatusChangeEntry{{Key: "ALPHA-1", Status: "done"}, {Key: "BETA-1", Status: "todo"}},
		}}), []string{"ALPHA", "BETA"}},
		{"a close that changed only an issue above", bindPoint(core.IssueStateRecovery{Finished: true, Answer: core.StatusChangeAnswer{
			Issue: named, Changed: []core.StatusChangeEntry{{Key: "BETA-1", Status: "todo"}},
		}}), []string{"BETA"}},
		{"an admission", bindPoint(core.IssueAdmissionRecovery{Reply: "{}", Issue: "ALPHA-1", Project: "ALPHA"}), nil},
		{"an outage", bindPoint(core.OutageRecovery{Answer: core.LegionOutageRecord{Project: "ALPHA", Item: 1, Issue: "ALPHA-1"}}), nil},
		{"a report of a run", bindPoint(core.RunReportRecovery{Receipt: keptItem}), nil},
		{"a write of an issue's nodes", bindPoint(core.NodeOperationsRecovery{Issue: core.PointIssue{Key: "ALPHA-1"}, Answer: core.NodeOperationsWritten{
			Nodes: []core.NodeOperationWritten{{Address: "dispatch://requirement/" + keptItem, State: "settled", Revision: "1"}},
		}}), nil},
		{"an ask on an issue", bindPoint(core.AskRecovery{AskID: keptItem, Issue: &core.PointIssue{Key: "ALPHA-1"}}), nil},
		{"an ask on a document", bindPoint(core.AskRecovery{AskID: keptItem, ArtifactID: &keptDocument}), nil},
		{"a decision on an issue", bindPoint(core.DecisionRecovery{AnswerID: "1", AskID: keptItem, Issue: &core.PointIssue{Key: "ALPHA-1"}}), nil},
		{"a decision on a document", bindPoint(core.DecisionRecovery{AnswerID: keptItem, ArtifactID: &keptDocument}), nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			project, owner, also := standing(t, test.bind)
			if project != "ALPHA" || owner != "" || also == nil || !slices.Equal(also, test.also) {
				t.Errorf("the key stands in %q, belongs to %q and needs %v, want ALPHA, nobody and %v", project, owner, also, test.also)
			}
		})
	}
	t.Run("the withdrawals of a stop", func(t *testing.T) {
		project, owner, also := standing(t, bindPoint(core.InterruptRecovery{Actor: model.Actor{Kind: "user", ID: "alice"}, SessionID: keptItem, TurnID: "turn", Withdrawn: []string{keptItem}}))
		if project != "" || owner != "deployment" || also == nil || len(also) != 0 {
			t.Errorf("the key stands in %q, belongs to %q and needs %v, want no project, the deployment and none", project, owner, also)
		}
	})
}
