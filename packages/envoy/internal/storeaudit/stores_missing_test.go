package storeaudit_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	audit "github.com/sjawhar/envoy/internal/storeaudit"
	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testwait"
)

func eachNeededStoreMissingAloneIsNamed(t testing.TB, name, store string, b build) {
	t = late{t}
	list := register(t)
	if !slices.Contains(audit.MissingAloneStores(list, processNamed(t, list, name)), store) {
		t.Fatalf("%s is no store %s needs under its production settings with a missing store's message", store, name)
	}
	r := missingAloneRun(t, list, processNamed(t, list, name), store, b)
	c := clusterOfShard(t)
	acc := c.account(t)
	res := c.execute(t, list, acc, r, c.fillNeeded(t, list, acc, name, r.settings, store))
	judgeRun(t, res)
	judgeNoWrites(t, res)
	for _, problem := range slices.Concat(unnamedStarts(res, r.missing), shortHolds(res.Starts, r.required.Hold)) {
		t.Errorf("%s %s on the hub that lacks %s: %s", name, b, store, problem)
	}
	if b == storeaudit {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(res.reached)), func(site storesites.SiteKey) bool { return site.Store == store }) {
			t.Errorf("%s %s on the hub that lacks %s reached no site of it; the records on it:\n%s", name, b, store, recordsOn(res.records, store))
		}
		return
	}
	if r.required.Serving > 0 {
		for _, problem := range repeatProblems(res.Starts, store) {
			t.Errorf("%s %s on the hub that lacks %s: %s", name, b, store, problem)
		}
	}
	if !slices.ContainsFunc(res.Requested, func(request string) bool { return strings.HasSuffix(request, " "+store) }) {
		t.Errorf("%s %s on the hub that lacks %s requested nothing on it, so it never reached the store", name, b, store)
	}
}

func missingAloneRun(t testing.TB, list storesites.List, p storesites.Process, store string, b build) run {
	t.Helper()
	r := selectedRun(t, list, audit.ScenarioMissing, p.Name, store, grantRelease, b)
	r.missing = map[string]missingMessage{store: missingMessages(t, list, p.Name, r.settings)[store]}
	r.lacks = store
	r.names = func(line string) bool { return namesMissing(line, r.missing) }
	r.until = func(out string) bool { return slices.ContainsFunc(namingLines(out, namesOf(store)), r.names) }
	r.grant = grantRelease + ", alone: a run of a store missing alone takes no reduced-grant run"
	if !r.required.Serves {
		r.serving = r.window(list)
	}
	_, why := holdAfterNaming(t, list, p, r.settings, store)
	r.notes = []string{fmt.Sprintf("each start runs on %s after the line that names %s: %s", r.required.Hold, store, why)}
	if len(r.required.RetryEvents) > 0 {
		r.notes[0] = fmt.Sprintf("each start runs on after the line that names %s until %s; its window, %s from serving, stretches to the outbox's next attempt before that line and to the event's next two retries after it; elapsed hold and attempts are in each start's report", store, why, r.window(list))
	}
	if !r.required.Read {
		note := "no readiness read: the process opens the missing store at its start"
		if !r.required.Serves {
			note += ", and may stop"
		}
		r.notes = append(r.notes, note)
	}
	if r.required.Serving > 0 && r.required.Serves {
		r.notes = append(r.notes, fmt.Sprintf("each start runs on from its serving point for two log periods of %s at least, until two lines from there name %s", logPeriod, store))
	}
	return r
}

func shortHolds(starts []startReport, hold time.Duration) []string {
	var problems []string
	for i, start := range starts {
		if !start.Exited && (start.Observation.Barrier != audit.BarrierNamed || start.Observation.Lasted < hold) {
			problems = append(problems, fmt.Sprintf("start %d ran on %s after it named the missing store, less than %s, two retry intervals of its open", i+1, start.Observation.Lasted, hold))
		}
	}
	return problems
}

