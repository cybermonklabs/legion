//go:build testhooks

package dependencies_test

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const closedIssue = `status = 'done', closed_at = now()`

// atLeastOne is a row whose serial orders commit different numbers of writes.
const atLeastOne = -1

type raceRow struct {
	name            string
	seed            dependencySeed
	writes          []func(dependencyRoles) *http.Request
	commits         int
	openUnderClosed bool
}

func (roles dependencyRoles) under(role, parent string) {
	roles.t.Helper()
	roles.set(role, `parent_key = '`+roles.key(parent)+`'`)
}

func (roles dependencyRoles) chain(name string, links int) {
	roles.t.Helper()
	parent := ""
	for depth := range links + 1 {
		role := fmt.Sprintf("%s%d", name, depth)
		roles.plant(role, parent)
		parent = role
	}
}

func (roles dependencyRoles) elsewhere(suffix string) dependencyRoles {
	roles.t.Helper()
	roles.project += suffix
	apitest.CreateTestProject(roles.t, roles.rig.Handler, roles.project)
	return roles
}

func apart(trees ...string) dependencySeed {
	return planting().then(func(roles dependencyRoles) {
		for i, tree := range trees {
			own := roles.elsewhere(string(rune('A' + i)))
			own.plant(tree+" root", "")
			own.plant(tree, tree+" root")
		}
	})
}

func ruled(roles dependencyRoles) {
	roles.t.Helper()
	rule := &api.ServerDepsForTest(roles.rig.Served).ParentStatusRule
	held := append(slices.Clone(rule.Projects), roles.project)
	slices.Sort(held)
	*rule = *core.NewParentStatusRuleForTest(core.ParentStatusRuleFieldsForTest{Projects: held})
}

func reparenting(child, parent string) func(dependencyRoles) *http.Request {
	return requesting(http.MethodPatch, "v1", child, "", func(roles dependencyRoles) map[string]any {
		if parent == "" {
			return map[string]any{"parent": nil}
		}
		return map[string]any{"parent": roles.key(parent)}
	})
}

func blocking(issue string, blockers ...string) func(dependencyRoles) *http.Request {
	return requesting(http.MethodPatch, "v1", issue, "", func(roles dependencyRoles) map[string]any {
		keys := make([]string, len(blockers))
		for i, blocker := range blockers {
			keys[i] = roles.key(blocker)
		}
		return map[string]any{"blocked_by": keys}
	})
}

func movingTo(role, status string) func(dependencyRoles) *http.Request {
	return patching("v2", role, map[string]any{"status": status})
}

func closingUnlinked(role string) func(dependencyRoles) *http.Request {
	return putting(role, map[string]any{"state": "done", "unlink_children": true})
}

func ranking(role string, priority int) func(dependencyRoles) *http.Request {
	return patching("v2", role, map[string]any{"priority": priority})
}

func childOf(parent string) func(dependencyRoles) *http.Request {
	return creating("v2", func(roles dependencyRoles) map[string]any { return map[string]any{"parent": roles.key(parent)} })
}

func planning(role string, generation int, tasks func(dependencyRoles) []map[string]any) func(dependencyRoles) *http.Request {
	return func(roles dependencyRoles) *http.Request {
		roles.t.Helper()
		return roles.planRequest(role, generation, tasks(roles)...)
	}
}

func working(id string, needs ...string) func(dependencyRoles) []map[string]any {
	return func(roles dependencyRoles) []map[string]any {
		named := make([]string, len(needs))
		for i, need := range needs {
			role, task, isTask := strings.Cut(need, "/")
			if named[i] = issueNeed(roles, role); isTask {
				named[i] = taskNeed(roles, role, task)
			}
		}
		return []map[string]any{apitest.GraphTask(id, named...)}
	}
}

func importing(role string, tasks func(dependencyRoles) []map[string]any) func(dependencyRoles) *http.Request {
	return func(roles dependencyRoles) *http.Request {
		roles.t.Helper()
		return roles.importRequest(role, tasks(roles)...)
	}
}

func endingOutage(roles dependencyRoles) *http.Request {
	return outage(roles, map[string]any{"action": "end", "item": 1, "effect": 2})
}

