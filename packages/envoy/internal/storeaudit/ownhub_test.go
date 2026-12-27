package storeaudit_test

import (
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
	audit "github.com/sjawhar/envoy/internal/storeaudit"
	"github.com/sjawhar/envoy/internal/storesites"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	ownHub          = audit.OwnHub
	grantRelease    = audit.GrantRelease
	grantLessAbsent = audit.GrantLessAbsent
)

func servesOnItsOwnHub(t testing.TB, name, runName, grant string, b build) {
	t = late{t}
	list, p, c := soleRun(t, name)
	release, err := storesites.R()
	if err != nil {
		t.Fatal(err)
	}
	r := selectedRun(t, list, audit.ScenarioOwn, name, runName, grant, b)
	acc := c.account(t)
	held, fill := c.fillOwnHub(t, list, release, acc, p, r.settings)
	r.grant = grant
	r.floor, r.notes = waitFloor(t, list, p, r.settings, held)
	floor, why := probeFloor(t, p, r.selected)
	r.floor = max(r.floor, floor)
	r.notes = append(r.notes, why)
	if grant == grantLessAbsent {
		var reduced string
		r.grants, reduced, _ = lessAbsentGrants(t, list, release, p, r.settings, held)
		fill = append(fill, reduced)
	}
	r.missing = missingMessages(t, list, p.Name, r.settings)
	maps.DeleteFunc(r.missing, func(store string, _ missingMessage) bool { return slices.Contains(held, store) })
	w := c.watch(t, acc, held)
	r.during, r.sample = w.during, w.sample
	res := c.execute(t, list, acc, r, fill)
	t.Logf("own hub %s", w.report(res))
	judgeRun(t, res)
	judgeNoWrites(t, res)
	judgeOwnHub(t, list, release, p, r.settings, held, res, w)
}

func probeFloor(t testing.TB, p storesites.Process, run audit.RunSelection) (time.Duration, string) {
	t.Helper()
	floor, err := audit.OwnHubFloor(p, run)
	if err != nil {
		t.Fatal(err)
	}
	probe := p.Readiness
	return floor, fmt.Sprintf("its start and restart last %s together from their serving points: its readiness probe's period, %s, times its failure threshold, %d", floor, probe.Period, probe.FailureThreshold)
}

func (c *cluster) fillOwnHub(t testing.TB, list storesites.List, release storesites.Release, acc *runAccount, p storesites.Process, run storesites.Settings) ([]string, []string) {
	t.Helper()
	production := p.Settings
	var made, stepped []string
	for _, store := range release.StartSet(p.Name, run) {
		maker, ok := audit.MakerOf(list, store)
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
		maker, _ := audit.MakerOf(list, store)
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
	return held, append(did, c.durableOf(t, acc, p.Name, held)...)
}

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

func releaseGrant(t testing.TB, p storesites.Process, run storesites.Settings) natsgrant.Permissions {
	t.Helper()
	grant, err := audit.ReleaseGrant(p, run)
	if err != nil {
		t.Fatal(err)
	}
	return grant
}

func lessAbsentGrants(t testing.TB, list storesites.List, release storesites.Release, p storesites.Process, run storesites.Settings, held []string) (string, string, bool) {
	t.Helper()
	grant, removed, err := audit.ReducedGrant(list, release, p, run, held)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(grant)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, p.Identity+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, fmt.Sprintf("grant %s less %v", p.Identity, removed), len(removed) > 0
}

type ownHubWatch struct {
	acc       *runAccount
	held      []string
	conn      *nats.Conn
	pulled    map[string]bool
	sessionOf map[string]string
	starts    []watchedStart
}

type watchedStart struct {
	began  time.Time
	bound  []string
	output string
}

func (c *cluster) watch(t testing.TB, acc *runAccount, held []string) *ownHubWatch {
	t.Helper()
	return &ownHubWatch{acc: acc, held: held, conn: c.admin(t, acc, 0), pulled: map[string]bool{}, sessionOf: map[string]string{}}
}

const sampleEvery = 2 * time.Second

func (w *ownHubWatch) sample(t testing.TB) {
	t.Helper()
	for name, info := range w.durables(t) {
		if info.NumWaiting > 0 {
			w.pulled[name] = true
		}
	}
}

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

func reachesOf(site storesites.Site, p string, run storesites.Settings) []storesites.Reach {
	var reaches []storesites.Reach
	for _, r := range site.Reached {
		if r.Process == p && r.Settings.Satisfied(run) {
			reaches = append(reaches, r)
		}
	}
	return reaches
}

func namesOf(store string) []string {
	if bucket, ok := strings.CutPrefix(store, "KV_"); ok {
		return []string{store, bucket}
	}
	return []string{store}
}

const freshSuffix = "~<fresh>"

func bindName(t testing.TB, bind storesites.Bind, id identity) string {
	t.Helper()
	name := strings.ReplaceAll(bind.Name, "<ENVOY_MACHINE_ID>", id.machineID)
	if strings.ContainsAny(strings.TrimSuffix(name, freshSuffix), "<>") {
		t.Fatalf("the rig fills no placeholder of the bind %s of %s", bind.Name, bind.Process)
	}
	return bind.Stream + "/" + name
}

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
	for _, store := range audit.NeededStores(list, p.Name, run) {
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
