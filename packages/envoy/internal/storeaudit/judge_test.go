package storeaudit_test

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

const bucketsCreate = "envoy-infra buckets create"

var missingStore = regexp.MustCompile(`([A-Za-z0-9_-]+) is missing\b`)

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
		if strings.Contains(line, bus.MissingStoreRepair(match[1]).String()) {
			stores = append(stores, match[1])
		}
	}
	slices.Sort(stores)
	return slices.Compact(stores)
}

func (p process) problems(r run, got record) []string {
	problems := slices.Clone(got.Faults)
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if len(got.Starts) != r.starts {
		add("the record holds %d starts, and the run has %d", len(got.Starts), r.starts)
	}
	if r.hub == hubFull {
		judgeSight(got, add)
	}
	if r.unset {
		judgeServing(got, add)
		p.judgeUnset(got, add)
		return problems
	}
	judgeWrites(got, add)
	judgeConnections(got, add)
	if !r.mayWait() {
		judgeServing(got, add)
	}
	if r.hub != hubMissing || slices.ContainsFunc(got.Starts, start.wentOn) {
		p.judgeSending(got, add)
	}
	if r.hub == hubMissing {
		judgeAsking(r, got, add)
		judgeNaming(r, got, add)
		return problems
	}
	p.judgeAnswers(got, add)
	p.judgeDurables(got, add)
	if r.hub == hubFull {
		p.judgeFloor(got, add)
		judgeNoneNamed(got, add)
		p.judgeMessages(got, add)
	}
	return problems
}

func (p process) unnamed(r run, got record) []string {
	if r.hub == hubStart {
		return nil
	}
	return slices.DeleteFunc(got.asked(), func(store string) bool {
		return slices.Contains(got.Held, store) || slices.ContainsFunc(got.Starts, func(start start) bool { return start.naming(store).Lines > 0 })
	})
}

func hiddenStores(with, without record) []string {
	asked, seen := without.asked(), with.asked()
	if len(asked) == 0 {
		return []string{"production's build asked for no store"}
	}
	var problems []string
	for _, store := range asked {
		if !slices.Contains(seen, store) {
			problems = append(problems, fmt.Sprintf("production's build asked for %s and the build with %s did not, so no run without one store covers it", store, with.BuildTags))
		}
	}
	return problems
}

func (s start) wentOn() bool { return s.Served && !s.Exited }

type report func(format string, args ...any)

func judgeSight(got record, add report) {
	for _, source := range []string{sourceTrace, sourceAuditEvents, sourceSubscriber} {
		if !slices.ContainsFunc(got.FillWrites, func(w write) bool { return w.Source == source && w.Request.verb == "CREATE" }) {
			add("the %s holds no create of the session listener that filled the hub, so the rig may miss a write", source)
		}
	}
}

func (p process) judgeUnset(got record, add report) {
	updated, made := false, false
	for i, start := range got.Starts {
		for _, w := range start.Writes {
			updated = updated || i == 0 && w.Request.verb == "UPDATE"
			made = made || i == 1 && w.Request == request{"CREATE", p.makes}
		}
	}
	if !updated {
		add("start 1 updated no store with the variable unset")
	}
	if !made {
		add("start 2 did not create %s, which the rig deleted before it, with the variable unset", p.makes)
	}
}

func judgeWrites(got record, add report) {
	for i, start := range got.Starts {
		for _, w := range start.Writes {
			add("start %d wrote a store, seen by the %s: %s (%s)", i+1, w.Source, w.Request, w.Evidence)
		}
	}
}

func judgeConnections(got record, add report) {
	for i, start := range got.Starts {
		if len(start.Connections) == 0 {
			add("start %d opened no connection", i+1)
		}
		for _, conn := range start.Connections {
			if conn.Account != got.Account {
				add("start %d opened the connection %d in the account %s, not %s (%q on %s)", i+1, conn.CID, conn.Account, got.Account, conn.Name, conn.Member)
			}
		}
	}
}