func (roles dependencyRoles) joinsOutage(as string) {
	roles.t.Helper()
	joined := roles.send("join the outage", outage(roles, map[string]any{
		"action": "join", "item": 1, "effect": 1, "kind": "step", "subject": roles.project + "-9/a/1/tester/1", "episode": 1,
	}))
	roles.issues[as] = apitest.DecodeBody[core.LegionOutageRecord](roles.t, joined).Issue
}

func raceRows() []raceRow {
	crossing := apart("C", "P", "M", "N").then(func(roles dependencyRoles) {
		roles.waits("C root", "N root")
		roles.waits("M root", "P root")
	})
	ringOfThree := apart("A", "B", "C").then(func(roles dependencyRoles) { roles.waits("B", "C") })
	ringOfFour := apart("A", "B", "C", "D").then(func(roles dependencyRoles) {
		roles.waits("B", "C")
		roles.waits("D", "A")
	})
	parent := func(more func(dependencyRoles)) dependencySeed {
		return planting("P", "R").then(func(roles dependencyRoles) {
			roles.set("P", `status = 'in_progress'`)
			more(roles)
		})
	}
	foreignChild := func(assignments string) func(dependencyRoles) {
		return func(roles dependencyRoles) {
			roles.elsewhere("F").plant("child", "P")
			roles.set("child", assignments)
		}
	}
	accepting := patching("v2", "P", map[string]any{"status": "retro", "refuse_open_foreign_children": true})
	createFor := func(parent string) func(dependencyRoles) *http.Request {
		return func(roles dependencyRoles) *http.Request {
			return roles.asPerson(http.MethodPost, "/api/v2/issues", map[string]any{
				"project": roles.project + "F", "title": "A child of another project", "parent": roles.key(parent), "force": true,
			})
		}
	}
	both := apart("A", "B")
	producers := apart("A", "B", "X", "Y").then(func(roles dependencyRoles) {
		for waiter, producer := range map[string]string{"A": "B", "X": "Y"} {
			made := strings.ToLower(producer) + "1"
			roles.selects(producer, apitest.GraphTask(made), apitest.GraphTask("rest"))
			roles.selects(waiter, apitest.GraphTask(strings.ToLower(waiter)+"1", taskNeed(roles, producer, made)))
			roles.send("drop the producer", roles.planRequest(producer, 2, apitest.GraphTask("rest")))
		}
	})
	restoring := func(producer, made, need string) func(dependencyRoles) *http.Request {
		return planning(producer, 3, func(roles dependencyRoles) []map[string]any {
			return append(working(made, need)(roles), apitest.GraphTask("rest"))
		})
	}
	waited := apart("A", "W").then(func(roles dependencyRoles) {
		roles.waits("W", "A")
		roles.waits("W root", "A")
	})
	closedWaiter := apart("A", "W").then(func(roles dependencyRoles) {
		roles.waits("W", "A")
		roles.set("W", closedIssue)
	})
	outageOf := apart("W").then(func(roles dependencyRoles) {
		roles.joinsOutage("A")
		roles.waits("W", "A")
	})
	return []raceRow{
		{
			name: "two reparents that close a ring", seed: crossing, commits: 1,
			writes: []func(dependencyRoles) *http.Request{reparenting("C root", "P root"), reparenting("M root", "N root")},
		},
		{
			name: "a ring through three trees", seed: ringOfThree, commits: 1,
			writes: []func(dependencyRoles) *http.Request{blocking("A", "B"), blocking("C", "A")},
		},
		{
			name: "a ring through four trees", seed: ringOfFour, commits: 1,
			writes: []func(dependencyRoles) *http.Request{blocking("A", "B"), blocking("C", "D")},
		},
		{
			name: "two reparents that together pass the depth limit", commits: 1,
			seed: planting().then(func(roles dependencyRoles) {
				roles.elsewhere("A").chain("top", 10)
				roles.elsewhere("B").chain("middle", 10)
				roles.elsewhere("C").chain("bottom", 12)
			}),
			writes: []func(dependencyRoles) *http.Request{reparenting("middle0", "top10"), reparenting("bottom0", "middle10")},
		},
		{
			name: "a reopened child beside the acceptance of its parent", seed: parent(foreignChild(closedIssue)), openUnderClosed: true, commits: atLeastOne,
			writes: []func(dependencyRoles) *http.Request{accepting, movingTo("child", "in_progress")},
		},
		{
			name: "a new child beside the acceptance of its parent", seed: parent(foreignChild(closedIssue)), openUnderClosed: true, commits: atLeastOne,
			writes: []func(dependencyRoles) *http.Request{accepting, createFor("P")},
		},
		{
			name: "a reopened child beside the close of its parent", commits: atLeastOne,
			seed: parent(func(roles dependencyRoles) {
				ruled(roles)
				roles.plant("child", "P")
				roles.set("child", closedIssue)
			}),
			writes: []func(dependencyRoles) *http.Request{movingTo("P", "done"), movingTo("child", "in_progress")},
		},
		{
			name: "a new child beside the close of its parent", seed: parent(ruled), commits: atLeastOne,
			writes: []func(dependencyRoles) *http.Request{movingTo("P", "done"), childOf("P")},
		},
		{
			name: "a priority beside a move under it", seed: apart("X", "Y"),
			writes: []func(dependencyRoles) *http.Request{ranking("X root", 2), reparenting("Y root", "X")},
		},
		{
			name: "a priority beside a move out from under it", seed: planting("X"),
			writes: []func(dependencyRoles) *http.Request{ranking("X root", 2), reparenting("X", "")},
		},
		{
			name: "a plan that needs an issue beside a link", seed: both, commits: 1,
			writes: []func(dependencyRoles) *http.Request{planning("A", 1, working("work", "B")), blocking("B", "A")},
		},
		{
			name: "two plans that need each other's issue", seed: both, commits: 1,
			writes: []func(dependencyRoles) *http.Request{planning("A", 1, working("work", "B")), planning("B", 1, working("work", "A"))},
		},
		{
			name: "two plans that need each other's task", commits: 1,
			seed: both.then(func(roles dependencyRoles) {
				roles.selects("A", apitest.GraphTask("a1"))
				roles.selects("B", apitest.GraphTask("b1"))
			}),
			writes: []func(dependencyRoles) *http.Request{planning("A", 2, working("a1", "B/b1")), planning("B", 2, working("b1", "A/a1"))},
		},
		{
			name: "a plan that needs an issue beside a move under that issue", seed: both, commits: 1,
			writes: []func(dependencyRoles) *http.Request{planning("A root", 1, working("work", "B")), reparenting("A root", "B")},
		},
		{
			name: "an import of a plan that needs an issue beside a link", seed: both, commits: 1,
			writes: []func(dependencyRoles) *http.Request{importing("B", needing("A")), blocking("A", "B")},
		},
		{
			name: "an import of a plan that binds a child beside the move of that child", commits: atLeastOne,
			seed: both.then(func(roles dependencyRoles) { roles.inProjectOf("B").plant("child", "B") }),
			writes: []func(dependencyRoles) *http.Request{
				importing("B", func(roles dependencyRoles) []map[string]any { return []map[string]any{delegated(roles)} }), reparenting("child", "A"),
			},
		},
		{
			name: "two plans that bring back the tasks that other plans need", seed: producers, commits: 1,
			writes: []func(dependencyRoles) *http.Request{restoring("B", "b1", "X/x1"), restoring("Y", "y1", "A/a1")},
		},
		{
			name: "a plan that drops a task beside a plan that needs it", commits: atLeastOne,
			seed:   both.then(func(roles dependencyRoles) { roles.selects("A", apitest.GraphTask("made"), apitest.GraphTask("rest")) }),
			writes: []func(dependencyRoles) *http.Request{planning("A", 2, working("rest")), planning("B", 1, working("work", "A/made"))},
		},
		{
			name: "a link to an issue beside a new child of that issue", seed: both,
			writes: []func(dependencyRoles) *http.Request{blocking("A", "B"), childOf("B")},
		},
		{
			name: "a create that waits on an issue beside its close", seed: planting("I"),
			writes: []func(dependencyRoles) *http.Request{
				creating("v2", func(roles dependencyRoles) map[string]any {
					return map[string]any{"needs": []string{roles.key("I")}}
				}),
				movingTo("I", "done"),
			},
		},
		{
			name: "a close beside the close of an issue that waits on it", seed: waited,
			writes: []func(dependencyRoles) *http.Request{movingTo("A", "done"), movingTo("W", "done")},
		},
		{
			name: "a close beside the priority of an issue that waits on it", seed: waited,
			writes: []func(dependencyRoles) *http.Request{movingTo("A", "done"), ranking("W", 1)},
		},
		{
			name: "a close beside the reopen of an issue that waits on it", seed: closedWaiter,
			writes: []func(dependencyRoles) *http.Request{movingTo("A", "done"), movingTo("W", "todo")},
		},
		{
			name: "a close beside a reopen below an issue that waits on it",
			seed: closedWaiter.then(func(roles dependencyRoles) {
				own := roles.inProjectOf("W")
				ruled(own)
				own.plant("below", "W")
				roles.set("below", closedIssue)
			}),
			writes: []func(dependencyRoles) *http.Request{movingTo("A", "done"), movingTo("below", "todo")},
		},
		{
			name: "a close beside the priority of an issue of another tree", seed: planting("A", "B"),
			writes: []func(dependencyRoles) *http.Request{movingTo("A", "done"), ranking("B", 0)},
		},
		{
			name: "a create under an issue that moves and closes", seed: parent(ruled), commits: atLeastOne,
			writes: []func(dependencyRoles) *http.Request{reparenting("P", "R"), movingTo("P", "done"), childOf("P")},
		},
		{
			name: "two links that close a ring below a root that moves", commits: 2,
			seed: planting("R").then(func(roles dependencyRoles) {
				roles.elsewhere("A").plant("one", "R root")
				roles.elsewhere("B").plant("two", "R root")
				roles.elsewhere("C").plant("above", "")
			}),
			writes: []func(dependencyRoles) *http.Request{blocking("one", "two"), blocking("two", "one"), reparenting("R root", "above")},
		},
		{
			name: "a fold beside a new child", commits: atLeastOne,
			seed: func(t *testing.T, rig *dependencyRig, project string) dependencyRoles {
				roles := kindNamed(t, "a fold").seed(t, rig, project)
				ruled(roles)
				return roles
			},
			writes: []func(dependencyRoles) *http.Request{
				func(roles dependencyRoles) *http.Request { return kindNamed(roles.t, "a fold").request(roles) }, childOf("issue"),
			},
		},
		{
			name: "a state write that closes an issue and unlinks its children beside a new child", commits: atLeastOne,
			seed: parent(func(roles dependencyRoles) {
				ruled(roles)
				roles.plant("child", "P")
			}),
			writes: []func(dependencyRoles) *http.Request{closingUnlinked("P"), childOf("P")},
		},
		{
			name: "a state write that unlinks a child beside a link that reads below that child",
			seed: apart("P", "A", "far").then(func(roles dependencyRoles) {
				own := roles.inProjectOf("P")
				own.plant("child", "P")
				own.plant("below", "child")
				roles.waits("below", "far")
			}),
			writes: []func(dependencyRoles) *http.Request{closingUnlinked("P"), blocking("A", "child")},
		},
		{
			name: "the end of an outage beside the priority of an issue that waits on it", seed: outageOf,
			writes: []func(dependencyRoles) *http.Request{endingOutage, ranking("W", 1)},
		},
		{
			name:   "the end of an outage beside the reopen of an issue that waits on it",
			seed:   outageOf.then(func(roles dependencyRoles) { roles.set("W", closedIssue) }),
			writes: []func(dependencyRoles) *http.Request{endingOutage, movingTo("W", "todo")},
		},
		{
			name: "the end of an outage that another project waits on beside a create there",
			seed: planting("blocker").then(func(roles dependencyRoles) {
				roles.joinsOutage("A")
				roles.elsewhere("Q").plant("W", "")
				roles.waits("W", "A")
			}),
			writes: []func(dependencyRoles) *http.Request{endingOutage, func(roles dependencyRoles) *http.Request {
				return roles.asPerson(http.MethodPost, "/api/v2/issues", map[string]any{
					"project": roles.project + "Q", "title": "A new issue of the waiting project", "needs": []string{roles.key("blocker")}, "force": true,
				})
			}},
		},
		{
			name:   "a stop beside a new issue under the stopped one",
			seed:   planting("I").then(func(roles dependencyRoles) { roles.set("I", legionRun) }),
			writes: []func(dependencyRoles) *http.Request{movingTo("I", "backlog"), childOf("I")},
		},
		{
			name: "a stop beside a move under a closed issue below it", openUnderClosed: true,
			seed: apart("I", "moved").then(func(roles dependencyRoles) {
				roles.set("I", legionRun)
				roles.inProjectOf("I").plant("below", "I")
				roles.set("below", closedIssue)
			}),
			writes: []func(dependencyRoles) *http.Request{movingTo("I", "backlog"), reparenting("moved root", "below")},
		},
		{
			name: "an admission beside the reopen of its blocker", seed: kindNamedSeed("check_admission"), commits: atLeastOne,
			writes: []func(dependencyRoles) *http.Request{kindNamedRequest("check_admission"), movingTo("blocker", "todo")},
		},
		{
			name: "an admission beside a new blocker of the same issue", commits: atLeastOne,
			seed:   kindNamedSeed("check_admission").then(func(roles dependencyRoles) { roles.plant("unmet", "") }),
			writes: []func(dependencyRoles) *http.Request{kindNamedRequest("check_admission"), blocking("issue", "blocker", "unmet")},
		},
		{
			name: "an admission beside a plan of its blocker", seed: kindNamedSeed("check_admission"), commits: atLeastOne,
			writes: []func(dependencyRoles) *http.Request{kindNamedRequest("check_admission"), planning("blocker", 1, working("work"))},
		},
		{
			name: "a verified close beside the reopen of an issue whose task its plan needs",
			seed: kindNamedSeed("a verified close").then(func(roles dependencyRoles) {
				roles.plant("needed", "")
				roles.selects("needed", apitest.GraphTask("made"))
				roles.selects("issue", apitest.GraphTask("work", taskNeed(roles, "needed", "made")))
				apitest.SeedExec(roles.t, roles.rig.Database, "bind the merged pull request to the plan's task",
					`insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
					select h.repo, h.number, s.issue_key, s.task_key from pull_request_heads h join workflow_task_slots s on s.issue_key = h.issue_key
					where h.issue_key = $1`, roles.key("issue"))
				roles.set("needed", closedIssue)
			}),
			writes: []func(dependencyRoles) *http.Request{kindNamedRequest("a verified close"), movingTo("needed", "todo")},
		},
	}
}

