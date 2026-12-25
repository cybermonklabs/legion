package storesites_test

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/topology"
)

// Each rule below is a function over the register that returns its findings, one line each. Each
// test runs its rule over the register as it is, which gives none, and over a copy broken in the
// way the test names, which gives exactly the finding of that break.

func load(t *testing.T) storesites.List {
	t.Helper()
	list, err := storesites.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return list
}

// copyOf is a deep copy of list, through its canonical form.
func copyOf(t *testing.T, list storesites.List) storesites.List {
	t.Helper()
	data, err := list.Canonical()
	if err != nil {
		t.Fatalf("Canonical: %v", err)
	}
	copied, err := storesites.Parse(data)
	if err != nil {
		t.Fatalf("Parse of the canonical form: %v", err)
	}
	return copied
}

func expect(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: the rule finds\n\t%s\nwant\n\t%s", what, strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

// process is the list's process named name, added with settings where the list lacks it.
func process(list *storesites.List, name string, settings storesites.Settings) *storesites.Process {
	for index := range list.Processes {
		if list.Processes[index].Name == name {
			return &list.Processes[index]
		}
	}
	list.Processes = append(list.Processes, storesites.Process{Name: name, Settings: settings})
	return &list.Processes[len(list.Processes)-1]
}

// store is the list's needed store named name, added with maker where the list lacks it.
func store(list *storesites.List, name string, maker storesites.Maker) *storesites.Store {
	for index := range list.Stores {
		if list.Stores[index].Name == name {
			return &list.Stores[index]
		}
	}
	list.Stores = append(list.Stores, storesites.Store{Name: name, Maker: maker})
	return &list.Stores[len(list.Stores)-1]
}

// plant adds a site of a package no list names, so a break never meets an entry of the list.
func plant(list *storesites.List, store string, verbs []storesites.Verb, reached ...storesites.Reach) storesites.SiteKey {
	key := storesites.SiteKey{Package: "github.com/sjawhar/envoy/internal/planted", Function: "plant", Call: "(github.com/nats-io/nats.go.JetStreamManager).StreamInfo", Store: store, Ordinal: len(list.Sites)}
	list.Sites = append(list.Sites, storesites.Site{SiteKey: key, Verbs: verbs, Reached: reached})
	return key
}

// production is the production settings of the list's process named name, nil where it has none.
func production(list storesites.List, name string) (storesites.Settings, bool) {
	for _, p := range list.Processes {
		if p.Name == name {
			return p.Settings, true
		}
	}
	return nil, false
}

func canonicalFindings(data []byte) []string {
	list, err := storesites.Parse(data)
	if err != nil {
		return []string{fmt.Sprintf("sites.json does not parse: %v", err)}
	}
	canonical, err := list.Canonical()
	if err != nil {
		return []string{fmt.Sprintf("sites.json has no canonical form: %v", err)}
	}
	if !bytes.Equal(data, canonical) {
		return []string{"sites.json is not in its canonical form: write it as List.Canonical writes it (two-space indent, each array sorted by its key)"}
	}
	return nil
}

// The bytes of sites.json are Canonical of their parse, so an edit is a diff of the lines it
// changes and every reader sorts nothing.
func TestTheListIsInItsCanonicalForm(t *testing.T) {
	t.Parallel()
	data := storesites.SitesJSON()
	expect(t, "sites.json", canonicalFindings(data))
	broken := bytes.ReplaceAll(data, []byte("\n  "), []byte("\n    "))
	expect(t, "sites.json indented by four spaces", canonicalFindings(broken),
		"sites.json is not in its canonical form: write it as List.Canonical writes it (two-space indent, each array sorted by its key)")
}

func TestEachUnreachedSiteNamesItsMode(t *testing.T) {
	t.Parallel()
	list := load(t)
	expect(t, "the register", canonicalFindings(storesites.SitesJSON()))

	broken := copyOf(t, list)
	key := storesites.SiteKey{Package: "github.com/sjawhar/envoy/internal/bus", Function: "(*CIPurgeOperator).CheckCIPurgePlan", Call: "(github.com/nats-io/nats.go.JetStreamManager).StreamInfo", Store: "ENVOY_CI_COPIES"}
	index := slices.IndexFunc(broken.Sites, func(site storesites.Site) bool { return site.SiteKey == key })
	if index < 0 {
		t.Fatalf("the register lists no site %s", key)
	}
	broken.Sites[index].Mode = ""
	data, err := broken.Canonical()
	if err != nil {
		t.Fatalf("Canonical of a site with no mode: %v", err)
	}
	expect(t, "an unreached site with no mode", canonicalFindings(data),
		"sites.json does not parse: storesites: site "+key.String()+": no process reaches it, and it names no mode: name edge, host or not-reached")

	broken.Sites[index].Mode = "operator"
	data, err = broken.Canonical()
	if err != nil {
		t.Fatalf("Canonical of a site with an unknown mode: %v", err)
	}
	expect(t, "an unreached site with an unknown mode", canonicalFindings(data),
		"sites.json does not parse: storesites: site "+key.String()+`: mode "operator" is none of edge, host and not-reached`)
}

func makerFindings(list storesites.List) []string {
	var findings []string
	rows := map[string]bool{}
	for _, row := range topology.Declared() {
		rows[row.Name()] = true
	}
	copied := map[string]bool{}
	for _, bucket := range bus.CopiedBuckets() {
		copied["KV_"+bucket] = true
	}
	sites := map[storesites.SiteKey]storesites.Site{}
	for _, site := range list.Sites {
		sites[site.SiteKey] = site
	}
	makers := map[string]int{}
	for _, store := range list.Stores {
		makers[store.Name]++
	}
	for _, store := range list.Stores {
		if makers[store.Name] > 1 {
			findings = append(findings, fmt.Sprintf("%s has %d makers: name one", store.Name, makers[store.Name]))
			makers[store.Name] = 0
			continue
		}
		if makers[store.Name] == 0 {
			continue
		}
		maker := store.Maker
		switch maker.Kind {
		case "":
			findings = append(findings, fmt.Sprintf("%s has no maker", store.Name))
		case storesites.MakerRow:
			if !rows[store.Name] {
				findings = append(findings, fmt.Sprintf("%s: its maker is a row, and topology.Declared() holds no row of it", store.Name))
			}
		case storesites.MakerBucketsCreate:
			if !copied[store.Name] {
				findings = append(findings, fmt.Sprintf("%s: its maker is envoy-infra buckets create, and bus.CopiedBuckets() holds no bucket of it", store.Name))
			}
		case storesites.MakerSessionListener:
			findings = append(findings, sessionListenerMaker(list, sites, store)...)
		case storesites.MakerOperatorStep:
			findings = append(findings, operatorStepMaker(list, store)...)
		}
	}
	return findings
}

// sessionListenerMaker is the finding of a session-listener maker that names no listed site of the
// store whose verbs hold CREATE and that the session listener reaches under its production
// settings.
func sessionListenerMaker(list storesites.List, sites map[storesites.SiteKey]storesites.Site, store storesites.Store) []string {
	if store.Maker.Site == nil {
		return []string{fmt.Sprintf("%s: its maker is the session listener's start, and it names no site", store.Name)}
	}
	site, ok := sites[*store.Maker.Site]
	if !ok || site.Store != store.Name || !slices.Contains(site.Verbs, storesites.VerbCreate) {
		return []string{fmt.Sprintf("%s: its maker is the session listener's start, and it names no listed site of the store whose verbs hold CREATE", store.Name)}
	}
	settings, _ := production(list, storesites.SessionListener)
	for _, reach := range site.Reached {
		if reach.Process == storesites.SessionListener && reach.Settings.Satisfied(settings) && store.Maker.Settings.Satisfied(settings) {
			return nil
		}
	}
	return []string{fmt.Sprintf("%s: its maker is the session listener's start, and the session listener does not reach its site under its production settings", store.Name)}
}

// operatorStepMaker is the finding of an operator-step maker whose settings a process's production
// settings satisfy, or whose store a process needs under its production settings: production would
// then need a store that only an operator makes.
func operatorStepMaker(list storesites.List, store storesites.Store) []string {
	var findings []string
	if len(store.Maker.Settings) == 0 {
		findings = append(findings, fmt.Sprintf("%s: its maker is an operator step under no setting", store.Name))
	}
	for _, p := range list.Processes {
		if len(store.Maker.Settings) > 0 && store.Maker.Settings.Satisfied(p.Settings) {
			findings = append(findings, fmt.Sprintf("%s: its maker is an operator step under settings %s's production settings hold", store.Name, p.Name))
		}
	}
	for _, need := range store.NeededBy {
		if settings, ok := production(list, need.Process); ok && need.Settings.Satisfied(settings) {
			findings = append(findings, fmt.Sprintf("%s: its maker is an operator step, and %s needs it under its production settings", store.Name, need.Process))
		}
	}
	return findings
}

// Each store a process needs has one maker that R ships: a row of the topology table, envoy-infra
// buckets create for a copied bucket, a site of the session listener's start that it reaches under
// its production settings, or, for a store only a value production does not set needs, an operator
// step.
func TestEachNeededStoreHasOneMakerThatTheReleaseHolds(t *testing.T) {
	t.Parallel()
	list := load(t)
	expect(t, "the register", makerFindings(list))

	noMaker := copyOf(t, list)
	store(&noMaker, "KV_envoy_merge_state", storesites.Maker{}).Maker = storesites.Maker{}
	expect(t, "the merge-state store with no maker", makerFindings(noMaker), "KV_envoy_merge_state has no maker")

	noRow := copyOf(t, list)
	store(&noRow, "ENVOY_NO_ROW", storesites.Maker{Kind: storesites.MakerRow})
	expect(t, "a row maker for a store the table lacks", makerFindings(noRow),
		"ENVOY_NO_ROW: its maker is a row, and topology.Declared() holds no row of it")

	notCopied := copyOf(t, list)
	store(&notCopied, "KV_legion_agents", storesites.Maker{}).Maker = storesites.Maker{Kind: storesites.MakerBucketsCreate}
	expect(t, "a buckets-create maker for KV_legion_agents", makerFindings(notCopied),
		"KV_legion_agents: its maker is envoy-infra buckets create, and bus.CopiedBuckets() holds no bucket of it")

	twice := copyOf(t, list)
	twice.Stores = append(twice.Stores, storesites.Store{Name: "KV_envoy_twice", Maker: storesites.Maker{Kind: storesites.MakerRow}}, storesites.Store{Name: "KV_envoy_twice", Maker: storesites.Maker{Kind: storesites.MakerRow}})
	expect(t, "a store with two makers", makerFindings(twice), "KV_envoy_twice has 2 makers: name one")

	selection := copyOf(t, list)
	process(&selection, storesites.WebhookListener, storesites.Settings{})
	fresh := storesites.Maker{Kind: storesites.MakerOperatorStep, Settings: storesites.Settings{"ENVOY_CONSUMER_NAMES": "fresh"}, Command: "consumernames.CreateSessionBucket"}
	consumers := store(&selection, "KV_envoy_session_consumers", fresh)
	consumers.NeededBy = append(consumers.NeededBy, storesites.Need{Process: storesites.WebhookListener, Settings: storesites.Settings{}})
	expect(t, "the selection bucket needed by the webhook listener under {}", makerFindings(selection),
		"KV_envoy_session_consumers: its maker is an operator step, and webhook-listener needs it under its production settings")
}

// siteStoreFindings names each site the register lists on a store the code declares nowhere: not a
// store of the register, whose makers tie each to the code (makerFindings), not a row of
// topology.Declared() and not a copied bucket (bus.CopiedBuckets). A site of no store sends a
// request that names none. The code rule matches every entry of a call whose store folds to no
// constant to that call, whatever the entry's store, so an entry left behind by a deleted store is
// stale to this check alone.
func siteStoreFindings(list storesites.List) []string {
	declared := map[string]bool{"": true}
	for _, store := range list.Stores {
		declared[store.Name] = true
	}
	for _, row := range topology.Declared() {
		declared[row.Name()] = true
	}
	for _, bucket := range bus.CopiedBuckets() {
		declared["KV_"+bucket] = true
	}
	var findings []string
	for _, site := range list.Sites {
		if !declared[site.Store] {
			findings = append(findings, fmt.Sprintf("%s names %s, which is no store of the register, row of topology.Declared() or copied bucket", site.SiteKey, site.Store))
		}
	}
	return findings
}

// Each site is listed on a store the code declares.
func TestEachSiteNamesADeclaredStore(t *testing.T) {
	t.Parallel()
	list := load(t)
	expect(t, "the register", siteStoreFindings(list))

	for _, row := range []struct{ pkg, store string }{
		{"github.com/sjawhar/envoy/internal/topology", "ENVOY_NO_ROW"},
		{"github.com/sjawhar/envoy/internal/bus", "KV_envoy_dropped"},
	} {
		stale := copyOf(t, list)
		index := slices.IndexFunc(stale.Sites, func(site storesites.Site) bool { return site.Package == row.pkg })
		if index < 0 {
			t.Fatalf("the register lists no site of %s", row.pkg)
		}
		site := stale.Sites[index]
		site.Store = row.store
		stale.Sites = append(stale.Sites, site)
		expect(t, "a site of "+row.pkg+" on "+row.store, siteStoreFindings(stale),
			site.SiteKey.String()+" names "+row.store+", which is no store of the register, row of topology.Declared() or copied bucket")
	}
}

// tablePasses are the functions of internal/topology that send a request on each row of the topology
// table they are given.
var tablePasses = []string{"Check", "applyStore"}

// rowSiteFindings names each row of topology.Declared() that the register leaves out of a call of
// tablePasses. Such a call's store folds to no constant, so the code rule cannot name the row.
func rowSiteFindings(list storesites.List) []string {
	stores := map[storesites.SiteKey]map[string]bool{}
	for _, site := range list.Sites {
		if site.Package != "github.com/sjawhar/envoy/internal/topology" || !slices.Contains(tablePasses, site.Function) {
			continue
		}
		call := site.SiteKey
		call.Store = ""
		if stores[call] == nil {
			stores[call] = map[string]bool{}
		}
		stores[call][site.Store] = true
	}
	var findings []string
	for _, pass := range tablePasses {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(stores)), func(call storesites.SiteKey) bool { return call.Function == pass }) {
			findings = append(findings, fmt.Sprintf("the register lists no site of internal/topology's %s", pass))
		}
	}
	for call, held := range stores {
		for _, row := range topology.Declared() {
			if !held[row.Name()] {
				findings = append(findings, fmt.Sprintf("sites.json lists the call of %s in internal/topology's %s without %s, a row of topology.Declared(): add the entry its other rows have there, with that store", filepath.Base(call.Call), call.Function, row.Name()))
			}
		}
	}
	slices.Sort(findings)
	return findings
}