func judgeServing(got record, add report) {
	for i, start := range got.Starts {
		switch {
		case start.Exited:
			add("start %d ended by itself with code %d (it had served: %t)", i+1, start.ExitCode, start.Served)
		case !start.Served:
			add("start %d never served", i+1)
		}
		if len(start.Unready) > 0 {
			add("start %d failed %d readiness reads: %q", i+1, len(start.Unready), start.Unready)
		}
	}
}

func (p process) judgeSending(got record, add report) {
	for _, event := range p.events {
		entries := got.entries(event)
		if len(entries) == 0 || slices.ContainsFunc(entries, func(entry sent) bool { return len(entry.Steps) == 0 }) {
			add("the rig did not send the event %s; its entries: %+v", event.name, entries)
		}
	}
}

func (p process) judgeAnswers(got record, add report) {
	for _, event := range p.events {
		for _, entry := range got.entries(event) {
			if entry.Failed != "" {
				add("the event %s got no answer: %s (its steps: %q)", event.name, entry.Failed, entry.Steps)
			}
		}
	}
}

func (r record) entries(of event) []sent {
	return slices.DeleteFunc(slices.Clone(r.Events), func(entry sent) bool { return entry.Event != of.name })
}

func (p process) judgeDurables(got record, add report) {
	for i, start := range got.Starts {
		for _, durable := range p.durables {
			if slices.Contains(got.Held, durable.stream) && !slices.Contains(start.Subscribed, durable.String()) {
				add("start %d had no subscriber on %s (it had one on %v)", i+1, durable, start.Subscribed)
			}
		}
	}
}

func (p process) judgeFloor(got record, add report) {
	if counted := got.counted(); len(counted) < p.floor {
		add("the process asked for %d stores that the hub holds, fewer than its floor of %d: %v", len(counted), p.floor, counted)
	}
}

func judgeNoneNamed(got record, add report) {
	for i, start := range got.Starts {
		for _, named := range start.Named {
			add("start %d named %s as missing on the full hub, in %d lines", i+1, named.Store, named.Lines)
		}
	}
}

func (p process) judgeMessages(got record, add report) {
	for i, start := range got.Starts {
		for _, message := range p.success {
			if start.Logged[message] == 0 {
				add("start %d logged no %q", i+1, message)
			}
		}
		for _, message := range p.refused {
			if times := start.Logged[message]; times > 0 {
				add("start %d logged %q %d times", i+1, message, times)
			}
		}
	}
}

func (r run) outlastsAWait() bool { return r.window > time.Minute }

func judgeAsking(r run, got record, add report) {
	asked, want := 0, 1
	for _, start := range got.Starts {
		asked += start.Asked[r.lacks]
		if r.outlastsAWait() && !start.Exited && start.naming(r.lacks).Lines > 0 {
			want = 2
		}
	}
	if asked < want {
		add("the process asked for %s %d times, fewer than %d", r.lacks, asked, want)
	}
}

func judgeNaming(r run, got record, add report) {
	for i, start := range got.Starts {
		named := start.naming(r.lacks)
		switch {
		case !start.wentOn():
			if named.Lines == 0 {
				add("start %d did not go on, and named %s in no line", i+1, r.lacks)
			}
		case r.outlastsAWait() && named.Lines > 0 && !copied(r.lacks) && (named.Lines < 2 || named.AfterServing == 0):
			add("start %d went on, and named %s in %d lines, %d of them after its serving point: want 2, and 1 after it", i+1, r.lacks, named.Lines, named.AfterServing)
		}
	}
}

var judged = process{
	name:     "judged",
	floor:    2,
	events:   []event{{name: "reconnect"}, {name: "request", again: true}},
	success:  []string{"opened"},
	refused:  []string{"sweep failed"},
	durables: []durable{{"ENVOY_NOTIFICATIONS", "reader"}, {"ENVOY_CI_COPIES", "reader"}},
	makes:    "KV_made",
}

type situation func() (run, record)

func (s situation) but(change func(*record)) situation {
	return func() (run, record) {
		r, got := s()
		change(&got)
		return r, got
	}
}

func (s situation) watchedFor(window time.Duration) situation {
	return func() (run, record) {
		r, got := s()
		r.window = window
		return r, got
	}
}