func kindNamedSeed(name string) dependencySeed {
	return func(t *testing.T, rig *dependencyRig, project string) dependencyRoles {
		t.Helper()
		return kindNamed(t, name).seed(t, rig, project)
	}
}

func kindNamedRequest(name string) func(dependencyRoles) *http.Request {
	return func(roles dependencyRoles) *http.Request { return kindNamed(roles.t, name).request(roles) }
}

func needing(role string) func(dependencyRoles) []map[string]any {
	return func(roles dependencyRoles) []map[string]any {
		work := apitest.GraphTask("work", issueNeed(roles, role))
		work["qualified_needs"] = []any{map[string]any{"reference": issueNeed(roles, role), "issue": roles.key(role)}}
		return []map[string]any{work}
	}
}

func permutations(n int) [][]int {
	if n == 0 {
		return [][]int{{}}
	}
	var all [][]int
	for _, rest := range permutations(n - 1) {
		for place := range n {
			all = append(all, slices.Insert(slices.Clone(rest), place, n-1))
		}
	}
	slices.SortFunc(all, slices.Compare)
	return all
}

func (w *writing) settles(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Eventually(t, "the write to wait for another write, or to answer", func() bool {
		if len(w.answer) != 0 {
			return true
		}
		var waits bool
		if err := database.Pool.QueryRow(context.Background(), `select cardinality(pg_blocking_pids($1::int)) > 0`, w.backend.Load()).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits
	})
}

