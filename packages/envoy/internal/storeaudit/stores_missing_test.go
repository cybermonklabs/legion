package storeaudit_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testwait"
)

// missingAloneStores are the stores the process name needs under its production settings that have
// a missing store's message (missingMessages), in the register's order: each the store of a run of
// it missing alone.
func missingAloneStores(t testing.TB, list storesites.List, name string) []string {
	t.Helper()
	settings := productionRun(processNamed(t, list, name), appliedHub, untagged, true).settings
	messages := missingMessages(t, list, name, settings)
	var stores []string
	for _, store := range neededStores(list, name, settings) {
		if _, ok := messages[store]; ok {
			stores = append(stores, store)
		}
	}
	return stores
}

// eachNeededStoreMissingAloneIsNamed runs, in build b, the process's run of store missing alone,
// one of missingAloneStores (missingAloneRun): a run on an account of its own that holds the stores
// the process needs but that one, and each store it probes without needing as production's hub holds
// it (fillNeeded), started and restarted. The process with the variable writes no store, and each
// start writes a line that names the store with the message of its maker's repair (unnamedStarts)
// and, where it does not end by itself, runs on for holdAfterNaming once that line is there
// (shortHolds). In the storeaudit pass the process reaches a site of the store. In the untagged pass
// it requests the store and, where the run repeats, names it at least twice from its serving point
// (repeatProblems).
func eachNeededStoreMissingAloneIsNamed(t testing.TB, name, store string, b build) {
	t = late{t}
	list := register(t)
	if !slices.Contains(missingAloneStores(t, list, name), store) {
		t.Fatalf("%s is no store %s needs under its production settings with a missing store's message", store, name)
	}
	r := missingAloneRun(t, list, processNamed(t, list, name), store, b)
	c := clusterOfShard(t)
	acc := c.account(t)
	res := c.execute(t, list, acc, r, c.fillNeeded(t, list, acc, name, r.settings, store))
	judgeRun(t, res)
	judgeNoWrites(t, res)
	for _, problem := range slices.Concat(unnamedStarts(res, r.missing), shortHolds(res.Starts, r.untilHold)) {
		t.Errorf("%s %s on the hub that lacks %s: %s", name, b, store, problem)
	}
	if b == storeaudit {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(res.reached)), func(site storesites.SiteKey) bool { return site.Store == store }) {
			t.Errorf("%s %s on the hub that lacks %s reached no site of it; the records on it:\n%s", name, b, store, recordsOn(res.records, store))
		}
		return
	}
	if r.repeats {
		for _, problem := range repeatProblems(res.Starts, store) {
			t.Errorf("%s %s on the hub that lacks %s: %s", name, b, store, problem)
		}
	}
	if !slices.ContainsFunc(res.Requested, func(request string) bool { return strings.HasSuffix(request, " "+store) }) {
		t.Errorf("%s %s on the hub that lacks %s requested nothing on it, so it never reached the store", name, b, store)
	}
}

// missingAloneRun is p's run in build b on the hub that lacks store alone. It drives only the events
// that reach the store where no open of it comes at the start, under the release's grant alone. It
// reads the readiness probe only where the store opens after readiness alone: then the hub holds
// every store the process needs at its start. Where one opens at the start, a start may stop if it
// needs the store to serve (startNeeds) or the store is a copied bucket. In the untagged pass each
// start that may not stop must serve, and each that serves without a store that is no copied bucket
// runs on for two log periods from there.
func missingAloneRun(t testing.TB, list storesites.List, p storesites.Process, store string, b build) run {
	t.Helper()
	r := productionRun(p, neededHub+" less "+store, b, true)
	r.missing = map[string]missingMessage{store: missingMessages(t, list, p.Name, r.settings)[store]}
	r.lacks, r.retryEvents = store, repeatedEventsReaching(t, list, p.Name, r.settings, store)
	r.names = func(line string) bool { return namesMissing(line, r.missing) }
	r.until = func(out string) bool { return slices.ContainsFunc(namingLines(out, namesOf(store)), r.names) }
	events := eventsReaching(list, p.Name, r.settings, store)
	r.drives = func(event string) bool { return events[event] }
	r.grant = grantRelease + ", alone: a run of a store missing alone takes no reduced-grant run"
	copied := slices.Contains(copiedBuckets(list), strings.TrimPrefix(store, "KV_"))
	mayStop := copied || slices.Contains(startNeeds, store)
	r.unread = openedAtStart(list, p.Name, r.settings, store)
	r.repeats, r.mustServe = b == untagged && !copied, b == untagged && !mayStop
	if r.unread && !r.mustServe {
		r.serving = r.window(list)
	}
	var why string
	r.untilHold, why = holdAfterNaming(t, list, p, r.settings, store)
	r.notes = []string{fmt.Sprintf("each start runs on %s after the line that names %s: %s", r.untilHold, store, why)}
	if len(r.retryEvents) > 0 {
		r.notes[0] = fmt.Sprintf("each start runs on after the line that names %s until %s; its window, %s from serving, stretches to the outbox's next attempt before that line and to the event's next two retries after it; elapsed hold and attempts are in each start's report", store, why, r.window(list))
	}
	if r.unread {
		note := "no readiness read: the process opens the missing store at its start"
		if mayStop {
			note += ", and may stop"
		}
		r.notes = append(r.notes, note)
	}
	if r.mustServe {
		r.notes = append(r.notes, fmt.Sprintf("each start runs on from its serving point for two log periods of %s at least, until two lines from there name %s", logPeriod, store))
	}
	return r
}

