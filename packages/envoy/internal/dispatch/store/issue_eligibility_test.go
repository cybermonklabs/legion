package store_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	eligibilitySeededAt = "2026-12-01T00:00:00Z"
	eligibilityCut      = "2026-12-02T00:00:00Z"
)

type eligibilityRig struct {
	database         *store.Store
	request          *store.Pool
	outsider, member context.Context
	issues, waiting  int
}

func newEligibilityRig(t *testing.T) *eligibilityRig {
	t.Helper()
	rig := &eligibilityRig{database: store.OpenLatestMigratedTestStore(t)}
	rig.exec(t, "seed the projects", `insert into projects (key, name, default_assignee, visibility) values
		('PUB', 'Public', 'alice@example.com', 'public'), ('PRIV', 'Private', 'alice@example.com', 'private')`)
	rig.openRequests(t)
	rig.outsider = store.WithViewer(t.Context(), store.Viewer{Person: "outsider@example.com", Sees: []string{"PUB"}})
	rig.member = store.WithViewer(t.Context(), store.Viewer{Person: "member@example.com", Sees: []string{"PRIV", "PUB"}})
	return rig
}

func (rig *eligibilityRig) openRequests(t *testing.T) {
	t.Helper()
	var err error
	if rig.request, err = store.OpenRequestPool(t.Context(), rig.database.Pool); err != nil {
		t.Fatal(err)
	}
}

func (rig *eligibilityRig) exec(t *testing.T, what, sql string, args ...any) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (rig *eligibilityRig) event(t *testing.T, issue string, seq int, kind string, payload map[string]any) {
	t.Helper()
	rig.exec(t, "record "+kind+" of "+issue, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ($1, $2, $3, '{"kind":"user","id":"alice"}', $4, false, $5)`, issue, seq, kind, payload, eligibilitySeededAt)
}

func (rig *eligibilityRig) issue(t *testing.T, status, parent string) string {
	t.Helper()
	rig.issues++
	key := fmt.Sprintf("PRIV-%d", rig.issues)
	rig.exec(t, "seed "+key, `insert into issues (key, project_key, number, title, status, closed_at, parent_key, last_seq, created_by, rank)
		values ($1, 'PRIV', $2, $1, $3, case when $3 = 'done' then now() end, nullif($4, ''), 2, '{"kind":"user","id":"alice"}', 'V')`, key, rig.issues, status, parent)
	state := map[string]any{"status": status}
	if parent != "" {
		state["parent"] = parent
	}
	rig.event(t, key, 2, "issue.updated", state)
	return key
}

func (rig *eligibilityRig) visible(t *testing.T) string {
	t.Helper()
	rig.waiting++
	key := fmt.Sprintf("PUB-%d", rig.waiting)
	rig.exec(t, "seed "+key, `insert into issues (key, project_key, number, title, created_by, rank) values ($1, 'PUB', $2, $1, '{"kind":"user","id":"alice"}', 'V')`, key, rig.waiting)
	return key
}

func (rig *eligibilityRig) link(t *testing.T, dependent string, blockers ...string) {
	t.Helper()
	rig.exec(t, "block "+dependent, `insert into issue_links (issue_key, kind, target_key) select $1, 'blocked_by', unnest($2::text[])`, dependent, blockers)
}

func (rig *eligibilityRig) linkAtTheCut(t *testing.T, dependent string, blockers ...string) {
	t.Helper()
	rig.event(t, dependent, 3, "issue.updated", map[string]any{"status": "todo", "blocked_by": blockers})
}

func (rig *eligibilityRig) task(t *testing.T, key, task string, merges any) {
	t.Helper()
	rig.exec(t, "seed the task "+task+" of "+key, `insert into workflow_task_slots (issue_key, task_key, task_id, merges) values ($1, 'spec#' || $2 || '@1', $2, $3)`, key, task, merges)
}

func (rig *eligibilityRig) pull(t *testing.T, key string, number int, state, head, merge string) {
	t.Helper()
	rig.exec(t, fmt.Sprintf("seed the pull request %d of %s", number, key), `insert into pull_request_heads
		(repo, number, head_sha, base_ref, state, issue_key, merge_commit_sha, pull_repository_id, pull_request_id)
		values ('acme/' || lower($1), $2::integer, $4, 'main', $3, $1, $5, $6::bigint, $6::bigint * 100 + $2::integer)`, key, number, state, head, merge, int64(rig.issues))
}

func (rig *eligibilityRig) finalized(t *testing.T, key string, number int, head, merge string) {
	t.Helper()
	rig.event(t, key, 3, "pull_request.finalized", map[string]any{"repository": "acme/" + key, "number": number, "state": "merged",
		"head": head, "merge": merge, "base": "main", "protected": true})
}

func deliverOneMerge(t *testing.T, rig *eligibilityRig, key string) {
	t.Helper()
	rig.task(t, key, "build", true)
	rig.pull(t, key, 1, "merged", "head", "merge")
	rig.exec(t, "bind the pull request of "+key, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ('acme/' || lower($1), 1, $1, 'spec#build@1')`, key)
	rig.finalized(t, key, 1, "head", "merge")
}