func raceTogether(t *testing.T, rig *dependencyRig, requests []*http.Request) []*httptest.ResponseRecorder {
	t.Helper()
	first := start(t, rig.Handler, requests[0], appendsEvent)
	first.arrives(t)
	return raceBeside(t, rig, first, requests[1:])
}

func raceBeside(t *testing.T, rig *dependencyRig, first *writing, others []*http.Request) []*httptest.ResponseRecorder {
	t.Helper()
	writes := []*writing{first}
	for _, request := range others {
		write := start(t, rig.Handler, request, nil)
		write.settles(t, rig.Database)
		writes = append(writes, write)
	}
	answers := make([]*httptest.ResponseRecorder, len(writes))
	for i, write := range writes {
		answers[i] = write.answers(t)
	}
	return answers
}

func (roles dependencyRoles) outcome(answers []*httptest.ResponseRecorder) string {
	roles.t.Helper()
	names := map[string]string{}
	for role, key := range roles.issues {
		names[key] = role
	}
	var lines []string
	for i, answer := range answers {
		lines = append(lines, fmt.Sprintf("answer %d: %d %s", i+1, answer.Code, apitest.RefusalCode(answer.Body.Bytes())))
	}
	rows, err := roles.rig.Database.Pool.Query(roles.t.Context(), `
		with held as (select * from issues where project_key like $1 || '%')
		select 'issue ' || concat_ws(' ', key, status, 'closed', closed_at is not null, 'under', coalesce(parent_key, '-'), 'priority', priority) as line, 1 as part, 0::bigint as place from held
		union all select 'link ' || concat_ws(' ', issue_key, kind, target_key), 2, 0 from issue_links where issue_key in (select key from held)
		union all select 'plan ' || concat_ws(' ', attributes->>'issue', attributes->>'tasks'), 3, 0 from workflow_nodes
			where kind = 'plan' and attributes->>'issue' in (select key from held)
		union all select 'event ' || concat_ws(' ', issue_key, type,
			(select string_agg(field, ',' order by field) from jsonb_array_elements_text(case jsonb_typeof(payload->'changed') when 'array' then payload->'changed' else '[]' end) field),
			payload->>'status', payload->>'resolved_priority', payload->>'priority_from'), 4, seq from events where issue_key in (select key from held)
		union all select concat_ws('. ', 'order ' || replace(project_key, $1, 'P'), payload->'rank_order'->>'keys'), 5, id from events
			where project_key like $1 || '%' and type = 'project.updated' and payload->'changed' ? 'rank_order'`, roles.project)
	if err != nil {
		roles.t.Fatal(err)
	}
	type fact struct {
		line  string
		part  int
		place int64
	}
	var facts []fact
	defer rows.Close()
	for rows.Next() {
		var f fact
		if err := rows.Scan(&f.line, &f.part, &f.place); err != nil {
			roles.t.Fatal(err)
		}
		f.line = issueKeyInText.ReplaceAllStringFunc(f.line, func(key string) string {
			return cmp.Or(names[key], "new issue")
		})
		facts = append(facts, f)
	}
	if err := rows.Err(); err != nil {
		roles.t.Fatal(err)
	}
	slices.SortFunc(facts, func(a, b fact) int {
		owner := func(f fact) string { name, _, _ := strings.Cut(f.line, "."); return name }
		if a.part == b.part && a.part >= 4 {
			return cmp.Or(cmp.Compare(owner(a), owner(b)), cmp.Compare(a.place, b.place))
		}
		return cmp.Or(cmp.Compare(a.part, b.part), cmp.Compare(a.line, b.line))
	})
	for _, f := range facts {
		lines = append(lines, f.line)
	}
	return strings.Join(lines, "\n")
}

