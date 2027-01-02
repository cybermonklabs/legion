//go:build testhooks

package delivery_test

import (
	"cmp"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type windowAttempt struct {
	id, slot, task, team, role string
	bound, restarted           bool
	started                    time.Time
	ended                      *time.Time
}

type windowSlot struct {
	key, task string
	closed    *time.Time
	cancelled bool
}

type windowStep struct {
	id, task, role, team string
	place                int
	start, end           time.Time
}

type windowIssue struct {
	key      string
	number   int
	done     bool
	closed   time.Time
	slots    []windowSlot
	attempts []windowAttempt
	steps    []windowStep
}

type windowFixture struct {
	rng    *rand.Rand
	asOf   time.Time
	issues []*windowIssue
}

const (
	finishedWindowTasks  = 200
	finishedWindowIssues = 800
)

func (w *windowFixture) addIssue(done bool, closed time.Time) *windowIssue {
	number := len(w.issues) + 1
	issue := &windowIssue{key: fmt.Sprintf("WIN-%d", number), number: number, done: done, closed: closed}
	w.issues = append(w.issues, issue)
	return issue
}

func (w *windowFixture) uuid() string {
	return fmt.Sprintf("%08x-%04x-4%03x-8%03x-%012x", w.rng.Uint32(), w.rng.Uint32()&0xffff, w.rng.Uint32()&0xfff,
		w.rng.Uint32()&0xfff, w.rng.Uint64()&0xffffffffffff)
}

func (w *windowFixture) nativeAttempt(slot windowSlot, team string, started time.Time) windowAttempt {
	return windowAttempt{
		id: w.uuid(), slot: slot.key, task: slot.task, team: team, role: "implementer",
		bound: true, started: started, ended: new(started.Add(time.Hour)),
	}
}

func (w *windowFixture) closedNativeSlot(issue *windowIssue, key, task, team string, closed time.Time) windowSlot {
	slot := windowSlot{key: key, task: task, closed: &closed}
	issue.slots = append(issue.slots, slot)
	issue.attempts = append(issue.attempts, w.nativeAttempt(slot, team, issue.closed.Add(-48*time.Hour)))
	return slot
}

func (w *windowFixture) nativeTask(issue *windowIssue, task string, runs int) {
	key, anchor := task, issue.closed
	for restart := range 2 {
		slot := windowSlot{key: key, task: task}
		if w.rng.IntN(4) != 0 {
			slot.closed = new(anchor.Add(-time.Duration(w.rng.IntN(4)) * time.Hour))
		}
		issue.slots = append(issue.slots, slot)
		for range runs {
			started := anchor.Add(-time.Duration(1+w.rng.IntN(30)) * time.Hour)
			a := w.nativeAttempt(slot, "WIN", started)
			a.role = []string{"implementer", "reviewer", "tester"}[w.rng.IntN(3)]
			if w.rng.IntN(4) == 0 {
				a.team = "HIDE"
			}
			issue.attempts = append(issue.attempts, a)
		}
		if restart == 1 || w.rng.IntN(5) != 0 {
			break
		}
		key, anchor = task+"@2", anchor.Add(time.Duration(1+w.rng.IntN(3))*time.Hour)
		runs = 1 + w.rng.IntN(2)
	}
}

func (w *windowFixture) nativeEligibility(issue *windowIssue) {
	started := issue.closed.Add(-3 * time.Hour)
	closed := issue.closed.Add(-time.Hour)
	future := w.asOf.Add(time.Hour)
	for _, task := range []string{"cancelled", "unbound", "restarted", "retro", "future-start", "future-close", "open-slot"} {
		slot := windowSlot{key: task, task: task, closed: &closed}
		a := w.nativeAttempt(slot, "WIN", started)
		switch task {
		case "cancelled":
			slot.cancelled = true
		case "unbound":
			a.bound = false
		case "restarted":
			a.restarted = true
		case "retro":
			slot.key = "generated/retro/1/native"
			a.slot, a.role = slot.key, "retro"
		case "future-start":
			a.started, a.ended = future, new(future.Add(time.Hour))
		case "future-close":
			slot.closed = &future
		case "open-slot":
			slot.closed, a.ended = nil, nil
		}
		issue.slots = append(issue.slots, slot)
		issue.attempts = append(issue.attempts, a)
	}
}

func (w *windowFixture) positionalTask(issue *windowIssue, task, team string, steps int) {
	roles := []string{"implementer", "tester", "reviewer"}
	for p := range steps {
		start := issue.closed.Add(-time.Duration(2+w.rng.IntN(30)) * time.Hour)
		issue.steps = append(issue.steps, windowStep{
			task: task, role: roles[w.rng.IntN(len(roles))], team: team, place: p + 1, start: start, end: start.Add(time.Hour),
		})
	}
}

func (w *windowFixture) mixedSources() {
	open := w.addIssue(false, w.asOf)
	future := w.addIssue(true, w.asOf.Add(time.Hour))
	for _, issue := range []*windowIssue{open, future} {
		w.closedNativeSlot(issue, "native", "native", "WIN", w.asOf)
		w.positionalTask(issue, "positional", "WIN", 1)
	}

	first := w.addIssue(true, w.asOf.Add(-time.Hour))
	tied := w.addIssue(true, first.closed)
	crowded := w.closedNativeSlot(first, "native", "native", "WIN", first.closed.Add(-3*time.Hour))
	for range 201 {
		first.attempts = append(first.attempts, w.nativeAttempt(crowded, "HIDE", first.closed.Add(-5*time.Hour)))
	}
	w.closedNativeSlot(first, "shared", "shared", "WIN", first.closed.Add(-2*time.Hour))
	w.closedNativeSlot(first, "shared@2", "shared", "HIDE", w.asOf)
	w.closedNativeSlot(first, "private", "private", "HIDE", first.closed)
	w.positionalTask(first, "shared", "WIN", 1)
	w.positionalTask(first, "hidden-positional", "HIDE", 1)
	w.nativeEligibility(first)
	w.positionalTask(tied, "positional", "WIN", 1)
	w.closedNativeSlot(tied, "recorded-elsewhere", "recorded-elsewhere", "WIN", tied.closed)
	w.positionalTask(open, "elsewhere", "HIDE", 1)
	open.steps[len(open.steps)-1].id = tied.attempts[0].id
	for _, writer := range []string{"WIN", "HIDE"} {
		task := "recorded-by-" + writer
		w.closedNativeSlot(tied, "attempt-"+task, "attempt-"+task, "WIN", tied.closed.Add(-2*time.Hour))
		w.positionalTask(tied, task, writer, 1)
		tied.steps[len(tied.steps)-1].id = tied.attempts[len(tied.attempts)-1].id
	}

	for range 30 {
		issue := w.addIssue(w.rng.IntN(5) != 0, w.asOf.Add(-time.Duration(2+w.rng.IntN(4))*time.Hour))
		source := w.rng.IntN(3)
		for _, task := range []string{"work", "work2", "check"}[:1+w.rng.IntN(3)] {
			if source != 0 {
				w.nativeTask(issue, task, 1+w.rng.IntN(3))
			}
			if source != 1 {
				w.positionalTask(issue, task, "WIN", 1+w.rng.IntN(4))
			}
		}
	}

	large := w.addIssue(true, w.asOf.Add(-8*time.Hour))
	for i := range finishedWindowIssues + 1 {
		task := fmt.Sprintf("t%03d-native", i)
		w.closedNativeSlot(large, task, task, "WIN", large.closed.Add(-time.Hour))
		if i < 101 {
			w.positionalTask(large, fmt.Sprintf("t%03d-positional", i), "WIN", 8)
		}
	}
}

func (w *windowFixture) issueLimit() {
	boundaryClose := w.asOf.Add(-time.Hour)
	first := w.addIssue(true, w.asOf)
	w.closedNativeSlot(first, "hidden", "hidden", "HIDE", first.closed)
	outside := w.addIssue(true, boundaryClose)
	for range 7 {
		w.addIssue(true, w.asOf)
	}
	inside := w.addIssue(true, boundaryClose)
	for len(w.issues) < finishedWindowIssues+1 {
		w.addIssue(true, w.asOf)
	}
	w.closedNativeSlot(outside, "native", "native", "WIN", boundaryClose)
	w.positionalTask(inside, "positional", "WIN", 1)
}

func (w *windowFixture) seed(t *testing.T, q *store.Pool) {
	t.Helper()
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := q.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	exec(`insert into projects (key, name, visibility, default_assignee) values ('WIN', 'Window', 'public', 'alice'), ('HIDE', 'Hidden team', 'private', 'alice')`)
	batch := &pgx.Batch{}
	for _, is := range w.issues {
		if is.done {
			batch.Queue(`insert into issues (key, project_key, number, title, status, closed_at, rank, created_by)
				values ($1, 'WIN', $2, 't', 'done', $3, $4, '{"kind":"user","id":"alice"}')`, is.key, is.number, is.closed, fmt.Sprintf("Z%d", is.number))
		} else {
			batch.Queue(`insert into issues (key, project_key, number, title, rank, created_by)
				values ($1, 'WIN', $2, 't', $3, '{"kind":"user","id":"alice"}')`, is.key, is.number, fmt.Sprintf("Z%d", is.number))
		}
		for _, s := range is.slots {
			batch.Queue(`insert into workflow_task_slots (issue_key, task_key, task_id, closed_at, cancelled) values ($1, $2, $3, $4, $5)`,
				is.key, s.key, s.task, s.closed, s.cancelled)
		}
		for n, a := range is.attempts {
			batch.Queue(`insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
				values ($1, $2::uuid, $3, $4, gen_random_uuid(), $5, 'plan', 1, jsonb_build_object('role', $6::text), $7)`,
				is.key, a.id, a.slot, a.task, a.team, a.role, a.started)
			session := "bound"
			if !a.bound {
				session = ""
			}
			batch.Queue(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at)
				values ($1, $2::uuid, 1, $2::uuid::text, 'task', 0, $3, $4, gen_random_uuid(), $5)`, is.key, a.id, n+1, session, a.ended)
			if a.restarted {
				batch.Queue(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
					values ($1, $2::uuid, 2, $2::uuid::text, 'task', 0, $3, '', gen_random_uuid())`, is.key, a.id, len(is.attempts)+n+1)
			}
		}
		for _, st := range is.steps {
			batch.Queue(`insert into workflow_nodes (kind, id, supertag, state, visibility, attributes, made_at, made_by, source_event)
				values ('step', coalesce(nullif($8, ''), gen_random_uuid()::text), 'step', 'live', 'project',
					jsonb_build_object('issue', $1::text, 'generation', 1, 'task', $2::text, 'kind', 'step', 'step', $3::int,
						'role', $4::text, 'started_at', $5::timestamptz, 'ended_at', $6::timestamptz, 'result', 'passed'),
				$5, jsonb_build_object('kind', 'session', 'id', 'legion-daemon:' || $7::text, 'project', $7::text), 0)`,
				is.key, st.task, st.place, st.role, st.start, st.end, st.team, st.id)
		}
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatal(err)
	}
	exec(`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select n.kind, n.id, 'part_of', 'issue', n.attributes->>'issue', n.made_at, n.made_by, 0
		from workflow_nodes n where n.kind = 'step' and n.attributes->>'issue' like 'WIN-%'`)
}