// Each request the topology table's Apply and Check send is listed on each row of the table. R's
// copy is held to no table: it keeps the rows R declared.
func TestTheTablePassesAreListedOnEachRow(t *testing.T) {
	t.Parallel()
	list := load(t)
	expect(t, "the register", rowSiteFindings(list))

	lacking := copyOf(t, list)
	lacking.Sites = slices.DeleteFunc(lacking.Sites, func(site storesites.Site) bool {
		return site.Function == "Check" && site.Store == "OBJ_envoy_intake_bodies"
	})
	expect(t, "a register whose Check leaves a row out", rowSiteFindings(lacking),
		"sites.json lists the call of topology.readConfig in internal/topology's Check without OBJ_envoy_intake_bodies, a row of topology.Declared(): add the entry its other rows have there, with that store")

	renamed := copyOf(t, list)
	renamed.Sites = slices.DeleteFunc(renamed.Sites, func(site storesites.Site) bool { return site.Function == "applyStore" })
	expect(t, "a register with no site of the Apply", rowSiteFindings(renamed), "the register lists no site of internal/topology's applyStore")
}

// missingWords is the message of store missing that its maker's kind gives, before the server's
// answer, for a process with ENVOY_STREAMS_OPERATOR_MADE=1 that does not make the store with the
// variable unset: ErrBucketMissing's for a copied bucket, which envoy-infra buckets create makes,
// and for a store of a row or of the session listener's start the variable's refusal and that
// maker's repair.
func missingWords(store string, maker storesites.Maker) (string, bool) {
	switch maker.Kind {
	case storesites.MakerBucketsCreate:
		return store + ": bucket is missing; only `envoy-infra buckets create` creates it, with `--break-glass` until the auth service's cutover, and needs no writer stopped: nats: bucket not found", true
	case storesites.MakerRow:
		return store + " is missing, and ENVOY_STREAMS_OPERATOR_MADE=1 makes no store: the topology Job makes it from its table, and a change to the Job's pod template runs the Job again", true
	case storesites.MakerSessionListener:
		return store + " is missing, and ENVOY_STREAMS_OPERATOR_MADE=1 makes no store: restart the hub's session listener (envoy-nats-listener), whose start makes it", true
	}
	return "", false
}