func (roles dependencyRoles) requireNoOpenIssueUnderAClosedOne() {
	roles.t.Helper()
	var open []string
	if err := roles.rig.Database.Pool.QueryRow(roles.t.Context(), `
		select coalesce(array_agg(child.key || ' under ' || parent.key), '{}') from issues child join issues parent on parent.key = child.parent_key
		where parent.project_key like $1 || '%' and parent.status = 'done' and child.status <> 'done'`, roles.project).Scan(&open); err != nil {
		roles.t.Fatal(err)
	}
	if len(open) != 0 {
		roles.t.Errorf("open issues stand under closed ones: %v", open)
	}
}

func (roles dependencyRoles) ring() []workflowstore.DependencyNode {
	roles.t.Helper()
	return apitest.RingAmong(roles.t, roles.rig.Database, slices.Sorted(maps.Values(roles.issues)))
}

func bodies(answers []*httptest.ResponseRecorder) string {
	var all strings.Builder
	for _, answer := range answers {
		fmt.Fprintf(&all, "%d %s\n", answer.Code, answer.Body)
	}
	return all.String()
}

func committed(answers []*httptest.ResponseRecorder) int {
	commits := 0
	for _, answer := range answers {
		if answer.Code/100 == 2 {
			commits++
		}
	}
	return commits
}

