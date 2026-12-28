package storeaudit_test

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
)

var startStores = []string{
	"ENVOY_CI_EVENTS", "ENVOY_NOTIFICATIONS", "KV_envoy_ci_state", "KV_envoy_dpop_proofs",
	"KV_envoy_interests", "KV_envoy_roles", "KV_envoy_sessions",
}

const bucketsCreate = "envoy-infra buckets create"

var missingStore = regexp.MustCompile(`([A-Za-z0-9_-]+) is missing, and `)

func copied(store string) bool {
	return slices.Contains(bus.CopiedBuckets(), strings.TrimPrefix(store, "KV_"))
}

func missingStores(line string) []string {
	var stores []string
	if strings.Contains(line, bucketsCreate) {
		for _, bucket := range bus.CopiedBuckets() {
			if strings.Contains(line, bucket) {
				stores = append(stores, "KV_"+bucket)
			}
		}
	}
	for _, match := range missingStore.FindAllStringSubmatch(line, -1) {
		if strings.Contains(line, bus.MissingStore(match[1], true, false, nil).Error()) {
			stores = append(stores, match[1])
		}
	}
	slices.Sort(stores)
	return slices.Compact(stores)
}

func perStart(r report, judge func(startReport) []string) []string {
	var problems []string
	for i, start := range r.Starts {
		for _, problem := range judge(start) {
			problems = append(problems, fmt.Sprintf("start %d %s", i+1, problem))
		}
	}
	return problems
}

func judgeWrites(r report) []string {
	var problems []string
	for _, w := range r.Writes {
		problems = append(problems, fmt.Sprintf("the process wrote a store, seen by the %s: %s (%s)", w.Source, w.Operation, w.Evidence))
	}
	return problems
}

func judgeServing(r report, start startReport) []string {
	var problems []string
	switch {
	case start.Exited:
		problems = append(problems, fmt.Sprintf("served and exited by itself with code %d", start.ExitCode))
	case !start.KeptServing:
		problems = append(problems, "served nothing at the end of its window")
	}
	if start.ServedFor < r.Window {
		problems = append(problems, fmt.Sprintf("served for %s, less than %s", start.ServedFor, r.Window))
	}
	for _, failure := range start.Unready {
		problems = append(problems, "failed a readiness read: "+failure)
	}
	return problems
}

func judgeServed(r report) []string {
	return perStart(r, func(start startReport) []string {
		if !start.Served {
			return []string{fmt.Sprintf("reached no serving point (exited by itself: %t, code %d)", start.Exited, start.ExitCode)}
		}
		return judgeServing(r, start)
	})
}

func judgeBound(p process, r report) []string {
	return perStart(r, func(start startReport) []string {
		var problems []string
		for _, durable := range p.durables {
			if stream, _, _ := strings.Cut(durable, "/"); !slices.Contains(r.Held, stream) {
				continue
			}
			if !slices.Contains(start.Bound, durable) {
				problems = append(problems, fmt.Sprintf("bound no subscriber to %s (bound: %v; on the hub: %v)", durable, start.Bound, start.Durables))
			}
		}
		return problems
	})
}

func judgeEvents(r report) []string {
	var problems []string
	for _, event := range r.Events {
		if event.Judged && event.Failed != "" {
			problems = append(problems, fmt.Sprintf("the event %s was not driven: %s (its steps before: %s)", event.Name, event.Failed, event.Steps))
		}
	}
	return problems
}

func judgeStores(p process, r report) []string {
	var problems []string
	if len(r.Counted) < p.stores {
		problems = append(problems, fmt.Sprintf("the process asked for %d stores that the hub holds, fewer than %d: %v", len(r.Counted), p.stores, r.Counted))
	}
	for _, store := range r.Unheld {
		if store != p.readsUnheld {
			problems = append(problems, fmt.Sprintf("the process asked for %s, which no maker made on a filled hub", store))
		}
	}
	for _, store := range slices.Concat(r.Counted, r.Unheld) {
		if slices.Contains(p.neverAsks, store) {
			problems = append(problems, fmt.Sprintf("the process asked for %s, which its settings turn off", store))
		}
	}
	return append(problems, perStart(r, func(start startReport) []string {
		var named []string
		for _, n := range start.Named {
			named = append(named, fmt.Sprintf("named %s as missing on a filled hub in %d lines", n.Store, n.Lines))
		}
		if len(start.NotFound) > 0 {
			named = append(named, fmt.Sprintf("logged %d lines of a store it did not find on a filled hub, the first: %s", len(start.NotFound), start.NotFound[0]))
		}
		return named
	})...)
}