func onFullHub() (run, record) {
	served := func() start {
		return start{
			Served:      true,
			Logged:      map[string]int{"opened": 1},
			Subscribed:  []string{"ENVOY_CI_COPIES/reader", "ENVOY_NOTIFICATIONS/reader"},
			Asked:       map[string]int{"ENVOY_NOTIFICATIONS": 3, "KV_a": 1, "KV_unmade": 1},
			Connections: []connection{{CID: 1, Account: "RUN1"}, {CID: 2, Account: "RUN1"}},
		}
	}
	got := record{
		Account: "RUN1",
		Held:    []string{"ENVOY_CI_COPIES", "ENVOY_NOTIFICATIONS", "KV_a"},
		Events:  []sent{{Event: "reconnect", Steps: []string{"dropped"}}, {Event: "request", Steps: []string{"GET: 404"}}},
		Starts:  []start{served(), served()},
	}
	for _, source := range []string{sourceTrace, sourceAuditEvents, sourceSubscriber} {
		got.FillWrites = append(got.FillWrites, write{Source: source, Request: request{"CREATE", "KV_a"}})
	}
	return run{hub: hubFull, starts: 2}, got
}

func onStartHub() (run, record) {
	served := func() start {
		return start{
			Served:      true,
			Named:       []naming{{Store: "KV_a", Lines: 1}},
			Logged:      map[string]int{"sweep failed": 1},
			Subscribed:  []string{"ENVOY_NOTIFICATIONS/reader"},
			Asked:       map[string]int{"ENVOY_NOTIFICATIONS": 3, "KV_a": 1, "KV_unmade": 1},
			Connections: []connection{{CID: 1, Account: "RUN1"}},
		}
	}
	return run{hub: hubStart, starts: 2}, record{
		Account: "RUN1",
		Held:    []string{"ENVOY_NOTIFICATIONS"},
		Events:  []sent{{Event: "reconnect", Steps: []string{"dropped"}}, {Event: "request", Steps: []string{"GET: 404"}}},
		Starts:  []start{served(), served()},
	}
}

func without(store string, lines, afterServing, requests int) situation {
	return func() (run, record) {
		s := start{
			Served:      true,
			Logged:      map[string]int{"sweep failed": 1},
			Asked:       map[string]int{"KV_b": 1, store: requests},
			Connections: []connection{{CID: 1, Account: "RUN1"}},
		}
		if lines > 0 {
			s.Named = []naming{{Store: store, Lines: lines, AfterServing: afterServing}}
		}
		refused := sent{Event: "request", Steps: []string{"GET: 503"}, Failed: "answered 503"}
		return run{hub: hubMissing, lacks: store, starts: 1, window: time.Minute + time.Second}, record{
			Account: "RUN1",
			Held:    []string{"ENVOY_CI_COPIES", "KV_b"},
			Events:  []sent{{Event: "reconnect", Steps: []string{"dropped"}}, refused, refused},
			Starts:  []start{s},
		}
	}
}

func withoutVariable() (run, record) {
	r, got := onFullHub()
	r.unset, got.Events = true, nil
	got.Starts = []start{
		{Served: true, Writes: []write{{Source: sourceTrace, Request: request{"UPDATE", "KV_a"}}}},
		{Served: true, Writes: []write{{Source: sourceTrace, Request: request{"CREATE", "KV_made"}}}},
	}
	return r, got
}

func ended(got *record) {
	got.Events, got.Starts[0].Served, got.Starts[0].Exited, got.Starts[0].ExitCode = nil, false, true, 1
}

func waited(got *record) { got.Events, got.Starts[0].Served = nil, false }

func last(got *record) *start { return &got.Starts[len(got.Starts)-1] }

func wrote(source, verb string) func(*record, *start) {
	return func(_ *record, at *start) {
		at.Writes = append(at.Writes, write{Source: source, Request: request{verb, "KV_b"}})
	}
}

func createsUnseenBy(source string) func(*record, *start) {
	return func(got *record, _ *start) {
		for i, w := range got.FillWrites {
			if w.Source == source {
				got.FillWrites[i].Request.verb = "UPDATE"
			}
		}
	}
}