//nolint:paralleltest // it installs the process's default log.
func TestTwoWritesThatTogetherBreakTheGraphCommitOne(t *testing.T) {
	logged := apitest.CaptureLog(t)
	rowName := func(row raceRow) string { return row.name }
	rigs := sideBySide(t, raceRows(), rowName, func(t *testing.T, rig *dependencyRig, i int, row raceRow) {
		fixtures := 0
		plant := func() (dependencyRoles, []*http.Request) {
			fixtures++
			roles := row.seed(t, rig, fmt.Sprintf("R%dN%d", i+1, fixtures))
			requests := make([]*http.Request, len(row.writes))
			for i, write := range row.writes {
				requests[i] = write(roles)
			}
			return roles, requests
		}
		inOrder := func(order []int, answers []*httptest.ResponseRecorder) []*httptest.ResponseRecorder {
			placed := make([]*httptest.ResponseRecorder, len(answers))
			for i, write := range order {
				placed[write] = answers[i]
			}
			return placed
		}
		orders := permutations(len(row.writes))
		serial := map[string][]int{}
		for _, order := range orders {
			roles, requests := plant()
			answers := make([]*httptest.ResponseRecorder, len(order))
			for i, write := range order {
				answers[i] = rig.Serve(requests[write])
			}
			want, got := cmp.Or(row.commits, len(order)), committed(answers)
			if row.commits == atLeastOne {
				want = max(got, 1)
			}
			if got != want {
				t.Fatalf("the order %v commits %d writes, want %d:\n%s\n%s", order, got, want, roles.outcome(inOrder(order, answers)), bodies(answers))
			}
			serial[roles.outcome(inOrder(order, answers))] = order
		}
		for _, order := range orders {
			roles, requests := plant()
			ordered := make([]*http.Request, len(order))
			for i, write := range order {
				ordered[i] = requests[write]
			}
			answers := raceTogether(t, rig, ordered)
			got := roles.outcome(inOrder(order, answers))
			if _, isSerial := serial[got]; !isSerial {
				for outcome, order := range serial {
					t.Logf("the serial order %v leaves\n%s", order, outcome)
				}
				t.Errorf("the writes begun in the order %v left what no serial order leaves:\n%s\n%s", order, got, bodies(answers))
			}
			if !row.openUnderClosed {
				roles.requireNoOpenIssueUnderAClosedOne()
			}
		}
	})
	for _, rig := range rigs {
		requireNoDeadlock(t, rig, logged)
	}
}

