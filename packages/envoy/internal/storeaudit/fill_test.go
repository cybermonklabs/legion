package storeaudit_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// switched are the processes the variable, ENVOY_STREAMS_OPERATOR_MADE, switches: those that may
// run with it, in the order of the register's constants.
var switched = []string{storesites.WebhookListener, storesites.DispatchListener, storesites.Dispatch}

// makerOf is the register's maker of store.
func makerOf(list storesites.List, store string) (storesites.Maker, bool) {
	for _, s := range list.Stores {
		if s.Name == store {
			return s.Maker, true
		}
	}
	return storesites.Maker{}, false
}

// neededStores are the stores of the register that p needs under run.
func neededStores(list storesites.List, p string, run storesites.Settings) []string {
	var stores []string
	for _, s := range list.Stores {
		if slices.ContainsFunc(s.NeededBy, func(n storesites.Need) bool { return n.Process == p && n.Settings.Satisfied(run) }) {
			stores = append(stores, s.Name)
		}
	}
	return stores
}

// createsStore is whether a site the register lists, reached by p under run, can create store.
func createsStore(list storesites.List, p string, run storesites.Settings, store string) bool {
	for _, site := range list.Sites {
		if site.Store != store || !slices.Contains(site.Verbs, storesites.VerbCreate) {
			continue
		}
		if slices.ContainsFunc(site.Reached, func(r storesites.Reach) bool { return r.Process == p && r.Settings.Satisfied(run) }) {
			return true
		}
	}
	return false
}

// makeStores makes each of stores on acc by its register maker, with the switch unset: a copied
// bucket by `envoy-infra buckets create`, which makes each of bus.CopiedBuckets, a bucket no process
// needs and the register lists no maker of among them; a row by the table's Apply; a store of the
// session listener's by that listener's start. It answers what each maker did, for the report.
func (c *cluster) makeStores(t testing.TB, list storesites.List, acc *runAccount, stores []string, replicas int) []string {
	t.Helper()
	var buckets, rows, sessionListener []string
	for _, store := range stores {
		maker, ok := makerOf(list, store)
		if !ok && slices.Contains(bus.CopiedBuckets(), strings.TrimPrefix(store, "KV_")) {
			maker, ok = storesites.Maker{Kind: storesites.MakerBucketsCreate}, true
		}
		if !ok {
			t.Fatalf("the register lists no maker of %s", store)
		}
		switch maker.Kind {
		case storesites.MakerBucketsCreate:
			buckets = append(buckets, strings.TrimPrefix(store, "KV_"))
		case storesites.MakerRow:
			rows = append(rows, store)
		case storesites.MakerSessionListener:
			sessionListener = append(sessionListener, store)
		default:
			t.Fatalf("the rig makes no store of the maker kind %s (%s)", maker.Kind, store)
		}
	}
	var applied []string
	apply := func() {
		if len(rows) == 0 {
			return
		}
		changes, err := c.apply(t, acc, rows)
		if err != nil {
			t.Fatalf("apply the rows %v on %s: %v", rows, acc.name, err)
		}
		applied = append(applied, fmt.Sprintf("apply %v: %v", rows, changes))
	}
	var did []string
	if len(buckets) > 0 {
		did = append(did, c.bucketsCreateBeside(t, acc, buckets, replicas, apply))
	} else {
		apply()
	}
	did = append(did, applied...)
	if len(sessionListener) > 0 {
		p := processNamed(t, list, storesites.SessionListener)
		did = append(did, c.runMakers(t, list, acc, []run{productionRun(p, "", untagged, false)}, sessionListener, false)...)
	}
	return did
}

// bucketsCommand is `envoy-infra buckets create` on a run account as its admin, its replies under
// targetInbox, the operator's maker of a copied bucket, with an environment holding no
// ENVOY_STREAMS_OPERATOR_MADE. Made on the test's goroutine, it runs on any (run).
type bucketsCommand struct {
	ctx                     context.Context
	binary, url, seed, home string
}

// bucketsCreateCommand is the bucketsCommand of acc.
func (c *cluster) bucketsCreateCommand(t testing.TB, acc *runAccount) bucketsCommand {
	t.Helper()
	seed := filepath.Join(t.TempDir(), "admin.seed")
	if err := os.WriteFile(seed, []byte(acc.seed), 0o600); err != nil {
		t.Fatal(err)
	}
	return bucketsCommand{ctx: testwait.Context(t), binary: envoyInfra(t), url: c.URLs[0], seed: seed, home: t.TempDir()}
}