// checkRepairs holds text, the message of a store missing, for each store of list whose maker is
// no operator step, to the words its maker's kind gives (missingWords).
func checkRepairs(list storesites.List, text func(stream string) string) []string {
	var findings []string
	for _, store := range list.Stores {
		if store.Maker.Kind == storesites.MakerOperatorStep {
			continue
		}
		want, ok := missingWords(store.Name, store.Maker)
		if !ok {
			findings = append(findings, fmt.Sprintf("%s: its maker's kind %q has no message", store.Name, store.Maker.Kind))
			continue
		}
		if got := text(store.Name); got != want {
			findings = append(findings, fmt.Sprintf("%s: its maker is %s, whose message is %q, and the bus gives %q", store.Name, store.Maker.Kind, want, got))
		}
	}
	return findings
}

// busText is the message internal/bus gives a missing store, with the variable set, to a process
// that does not make it with the variable unset, before the server's answer.
func busText(stream string) string {
	return bus.MissingStore(stream, true, false, nil).Error()
}

// Each needed store's message, when the hub lacks it, names the repair of its maker and no other:
// envoy-infra buckets create for a copied bucket, the topology Job for a row, and the session
// listener's restart for a store of its start.
func TestEachNeededStoreNamesTheRepairOfItsMaker(t *testing.T) {
	t.Parallel()
	list := load(t)
	expect(t, "the register", checkRepairs(list, busText))

	const (
		rolesAsRow    = "KV_envoy_roles is missing, and ENVOY_STREAMS_OPERATOR_MADE=1 makes no store: the topology Job makes it from its table, and a change to the Job's pod template runs the Job again"
		rolesMissing  = "KV_envoy_roles: bucket is missing; only `envoy-infra buckets create` creates it, with `--break-glass` until the auth service's cutover, and needs no writer stopped: nats: bucket not found"
		rolesNamesJob = rolesMissing + "; the topology Job makes it from its table, and a change to the Job's pod template runs the Job again"
	)
	asRow := copyOf(t, list)
	store(&asRow, "KV_envoy_roles", storesites.Maker{}).Maker = storesites.Maker{Kind: storesites.MakerRow}
	expect(t, "a copied bucket whose maker is a row", checkRepairs(asRow, busText),
		fmt.Sprintf("KV_envoy_roles: its maker is row, whose message is %q, and the bus gives %q", rolesAsRow, rolesMissing))

	topologyJob := func(stream string) string {
		if stream == "KV_envoy_roles" {
			return rolesNamesJob
		}
		return busText(stream)
	}
	expect(t, "a copied bucket's message that names the topology Job", checkRepairs(list, topologyJob),
		fmt.Sprintf("KV_envoy_roles: its maker is buckets-create, whose message is %q, and the bus gives %q", rolesMissing, rolesNamesJob))
}

