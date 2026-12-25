package storeaudit_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// ownHub is the hub of a process's own runs: R's start set for the run, and no other store.
const ownHub = "own"

// The two grants of a run: the release's grant of the process's identity, and that grant less every
// subject on a store the run's hub lacks, but the stores R lists as needed by the process under the
// run's settings.
const (
	grantRelease    = "release"
	grantLessAbsent = "less-absent"
)

var grants = []string{grantRelease, grantLessAbsent}

// productionRunName names the run under the process's production settings, which changes no
// setting.
const productionRunName = "production"

// ownHubRun is one of a process's runs on its own hub: its settings, and its name, the one setting
// whose value differs from production's as <setting>=<value>.
type ownHubRun struct {
	name     string
	settings storesites.Settings
}

// ownHubRuns are p's runs on its own hub: one under its production settings, then one for each
// other value of each setting a reach of p names, in the order of the setting and the value, less
// each value the register excludes. ENVOY_STREAMS_OPERATOR_MADE is 1 in every run, though reaches
// name it unset: only the control hubs run it unset.
func ownHubRuns(list storesites.List, p storesites.Process) []ownHubRun {
	production := p.Settings.With(storesites.Settings{operatorMade: "1"})
	others := map[[2]string]bool{}
	for _, site := range list.Sites {
		for _, reach := range site.Reached {
			if reach.Process != p.Name {
				continue
			}
			for key, value := range reach.Settings {
				if key == operatorMade || production[key] == value {
					continue
				}
				if slices.ContainsFunc(p.Excluded, func(e storesites.Excluded) bool { return e.Setting == key && e.Value == value }) {
					continue
				}
				others[[2]string{key, value}] = true
			}
		}
	}
	runs := []ownHubRun{{name: productionRunName, settings: production}}
	for _, other := range slices.SortedFunc(maps.Keys(others), func(a, b [2]string) int {
		return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]))
	}) {
		runs = append(runs, ownHubRun{name: other[0] + "=" + other[1], settings: production.With(storesites.Settings{other[0]: other[1]})})
	}
	return runs
}

// servesOnItsOwnHub runs, in build b under grant, the process's own-hub run named runName, one of
// ownHubRuns, on an account of its own.
func servesOnItsOwnHub(t testing.TB, name, runName, grant string, b build) {
	t = late{t}
	list, p, c := soleRun(t, name)
	runs := ownHubRuns(list, p)
	i := slices.IndexFunc(runs, func(hr ownHubRun) bool { return hr.name == runName })
	if i < 0 {
		t.Fatalf("%s has no own-hub run %s", name, runName)
	}
	c.runOnOwnHub(t, list, p, runs[i], grant, b)
}

// runOnOwnHub runs p under hr's settings and grant in build b on a fresh account filled as its own
// hub, and judges each condition of an own-hub run. The run lasts two retry intervals of each store
// the hub lacks that p needs (waitFloor) and, in the untagged pass, the readiness probe's period
// times its failure threshold (probeFloor), its start and restart together.
func (c *cluster) runOnOwnHub(t testing.TB, list storesites.List, p storesites.Process, hr ownHubRun, grant string, b build) {
	t.Helper()
	release, err := storesites.R()
	if err != nil {
		t.Fatal(err)
	}
	acc := c.account(t)
	held, fill := c.fillOwnHub(t, list, release, acc, p, hr.settings)
	r := run{process: p, settings: hr.settings, hub: ownHub, build: b, serving: 90 * time.Second, grant: grant}
	r.floor, r.notes = waitFloor(t, list, p, hr.settings, held)
	if b == untagged {
		floor, why := probeFloor(t, p)
		r.floor = max(r.floor, floor)
		r.notes = append(r.notes, why)
	}
	if grant == grantLessAbsent {
		var reduced string
		r.grants, reduced, _ = lessAbsentGrants(t, list, release, p, hr.settings, held)
		fill = append(fill, reduced)
	}
	r.missing = missingMessages(t, list, p.Name, hr.settings)
	maps.DeleteFunc(r.missing, func(store string, _ missingMessage) bool { return slices.Contains(held, store) })
	w := c.watch(t, acc, held)
	r.during, r.sample = w.during, w.sample
	res := c.execute(t, list, acc, r, fill)
	t.Logf("own hub %s", w.report(res))
	judgeRun(t, res)
	judgeNoWrites(t, res)
	judgeOwnHub(t, list, release, p, hr.settings, held, res, w)
}