func deliverThroughMerges(steps int) func(*testing.T, *eligibilityRig, string) {
	return func(t *testing.T, rig *eligibilityRig, key string) {
		t.Helper()
		run := uuid.NewString()
		rig.task(t, key, "build", true)
		rig.exec(t, "attempt the task of "+key, `update workflow_task_slots set attempt = $2 where issue_key = $1`, key, run)
		rig.exec(t, "launch the task of "+key, `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ($1, $2, 1, 'build', 'task', 0, 1, 'worker', gen_random_uuid())`, key, run)
		rig.exec(t, "accept the report of "+key, `insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, pull_repository_id, pull_request_id)
			values ($1, $2, 1, 'The work.', 'pass', 'commit-0', '{}', $3::bigint, $3::bigint * 100 + 1)`, key, run, int64(rig.issues))
		commit := func(step int) string { return fmt.Sprintf("commit-%d", step) }
		for step := range steps + 1 {
			rig.pull(t, key, step+1, "merged", commit(step), commit(step+1))
		}
		rig.finalized(t, key, steps+1, commit(steps), commit(steps+1))
	}
}

type blockerVariant struct {
	name, status, closed        string
	child                       bool
	deliver                     func(*testing.T, *eligibilityRig, string)
	linkedLater, unlinkedLater  bool
	byStatus, counted, atTheCut bool
}

func blockerVariants() []blockerVariant {
	variants := []blockerVariant{
		{name: "done with a verified close", status: "done", closed: model.IssueCloseVerified},
		{name: "done with an ordinary close", status: "done", closed: model.IssueCloseOrdinary, counted: true, atTheCut: true},
		{name: "done with a cancelled close", status: "done", closed: model.IssueCloseCancelled, counted: true, atTheCut: true},
		{name: "done with no recorded close", status: "done"},
		{name: "its done child with a verified close", status: "done", child: true, closed: model.IssueCloseVerified},
		{name: "reopened after a verified close", status: "todo", closed: model.IssueCloseVerified, byStatus: true, counted: true, atTheCut: true},
		{name: "one delivered merge", status: "in_progress", deliver: deliverOneMerge, byStatus: true, atTheCut: true},
		{name: "its child with one delivered merge", status: "in_progress", child: true, deliver: deliverOneMerge, byStatus: true, counted: true, atTheCut: true},
		{name: "one delivered and one owed merge", status: "in_progress", deliver: func(t *testing.T, rig *eligibilityRig, key string) {
			deliverOneMerge(t, rig, key)
			rig.task(t, key, "second", true)
		}, byStatus: true, counted: true, atTheCut: true},
		{name: "one delivered merge and an unstamped task", status: "in_progress", deliver: func(t *testing.T, rig *eligibilityRig, key string) {
			deliverOneMerge(t, rig, key)
			rig.task(t, key, "second", nil)
		}, byStatus: true, counted: true, atTheCut: true},
		{name: "one delivered merge and an open pull request of no task", status: "in_progress", deliver: func(t *testing.T, rig *eligibilityRig, key string) {
			deliverOneMerge(t, rig, key)
			rig.pull(t, key, 2, "open", "other", "")
		}, byStatus: true, counted: true, atTheCut: true},
		{name: "a merge that lands through eight more", status: "in_progress", deliver: deliverThroughMerges(8), byStatus: true, atTheCut: true},
		{name: "a merge that lands through nine more", status: "in_progress", deliver: deliverThroughMerges(9), byStatus: true, counted: true, atTheCut: true},
		{name: "open, linked after the cut", status: "todo", linkedLater: true, byStatus: true, counted: true},
		{name: "open, unlinked after the cut", status: "todo", unlinkedLater: true, atTheCut: true},
	}
	for _, status := range model.IssueStatuses {
		if status != "done" {
			variants = append(variants, blockerVariant{name: "in " + status, status: status, byStatus: true, counted: true, atTheCut: true})
		}
	}
	return variants
}