func (w *windowFixture) expect(seesTeam func(string) bool) []core.FinishedTask {
	var done []*windowIssue
	for _, issue := range w.issues {
		if issue.done && !issue.closed.After(w.asOf) {
			done = append(done, issue)
		}
	}
	slices.SortFunc(done, func(a, b *windowIssue) int {
		return cmp.Or(b.closed.Compare(a.closed), cmp.Compare(a.key, b.key))
	})

	var tasks []core.FinishedTask
	for _, issue := range done[:min(len(done), finishedWindowIssues)] {
		byTask, recorded := map[string]time.Time{}, map[string]bool{}
		for _, step := range issue.steps {
			if seesTeam(step.team) {
				byTask[step.task] = issue.closed
				recorded[step.id] = step.id != ""
			}
		}
		slots := map[string]windowSlot{}
		for _, slot := range issue.slots {
			slots[slot.key] = slot
		}
		for _, a := range issue.attempts {
			if !a.bound || strings.HasPrefix(a.slot, "generated/retro/") || !seesTeam(a.team) || a.started.After(w.asOf) || recorded[a.id] {
				continue
			}
			slot := slots[a.slot]
			if slot.cancelled {
				continue
			}
			finish := issue.closed
			if slot.closed != nil && !slot.closed.After(w.asOf) {
				finish = *slot.closed
			}
			if finish.After(byTask[a.task]) {
				byTask[a.task] = finish
			}
		}
		for _, task := range slices.Sorted(maps.Keys(byTask)) {
			tasks = append(tasks, core.FinishedTask{IssueKey: issue.key, TaskKey: task, FinishedAt: byTask[task]})
			if len(tasks) == finishedWindowTasks {
				return tasks
			}
		}
	}
	return tasks
}

