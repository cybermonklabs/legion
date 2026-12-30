//go:build testhooks

package conversations_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	projectionAsker = listseed.SessionID(1)
)

const projectionOther = "ses-projection-other"

const (
	frozenSetIssueStatus  = `update issues set status = $2, closed_at = case when $2 = 'done' then now() else null end, updated_at = greatest(updated_at, clock_timestamp()) where key = $1`
	frozenRestampClosedAt = `
				update issues set closed_at = clock_timestamp() where key = $1 and closed_at is not null returning closed_at
			`
	frozenAskWording = `
	update asks a
	set (question, options, multiple, urgency) = ($2, $3::jsonb, $4, $5)
	where a.id = $1::uuid`
)

const (
	frozenSetEventCreatedAt = `UPDATE events SET created_at = $1::timestamptz WHERE id = $2`
	frozenDateEventsBack    = `UPDATE events SET created_at = created_at - $1::interval WHERE issue_key = $2`
	frozenDateIssueBack     = `UPDATE issues SET created_at = created_at - $1::interval, updated_at = updated_at - $1::interval, last_event_at = last_event_at - $1::interval WHERE key = $2`
)

func answeredBinds(t *testing.T) apitest.SettleBinds {
	t.Helper()
	answer, err := json.Marshal(model.AskAnswer{User: "alice", Selected: []string{"Yes"}, At: time.Now().UTC()})
	if err != nil {
		t.Fatalf("encode an answer: %v", err)
	}
	return apitest.SettleBinds{State: "answered", Answer: answer, KeepResolution: true, From: "open"}
}

func recordedBinds(t *testing.T) apitest.SettleBinds {
	t.Helper()
	binds := answeredBinds(t)
	binds.KeepResolution, binds.From = false, ""
	return binds
}

func setIssueStatusAsBase(t *testing.T, runner apitest.FrozenRunner, issue, status string) {
	t.Helper()
	ctx := context.Background()
	if tag, err := runner.Exec(ctx, frozenSetIssueStatus, issue, status); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set issue %s's status to %s in the base build's statement text: %d rows, %v", issue, status, tag.RowsAffected(), err)
	}
	if status != "done" {
		return
	}
	var closed time.Time
	if err := runner.QueryRow(ctx, frozenRestampClosedAt, issue).Scan(&closed); err != nil {
		t.Fatalf("stamp issue %s's closed_at again in the base build's statement text: %v", issue, err)
	}
}

type projectionRig struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	issue     string
	spec      string
	document  string
	askerAsks []string
	otherAsk  string
}

func newProjectionRig(t *testing.T) *projectionRig {
	t.Helper()
	database, _ := apitest.RosterTemplate.Open(t)
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, DocumentSocket: true})
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the test server's document service is a %T, not a *docs.Service", deps.Docs)
	}
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "The agents projection's issue", "Context\n")
	return &projectionRig{
		handler: handler, database: database, documents: documents,
		issue: issue.Key, spec: issue.PrimaryArtifactID,
		askerAsks: []string{
			testserver.OpenAskAs(t, handler, issue.Key, projectionAsker, "The asker's first?"),
			testserver.OpenAskAs(t, handler, issue.Key, projectionAsker, "The asker's second?"),
		},
		otherAsk: testserver.OpenAskAs(t, handler, issue.Key, projectionOther, "The other session's?"),
	}
}

func (rig *projectionRig) patchIssueStatus(t *testing.T, status string) {
	t.Helper()
	apitest.WantStatus(t, "PATCH the issue's status to "+status, apitest.DispatchRequest(t, rig.handler, http.MethodPatch,
		"/api/v1/issues/"+rig.issue, map[string]string{"status": status}, "alice"), http.StatusOK)
}

func (rig *projectionRig) writeBlockAsk(t *testing.T) string {
	t.Helper()
	apitest.WantStatus(t, "write the ask block", apitest.SessionRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.spec+"/edits", map[string]any{
		"actor": map[string]any{"kind": "session", "id": apitest.ProjectionQuiet},
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": apitest.TransportAsk}},
	}), http.StatusOK)
	return rig.awaitBlockAsk(t, "decision", "open")
}

func (rig *projectionRig) awaitBlockAsk(t *testing.T, blockID, state string) string {
	t.Helper()
	type reading struct{ ID, State string }
	return testwait.Until(t, fmt.Sprintf("the ask of block %q to stand %s (the ask last read)", blockID, state), func() (reading, bool) {
		var read reading
		err := rig.database.Pool.QueryRow(context.Background(), `
			select id::text, state from asks where block_artifact_id = $1::uuid and block_id = $2
		`, rig.spec, blockID).Scan(&read.ID, &read.State)
		if err != nil && err != pgx.ErrNoRows {
			t.Fatalf("read the ask of block %q: %v", blockID, err)
		}
		return read, err == nil && read.State == state
	}).ID
}

func (rig *projectionRig) settleSpec(t *testing.T, marker string) {
	t.Helper()
	apitest.WantStatus(t, "insert the marker block "+marker, apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.spec+"/edits", map[string]any{
		"ops": []map[string]string{{
			"op": "insert", "after": "end", "markdown": ":::ask{#" + marker + " urgency=\"low\" multiple=\"false\"}\nMarker " + marker + "?\n:::\n",
		}},
	}, "alice"), http.StatusOK)
	rig.awaitBlockAsk(t, marker, "open")
}