func judgePasses(p process, r report, testPaced bool) []string {
	problems := perStart(r, func(start startReport) []string {
		var missed []string
		for _, pass := range p.passes {
			if pass.failed != "" && start.Logged[pass.failed] > 0 {
				missed = append(missed, fmt.Sprintf("logged %q %d times", pass.failed, start.Logged[pass.failed]))
			}
			if (testPaced || !pass.paced) && start.Logged[pass.done] == 0 {
				missed = append(missed, fmt.Sprintf("logged no %q", pass.done))
			}
		}
		return missed
	})
	for _, pass := range p.passes {
		if pass.paced && !testPaced && !slices.ContainsFunc(r.Starts, func(start startReport) bool { return start.Logged[pass.done] > 0 }) {
			problems = append(problems, fmt.Sprintf("no start logged %q", pass.done))
		}
	}
	return problems
}

func judgeFilled(p process, r report, testPaced bool) []string {
	return slices.Concat(judgeStart(p, r), judgeStores(p, r), judgePasses(p, r, testPaced))
}

func judgeStart(p process, r report) []string {
	return slices.Concat(judgeWrites(r), judgeServed(r), judgeBound(p, r), judgeEvents(r))
}

func judgeEmpty(r report) []string {
	return append(judgeWrites(r), perStart(r, func(start startReport) []string {
		switch {
		case start.Served:
			return []string{"served on a hub that holds no store"}
		case len(start.Named) == 0:
			return []string{fmt.Sprintf("named no missing store with its maker's repair (exited by itself: %t, code %d)", start.Exited, start.ExitCode)}
		}
		return judgeWaiting(r, start)
	})...)
}

func judgeWaiting(r report, start startReport) []string {
	if start.Exited || start.NamedFor >= r.Window {
		return nil
	}
	return []string{fmt.Sprintf("ran on for %s after it first named a missing store, less than %s", start.NamedFor, r.Window)}
}

func judgeMissing(p process, r report) []string {
	problems := append(judgeWrites(r), judgeEvents(r)...)
	if !slices.Contains(r.Unheld, r.Lacks) {
		problems = append(problems, fmt.Sprintf("the process never asked for %s, which the hub lacks", r.Lacks))
	}
	return append(problems, perStart(r, func(start startReport) []string {
		named := start.naming(r.Lacks)
		unnamed := fmt.Sprintf("named %s in no line with its maker's repair", r.Lacks)
		if !start.Served {
			switch {
			case !slices.Contains(startStores, r.Lacks):
				return []string{fmt.Sprintf("reached no serving point without %s, which holds up no start", r.Lacks)}
			case named.Lines == 0:
				return []string{unnamed}
			}
			return judgeWaiting(r, start)
		}
		problems := judgeServing(r, start)
		switch {
		case named.Lines == 0:
			if r.Lacks != p.leavesUnnamed {
				problems = append(problems, unnamed)
			}
		case !copied(r.Lacks) && (named.Lines < 2 || named.AfterServing == 0):
			problems = append(problems, fmt.Sprintf("named %s in %d lines, %d of them after its serving point; want 2, 1 of them after it", r.Lacks, named.Lines, named.AfterServing))
		}
		if named.Lines > 0 {
			problems = append(problems, judgeWaiting(r, start)...)
		}
		return problems
	})...)
}

func judgeControl(r report) []string {
	seen := map[operation]map[string]bool{}
	var made []operation
	for _, w := range r.Writes {
		if !w.Operation.makes() {
			continue
		}
		if seen[w.Operation] == nil {
			seen[w.Operation] = map[string]bool{}
			made = append(made, w.Operation)
		}
		seen[w.Operation][w.Source] = true
	}
	problems := judgeServed(r)
	if len(made) == 0 {
		problems = append(problems, "no source saw the process create or update a store with the variable unset, so the rig is blind")
	}
	for _, op := range made {
		sources := []string{sourceTrace, sourceAuditEvents, sourceSubscriber}
		if seen[op][sourceViolations] {
			sources = sources[:1]
		}
		for _, source := range sources {
			if !seen[op][source] {
				problems = append(problems, fmt.Sprintf("the %s did not see %s, which another source saw", source, op))
			}
		}
	}
	return problems
}

func hiddenStores(with, without report) []string {
	var problems []string
	if len(with.Counted) == 0 {
		problems = append(problems, "the run with its test settings asked for no store")
	}
	if len(without.Counted) == 0 {
		problems = append(problems, "the run without its test settings asked for no store")
	}
	for _, store := range without.Counted {
		if !slices.Contains(with.Counted, store) {
			problems = append(problems, fmt.Sprintf("the run without its test settings asked for %s, which a test setting hides from every other run", store))
		}
	}
	return problems
}

func storeAt(stores []string, place, targets int) (string, error) {
	if len(stores) > targets {
		return "", fmt.Errorf("%s has no target: the full run asked for %d stores, and %d targets take them by place", strings.Join(stores[targets:], ", "), len(stores), targets)
	}
	if place > len(stores) {
		return "", fmt.Errorf("place %d holds no store: the full run asked for %d: %v", place, len(stores), stores)
	}
	return stores[place-1], nil
}