func readFindings(list storesites.List) []string {
	var findings []string
	for _, site := range list.Sites {
		if site.Store == "" {
			continue
		}
		for _, read := range site.Reached {
			if read.Use != storesites.UseRead || opened(list, site.Store, read) {
				continue
			}
			findings = append(findings, fmt.Sprintf("%s reads %s for %s under %s, and no listed open or probe of %s opens it under those settings", site.SiteKey, site.Store, read.Process, read.Settings, read.Process))
		}
	}
	return findings
}

// opened is whether a reach of use open or probe of read's process opens store under settings
// that read's settings satisfy.
func opened(list storesites.List, store string, read storesites.Reach) bool {
	for _, site := range list.Sites {
		if site.Store != store {
			continue
		}
		for _, reach := range site.Reached {
			if reach.Process == read.Process && (reach.Use == storesites.UseOpen || reach.Use == storesites.UseProbe) && reach.Settings.Satisfied(read.Settings) {
				return true
			}
		}
	}
	return false
}

// Each call on a store already open is on a store that the same process opens, or probes, under
// settings that the call's settings satisfy.
func TestEachReadIsOnAStoreTheSameProcessOpens(t *testing.T) {
	t.Parallel()
	list := load(t)
	expect(t, "the register", readFindings(list))

	unopened := copyOf(t, list)
	read := storesites.Reach{Process: storesites.WebhookListener, Settings: storesites.Settings{}, Use: storesites.UseRead}
	key := plant(&unopened, "KV_envoy_unopened", []storesites.Verb{storesites.VerbInfo}, read)
	expect(t, "a read of a store no open reaches", readFindings(unopened),
		key.String()+" reads KV_envoy_unopened for webhook-listener under {}, and no listed open or probe of webhook-listener opens it under those settings")
}

