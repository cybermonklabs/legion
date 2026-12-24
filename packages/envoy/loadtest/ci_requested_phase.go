package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	crDispatchNames       = []string{crDispatchA, crDispatchB, crDispatchC}
	crWarmRequiredWindows = []string{"first-10m", "rest-first-hour", "10m-after-kill"}
	crColdWindowNames     = []string{"cold-preparation", "10m-after-cold", "rest-cold-traffic", "cold-drain"}
)

func crColdWindow(t, k, trafficEnd time.Time) string {
	switch {
	case k.IsZero() || t.Before(k):
		return "cold-preparation"
	case t.Before(k.Add(10 * time.Minute)):
		return "10m-after-cold"
	case t.Before(trafficEnd):
		return "rest-cold-traffic"
	default:
		return "cold-drain"
	}
}

func crTimeText(t time.Time) string { return t.Format(time.RFC3339Nano) }

type crCensusEntry struct {
	Kind         string    `json:"kind"`
	Key          string    `json:"key"`
	Head         string    `json:"head"`
	Episode      uint64    `json:"episode,omitempty"`
	Rev          uint64    `json:"rev,omitempty"`
	Written      time.Time `json:"written"`
	Window       string    `json:"window"`
	Outcome      string    `json:"outcome"`
	AnsweredAt   time.Time `json:"answered_at"`
	AnswerMs     float64   `json:"answer_ms"`
	GaveUpAt     time.Time `json:"gave_up_at"`
	PastBound    bool      `json:"past_answer_bound"`
	Fails        bool      `json:"fails"`
	Excluded     []string  `json:"excluded,omitempty"`
	Stands       bool      `json:"stands"`
	Final        bool      `json:"final"`
	Qualifies    bool      `json:"qualifies_as_negative_control"`
	Contribution string    `json:"contribution"`
}

type crColdHeads struct {
	From                   time.Time `json:"from"`
	Before                 time.Time `json:"before"`
	DistinctNewVerifyHeads int       `json:"distinct_new_verify_request_heads"`
	Minimum                int       `json:"minimum_distinct_new_verify_request_heads"`
}

type crEvidenceSet struct {
	run          crRunRecord
	kv           []crKVEntry
	notes        []crNotification
	history      []crHeadEvent
	calls        []crGitHubRequest
	arrivals     []crArrival
	deliveries   []crWebhookLine
	prepared     []crArrival
	coldPrepared []crArrival
	coldArrivals []crArrival
	leases       []crLeaseSample
	listener     []crLogLine
	dispatch     []crLogLine
}

type crLoad struct {
	name    string
	read    func(path string) error
	pastCut func(c crCut) bool
}

type crDamage struct {
	crLoad
	err error
}

func crRowsOf[T any](name string, into *[]T, past func(c crCut, row T) bool) crLoad {
	return crLoad{name: name,
		read: func(path string) error {
			rows, err := crReadJSONL[T](path)
			*into = rows
			return err
		},
		pastCut: func(c crCut) bool { return len(*into) > 0 && past(c, (*into)[len(*into)-1]) },
	}
}

func crLoadEvidence(dir string, run crRunRecord, cold bool, processes []string) (ev *crEvidenceSet, missing []string, damaged []crDamage) {
	ev = &crEvidenceSet{run: run}
	arrival := func(c crCut, a crArrival) bool { return a.Finished.After(c.At) }
	loads := []crLoad{
		crRowsOf("kv.jsonl", &ev.kv, func(c crCut, e crKVEntry) bool { return e.Rev > c.KV }),
		crRowsOf("notifications.jsonl", &ev.notes, func(c crCut, n crNotification) bool { return n.Seq > c.Notes }),
		crRowsOf("github-heads.jsonl", &ev.history, func(c crCut, h crHeadEvent) bool { return h.T.After(c.At) }),
		crRowsOf("github-requests.jsonl", &ev.calls, func(c crCut, r crGitHubRequest) bool { return r.Done.After(c.At) }),
		crRowsOf("arrivals.jsonl", &ev.arrivals, arrival),
		crRowsOf("webhooks.jsonl", &ev.deliveries, func(c crCut, d crWebhookLine) bool { return d.Done.After(c.At) }),
		crRowsOf("preparation.jsonl", &ev.prepared, arrival),
		crRowsOf("lease.jsonl", &ev.leases, func(c crCut, l crLeaseSample) bool { return l.T.After(c.At) }),
	}
	if cold {
		loads = append(loads, crRowsOf("cold-preparation.jsonl", &ev.coldPrepared, arrival), crRowsOf("cold-arrivals.jsonl", &ev.coldArrivals, arrival))
	}
	names := append([]string{"listener"}, processes...)
	logs := make([][]crLogLine, len(names))
	for i, name := range names {
		var last time.Time
		loads = append(loads, crLoad{name: "logs/" + name + ".log",
			read: func(path string) (err error) {
				logs[i], last, err = crReadLogs(path, name)
				return err
			},
			pastCut: func(c crCut) bool { return last.After(c.At) },
		})
	}
	errs := make([]error, len(loads))
	var wg sync.WaitGroup
	for i, l := range loads {
		wg.Go(func() { errs[i] = l.read(filepath.Join(dir, l.name)) })
	}
	wg.Wait()
	for i, err := range errs {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			missing = append(missing, loads[i].name)
		case err != nil:
			damaged = append(damaged, crDamage{crLoad: loads[i], err: err})
		}
	}
	ev.listener = logs[0]
	for _, l := range logs[1:] {
		ev.dispatch = append(ev.dispatch, l...)
	}
	sort.SliceStable(ev.dispatch, func(a, b int) bool { return ev.dispatch[a].T.Before(ev.dispatch[b].T) })
	return ev, missing, damaged
}

