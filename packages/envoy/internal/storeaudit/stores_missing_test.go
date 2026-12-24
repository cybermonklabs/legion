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

// missingAloneParts is how many top-level tests split each process's runs of a store missing alone,
// since the repository's shards split a target by top-level test: part k takes the stores whose
// index in name order falls to k modulo the process's parts.
var missingAloneParts = map[string]int{
	storesites.WebhookListener:  2,
	storesites.DispatchListener: 2,
	storesites.Dispatch:         2,
	storesites.ReachBack:        1,
}

// The tests below are the last of the shard deal's order (audit_test.go), each sharing its shard
// with one of audit_test.go's short tests, the longest parts first.

func TestEachNeededStoreMissingAloneIsNamedInTheWebhookListenerPart1(t *testing.T) {
	eachNeededStoreMissingAloneIsNamed(t, storesites.WebhookListener, 1)
}

func TestEachNeededStoreMissingAloneIsNamedInTheWebhookListenerPart2(t *testing.T) {
	eachNeededStoreMissingAloneIsNamed(t, storesites.WebhookListener, 2)
}

func TestEachNeededStoreMissingAloneIsNamedInDispatchPart1(t *testing.T) {
	eachNeededStoreMissingAloneIsNamed(t, storesites.Dispatch, 1)
}

func TestEachNeededStoreMissingAloneIsNamedInDispatchPart2(t *testing.T) {
	eachNeededStoreMissingAloneIsNamed(t, storesites.Dispatch, 2)
}

func TestEachNeededStoreMissingAloneIsNamedInTheListenerBesideDispatchPart1(t *testing.T) {
	eachNeededStoreMissingAloneIsNamed(t, storesites.DispatchListener, 1)
}

func TestEachNeededStoreMissingAloneIsNamedInTheListenerBesideDispatchPart2(t *testing.T) {
	eachNeededStoreMissingAloneIsNamed(t, storesites.DispatchListener, 2)
}

func TestEachNeededStoreMissingAloneIsNamedInTheReachBackJob(t *testing.T) {
	eachNeededStoreMissingAloneIsNamed(t, storesites.ReachBack, 1)
}

// eachNeededStoreMissingAloneIsNamed runs part k of the stores the process needs under its
// production settings that have a missing store's message (missingMessages). For each one, in each
// build, a run on an account of its own that the applied hub's makers filled and from which the
// admin then deleted that one store, started and restarted: the process with the variable writes no
// store; in the untagged pass it requests the store and writes a line in its own output that names
// the store with the message of its maker's repair; in the storeaudit pass it reaches a site of the
// store. Each start runs on for holdAfterNaming once that line is there, and the run's stores are
// deleted at its end. The run drives only the events that reach the store where no open of it comes
// at the start, under the release's grant alone.
func eachNeededStoreMissingAloneIsNamed(t *testing.T, name string, k int) {
	list := register(t)
	p := processNamed(t, list, name)
	settings := productionRun(p, appliedHub, untagged, true).settings
	messages := missingMessages(t, list, name, settings)
	var part []string
	i := 0
	for _, store := range neededStores(list, name, settings) {
		if _, ok := messages[store]; !ok {
			continue
		}
		if i%missingAloneParts[name] == k-1 {
			part = append(part, store)
		}
		i++
	}
	c := startCluster(t, len(part)*len(builds))
	runs := 0
	for _, store := range part {
		only := map[string]missingMessage{store: messages[store]}
		named := func(out string) bool {
			return slices.ContainsFunc(namingLines(out, namesOf(store)), func(line string) bool { return namesMissing(line, only) })
		}
		events := eventsReaching(list, name, settings, store)
		hold, why := holdAfterNaming(t, list, p, settings, store)
		t.Run(store, func(t *testing.T) {
			for _, b := range builds {
				t.Run(string(b), func(t *testing.T) {
					runs++
					acc := c.account(t)
					fill := append(c.fillApplied(t, list, acc), c.removeStore(t, acc, store))
					r := productionRun(p, appliedHub+" less "+store, b, true)
					r.serving = r.window(t)
					r.grant = grantRelease + ", alone: a run of a store missing alone takes no reduced-grant run"
					r.until, r.untilHold = named, hold
					r.unread = true
					r.retryStore, r.retryEvents = store, repeatedEventsReaching(list, name, settings, store)
					r.retryNames = func(line string) bool { return namesMissing(line, only) }
					r.drives = func(event string) bool { return events[event] }
					r.notes = []string{
						fmt.Sprintf("each start runs on %s after the line that names %s: %s", hold, store, why),
						"no readiness read: a run on a hub that lacks a store the process needs judges none",
					}
					if len(r.retryEvents) > 0 {
						r.notes[0] = fmt.Sprintf("each start runs on after the line that names %s until %s; its window, %s from serving, stretches to the outbox's next attempt before that line and to the event's next two retries after it; elapsed hold and attempts are in each start's report", store, why, r.window(t))
					}
					res := c.execute(t, list, acc, r, fill)
					judgeRun(t, res)
					judgeNoWrites(t, res)
					c.clearAccount(t, acc)
					if b == storeaudit {
						if !slices.ContainsFunc(slices.Collect(maps.Keys(res.reached)), func(site storesites.SiteKey) bool { return site.Store == store }) {
							t.Errorf("%s %s on the hub that lacks %s reached no site of it; the records on it:\n%s", name, b, store, recordsOn(res.records, store))
						}
						return
					}
					if !slices.ContainsFunc(res.Requested, func(request string) bool { return strings.HasSuffix(request, " "+store) }) {
						t.Errorf("%s %s on the hub that lacks %s requested nothing on it, so it never reached the store", name, b, store)
					}
					if !slices.ContainsFunc(res.Waited, func(line string) bool { return namesMissing(line, only) }) {
						t.Errorf("%s %s on the hub that lacks %s wrote no line that names it with the message of its maker's repair %q; its lines that name a store:\n%s",
							name, b, store, only[store], strings.Join(res.Waited, "\n"))
					}
				})
			}
		})
	}
	if runs == 0 {
		t.Error("no subtest of this test made a run: a filter that selects none tests nothing")
	}
}