// run makes buckets at replicas, and answers what it did, for the report, its command line and
// output, for the log, and its error.
func (b bucketsCommand) run(buckets []string, replicas int) (did, log string, err error) {
	args := []string{"buckets", "create", "--nats", b.url, "--inbox-prefix", targetInbox, "--replicas", strconv.Itoa(replicas)}
	for _, bucket := range buckets {
		args = append(args, "--bucket", bucket)
	}
	cmd := exec.CommandContext(b.ctx, b.binary, args...)
	cmd.Env = []string{"NATS_NKEY_SEED_FILE=" + b.seed, "HOME=" + b.home}
	out, err := cmd.CombinedOutput()
	return fmt.Sprintf("envoy-infra buckets create %v at %d copies", buckets, replicas), fmt.Sprintf("$ envoy-infra %s\n%s", strings.Join(args, " "), out), err
}

// bucketsCreate runs acc's bucketsCommand of buckets at replicas and answers what it did.
func (c *cluster) bucketsCreate(t testing.TB, acc *runAccount, buckets []string, replicas int) string {
	t.Helper()
	return c.bucketsCreateBeside(t, acc, buckets, replicas, func() {})
}

// bucketsCreateBeside runs acc's bucketsCommand of buckets at replicas on a goroutine of its own
// while beside runs on the test's, which makes other stores, and answers what the command did once
// both have ended.
func (c *cluster) bucketsCreateBeside(t testing.TB, acc *runAccount, buckets []string, replicas int, beside func()) string {
	t.Helper()
	command := c.bucketsCreateCommand(t, acc)
	var did, log string
	var err error
	created := make(chan struct{})
	go func() {
		defer close(created)
		did, log, err = command.run(buckets, replicas)
	}()
	beside()
	<-created
	t.Log(log)
	if err != nil {
		t.Fatalf("envoy-infra buckets create on %s: %v", acc.name, err)
	}
	return did
}

// copiedBuckets are the register's buckets whose maker is `envoy-infra buckets create`, by their
// own names.
func copiedBuckets(list storesites.List) []string {
	var buckets []string
	for _, s := range list.Stores {
		if s.Maker.Kind == storesites.MakerBucketsCreate {
			buckets = append(buckets, strings.TrimPrefix(s.Name, "KV_"))
		}
	}
	return buckets
}

// applyWidth is how many rows the rig's Apply makes at once. A hub that makes all of them at once,
// beside the other runs of a loaded Job, leaves a create unanswered past bus.RequestTimeout.
const applyWidth = 4

// apply runs the table's Apply of the rows named (all of topology.Declared() where none is named)
// on acc as its admin, applyWidth rows at a time: Apply reads and makes each row's stream and its
// consumers alone, so its changes are those of the rows' Applies in the table's order. A row whose
// request went unanswered, which may have been applied, or that the hub answered as momentarily
// unavailable (reconcile.IsMomentary), is read and applied again after namesPoll: neither is a
// refusal, and the first hub judges the configurations Apply leaves (fillFirst), not its changes.
func (c *cluster) apply(t testing.TB, acc *runAccount, named []string) ([]reconcile.Change, error) {
	t.Helper()
	conn := c.admin(t, acc, 0)
	defer conn.Close()
	var stores []topology.Store
	for _, store := range topology.Declared() {
		if len(named) == 0 || slices.Contains(named, store.Name()) {
			stores = append(stores, store)
		}
	}
	const bound = 2 * time.Minute
	ctx, cancel := context.WithTimeout(testwait.Context(t), bound)
	defer cancel()
	changes := make([][]reconcile.Change, len(stores))
	errs := make([]error, len(stores))
	slots := make(chan struct{}, applyWidth)
	var applied sync.WaitGroup
	for i, store := range stores {
		applied.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			testwait.Holds(bound, namesPoll, func() bool {
				made, err := reconcile.Apply(ctx, conn, []topology.Store{store})
				changes[i], errs[i] = append(changes[i], made...), err
				return err == nil || ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) && !reconcile.IsMomentary(err)
			})
		})
	}
	applied.Wait()
	return slices.Concat(changes...), errors.Join(errs...)
}

