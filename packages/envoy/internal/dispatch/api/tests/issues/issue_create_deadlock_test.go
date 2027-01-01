//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func deadlockInserts(t *testing.T, ctx context.Context, database *store.Store, table string, statements int) (tries func() int) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`
		create sequence deadlocked_inserts;
		create function deadlock_insert() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
		begin
			if nextval('deadlocked_inserts') <= %d then
				raise exception 'deadlock detected' using errcode = 'deadlock_detected';
			end if;
			return null;
		end $$;
		create trigger deadlock_insert before insert on %s for each statement execute function deadlock_insert();
	`, statements, pgx.Identifier{table}.Sanitize())); err != nil {
		t.Fatalf("deadlock the next inserts into %s: %v", table, err)
	}
	return func() int {
		t.Helper()
		var tries int
		if err := database.Pool.QueryRow(ctx, `
			select case when is_called then last_value else 0 end from deadlocked_inserts
		`).Scan(&tries); err != nil {
			t.Fatalf("count the inserts into %s: %v", table, err)
		}
		return tries
	}
}

type createdRows struct{ Issues, Documents, Events, Checks, NextNumber int }

func readCreatedRows(t *testing.T, ctx context.Context, database *store.Store, project string) createdRows {
	t.Helper()
	var rows createdRows
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from issues where project_key = $1),
			(select count(*) from artifacts where project_key = $1),
			(select count(*) from events where type = 'issue.created' and issue_key like $1 || '-%'),
			(select count(*) from near_copy_checks where project_key = $1),
			(select next_number from projects where key = $1)
	`, project).Scan(&rows.Issues, &rows.Documents, &rows.Events, &rows.Checks, &rows.NextNumber); err != nil {
		t.Fatalf("count what the creation stored in %s: %v", project, err)
	}
	return rows
}

func TestACreationThatEndsInADeadlockRunsAgainUnderItsKey(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"/api/v1/issues", "/api/v2/issues"} {
		for _, table := range []string{"issues", "events"} {
			t.Run(strings.Split(route, "/")[2]+" at "+table, func(t *testing.T) {
				t.Parallel()
				apitest.ExpectConflict(t)
				ctx := testwait.Context(t)
				handler, database := testserver.NewTestHandlerWithStore(t)
				apitest.CreateTestProject(t, handler, "MEET")
				blocker := testserver.CreateTestIssue(t, handler, "WAIT", "Comes first")
				goal := apitest.CreateTestPriority(t, handler, map[string]any{"id": "one-goal", "title": "One goal"}, "alice").ID
				tries := deadlockInserts(t, ctx, database, table, 1)
				body := map[string]any{
					"project": "MEET", "title": "Named before it exists", "spec": "What it is for.\n",
					"labels": []string{"twice", "twice"}, "advances": []string{goal, goal}, "blocked_by": []string{blocker, blocker},
				}

				created := apitest.KeyedRequest(t, handler, http.MethodPost, route, body, "alice", "press-1")
				if created.Code != http.StatusCreated {
					t.Fatalf("the creation that met a deadlock: status=%d body=%s, want 201", created.Code, created.Body.String())
				}
				if made := tries(); made < 2 {
					t.Fatalf("the creation inserted into %s %d times, want a second time after the deadlock", table, made)
				}
				want := createdRows{Issues: 1, Documents: 1, Events: 1, Checks: 1, NextNumber: 2}
				if got := readCreatedRows(t, ctx, database, "MEET"); got != want {
					t.Errorf("after the second run the project holds %+v, want %+v", got, want)
				}

				repeat := apitest.KeyedRequest(t, handler, http.MethodPost, route, body, "alice", "press-1")
				if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) || repeat.Body.String() != created.Body.String() {
					t.Errorf("a repeat under the key: status=%d replayed=%t body=%s, want the first answer %s",
						repeat.Code, apitest.Replayed(repeat), repeat.Body.String(), created.Body.String())
				}
				if got := readCreatedRows(t, ctx, database, "MEET"); got != want {
					t.Errorf("after the repeat the project holds %+v, want %+v", got, want)
				}
			})
		}
	}
}

func TestACreationWhoseEveryRunEndsInADeadlockStoresNothingAndCanBeSentAgain(t *testing.T) {
	t.Parallel()
	apitest.ExpectConflict(t)
	ctx := testwait.Context(t)
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "MEET")
	tries := deadlockInserts(t, ctx, database, "issues", core.MaxWriteAttempts)
	body := map[string]any{"project": "MEET", "title": "Named before it exists"}

	refused := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice", "press-1")
	testserver.RequireWriteConflict(t, refused, "press-1")
	if made := tries(); made != core.MaxWriteAttempts {
		t.Fatalf("the creation ran %d times, want %d", made, core.MaxWriteAttempts)
	}
	if got, want := readCreatedRows(t, ctx, database, "MEET"), (createdRows{NextNumber: 1}); got != want {
		t.Errorf("after the deadlocks the project holds %+v, want %+v", got, want)
	}

	sent := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice", "press-1")
	if sent.Code != http.StatusCreated || apitest.Replayed(sent) {
		t.Fatalf("the creation sent again under its key: status=%d replayed=%t body=%s, want it made now", sent.Code, apitest.Replayed(sent), sent.Body.String())
	}
	if got, want := readCreatedRows(t, ctx, database, "MEET"), (createdRows{Issues: 1, Documents: 1, Events: 1, Checks: 1, NextNumber: 2}); got != want {
		t.Errorf("after the creation sent again the project holds %+v, want %+v", got, want)
	}
}

