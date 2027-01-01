package mergewindow_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/deliveryrank"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model/payloadcases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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
		if len(appended) > 0 {
			recording := "stack_lending_changed-writer.json"
			if lending == nil {
				recording = "stack_lending_changed-writer-empty.json"
			}
			written, err := model.StackLendingChanged.Payload(appended[0])
			if err != nil {
				t.Fatal(err)
			}
			payloadcases.RequireNewest(t, pool, "../model/testdata/event_payloads/merge_window."+recording, map[string]any{
				"repo": repo, "pass": written.Pass, "pass_at": at.Add(time.Duration(minutes) * time.Minute),
			})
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
		model.StackLendingChangedEventType)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type event struct {
		project string
		at      string
		lending []model.StackLendingEdge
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
		var payload model.StackLendingChangedPayload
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
	lent := []model.StackLendingEdge{{Lower: 30, Lender: 31, Stack: 4, Trunk: "main"}}
	want := []event{{"ACME", "10:00", lent}, {"OTHR", "10:00", lent}, {"ACME", "10:06", lent}, {"OTHR", "10:06", lent},
		{"ACME", "10:10", []model.StackLendingEdge{}}, {"OTHR", "10:10", []model.StackLendingEdge{}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the stack lending events are %+v, want %+v", got, want)
	}
}