func (rig *eligibilityRig) countPlannedMerges(t *testing.T, counted bool) {
	t.Helper()
	rig.exec(t, "count planned merges", fmt.Sprintf(`create or replace function issue_planned_blocker_delivery_enabled() returns boolean
		language sql immutable parallel safe as $$ select %t $$`, counted))
	rig.openRequests(t)
}

func TestWhetherAnUnseenBlockerHoldsAnIssueIsDecidedAsItsOwnerDecides(t *testing.T) {
	t.Parallel()
	rig := newEligibilityRig(t)
	variants := blockerVariants()
	waiting, blockers := make([]string, len(variants)), make([]string, len(variants))
	for index, variant := range variants {
		parent := ""
		waiting[index] = rig.visible(t)
		if variant.child {
			parent = waiting[index]
		}
		blocker := rig.issue(t, variant.status, parent)
		blockers[index] = blocker
		if variant.closed != "" {
			rig.event(t, blocker, 1, "issue.closed", map[string]any{"status": "done", "close": map[string]any{"disposition": variant.closed}})
		}
		if variant.deliver != nil {
			variant.deliver(t, rig, blocker)
		}
		if !variant.unlinkedLater {
			rig.link(t, waiting[index], blocker)
		}
		if variant.linkedLater {
			rig.linkAtTheCut(t, waiting[index])
		} else {
			rig.linkAtTheCut(t, waiting[index], blocker)
		}
	}
	var seen int
	if err := rig.request.QueryRow(rig.outsider, `select count(*) from issues where project_key = 'PRIV'`).Scan(&seen); err != nil || seen != 0 {
		t.Fatalf("the outsider sees %d blockers, want none: %v", seen, err)
	}
	cut, err := asof.ParseCut(eligibilityCut)
	if err != nil {
		t.Fatal(err)
	}
	compare := func(when string, past bool, holds func(blockerVariant) bool) {
		t.Helper()
		var at any
		bound := func(unmet string) string {
			return `select jsonb_object_agg(d.key, to_jsonb(` + unmet + `)) from issues d where d.key = any($1::text[])`
		}
		named, requested := bound(store.IssueUnmetBlockersOf("d.key")), bound(store.RequestUnmetBlockersOf("d.key", asof.CutArgument))
		if past {
			at = eligibilityCut
			for _, statement := range []*string{&named, &requested} {
				var err error
				if *statement, err = asof.Bind(*statement, cut); err != nil {
					t.Fatal(err)
				}
			}
		}
		var decided map[string]*bool
		var owner, member, outsider map[string][]*string
		read := func(who string, row pgx.Row, into any) {
			t.Helper()
			if err := row.Scan(into); err != nil {
				t.Fatalf("%s, as %s: %v", when, who, err)
			}
		}
		read("the owner", rig.database.Pool.QueryRow(t.Context(), named, waiting), &owner)
		read("a member", rig.request.QueryRow(rig.member, requested, waiting), &member)
		read("an outsider", rig.request.QueryRow(rig.outsider, requested, waiting), &outsider)
		read("an outsider who asks", rig.request.QueryRow(rig.outsider, `select jsonb_object_agg(key, public.dispatch_issue_has_unmet_blocker(key, $2::timestamptz)) from unnest($1::text[]) key`,
			waiting, at), &decided)
		for index, variant := range variants {
			key, want := waiting[index], holds(variant)
			wantNamed, wantUnnamed := "[]", "[]"
			if want {
				wantNamed, wantUnnamed = "["+blockers[index]+"]", "[null]"
			}
			if got := decisionText(decided[key]); got != fmt.Sprint(want) {
				t.Errorf("%s, a hidden blocker %s holds its issue: %s, want %t", when, variant.name, got, want)
			}
			for who, answer := range map[string]struct {
				unmet []*string
				want  string
			}{"the owner": {owner[key], wantNamed}, "a member": {member[key], wantNamed}, "an outsider": {outsider[key], wantUnnamed}} {
				if got := unmetText(answer.unmet); got != answer.want {
					t.Errorf("%s, with a hidden blocker %s, %s reads the unmet blockers %s, want %s", when, variant.name, who, got, answer.want)
				}
			}
		}
	}
	thenByStatus := func(v blockerVariant) bool { return v.unlinkedLater || v.byStatus && !v.linkedLater }
	compare("now, by status alone", false, func(v blockerVariant) bool { return v.byStatus })
	rig.countPlannedMerges(t, true)
	compare("now, with planned merges", false, func(v blockerVariant) bool { return v.counted })
	rig.exec(t, "change each blocker after the cut", `update issues set status = case when status = 'done' then 'todo' else 'done' end,
		closed_at = case when status = 'done' then null else now() end, parent_key = null where project_key = 'PRIV'`)
	compare("at the cut, with planned merges", true, func(v blockerVariant) bool { return v.atTheCut })
	rig.countPlannedMerges(t, false)
	compare("at the cut, by status alone", true, thenByStatus)
}