// probeFloor is how long an untagged run of p on its own hub lasts at least, its start and restart
// together from their serving points, and the report's note of it: its readiness probe's period
// times its failure threshold, the span of reads production's probe fails a pod over.
func probeFloor(t testing.TB, p storesites.Process) (time.Duration, string) {
	t.Helper()
	probe := p.Readiness
	period, err := time.ParseDuration(probe.Period)
	if err != nil {
		t.Fatalf("the register's readiness period of %s, %q: %v", p.Name, probe.Period, err)
	}
	floor := period * time.Duration(probe.FailureThreshold)
	return floor, fmt.Sprintf("its start and restart last %s together from their serving points: its readiness probe's period, %s, times its failure threshold, %d", floor, probe.Period, probe.FailureThreshold)
}

// fillOwnHub fills acc as p's own hub under run: R's start set for the run, each store made by its
// maker with the switch unset, and each store an operator step makes under a value of run
// production does not set, in the state that value needs. The admin then deletes each store a maker
// made beyond those, before it subscribes, and waits for each store's copies to settle, so the
// process meets no store without a leader. It answers the stores held and what each maker and the
// admin did.
func (c *cluster) fillOwnHub(t testing.TB, list storesites.List, release storesites.Release, acc *runAccount, p storesites.Process, run storesites.Settings) ([]string, []string) {
	t.Helper()
	production := p.Settings
	var made, stepped []string
	for _, store := range release.StartSet(p.Name, run) {
		maker, ok := makerOf(list, store)
		if !ok {
			t.Fatalf("the register lists no maker of %s, a store of R's start set", store)
		}
		if maker.Kind != storesites.MakerOperatorStep {
			made = append(made, store)
		}
	}
	for _, s := range list.Stores {
		if s.Maker.Kind == storesites.MakerOperatorStep && s.Maker.Settings.Satisfied(run) && !s.Maker.Settings.Satisfied(production) {
			stepped = append(stepped, s.Name)
		}
	}
	did := c.makeStores(t, list, acc, made, 3)
	conn := c.admin(t, acc, 0)
	defer conn.Close()
	for _, store := range stepped {
		maker, _ := makerOf(list, store)
		did = append(did, operatorStep(t, conn, store, maker))
	}
	held := slices.Sorted(slices.Values(append(made, stepped...)))
	js, err := conn.JetStream(nats.MaxWait(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	streams := c.typedStreamsOf(t, acc)
	for _, name := range slices.Sorted(maps.Keys(streams)) {
		if slices.Contains(held, name) {
			continue
		}
		if err := js.DeleteStream(name); err != nil {
			t.Fatalf("delete %s, which a maker made beyond the own hub's stores, on %s: %v", name, acc.name, err)
		}
		did = append(did, "admin deleted "+name)
	}
	for _, name := range held {
		cfg, ok := streams[name]
		if !ok {
			t.Fatalf("the own hub %s lacks %s after its makers ran", acc.name, name)
		}
		if name == bus.Stream && cfg.Retention != nats.LimitsPolicy {
			t.Fatalf("the session listener's start made %s on the own hub %s at %s retention, where production's is limits", name, acc.name, cfg.Retention)
		}
		testnats.AwaitStreamCopies(t, js, name, cfg.Replicas)
	}
	return held, did
}

// operatorStep makes store as its operator-step maker does, over conn, the account's admin. The
// session consumers' selection bucket is made with its sentinel at the cutover's end, the state
// the fresh names need to start.
func operatorStep(t testing.TB, conn *nats.Conn, store string, maker storesites.Maker) string {
	t.Helper()
	switch maker.Command {
	case "consumernames.CreateSessionBucket":
		state := consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}
		if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, bus.ConnRequester{Conn: conn}, 3, state); err != nil {
			t.Fatalf("make %s as the operator's step does: %v", store, err)
		}
		return fmt.Sprintf("%s made %s at 3 copies, cutover %s", maker.Command, store, state.Cutover)
	}
	t.Fatalf("the rig runs no operator step %q (%s)", maker.Command, store)
	return ""
}