// switched is whether each process of the list may run with ENVOY_STREAMS_OPERATOR_MADE: each
// process that is no maker alone.
func switched(list storesites.List) map[string]bool {
	may := map[string]bool{}
	for _, p := range list.Processes {
		may[p.Name] = !p.MakerOnly
	}
	return may
}

func openFindings(list storesites.List) []string {
	switches := switched(list)
	needs := map[string][]storesites.Need{}
	for _, store := range list.Stores {
		needs[store.Name] = append(needs[store.Name], store.NeededBy...)
	}
	var findings []string
	for _, site := range list.Sites {
		if site.Mode != "" {
			continue
		}
		for _, reach := range site.Reached {
			if reach.Use != storesites.UseOpen || !switches[reach.Process] {
				continue
			}
			if slices.ContainsFunc(needs[site.Store], func(need storesites.Need) bool {
				return need.Process == reach.Process && need.Settings.Satisfied(reach.Settings)
			}) {
				continue
			}
			findings = append(findings, fmt.Sprintf("%s: %s opens it under %s, and stores holds no need of it by %s that those settings satisfy", site.Store, reach.Process, reach.Settings, reach.Process))
		}
	}
	slices.Sort(findings)
	return slices.Compact(findings)
}

// Each store that a process that may run with ENVOY_STREAMS_OPERATOR_MADE opens under some settings
// is a needed store of the list, with a need by that process under those settings, so the start
// set and the makers' rule see it.
func TestEachOpenedStoreIsANeededStore(t *testing.T) {
	t.Parallel()
	list := load(t)
	expect(t, "the register", openFindings(list))

	dropped := copyOf(t, list)
	dropped.Stores = slices.DeleteFunc(dropped.Stores, func(store storesites.Store) bool { return store.Name == "KV_envoy_merge_state" })
	expect(t, "the register without KV_envoy_merge_state's store", openFindings(dropped),
		`KV_envoy_merge_state: dispatch opens it under {"DISPATCH_APP_CLIENT_ID":"<set>","DISPATCH_APP_PEM_B64":"<set>"}, and stores holds no need of it by dispatch that those settings satisfy`,
		`KV_envoy_merge_state: webhook-listener opens it under {"ENVOY_WEBHOOKS":"github,slack"}, and stores holds no need of it by webhook-listener that those settings satisfy`)
}

func gateFindings(list storesites.List) []string {
	switches := switched(list)
	var findings []string
	for _, site := range list.Sites {
		writes := slices.DeleteFunc(slices.Clone(site.Verbs), func(verb storesites.Verb) bool { return !verb.Write() })
		if site.Gate != "" || len(writes) == 0 {
			continue
		}
		var reachers []string
		for _, reach := range site.Reached {
			if switches[reach.Process] {
				reachers = append(reachers, reach.Process)
			}
		}
		if len(reachers) == 0 {
			continue
		}
		slices.Sort(reachers)
		findings = append(findings, fmt.Sprintf("%s sends %s, is reached by %s, and names no gate: name what stops the write while %s is on",
			site.SiteKey, joinVerbs(writes), strings.Join(slices.Compact(reachers), " and "), bus.StreamsOperatorMadeEnvVar))
	}
	return findings
}