func repeatProblems(starts []startReport, store string) []string {
	var problems []string
	for i, start := range starts {
		if start.ServedAfter == "" {
			continue
		}
		if start.Observation.Served < 2*logPeriod {
			problems = append(problems, fmt.Sprintf("start %d ran %s from its serving point, less than two log periods of %s", i+1, start.ServedFor, logPeriod))
		}
		if named := *start.NamedServing; named < 2 {
			problems = append(problems, fmt.Sprintf("start %d named %s in %d lines from its serving point to its stop, want 2 at least", i+1, store, named))
		}
	}
	return problems
}

func holdAfterNaming(t testing.TB, list storesites.List, p storesites.Process, run storesites.Settings, store string) (time.Duration, string) {
	t.Helper()
	hold, intervals, err := audit.NamingHold(list, p, run, store)
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := audit.RepeatedEventsReaching(list, p.Name, run, store)
	if err != nil {
		t.Fatal(err)
	}
	if len(repeated) > 0 {
		var why []string
		for _, event := range repeated {
			why = append(why, retryDescription(event))
		}
		return hold, strings.Join(why, "; ")
	}
	if hold == 0 {
		return 0, "no open of it comes again: the driven events do not retry, and a start of " + p.Name + " that lacks a store it opens ends"
	}
	var by []string
	for _, reach := range slices.Sorted(maps.Keys(intervals)) {
		by = append(by, fmt.Sprintf("%s every %s", reach, intervals[reach]))
	}
	return hold, "two retry intervals of its opens (" + strings.Join(by, ", ") + ")"
}

func waitFloor(t testing.TB, list storesites.List, p storesites.Process, run storesites.Settings, held []string) (time.Duration, []string) {
	t.Helper()
	var floor time.Duration
	var waits []string
	for _, store := range audit.NeededStores(list, p.Name, run) {
		if slices.Contains(held, store) {
			continue
		}
		if hold, why := holdAfterNaming(t, list, p, run, store); hold > 0 {
			floor = max(floor, hold)
			waits = append(waits, store+", "+why)
		}
	}
	if floor == 0 {
		return 0, nil
	}
	return floor, []string{fmt.Sprintf("its starts last %s together from their serving points: two retry intervals of each store it waits for (%s)", floor, strings.Join(waits, "; "))}
}

func (c *cluster) fillNeeded(t testing.TB, list storesites.List, acc *runAccount, p string, run storesites.Settings, missing string) []string {
	t.Helper()
	needed := audit.NeededStores(list, p, run)
	stores := slices.Clone(needed)
	var probedOnly []string
	for _, store := range probedBy(list, p, run) {
		if slices.Contains(needed, store) {
			continue
		}
		probedOnly = append(probedOnly, store)
		if slices.Contains(productionStores, store) {
			stores = append(stores, store)
		}
	}
	did := append(c.makeStores(t, list, acc, stores, 3), c.removeStore(t, acc, missing))
	did = append(did, c.durableOf(t, acc, p, slices.DeleteFunc(slices.Clone(stores), func(store string) bool { return store == missing }))...)
	held := c.streamsOf(t, acc)
	for _, store := range probedOnly {
		_, has := held[store]
		production := slices.Contains(productionStores, store)
		did = append(did, fmt.Sprintf("probed %s: held %t, as production %t", store, has, production))
		if has != production {
			t.Errorf("the hub of %s's run of %s missing alone, %s, holds %s %t, a store %s probes, which production's hub holds %t", p, missing, acc.name, store, has, p, production)
		}
	}
	return did
}

func (c *cluster) removeStore(t testing.TB, acc *runAccount, store string) string {
	t.Helper()
	conn := c.admin(t, acc, 0)
	defer conn.Close()
	js, err := conn.JetStream(nats.MaxWait(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteStream(store); err != nil {
		t.Fatalf("delete %s on %s: %v", store, acc.name, err)
	}
	testwait.UntilPolling(t, namesPoll, store+" gone from "+acc.name, func() (string, bool) {
		return "still named", !streamNames(t, conn)[store]
	})
	return "admin deleted " + store
}