// releaseGrant is the grant the release's auth callout answers id with (natscallout's
// serviceGrant): the kind's grant, with Dispatch's writes of the private-projects bucket and each
// listener's reads of it.
func releaseGrant(t testing.TB, id identity) natsgrant.Permissions {
	t.Helper()
	var grant natsgrant.Permissions
	var private []string
	switch id.kind {
	case "dispatch":
		grant, private = natsgrant.Dispatch(id.machineID), natsgrant.PrivateProjectsWrite()
	case "listener":
		grant, private = natsgrant.Listener(id.machineID), natsgrant.PrivateProjectsRead()
	case "webhook-listener":
		grant, private = natsgrant.WebhookListener(id.machineID), natsgrant.PrivateProjectsRead()
	default:
		t.Fatalf("the rig renders no grant of the identity %s", id.kind)
	}
	grant.Publish = append(grant.Publish, private...)
	return grant
}

// lessAbsentGrants writes, in a calloutd -service-grants directory it answers, p's release grant
// less every subject on a store the hub lacks (held are the stores it holds), but the stores R
// lists as needed by p under run. A subject is on a store when a token names it: the stream's name,
// or a bucket's own after $KV. It answers the directory, a line of what it took out, and whether it
// took out any subject.
func lessAbsentGrants(t testing.TB, list storesites.List, release storesites.Release, p storesites.Process, run storesites.Settings, held []string) (string, string, bool) {
	t.Helper()
	id := identityOf(p, run)
	kept := append(slices.Clone(held), release.Needed(p.Name, run)...)
	named := map[string]bool{}
	for _, s := range list.Stores {
		named[s.Name] = true
	}
	for _, s := range topology.Declared() {
		named[s.Name()] = true
	}
	absent := func(subject string) (string, bool) {
		tokens := strings.Split(subject, ".")
		for i, token := range tokens {
			store := ""
			switch {
			case token == "*" || token == ">":
			case i == 1 && tokens[0] == "$KV":
				store = "KV_" + token
			case named[token] || strings.HasPrefix(token, "KV_"):
				store = token
			}
			if store != "" && !slices.Contains(kept, store) {
				return store, true
			}
		}
		return "", false
	}
	var removed []string
	less := func(direction string, subjects []string) []string {
		left := slices.DeleteFunc(slices.Clone(subjects), func(subject string) bool {
			if store, ok := absent(subject); ok {
				removed = append(removed, fmt.Sprintf("%s %s (%s)", direction, subject, store))
				return true
			}
			return false
		})
		if len(left) == 0 && len(subjects) > 0 {
			// An empty allow list allows every subject (natsgrant.Permissions).
			t.Fatalf("%s's grant less the absent stores allows no %s subject", id.kind, direction)
		}
		return left
	}
	grant := releaseGrant(t, id)
	grant.Publish = less("publish", grant.Publish)
	grant.Subscribe = less("subscribe", grant.Subscribe)
	raw, err := json.Marshal(grant)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, id.kind+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, fmt.Sprintf("grant %s less %v", id.kind, removed), len(removed) > 0
}

// ownHubWatch is what an own-hub run reads while it runs: when each start began, its output and the
// durables bound in it. conn is the account admin's, whose consumer lists read the durables.
type ownHubWatch struct {
	acc  *runAccount
	held []string
	conn *nats.Conn
	// pulled are the durables a pull subscriber's request waited on at a sample of the current
	// start's window.
	pulled map[string]bool
	// sessionOf is the session of each durable read that is a session's consumer of the
	// notification stream (consumerSession).
	sessionOf map[string]string
	starts    []watchedStart
}

// watchedStart is one start as the watch saw it, at the end of its window.
type watchedStart struct {
	began  time.Time
	bound  []string
	output string
}

// watch answers the watch of acc, whose stores held are, whose sample and during the run calls.
func (c *cluster) watch(t testing.TB, acc *runAccount, held []string) *ownHubWatch {
	t.Helper()
	return &ownHubWatch{acc: acc, held: held, conn: c.admin(t, acc, 0), pulled: map[string]bool{}, sessionOf: map[string]string{}}
}