func joinVerbs(verbs []storesites.Verb) string {
	names := make([]string, len(verbs))
	for index, verb := range verbs {
		names[index] = string(verb)
	}
	return strings.Join(names, " and ")
}

// Each site whose verbs hold a write and that a process that may run with
// ENVOY_STREAMS_OPERATOR_MADE reaches names its gate, what stops the write while the variable is on.
func TestEachWriteSiteNamesItsGate(t *testing.T) {
	t.Parallel()
	list := load(t)
	expect(t, "the register", gateFindings(list))

	ungated := copyOf(t, list)
	key := storesites.SiteKey{Package: "github.com/sjawhar/envoy/internal/dispatch/redeliver", Function: "OpenState", Call: "github.com/sjawhar/envoy/internal/bus.EnsureKeyValue", Store: "KV_envoy_webhook_redelivery"}
	index := slices.IndexFunc(ungated.Sites, func(site storesites.Site) bool { return site.SiteKey == key })
	if index < 0 {
		t.Fatalf("the register lists no site %s", key)
	}
	ungated.Sites[index].Gate = ""
	expect(t, "the redelivery bucket's open with no gate", gateFindings(ungated),
		key.String()+" sends CREATE and UPDATE, is reached by dispatch, and names no gate: name what stops the write while ENVOY_STREAMS_OPERATOR_MADE is on")
}

func startSetFindings(list storesites.List, release storesites.Release) []string {
	needed := map[string]bool{}
	for _, store := range list.Stores {
		needed[store.Name] = true
	}
	makersOnly := map[string]bool{}
	for _, p := range list.Processes {
		makersOnly[p.Name] = p.MakerOnly
	}
	var findings []string
	for _, site := range list.Sites {
		if !needed[site.Store] {
			continue
		}
		for _, reach := range site.Reached {
			if reach.Use != storesites.UseOpen || reach.When != storesites.WhenStart || makersOnly[reach.Process] {
				continue
			}
			run, _ := production(list, reach.Process)
			run = run.With(reach.Settings)
			if !slices.Contains(release.StartSet(reach.Process, run), site.Store) {
				findings = append(findings, fmt.Sprintf("%s opens %s at start for %s under %s, and R's start set for that run lacks it: open it after readiness", site.SiteKey, site.Store, reach.Process, reach.Settings))
			}
		}
	}
	return findings
}

// A site that opens a store a process needs at start opens one of R's start set for that run, so a
// later release that adds a store opens it only after readiness; a probe is exempt.
func TestASiteReachedAtStartOpensOnlyAStoreOfTheReleasesStartSet(t *testing.T) {
	t.Parallel()
	list := load(t)
	release, err := storesites.R()
	if err != nil {
		t.Fatalf("R: %v", err)
	}
	expect(t, "the register", startSetFindings(list, release))

	later := copyOf(t, list)
	process(&later, storesites.WebhookListener, storesites.Settings{})
	store(&later, "KV_envoy_later", storesites.Maker{Kind: storesites.MakerRow}).NeededBy = []storesites.Need{{Process: storesites.WebhookListener, Settings: storesites.Settings{}}}
	open := storesites.Reach{Process: storesites.WebhookListener, Settings: storesites.Settings{}, Use: storesites.UseOpen, When: storesites.WhenStart, By: "start"}
	key := plant(&later, "KV_envoy_later", []storesites.Verb{storesites.VerbInfo}, open)
	probe := storesites.Reach{Process: storesites.WebhookListener, Settings: storesites.Settings{}, Use: storesites.UseProbe, When: storesites.WhenStart, By: "start", Probe: &storesites.Probe{Absent: "no store", Refused: "no store"}}
	plant(&later, "KV_envoy_later", []storesites.Verb{storesites.VerbInfo}, probe)
	expect(t, "a start-marked open of a needed store outside R's start set", startSetFindings(later, release),
		key.String()+" opens KV_envoy_later at start for webhook-listener under {}, and R's start set for that run lacks it: open it after readiness")
}

// natsGoRequire is go.mod's require line of nats.go.
var natsGoRequire = regexp.MustCompile(`(?m)^\s*(?:require\s+)?github\.com/nats-io/nats\.go\s+(\S+)`)

func versionFindings(goMod []byte) []string {
	match := natsGoRequire.FindSubmatch(goMod)
	if match == nil {
		return []string{"go.mod requires no github.com/nats-io/nats.go"}
	}
	if version := string(match[1]); version != storesites.NATSGoVersion {
		return []string{fmt.Sprintf("go.mod requires nats.go %s, and storesites.Methods was read at %s: read nats.go %s's methods that send a $JS.API.STREAM. request again, update Methods, then NATSGoVersion", version, storesites.NATSGoVersion, version)}
	}
	return nil
}

