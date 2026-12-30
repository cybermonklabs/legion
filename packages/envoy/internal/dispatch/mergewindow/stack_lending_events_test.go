package mergewindow_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAStackLendingChangeIsAnEventOfItsRepositorysProjects(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	const repo = "cybermonklabs/legion"
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, default_repo) values ('ACME', 'Acme', 'alice', 'cybermonklabs/legion')`,
		`insert into projects (key, name, default_assignee) values ('OTHR', 'Other', 'alice')`,
		`insert into projects (key, name, default_assignee, default_repo) values ('ELSE', 'Else', 'alice', 'cybermonklabs/else')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank, repo)
			values ('OTHR-1', 'OTHR', 1, 'OTHR-1', 'todo', '{"kind":"system","id":"test"}'::jsonb, 'OTHR-1', 'cybermonklabs/legion')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	lending := []deliveryrank.StackLending{{
		Issue: "ACME-1", PullRequest: deliveryrank.PullRequestRef{Repository: repo, Number: 30},
		Lender: "ACME-2", LenderPullRequest: deliveryrank.PullRequestRef{Repository: repo, Number: 31},
		Stack: deliveryrank.StackRef{Repository: repo, Number: 4, Trunk: "main"},
	}}
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	lease, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	evaluator := &mergewindow.Evaluator{Pool: pool}
	appended := func() (events int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select count(*) from events where type = $1`, mergewindow.StackLendingChangedEventType).Scan(&events); err != nil {
			t.Fatal(err)
		}
		return events
	}
	pass := func(lending []deliveryrank.StackLending, minutes int, told bool) int {
		t.Helper()
		if !told {
			evaluator = &mergewindow.Evaluator{Pool: pool}
		}
		evaluator.Clock = clocktest.New(at.Add(time.Duration(minutes) * time.Minute))
		before := appended()
		if err := mergewindow.StoreStackLending(evaluator, lease, repo, lending); err != nil {
			t.Fatal(err)
		}
		return appended() - before
	}

	if got := pass(lending, 0, false); got != 2 {
		t.Fatalf("the first pass appended %d events, want one on each of ACME and OTHR", got)
	}
	if got := pass(lending, 5, true); got != 0 {
		t.Errorf("control: a pass that leaves the same lending appended %d events, want none", got)
	}
	if got := pass(lending, 6, false); got != 2 {
		t.Errorf("a process's first pass that leaves the same lending appended %d events, want 2", got)
	}
	if got := pass(nil, 10, true); got != 2 {
		t.Errorf("a pass that ends the lending appended %d events, want 2", got)
	}

	rows, err := pool.Query(ctx, `select project_key, payload::text, notify from events where type = $1 order by id`,
		mergewindow.StackLendingChangedEventType)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type event struct {
		project string
		at      string
		lending []mergewindow.StackLendingEdge
	}
	var got []event
	var passes []int64
	for rows.Next() {
		var project, raw string
		var notify bool
		if err := rows.Scan(&project, &raw, &notify); err != nil {
			t.Fatal(err)
		}
		if notify || strings.Contains(raw, "ACME-") {
			t.Errorf("the event on %s notifies (%t) or names an issue: %s", project, notify, raw)
		}
		var payload mergewindow.StackLendingChangedPayload
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Repo != repo || payload.Lending == nil {
			t.Errorf("the event on %s is %s, want repository %s and a lending list", project, raw, repo)
		}
		got = append(got, event{project, payload.PassAt.UTC().Format("15:04"), payload.Lending})
		passes = append(passes, payload.Pass)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(passes); i += 2 {
		if passes[i] <= 0 || passes[i] != passes[i+1] || i > 0 && passes[i] <= passes[i-1] {
			t.Errorf("the passes' numbers are %v, want one number for each pass's two events, each pass's greater than the one before", passes)
			break
		}
	}
	lent := []mergewindow.StackLendingEdge{{Lower: 30, Lender: 31, Stack: 4, Trunk: "main"}}
	want := []event{{"ACME", "10:00", lent}, {"OTHR", "10:00", lent}, {"ACME", "10:06", lent}, {"OTHR", "10:06", lent},
		{"ACME", "10:10", []mergewindow.StackLendingEdge{}}, {"OTHR", "10:10", []mergewindow.StackLendingEdge{}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the stack lending events are %+v, want %+v", got, want)
	}
}

func TestAStackLendingChangeWaitsForABusyProjectWithNoConnection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const repo = "cybermonklabs/legion"
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, default_repo)
		values ('ACME', 'Acme', 'alice', $1)`, repo); err != nil {
		t.Fatal(err)
	}
	lease, err := storetest.SecondProcess(t, database).Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	evaluator := &mergewindow.Evaluator{Pool: database.Pool, Clock: clocktest.New(time.Now())}
	storetest.RequireWaitWithoutConnection(t, database, store.ProjectOwner("ACME"), "a stack lending change", func(context.Context) error {
		return mergewindow.StoreStackLending(evaluator, lease, repo, nil)
	})
	var appended int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where project_key = 'ACME' and type = $1`,
		mergewindow.StackLendingChangedEventType).Scan(&appended); err != nil || appended != 1 {
		t.Errorf("the project holds %d events of the change, %v; want 1", appended, err)
	}
}

func TestAPassThatLostItsLeaseStoresNoStackLending(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	lease, err := storetest.SecondProcess(t, database).Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if err := lease.Conn().Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	const repo = "cybermonklabs/legion"
	lending := []deliveryrank.StackLending{{
		Issue: "ACME-1", PullRequest: deliveryrank.PullRequestRef{Repository: repo, Number: 30},
		Lender: "ACME-2", LenderPullRequest: deliveryrank.PullRequestRef{Repository: repo, Number: 31},
		Stack: deliveryrank.StackRef{Repository: repo, Number: 4, Trunk: "main"},
	}}
	if err := mergewindow.StoreStackLending(&mergewindow.Evaluator{Pool: database.Pool}, lease, repo, lending); err == nil {
		t.Error("a pass whose lease's session has ended stored its stack lending")
	}
	var stored int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from merge_window_stack_lending`).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("%d rows of stack lending are stored, %v; want none", stored, err)
	}
}
