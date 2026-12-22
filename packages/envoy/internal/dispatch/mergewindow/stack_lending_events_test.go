package mergewindow_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A completed pass that changes a repository's stack lending appends one
// merge_window.stack_lending_changed on each project that names the repository (ACME, its default,
// and OTHR, by an issue's repository) and on no other (ELSE), quiet, with the whole lending it
// leaves by pull request number and no issue key; so does a process's first pass of the repository
// (told false) that leaves the lending as it was. The controls: a later pass that leaves the same
// lending appends nothing, and a pass that ends the lending appends an empty one.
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
	pass := func(lending []deliveryrank.StackLending, minutes int, told bool) int {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		appended, err := mergewindow.StoreStackLending(ctx, tx, events.NewBroker(), repo, lending, at.Add(time.Duration(minutes)*time.Minute), told)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return len(appended)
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
	// Each pass's two events share its number, and each later pass's number is greater.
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