// The method table names the nats.go version go.mod requires, so a move to another version fails
// here until the table is read again at it.
func TestTheMethodTableNamesTheModulesNATSGoVersion(t *testing.T) {
	t.Parallel()
	// The module's go.mod: //packages/envoy:go.mod in the test's runfiles under Bazel, which lays
	// it out at the same path from the package's directory as the source tree does.
	goMod, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatalf("read the module's go.mod: %v", err)
	}
	expect(t, "go.mod", versionFindings(goMod))
	moved := natsGoRequire.ReplaceAll(goMod, []byte("\tgithub.com/nats-io/nats.go v1.0.0"))
	expect(t, "go.mod at nats.go v1.0.0", versionFindings(moved),
		"go.mod requires nats.go v1.0.0, and storesites.Methods was read at "+storesites.NATSGoVersion+": read nats.go v1.0.0's methods that send a $JS.API.STREAM. request again, update Methods, then NATSGoVersion")
}

func namingFindings(list storesites.List) []string {
	processes := map[string]storesites.Process{}
	for _, p := range list.Processes {
		processes[p.Name] = p
	}
	events := map[storesites.Event]bool{}
	for _, event := range list.Events {
		events[event] = true
	}
	var findings []string
	for _, p := range list.Processes {
		if p.ServingPoint != "" && p.Readiness == nil {
			findings = append(findings, fmt.Sprintf("%s serves at %s and names no readiness probe", p.Name, p.ServingPoint))
		}
	}
	for _, site := range list.Sites {
		for _, reach := range site.Reached {
			p, ok := processes[reach.Process]
			if !ok {
				findings = append(findings, fmt.Sprintf("%s names process %q, which the list does not hold", site.SiteKey, reach.Process))
				continue
			}
			for _, key := range slices.Sorted(maps.Keys(reach.Settings)) {
				if _, known := p.Settings[key]; !known {
					findings = append(findings, fmt.Sprintf("%s names setting %s for %s, which is no setting of %s's settings", site.SiteKey, key, p.Name, p.Name))
				}
			}
			if name, ok := strings.CutPrefix(reach.By, storesites.ByEvent); ok && !events[storesites.Event{Name: name, Process: p.Name}] {
				findings = append(findings, fmt.Sprintf("%s is reached by event %s of %s, which the list's events do not hold", site.SiteKey, name, p.Name))
			}
		}
	}
	return findings
}

// Each reach names a process of the list, an event of the list and a setting of that process, and
// each process with a serving point has its readiness probe.
func TestEachSiteNamesAKnownProcessEventAndSetting(t *testing.T) {
	t.Parallel()
	list := load(t)
	expect(t, "the register", namingFindings(list))

	unknown := copyOf(t, list)
	key := plant(&unknown, "KV_envoy_planted", []storesites.Verb{storesites.VerbInfo}, storesites.Reach{Process: "nobody", Settings: storesites.Settings{}, Use: storesites.UseRead})
	expect(t, "a reach of an unknown process", namingFindings(unknown), key.String()+` names process "nobody", which the list does not hold`)

	setting := copyOf(t, list)
	process(&setting, storesites.WebhookListener, storesites.Settings{})
	key = plant(&setting, "KV_envoy_planted", []storesites.Verb{storesites.VerbInfo}, storesites.Reach{Process: storesites.WebhookListener, Settings: storesites.Settings{"ENVOY_NO_SUCH_SETTING": "1"}, Use: storesites.UseRead})
	expect(t, "a reach under an unknown setting", namingFindings(setting), key.String()+" names setting ENVOY_NO_SUCH_SETTING for webhook-listener, which is no setting of webhook-listener's settings")

	event := copyOf(t, list)
	process(&event, storesites.Dispatch, storesites.Settings{})
	key = plant(&event, "KV_envoy_planted", []storesites.Verb{storesites.VerbInfo}, storesites.Reach{Process: storesites.Dispatch, Settings: storesites.Settings{}, Use: storesites.UseOpen, When: storesites.WhenAfterReadiness, By: storesites.ByEvent + "no-such-event"})
	expect(t, "a reach by an unknown event", namingFindings(event), key.String()+" is reached by event no-such-event of dispatch, which the list's events do not hold")

	unprobed := copyOf(t, list)
	served := process(&unprobed, storesites.DispatchListener, storesites.Settings{})
	served.ServingPoint, served.Readiness = "/v1/sessions", nil
	expect(t, "a serving process with no readiness probe", namingFindings(unprobed), "dispatch-listener serves at /v1/sessions and names no readiness probe")
}

// parsable is an entry of the register whose reach is replaced in each case below.
const parsable = `{
  "processes": [],
  "sites": [
    {
      "package": "github.com/sjawhar/envoy/internal/bus",
      "function": "open",
      "call": "(github.com/nats-io/nats.go.JetStreamManager).StreamInfo",
      "store": "ENVOY_NOTIFICATIONS",
      "ordinal": 0,
      "verbs": [VERBS],
      "reached": [REACH]
    }
  ],
  "helpers": [],
  "stores": [],
  "binds": [],
  "events": []
}
`