// sampleEvery is how often a watch reads, through a start's window, the durables a pull
// subscriber's request waits on. A pull subscriber holds its durable only while a request of it
// waits there, and nats.go's legacy Fetch asks the server to end that wait a tenth of the fetch
// early, up to 5 s, and returns, so that the subscriber can fetch again, only at the fetch's end
// (js.go, Fetch): one read can fall between two fetches. Reads 2 s apart see each request that
// waits 2 s or more, as a legacy fetch's does at its default wait of 5 s; the jetstream package's
// Fetch and Consume ask again as the server ends a request, so theirs wait all but a round trip.
const sampleEvery = 2 * time.Second

// sample reads, at one time of a start's window, each durable a pull subscriber's request waits on
// (num_waiting), which during counts as bound in the start.
func (w *ownHubWatch) sample(t testing.TB) {
	t.Helper()
	for name, info := range w.durables(t) {
		if info.NumWaiting > 0 {
			w.pulled[name] = true
		}
	}
}

// during reads, at the end of a start's window while the process runs, each durable consumer of a
// store the hub holds that a subscriber holds: one a push subscriber is bound to (push_bound), or
// one a pull subscriber's request waits on (num_waiting) at this read or at a sample of the window.
func (w *ownHubWatch) during(t testing.TB, _ int, s *started) {
	t.Helper()
	bound := w.pulled
	w.pulled = map[string]bool{}
	for name, info := range w.durables(t) {
		if info.PushBound || info.NumWaiting > 0 {
			bound[name] = true
		}
	}
	w.starts = append(w.starts, watchedStart{began: s.began, bound: slices.Sorted(maps.Keys(bound)), output: s.Output.String()})
}

// durables lists each durable consumer of each store the hub holds, by "<stream>/<name>", and keeps
// the session of each that is a session's (sessionOf). A cluster's consumer list names as missing
// each consumer whose leader did not answer the server in time, such as one being made or deleted,
// so a store's list is made again until it names none.
func (w *ownHubWatch) durables(t testing.TB) map[string]nats.ConsumerInfo {
	t.Helper()
	durables := map[string]nats.ConsumerInfo{}
	for _, stream := range w.held {
		var infos []nats.ConsumerInfo
		testwait.Until(t, "a consumer list of "+stream+" in "+w.acc.name+" that names no consumer missing", func() ([]string, bool) {
			var missing []string
			infos, missing = listAll[nats.ConsumerInfo](t, w.conn, "$JS.API.CONSUMER.LIST."+stream, 10*time.Second)
			return missing, len(missing) == 0
		})
		for _, info := range infos {
			if info.Config.Durable == "" {
				continue
			}
			durables[stream+"/"+info.Name] = info
			if session := consumerSession(info.Name, info.Config.Metadata); stream == bus.Stream && session != "" {
				w.sessionOf[stream+"/"+info.Name] = session
			}
		}
	}
	return durables
}

// sessionsBound splits bound, durables a start bound by "<stream>/<name>", into the consumers of the
// sessions driven, which the run's events registered, by sessionOf, and the rest: a driven session's
// consumer is the session's, and the register's binds are the process's own.
func sessionsBound(bound []string, sessionOf map[string]string, driven []string) (rest, sessions []string) {
	for _, name := range bound {
		if session := sessionOf[name]; session != "" && slices.Contains(driven, session) {
			sessions = append(sessions, name)
		} else {
			rest = append(rest, name)
		}
	}
	return rest, sessions
}

// servedAt is when start i of res served its point, or false where it served none.
func (w *ownHubWatch) servedAt(res *result, i int) (time.Time, bool) {
	if i >= len(res.Starts) || i >= len(w.starts) || res.Starts[i].ServedAfter == "" {
		return time.Time{}, false
	}
	after, err := time.ParseDuration(res.Starts[i].ServedAfter)
	if err != nil {
		return time.Time{}, false
	}
	return w.starts[i].began.Add(after), true
}

// report is the watch's line beside the run's report line: the durables bound in each start, and
// those of them that judgeOwnHub leaves out as the consumers of the sessions the run drove.
func (w *ownHubWatch) report(res *result) string {
	line := struct {
		Process  string     `json:"process"`
		Build    build      `json:"build"`
		Account  string     `json:"account"`
		Grant    string     `json:"grant"`
		Bound    [][]string `json:"bound_each_start"`
		Sessions [][]string `json:"driven_sessions_bound_each_start"`
	}{Process: res.Process, Build: res.Build, Account: res.Account, Grant: res.Grant}
	for _, s := range w.starts {
		_, sessions := sessionsBound(s.bound, w.sessionOf, res.Sessions)
		line.Bound = append(line.Bound, s.bound)
		line.Sessions = append(line.Sessions, sessions)
	}
	raw, err := json.Marshal(line)
	if err != nil {
		return err.Error()
	}
	return string(raw)
}