func sameFinishedTask(a, b core.FinishedTask) bool {
	return a.IssueKey == b.IssueKey && a.TaskKey == b.TaskKey && a.FinishedAt.Equal(b.FinishedAt)
}

func assertFinishedTaskWindow(t *testing.T, viewer string, got, want []core.FinishedTask) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("as %s, got %d rows, want %d", viewer, len(got), len(want))
	}
	for i := range min(len(got), len(want)) {
		if !sameFinishedTask(got[i], want[i]) {
			t.Errorf("as %s, row %d got %+v, want %+v", viewer, i+1, got[i], want[i])
			break
		}
	}
}

func TestFinishedTaskWindowSelectsNewestVisibleTasks(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		build func(*windowFixture)
	}{
		{"MixedSources", (*windowFixture).mixedSources},
		{"IssueLimit", (*windowFixture).issueLimit},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			q := storetest.Open(t).Pool
			w := &windowFixture{
				rng:  rand.New(rand.NewPCG(53, 5)),
				asOf: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
			}
			test.build(w)
			w.seed(t, q)
			for _, r := range []struct {
				name     string
				viewer   model.Viewer
				seesTeam func(string) bool
			}{
				{"server", *model.ServerViewer, func(string) bool { return true }},
				{"outsider", model.Viewer{Person: "outsider@example.test", Open: true, AnyPrivate: true, Sees: []string{"WIN"}}, func(team string) bool { return team == "WIN" }},
				{"member", model.Viewer{Person: "member@example.test", Open: true, AnyPrivate: true, Sees: []string{"WIN", "HIDE"}}, func(string) bool { return true }},
			} {
				want := w.expect(r.seesTeam)
				got, err := core.ReadFinishedTaskWindow(t.Context(), q, r.viewer, "WIN", w.asOf)
				if err != nil {
					t.Fatalf("as %s: %v", r.name, err)
				}
				assertFinishedTaskWindow(t, r.name, got, want)
			}
		})
	}
}

