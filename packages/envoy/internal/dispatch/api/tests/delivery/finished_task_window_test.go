//go:build testhooks

package delivery_test

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"net/http/httptest"
	"slices"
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
	id, slot, task, team, role, roleType, kind string
	bound                                      bool
	started                                    time.Time
	ended                                      *time.Time
	inputs                                     []string
}

type windowSlot struct {
	key, task string
	closed    *time.Time
	cancelled bool
}

type windowStep struct {
	task, role string
	place      int
	start, end time.Time
}

type windowIssue struct {
	key      string
	number   int
	done     bool
	closed   time.Time
	legion   bool
	slots    []windowSlot
	attempts []windowAttempt
	steps    []windowStep
}

type windowFixture struct {
	rng    *rand.Rand
	asOf   time.Time
	issues []*windowIssue
	counts map[string]int
}

func (w *windowFixture) uuid() string {
	return fmt.Sprintf("%08x-%04x-4%03x-8%03x-%012x", w.rng.Uint32(), w.rng.Uint32()&0xffff, w.rng.Uint32()&0xfff,
		w.rng.Uint32()&0xfff, w.rng.Uint64()&0xffffffffffff)
}

func (w *windowFixture) hours(lo, hi float64) time.Duration {
	return time.Duration((lo + w.rng.Float64()*(hi-lo)) * float64(time.Hour)).Truncate(time.Second)
}

func (w *windowFixture) team() string {
	if w.rng.Float64() < 0.15 {
		w.counts["hidden attempt"]++
		return "HIDE"
	}
	return "WIN"
}

func (w *windowFixture) attempt(issue *windowIssue, slot, task, role, roleType string, started time.Time, open bool) *windowAttempt {
	a := windowAttempt{id: w.uuid(), slot: slot, task: task, team: w.team(), role: role, roleType: roleType, kind: "step",
		bound: w.rng.Float64() >= 0.07, started: started}
	if !a.bound {
		w.counts["launch without a session"]++
	}
	if !open {
		end := started.Add(w.hours(0.5, 8))
		a.ended = &end
	} else {
		w.counts["open implement run"]++
	}
	issue.attempts = append(issue.attempts, a)
	return &issue.attempts[len(issue.attempts)-1]
}

func (w *windowFixture) slot(issue *windowIssue, key, task string, closeAt time.Time, closeChance float64) {
	s := windowSlot{key: key, task: task}
	if w.rng.Float64() < closeChance {
		at := closeAt
		s.closed = &at
	}
	if w.rng.Float64() < 0.03 {
		s.cancelled = true
		w.counts["cancelled slot"]++
	}
	issue.slots = append(issue.slots, s)
}