func entry(verbs, reach string) []byte {
	return []byte(strings.NewReplacer("VERBS", verbs, "REACH", reach).Replace(parsable))
}

// Parse refuses an entry whose fields do not fit: when or by on a reach that neither opens nor
// probes, a probe's answers on a reach that does not probe, and a verb no $JS.API.STREAM. request
// has.
func TestParseRefusesAnEntryWhoseFieldsDoNotFit(t *testing.T) {
	t.Parallel()
	read := `{"process": "dispatch", "settings": {}, "use": "read"}`
	if _, err := storesites.Parse(entry(`"INFO"`, read)); err != nil {
		t.Fatalf("Parse of a read: %v", err)
	}
	for name, data := range map[string][]byte{
		"a read marked start":        entry(`"INFO"`, `{"process": "dispatch", "settings": {}, "use": "read", "when": "start"}`),
		"an open with a probe":       entry(`"INFO"`, `{"process": "dispatch", "settings": {}, "use": "open", "when": "start", "by": "start", "probe": {"absent": "x", "refused": "y", "production": true}}`),
		"an unknown verb":            entry(`"INFO", "STEAL"`, read),
		"an unknown field of a site": []byte(strings.Replace(string(entry(`"INFO"`, read)), `"ordinal": 0,`, `"ordinal": 0, "line": 12,`, 1)),
	} {
		if _, err := storesites.Parse(data); err == nil {
			t.Errorf("Parse takes %s", name)
		}
	}
}

// releaseSHA256 is the SHA-256 of release-r.json as R shipped it: the start set of every later
// release is read from that copy, so a change to it would move the bar each release is held to.
const releaseSHA256 = "bd27869be6c5f78b0f3272adfc8a52daacdfb2147dc6b1c9cc0b6c02025c70fa"

// release-r.json keeps the bytes R shipped: a later change edits sites.json alone.
func TestTheReleaseCopyIsUnchanged(t *testing.T) {
	t.Parallel()
	if got := fmt.Sprintf("%x", sha256.Sum256(storesites.ReleaseJSON())); got != releaseSHA256 {
		t.Errorf("release-r.json's SHA-256 is %s, want %s: R's copy changed", got, releaseSHA256)
	}
}

// R reads release-r.json leniently: a field Release does not know is skipped, so a later schema
// of the list cannot break the read of R's copy, which no change edits.
func TestTheReleaseCopyIsReadLeniently(t *testing.T) {
	t.Parallel()
	if _, err := storesites.R(); err != nil {
		t.Fatalf("R: %v", err)
	}
	release, err := storesites.ParseRelease([]byte(`{
  "processes": [{"name": "dispatch", "command": ["envoy-dispatch"], "settings": {"ENVOY_NATS_REPLICAS": "3"}, "later": true}],
  "sites": [{"package": "p", "function": "f", "call": "c", "store": "KV_x", "ordinal": 0, "verbs": ["INFO"], "later": 1,
    "reached": [{"process": "dispatch", "settings": {}, "use": "open", "when": "start", "by": "start", "later": "x"}]}],
  "stores": [{"name": "KV_x", "needed_by": [{"process": "dispatch", "settings": {}}], "maker": {"kind": "row"}, "later": []}],
  "later": {}
}`))
	if err != nil {
		t.Fatalf("ParseRelease of a copy with fields it does not know: %v", err)
	}
	if got := release.StartSet(storesites.Dispatch, storesites.Settings{"ENVOY_NATS_REPLICAS": "3"}); !slices.Equal(got, []string{"KV_x"}) {
		t.Errorf("the start set of that copy is %q, want [KV_x]", got)
	}
}

// Needed names the stores R's copy lists as needed by one process under a run's settings: a need
// under a setting value counts only for a run that sets that value, and another process's need
// never counts.
func TestTheReleaseNamesTheStoresAProcessNeedsUnderARunsSettings(t *testing.T) {
	t.Parallel()
	release, err := storesites.ParseRelease([]byte(`{
  "processes": [{"name": "dispatch", "settings": {}}, {"name": "webhook-listener", "settings": {}}],
  "stores": [
    {"name": "KV_b", "needed_by": [{"process": "dispatch", "settings": {"DISPATCH_APP_CLIENT_ID": "<set>"}}]},
    {"name": "KV_a", "needed_by": [{"process": "dispatch", "settings": {}}]},
    {"name": "KV_c", "needed_by": [{"process": "webhook-listener", "settings": {}}]}
  ]
}`))
	if err != nil {
		t.Fatalf("ParseRelease: %v", err)
	}
	if got := release.Needed(storesites.Dispatch, storesites.Settings{}); !slices.Equal(got, []string{"KV_a"}) {
		t.Errorf("Needed without the App key is %q, want [KV_a]", got)
	}
	if got := release.Needed(storesites.Dispatch, storesites.Settings{"DISPATCH_APP_CLIENT_ID": "x"}); !slices.Equal(got, []string{"KV_a", "KV_b"}) {
		t.Errorf("Needed with the App key is %q, want [KV_a KV_b]", got)
	}
}