func crKeep[T any](rows []T, keep func(T) bool) []T {
	out := make([]T, 0, len(rows))
	for _, row := range rows {
		if keep(row) {
			out = append(out, row)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (ev *crEvidenceSet) cut(c crCut, run crRunRecord) *crEvidenceSet {
	return &crEvidenceSet{
		run:          run,
		kv:           crKeep(ev.kv, c.kv),
		notes:        crKeep(ev.notes, c.note),
		history:      crKeep(ev.history, c.head),
		calls:        crKeep(ev.calls, c.call),
		arrivals:     crKeep(ev.arrivals, c.arrival),
		deliveries:   crKeep(ev.deliveries, c.webhook),
		prepared:     crKeep(ev.prepared, c.arrival),
		coldPrepared: crKeep(ev.coldPrepared, c.arrival),
		coldArrivals: crKeep(ev.coldArrivals, c.arrival),
		leases:       crKeep(ev.leases, c.lease),
		listener:     crKeep(ev.listener, c.log),
		dispatch:     crKeep(ev.dispatch, c.log),
	}
}

type crCensusSpec struct {
	phase     string
	from, end time.Time
	window    func(time.Time) string
	names     []string
	required  []string
	rowIn     func(time.Time) bool
	holders   []string
	failUntil time.Time
}

type crCensusResult struct {
	j        *crJudgment
	invalid  []string
	passes   []crReconcilePass
	episodes []*crVerifyEpisode
	windows  map[string]*crWindowSummary
}

func crCensus(ev *crEvidenceSet, s crCensusSpec) crCensusResult {
	run := &ev.run
	j := &crJudgment{Verdict: "INVALID", Phase: s.phase, End: s.end, Inputs: run.InputLines, Binaries: run.BinaryRecords, Resources: run.Resources,
		T0: run.T0, MeasuredEnd: run.MeasuredEnd, Kill: run.Kill, Unmodelled: map[string]int{},
		GitHubLatencyMs: float64(run.Options.Inputs.GitHubLatency) / float64(time.Millisecond), WorkloadInterpretation: crStressInterpretation}
	var invalid []string
	in := func(t time.Time) bool { return s.rowIn == nil || s.rowIn(t) }
	for _, e := range ev.kv {
		if e.Error != "" && in(e.T) {
			invalid = append(invalid, fmt.Sprintf("KV revision %d: %s", e.Rev, e.Error))
		}
	}
	for _, n := range ev.notes {
		if in(n.T) && (n.Error != "" || n.DedupeKey == "") {
			invalid = append(invalid, fmt.Sprintf("notification sequence %d has no valid envelope", n.Seq))
		}
	}
	for _, a := range ev.arrivals {
		if a.Error != "" && in(a.Finished) {
			invalid = append(invalid, fmt.Sprintf("arrival %d: %s", a.Number, a.Error))
		}
	}
	for _, a := range ev.coldArrivals {
		if a.Error != "" && in(a.Finished) {
			invalid = append(invalid, fmt.Sprintf("appended arrival %d: %s", a.Number, a.Error))
		}
	}
	for _, w := range ev.deliveries {
		if in(w.Done) && (w.Status != 200 || w.Error != "") {
			invalid = append(invalid, fmt.Sprintf("webhook %s HTTP %d: %s", w.Delivery, w.Status, w.Error))
		}
	}
	for _, a := range ev.prepared {
		if a.Error != "" && in(a.Finished) {
			invalid = append(invalid, fmt.Sprintf("prepared head %d: %s", a.Number, a.Error))
		}
	}
	for _, a := range ev.coldPrepared {
		if a.Error != "" && in(a.Finished) {
			invalid = append(invalid, fmt.Sprintf("appended preparation head %d: %s", a.Number, a.Error))
		}
	}
	for _, l := range ev.leases {
		if in(l.T) && (l.Error != "" || l.Holders > 1 || l.Holder != "" && !slices.Contains(s.holders, l.Holder)) {
			invalid = append(invalid, fmt.Sprintf("invalid lease observation at %s: holder=%s holders=%d error=%s", l.T, l.Holder, l.Holders, l.Error))
		}
	}
	j.ListenerLogs, j.DispatchLogs = ev.listener, ev.dispatch
	episodes, _ := crBuildEpisodes(ev.kv, run.KVIdentity, ev.listener, ev.notes, s.from, s.end)
	for _, ep := range episodes {
		if s.from.IsZero() || ep.Created.After(s.from) {
			j.Verify = append(j.Verify, ep)
			invalid = append(invalid, ep.Problems...)
		}
	}
	for _, r := range crBuildReads(ev.kv, run.KVIdentity, ev.dispatch, ev.history, ev.calls, s.end) {
		if s.from.IsZero() || r.Created.After(s.from) {
			j.Reads = append(j.Reads, r)
		}
	}
	j.VerifyEpisodes, j.ReadRequests = len(j.Verify), len(j.Reads)
	windows := map[string]*crWindowSummary{}
	for _, name := range s.names {
		w := &crWindowSummary{Name: name, Required: slices.Contains(s.required, name)}
		windows[name] = w
		j.Windows = append(j.Windows, w)
	}
	at := func(t time.Time) *crWindowSummary {
		if !in(t) {
			return nil
		}
		return windows[s.window(t)]
	}
	kinds := map[string]crHeadKind{}
	for _, h := range ev.history {
		if h.Event == "registered" {
			kinds[h.SHA] = crHeadKind(h.Kind)
		}
	}
	requested := map[string]time.Time{}
	for _, e := range ev.kv {
		if e.Op != "put" || e.Kind != crKeyVerify && e.Kind != crKeyRead {
			continue
		}
		sha := crHeadSHAFromKey(e.Key)
		if _, seen := requested[sha]; seen {
			continue
		}
		requested[sha] = e.T
		if kinds[sha].background() && in(e.T) {
			invalid = append(invalid, fmt.Sprintf("background cohort head %s (%s) became a listener %s request target at %s", sha, kinds[sha], e.Kind, crTimeText(e.T)))
		}
	}
	for _, call := range ev.calls {
		if !in(call.Done) {
			continue
		}
		j.GitHubAnswers++
		if call.NotModified {
			j.GitHubNotModified++
		}
		if call.Route == crRouteUnmodelled {
			j.Unmodelled[call.Method+" "+call.Path]++
		}
		if call.Injected {
			j.InjectedFaults++
			asked, isRequested := requested[call.SHA]
			switch {
			case call.Status != 502 || call.Route != crRouteCheckRuns && call.Route != crRouteCheckSuites && call.Route != crRouteStatus || kinds[call.SHA] != crKindFailing:
				invalid = append(invalid, fmt.Sprintf("injected %d on %s for head %s of kind %q is not the planned 502 of a background-failing head's CI listing", call.Status, call.Route, call.SHA, kinds[call.SHA]))
			case call.T.Before(run.T0) || !call.T.Before(s.failUntil):
				invalid = append(invalid, fmt.Sprintf("injected 502 for head %s at %s is outside the injected-failure window %s to %s", call.SHA, crTimeText(call.T), crTimeText(run.T0), crTimeText(s.failUntil)))
			case isRequested && !asked.After(call.T):
				invalid = append(invalid, fmt.Sprintf("injected 502 for head %s at %s reached a listener request target, asked about since %s", call.SHA, crTimeText(call.T), crTimeText(asked)))
			}
			continue
		}
		if call.Status >= 400 && call.Route != crRouteUnmodelled {
			invalid = append(invalid, fmt.Sprintf("modelled GitHub route %s returned an unexpected %d: %s", call.Route, call.Status, call.Note))
		}
	}
	var passes []crReconcilePass
	for _, l := range ev.dispatch {
		if l.Message != "ci reconcile pass" {
			continue
		}
		duration, err := time.ParseDuration(l.Fields["duration"])
		if err != nil || duration < 0 {
			if in(l.T) {
				invalid = append(invalid, fmt.Sprintf("reconcile pass line of %s at %s has no readable duration %q, so its window is not known", l.Process, crTimeText(l.T), l.Fields["duration"]))
			}
			continue
		}
		counters := map[string]int{}
		for _, key := range []string{"heads_unread", "heads", "heads_failed", "heads_waiting", "heads_held"} {
			if counters[key], err = l.count(key); err != nil {
				break
			}
		}
		if err != nil {
			if in(l.T) {
				invalid = append(invalid, fmt.Sprintf("reconcile pass line of %s at %s: %v, so its background state is not known", l.Process, crTimeText(l.T), err))
			}
			continue
		}
		pass := crReconcilePass{T: l.T, Started: l.T.Add(-duration), Duration: duration, Process: l.Process,
			HeadsUnread: counters["heads_unread"], Heads: counters["heads"], HeadsFailed: counters["heads_failed"],
			HeadsWaiting: counters["heads_waiting"], HeadsHeld: counters["heads_held"], Deadline: l.Fields["deadline_reached"] == "true"}
		if in(l.T) {
			pass.Window = s.window(l.T)
		}
		passes = append(passes, pass)
		if !in(l.T) {
			continue
		}
		j.ReconcileLines = append(j.ReconcileLines, pass)
		if j.ReconcilePasses == 0 {
			j.ReconcileHeldMin = pass.HeadsHeld
		}
		j.ReconcileHeldMin, j.ReconcileHeldMax = min(j.ReconcileHeldMin, pass.HeadsHeld), max(j.ReconcileHeldMax, pass.HeadsHeld)
		j.ReconcilePasses++
		if w := windows[pass.Window]; w != nil {
			w.ReconcilePasses++
			w.HeadsHeldMax, w.HeadsWaitingMax = max(w.HeadsHeldMax, pass.HeadsHeld), max(w.HeadsWaitingMax, pass.HeadsWaiting)
		}
	}
	for _, l := range ev.listener {
		if !strings.HasPrefix(l.Message, "checks verify gave up;") || !in(l.T) {
			continue
		}
		j.ListenerGiveUps++
		j.GiveUps = append(j.GiveUps, l)
		if crFakeSettledBy(ev.history, l.Fields["sha"], l.T) {
			j.SettledHeadGiveUps++
		}
	}
	for _, ep := range j.Verify {
		w := at(ep.Created)
		if w != nil {
			w.VerifyEpisodes++
		}
		for _, req := range ep.Requests {
			if rw := at(req.T); rw != nil {
				rw.VerifyRequests++
			}
		}
		if ep.Outcome == "settled" {
			if w != nil {
				w.VerifySettled++
				w.VerifyMaxMs = math.Max(w.VerifyMaxMs, ep.AnswerMs)
			}
		} else {
			if w != nil {
				w.VerifyFailed++
			}
			j.VerifyFailures++
		}
		for _, stamp := range ep.Stamps {
			if !stamp.Accepted {
				j.StaleStamps++
			}
		}
		answered := !ep.AcceptedAt.IsZero()
		if answered {
			j.LongestVerifyAnswerMs = math.Max(j.LongestVerifyAnswerMs, ep.AnswerMs)
		}
		atEnd := !answered && (ep.Outcome == "unanswered" || ep.Outcome == "open_at_end")
		if atEnd {
			j.VerifyUnansweredAtEnd++
		}
		if !ep.PastBound {
			continue
		}
		switch {
		case answered:
			j.VerifyPastBound.Answered++
		case atEnd:
			j.VerifyPastBound.OpenAtEnd++
		case ep.Outcome == "superseded_without_answer":
			j.VerifyPastBound.Superseded++
		case ep.Outcome == "gave_up":
			j.VerifyPastBound.GaveUp++
		default:
			continue
		}
		j.VerifyPastBound.Total++
		j.VerifyPastBound.LongestMs = math.Max(j.VerifyPastBound.LongestMs, durationMs(ep.waited()))
		if j.Reproduction == nil {
			j.Reproduction = crReproductionOf(ep, ev.history, ev.kv, ev.listener)
		}
	}
	for _, r := range j.Reads {
		w := at(r.Created)
		if w != nil {
			w.ReadRequests++
		}
		if r.Outcome == "answered" {
			if w != nil {
				w.ReadAnswered++
				w.ReadMaxMs = math.Max(w.ReadMaxMs, r.AnswerMs)
			}
		} else {
			if w != nil {
				w.ReadFailed++
			}
			j.ReadFailures++
		}
		if r.Delete.Rev != 0 {
			j.LongestReadAnswerMs = math.Max(j.LongestReadAnswerMs, r.AnswerMs)
		}
		if !r.NextRequest.IsZero() {
			j.ReadsNotBeforeNext++
		}
	}
	return crCensusResult{j: j, invalid: invalid, passes: passes, episodes: episodes, windows: windows}
}

const (
	crListenerGuardOn   = "listener CI settlement guard on"
	crVerifyWatchWarmUp = "ci verify requests cache warm-up"
)

func crListenerAndLoops(ev *crEvidenceSet, listener bool, processes ...string) []string {
	var invalid []string
	if listener && !slices.ContainsFunc(ev.listener, func(l crLogLine) bool {
		return l.Message == crListenerGuardOn && l.Fields["verify_via_dispatch"] == "true"
	}) {
		invalid = append(invalid, "listener did not report that its settlements wait for Dispatch's verify (ENVOY_CI_VERIFY=on)")
	}
	for _, name := range processes {
		if !slices.ContainsFunc(ev.dispatch, func(l crLogLine) bool {
			return l.Process == name && l.Message == crVerifyWatchWarmUp
		}) {
			invalid = append(invalid, name+" did not enable its real CI reconcile/verify loops")
		}
	}
	return invalid
}

func crRequiredWindows(windows []*crWindowSummary) []string {
	var invalid []string
	for _, w := range windows {
		if w.Required && (w.VerifyRequests < 1 || w.ReadRequests < 1) {
			invalid = append(invalid, fmt.Sprintf("window %s has verify=%d read=%d; both actual listener request kinds are required", w.Name, w.VerifyRequests, w.ReadRequests))
		}
	}
	return invalid
}

func crUnexpectedExits(processes []crProcessRecord, in func(time.Time) bool) []string {
	var invalid []string
	for _, p := range processes {
		if p.Unexpected && in(p.Exited) {
			invalid = append(invalid, fmt.Sprintf("early child exit: %s pid=%d %s", p.Name, p.PID, p.Exit))
		}
	}
	return invalid
}

func crSurvivor(run *crRunRecord) crProcessRecord {
	name := ""
	switch run.Kill.Name {
	case crDispatchA:
		name = crDispatchB
	case crDispatchB:
		name = crDispatchA
	}
	for _, p := range run.Processes {
		if p.Name == name && name != "" {
			return p
		}
	}
	return crProcessRecord{Name: name}
}

func crHourOneKill(run *crRunRecord) []string {
	k := run.Kill
	var invalid []string
	if k.SignalAt.IsZero() || k.Sample.Holders != 1 || k.Sample.Holder != k.Name || k.Signal != "SIGKILL" || k.ExitedAt.IsZero() || k.SignalAt.Before(k.Scheduled) || k.SignalAt.Sub(k.Scheduled) > 65*time.Second || k.SignalAt.Sub(k.Sample.T) > time.Second {
		invalid = append(invalid, "missing/wrong ci-verify lease-holder kill evidence at hour one")
	}
	if !k.SignalAt.IsZero() && !k.ExitedAt.IsZero() && (k.ExitedAt.Sub(k.SignalAt) > crExitBound || !k.ExitWithinBound) {
		invalid = append(invalid, fmt.Sprintf("the hour-one exit was confirmed %s after its signal, past %s: a missed harness bound", k.ExitedAt.Sub(k.SignalAt), crExitBound))
	}
	if !slices.ContainsFunc(run.Processes, func(p crProcessRecord) bool { return p.Name == k.Name && p.PID == k.PID }) {
		invalid = append(invalid, "killed PID was not the harness-started Dispatch named by pg_locks/application_name")
	}
	return invalid
}

func crMissedBounds(run *crRunRecord) []crInterval {
	var out []crInterval
	signal := func(name string, at, exited time.Time) {
		switch {
		case at.IsZero():
		case exited.IsZero():
			out = append(out, crInterval{From: at.Add(crExitBound), Reason: fmt.Sprintf("the %s exit was never confirmed after its signal at %s", name, crTimeText(at))})
		case exited.Sub(at) > crExitBound:
			out = append(out, crInterval{From: at.Add(crExitBound), Until: exited, Reason: fmt.Sprintf("the %s exit was confirmed %s after its signal, past %s", name, exited.Sub(at), crExitBound)})
		}
	}
	signal("hour-one", run.Kill.SignalAt, run.Kill.ExitedAt)
	signal("cold", run.Cold.SignalAt, run.Cold.ExitedAt)
	if exited := run.Cold.ExitedAt; !exited.IsZero() {
		started := run.Replacement.Started
		switch {
		case started.IsZero():
			out = append(out, crInterval{From: exited.Add(crStartBound), Reason: "no replacement started after the cold exit"})
		case started.Sub(exited) > crStartBound:
			out = append(out, crInterval{From: exited.Add(crStartBound), Until: started, Reason: fmt.Sprintf("the replacement started %s after the cold exit, past %s", started.Sub(exited), crStartBound)})
		}
	}
	return out
}

func (iv crInterval) meets(from, to time.Time) bool {
	return !iv.From.After(to) && (iv.Until.IsZero() || !iv.Until.Before(from))
}

type crPhaseFaults struct {
	end       time.Time
	intervals []crInterval
	errors    map[string]string
	broken    []string
}

func crFaults(kv []crKVEntry, gaps []crGap, kvCovered bool, bounds []crInterval, calls []crGitHubRequest, end time.Time) crPhaseFaults {
	f := crPhaseFaults{end: end, intervals: slices.Clone(bounds), errors: map[string]string{}}
	for _, g := range gaps {
		span := crInterval{Reason: fmt.Sprintf("a KV observer gap of revisions %d to %d", g.From, g.To)}
		for _, e := range kv {
			if e.Rev < g.From {
				span.From = e.T
			} else if e.Rev > g.To {
				span.Until = e.T
				break
			}
		}
		f.intervals = append(f.intervals, span)
	}
	if !kvCovered && len(kv) > 0 {
		f.intervals = append(f.intervals, crInterval{From: kv[len(kv)-1].T, Reason: "the KV observer wrote nothing after its last revision"})
	}
	for _, call := range calls {
		if call.Done.After(end) || call.SHA == "" || !call.Injected && (call.Status < 400 || call.Route == crRouteUnmodelled) {
			continue
		}
		if _, seen := f.errors[call.SHA]; !seen {
			f.errors[call.SHA] = fmt.Sprintf("GitHub %d on %s at %s", call.Status, call.Route, crTimeText(call.T))
		}
	}
	return f
}

func (f crPhaseFaults) exclusions(head string, written time.Time) []string {
	var why []string
	if e, ok := f.errors[crHeadSHAFromKey(head)]; ok {
		why = append(why, "its head received a harness-made "+e)
	}
	if written.IsZero() {
		return why
	}
	to := written.Add(crAnswerBound)
	if to.After(f.end) {
		to = f.end
	}
	for _, iv := range f.intervals {
		if iv.meets(written, to) {
			why = append(why, iv.Reason)
		}
	}
	return why
}

func crJudgedFrom(kind string) []string {
	if kind != crKeyRead {
		return []string{"kv.jsonl", "github-requests.jsonl", "logs/listener.log"}
	}
	files := []string{"kv.jsonl", "github-requests.jsonl", "github-heads.jsonl"}
	for _, name := range crDispatchNames {
		files = append(files, "logs/"+name+".log")
	}
	return files
}

func (f crPhaseFaults) unprovable(kind string) []string {
	var why []string
	for _, file := range crJudgedFrom(kind) {
		if slices.Contains(f.broken, file) {
			why = append(why, file+", which this request is judged from, is missing or cut short at a damaged line")
		}
	}
	return why
}

func crEntries(j *crJudgment, episodes []*crVerifyEpisode, from time.Time, f crPhaseFaults, window func(time.Time) string) []crCensusEntry {
	var out []crCensusEntry
	if n := len(j.Verify) + len(j.Reads) + len(j.GiveUps); n > 0 {
		out = make([]crCensusEntry, 0, n)
	}
	for _, ep := range j.Verify {
		out = append(out, crCensusEntry{Kind: crKeyVerify, Key: ep.Key, Head: ep.Head, Episode: ep.Episode, Written: ep.Created, Window: window(ep.Created),
			Outcome: ep.Outcome, AnsweredAt: ep.AcceptedAt, AnswerMs: ep.AnswerMs, GaveUpAt: ep.GaveUpAt, PastBound: ep.PastBound,
			Fails: ep.Outcome != "settled", Excluded: append(f.exclusions(ep.Head, ep.Created), f.unprovable(crKeyVerify)...)})
	}
	for _, r := range j.Reads {
		past := r.Delete.Rev == 0 && f.end.Sub(r.Created) >= crAnswerBound || r.Delete.Rev != 0 && !crWithinBound(r.Created, r.Delete.T)
		out = append(out, crCensusEntry{Kind: crKeyRead, Key: r.Key, Head: r.Head, Rev: r.Rev, Written: r.Created, Window: window(r.Created),
			Outcome: r.Outcome, AnsweredAt: r.Delete.T, AnswerMs: r.AnswerMs, PastBound: past,
			Fails: r.Outcome != "answered", Excluded: append(f.exclusions(r.Head, r.Created), f.unprovable(crKeyRead)...)})
	}
	for _, l := range j.GiveUps {
		head, request := l.head(), l.uint("request")
		var ep *crVerifyEpisode
		for _, candidate := range episodes {
			if candidate.Head == head && slices.ContainsFunc(candidate.Requests, func(r crRevision) bool { return r.Rev == request }) {
				ep = candidate
				break
			}
		}
		if ep != nil && (from.IsZero() || ep.Created.After(from)) {
			continue
		}
		e := crCensusEntry{Kind: "give_up", Key: "verify." + head, Head: head, Rev: request, Window: window(l.T), Outcome: "gave_up", GaveUpAt: l.T, Fails: true}
		if ep != nil {
			e.Episode, e.Written, e.PastBound = ep.Episode, ep.Created, l.T.Sub(ep.Created) >= crAnswerBound
		}
		e.Excluded = append(f.exclusions(head, e.Written), f.unprovable(e.Kind)...)
		out = append(out, e)
	}
	return out
}

func (e crCensusEntry) describe() string {
	return fmt.Sprintf("%s %s written %s: %s", e.Kind, e.Key, crTimeText(e.Written), e.Outcome)
}

func crSettle(j *crJudgment, invalid []string) []string {
	var requests, giveUps []string
	for _, e := range j.Entries {
		if len(e.Excluded) == 0 {
			continue
		}
		what := e.describe() + " (" + strings.Join(e.Excluded, "; ") + ")"
		if e.Kind == "give_up" || !e.GaveUpAt.IsZero() {
			giveUps = append(giveUps, what)
		} else {
			requests = append(requests, what)
		}
	}
	if len(requests) > 0 {
		invalid = append(invalid, fmt.Sprintf("%d requests are not judged, since a KV observer gap, a missed harness bound or a harness-made GitHub error falls in their ten minutes or on their head, or a file they are judged from is missing or damaged; the first: %s", len(requests), requests[0]))
	}
	if len(giveUps) > 0 {
		invalid = append(invalid, fmt.Sprintf("%d give-ups of requests the harness-fault rules exclude are reported, never passing; the first: %s", len(giveUps), giveUps[0]))
	}
	return invalid
}

func crDecide(j *crJudgment, mode string, finalValid bool) {
	head := mode != "baseline"
	phaseValid := len(j.Invalid) == 0
	j.FinalFailures, j.StandingFailures, j.ExcludedRequests, j.QualifyingVerify = 0, 0, 0, 0
	failing := false
	var first *crCensusEntry
	for i := range j.Entries {
		e := &j.Entries[i]
		judged := len(e.Excluded) == 0
		e.Qualifies = e.Kind == crKeyVerify && e.PastBound && judged
		e.Stands = head && e.Fails && judged && e.PastBound && !e.Written.IsZero() && !e.Written.Add(crAnswerBound).After(j.End)
		e.Final = e.Stands || head && e.Fails && judged && finalValid
		if e.Stands || head && e.Fails && judged && phaseValid {
			failing = true
		}
		switch {
		case !judged:
			j.ExcludedRequests++
			e.Contribution = "not judged: the arm is INVALID"
		case !head && e.Qualifies:
			j.QualifyingVerify++
			e.Contribution = "negative control"
		case !head:
			e.Contribution = "no reproduction"
		case e.Stands:
			e.Contribution = "failure that stands, final"
		case e.Final:
			e.Contribution = "failure, final"
		case e.Fails:
			e.Contribution = "failure, not final: the evidence is INVALID"
		default:
			e.Contribution = "pass"
		}
		if e.Stands {
			j.StandingFailures++
		}
		if e.Final {
			j.FinalFailures++
			if first == nil {
				first = e
			}
		}
	}
	switch {
	case !head && !phaseValid:
		j.Verdict = "INVALID"
	case !head && j.QualifyingVerify > 0:
		j.Verdict = "REPRODUCED"
	case !head:
		j.Verdict = "NOT_REPRODUCED"
	case failing:
		j.Verdict = "FAIL"
	case !phaseValid:
		j.Verdict = "INVALID"
	default:
		j.Verdict = "PASS"
	}
	j.OK = j.Verdict == "PASS" || j.Verdict == "REPRODUCED"
	j.Reasons = slices.Clone(j.Invalid)
	if first != nil {
		j.Reasons = append(j.Reasons, fmt.Sprintf("%d final failures (%d stand even when the arm is INVALID); the first: %s", j.FinalFailures, j.StandingFailures, first.describe()))
	}
}

func crFindPass(c *crBackgroundCase, passes []crReconcilePass, kv []crKVEntry, ok func(crReconcilePass) bool) {
	for _, pass := range passes {
		if !ok(pass) || pass.HeadsHeld == 0 || pass.HeadsWaiting == 0 {
			continue
		}
		verify, read := crPassRequests(pass, kv)
		if verify == 0 || read == 0 {
			continue
		}
		c.Pass, c.Holder, c.VerifyRequests, c.ReadRequests, c.Qualified = &pass, pass.Process, verify, read, true
		return
	}
}

func crPassRequests(pass crReconcilePass, kv []crKVEntry) (verify, read int) {
	for _, e := range kv {
		if e.Op != "put" || e.T.Before(pass.Started) || e.T.After(pass.T) {
			continue
		}
		switch e.Kind {
		case crKeyVerify:
			verify++
		case crKeyRead:
			read++
		}
	}
	return verify, read
}

func crLived(processes []crProcessRecord, pass crReconcilePass) bool {
	return slices.ContainsFunc(processes, func(p crProcessRecord) bool {
		return p.Name == pass.Process && !p.Started.IsZero() && !pass.Started.Before(p.Started) && (p.Exited.IsZero() || !pass.T.After(p.Exited))
	})
}

func crWarmSamples(passes []crReconcilePass, kv []crKVEntry, run *crRunRecord, required bool) []crBackgroundCase {
	kill := run.Kill.SignalAt
	first := crBackgroundCase{Case: "first-hour reconcile pass, in the rest of the first hour", From: run.T0.Add(10 * time.Minute), Before: kill, Required: required}
	crFindPass(&first, passes, kv, func(p crReconcilePass) bool {
		return crLived(run.Processes, p) && !p.Started.Before(first.From) && p.Started.Before(first.Before)
	})
	second := crBackgroundCase{Case: "post-kill reconcile pass, starting within 10 minutes of the hour-one signal", From: kill, Before: kill.Add(10 * time.Minute), Required: required}
	if !kill.IsZero() {
		crFindPass(&second, passes, kv, func(p crReconcilePass) bool {
			return crLived(run.Processes, p) && !p.Started.Before(second.From) && p.Started.Before(second.Before)
		})
	}
	return []crBackgroundCase{first, second}
}

func crColdSamples(passes []crReconcilePass, kv []crKVEntry, run *crRunRecord, required bool) []crBackgroundCase {
	k := run.Cold.SignalAt
	survivor := crSurvivor(run).Name
	last := crBackgroundCase{Case: "survivor's last completed reconcile pass before the cold signal", Holder: survivor, Before: k, Required: required}
	for _, pass := range passes {
		if survivor != "" && !k.IsZero() && pass.Process == survivor && pass.T.Before(k) && crLived(run.Processes, pass) && (last.Pass == nil || pass.T.After(last.Pass.T)) {
			last.Pass = &pass
		}
	}
	if last.Pass != nil {
		last.VerifyRequests, last.ReadRequests = crPassRequests(*last.Pass, kv)
		last.Qualified = last.Pass.HeadsHeld > 0 && last.Pass.HeadsWaiting > 0
	}
	r := run.Replacement
	var exited time.Time
	for _, p := range run.Processes {
		if p.Name == r.Name && p.PID == r.PID {
			exited = p.Exited
		}
	}
	lived := func(p crReconcilePass) bool {
		return r.Name != "" && !r.Started.IsZero() && p.Process == r.Name && !p.Started.Before(r.Started) && (exited.IsZero() || !p.T.After(exited))
	}
	first := crBackgroundCase{Case: "replacement's first completed reconcile pass", Holder: r.Name, From: r.Started}
	for _, pass := range passes {
		if lived(pass) && (first.Pass == nil || pass.T.Before(first.Pass.T)) {
			first.Pass = &pass
		}
	}
	if first.Pass != nil {
		first.VerifyRequests, first.ReadRequests = crPassRequests(*first.Pass, kv)
		first.Qualified = true
	}
	positive := crBackgroundCase{Case: "replacement reconcile pass with held and waiting heads and both request kinds, ending before the appended traffic ends", Holder: r.Name, From: r.Started, Before: k.Add(run.Timing.ColdTraffic), Required: required}
	if !k.IsZero() {
		crFindPass(&positive, passes, kv, func(p crReconcilePass) bool { return lived(p) && p.T.Before(positive.Before) })
	}
	return []crBackgroundCase{last, first, positive}
}

func crSampleProblems(samples []crBackgroundCase) []string {
	var invalid []string
	for _, c := range samples {
		if !c.Required || c.Qualified {
			continue
		}
		what := "no pass"
		if c.Pass != nil {
			what = fmt.Sprintf("its pass logged at %s has heads_held=%d heads_waiting=%d, and no older pass substitutes", crTimeText(c.Pass.T), c.Pass.HeadsHeld, c.Pass.HeadsWaiting)
		}
		invalid = append(invalid, fmt.Sprintf("retry-state sample missing: the %s (%s, from %s, before %s): %s", c.Case, c.Holder, crTimeText(c.From), crTimeText(c.Before), what))
	}
	return invalid
}

func crInRange(n int, r [2]int) bool { return r[0] > 0 && n >= r[0] && n <= r[1] }

func crJudgeWarmView(dir string) (*crJudgment, error) {
	var run crRunRecord
	if err := readJSONFile(filepath.Join(dir, "run.json"), &run); err != nil {
		return nil, err
	}
	ev, missing, damaged := crLoadEvidence(dir, run, false, []string{crDispatchA, crDispatchB})
	if len(damaged) > 0 {
		return nil, damaged[0].err
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("the warm view %s lacks %s", dir, strings.Join(missing, ", "))
	}
	return crJudgeWarm(ev), nil
}

func crJudgeWarm(ev *crEvidenceSet) *crJudgment {
	run := &ev.run
	t := run.Timing
	w := run.ObservationEnd
	window := func(at time.Time) string { return crWindow(at, run.T0, run.Kill.SignalAt, run.MeasuredEnd) }
	c := crCensus(ev, crCensusSpec{phase: "warm", end: w, window: window, names: crWindowNames, required: crWarmRequiredWindows,
		holders: crDispatchNames, failUntil: run.T0.Add(t.InjectedFailures)})
	j := c.j
	invalid := slices.Clone(run.Errors)
	if !run.Completed {
		invalid = append(invalid, fmt.Sprintf("the warm phase was truncated: its observation ended at %s, before W", crTimeText(w)))
	}
	if run.KVIdentity == 0 {
		invalid = append(invalid, "missing CI bucket stream identity")
	}
	if len(run.Resources) == 0 {
		invalid = append(invalid, "missing resource evidence")
	}
	if len(run.WarmObservers) == 0 {
		invalid = append(invalid, "no warm catch-up was recorded at W")
	}
	for _, o := range run.WarmObservers {
		invalid = append(invalid, o.problems(w)...)
	}
	invalid = append(invalid, crUnexpectedExits(run.Processes, func(at time.Time) bool { return !at.After(w) })...)
	invalid = append(invalid, c.invalid...)
	invalid = append(invalid, crListenerAndLoops(ev, true, crDispatchA, crDispatchB)...)
	var problems []string
	j.Chronology, problems = crColdStart(run, ev.prepared, ev.deliveries, ev.arrivals, ev.dispatch)
	invalid = append(invalid, problems...)
	for _, a := range ev.arrivals {
		if !crInRange(a.Number, run.Identities.Warm) {
			invalid = append(invalid, fmt.Sprintf("warm arrival %d is outside the warm identity range %v", a.Number, run.Identities.Warm))
			break
		}
	}
	for _, a := range ev.prepared {
		if !crInRange(a.Number, run.Identities.WarmPreparation) {
			invalid = append(invalid, fmt.Sprintf("prepared head %d is outside the warm preparation identity range %v", a.Number, run.Identities.WarmPreparation))
			break
		}
	}
	j.Hours = crCountActualHeads(ev.kv, run, c.windows)
	j.Preparation = crPreparedHeads(ev.prepared, ev.deliveries, ev.history, ev.kv, run)
	if run.MeasuredEnd.Sub(run.T0) != t.WarmTraffic || w.Before(run.MeasuredEnd.Add(t.Drain)) || run.RealElapsedSeconds < (t.WarmTraffic+t.Drain).Seconds() {
		invalid = append(invalid, "warm traffic or the warm drain was truncated")
	}
	invalid = append(invalid, crHourOneKill(run)...)
	required := run.Mode == "baseline" || run.InheritsRetryState
	j.Background = crWarmSamples(c.passes, ev.kv, run, required)
	if !run.Preflight {
		invalid = append(invalid, crRequiredWindows(j.Windows)...)
		invalid = append(invalid, crSampleProblems(j.Background)...)
		for i := range j.Hours {
			hour := &j.Hours[i]
			hour.MinimumVerify = crDefaultMinimumDistinctVerify
			if hour.VerifyDistinctHeads < hour.MinimumVerify {
				invalid = append(invalid, fmt.Sprintf("measured hour %d had %d distinct actual verify-request heads, below Verification v28's %d; pushed events and retry lines do not count", hour.Hour, hour.VerifyDistinctHeads, hour.MinimumVerify))
			}
		}
		k, survivor := run.Kill, crSurvivor(run).Name
		if run.Mode == "baseline" && (survivor == "" || k.Takeover.Holder != survivor || k.Takeover.Holders != 1 || !crWithinBound(k.SignalAt, k.Takeover.T)) {
			invalid = append(invalid, "surviving Dispatch did not demonstrably take ci-verify within ten minutes of the hour-one signal")
		}
		if required && j.ReconcilePasses == 0 {
			invalid = append(invalid, "no actual reconcile pass evidence")
		}
	}
	kv, _ := crKVAt(crObserversAt(run, w, run.WarmObservers))
	j.Entries = crEntries(j, c.episodes, time.Time{}, crFaults(ev.kv, kv.Gaps, kv.covered(), crMissedBounds(run), ev.calls, w), window)
	j.Invalid = crSettle(j, invalid)
	crDecide(j, run.Mode, len(j.Invalid) == 0)
	return j
}

func crJudgeCold(ev *crEvidenceSet, broken []string) (*crJudgment, []string) {
	run := &ev.run
	t := run.Timing
	w, k := run.WarmEnd, run.Cold.SignalAt
	trafficEnd := k.Add(t.ColdTraffic)
	end := crColdEnd(run)
	if w.IsZero() {
		return &crJudgment{Phase: "cold", End: end}, []string{"the appended phase never began: the run ended before W"}
	}
	window := func(at time.Time) string { return crColdWindow(at, k, trafficEnd) }
	after := func(at time.Time) bool { return at.After(w) }
	c := crCensus(ev, crCensusSpec{phase: "cold", from: w, end: end, window: window, names: crColdWindowNames, required: []string{"10m-after-cold"},
		rowIn: after, holders: crDispatchNames, failUntil: run.T0.Add(t.InjectedFailures)})
	j := c.j
	var invalid []string
	switch {
	case !run.Completed || run.ObservationEnd.IsZero():
		invalid = append(invalid, fmt.Sprintf("the appended phase was truncated: observation stopped at %s, before O = K + %s + %s", crTimeText(run.Ended), t.ColdTraffic, t.Drain))
	case !k.IsZero() && (!run.ColdTrafficEnd.Equal(trafficEnd) || run.ObservationEnd.Before(trafficEnd.Add(t.Drain)) || run.RealElapsedSeconds < trafficEnd.Add(t.Drain).Sub(run.T0).Seconds()):
		invalid = append(invalid, "appended traffic or the cold drain was truncated")
	}
	if run.Completed && !run.ObservationEnd.IsZero() && len(run.ColdObservers) == 0 {
		invalid = append(invalid, "no cold catch-up was recorded at O")
	}
	observers := crObserversAt(run, end, run.ColdObservers)
	for _, o := range observers {
		invalid = append(invalid, o.problems(end)...)
	}
	invalid = append(invalid, crUnexpectedExits(run.Processes, func(at time.Time) bool { return at.After(w) && !at.After(end) })...)
	invalid = append(invalid, c.invalid...)
	survivor := crSurvivor(run)
	cold := run.Cold
	switch {
	case k.IsZero() || cold.Signal != "SIGKILL" || cold.PID == 0 || cold.Name == "":
		invalid = append(invalid, "missing cold signal or its process identity")
	case cold.Name != survivor.Name || cold.PID != survivor.PID:
		invalid = append(invalid, fmt.Sprintf("the cold signal went to %s pid %d, not the surviving original process %s pid %d", cold.Name, cold.PID, survivor.Name, survivor.PID))
	}
	if !k.IsZero() && !run.Retained.IsZero() && (!cold.Scheduled.Equal(run.Retained.Add(t.ColdSignal)) || k.Before(cold.Scheduled)) {
		invalid = append(invalid, fmt.Sprintf("the cold signal at %s was not scheduled at F + %s (%s) or came before it", crTimeText(k), t.ColdSignal, crTimeText(run.Retained.Add(t.ColdSignal))))
	}
	switch {
	case k.IsZero():
	case cold.ExitedAt.IsZero():
		invalid = append(invalid, "the cold exit was not confirmed")
	case cold.ExitedAt.Sub(k) > crExitBound || !cold.ExitWithinBound:
		invalid = append(invalid, fmt.Sprintf("the cold exit was confirmed %s after its signal, past %s: a missed harness bound", cold.ExitedAt.Sub(k), crExitBound))
	}
	r := run.Replacement
	originals := map[int]string{}
	for _, p := range run.Processes {
		if p.Name == crDispatchA || p.Name == crDispatchB {
			originals[p.PID] = p.Name
		}
	}
	switch {
	case r.Name == "" || r.PID == 0 || r.Started.IsZero():
		invalid = append(invalid, "missing replacement process identity or start")
	case r.Name == crDispatchA || r.Name == crDispatchB || originals[r.PID] != "":
		invalid = append(invalid, fmt.Sprintf("the replacement %s pid %d reuses an original process identity", r.Name, r.PID))
	case r.Name != crDispatchC || !slices.ContainsFunc(run.Processes, func(p crProcessRecord) bool {
		return p.Name == r.Name && p.PID == r.PID && p.Started.Equal(r.Started) && p.Binary == run.Options.Binaries.Dispatch
	}):
		invalid = append(invalid, fmt.Sprintf("the replacement %s pid %d is not the harness-started %s of the tested Dispatch binary in processes", r.Name, r.PID, crDispatchC))
	case r.Started.Before(cold.ExitedAt):
		invalid = append(invalid, "the replacement started before the cold exit was confirmed")
	case r.Started.Sub(cold.ExitedAt) > crStartBound || !r.StartedWithinBound:
		invalid = append(invalid, fmt.Sprintf("the replacement started %s after the cold exit, past %s: a missed harness bound", r.Started.Sub(cold.ExitedAt), crStartBound))
	}
	if !r.Started.IsZero() && (!run.NoDispatch.From.Equal(cold.ExitedAt) || !run.NoDispatch.Until.Equal(r.Started)) {
		invalid = append(invalid, "the interval with no Dispatch process is not recorded from the cold exit to the replacement's start")
	}
	if r.Name == crDispatchC {
		invalid = append(invalid, crListenerAndLoops(ev, false, crDispatchC)...)
	}
	invalid = append(invalid, crColdPreparationProblems(ev, w, k)...)
	for _, a := range ev.coldArrivals {
		if a.Scheduled.Before(k) || !a.Scheduled.Before(trafficEnd) || !crInRange(a.Number, run.Identities.Cold) {
			invalid = append(invalid, fmt.Sprintf("appended arrival %d scheduled at %s is outside the appended schedule [K, K + %s) or its identity range %v", a.Number, crTimeText(a.Scheduled), t.ColdTraffic, run.Identities.Cold))
			break
		}
	}
	crColdDistinctHeads(ev, c.windows, after, window)
	coldSHA := map[string]bool{}
	for _, a := range ev.coldArrivals {
		coldSHA[a.SHA] = true
	}
	heads := map[string]struct{}{}
	for _, e := range ev.kv {
		if e.Op == "put" && e.Kind == crKeyVerify && !k.IsZero() && !e.T.Before(k) && e.T.Before(trafficEnd) && coldSHA[crHeadSHAFromKey(e.Key)] {
			heads[crMeasuredHead(e.Key)] = struct{}{}
		}
	}
	j.ColdHeads = &crColdHeads{From: k, Before: trafficEnd, DistinctNewVerifyHeads: len(heads), Minimum: crColdMinimumDistinctVerify}
	j.Background = crColdSamples(c.passes, ev.kv, run, run.Mode == "baseline" || run.InheritsRetryState)
	if !run.Preflight {
		invalid = append(invalid, crRequiredWindows(j.Windows)...)
		invalid = append(invalid, crSampleProblems(j.Background)...)
		if j.ColdHeads.DistinctNewVerifyHeads < j.ColdHeads.Minimum {
			invalid = append(invalid, fmt.Sprintf("the appended half-hour had %d distinct new verify-request heads, below Verification v28's %d; warm and preparation heads do not count", j.ColdHeads.DistinctNewVerifyHeads, j.ColdHeads.Minimum))
		}
	}
	kv, _ := crKVAt(observers)
	faults := crFaults(ev.kv, kv.Gaps, kv.covered(), crMissedBounds(run), ev.calls, end)
	faults.broken = broken
	j.Entries = crEntries(j, c.episodes, w, faults, window)
	return j, invalid
}

func crColdEnd(run *crRunRecord) time.Time {
	if !run.Completed || run.ObservationEnd.IsZero() {
		return run.Ended
	}
	return run.ObservationEnd
}

func crColdPreparationProblems(ev *crEvidenceSet, w, k time.Time) []string {
	run := &ev.run
	var invalid []string
	want := run.Options.Inputs.PreparedHeads
	if !run.Preflight {
		want = crDefaultPreparedHeads
	}
	if len(ev.coldPrepared) != want {
		invalid = append(invalid, fmt.Sprintf("the appended preparation sent %d heads, not %d", len(ev.coldPrepared), want))
	}
	prepared := slices.SortedFunc(slices.Values(ev.coldPrepared), func(a, b crArrival) int { return a.Number - b.Number })
	warm := map[string]bool{}
	for _, h := range ev.history {
		if h.Event == "registered" && !h.T.After(w) {
			warm[h.SHA] = true
		}
	}
	shas := map[string]bool{}
	for i, a := range prepared {
		shas[a.SHA] = true
		want := run.ColdPreparationStart.Add(time.Duration(i) * run.Timing.ColdPreparationStep)
		switch {
		case crHeadKind(a.Kind) != crKindPrepared:
			invalid = append(invalid, fmt.Sprintf("appended preparation head %d is of kind %q, not %q", a.Number, a.Kind, crKindPrepared))
		case !crInRange(a.Number, run.Identities.ColdPreparation) || warm[a.SHA]:
			invalid = append(invalid, fmt.Sprintf("appended preparation head %d is not a new identity of the cold preparation range %v", a.Number, run.Identities.ColdPreparation))
		case run.Retained.IsZero() || a.Scheduled.Before(run.Retained):
			invalid = append(invalid, fmt.Sprintf("appended preparation head %d was scheduled at %s, before a retained warm census", a.Number, crTimeText(a.Scheduled)))
		case !a.Scheduled.Equal(want):
			invalid = append(invalid, fmt.Sprintf("appended preparation head %d was scheduled at %s, not at F + %d x %s", a.Number, crTimeText(a.Scheduled), i, run.Timing.ColdPreparationStep))
		case !k.IsZero() && !a.Scheduled.Before(k):
			invalid = append(invalid, fmt.Sprintf("appended preparation head %d was scheduled at %s, not before the cold signal", a.Number, crTimeText(a.Scheduled)))
		}
	}
	for _, d := range ev.deliveries {
		if shas[d.SHA] && d.Event != "check_run" && d.Event != "check_suite" {
			invalid = append(invalid, fmt.Sprintf("appended preparation head %s received a %s webhook; only its CI webhooks may be sent", d.SHA, d.Event))
		}
	}
	return invalid
}

func crColdDistinctHeads(ev *crEvidenceSet, windows map[string]*crWindowSummary, in func(time.Time) bool, window func(time.Time) string) {
	sets := map[string][2]map[string]struct{}{}
	for name := range windows {
		sets[name] = [2]map[string]struct{}{{}, {}}
	}
	for _, e := range ev.kv {
		if e.Op != "put" || e.Kind != crKeyVerify && e.Kind != crKeyRead || !in(e.T) {
			continue
		}
		kind := 0
		if e.Kind == crKeyRead {
			kind = 1
		}
		if set, ok := sets[window(e.T)]; ok {
			set[kind][crMeasuredHead(e.Key)] = struct{}{}
		}
	}
	for name, w := range windows {
		w.VerifyDistinctHeads, w.ReadDistinctHeads = len(sets[name][0]), len(sets[name][1])
	}
}

func crIdentityProblems(run *crRunRecord) []string {
	ids := run.Identities
	ranges := []struct {
		name string
		r    [2]int
	}{{"warm preparation", ids.WarmPreparation}, {"warm", ids.Warm}, {"cold preparation", ids.ColdPreparation}, {"cold", ids.Cold}}
	var problems []string
	for i, a := range ranges {
		if a.r[0] <= 0 || a.r[1] < a.r[0] {
			problems = append(problems, fmt.Sprintf("no %s identity range was recorded", a.name))
			continue
		}
		for _, b := range ranges[:i] {
			if b.r[0] > 0 && a.r[0] <= b.r[1] && b.r[0] <= a.r[1] {
				problems = append(problems, fmt.Sprintf("the %s identities %v overlap the %s identities %v", a.name, a.r, b.name, b.r))
			}
		}
	}
	return problems
}

func crFrozenWarm(dir string, run *crRunRecord) (*crJudgment, []string) {
	archive, err := os.ReadFile(filepath.Join(dir, crWarmArchive))
	if err != nil {
		return nil, []string{fmt.Sprintf("no retained warm census: %v", err)}
	}
	var problems []string
	sum := sha256Hex(archive)
	if digest, err := os.ReadFile(filepath.Join(dir, crWarmDigest)); err == nil && !strings.HasPrefix(string(digest), sum+" ") {
		problems = append(problems, fmt.Sprintf("%s does not name the archive's sha256 %s", crWarmDigest, sum))
	}
	if sum != run.WarmCensus.SHA256 {
		return nil, append(problems, fmt.Sprintf("%s has sha256 %s, not the recorded %q: the retained warm census is not the frozen one, so it decides nothing", crWarmArchive, sum, run.WarmCensus.SHA256))
	}
	files, err := crUnpackWarm(archive, crWarmDir+"/summary.json", crWarmDir+"/census.json", crWarmDir+"/reproduction.json")
	if err != nil {
		return nil, append(problems, "the retained warm census is no readable archive: "+err.Error())
	}
	var j crJudgment
	if err := json.Unmarshal(files[crWarmDir+"/summary.json"], &j); err != nil {
		return nil, append(problems, "the retained warm census has no readable summary.json: "+err.Error())
	}
	var census crCensusFile
	if err := json.Unmarshal(files[crWarmDir+"/census.json"], &census); err != nil {
		return nil, append(problems, "the retained warm census has no readable census.json: "+err.Error())
	}
	j.Entries, j.Verify, j.Reads, j.GiveUps = census.Entries, census.Verify, census.Read, census.GiveUps
	if raw, ok := files[crWarmDir+"/reproduction.json"]; ok {
		var r crReproduction
		if err := json.Unmarshal(raw, &r); err == nil {
			j.Reproduction = &r
		}
	}
	return &j, problems
}

func crInMemoryWarm(ev *crEvidenceSet, missing []string, loadErr error, run crRunRecord) *crJudgment {
	w := run.WarmEnd
	if w.IsZero() {
		w = run.Ended
		if planned := run.MeasuredEnd.Add(run.Timing.Drain); !run.MeasuredEnd.IsZero() && planned.Before(w) {
			w = planned
		}
	}
	why := ""
	switch {
	case loadErr != nil:
		why = loadErr.Error()
	case len(missing) > 0:
		why = "missing " + strings.Join(missing, ", ")
	case run.T0.IsZero():
		why = "no measured T0"
	}
	if why != "" {
		j := &crJudgment{Phase: "warm", End: w, Invalid: []string{"no retained warm census matching the recorded digest, and the warm phase cannot be judged from the evidence: " + why}}
		crDecide(j, run.Mode, false)
		return j
	}
	j := crJudgeWarm(ev.cut(crCutOf(w, crObserversAt(&run, w, run.WarmObservers)), crWarmView(run, w)))
	j.Invalid = append([]string{"no retained warm census matching the recorded digest: the warm phase is judged in memory from the evidence up to " + crTimeText(w) + ", and only its failures that stand are final"}, j.Invalid...)
	crDecide(j, run.Mode, false)
	return j
}

func crJudgeArm(dir string, run crRunRecord) (*crJudgment, error) {
	arm := slices.Clone(run.Errors)
	if want := crScenarioTiming(run.Options.Drain, run.Options.Inputs.InjectedFailureWindow, run.Preflight); run.Timing != want {
		arm = append(arm, fmt.Sprintf("the recorded chronology %+v is not the scenario's %+v", run.Timing, want))
	}
	if run.Options.Drain < crMinDrain {
		arm = append(arm, fmt.Sprintf("-drain is %s, under Verification v28's %s: the drain D after each phase's traffic is at least 31 minutes, so this record's phases end too early", run.Options.Drain, crMinDrain))
	}
	arm = append(arm, crIdentityProblems(&run)...)
	if !run.Preflight {
		arm = append(arm, run.Options.Inputs.departures()...)
	}
	warm, problems := crFrozenWarm(dir, &run)
	arm = append(arm, problems...)
	ev, missing, damaged := crLoadEvidence(dir, run, true, crDispatchNames)
	if run.Replacement.Started.IsZero() {
		missing = slices.DeleteFunc(missing, func(name string) bool { return name == "logs/"+crDispatchC+".log" })
	}
	end := crColdEnd(&run)
	cut := crCutOf(end, crObserversAt(&run, end, run.ColdObservers))
	var broken []string
	var damage []error
	for _, d := range damaged {
		if !d.pastCut(cut) {
			broken, damage = append(broken, d.name), append(damage, d.err)
		}
	}
	loadErr := errors.Join(damage...)
	if warm == nil {
		warm = crInMemoryWarm(ev, missing, loadErr, run)
	}
	if retain := run.WarmCensus.Retain; !retain.retained() || run.Retained.IsZero() {
		arm = append(arm, fmt.Sprintf("the warm census was not retained outside the pod: the retain command ended with exit %d %s at %s", retain.Exit, retain.Error, crTimeText(retain.Ended)))
	}
	var coldInvalid []string
	if loadErr != nil {
		coldInvalid = append(coldInvalid, "the appended evidence cannot be decoded after a damaged line within O's cut, so the cold phase is INVALID and judges only the requests whose own files are intact: "+loadErr.Error())
	}
	if len(missing) > 0 {
		coldInvalid = append(coldInvalid, "the appended evidence is missing ("+strings.Join(missing, ", ")+"), so the cold phase is INVALID and judges only the requests whose own files are intact")
	}
	cold, invalid := crJudgeCold(ev.cut(cut, run), slices.Concat(missing, broken))
	cold.Invalid = crSettle(cold, append(coldInvalid, invalid...))
	valid := len(arm) == 0 && len(warm.Invalid) == 0 && len(cold.Invalid) == 0
	crDecide(cold, run.Mode, valid)
	return crCombine(&run, warm, cold, arm, valid), nil
}

func crCombine(run *crRunRecord, warm, cold *crJudgment, arm []string, valid bool) *crJudgment {
	j := &crJudgment{Inputs: run.InputLines, Binaries: run.BinaryRecords, Resources: run.Resources, T0: run.T0, MeasuredEnd: run.MeasuredEnd, End: run.ObservationEnd,
		Kill: run.Kill, Unmodelled: map[string]int{}, WorkloadInterpretation: crStressInterpretation,
		GitHubLatencyMs: float64(run.Options.Inputs.GitHubLatency) / float64(time.Millisecond),
		Warm:            warm, Cold: cold, WarmEnd: run.WarmEnd, Retained: run.Retained, WarmCensusSHA256: run.WarmCensus.SHA256,
		ColdSignal: run.Cold, Replacement: run.Replacement, NoDispatch: run.NoDispatch, Invalid: arm,
		Chronology: warm.Chronology, Preparation: warm.Preparation, Hours: warm.Hours, ColdHeads: cold.ColdHeads}
	j.Windows = append(slices.Clone(warm.Windows), cold.Windows...)
	for _, p := range []*crJudgment{warm, cold} {
		j.VerifyEpisodes += p.VerifyEpisodes
		j.ReadRequests += p.ReadRequests
		j.VerifyFailures += p.VerifyFailures
		j.ReadFailures += p.ReadFailures
		j.VerifyUnansweredAtEnd += p.VerifyUnansweredAtEnd
		j.ReadsNotBeforeNext += p.ReadsNotBeforeNext
		j.ListenerGiveUps += p.ListenerGiveUps
		j.SettledHeadGiveUps += p.SettledHeadGiveUps
		j.StaleStamps += p.StaleStamps
		j.GitHubAnswers += p.GitHubAnswers
		j.GitHubNotModified += p.GitHubNotModified
		j.InjectedFaults += p.InjectedFaults
		j.LongestVerifyAnswerMs = math.Max(j.LongestVerifyAnswerMs, p.LongestVerifyAnswerMs)
		j.LongestReadAnswerMs = math.Max(j.LongestReadAnswerMs, p.LongestReadAnswerMs)
		j.VerifyPastBound.Total += p.VerifyPastBound.Total
		j.VerifyPastBound.Answered += p.VerifyPastBound.Answered
		j.VerifyPastBound.Superseded += p.VerifyPastBound.Superseded
		j.VerifyPastBound.GaveUp += p.VerifyPastBound.GaveUp
		j.VerifyPastBound.OpenAtEnd += p.VerifyPastBound.OpenAtEnd
		j.VerifyPastBound.LongestMs = math.Max(j.VerifyPastBound.LongestMs, p.VerifyPastBound.LongestMs)
		for route, n := range p.Unmodelled {
			j.Unmodelled[route] += n
		}
		if p.ReconcilePasses > 0 {
			if j.ReconcilePasses == 0 {
				j.ReconcileHeldMin = p.ReconcileHeldMin
			}
			j.ReconcileHeldMin, j.ReconcileHeldMax = min(j.ReconcileHeldMin, p.ReconcileHeldMin), max(j.ReconcileHeldMax, p.ReconcileHeldMax)
		}
		j.ReconcilePasses += p.ReconcilePasses
		j.ReconcileLines = append(j.ReconcileLines, p.ReconcileLines...)
		j.Background = append(j.Background, p.Background...)
		j.Verify = append(j.Verify, p.Verify...)
		j.Reads = append(j.Reads, p.Reads...)
		j.FinalFailures += p.FinalFailures
		j.StandingFailures += p.StandingFailures
		j.ExcludedRequests += p.ExcludedRequests
		j.QualifyingVerify += p.QualifyingVerify
		if j.Reproduction == nil {
			j.Reproduction = p.Reproduction
		}
	}
	j.ListenerLogs, j.DispatchLogs = cold.ListenerLogs, cold.DispatchLogs
	j.Reasons = slices.Clone(arm)
	for _, p := range []*crJudgment{warm, cold} {
		for _, reason := range p.Reasons {
			j.Reasons = append(j.Reasons, p.Phase+" phase "+p.Verdict+": "+reason)
		}
	}
	switch {
	case run.Preflight:
		j.Verdict = "PREFLIGHT_INVALID"
		if valid {
			j.Verdict = "PREFLIGHT_OK_NOT_A_PROOF"
		}
		j.Reasons = append(j.Reasons, "a preflight record proves the machinery only: it is never a pass or a negative control, and its exit is non-zero")
	case len(run.Options.Inputs.departures()) > 0:
		j.Verdict = "INVALID"
	case run.Mode == "baseline" && !valid:
		j.Verdict = "INVALID"
	case run.Mode == "baseline" && j.QualifyingVerify > 0:
		j.Verdict, j.OK = "BASELINE_REPRODUCED", true
	case run.Mode == "baseline":
		j.Verdict = "BASELINE_NOT_REPRODUCED"
		j.Reasons = append(j.Reasons, fmt.Sprintf("in neither phase did a judged verify request wait past %s of its write (longest answer %.3f ms): the base does not reproduce the defect, so the head run must not count; report non-reproduction before any production fix", crAnswerBound, j.LongestVerifyAnswerMs))
	case j.FinalFailures > 0:
		j.Verdict = "FIXED_FAIL"
	case !valid:
		j.Verdict = "INVALID"
	default:
		j.Verdict, j.OK = "FIXED_PASS", true
	}
	return j
}