func decisionText(decision *bool) string {
	if decision == nil {
		return "null"
	}
	return fmt.Sprint(*decision)
}

func unmetText(unmet []*string) string {
	names := make([]string, len(unmet))
	for index, key := range unmet {
		names[index] = "null"
		if key != nil {
			names[index] = *key
		}
	}
	return "[" + strings.Join(names, " ") + "]"
}

const hasUnmetBlocker = `select public.dispatch_issue_has_unmet_blocker($1, $2::timestamptz)`

func TestWhetherAnIssueIsHeldIsRefusedToACallerWhoDoesNotSeeIt(t *testing.T) {
	t.Parallel()
	rig := newEligibilityRig(t)
	held, free, hiddenHeld, hiddenFree := rig.visible(t), rig.visible(t), rig.issue(t, "todo", ""), rig.issue(t, "todo", "")
	open, done := rig.issue(t, "todo", ""), rig.issue(t, "done", "")
	for issue, blocker := range map[string]string{held: open, free: done, hiddenHeld: open, hiddenFree: done} {
		rig.link(t, issue, blocker)
		rig.linkAtTheCut(t, issue, blocker)
	}
	nobody := store.WithViewer(t.Context(), store.Viewer{})
	for _, ask := range []struct {
		name   string
		caller context.Context
		issue  string
		want   string
	}{
		{"a visible issue that is held", rig.outsider, held, "true"},
		{"a visible issue that is free", rig.outsider, free, "false"},
		{"an issue that a member sees", rig.member, hiddenHeld, "true"},
		{"a free issue that a member sees", rig.member, hiddenFree, "false"},
		{"a hidden issue that is held", rig.outsider, hiddenHeld, "null"},
		{"a hidden issue that is free", rig.outsider, hiddenFree, "null"},
		{"a hidden blocker of a visible issue", rig.outsider, open, "null"},
		{"a caller who sees no project", nobody, held, "null"},
		{"a key that no issue has", rig.outsider, "NONE-1", "null"},
	} {
		t.Run(ask.name, func(t *testing.T) {
			for at, want := range map[string]string{"": ask.want, eligibilityCut: ask.want, "2026-11-01T00:00:00Z": "null"} {
				var cut any
				if at != "" {
					cut = at
				}
				var got *bool
				if err := rig.request.QueryRow(ask.caller, hasUnmetBlocker, ask.issue, cut).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if text := decisionText(got); text != want {
					t.Errorf("whether %s is held at the time %q: %s, want %s", ask.issue, at, text, want)
				}
			}
		})
	}
	for _, issue := range []string{hiddenHeld, hiddenFree} {
		var unmet []*string
		if err := rig.request.QueryRow(rig.outsider, `select `+store.RequestUnmetBlockersOf("$1", "null"), issue).Scan(&unmet); err != nil || unmetText(unmet) != "[null]" {
			t.Errorf("the unmet blockers of %s, which the caller does not see, are %s (%v), want [null]: what is not decided holds the issue", issue, unmetText(unmet), err)
		}
	}
}