func TestARunIsRefused(t *testing.T) {
	t.Parallel()
	goesOn := without("KV_a", 2, 1, 2)
	silent := without("KV_a", 0, 0, 1)
	stops := without("ENVOY_CI_EVENTS", 1, 0, 1).but(ended)
	waits := without("KV_envoy_sessions", 1, 0, 2).but(waited)
	full, driven := []situation{onFullHub}, []situation{onFullHub, onStartHub}
	filled := []situation{onFullHub, withoutVariable}
	unset := []situation{withoutVariable}
	set := []situation{onFullHub, onStartHub, goesOn}
	every := []situation{onFullHub, onStartHub, goesOn, withoutVariable}
	for _, row := range []struct {
		name  string
		on    []situation
		fault func(got *record, at *start)
		want  string
	}{
		{"a fault of the rig", every, func(got *record, _ *start) { got.Faults = []string{"an unparseable request"} }, "an unparseable request"},
		{"a start too many", every, func(got *record, _ *start) { got.Starts = append(got.Starts, *last(got)) }, "starts, and the run has"},
		{"a start too few", driven, func(got *record, _ *start) { got.Starts = got.Starts[:1] }, "holds 1 starts, and the run has 2"},
		{"a fill whose creates the trace lacks", filled, createsUnseenBy(sourceTrace), "the request trace holds no create"},
		{"a fill whose creates the audit events lack", filled, createsUnseenBy(sourceAuditEvents), "the audit events holds no create"},
		{"a fill whose creates the subscriber lacks", filled, createsUnseenBy(sourceSubscriber), "the request subscriber holds no create"},
		{"a create in the trace", set, wrote(sourceTrace, "CREATE"), "seen by the request trace: CREATE KV_b"},
		{"an update in the audit events", set, wrote(sourceAuditEvents, "UPDATE"), "seen by the audit events: UPDATE KV_b"},
		{"a delete that the subscriber got", set, wrote(sourceSubscriber, "DELETE"), "seen by the request subscriber: DELETE KV_b"},
		{"a restore that the servers refused", set, wrote(sourceViolations, "RESTORE"), "seen by the permissions violations: RESTORE KV_b"},
		{"a start that never serves", every, func(_ *record, at *start) { at.Served = false }, "never served"},
		{"a start that ends by itself", every, func(_ *record, at *start) { at.Exited, at.ExitCode = true, 7 }, "ended by itself with code 7"},
		{"a failed readiness read", every, func(_ *record, at *start) { at.Unready = []string{"2s after the serving point: 503"} }, "after the serving point: 503"},
		{"a start with no connection", set, func(_ *record, at *start) { at.Connections = nil }, "opened no connection"},
		{"a connection in another account", set, func(_ *record, at *start) {
			at.Connections = append(at.Connections, connection{CID: 9, Account: "RUN2"})
		}, "connection 9 in the account RUN2, not RUN1"},
		{"an event with no entry", set, func(got *record, _ *start) { got.Events = got.Events[1:] }, "did not send the event reconnect"},
		{"an event whose entry has no step", set, func(got *record, _ *start) { got.Events[len(got.Events)-1] = sent{Event: "request"} }, "did not send the event request"},
		{"an event with no answer", driven, func(got *record, _ *start) { got.Events[0].Failed = "no reconnect logged" }, "the event reconnect got no answer: no reconnect logged"},
		{"a durable with no subscriber", driven, func(_ *record, at *start) {
			at.Subscribed = slices.DeleteFunc(at.Subscribed, func(durable string) bool { return durable == "ENVOY_NOTIFICATIONS/reader" })
		}, "start N had no subscriber on ENVOY_NOTIFICATIONS/reader"},
		{"too few stores", full, func(got *record, _ *start) {
			for _, start := range got.Starts {
				delete(start.Asked, "KV_a")
			}
		}, "asked for 1 stores that the hub holds, fewer than its floor of 2: [ENVOY_NOTIFICATIONS]"},
		{"a store named as missing", full, func(_ *record, at *start) { at.Named = []naming{{Store: "KV_a", Lines: 1}} }, "start N named KV_a as missing"},
		{"a needed message that is absent", full, func(_ *record, at *start) { at.Logged = nil }, `start N logged no "opened"`},
		{"a refused message", full, func(_ *record, at *start) { at.Logged["sweep failed"] = 1 }, `start N logged "sweep failed" 1 times`},
		{"a store that it never asks for", []situation{silent, silent.watchedFor(time.Minute)}, func(_ *record, at *start) { delete(at.Asked, "KV_a") }, "asked for KV_a 0 times, fewer than 1"},
		{"a store that it names and asks for once", []situation{goesOn}, func(_ *record, at *start) { at.Asked["KV_a"] = 1 }, "asked for KV_a 1 times, fewer than 2"},
		{"a wait that asks once", []situation{waits}, func(_ *record, at *start) { at.Asked["KV_envoy_sessions"] = 1 }, "asked for KV_envoy_sessions 1 times, fewer than 2"},
		{"a stop that names nothing", []situation{stops, stops.watchedFor(time.Minute)}, func(_ *record, at *start) { at.Named = nil }, "start N did not go on, and named ENVOY_CI_EVENTS in no line"},
		{"a wait that names nothing", []situation{waits}, func(_ *record, at *start) { at.Named = nil }, "start N did not go on, and named KV_envoy_sessions in no line"},
		{"one line where two are needed", []situation{goesOn}, func(_ *record, at *start) { at.Named[0].Lines = 1 }, "start N went on, and named KV_a in 1 lines, 1 of them after"},
		{"no line after the serving point", []situation{goesOn}, func(_ *record, at *start) { at.Named[0].AfterServing = 0 }, "start N went on, and named KV_a in 2 lines, 0 of them after"},
		{"no write at the first start with the variable unset", unset, func(got *record, _ *start) {
			got.Starts[0].Writes, got.Starts[1].Writes = nil, slices.Concat(got.Starts[1].Writes, got.Starts[0].Writes)
		}, "start 1 updated no store"},
		{"a create alone with the variable unset", unset, func(got *record, _ *start) { got.Starts[0].Writes[0].Request.verb = "CREATE" }, "start 1 updated no store"},
		{"no create of the deleted store with the variable unset", unset, func(got *record, _ *start) {
			got.Starts[0].Writes = slices.Concat(got.Starts[0].Writes, got.Starts[1].Writes)
			got.Starts[1].Writes = []write{{Source: sourceTrace, Request: request{"CREATE", "KV_a"}}, {Source: sourceTrace, Request: request{"UPDATE", "KV_made"}}}
		}, "start 2 did not create KV_made"},
	} {
		for _, given := range row.on {
			_, sound := given()
			for i := range sound.Starts {
				r, got := given.but(func(got *record) { row.fault(got, &got.Starts[i]) })()
				want := strings.ReplaceAll(row.want, "start N ", fmt.Sprintf("start %d ", i+1))
				t.Run(fmt.Sprintf("%s on %s, start %d", row.name, outcome{Hub: r.hub, Lacks: r.lacks, Unset: r.unset}.label(), i+1), func(t *testing.T) {
					if problems := judged.problems(r, got); len(problems) != 1 || !strings.Contains(problems[0], want) {
						t.Fatalf("the problems are %q, want one that contains %q", problems, want)
					}
				})
			}
		}
	}
}