func TestFinishedTaskWindowRespectsIssueAuthorSight(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := storetest.Open(t).Pool
	asOf := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	finish := asOf.Add(-time.Hour)
	const newerPerSource = finishedWindowIssues/2 + 1
	fixture := &windowFixture{}
	addIssue := func(finishedAt time.Time, native bool) core.FinishedTask {
		issue := fixture.addIssue(true, finishedAt)
		start := finishedAt.Add(-time.Hour)
		taskKey := "positional"
		if native {
			taskKey = "native"
			issue.slots = []windowSlot{{key: taskKey, task: taskKey, closed: &finishedAt}}
			issue.attempts = []windowAttempt{{
				id: fmt.Sprintf("00000000-0000-4000-8000-%012x", issue.number), slot: taskKey, task: taskKey, team: "WIN",
				role: "implementer", bound: true, started: start, ended: &finishedAt,
			}}
		} else {
			issue.steps = []windowStep{{task: taskKey, role: "implementer", team: "WIN", place: 1, start: start, end: finishedAt}}
		}
		return core.FinishedTask{IssueKey: issue.key, TaskKey: taskKey, FinishedAt: finishedAt}
	}
	older := []core.FinishedTask{addIssue(finish, true), addIssue(finish, false)}
	newer := make([]core.FinishedTask, 0, 2*newerPerSource)
	for i := range newerPerSource {
		at := finish.Add(time.Duration(2*i+1) * time.Second)
		newer = append(newer, addIssue(at, true), addIssue(at.Add(time.Second), false))
	}
	slices.Reverse(newer)
	fixture.seed(t, q)
	tx, err := q.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var reserved []graphstore.Node
	for _, issue := range fixture.issues[len(older):] {
		reserved = append(reserved, graphstore.Node{
			Type: graphstore.TypeIssue, ID: issue.key, State: graphstore.StateLive, MadeAt: finish,
			MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
		})
	}
	if err := graphseedtest.SeedAuthorOnly(ctx, tx, reserved...); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		user string
		want []core.FinishedTask
	}{
		{"alice", newer[:finishedWindowTasks]},
		{"bob", older},
	} {
		request := httptest.NewRequestWithContext(ctx, "GET", "/", nil)
		request = core.AdmitCaller(request, core.ResolvedCaller{Actor: model.Actor{Kind: "user", ID: test.user}})
		got, err := core.ReadFinishedTaskWindow(request.Context(), tx, model.Viewer{Sees: []string{"WIN"}}, "WIN", asOf)
		if err != nil {
			t.Fatal(err)
		}
		assertFinishedTaskWindow(t, test.user, got, test.want)
	}
}
