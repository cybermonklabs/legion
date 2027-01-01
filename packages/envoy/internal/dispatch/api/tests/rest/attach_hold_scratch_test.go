//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestScratchWhoWaitsWhileAProjectIsAttached(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-attach", 20)
	turnProject(t, process.handler, "OWN")
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	turnProject(t, process.handler, "TEST")
	rows, _ := database.Pool.Query(ctx, `select inhrelid::regclass::text from pg_inherits where inhparent = 'public.meaning_vectors'::regclass`)
	parts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	t.Logf("WHO partitions %v %v", parts, err)
	const vector = `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select 'issue', $1, 'text', 'h', 'h', 'm', array_fill(0.1::real, array[1536])::vector, now(), array['b1'], $2
		on conflict (kind, id) do update set embedding = array_fill(0.2::real, array[1536])::vector, model = excluded.model || 'x'`
	modes := []struct {
		name       string
		lock, part bool
	}{{"the project's lock alone", true, false}, {"the default partition alone", false, true}, {"both", true, true}}
	for round, mode := range modes {
		issue := turnIssue(t, process.handler, "TEST", fmt.Sprintf("Busy %d", round), "alpha\n\nbeta\n")
		second := turnIssue(t, process.handler, "TEST", fmt.Sprintf("Second %d", round), "alpha\n")
		own := turnIssue(t, process.handler, "OWN", fmt.Sprintf("Own %d", round), "alpha\n")
		paper := turnIssueDocument(t, process.handler, issue.Key, "paper.md", "one\n\ntwo\n")
		loose := apitest.DecodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, apitest.Created(t, "a document of the project", apitest.DispatchRequest(t, process.handler, http.MethodPost, "/api/v1/projects/TEST/artifacts",
			map[string]any{"name": fmt.Sprintf("loose%d.md", round), "content": "one\n\ntwo\n"}, "alice"))).Artifact.ID
		hold, err := database.Pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, setting := range []string{"idle_in_transaction_session_timeout", "transaction_timeout", "statement_timeout"} {
			if _, err := hold.Exec(ctx, `select set_config($1, '0', true)`, setting); err != nil {
				t.Fatal(err)
			}
		}
		if mode.lock {
			if err := store.LockOwner(ctx, hold, store.ProjectOwner("TEST")); err != nil {
				t.Fatal(err)
			}
		}
		if mode.part {
			for _, statement := range []string{
				`lock table public.meaning_vectors_default in share update exclusive mode`,
				`lock table public.meaning_vectors in share update exclusive mode`,
				`lock table public.meaning_vectors_default in access exclusive mode`,
			} {
				if _, err := hold.Exec(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
		}
		patch := func(name, target string, body map[string]any) turnRequest {
			return turnRequest{name: name, method: http.MethodPatch, target: target, body: body}
		}
		get := func(name, target string) turnRequest {
			return turnRequest{name: name, method: http.MethodGet, target: target}
		}
		requests := []turnRequest{
			turnComment(issue.Key, "comment on an issue"),
			turnMessage(issue.Key, "message on an issue"),
			turnAsk(issue.Key, "ask on an issue"),
			turnDocumentComment(loose, "comment on a document of the project"),
			turnEdit(loose, "two"),
			turnEdit(paper, "two"),
			turnUpload("/api/v1/issues/"+issue.Key, "more.md", "text\n"),
			patch("title of an issue", "/api/v1/issues/"+issue.Key, map[string]any{"title": "Renamed"}),
			patch("status of an issue", "/api/v1/issues/"+issue.Key, map[string]any{"status": "in_progress"}),
			patch("board move", "/api/v1/issues/"+second.Key, map[string]any{"rank": map[string]any{"before": issue.Key}}),
			{name: "create an issue", method: http.MethodPost, target: "/api/v1/issues", body: map[string]any{"project": "TEST", "title": "New " + mode.name, "force": true}},
			{name: "create an issue of another project", method: http.MethodPost, target: "/api/v1/issues", body: map[string]any{"project": "OWN", "title": "New " + mode.name, "force": true}},
			{name: "snooze an issue", method: http.MethodPut, target: "/api/v1/me/issues/" + issue.Key + "/state", body: map[string]any{"snoozed_until": time.Now().Add(time.Hour)}},
			{name: "default repository of the project", method: http.MethodPut, target: "/api/v1/projects/TEST/default-repository", body: map[string]any{"repo": "sjawhar/envoy"}},
			get("read an issue", "/api/v1/issues/"+issue.Key),
			get("list the project's issues", "/api/v1/issues?project=TEST"),
			get("search in the project", "/api/v1/search?q=alpha&project=TEST"),
			get("search in all projects", "/api/v1/search?q=alpha"),
		}
		for _, request := range requests {
			began := time.Now()
			call := process.send(t, request)
			select {
			case <-call.done:
				answer := call.answer()
				t.Logf("WHO %s | %s | answered in %d ms | %.90s", mode.name, request.name, time.Since(began).Milliseconds(), answer)
			case <-time.After(3 * time.Second):
				t.Logf("WHO %s | %s | WAITS", mode.name, request.name)
			}
		}
		for _, one := range []struct {
			name, sql string
			args      []any
		}{
			{"store a vector of the project", vector, []any{issue.Key, "TEST"}},
			{"store a vector of a project with its own partition", vector, []any{own.Key, "OWN"}},
			{"read the vectors of a project with its own partition", `select count(*) from public.meaning_vectors where project_key = 'OWN'`, nil},
			{"read the vectors of all projects", `select count(*) from public.meaning_vectors`, nil},
			{"read the vectors of the project", `select count(*) from public.meaning_vectors where project_key = 'TEST'`, nil},
		} {
			err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local lock_timeout = '2s'`); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, one.sql, one.args...)
				return err
			})
			t.Logf("WHO %s | %s | %v", mode.name, one.name, err)
		}
		var held bool
		if err := hold.QueryRow(ctx, `select true`).Scan(&held); err != nil {
			t.Fatalf("the hold ended early: %v", err)
		}
		t.Logf("WHO %s | the hold stood to the end | %v", mode.name, held)
		if err := hold.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