func newWindowFixture(seed uint64, issues int, retros bool) *windowFixture {
	w := &windowFixture{rng: rand.New(rand.NewPCG(seed, 17)), asOf: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC), counts: map[string]int{}}
	base := w.asOf.Add(-40 * 24 * time.Hour)
	workRoles := [][2]string{{"implementer", ""}, {"joiner", ""}, {"builder", "implementation"}}
	checkRoles := [][2]string{{"reviewer", ""}, {"tester", ""}, {"security-reviewer", "review"}}
	for i := 1; i <= issues; i++ {
		t0 := base.Add(time.Duration(i) * 90 * time.Minute)
		is := &windowIssue{key: fmt.Sprintf("WIN-%d", i), number: i, done: w.rng.Float64() < 0.75, legion: w.rng.Float64() < 0.3}
		is.closed = t0.Add(20*time.Hour + time.Duration(i)*time.Second)
		w.issues = append(w.issues, is)
		if is.legion {
			w.counts["legion issue"]++
			work := workRoles[w.rng.IntN(len(workRoles))][0]
			if work == "builder" {
				work = "implementer"
			}
			start := t0.Add(w.hours(0, 5))
			end := start.Add(w.hours(0.5, 8))
			check := start.Add(w.hours(0.3, 9))
			is.steps = append(is.steps, windowStep{"work", work, 1, start, end}, windowStep{"work", []string{"tester", "reviewer"}[w.rng.IntN(2)], 2, check, check.Add(time.Hour)})
			if w.rng.Float64() < 0.3 {
				later := check.Add(2 * time.Hour)
				is.steps = append(is.steps, windowStep{"work", "implementer", 3, later, later.Add(time.Hour)})
			}
			continue
		}
		tasks := []string{"work"}
		if w.rng.Float64() < 0.3 {
			tasks = append(tasks, "work2")
		}
		mode := w.rng.Float64()
		var works []*windowAttempt
		for _, task := range tasks {
			w.slot(is, task, task, t0.Add(10*time.Hour+w.hours(0, 8)+time.Duration(i)*time.Second), 0.8)
			role := workRoles[w.rng.IntN(len(workRoles))]
			start := t0.Add(w.hours(0, 5))
			a := w.attempt(is, task, task, role[0], role[1], start, w.rng.Float64() < 0.04)
			works = append(works, a)
			if mode >= 0.6 && mode < 0.85 {
				c := checkRoles[w.rng.IntN(len(checkRoles))]
				w.attempt(is, task, task, c[0], c[1], start.Add(w.hours(0.3, 9)), false)
			}
		}
		if w.rng.Float64() < 0.12 {
			w.counts["restarted task"]++
			key := "work@2"
			w.slot(is, key, "work", t0.Add(19*time.Hour+w.hours(0, 0.9)+time.Duration(i)*time.Second), 0.7)
			role := workRoles[w.rng.IntN(len(workRoles))]
			works = append(works, w.attempt(is, key, "work", role[0], role[1], t0.Add(w.hours(6, 9)), false))
		}
		if mode < 0.6 {
			w.slot(is, "check", "check", t0.Add(12*time.Hour+w.hours(0, 6)+time.Duration(i)*time.Second), 0.8)
			c := checkRoles[w.rng.IntN(len(checkRoles))]
			for range 1 + map[bool]int{true: 1}[w.rng.Float64() < 0.25] {
				earliest := works[0].started
				for _, work := range works {
					if work.started.Before(earliest) {
						earliest = work.started
					}
				}
				check := w.attempt(is, "check", "check", c[0], c[1], earliest.Add(w.hours(0.3, 9)), false)
				for _, work := range works {
					if w.rng.Float64() < 0.8 {
						check.inputs = append(check.inputs, work.id)
					}
				}
			}
		}
		if retros && w.rng.Float64() < 0.5 {
			key := "generated/retro/1/default/work"
			at := t0.Add(30 * time.Hour)
			is.slots = append(is.slots, windowSlot{key: key, task: key, closed: &at})
			is.attempts = append(is.attempts, windowAttempt{id: w.uuid(), slot: key, task: key, team: "WIN", role: "retro", kind: "retro",
				bound: true, started: t0.Add(29 * time.Hour), ended: new(t0.Add(29*time.Hour + 30*time.Minute))})
			w.counts["retro"]++
		}
	}
	return w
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
			task := fmt.Sprintf(`{"role":%q}`, a.role)
			if a.roleType != "" {
				task = fmt.Sprintf(`{"role":%q,"type":%q}`, a.role, a.roleType)
			}
			batch.Queue(`insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
				values ($1, $2::uuid, $3, $4, gen_random_uuid(), $5, 'plan', 1, $6::jsonb, $7)`, is.key, a.id, a.slot, a.task, a.team, task, a.started)
			session := "bound"
			if !a.bound {
				session = ""
			}
			batch.Queue(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at)
				values ($1, $2::uuid, 1, $3, $4, 1, $5, $6, gen_random_uuid(), $7)`, is.key, a.id, a.task, a.kind, n+1, session, a.ended)
		}
		for _, a := range is.attempts {
			for _, input := range a.inputs {
				batch.Queue(`insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests) values ($1, $2::uuid, $3::uuid, true)`,
					is.key, a.id, input)
			}
		}
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatal(err)
	}
	for _, is := range w.issues {
		for _, st := range is.steps {
			exec(`insert into workflow_nodes (kind, id, supertag, state, visibility, attributes, made_at, made_by, source_event)
				values ('step', gen_random_uuid()::text, 'step', 'live', 'project',
					jsonb_build_object('issue', $1::text, 'generation', 1, 'task', $2::text, 'kind', 'step', 'step', $3::int,
						'role', $4::text, 'started_at', $5::timestamptz, 'ended_at', $6::timestamptz, 'result', 'passed'),
					$5, '{"kind":"session","id":"legion-daemon:WIN"}', 0)`, is.key, st.task, st.place, st.role, st.start, st.end)
		}
	}
	exec(`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select n.kind, n.id, 'part_of', 'issue', n.attributes->>'issue', n.made_at, n.made_by, 0
		from workflow_nodes n where n.kind = 'step' and n.attributes->>'issue' like 'WIN-%'`)
	exec(`analyze`)
}

func (w *windowFixture) expect(sees func(team string) bool, window int) []core.FinishedTask {
	slotOf := func(is *windowIssue, key string) windowSlot {
		for _, s := range is.slots {
			if s.key == key {
				return s
			}
		}
		panic(key)
	}
	var tasks []core.FinishedTask
	for _, is := range w.issues {
		if is.legion {
			if is.done && len(is.steps) > 0 {
				tasks = append(tasks, core.FinishedTask{IssueKey: is.key, TaskKey: "work", FinishedAt: is.closed})
			}
			continue
		}
		byTask := map[string]time.Time{}
		for _, a := range is.attempts {
			if !a.bound || a.kind == "retro" || !sees(a.team) || a.started.After(w.asOf) {
				continue
			}
			s := slotOf(is, a.slot)
			if s.cancelled {
				continue
			}
			var finish time.Time
			switch {
			case s.closed != nil && !s.closed.After(w.asOf):
				finish = *s.closed
			case is.done:
				finish = is.closed
			default:
				continue
			}
			if finish.After(byTask[a.task]) {
				byTask[a.task] = finish
			}
		}
		for task, finish := range byTask {
			tasks = append(tasks, core.FinishedTask{IssueKey: is.key, TaskKey: task, FinishedAt: finish})
		}
	}
	slices.SortFunc(tasks, func(a, b core.FinishedTask) int {
		return cmp.Or(b.FinishedAt.Compare(a.FinishedAt), cmp.Compare(a.IssueKey, b.IssueKey), cmp.Compare(a.TaskKey, b.TaskKey))
	})
	if len(tasks) > window {
		tasks = tasks[:window]
	}
	return tasks
}

func sameFinishedTask(a, b core.FinishedTask) bool {
	return a.IssueKey == b.IssueKey && a.TaskKey == b.TaskKey && a.FinishedAt.Equal(b.FinishedAt)
}

func TestFinishedTaskWindowSelectsNewestVisibleTasks(t *testing.T) {
	t.Parallel()
	const window = 200
	for _, c := range []struct {
		name   string
		seed   uint64
		issues int
		retros bool
	}{
		{"fewer than 200 finished tasks", 3, 100, false},
		{"fewer than 200 finished tasks, other seed", 11, 105, false},
		{"fewer than 200 finished tasks with retros", 29, 90, true},
		{"more than 200 finished tasks", 47, 500, false},
		{"more than 200 finished tasks with retros", 53, 500, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			q := storetest.Open(t).Pool
			w := newWindowFixture(c.seed, c.issues, c.retros)
			w.seed(t, q)
			t.Logf("fixture: %v", w.counts)
			for name, r := range map[string]struct {
				viewer model.Viewer
				sees   func(string) bool
			}{
				"server":   {*model.ServerViewer, func(string) bool { return true }},
				"outsider": {model.Viewer{Person: "outsider@example.test", Open: true, AnyPrivate: true, Sees: []string{"WIN"}}, func(team string) bool { return team == "WIN" }},
				"member":   {model.Viewer{Person: "member@example.test", Open: true, AnyPrivate: true, Sees: []string{"WIN", "HIDE"}}, func(string) bool { return true }},
			} {
				want := w.expect(r.sees, window)
				got, err := core.ReadFinishedTaskWindow(t.Context(), q, r.viewer, "WIN", w.asOf)
				if err != nil {
					t.Fatalf("as %s: %v", name, err)
				}
				if !slices.EqualFunc(got, want, sameFinishedTask) {
					t.Errorf("as %s, read %v, want %v", name, got, want)
				}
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
	const (
		windowSize     = 200
		newerPerSource = 201
	)
	fixture := &windowFixture{}
	addIssue := func(finishedAt time.Time, native bool) core.FinishedTask {
		number := len(fixture.issues) + 1
		issue := &windowIssue{key: fmt.Sprintf("WIN-%d", number), number: number}
		start := finishedAt.Add(-time.Hour)
		taskKey := "positional"
		if native {
			taskKey = "native"
			issue.slots = []windowSlot{{key: taskKey, task: taskKey, closed: &finishedAt}}
			issue.attempts = []windowAttempt{{
				id: fmt.Sprintf("00000000-0000-4000-8000-%012x", number), slot: taskKey, task: taskKey, team: "WIN",
				kind: "step", role: "implementer", bound: true, started: start, ended: &finishedAt,
			}}
		} else {
			issue.done, issue.closed = true, finishedAt
			issue.steps = []windowStep{{task: taskKey, role: "implementer", place: 1, start: start, end: finishedAt}}
		}
		fixture.issues = append(fixture.issues, issue)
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
	for _, issue := range fixture.issues[len(older):] {
		if err := graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
			Kind: "issue", ID: issue.key, Supertag: "issue", State: graphstore.StateLive, MadeAt: finish,
			MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		user string
		want []core.FinishedTask
	}{
		{"alice", newer[:windowSize]},
		{"bob", older},
	} {
		request := httptest.NewRequestWithContext(ctx, "GET", "/", nil)
		request = core.AdmitCaller(request, core.ResolvedCaller{Actor: model.Actor{Kind: "user", ID: test.user}})
		got, err := core.ReadFinishedTaskWindow(request.Context(), tx, model.Viewer{Sees: []string{"WIN"}}, "WIN", asOf)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.EqualFunc(got, test.want, sameFinishedTask) {
			t.Errorf("as %s, read %v, want %v", test.user, got, test.want)
		}
	}
}
