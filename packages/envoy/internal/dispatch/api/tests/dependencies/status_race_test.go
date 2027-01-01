//go:build testhooks

package dependencies_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

//nolint:paralleltest // it installs the process's default log.
func TestAStatusWriteBesideAGraphWriteLeavesWhatOneOrderLeaves(t *testing.T) {
	raceInEachOrder(t, statusRaces())
}

func statusRaces() []raceRow {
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
			name: "an open child that moves under an issue beside its close", commits: atLeastOne,
			seed: parent(func(roles dependencyRoles) {
				ruled(roles)
				roles.plant("child", "R")
			}),
			writes: []func(dependencyRoles) *http.Request{movingTo("P", "done"), reparenting("child", "P")},
		},
		{
			name: "a new need of an issue beside the close of that need", seed: apart("A", "W"),
			writes: []func(dependencyRoles) *http.Request{
				requesting(http.MethodPatch, "v2", "W", "", func(roles dependencyRoles) map[string]any {
					return map[string]any{"needs_add": []string{roles.key("A")}}
				}),
				movingTo("A", "done"),
			},
		},
		{
			name: "a plan that needs an issue beside its close", seed: apart("A", "W"),
			writes: []func(dependencyRoles) *http.Request{planning("W", 1, working("work", "A")), movingTo("A", "done")},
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