func TestAStoreThatTheTestBuildHidesIsRefused(t *testing.T) {
	t.Parallel()
	asked := func(tags string, stores ...string) record {
		s := start{Asked: map[string]int{}}
		for _, store := range stores {
			s.Asked[store] = 1
		}
		return record{BuildTags: tags, Held: []string{"KV_a"}, Starts: []start{s}}
	}
	for _, row := range []struct {
		name          string
		with, without []string
		want          []string
	}{
		{"the same stores", []string{"KV_a", "KV_b"}, []string{"KV_a", "KV_b"}, nil},
		{"a store that only the test build asks for", []string{"KV_a", "KV_b"}, []string{"KV_a"}, nil},
		{"a store that the hub holds", []string{"KV_b"}, []string{"KV_a", "KV_b"}, []string{"production's build asked for KV_a and the build with testhooks did not"}},
		{"a store that the hub lacks", []string{"KV_a"}, []string{"KV_a", "KV_b"}, []string{"production's build asked for KV_b and the build with testhooks did not"}},
		{"no store on production's build", []string{"KV_a"}, nil, []string{"production's build asked for no store"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			problems := hiddenStores(asked("testhooks", row.with...), asked("", row.without...))
			if !slices.EqualFunc(problems, row.want, strings.Contains) {
				t.Fatalf("the problems are %q, want %q", problems, row.want)
			}
		})
	}
}

