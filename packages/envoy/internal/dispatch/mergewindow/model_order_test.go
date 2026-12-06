package mergewindow_test

//ci:reads tests/models/merge-window/merge_window.qnt TestExplicitOrderAgreesWithTheModel runs the model's real actions and verdicts through order_scenarios.qnt
//ci:reads packages/envoy/internal/dispatch/mergewindow/testdata/order_scenarios.qnt TestExplicitOrderAgreesWithTheModel samples its orderWindow module and requires every named composition

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

const orderScenarioFile = "packages/envoy/internal/dispatch/mergewindow/testdata/order_scenarios.qnt"

// One instance chooses an immutable scenario at init. Every trace is replayed whole; missing
// scenarios or compositions fail rather than reducing the sample or accepting partial coverage.
var orderSampled = modelreplay.RunOptions{
	Main: orderScenarioFile, Module: "orderWindow", Seed: "6540", Traces: 192, Samples: 192, Steps: 4,
}

// Each predicate identifies model data that must reach the real shared comparator. It does not
// supply an expected verdict to the code: the ITF post remains the comparison's reference.
var orderCases = map[string][]modelReach{
	"pair": {
		{"explicit predecessor holds the dependent", func(p modelPost) bool {
			return p.head == 2 && !p.passes && hasModelOrder(p.members[2], "ACME-1", "order_pending")
		}},
		{"predecessor's own check carries no order", func(p modelPost) bool {
			return p.head == 1 && p.passes && p.members[1].kind == "free" && len(p.members[1].orderHolders) == 0
		}},
	},
	"closed": {{"closed without merging does not release the order", func(p modelPost) bool {
		return p.head == 2 && p.facts.prs[1].status == "closed" && !slices.Contains(p.facts.complete, "ACME-1") &&
			hasModelOrder(p.members[2], "ACME-1", "order_pending")
	}}},
	"unread": {{"unread predecessor completion gives no new success", func(p modelPost) bool {
		return p.head == 2 && !p.passes && p.members[2].kind == "not-judged" && slices.Contains(p.members[2].unread, "order") &&
			len(p.members[2].orderHolders) == 0
	}}},
	"complete": {{"completed predecessor releases the hold", func(p modelPost) bool {
		return p.head == 2 && p.passes && p.members[2].kind == "free" && slices.Contains(p.facts.complete, "ACME-1") &&
			len(p.members[2].orderHolders) == 0
	}}},
	"cycle": {
		{"direct rank inheritance frees the predecessor", func(p modelPost) bool {
			return p.head == 1 && p.passes && p.members[1].kind == "free" && p.facts.conflicts[[2]int{1, 3}] &&
				p.facts.mergeAfter[[2]string{"ACME-2", "ACME-1"}]
		}},
		{"conflict wait remains separate from the order wait", func(p modelPost) bool {
			return p.head == 3 && p.members[3].kind == "held" && slices.Equal(p.members[3].holders, []int{2}) &&
				len(p.members[3].orderHolders) == 0
		}},
	},
	"chain": {{"transitive inheritance passes through an unready issue", func(p modelPost) bool {
		return p.head == 1 && p.passes && p.members[1].kind == "free" && !slices.Contains(p.facts.prs[2].approvals, p.facts.prs[2].head) &&
			p.facts.mergeAfter[[2]string{"EXAMPLE-1", "ACME-2"}] && p.facts.mergeAfter[[2]string{"ACME-2", "ACME-1"}]
	}}},
	"projects": {{"inheritance from a separate project ties the conflict holder", func(p modelPost) bool {
		return p.head == 1 && p.passes && p.members[1].kind == "free" && p.facts.conflicts[[2]int{1, 3}] &&
			p.facts.prs[1].rank.project != p.facts.prs[2].rank.project
	}}},
	"projects-across": {{"one board order across projects still compares its known rank failure", func(p modelPost) bool {
		return p.head == 1 && !p.passes && slices.Equal(p.members[1].holders, []int{3}) &&
			p.facts.prs[1].rank.project != p.facts.prs[2].rank.project
	}}},
	"shared": {{"shared head retains both members' different orders", func(p modelPost) bool {
		return p.head == 2 && len(p.members) == 2 && !p.passes &&
			hasModelOrder(p.members[2], "ACME-1", "order_pending") && hasModelOrder(p.members[2], "EXAMPLE-1", "order_pending") &&
			slices.Equal(p.members[2].orderHolders, p.members[4].orderHolders)
	}}},
	"impossible": {{"impossible same-entry order gives no success", func(p modelPost) bool {
		return p.head == 2 && len(p.members) == 2 && !p.passes && hasModelOrder(p.members[2], "ACME-2", "unenforceable") &&
			hasModelOrder(p.members[4], "ACME-2", "unenforceable")
	}}},
	"queued-alias": {{"queued alias preserves success and reports Unenforced", func(p modelPost) bool {
		return p.head == 2 && p.passes && p.members[2].kind == "queued" && len(p.members[4].orderHolders) == 0 &&
			slices.Equal(p.members[4].unenforced, []string{"ACME-1"})
	}}},
	"stack": {
		{"stack run retains external and separate-entry order reasons", func(p modelPost) bool {
			return p.head == 2 && !p.passes && p.facts.prs[2].baseRef == p.facts.prs[1].headRef &&
				hasModelOrder(p.members[2], "EXAMPLE-1", "order_pending") && hasModelOrder(p.members[2], "ACME-1", "separate_entry")
		}},
		{"separately requested shorter run does not take the longer run's orders", func(p modelPost) bool {
			return p.head == 1 && p.passes && p.members[1].kind == "free" && len(p.members[1].orderHolders) == 0 &&
				p.facts.prs[2].baseRef == p.facts.prs[1].headRef
		}},
	},
	"stack-lower": {{"lower-layer order holds the longer run's check", func(p modelPost) bool {
		return p.head == 2 && !p.passes && p.facts.prs[2].baseRef == p.facts.prs[1].headRef &&
			p.facts.mergeAfter[[2]string{"ACME-1", "EXAMPLE-1"}] && hasModelOrder(p.members[2], "EXAMPLE-1", "order_pending")
	}}},
	"queue-ahead": {{"same member retains order and queued conflict holders separately", func(p modelPost) bool {
		return p.head == 2 && p.members[2].kind == "held" && slices.Equal(p.members[2].holders, []int{3}) &&
			p.facts.prs[3].queued && hasModelOrder(p.members[2], "ACME-1", "order_pending")
	}}},
}

