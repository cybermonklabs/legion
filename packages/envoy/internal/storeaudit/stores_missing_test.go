package storeaudit_test

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachNeededStoreMissingAloneIsNamedInTheWebhookListener(t *testing.T) {
	eachNeededStoreMissingAloneIsNamed(t, storesites.WebhookListener)
}

func TestEachNeededStoreMissingAloneIsNamedInTheListenerBesideDispatch(t *testing.T) {
	eachNeededStoreMissingAloneIsNamed(t, storesites.DispatchListener)
}

func TestEachNeededStoreMissingAloneIsNamedInDispatch(t *testing.T) {
	eachNeededStoreMissingAloneIsNamed(t, storesites.Dispatch)
}

func TestEachNeededStoreMissingAloneIsNamedInTheReachBackJob(t *testing.T) {
	eachNeededStoreMissingAloneIsNamed(t, storesites.ReachBack)
}

// eachNeededStoreMissingAloneIsNamed: for each store the process needs under its production
// settings, on an account the applied hub's makers filled and from which the admin then deleted
// that one store, the process with the variable, in each build, reaches the store, writes no store,
// and writes a line in its own output that names the store with the message of its maker's repair
// (missingMessages). The run drives only the events that reach the store where no open of it comes
// at the start, and ends its start once that line is there. The store is then made again by its
// maker for the next one. Each run is under the release's grant alone.
func eachNeededStoreMissingAloneIsNamed(t *testing.T, name string) {
	list := register(t)
	p := processNamed(t, list, name)
	settings := productionRun(p, appliedHub, untagged, true).settings
	messages := missingMessages(t, list, name, settings)
	c := startCluster(t, 1)
	acc := c.account(t)
	fill := c.fillApplied(t, list, acc)
	runs := 0
	for _, store := range neededStores(list, name, settings) {
		message, ok := messages[store]
		if !ok {
			continue
		}
		only := map[string]missingMessage{store: message}
		named := func(out string) bool {
			return slices.ContainsFunc(namingLines(out, namesOf(store)), func(line string) bool { return namesMissing(line, only) })
		}
		events := eventsReaching(list, name, settings, store)
		t.Run(store, func(t *testing.T) {
			removed := c.removeStore(t, acc, store)
			for _, b := range builds {
				t.Run(string(b), func(t *testing.T) {
					runs++
					r := productionRun(p, appliedHub+" less "+store, b, true)
					r.starts = 1
					r.serving = r.window(t)
					r.grant = grantRelease + ", alone: a run of a store missing alone takes no reduced-grant run"
					r.until = named
					r.drives = func(event string) bool { return events[event] }
					res := c.execute(t, list, acc, r, append(slices.Clone(fill), removed))
					judgeRun(t, res)
					judgeNoWrites(t, res)
					if !slices.ContainsFunc(res.Requested, func(request string) bool { return strings.HasSuffix(request, " "+store) }) {
						t.Errorf("%s %s on the hub that lacks %s requested nothing on it, so it never reached the store", name, b, store)
					}
					if b == storeaudit && !slices.ContainsFunc(slices.Collect(maps.Keys(res.reached)), func(site storesites.SiteKey) bool { return site.Store == store }) {
						t.Errorf("%s %s on the hub that lacks %s reached no site of it; the records on it:\n%s", name, b, store, recordsOn(res.records, store))
					}
					if !slices.ContainsFunc(res.Waited, func(line string) bool { return namesMissing(line, only) }) {
						t.Errorf("%s %s on the hub that lacks %s wrote no line that names it with the message of its maker's repair %q; its lines that name a store:\n%s",
							name, b, store, message, strings.Join(res.Waited, "\n"))
					}
				})
			}
			c.makeStores(t, list, acc, []string{store}, 3)
			c.awaitCopies(t, acc, store)
		})
	}
	if runs == 0 {
		t.Error("no subtest of this test made a run: a filter that selects none tests nothing")
	}
	c.clearAccount(t, acc)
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

// awaitCopies waits until each copy of store on acc is current, so the next run meets no store
// without a leader.
func (c *cluster) awaitCopies(t *testing.T, acc *runAccount, store string) {
	t.Helper()
	conn := c.admin(t, acc, 0)
	defer conn.Close()
	js, err := conn.JetStream(nats.MaxWait(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	cfg, ok := c.streamsOf(t, acc)[store]
	if !ok {
		t.Fatalf("%s's maker left %s without it", acc.name, store)
	}
	testnats.AwaitStreamCopies(t, js, store, cfg.Replicas)
}