// TestTheRaceRowsCatchATreeHeldTooWeakly takes a tree shared where the write asks for it exclusive.
//
//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestTheRaceRowsCatchATreeHeldTooWeakly(t *testing.T) {
	rig := newDependencyRig(t)
	rows := raceRows()
	for i, fault := range []struct {
		row    string
		issues []string
	}{
		{"two reparents that close a ring", []string{"P root", "N root"}},
		{"two plans that need each other's issue", []string{"A", "B"}},
	} {
		t.Run(fault.row, func(t *testing.T) {
			row := rows[slices.IndexFunc(rows, func(row raceRow) bool { return row.name == fault.row })]
			roles := row.seed(t, rig, fmt.Sprintf("WEAK%d", i))
			var requests []*http.Request
			for i, write := range row.writes {
				request := write(roles)
				requests = append(requests, request.WithContext(treelocks.WithTreeShared(request.Context(), roles.key(fault.issues[i]))))
			}
			answers := raceTogether(t, rig, requests)
			if committed(answers) != 2 {
				t.Errorf("with each tree held shared %d writes commit, want both:\n%s", committed(answers), roles.outcome(answers))
			}
			if len(roles.ring()) == 0 {
				t.Error("with each tree held shared the graph has no ring")
			}
		})
	}
}