// startRetry is how often a listener's start that waits for a store it lacks tries it again
// (cmd/listener's bucketWaitInterval). A start of Dispatch or of the reach-back Job that lacks a
// store it opens ends instead, and tries it no more.
const startRetry = 2 * time.Second

// loopRetry is how often each periodic task that opens a store opens it again, under the rig's
// settings, after a try that found it missing.
var loopRetry = map[string]time.Duration{
	// Each waits 1 s after its first failed try and twice as long after each next one, so its first
	// two retries come 1 s and 2 s apart (cmd/listener's mergeStateReadiness, Dispatch's recordWatch).
	"merge-state-open": 2 * time.Second,
	"intake-takeover":  2 * time.Second,
	// internal/dispatch/delivery's durableBindInterval, between the CI lanes' bind tries.
	"ci-intake-bind": 2 * time.Second,
	// mergestate.PassInterval, cireconcile.VerifyInterval and privateprojects.Interval.
	"merge-state-reader":      5 * time.Second,
	"ci-verify":               5 * time.Second,
	"private-projects-writer": 5 * time.Second,
	// The rig's DISPATCH_TEST_REDELIVERY_INTERVAL.
	"redelivery-sweep": 10 * time.Second,
}

// holdAfterNaming is how long a start of p under run on a hub that lacks store runs on after it names
// the store: two retry intervals of the store, the longest period after which an open of it that p
// reaches comes again, so that a create on a later try shows; and the line that says why. An open
// that an event reaches comes again only where p retries the event (eventRetries), on a backoff
// rather than on a period, so the run holds until two retries of that event read the store: the
// outbox's persisted attempts (retryObserver) or the relay's redeliveries (redeliveryObserver). An
// event that p does not retry comes no more once the run drives it, and nor does the open of a start
// that ends.
func holdAfterNaming(t *testing.T, list storesites.List, p storesites.Process, run storesites.Settings, store string) (time.Duration, string) {
	t.Helper()
	var interval time.Duration
	periods := map[string]time.Duration{}
	var repeated []string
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
			event, eventReach := strings.CutPrefix(reach.By, storesites.ByEvent)
			switch {
			case reach.By == storesites.ByStart && p.Command[0] == "envoy-listener":
				period = startRetry
			case loop:
				var known bool
				if period, known = loopRetry[task]; !known {
					t.Fatalf("the register names the periodic task %s of %s, which opens %s, and the rig knows no period of it", task, p.Name, store)
				}
			case eventReach:
				retries, known := eventRetries[event]
				if !known {
					t.Fatalf("the rig knows no retry behavior of event %s of %s", event, p.Name)
				}
				if retries != noRetry && !slices.Contains(repeated, event) {
					repeated = append(repeated, event)
				}
				continue
			default:
				continue
			}
			periods[reach.By] = period
			interval = max(interval, period)
		}
	}
	if len(repeated) > 0 {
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

// removeStore deletes store from acc as its admin and waits until the account's stream list no
// longer holds it, and answers the line of what it did, for the run's fill.
func (c *cluster) removeStore(t *testing.T, acc *runAccount, store string) string {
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
	testwait.Until(t, store+" gone from "+acc.name, func() (string, bool) {
		_, held := c.streamsOf(t, acc)[store]
		return "still listed", !held
	})
	return "admin deleted " + store
}
