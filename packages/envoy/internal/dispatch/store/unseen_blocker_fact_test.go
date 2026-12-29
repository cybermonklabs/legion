package store_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type unseenBlockers struct {
	database         *store.Store
	request          *store.Pool
	outsider, member context.Context
	names            map[string]string
}

func newUnseenBlockers(t *testing.T) *unseenBlockers {
	t.Helper()
	rig := &unseenBlockers{database: store.OpenLatestMigratedTestStore(t), names: map[string]string{}}
	rig.exec(t, "seed the projects", `insert into projects (key, name, default_assignee, visibility) values
		('PUB', 'Public', 'alice@example.com', 'public'), ('PRIV', 'Private', 'alice@example.com', 'private')`)
	rig.exec(t, "seed the visible issues", `insert into issues (key, project_key, number, title, created_by, rank) values
		('PUB-1', 'PUB', 1, 'Waits', '{"kind":"user","id":"alice"}', 'V'), ('PUB-2', 'PUB', 2, 'Waits for nothing', '{"kind":"user","id":"alice"}', 'W')`)
	var err error
	if rig.request, err = store.OpenRequestPool(t.Context(), rig.database.Pool); err != nil {
		t.Fatal(err)
	}
	rig.outsider = store.WithViewer(t.Context(), store.Viewer{Person: "outsider@example.com", Sees: []string{"PUB"}})
	rig.member = store.WithViewer(t.Context(), store.Viewer{Person: "member@example.com", Sees: []string{"PRIV", "PUB"}})
	return rig
}

func (rig *unseenBlockers) exec(t *testing.T, what, sql string, args ...any) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (rig *unseenBlockers) issue(t *testing.T, name, status, parent string) string {
	t.Helper()
	key := fmt.Sprintf("PRIV-%d", len(rig.names)+1)
	rig.names[key] = name
	rig.exec(t, "seed "+name, `insert into issues (key, project_key, number, title, status, closed_at, parent_key, last_seq, created_by, rank)
		values ($1, 'PRIV', $2, $1, $3, case when $3 = 'done' then now() end, nullif($4, ''), 2, '{"kind":"user","id":"alice"}', 'V')`,
		key, len(rig.names), status, parent)
	return key
}

func (rig *unseenBlockers) block(t *testing.T, dependent, blocker string) {
	t.Helper()
	rig.exec(t, "have "+blocker+" block "+dependent, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, dependent, blocker)
}

func (rig *unseenBlockers) task(t *testing.T, key, task string, merges any) {
	t.Helper()
	rig.exec(t, "seed the task "+task+" of "+rig.names[key], `insert into workflow_task_slots (issue_key, task_key, task_id, merges)
		values ($1, 'spec#' || $2 || '@1', $2, $3)`, key, task, merges)
}