func TestASaveOfLinksThatEndsInADeadlockRunsAgain(t *testing.T) {
	t.Parallel()
	apitest.ExpectConflict(t)
	ctx := testwait.Context(t)
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "MEET", "The work")
	tries := deadlockInserts(t, ctx, database, "issue_external_links", 1)
	links := []model.ExternalLink{
		{URL: "https://github.com/acme/gadgets/issues/9001", Kind: "url"}, {URL: "https://github.com/acme/gadgets/issues/9002", Kind: "url"},
	}

	saved := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"external_links": links}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("the save that met a deadlock: status=%d body=%s, want 200", saved.Code, saved.Body.String())
	}
	if made := tries(); made < 2 {
		t.Fatalf("the save inserted its links %d times, want a second time after the deadlock", made)
	}
	var stored, events int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from issue_external_links where issue_key = $1),
		(select count(*) from events where issue_key = $1 and type = 'issue.updated')`, issue).Scan(&stored, &events); err != nil {
		t.Fatal(err)
	}
	if stored != len(links) || events != 1 {
		t.Errorf("after the save %s holds %d links and %d events of the change, want %d and 1", issue, stored, events, len(links))
	}
}

const storedOnce = "a transaction that wrote committed"

// TestASaveThatRanAgainSettlesTheClaimsOfItsLastRun: a deadlock ends a save at its event, after its link had marked the pull
// request. The next run is stored, and one settlement takes the marks of that run alone. It is no stored work of the run:
// with it on the attempt, the attempt records two commits.
func TestASaveThatRanAgainSettlesTheClaimsOfItsLastRun(t *testing.T) {
	t.Parallel()
	apitest.ExpectConflict(t)
	ctx := testwait.Context(t)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{TestHooks: true})
	issue := f.Project(t, "MEET")
	f.SettleClaims(t)
	apitest.SeedExec(t, f.Database, "record each settled mark", `
		create table settled_marks (writer xid8 not null, settlement xid8 not null);
		create function record_settled_mark() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
		begin
			insert into settled_marks values (old.writer_xid, pg_current_xact_id());
			return null;
		end $$;
		create trigger record_settled_mark after delete on pull_request_item_claim_marks for each row execute function record_settled_mark()`)
	tries := deadlockInserts(t, ctx, f.Database, "events", 1)
	path := "/api/v1/issues/" + issue

	saved := f.Send(t, http.MethodPatch, path, map[string]any{"external_links": []map[string]string{{"url": "https://github.com/acme/twice/pull/91"}}}, apitest.AccessOwner)
	if saved.Code != http.StatusOK {
		t.Fatalf("the save that met a deadlock: status=%d body=%s, want 200", saved.Code, saved.Body.String())
	}
	if made := tries(); made < 2 {
		t.Fatalf("the save stored its event %d times, want a second time after the deadlock", made)
	}
	attempts := testserver.AttemptsOf(t, f.Handler, http.MethodPatch, path)
	if len(attempts) != 2 || len(attempts[0].Refusals) != 1 || len(attempts[0].Durable) != 0 || len(attempts[1].Refusals) != 0 || !slices.Equal(attempts[1].Durable, []string{storedOnce}) {
		t.Errorf("the save's attempts are %+v, want one that a deadlock ended and one that stored once", attempts)
	}
	var writers, settlements int
	if err := f.Database.Pool.QueryRow(ctx, `select count(distinct writer), count(distinct settlement) from settled_marks`).Scan(&writers, &settlements); err != nil {
		t.Fatal(err)
	}
	if left := itemClaimMarksLeft(t, f.Database); writers != 1 || settlements != 1 || left != 0 {
		t.Errorf("%d settlements took the marks of %d writers and left %d, want one settlement of the last run's marks", settlements, writers, left)
	}
}

// TestADeadlockOfASettlementChangesNothingForItsSave: the settlement that follows a stored save ends in a deadlock. The save
// is answered as stored and runs once, and its marks wait for the worker. Recorded on the save's attempt, the deadlock would
// count as one of the save.
func TestADeadlockOfASettlementChangesNothingForItsSave(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{TestHooks: true})
	issue := f.Project(t, "MEET")
	f.SettleClaims(t)
	apitest.SeedExec(t, f.Database, "end each settlement in a deadlock", `
		create function deadlock_settlement() returns trigger language plpgsql as $$
		begin
			raise exception 'deadlock detected' using errcode = 'deadlock_detected';
		end $$;
		create trigger deadlock_settlement before delete on pull_request_item_claim_marks for each row execute function deadlock_settlement()`)
	path := "/api/v1/issues/" + issue

	saved := f.Send(t, http.MethodPatch, path, map[string]any{"external_links": []map[string]string{{"url": "https://github.com/acme/twice/pull/91"}}}, apitest.AccessOwner)
	if saved.Code != http.StatusOK {
		t.Fatalf("the save whose settlement met a deadlock: status=%d body=%s, want 200", saved.Code, saved.Body.String())
	}
	attempts := testserver.AttemptsOf(t, f.Handler, http.MethodPatch, path)
	if len(attempts) != 1 || len(attempts[0].Refusals) != 0 || !slices.Equal(attempts[0].Durable, []string{storedOnce}) {
		t.Errorf("the save's attempts are %+v, want one that stored once and met no conflict", attempts)
	}
	var events int
	if err := f.Database.Pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = 'issue.updated'`, issue).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if left := itemClaimMarksLeft(t, f.Database); events != 1 || left == 0 {
		t.Errorf("after the save %s has %d events of the change and %d marks, want one event and the marks kept for the worker", issue, events, left)
	}
}