func (rig *projectionRig) retractBlockAsk(t *testing.T) {
	t.Helper()
	apitest.RemoveBlockAsABrowserDoes(t, rig.documents, rig.spec, "decision")
	rig.settleSpec(t, "after-delete")
	rig.awaitBlockAsk(t, "decision", "resolved")
}

func newestEventOf(t *testing.T, database *store.Store, session string) (newest, oldest int64, newestAt, oldestAt time.Time) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select (array_agg(id order by created_at desc, id desc))[1], (array_agg(id order by created_at, id))[1],
		       max(created_at), min(created_at)
		from events where actor->>'kind' = 'session' and actor->>'id' = $1
		having count(*) > 1
	`, session).Scan(&newest, &oldest, &newestAt, &oldestAt); err != nil {
		t.Fatalf("read %s's newest and oldest events, at least two of them: %v", session, err)
	}
	return newest, oldest, newestAt, oldestAt
}

type projectionRow struct {
	name  string
	moves []string
	setup func(t *testing.T, rig *projectionRig)
	write func(t *testing.T, rig *projectionRig)
}

func projectionEventRows() []projectionRow {
	ctx := context.Background()
	return []projectionRow{
		{
			name:  "events.Broker.Append: the event of a session's comment",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				apitest.WantStatus(t, "the asker's comment", apitest.SessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{
					"body": "A session's comment appends its event.", "actor": map[string]any{"kind": "session", "id": projectionAsker},
				}), http.StatusCreated)
			},
		},
		{
			name:  "the base build's append of a session's first event (frozen events.Broker statement)",
			moves: []string{apitest.ProjectionQuiet},
			write: func(t *testing.T, rig *projectionRig) {
				apitest.AppendEventAs(t, rig.database.Pool, "", listseed.SecondProject, apitest.ProjectionQuiet)
			},
		},
		{
			name:  "the end-to-end seed's setEventCreatedAt moving a session's newest event before its others",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				newest, _, _, oldestAt := newestEventOf(t, rig.database, projectionAsker)
				if _, err := rig.database.Pool.Exec(ctx, frozenSetEventCreatedAt, oldestAt.Add(-time.Hour).UTC().Format(time.RFC3339Nano), newest); err != nil {
					t.Fatalf("date the asker's newest event before its oldest: %v", err)
				}
			},
		},
		{
			name:  "the end-to-end seed's setEventCreatedAt moving a session's oldest event past its newest",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				_, oldest, newestAt, _ := newestEventOf(t, rig.database, projectionAsker)
				if _, err := rig.database.Pool.Exec(ctx, frozenSetEventCreatedAt, newestAt.Add(time.Hour).UTC().Format(time.RFC3339Nano), oldest); err != nil {
					t.Fatalf("date the asker's oldest event past its newest: %v", err)
				}
			},
		},
		{
			name:  "the end-to-end seed's dateIssueBack dating every event of an issue back",
			moves: []string{projectionAsker, projectionOther},
			write: func(t *testing.T, rig *projectionRig) {
				for _, statement := range []string{frozenDateEventsBack, frozenDateIssueBack} {
					if _, err := rig.database.Pool.Exec(ctx, statement, "12 minutes", rig.issue); err != nil {
						t.Fatalf("date issue %s back: %v", rig.issue, err)
					}
				}
			},
		},
		{
			name:  "an update of an event's actor, from one session to another",
			moves: []string{projectionAsker, apitest.ProjectionQuiet},
			write: func(t *testing.T, rig *projectionRig) {
				newest, _, _, _ := newestEventOf(t, rig.database, projectionAsker)
				if tag, err := rig.database.Pool.Exec(ctx, `update events set actor = $2::jsonb where id = $1`, newest, apitest.SessionActorJSON(apitest.ProjectionQuiet)); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("give the asker's newest event to the quiet session: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
		{
			name:  "a delete of a session's one event",
			moves: []string{apitest.ProjectionActive},
			write: func(t *testing.T, rig *projectionRig) {
				if tag, err := rig.database.Pool.Exec(ctx, `delete from events where actor->>'kind' = 'session' and actor->>'id' = $1`, apitest.ProjectionActive); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("delete the active session's one event: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
		{
			name:  "the end-to-end reset's delete of every event and ask (seed.ts)",
			moves: []string{projectionAsker, projectionOther, apitest.ProjectionActive},
			write: func(t *testing.T, rig *projectionRig) { apitest.ResetDelete(t, rig.database, "events", "asks") },
		},
		{
			name:  "a truncate of events",
			moves: []string{projectionAsker, projectionOther, apitest.ProjectionActive},
			write: func(t *testing.T, rig *projectionRig) {
				apitest.ExecAll(t, rig.database.Pool, "truncate events", `truncate events cascade`)
			},
		},
		{
			name:  "a truncate of asks",
			moves: []string{projectionAsker, projectionOther},
			write: func(t *testing.T, rig *projectionRig) {
				apitest.ExecAll(t, rig.database.Pool, "truncate asks", `truncate asks cascade`)
			},
		},
	}
}

func projectionAskRows() []projectionRow {
	ctx := context.Background()
	return []projectionRow{
		{
			name:  "an ordinary ask (api/asks.go)",
			moves: []string{apitest.ProjectionQuiet},
			write: func(t *testing.T, rig *projectionRig) {
				testserver.OpenAskAs(t, rig.handler, rig.issue, apitest.ProjectionQuiet, "An ordinary ask?")
			},
		},
		{
			name:  "an ask on a project document (api/asks.go)",
			moves: []string{apitest.ProjectionQuiet},
			setup: func(t *testing.T, rig *projectionRig) {
				rig.document = testserver.CreateProjectDocument(t, rig.handler, "TEST", "Notes", "# Notes\n").ID
			},
			write: func(t *testing.T, rig *projectionRig) {
				apitest.WantStatus(t, "an ask on the project document", apitest.SessionRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.document+"/asks", map[string]any{
					"question": "Is the document ready?", "actor": map[string]any{"kind": "session", "id": apitest.ProjectionQuiet},
				}), http.StatusCreated)
			},
		},
		{
			name:  "an approval request (api/reviews.go)",
			moves: []string{apitest.ProjectionQuiet},
			write: func(t *testing.T, rig *projectionRig) {
				apitest.WantStatus(t, "request approval of the spec", apitest.SessionRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.spec+"/approval-requests", map[string]any{
					"actor": map[string]any{"kind": "session", "id": apitest.ProjectionQuiet},
				}), http.StatusCreated)
			},
		},
		{
			name:  "a document's ask block, which settlement opens (docs/ask_blocks.go)",
			moves: []string{apitest.ProjectionQuiet},
			write: func(t *testing.T, rig *projectionRig) { rig.writeBlockAsk(t) },
		},
		{
			name:  "the base build's insert of an ask and its event (frozen api/asks.go and events.Broker statements)",
			moves: []string{apitest.ProjectionQuiet},
			write: func(t *testing.T, rig *projectionRig) {
				tx := apitest.BeginRowTx(t, rig.database)
				apitest.InsertAskAs(t, tx, rig.issue, apitest.ProjectionQuiet)
				apitest.AppendEventAs(t, tx, rig.issue, "", apitest.ProjectionQuiet)
				apitest.CommitTx(t, tx, "the base build's ask")
			},
		},
		{
			name:  "an answer (asks.Settle, through the answer route)",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				apitest.WantStatus(t, "answer the asker's first ask", apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+rig.askerAsks[0]+"/answer", map[string]any{
					"selected": []string{"Yes"},
				}, "alice"), http.StatusOK)
			},
		},
		{
			name:  "a retraction by its asker (asks.Settle, through the resolve route)",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				apitest.WantStatus(t, "retract the asker's first ask", apitest.SessionRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+rig.askerAsks[0]+"/resolve", map[string]any{
					"kind": "retracted", "reason": "No longer needed.", "actor": map[string]any{"kind": "session", "id": projectionAsker},
				}), http.StatusOK)
			},
		},
		{
			name:  "the base build's settle of an answer (frozen asks.Settle statement)",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				apitest.SettleAsk(t, rig.database.Pool, rig.askerAsks[0], answeredBinds(t))
			},
		},
		{
			name:  "the catch-up's write of the answer state another build's event recorded (asks.Recorded through asks.Settle's statement)",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				apitest.SettleAsk(t, rig.database.Pool, rig.askerAsks[1], recordedBinds(t))
			},
		},
		{
			name:  "settlement's retraction of an ask whose block left its document (docs/ask_blocks.go)",
			moves: []string{apitest.ProjectionQuiet},
			setup: func(t *testing.T, rig *projectionRig) { rig.writeBlockAsk(t) },
			write: func(t *testing.T, rig *projectionRig) { rig.retractBlockAsk(t) },
		},
		{
			name:  "settlement's restoration of the ask when its block comes back (asks.Restored)",
			moves: []string{apitest.ProjectionQuiet},
			setup: func(t *testing.T, rig *projectionRig) {
				rig.writeBlockAsk(t)
				rig.retractBlockAsk(t)
			},
			write: func(t *testing.T, rig *projectionRig) {
				apitest.WantStatus(t, "restore the ask block", apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.spec+"/edits", map[string]any{
					"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": apitest.TransportAsk}},
				}, "alice"), http.StatusOK)
				rig.settleSpec(t, "after-restore")
				rig.awaitBlockAsk(t, "decision", "open")
			},
		},
		{
			name: "the asked-of write (api/ask_asked_of.go)",
			write: func(t *testing.T, rig *projectionRig) {
				apitest.HandAskOn(t, rig.handler, rig.askerAsks[0], "bob", "alice")
			},
		},
		{
			name:  "an edit of an ask's wording by its asker (api/asks.go)",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				apitest.WantStatus(t, "reword the asker's first ask", apitest.SessionRequest(t, rig.handler, http.MethodPatch, "/api/v1/asks/"+rig.askerAsks[0], map[string]any{
					"question": "The asker's first, reworded?", "actor": map[string]any{"kind": "session", "id": projectionAsker},
				}), http.StatusOK)
			},
		},
		{
			name: "the decided-wording restoration's write of an ask's wording (docs/decided_wording.go)",
			write: func(t *testing.T, rig *projectionRig) {
				if tag, err := rig.database.Pool.Exec(ctx, frozenAskWording, rig.askerAsks[0], "The decided wording?", []byte(`[]`), false, "high"); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("restore the decided wording: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
		{
			name: "the graph census' backfill, which marks every ask row of the release before (graphcensus.BackfillAsks)",
			write: func(t *testing.T, rig *projectionRig) {
				if _, err := graphcensus.BackfillAsks(ctx, rig.database); err != nil {
					t.Fatalf("backfill the asks' nodes: %v", err)
				}
			},
		},
		{
			name:  "a delete of a session's open ask on a document",
			moves: []string{listseed.SessionID(23)},
			write: func(t *testing.T, rig *projectionRig) {
				if tag, err := rig.database.Pool.Exec(ctx, `delete from asks where id = $1::uuid`, listseed.ID("ask", 4)); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("delete the seed's ask 4: %d rows, %v", tag.RowsAffected(), err)
				}
			},
		},
	}
}

func projectionIssueRows() []projectionRow {
	return []projectionRow{
		{
			name:  "an issue's close, withdrawing its open asks in the transaction that stamps closed_at (api/issue_patch.go)",
			moves: []string{projectionAsker, projectionOther},
			write: func(t *testing.T, rig *projectionRig) { rig.patchIssueStatus(t, "done") },
		},
		{
			name:  "an issue's reopen, opening the asks its close withdrew (api/issue_patch.go)",
			moves: []string{projectionAsker, projectionOther},
			setup: func(t *testing.T, rig *projectionRig) { rig.patchIssueStatus(t, "done") },
			write: func(t *testing.T, rig *projectionRig) { rig.patchIssueStatus(t, "todo") },
		},
		{
			name:  "the base build's close of an issue, its status, its withdrawals and its stamp in one transaction (frozen issue_patch.go and asks.Settle statements)",
			moves: []string{projectionAsker, projectionOther},
			write: func(t *testing.T, rig *projectionRig) {
				tx := apitest.BeginRowTx(t, rig.database)
				setIssueStatusAsBase(t, tx, rig.issue, "done")
				for _, ask := range append(slices.Clone(rig.askerAsks), rig.otherAsk) {
					apitest.SettleAsk(t, tx, ask, apitest.WithdrawnBinds(t))
				}
				apitest.CommitTx(t, tx, "the base build's close")
			},
		},
		{
			name:  "the issue patch's update of status and closed_at alone, leaving its asks open on a closed issue (frozen issue_patch.go statement)",
			moves: []string{projectionAsker, projectionOther},
			write: func(t *testing.T, rig *projectionRig) { setIssueStatusAsBase(t, rig.database.Pool, rig.issue, "done") },
		},
		{
			name:  "the issue patch's update reopening an issue whose asks stayed open (frozen issue_patch.go statement)",
			moves: []string{projectionAsker, projectionOther},
			setup: func(t *testing.T, rig *projectionRig) { setIssueStatusAsBase(t, rig.database.Pool, rig.issue, "done") },
			write: func(t *testing.T, rig *projectionRig) { setIssueStatusAsBase(t, rig.database.Pool, rig.issue, "todo") },
		},
		{
			name:  "an ask answered and its issue closed in one transaction (frozen asks.Settle and issue_patch.go statements)",
			moves: []string{projectionAsker, projectionOther},
			write: func(t *testing.T, rig *projectionRig) {
				tx := apitest.BeginRowTx(t, rig.database)
				apitest.SettleAsk(t, tx, rig.askerAsks[0], answeredBinds(t))
				setIssueStatusAsBase(t, tx, rig.issue, "done")
				apitest.CommitTx(t, tx, "the answer and the close")
			},
		},
	}
}

func projectionRaceRows() []projectionRow {
	return []projectionRow{
		{
			name: "a rolled-back ask and event, whose triggers ran before the rollback",
			write: func(t *testing.T, rig *projectionRig) {
				tx := apitest.BeginRowTx(t, rig.database)
				apitest.InsertAskAs(t, tx, rig.issue, apitest.ProjectionQuiet)
				apitest.AppendEventAs(t, tx, rig.issue, "", apitest.ProjectionQuiet)
				apitest.Immediately(t, tx)
				if err := tx.Rollback(context.Background()); err != nil {
					t.Fatalf("roll the ask back: %v", err)
				}
			},
		},
		{
			name:  "two transactions settling two asks of one session at once (frozen asks.Settle statement)",
			moves: []string{projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				holder := apitest.BeginRowTx(t, rig.database)
				apitest.SettleAsk(t, holder, rig.askerAsks[0], answeredBinds(t))
				apitest.Immediately(t, holder)
				var second pgx.Tx
				answered := apitest.RaceBehind(t, rig.database, holder, "the second settle", func(ctx context.Context, conn *pgx.Conn) error {
					tx, err := conn.Begin(ctx)
					if err != nil {
						return err
					}
					second = tx
					if _, err := tx.Exec(ctx, apitest.FrozenSettleAsk, rig.askerAsks[1], "resolved", true, nil, false,
						[]byte(`{"kind":"retracted","reason":"","actor":{"kind":"session","id":"`+projectionAsker+`"},"at":"2026-12-01T00:00:00Z"}`), "open"); err != nil {
						return err
					}
					_, err = tx.Exec(ctx, `set constraints all immediate`)
					return err
				})
				apitest.CommitTx(t, holder, "the first settle")
				if err := testwait.Receive(t, "the second settle", answered); err != nil {
					t.Fatalf("the second settle: %v", err)
				}
				apitest.CommitTx(t, second, "the second settle")
			},
		},
		{
			name:  "a write racing the fill (agent_activity_fill_batch)",
			moves: []string{apitest.ProjectionQuiet, projectionAsker},
			write: func(t *testing.T, rig *projectionRig) {
				ctx := context.Background()
				apitest.ExecAll(t, rig.database.Pool, "owe the fill every session", `delete from agent_activity`)
				var taken int
				if err := rig.database.Pool.QueryRow(ctx, `select agent_activity_fill_batch(1)`).Scan(&taken); err != nil {
					t.Fatalf("run the fill's first batch: %v", err)
				}
				apitest.WantStatus(t, "the quiet session's comment", apitest.SessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{
					"body": "Written between two batches of the fill.", "actor": map[string]any{"kind": "session", "id": apitest.ProjectionQuiet},
				}), http.StatusCreated)
				holder := apitest.BeginRowTx(t, rig.database)
				apitest.InsertAskAs(t, holder, rig.issue, projectionAsker)
				apitest.AppendEventAs(t, holder, rig.issue, "", projectionAsker)
				apitest.Immediately(t, holder)
				answered := apitest.RaceBehind(t, rig.database, holder, "a batch of the fill", func(ctx context.Context, conn *pgx.Conn) error {
					var taken int
					return conn.QueryRow(ctx, `select agent_activity_fill_batch(100000)`).Scan(&taken)
				})
				apitest.CommitTx(t, holder, "the write racing the fill")
				if err := testwait.Receive(t, "the batch of the fill that raced the write", answered); err != nil {
					t.Fatalf("the batch of the fill that raced the write: %v", err)
				}
				if _, err := rig.database.FillAgentProjection(ctx); err != nil {
					t.Fatalf("run the boot's fill of the agents projection: %v", err)
				}
			},
		},
	}
}

// TestTheAgentsProjectionAnswersWhatTheLiveReadAnswersAfterEachWrite: after each writer of
// agent_activity's inputs, a pod of the older build, a rollback, two writers at once and the fill
// among them, every session's kept open-ask count and last activity are what the base's live
// reads answer (frozenAgentOpenAskCounts, frozenAgentLastActivity), a session with neither
// holding no row or a row of zeros.
func TestTheAgentsProjectionAnswersWhatTheLiveReadAnswersAfterEachWrite(t *testing.T) {
	t.Parallel()
	t.Run(apitest.AsOfCorpusDeriveRowName, func(t *testing.T) {
		t.Parallel()
		database := apitest.DeriveSmallAsOfCorpus(t)
		live := apitest.LiveActivity(t, database)
		if live["ses-corpus-1"].OpenAsks != 1 || live["ses-corpus-1"].LastActivity == nil || live["ses-corpus-2"].LastActivity == nil {
			t.Fatalf("derived corpus live activity = %v, want ses-corpus-1 with 1 open ask and activity and ses-corpus-2 with activity", live)
		}
		apitest.RequireActivityKept(t, database, apitest.AsOfCorpusDeriveRowName)
		apitest.RequireFillCursorEmpty(t, database, "agent_activity_fill")
	})
	rows := slices.Concat(projectionEventRows(), projectionAskRows(), projectionIssueRows(), projectionRaceRows())
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newProjectionRig(t)
			if row.setup != nil {
				row.setup(t, rig)
			}
			before := apitest.LiveActivity(t, rig.database)
			row.write(t, rig)
			apitest.RequireMoved(t, before, apitest.LiveActivity(t, rig.database), apitest.SameActivity, row.moves)
			apitest.RequireActivityKept(t, rig.database, row.name)
		})
	}
}

func listThrough(t *testing.T, database *store.Store, handler http.Handler) int {
	t.Helper()
	apitest.ExecAll(t, database.Pool, "let the stored roster go stale", `update route_roster set expires_at = now() - interval '1 second'`)
	return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice").Code
}

func rosterWith(roster []envoy.Session, index int, change func(*envoy.Session)) []envoy.Session {
	changed := slices.Clone(roster)
	change(&changed[index])
	return changed
}

// The steps run in turn on one database, each storing over the one before it, as one roster row
// is stored over through a deployment's life.
func TestTheAgentRosterEqualsEachAnsweredRosterStored(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, corpus := apitest.RosterTemplate.Open(t)
	first, second := testserver.NewRosterListener(t), testserver.NewRosterListener(t)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, EnvoyURL: first.Url})
	otherHandler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, EnvoyURL: second.Url})

	kept := apitest.ReadStoredRoster(t, database)
	t.Run("the seed's store, in the base build's statement text (listseed)", func(t *testing.T) {
		if !kept.Present || !kept.Answered {
			t.Fatalf("the seed stored no answered roster: %+v", kept)
		}
		apitest.RequireRosterKept(t, database, kept, "the seed's store")
	})
	roster := slices.Clone(corpus.Sessions)
	newest := slices.MaxFunc(roster, func(left, right envoy.Session) int { return cmp.Compare(left.LastSeen, right.LastSeen) }).LastSeen
	answered := func(name string, listener *testserver.RosterListener, through http.Handler, listened []envoy.Session) {
		t.Run(name, func(t *testing.T) {
			listener.Answers(t, listened)
			if status := listThrough(t, database, through); status != http.StatusOK {
				t.Fatalf("GET /api/v1/agents with the listener answering: status %d, want 200", status)
			}
			kept = apitest.RequireStoredAnswer(t, database, listened, kept.SentAt)
			apitest.RequireRosterKept(t, database, kept, name)
		})
		roster = listened
	}
	silent := func(name, reason string, quiet func()) {
		t.Run(name, func(t *testing.T) {
			quiet()
			if status := listThrough(t, database, handler); status != http.StatusServiceUnavailable {
				t.Fatalf("GET /api/v1/agents with the listener silent: status %d, want 503", status)
			}
			if stored := apitest.ReadStoredRoster(t, database); !stored.Present || stored.Answered || stored.Reason != reason || !stored.SentAt.After(kept.SentAt) {
				t.Fatalf("the stored roster is present=%t answered=%t reason=%q sent at %s, want a silence naming %q sent after %s",
					stored.Present, stored.Answered, stored.Reason, stored.SentAt, reason, kept.SentAt)
			}
			apitest.RequireRosterKept(t, database, kept, name)
		})
	}

	answered("a session joins", first, handler, append(slices.Clone(roster), envoy.Session{
		SessionID: "ses-roster-joined", Title: "Joined", Dir: "/work/joined", MachineID: "machine-joined", Host: "host-joined",
		Roles: []string{}, Capabilities: []string{"btw"}, LastSeen: newest + 1000, State: envoy.StateLive,
	}))
	answered("a session leaves", first, handler, slices.Delete(slices.Clone(roster), 10, 11))
	answered("a heartbeat moves a session's last_seen", first, handler, rosterWith(roster, 20, func(session *envoy.Session) {
		session.LastSeen += int64(90 * time.Second / time.Millisecond)
	}))
	answered("a session turns unresponsive", first, handler, rosterWith(roster, 30, func(session *envoy.Session) {
		session.State = envoy.StateUnresponsive
	}))
	answered("a session's title and roles change", first, handler, rosterWith(roster, 40, func(session *envoy.Session) {
		session.Title, session.Roles = "Retitled", []string{"role-retitled"}
	}))
	silent("a silence", model.RouteReasonUnreachable, first.Fail)
	t.Run("the boot's fill over the silence (store.FillAgentProjection)", func(t *testing.T) {
		fillAgentProjection(t, database)
		apitest.RequireRosterKept(t, database, kept, "the boot's fill over a stored silence")
	})
	silent("a refill", model.RouteReasonRefilling, first.Refill)
	answered("the answer after a refill", first, handler, rosterWith(roster, 50, func(session *envoy.Session) {
		session.LastSeen += 1000
	}))
	t.Run("an older call's answer, stored after a newer one (storeRouteRoster)", func(t *testing.T) {
		older := rosterWith(slices.Delete(slices.Clone(roster), 0, 5), 0, func(session *envoy.Session) { session.Title = "From an older call" })
		core.ServerStoreRouteRosterForTest(served.Server, ctx, kept.SentAt.Add(-time.Minute), core.BuildRouteRosterForTest(older))
		if stored := apitest.ReadStoredRoster(t, database); !stored.Answered || !stored.SentAt.Equal(kept.SentAt) ||
			!slices.Equal(apitest.RosterSignature(t, stored.Sessions), apitest.RosterSignature(t, kept.Sessions)) {
			t.Fatalf("the older call's answer replaced the newer one stored: sent at %s, want %s", stored.SentAt, kept.SentAt)
		}
		apitest.RequireRosterKept(t, database, kept, "an older call's answer")
	})
	answered("a second process's store", second, otherHandler, rosterWith(slices.Delete(slices.Clone(roster), 60, 62), 70, func(session *envoy.Session) {
		session.LastSeen += 2000
	}))
	answered("the first process's store after the second's", first, handler, rosterWith(roster, 80, func(session *envoy.Session) {
		session.State = envoy.StateUnresponsive
	}))
	t.Run("a store in the base build's statement text", func(t *testing.T) {
		listened := rosterWith(roster, 90, func(session *envoy.Session) { session.LastSeen += 3000 })
		var stored bool
		if err := database.Pool.QueryRow(ctx, apitest.FrozenStoreRoster, true, []byte(apitest.ListenerAnswer(t, listened)), testserver.DatabaseNow(t, database.Pool),
			core.RouteRosterTTL.Seconds(), core.RouteRosterSilenceTTL.Seconds(), "", "").Scan(&stored); err != nil || !stored {
			t.Fatalf("store the roster in the base build's statement text: stored %t, %v", stored, err)
		}
		kept = apitest.RequireStoredAnswer(t, database, listened, kept.SentAt)
		roster = listened
		apitest.RequireRosterKept(t, database, kept, "a store in the base build's statement text")
	})
	t.Run("a roster that lists a session twice, in the base build's statement text", func(t *testing.T) {
		listened := append(slices.Clone(roster), roster[100])
		var stored bool
		if err := database.Pool.QueryRow(ctx, apitest.FrozenStoreRoster, true, []byte(apitest.ListenerAnswer(t, listened)), testserver.DatabaseNow(t, database.Pool),
			core.RouteRosterTTL.Seconds(), core.RouteRosterSilenceTTL.Seconds(), "", "").Scan(&stored); err != nil || !stored {
			t.Fatalf("store the roster in the base build's statement text: stored %t, %v", stored, err)
		}
		kept = apitest.RequireStoredAnswer(t, database, listened, kept.SentAt)
		apitest.RequireRosterKept(t, database, kept, "a roster that lists a session twice")
	})
	warmRecovers := func(name, remove string) {
		t.Run(name, func(t *testing.T) {
			apitest.ExecAll(t, database.Pool, name, remove)
			apitest.RequireRosterEmpty(t, database, name)
			before := first.Calls.Load()
			first.Answers(t, roster)
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents?limit=1", nil, "alice")
			if got := first.Calls.Load() - before; got != 1 {
				t.Errorf("the same warm server made %d listener calls after %s, want 1", got, name)
			}
			if response.Code != http.StatusOK {
				t.Errorf("GET /api/v2/agents after %s: status %d: %s, want 200", name, response.Code, response.Body.String())
			}
			kept = apitest.RequireStoredAnswer(t, database, roster, kept.SentAt)
			apitest.RequireRosterKept(t, database, kept, "the same warm server's recovery after "+name)
		})
	}
	warmRecovers("a delete of the roster row, read by a warm process", `delete from route_roster`)
	t.Run("a delete of the roster row", func(t *testing.T) {
		apitest.ExecAll(t, database.Pool, "delete the roster row", `delete from route_roster`)
		kept = apitest.StoredRoster{}
		apitest.RequireRosterEmpty(t, database, "a delete of the roster row")
	})
	third := testserver.NewRosterListener(t)
	newHandler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, EnvoyURL: third.Url})
	answered("a new process's first store after the delete", third, newHandler, roster)
	warmRecovers("a truncate of the roster row, read by a warm process", `truncate route_roster cascade`)
}

func fillAgentProjection(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.FillAgentProjection(context.Background()); err != nil {
		t.Fatalf("run the boot's fill of the agents projection: %v", err)
	}
}

func storeRosterBeforeItsTrigger(t *testing.T, database *store.Store, answered bool, roster []envoy.Session) time.Time {
	t.Helper()
	sessions, reason := []byte("[]"), model.RouteReasonUnreachable
	if answered {
		sessions, reason = []byte(apitest.ListenerAnswer(t, roster)), ""
	}
	sent := testserver.DatabaseNow(t, database.Pool)
	tx := apitest.BeginRowTx(t, database)
	apitest.ExecAll(t, tx, "turn the roster's trigger off", `alter table route_roster disable trigger agent_roster_kept`)
	var stored bool
	if err := tx.QueryRow(context.Background(), apitest.FrozenStoreRoster, answered, sessions, sent,
		core.RouteRosterTTL.Seconds(), core.RouteRosterSilenceTTL.Seconds(), reason, "").Scan(&stored); err != nil || !stored {
		t.Fatalf("store the roster (answered %t) with its trigger off: stored %t, %v", answered, stored, err)
	}
	apitest.ExecAll(t, tx, "turn the roster's trigger on", `alter table route_roster enable trigger agent_roster_kept`)
	apitest.CommitTx(t, tx, "the roster stored with its trigger off")
	return sent
}

func rosterStateVersion(t *testing.T, database *store.Store) string {
	t.Helper()
	var version string
	if err := database.Pool.QueryRow(context.Background(), `select xmin::text from agent_roster_state`).Scan(&version); err != nil {
		t.Fatalf("read agent_roster_state's row version: %v", err)
	}
	return version
}

func fillBehind(t *testing.T, database *store.Store, holder pgx.Tx) (uint32, <-chan error) {
	t.Helper()
	ctx := context.Background()
	filled := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		_, err := database.FillAgentProjection(ctx)
		filled <- err
	}()
	testcleanup.Add(t, func() {
		_ = holder.Rollback(ctx)
		testwait.Receive(t, "the boot's fill to return before its database goes", returned)
	})
	type reading struct {
		Running []uint32
		Queued  uint32
	}
	var answer error
	answered := false
	queued := testwait.Until(t, "the boot's copy of the roster to queue behind the held transaction, or the fill to answer (the sessions running the copy)", func() (reading, bool) {
		select {
		case answer = <-filled:
			answered = true
			return reading{}, true
		default:
		}
		rows, err := database.Pool.Query(ctx, `select pid from pg_stat_activity where datname = current_database() and query = 'select agent_roster_fill()'`)
		if err != nil {
			t.Fatalf("read the sessions copying the roster: %v", err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("read the sessions copying the roster: %v", err)
		}
		for _, pid := range pids {
			behind, err := storetest.QueuedBehind(ctx, holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if behind {
				return reading{Running: pids, Queued: pid}, true
			}
		}
		return reading{Running: pids}, false
	}).Queued
	if answered {
		t.Fatalf("the boot's fill answered (%v) without queuing behind the held transaction: it raced nothing", answer)
	}
	return queued, filled
}

// TestTheBootsFillKeepsTheRosterStoredBeforeTheTrigger: over a roster row stored before the
// trigger on route_roster existed, the boot's fill (store.FillAgentProjection) makes agent_roster
// that row's sessions and agent_roster_state its sent_at and the number of those sessions; over no
// roster row, or a silence, it keeps nothing; and a second run writes nothing. A newer store races
// the fill in both orders: when the store holds the roster row as the fill starts, and when the
// fill holds the roster row as the store starts. In each, both tables hold the newer roster and its
// count once both have ended, never the older roster the fill found.
func TestTheBootsFillKeepsTheRosterStoredBeforeTheTrigger(t *testing.T) {
	t.Parallel()
	t.Run("no roster, a silence, an answer and a second run, in turn", func(t *testing.T) {
		t.Parallel()
		database, corpus := apitest.RosterTemplate.Open(t)
		apitest.DeleteStoredRoster(t, database)
		t.Run("no roster stored", func(t *testing.T) {
			fillAgentProjection(t, database)
			apitest.RequireRosterEmpty(t, database, "the boot's fill over no stored roster")
		})
		var silenceSent time.Time
		t.Run("a silence stored before the trigger", func(t *testing.T) {
			silenceSent = storeRosterBeforeItsTrigger(t, database, false, nil)
			fillAgentProjection(t, database)
			apitest.RequireRosterEmpty(t, database, "the boot's fill over a silence stored before the trigger")
		})
		var kept apitest.StoredRoster
		t.Run("an answer stored before the trigger", func(t *testing.T) {
			storeRosterBeforeItsTrigger(t, database, true, corpus.Sessions)
			kept = apitest.RequireStoredAnswer(t, database, corpus.Sessions, silenceSent)
			apitest.RequireRosterEmpty(t, database, "an answer stored with the trigger off")
			fillAgentProjection(t, database)
			apitest.RequireRosterKept(t, database, kept, "the boot's fill over an answer stored before the trigger")
		})
		t.Run("a second run of the fill", func(t *testing.T) {
			before := rosterStateVersion(t, database)
			fillAgentProjection(t, database)
			apitest.RequireRosterKept(t, database, kept, "a second run of the boot's fill")
			if after := rosterStateVersion(t, database); after != before {
				t.Fatalf("a second run of the boot's fill wrote agent_roster_state again (row version %s, was %s), want no write: it already holds the stored roster", after, before)
			}
		})
	})
	t.Run("a newer store holding the roster row as the fill starts", func(t *testing.T) {
		t.Parallel()
		database, corpus := apitest.RosterTemplate.Open(t)
		apitest.DeleteStoredRoster(t, database)
		olderSent := storeRosterBeforeItsTrigger(t, database, true, corpus.Sessions)
		newer := apitest.ChangedRoster(corpus.Sessions, "newer")
		holder := apitest.BeginRowTx(t, database)
		var stored bool
		if err := holder.QueryRow(context.Background(), core.StoreRouteRosterQueryForTest, true, []byte(apitest.ListenerAnswer(t, newer)), olderSent.Add(time.Second),
			core.RouteRosterTTL.Seconds(), core.RouteRosterSilenceTTL.Seconds(), "", "").Scan(&stored); err != nil || !stored {
			t.Fatalf("store the newer roster in the held transaction: stored %t, %v", stored, err)
		}
		_, filled := fillBehind(t, database, holder)
		apitest.CommitTx(t, holder, "the newer store")
		if err := testwait.Receive(t, "the boot's fill that waited for the newer store", filled); err != nil {
			t.Fatalf("run the boot's fill of the agents projection: %v", err)
		}
		kept := apitest.RequireStoredAnswer(t, database, newer, olderSent)
		apitest.RequireRosterKept(t, database, kept, "the boot's fill that waited for a newer store")
	})
	t.Run("the fill holding the roster row as a newer store starts", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database, corpus := apitest.RosterTemplate.Open(t)
		seed := apitest.ReadStoredRoster(t, database)
		olderSent := storeRosterBeforeItsTrigger(t, database, true, apitest.ChangedRoster(corpus.Sessions, "older"))
		apitest.RequireRosterKept(t, database, seed, "an older roster stored with the trigger off over the seed's")
		newer := apitest.ChangedRoster(corpus.Sessions, "newer")
		encoded := []byte(apitest.ListenerAnswer(t, newer))
		holder := apitest.BeginRowTx(t, database)
		apitest.ExecAll(t, holder, "lock agent_roster_state's row", `select sent_at from agent_roster_state for update`)
		fillPID, filled := fillBehind(t, database, holder)
		pids := make(chan uint32, 1)
		stored := apitest.RaceBehind(t, database, holder, "the newer store", func(ctx context.Context, conn *pgx.Conn) error {
			pids <- conn.PgConn().PID()
			var ok bool
			return conn.QueryRow(ctx, core.StoreRouteRosterQueryForTest, true, encoded, olderSent.Add(time.Second),
				core.RouteRosterTTL.Seconds(), core.RouteRosterSilenceTTL.Seconds(), "", "").Scan(&ok)
		})
		storePID := testwait.Receive(t, "the newer store's backend", pids)
		var tuples []string
		var behindFill bool
		if err := holder.QueryRow(ctx, `
			select coalesce(array_agg(relation::regclass::text) filter (where locktype = 'tuple'), '{}'), $2 = any(pg_blocking_pids($1))
			from pg_locks where pid = $1`, storePID, fillPID).Scan(&tuples, &behindFill); err != nil {
			t.Fatalf("read the newer store's locks: %v", err)
		}
		if !behindFill || !slices.Equal(tuples, []string{"route_roster"}) {
			t.Errorf("the newer store waits behind the fill: %t, for rows of %v; want it to wait behind the fill for the roster row the fill holds", behindFill, tuples)
		}
		apitest.CommitTx(t, holder, "the lock on agent_roster_state's row")
		if err := testwait.Receive(t, "the boot's fill the newer store waited for", filled); err != nil {
			t.Fatalf("run the boot's fill of the agents projection: %v", err)
		}
		if err := testwait.Receive(t, "the newer store that waited for the fill", stored); err != nil {
			t.Fatalf("store the newer roster: %v", err)
		}
		kept := apitest.RequireStoredAnswer(t, database, newer, olderSent)
		apitest.RequireRosterKept(t, database, kept, "a newer store that waited for the boot's fill")
	})
}