func hasModelOrder(m modelMember, issue, reason string) bool {
	return slices.Contains(m.orderHolders, modelOrderHolder{issue: issue, reason: reason})
}

// TestExplicitOrderAgreesWithTheModel compares every ITF member and head conclusion against real
// Needed/Evaluate, sharing the decoder, snapshot, answers and comparator with the verdict replay.
// The sample covers the named compositions, not the unchanged deep proof obligations.
func TestExplicitOrderAgreesWithTheModel(t *testing.T) {
	quint := modelreplay.Quint(t)
	count := newModelReplayCount()
	reached := map[string][]bool{}
	cases := 0
	for name, requirements := range orderCases {
		reached[name] = make([]bool, len(requirements))
		cases += len(requirements)
	}
	scenarios := map[string]int{}
	t.Logf("Quint replay main=%s, module=%s, seed=%s, traces=%d, samples=%d, steps=%d",
		orderSampled.Main, orderSampled.Module, orderSampled.Seed, orderSampled.Traces, orderSampled.Samples, orderSampled.Steps)
	for _, trace := range sampledTraces(t, quint, orderSampled) {
		t.Run(trace.Name, func(t *testing.T) {
			var scenarioVar string
			for _, name := range trace.Vars {
				if name == "scenario" || strings.HasSuffix(name, "::scenario") {
					scenarioVar = name
				}
			}
			d := &modelDecoder{}
			scenario := d.text(trace.States[0].Vars[scenarioVar], "scenario")
			for _, state := range trace.States {
				if s := d.text(state.Vars[scenarioVar], "scenario"); s != scenario {
					t.Fatalf("scenario changed from %q to %q at state %d", scenario, s, state.Index)
				}
			}
			if d.err != nil {
				t.Fatal(d.err)
			}
			requirements, ok := orderCases[scenario]
			if !ok {
				t.Fatalf("unrecognized scenario %q", scenario)
			}
			scenarios[scenario]++
			replayModelVerdicts(t, trace, count, func(p modelPost) {
				for i, requirement := range requirements {
					reached[scenario][i] = reached[scenario][i] || requirement.reached(p)
				}
			}, nil)
		})
	}
	compared := 0
	for _, scenario := range sortedKeys(orderCases) {
		for i, requirement := range orderCases[scenario] {
			if reached[scenario][i] {
				compared++
			} else {
				t.Errorf("no compared post reached %s: %s", scenario, requirement.reaches)
			}
		}
	}
	t.Logf("explicit-order compositions reached and compared: %d/%d; scenarios: %d/%d, traces by scenario %v",
		compared, cases, len(scenarios), len(orderCases), scenarios)
	count.summary(t, "the explicit-order replay")
	for _, kind := range []string{"free", "held", "not-judged", "queued"} {
		if count.kinds[kind] == 0 {
			t.Errorf("no agreeing %s member verdict", kind)
		}
	}
	if count.unread["order"] == 0 || count.queueHeld == 0 {
		t.Errorf("no agreeing unread-order or queued-conflict record: unread %v, queued holders %d", count.unread, count.queueHeld)
	}
}