// shortHolds are the starts that ran until the rig stopped them, less than hold after the line that
// named the missing store: a create on a later try of the open would not show there.
func shortHolds(starts []startReport, hold time.Duration) []string {
	var problems []string
	for i, start := range starts {
		if !start.Exited && start.namingHold < hold {
			problems = append(problems, fmt.Sprintf("start %d ran on %s after it named the missing store, less than %s, two retry intervals of its open", i+1, start.namingHold, hold))
		}
	}
	return problems
}

// startNeeds are the stores, copied buckets aside, without which a start serves no point: it waits
// for the store or ends. It serves without each other store its missing-alone runs lack.
var startNeeds = []string{"ENVOY_NOTIFICATIONS", "ENVOY_CI_EVENTS", "KV_envoy_dpop_proofs"}

// repeatProblems are the starts that served without store and ran on for less than two log periods
// from there, or named it fewer than twice there: a wait that names its store once is silent while
// the store stays missing.
func repeatProblems(starts []startReport, store string) []string {
	var problems []string
	for i, start := range starts {
		if start.ServedAfter == "" {
			continue
		}
		if start.servedFor < 2*logPeriod {
			problems = append(problems, fmt.Sprintf("start %d ran %s from its serving point, less than two log periods of %s", i+1, start.ServedFor, logPeriod))
		}
		if named := *start.NamedServing; named < 2 {
			problems = append(problems, fmt.Sprintf("start %d named %s in %d lines from its serving point to its stop, want 2 at least", i+1, store, named))
		}
	}
	return problems
}

// startRetry is how often a listener's start that waits for a store it lacks tries it again
// (cmd/listener's bucketWaitInterval). A start of Dispatch that lacks a store it opens ends
// instead, and tries it no more.
const startRetry = 2 * time.Second

// loopRetry is how often each periodic task that opens a store opens it again, under the rig's
// settings and its timing setting, after a try that found it missing.
var loopRetry = map[string]time.Duration{
	// Each waits 1 s after its first failed try and twice as long after each next one, so its first
	// two retries come 1 s and 2 s apart (cmd/listener's mergeStateReadiness, Dispatch's recordWatch).
	"merge-state-open": 2 * time.Second,
	"intake-takeover":  2 * time.Second,
	// internal/dispatch/delivery's durableBindInterval, between the CI lanes' bind tries.
	"ci-intake-bind": 2 * time.Second,
	// mergestate.PassInterval, cireconcile.VerifyInterval and privateprojects.Interval, each 5 s.
	"merge-state-reader":      min(5*time.Second, periodCap),
	"ci-verify":               min(5*time.Second, periodCap),
	"private-projects-writer": min(5*time.Second, periodCap),
	// cireconcile.Interval.
	"ci-reconcile": min(5*time.Minute, periodCap),
	// The rig's DISPATCH_TEST_REDELIVERY_INTERVAL.
	"redelivery-sweep": min(10*time.Second, periodCap),
}