func TestARequestCannotTellWhichHiddenBlockerHoldsAnIssue(t *testing.T) {
	t.Parallel()
	worlds := map[string][]string{
		"the first blocker done and the second open": {"done", "todo"},
		"the first blocker open and the second done": {"todo", "done"},
		"both blockers open":                         {"todo", "todo"},
		"one blocker alone, open":                    {"todo"},
	}
	answers := map[string]string{}
	for name, statuses := range worlds {
		rig := newEligibilityRig(t)
		issue := rig.visible(t)
		var blockers []string
		for _, status := range statuses {
			blockers = append(blockers, rig.issue(t, status, ""))
		}
		rig.link(t, issue, blockers...)
		rig.linkAtTheCut(t, issue, blockers...)
		var told strings.Builder
		for _, asked := range []string{issue, "PRIV-1", "PRIV-2", "NONE-1"} {
			for _, cut := range []any{nil, eligibilityCut} {
				var held *bool
				if err := rig.request.QueryRow(rig.outsider, hasUnmetBlocker, asked, cut).Scan(&held); err != nil {
					t.Fatal(err)
				}
				fmt.Fprintf(&told, "%s at %v: %s; ", asked, cut, decisionText(held))
			}
		}
		var unmet []*string
		if err := rig.request.QueryRow(rig.outsider, `select `+store.RequestUnmetBlockersOf("$1", "null"), issue).Scan(&unmet); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&told, "unmet %s", unmetText(unmet))
		answers[name] = told.String()
		if !strings.HasPrefix(answers[name], issue+" at <nil>: true; ") {
			t.Errorf("with %s, a request is told %q, want its issue held", name, answers[name])
		}
	}
	for name, told := range answers {
		if other := answers["one blocker alone, open"]; told != other {
			t.Errorf("a request is told %q with %s, and %q with one blocker alone, open", told, name, other)
		}
	}
	rig := newEligibilityRig(t)
	rows, err := rig.database.Pool.Query(t.Context(), `select p.oid::regprocedure::text from pg_proc p
		where p.prosecdef and has_function_privilege($1::name, p.oid, 'execute') and (p.proname like '%blocker%' or p.prosrc like '%issue_unmet_blockers%') order by 1`, store.RequestRole)
	if err != nil {
		t.Fatal(err)
	}
	callable, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if want := []string{"dispatch_issue_has_unmet_blocker(text,timestamp with time zone)"}; err != nil || !slices.Equal(callable, want) {
		t.Errorf("a request may call %v as the owner to judge blockers (%v), want %v alone", callable, err, want)
	}
}

func TestAReadOfWhetherAnIssueIsHeldNeedsItsOwnerRule(t *testing.T) {
	t.Parallel()
	rig := newEligibilityRig(t)
	issue := rig.visible(t)
	rig.link(t, issue, rig.issue(t, "todo", ""))
	statement := `select ` + store.RequestUnmetBlockersOf("$1", "null")
	for _, declared := range []struct {
		rules   []store.OwnerRule
		refused bool
	}{{nil, true}, {[]store.OwnerRule{store.OwnerReadsIssueInheritance}, true}, {[]store.OwnerRule{store.OwnerReadsIssueEligibility}, false}} {
		ctx := store.WithOwnerRules(rig.outsider, "GET /probe", declared.rules)
		var unmet []*string
		if err := rig.request.QueryRow(ctx, statement, issue).Scan(&unmet); errors.Is(err, store.ErrOwnerRuleNotDeclared) != declared.refused || !declared.refused && (err != nil || unmetText(unmet) != "[null]") {
			t.Errorf("a route that declares %q reads %s: %v, want it refused: %t", declared.rules, unmetText(unmet), err, declared.refused)
		}
	}
}