// reachesOf are p's reaches of site under run.
func reachesOf(site storesites.Site, p string, run storesites.Settings) []storesites.Reach {
	var reaches []storesites.Reach
	for _, r := range site.Reached {
		if r.Process == p && r.Settings.Satisfied(run) {
			reaches = append(reaches, r)
		}
	}
	return reaches
}

// namesOf are the names a process's output can give store: the stream's, and a bucket's own.
func namesOf(store string) []string {
	if bucket, ok := strings.CutPrefix(store, "KV_"); ok {
		return []string{store, bucket}
	}
	return []string{store}
}

// freshSuffix is how the register writes the suffix a fresh-mode durable takes at its making
// (consumernames.FreshName): after the name's prefix and "~", and unknown until then.
const freshSuffix = "~<fresh>"

// bindName is a bind's durable in a run of the identity id, as "<stream>/<name>": the register
// writes the machine's id as <ENVOY_MACHINE_ID>, and a fresh-mode durable's suffix as freshSuffix,
// which the name keeps for bindMatches.
func bindName(t testing.TB, bind storesites.Bind, id identity) string {
	t.Helper()
	name := strings.ReplaceAll(bind.Name, "<ENVOY_MACHINE_ID>", id.machineID)
	if strings.ContainsAny(strings.TrimSuffix(name, freshSuffix), "<>") {
		t.Fatalf("the rig fills no placeholder of the bind %s of %s", bind.Name, bind.Process)
	}
	return bind.Stream + "/" + name
}

// bindMatches is whether the durable bound, as "<stream>/<name>", is the bind bindName gave: the
// same name, or for a fresh-mode bind its prefix, "~" and one suffix.
func bindMatches(bind, bound string) bool {
	prefix, fresh := strings.CutSuffix(bind, freshSuffix)
	if !fresh {
		return bound == bind
	}
	suffix, ok := strings.CutPrefix(bound, prefix+"~")
	return ok && suffix != "" && !strings.ContainsAny(suffix, "~/")
}

func refusalNames(out, store string) bool {
	return slices.ContainsFunc(namingLines(out, namesOf(store)), func(line string) bool {
		return strings.Contains(strings.ToLower(line), "permissions violation")
	})
}