// holdAfterNaming is how long a start of p under run on a hub that lacks store runs on after it names
// the store: two retry intervals of the store, the longest period after which an open of it that p
// reaches comes again, so that a create on a later try shows; and the line that says why. An open
// that an event reaches comes again only where p retries the event (eventRetries), on a backoff
// rather than on a period, so the run holds until two retries of that event read the store: the
// outbox's persisted attempts (retryObserver) or the relay's redeliveries (redeliveryObserver). An
// event that p does not retry comes no more once the run drives it, and nor does the open of a start
// that ends.
func holdAfterNaming(t testing.TB, list storesites.List, p storesites.Process, run storesites.Settings, store string) (time.Duration, string) {
	t.Helper()
	var interval time.Duration
	periods := map[string]time.Duration{}
	for _, site := range list.Sites {
		if site.Store != store {
			continue
		}
		for _, reach := range reachesOf(site, p.Name, run) {
			if reach.Use != storesites.UseOpen {
				continue
			}
			var period time.Duration
			task, loop := strings.CutPrefix(reach.By, storesites.ByLoop)
			switch {
			case reach.By == storesites.ByStart && p.Command[0] == "envoy-listener":
				period = startRetry
			case loop:
				var known bool
				if period, known = loopRetry[task]; !known {
					t.Fatalf("the register names the periodic task %s of %s, which opens %s, and the rig knows no period of it", task, p.Name, store)
				}
			default:
				continue
			}
			periods[reach.By] = period
			interval = max(interval, period)
		}
	}
	if repeated := repeatedEventsReaching(t, list, p.Name, run, store); len(repeated) > 0 {
		var why []string
		for _, event := range repeated {
			why = append(why, retryDescription(event))
		}
		return 2 * interval, strings.Join(why, "; ")
	}
	if interval == 0 {
		return 0, "no open of it comes again: the driven events do not retry, and a start of " + p.Name + " that lacks a store it opens ends"
	}
	var by []string
	for _, reach := range slices.Sorted(maps.Keys(periods)) {
		by = append(by, fmt.Sprintf("%s every %s", reach, periods[reach]))
	}
	return 2 * interval, "two retry intervals of its opens (" + strings.Join(by, ", ") + ")"
}

// openedAtStart is whether p opens or probes store at its start under run, at a site the register
// marks reached at start.
func openedAtStart(list storesites.List, p string, run storesites.Settings, store string) bool {
	for _, site := range list.Sites {
		if site.Store != store {
			continue
		}
		if slices.ContainsFunc(reachesOf(site, p, run), func(r storesites.Reach) bool {
			return (r.Use == storesites.UseOpen || r.Use == storesites.UseProbe) && r.When == storesites.WhenStart
		}) {
			return true
		}
	}
	return false
}

// waitFloor is how long a run of p under run on a hub that holds held lasts at least, its starts
// together from their serving points, and the report's note of it: two retry intervals
// (holdAfterNaming) of each store p needs under run that the hub lacks, which p waits for, so a
// create on a later try shows; none where the hub lacks no store p tries again.
func waitFloor(t testing.TB, list storesites.List, p storesites.Process, run storesites.Settings, held []string) (time.Duration, []string) {
	t.Helper()
	var floor time.Duration
	var waits []string
	for _, store := range neededStores(list, p.Name, run) {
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

// eventsReaching are the events of the register that reach p's open of store under run, where no
// open of it comes at the start: the events a run drives for p to reach the store. Where an open
// comes at the start, it is none.
func eventsReaching(list storesites.List, p string, run storesites.Settings, store string) map[string]bool {
	events := map[string]bool{}
	for _, site := range list.Sites {
		if site.Store != store {
			continue
		}
		for _, reach := range site.Reached {
			if reach.Process != p || reach.Use != storesites.UseOpen || !reach.Settings.Satisfied(run) {
				continue
			}
			if reach.When == storesites.WhenStart {
				return map[string]bool{}
			}
			if event, ok := strings.CutPrefix(reach.By, storesites.ByEvent); ok {
				events[event] = true
			}
		}
	}
	return events
}

// fillNeeded fills acc as the hub of p's run of missing alone, at three copies with the switch
// unset: each store p needs under run, and each store p probes under run, without needing it, that
// production's hub holds (productionStores), each made by its maker; then the admin deletes
// missing. A maker's start can wait for another store before it makes its own, as the session
// listener's waits for the copied buckets, so missing goes only once each maker has made its
// stores. Each store p probes without needing it is then held as production's hub holds it:
// fillNeeded fails t on one held otherwise. It answers what each maker and the admin did, and each
// such store's state.
func (c *cluster) fillNeeded(t testing.TB, list storesites.List, acc *runAccount, p string, run storesites.Settings, missing string) []string {
	t.Helper()
	needed := neededStores(list, p, run)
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

// removeStore deletes store from acc as its admin and waits until the account's stream names no
// longer hold it, and answers the line of what it did, for the run's fill.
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