func TestARunIsAccepted(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		given   situation
		unnamed []string
	}{
		{"the full hub", onFullHub, []string{"KV_unmade"}},
		{"the start hub", onStartHub, nil},
		{"a store that it goes on without", without("KV_a", 2, 1, 2), nil},
		{"a store that it goes on without, and names and asks for once in a minute", without("KV_a", 1, 0, 1).watchedFor(time.Minute), nil},
		{"a store that it goes on without and never names", without("KV_a", 0, 0, 1), []string{"KV_a"}},
		{"a copied bucket named once, before the serving point", without("KV_"+bus.KnownSessionBucket, 1, 0, 2), nil},
		{"a stop before the serving point", without("ENVOY_CI_EVENTS", 1, 0, 1).but(ended), nil},
		{"a stop after the serving point", without("ENVOY_NOTIFICATIONS", 1, 0, 1).but(func(got *record) { last(got).Exited, got.Events = true, nil }), nil},
		{"a wait for a store that may hold up a start", without("KV_envoy_sessions", 1, 0, 2).but(waited), nil},
		{"a wait in a merge's run", without("ENVOY_CI_EVENTS", 1, 0, 1).but(waited).watchedFor(mergeWindow), nil},
		{"failed readiness reads without such a store", without("KV_envoy_ci_state", 1, 1, 2).but(func(got *record) { last(got).Unready = []string{"503"} }), nil},
		{"the variable unset", withoutVariable, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, got := row.given()
			if problems := judged.problems(r, got); len(problems) != 0 {
				t.Errorf("the problems are %q, want none", problems)
			}
			if unnamed := judged.unnamed(r, got); !slices.Equal(unnamed, row.unnamed) {
				t.Errorf("the unnamed stores are %q, want %q", unnamed, row.unnamed)
			}
		})
	}
}

func TestALineNamesAMissingStoreOnlyWithItsMakersRepair(t *testing.T) {
	t.Parallel()
	const row, made, copied = "KV_envoy_merge_state", "KV_legion_agents", "KV_envoy_known_sessions"
	line := func(message string) string {
		return `{"time":"2026-12-25T02:31:51.1Z","level":"WARN","msg":"a pass failed","error":"` + message + `"}`
	}
	for _, given := range []struct {
		name, line string
		want       []string
	}{
		{"a store of the table", line(bus.MissingStore(row, true, false, errors.New("nats: bucket not found")).Error()), []string{row}},
		{"a store of the session listener that the process makes too", line(bus.MissingStore(made, true, true, nil).Error()), []string{made}},
		{"a copied bucket", line(bus.MissingStore(copied, true, false, nil).Error()), []string{copied}},
		{"copied buckets that the listener lists", "level=WARN msg=\"listener KV bucket is missing\" buckets=\"[envoy_known_sessions envoy_roles]\" repair=\"make it with `envoy-infra buckets create`\"", []string{copied, "KV_envoy_roles"}},
		{"a store with no repair", line(made + " is missing, and " + bus.ErrStreamNotMade.Error()), nil},
		{"a store and its repair in other words", line(made + " is missing: " + bus.MissingStoreRepair(made).String()), []string{made}},
		{"another maker's repair", line(strings.ReplaceAll(bus.MissingStore(made, true, false, nil).Error(), made, row)), nil},
		{"a leader waited for", line("envoy nats stream has no leader yet, waiting: " + row), nil},
		{"a store in passing", line("opened " + copied), nil},
	} {
		t.Run(given.name, func(t *testing.T) {
			if got := missingStores(given.line); !slices.Equal(got, given.want) {
				t.Fatalf("the line names %q as missing, want %q: %s", got, given.want, given.line)
			}
		})
	}
}