// judgeOwnHub fails t on each condition of an own-hub run that res and w do not show. In the
// storeaudit pass, which records sites: each open site of a held store reached, and each site's
// mark of start or after-readiness what the run shows. In the untagged pass: each store the process
// opens after readiness and the hub lacks is waited for and named in each start's output, with its
// maker's message where it has one (missingMessages), else as missing or waited for (waitWords). The
// reduced grant holds no call on a store that a release after R added to those the process needs
// (lessAbsentGrants keeps R's), so the hub refuses the process its read there and never tells it
// that the store is missing: a line that names the store with the refusal names it then. Besides,
// each bind under run is bound in each start, and Dispatch's outbox publishes an issue event after
// its serving point; no durable or publisher the register does not record, but the consumers of the
// sessions the run's events registered (sessionsBound), which the watch's report line names.
// judgeRun judges that each start serves, the readiness reads and the stores requested.
func judgeOwnHub(t testing.TB, list storesites.List, release storesites.Release, p storesites.Process, run storesites.Settings, held []string, res *result, w *ownHubWatch) {
	t.Helper()
	at := fmt.Sprintf("%s %s %s on %s", p.Name, res.Build, res.Grant, res.Account)
	if res.Build == storeaudit {
		for _, site := range list.Sites {
			if !slices.Contains(held, site.Store) || !slices.ContainsFunc(site.Verbs, func(v storesites.Verb) bool { return !v.Write() }) {
				continue
			}
			if slices.ContainsFunc(reachesOf(site, p.Name, run), func(r storesites.Reach) bool { return r.Use == storesites.UseOpen }) && !res.reached[site.SiteKey] {
				t.Errorf("%s reached no open site %s, whose store the hub holds", at, site.SiteKey)
			}
		}
		judgeMarks(t, at, list, release, p, run, held, res)
		return
	}
	messages := missingMessages(t, list, p.Name, run)
	for _, store := range neededStores(list, p.Name, run) {
		if slices.Contains(held, store) || !slices.ContainsFunc(list.Sites, func(site storesites.Site) bool {
			return site.Store == store && slices.ContainsFunc(reachesOf(site, p.Name, run), func(r storesites.Reach) bool {
				return r.Use == storesites.UseOpen && r.When == storesites.WhenAfterReadiness
			})
		}) {
			continue
		}
		refused := res.Grant == grantLessAbsent && !slices.Contains(release.Needed(p.Name, run), store)
		for i, s := range w.starts {
			if waitedFor(s.output, store, messages) || refused && refusalNames(s.output, store) {
				continue
			}
			t.Errorf("%s never waited for %s and named it at start %d, a store it opens after readiness that the hub lacks; its lines that name it:\n%s",
				at, store, i+1, strings.Join(namingLines(s.output, namesOf(store)), "\n"))
		}
	}
	id := identityOf(p, run)
	var binds []string
	outbox := false
	for _, bind := range list.Binds {
		if bind.Process != p.Name || !bind.Settings.Satisfied(run) {
			continue
		}
		if bind.Kind == storesites.BindOutbox {
			outbox = true
			continue
		}
		binds = append(binds, bindName(t, bind, id))
	}
	for i, s := range w.starts {
		own, _ := sessionsBound(s.bound, w.sessionOf, res.Sessions)
		for _, bind := range binds {
			if !slices.ContainsFunc(own, func(bound string) bool { return bindMatches(bind, bound) }) {
				t.Errorf("%s bound no subscriber to %s at start %d (bound: %v)", at, bind, i+1, s.bound)
			}
		}
		for _, bound := range own {
			if !slices.ContainsFunc(binds, func(bind string) bool { return bindMatches(bind, bound) }) {
				t.Errorf("%s bound %s at start %d, a durable the register records no bind of", at, bound, i+1)
			}
		}
	}
	if !outbox && len(res.outbox) > 0 {
		t.Errorf("%s published %s, and the register records no outbox of it", at, res.outbox[0].subject)
	}
	if served, ok := w.servedAt(res, 0); outbox && ok {
		if !slices.ContainsFunc(res.outbox, func(e watchedEvent) bool {
			return strings.HasPrefix(e.subject, "notifications.dispatch.issue.") && e.at.After(served)
		}) {
			t.Errorf("%s's outbox published no issue event after its serving point (published: %d)", at, len(res.outbox))
		}
	}
}

// judgeMarks fails t where a site's mark differs from what the run shows. Marks are judged only on
// stores outside R's start set, which the own hub lacks: a site is reached after readiness when
// its process reaches its serving point on a hub that lacks the site's store. So a reached open
// site of such a store marked start fails, and one marked after-readiness fails where a start
// served no point. The order of a request and the serving point's first answer is no part of the
// judgement.
func judgeMarks(t testing.TB, at string, list storesites.List, release storesites.Release, p storesites.Process, run storesites.Settings, held []string, res *result) {
	t.Helper()
	startSet := release.StartSet(p.Name, run)
	var unserved []int
	for i, start := range res.Starts {
		if start.ServedAfter == "" {
			unserved = append(unserved, i+1)
		}
	}
	for _, site := range list.Sites {
		if slices.Contains(startSet, site.Store) || slices.Contains(held, site.Store) || !res.reached[site.SiteKey] {
			continue
		}
		for _, r := range reachesOf(site, p.Name, run) {
			switch {
			case r.Use != storesites.UseOpen:
			case r.When == storesites.WhenStart:
				t.Errorf("%s reached %s, a site marked start that opens %s, which is outside R's start set %v", at, site.SiteKey, site.Store, startSet)
			case r.When == storesites.WhenAfterReadiness && len(unserved) > 0:
				t.Errorf("%s reached %s, marked after-readiness, on %s, which the hub lacks, and served no point at start %v: the site holds its readiness", at, site.SiteKey, site.Store, unserved)
			}
		}
	}
}