// runMakers starts each of runs, makers with the switch unset, on acc under a calloutd of their
// own in that account, and stops them all at once, and their calloutd, once they have made what
// they were run for: where serve, once each reaches its serving point (a maker on a hub that lacks
// the buckets it copies makes its own stores and then waits for those, never serving), and with
// wants, once the account holds each store wants names, which a maker may make only after it
// serves. The run's own calloutd then starts with none of their connections in its read. It answers
// each maker's command, arguments and settings, what each did, and each line of its output that
// names a store (the session listener's own line among them).
func (c *cluster) runMakers(t testing.TB, list storesites.List, acc *runAccount, runs []run, wants []string, serve bool) []string {
	t.Helper()
	tokens := filepath.Join(t.TempDir(), "tokens")
	if err := os.Mkdir(tokens, 0o700); err != nil {
		t.Fatal(err)
	}
	var entries []string
	var launches []*launch
	for _, r := range runs {
		id := identityOf(r.process, r.settings)
		token := filepath.Join(tokens, id.serviceAccount)
		if err := os.WriteFile(token, []byte(rand.Text()+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, id.entry())
		conn := connectionSettings{natsURLs: strings.Join(c.URLs, ","), tokenFile: token, home: homeDir(t), withAdded: true, redelivery: "10s"}
		if r.process.Command[0] == "envoy-dispatch" {
			conn.database = dispatchDatabase(t)
			conn.github = githubStandIn(t)
		}
		launches = append(launches, newLaunch(t, r.process, r.settings, untagged, conn))
	}
	c.startCallout(t, acc, tokens, "", entries)
	defer c.StopCallout(t)
	var did []string
	for _, l := range launches {
		var settings []string
		for _, key := range slices.Sorted(maps.Keys(l.env)) {
			settings = append(settings, key+"="+l.env[key])
		}
		did = append(did, fmt.Sprintf("%s maker: command %q, settings %q", l.name, append([]string{l.process.Command[0]}, l.args...), settings))
	}
	var starts []*started
	for i, l := range launches {
		starts = append(starts, l.start(t, l.name+" maker on "+acc.name))
		// Dispatch's start refuses a hub without ENVOY_NOTIFICATIONS, which the session listener's
		// start makes before its /v1 routes serve, so the makers after it start once it serves.
		if l.process.Name == storesites.SessionListener && i < len(launches)-1 {
			if _, ok := l.servingPoint(t, starts[i], 3*time.Minute, nil); !ok {
				t.Fatalf("the maker %s reached no serving point on %s:\n%s", l.name, acc.name, starts[i].Output.String())
			}
		}
	}
	if serve {
		for i, l := range launches {
			if after, ok := l.servingPoint(t, starts[i], 3*time.Minute, nil); ok {
				did = append(did, fmt.Sprintf("%s served after %s", l.name, after.Round(time.Millisecond)))
			} else {
				t.Errorf("the maker %s reached no serving point on %s:\n%s", l.name, acc.name, starts[i].Output.String())
			}
		}
	}
	if len(wants) > 0 {
		conn := c.admin(t, acc, 0)
		waited := time.Now()
		testwait.UntilPolling(t, namesPoll, fmt.Sprintf("%v made on %s, each with its leader", wants, acc.name), func() ([]string, bool) {
			waiting := unled(t, conn, wants)
			return waiting, len(waiting) == 0
		})
		conn.Close()
		did = append(did, fmt.Sprintf("%v made, after a wait of %s", wants, time.Since(waited).Round(time.Millisecond)))
	}
	stores := storeNames(list)
	for _, s := range starts {
		if !s.exited() {
			s.Terminate(t)
		}
	}
	for i, s := range starts {
		s.WaitExit(t, "SIGTERM at the end of its run")
		for _, line := range namingLines(s.Output.String(), stores) {
			did = append(did, launches[i].name+": "+line)
		}
	}
	return did
}

// fillControl fills acc as p's control hub: each store p needs under run at which the register
// names no create site of p, made by its maker.
func (c *cluster) fillControl(t testing.TB, list storesites.List, acc *runAccount, p string, run storesites.Settings) []string {
	t.Helper()
	var stores []string
	for _, store := range neededStores(list, p, run) {
		if !createsStore(list, p, run, store) {
			stores = append(stores, store)
		}
	}
	return c.makeStores(t, list, acc, stores, replicasOf(run))
}

// fillApplied fills acc as the applied hub: `envoy-infra buckets create` beside the table's Apply,
// which make different stores, then the session listener, each run as the register gives it with
// the switch unset.
func (c *cluster) fillApplied(t testing.TB, list storesites.List, acc *runAccount) []string {
	t.Helper()
	var changes []reconcile.Change
	created := c.bucketsCreateBeside(t, acc, copiedBuckets(list), 3, func() {
		var err error
		if changes, err = c.apply(t, acc, nil); err != nil {
			t.Fatalf("apply the table on %s: %v", acc.name, err)
		}
	})
	did := []string{created, fmt.Sprintf("apply: %v", changes)}
	p := processNamed(t, list, storesites.SessionListener)
	return append(did, c.runMakers(t, list, acc, []run{productionRun(p, "", untagged, false)}, nil, true)...)
}

// firstHubSettings are the settings of the first hub's makers: production's, with the switch
// unset, at one copy.
func firstHubSettings(p storesites.Process) storesites.Settings {
	settings := maps.Clone(p.Settings)
	settings[operatorMade] = ""
	settings["ENVOY_NATS_REPLICAS"] = "1"
	return settings
}

func firstHubMakers(t testing.TB, list storesites.List) []run {
	t.Helper()
	var makers []run
	for _, name := range append([]string{storesites.SessionListener}, switched...) {
		p := processNamed(t, list, name)
		makers = append(makers, run{process: p, settings: firstHubSettings(p), build: untagged})
	}
	return makers
}

func ownedStores(list storesites.List, makers []run) []string {
	owned := map[string]bool{}
	for _, site := range list.Sites {
		if slices.ContainsFunc(makers, func(m run) bool { return createsStore(list, m.process.Name, m.settings, site.Store) }) {
			owned[site.Store] = true
		}
	}
	return slices.Sorted(maps.Keys(owned))
}

// unmadeStores are the stores of owned that before lacks. The Apply makes such a store itself, so a
// row that differs from the owning code's settings would show in no comparison.
func unmadeStores(owned []string, before map[string]json.RawMessage) []string {
	return slices.DeleteFunc(slices.Clone(owned), func(store string) bool {
		_, has := before[store]
		return has
	})
}

// fillFirst fills acc as the first hub: every copied bucket (bus.CopiedBuckets) by its maker, as
// production's hub held each, a bucket no process needs but one probes among them, then each store
// the owning code makes, by the session listener and each switched process under its production
// settings with the switch unset at one copy, which run until each serves and the hub holds each
// store the register lists a create of theirs of (ownedStores), then the table's Apply, which must
// refuse nothing and change no bucket the owning code made but its replica count: each such bucket's
// configuration once its makers have ended, which have then raised each setting they own and given
// the merge-state bucket its age, against its configuration after the Apply. The hub must then hold
// every store a switched process needs under its production settings, and each store a switched
// process probes under those settings held or not as production's hub held it (productionStores).
// Then, as the account's admin, one setting of each store an owning process would write back with
// the switch off: fewer than 3 copies on each store a row's Apply raised, an age of one hour on the
// merge-state bucket, and another age on the sessions bucket. It answers what each maker, the Apply
// and the admin did, a refusal of the Apply and each change of a store the owning code made among
// them, and each probed store's state.
func (c *cluster) fillFirst(t testing.TB, list storesites.List, acc *runAccount) []string {
	t.Helper()
	did := []string{c.bucketsCreate(t, acc, bus.CopiedBuckets(), 1)}
	makers := firstHubMakers(t, list)
	owned := ownedStores(list, makers)
	did = append(did, c.runMakers(t, list, acc, makers, owned, true)...)
	before := c.streamsOf(t, acc)
	delete(before, "KV_envoy_merge_state")
	for _, store := range unmadeStores(owned, before) {
		t.Errorf("the first hub %s lacked %s once its makers ended, a store the owning code makes, so the table's Apply is compared with no configuration of it", acc.name, store)
	}
	changes, err := c.apply(t, acc, nil)
	if err != nil {
		did = append(did, fmt.Sprintf("apply refused: %v", err))
		t.Errorf("the table's Apply on the first hub %s refused: %v", acc.name, err)
	}
	did = append(did, fmt.Sprintf("apply: %v", changes))
	held := c.streamsOf(t, acc)
	for _, name := range switched {
		for _, store := range neededStores(list, name, productionRun(processNamed(t, list, name), firstHub, untagged, true).settings) {
			if _, has := held[store]; !has {
				t.Errorf("the first hub %s lacks %s, a store %s needs under its production settings", acc.name, store, name)
			}
		}
	}
	for _, store := range probedStores(t, list) {
		_, has := held[store]
		production := slices.Contains(productionStores, store)
		did = append(did, fmt.Sprintf("probed %s: held %t, as production %t", store, has, production))
		if has != production {
			t.Errorf("the first hub %s holds %s %t, a store a switched process probes, which production's hub held %t", acc.name, store, has, production)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(before)) {
		after, ok := held[name]
		if !ok {
			t.Errorf("the table's Apply on the first hub %s took away %s, which the owning code made", acc.name, name)
			continue
		}
		for _, change := range configChanges(t, before[name], after) {
			did = append(did, fmt.Sprintf("apply changed %s: %s", name, change))
			if !strings.HasPrefix(change, "num_replicas ") {
				t.Errorf("the table's Apply changed %s, which the owning code made, beyond its replica count: %s", name, change)
			}
		}
	}
	conn := c.admin(t, acc, 0)
	defer conn.Close()
	js, err := conn.JetStream(nats.MaxWait(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	for name, cfg := range c.typedStreamsOf(t, acc) {
		changed := false
		if cfg.Replicas >= 3 {
			cfg.Replicas, changed = 2, true
		}
		switch name {
		case "KV_envoy_merge_state":
			cfg.MaxAge, changed = time.Hour, true
		case "KV_envoy_sessions":
			cfg.MaxAge, changed = 90*time.Minute, true
		}
		if !changed {
			continue
		}
		if _, err := js.UpdateStream(&cfg); err != nil {
			t.Fatalf("set %s back on %s: %v", name, acc.name, err)
		}
		did = append(did, fmt.Sprintf("admin set %s to %d copies, age %s", name, cfg.Replicas, cfg.MaxAge))
	}
	return did
}

// configChanges are the keys of a stream's configuration, as the server answers it, that differ
// from before to after, each as "<key> <before> -> <after>", sorted. The server's own metadata (its
// "_nats." keys), which it writes again at each update, is no key of either.
func configChanges(t testing.TB, before, after json.RawMessage) []string {
	t.Helper()
	fields := func(raw json.RawMessage) map[string]any {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		if meta, ok := m["metadata"].(map[string]any); ok {
			maps.DeleteFunc(meta, func(key string, _ any) bool { return strings.HasPrefix(key, "_nats.") })
			if len(meta) == 0 {
				delete(m, "metadata")
			}
		}
		return m
	}
	was, is := fields(before), fields(after)
	keys := maps.Clone(was)
	maps.Copy(keys, is)
	var changes []string
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if !reflect.DeepEqual(was[key], is[key]) {
			changes = append(changes, fmt.Sprintf("%s %v -> %v", key, was[key], is[key]))
		}
	}
	return changes
}

// productionStores are the streams production's hub holds once the topology Job applied the
// table: those it held on 2026-12-21, and KV_envoy_private_projects, a row the table added after
// that. The first hub keeps each probed store in that state.
var productionStores = []string{
	"ENVOY_NOTIFICATIONS", "ENVOY_CI_EVENTS", "ENVOY_CI_REVISIONS", "ENVOY_MEASURE",
	"KV_envoy_ci_state", "KV_envoy_dpop_proofs", "KV_envoy_interests", "KV_envoy_known_sessions",
	"KV_envoy_listener", "KV_envoy_private_projects", "KV_envoy_roles", "KV_envoy_sessions",
	"KV_envoy_webhook_redelivery", "KV_legion_agents", "KV_legion_tasks",
}

// probedStores are the stores a switched process probes under its production settings with the
// switch on, sorted.
func probedStores(t testing.TB, list storesites.List) []string {
	t.Helper()
	probed := map[string]bool{}
	for _, name := range switched {
		for _, store := range probedBy(list, name, productionRun(processNamed(t, list, name), firstHub, untagged, true).settings) {
			probed[store] = true
		}
	}
	return slices.Sorted(maps.Keys(probed))
}

// probedBy are the stores p probes under run, sorted.
func probedBy(list storesites.List, p string, run storesites.Settings) []string {
	probed := map[string]bool{}
	for _, site := range list.Sites {
		if slices.ContainsFunc(reachesOf(site, p, run), func(r storesites.Reach) bool { return r.Use == storesites.UseProbe }) {
			probed[site.Store] = true
		}
	}
	return slices.Sorted(maps.Keys(probed))
}

// replicasOf is the copies a run's settings ask for: ENVOY_NATS_REPLICAS, else one.
func replicasOf(run storesites.Settings) int {
	if n, err := strconv.Atoi(run["ENVOY_NATS_REPLICAS"]); err == nil && n > 0 {
		return n
	}
	return 1
}