func (rig *unseenBlockers) delivered(t *testing.T, name, parent string) string {
	t.Helper()
	key := rig.issue(t, name, "in_progress", parent)
	number := len(rig.names)
	rig.task(t, key, "build", true)
	rig.exec(t, "seed the merged pull request of "+name, `insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, merge_commit_sha)
		values ('acme/widgets', $1, 'head', 'main', 'merged', $2, 'merge')`, number, key)
	rig.exec(t, "bind the pull request of "+name, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		values ('acme/widgets', $1, $2, 'spec#build@1')`, number, key)
	rig.exec(t, "record the protected merge of "+name, `insert into events (issue_key, seq, type, actor, payload, notify)
		values ($1, 1, 'pull_request.finalized', '{"kind":"user","id":"alice"}', jsonb_build_object('repository', 'acme/widgets', 'number', $2::int,
			'state', 'merged', 'head', 'head', 'merge', 'merge', 'base', 'main', 'protected', true), false)`, key, number)
	return key
}

func TestTheDecisionOnAnUnseenBlockerIsTheOneItsOwnerMakes(t *testing.T) {
	t.Parallel()
	rig := newUnseenBlockers(t)
	closes := map[string]string{"no recorded close": "", "a close with no mark": `{}`}
	for _, disposition := range []string{model.IssueCloseVerified, model.IssueCloseOrdinary, model.IssueCloseCancelled} {
		closes["a close recorded "+disposition] = `{"close":{"disposition":"` + disposition + `"}}`
	}
	for _, status := range model.IssueStatuses {
		for closed, payload := range closes {
			for parent, whose := range map[string]string{"": "", "PUB-1": ", delegated by its dependent"} {
				key := rig.issue(t, "a blocker in "+status+" with "+closed+whose, status, parent)
				if payload != "" {
					rig.exec(t, "record the close of "+key, `insert into events (issue_key, seq, type, actor, payload, notify)
						values ($1, 1, 'issue.closed', '{"kind":"user","id":"alice"}', $2::jsonb, false)`, key, payload)
				}
			}
		}
	}
	holds := map[string]bool{
		rig.delivered(t, "a blocker whose merge is delivered", ""):                                         false,
		rig.delivered(t, "a blocker whose merge is delivered, delegated by its dependent", "PUB-1"):        true,
		rig.delivered(t, "a blocker with a delivered and an undelivered merge", ""):                        true,
		rig.delivered(t, "a blocker with a delivered merge and an unstamped task", ""):                     true,
		rig.delivered(t, "a blocker with a delivered merge and an open pull request that has no task", ""): true,
	}
	for key := range holds {
		switch name := rig.names[key]; {
		case strings.HasSuffix(name, "an undelivered merge"):
			rig.task(t, key, "second", true)
		case strings.HasSuffix(name, "an unstamped task"):
			rig.task(t, key, "second", nil)
		case strings.HasSuffix(name, "that has no task"):
			rig.exec(t, "open a second pull request of "+name, `insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key)
				values ('acme/widgets', 9001, 'other', 'main', 'open', $1)`, key)
		}
	}
	for key := range rig.names {
		rig.block(t, "PUB-1", key)
	}
	var seen int
	if err := rig.request.QueryRow(rig.outsider, `select count(*) from issues where project_key = 'PRIV'`).Scan(&seen); err != nil || seen != 0 {
		t.Fatalf("the outsider sees %d blockers, want none: %v", seen, err)
	}
	for _, counted := range []bool{false, true} {
		if counted {
			rig.exec(t, "count planned merges", `create or replace function issue_planned_blocker_delivery_enabled() returns boolean
				language sql immutable parallel safe as $$ select true $$`)
		}
		var owner, caller map[string]*bool
		if err := rig.database.Pool.QueryRow(t.Context(), `select jsonb_object_agg(t.key, cardinality(issue_unmet_blockers(jsonb_build_object(t.key, `+
			store.IssueBlockerFact("t", "t_delivery", "'PUB-1'")+`))) > 0)
			from issues t`+store.IssueBlockerDecisionJoin("t")+` where t.project_key = 'PRIV'`).Scan(&owner); err != nil {
			t.Fatal(err)
		}
		if err := rig.request.QueryRow(rig.outsider, `select jsonb_object_agg(l.target_key, public.dispatch_unseen_blocker_unmet(l.target_key, l.issue_key))
			from issue_links l where l.issue_key = 'PUB-1'`).Scan(&caller); err != nil {
			t.Fatal(err)
		}
		decided := map[bool]int{}
		for key, name := range rig.names {
			want, got := owner[key], caller[key]
			if want == nil || got == nil || *got != *want {
				t.Errorf("planned merges counted: %t: %s holds its dependent: %s for an outsider, and %s for the owner", counted, name, decisionText(got), decisionText(want))
				continue
			}
			decided[*want]++
			if held, planned := holds[key]; counted && planned && *want != held {
				t.Errorf("%s holds its dependent for the owner: %t, want %t", name, *want, held)
			}
		}
		if decided[true] == 0 || decided[false] == 0 {
			t.Errorf("planned merges counted: %t: the blockers are decided %v, want some that hold and some that do not", counted, decided)
		}
	}
}

func decisionText(decision *bool) string {
	if decision == nil {
		return "null"
	}
	return fmt.Sprint(*decision)
}

func TestTheDecisionOnAnUnseenBlockerIsRefusedForAnyOtherPair(t *testing.T) {
	t.Parallel()
	rig := newUnseenBlockers(t)
	open, done := rig.issue(t, "an open blocker", "todo", ""), rig.issue(t, "a done blocker", "done", "")
	hidden, unlinked := rig.issue(t, "a hidden dependent", "todo", ""), rig.issue(t, "an issue that blocks nothing", "todo", "")
	for _, dependent := range []string{"PUB-1", hidden} {
		rig.block(t, dependent, open)
		rig.block(t, dependent, done)
	}
	const read = `select public.dispatch_unseen_blocker_unmet($1, $2)`
	nobody := store.WithViewer(t.Context(), store.Viewer{})
	for _, ask := range []struct {
		name               string
		caller             context.Context
		blocker, dependent string
		want               string
	}{
		{"a linked open blocker of a visible dependent", rig.outsider, open, "PUB-1", "true"},
		{"a linked done blocker of a visible dependent", rig.outsider, done, "PUB-1", "false"},
		{"a linked open blocker for a member", rig.member, open, hidden, "true"},
		{"a linked done blocker for a member", rig.member, done, hidden, "false"},
		{"a dependent the caller does not see", rig.outsider, open, hidden, "null"},
		{"a done blocker of a dependent the caller does not see", rig.outsider, done, hidden, "null"},
		{"a caller who sees no project", nobody, open, "PUB-1", "null"},
		{"a pair with no link", rig.outsider, unlinked, "PUB-1", "null"},
		{"a visible dependent with no link", rig.outsider, open, "PUB-2", "null"},
		{"a link the other way", rig.outsider, "PUB-1", open, "null"},
		{"a guess of the blocker's key alone", rig.outsider, open, "NONE-1", "null"},
		{"a guess of a key that no issue has", rig.outsider, "NONE-1", "PUB-1", "null"},
	} {
		t.Run(ask.name, func(t *testing.T) {
			var got *bool
			if err := rig.request.QueryRow(ask.caller, read, ask.blocker, ask.dependent).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if text := decisionText(got); text != ask.want {
				t.Errorf("%s as the blocker of %s: %s, want %s", ask.blocker, ask.dependent, text, ask.want)
			}
		})
	}
	var owner *bool
	if err := rig.database.Pool.QueryRow(t.Context(), read, open, hidden).Scan(&owner); err != nil || decisionText(owner) != "true" {
		t.Errorf("the owner is told %s of %s as the blocker of %s (%v), want true", decisionText(owner), open, hidden, err)
	}
	for dependent, want := range map[string][]string{"PUB-1": {open}, hidden: {open, done}} {
		var unmet []string
		if err := rig.request.QueryRow(rig.outsider, `select `+store.RequestUnmetBlockersOf("$1", "null"), dependent).Scan(&unmet); err != nil || !slices.Equal(unmet, want) {
			t.Errorf("the unmet blockers of %s for an outsider are %v (%v), want %v: a refused decision holds the issue", dependent, unmet, err, want)
		}
	}
}
