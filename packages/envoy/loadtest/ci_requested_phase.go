package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const crEntryGiveUp = "give_up"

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
	until        time.Time
	native       crRequestIdentity
}

type crRequestIdentity struct {
	kind, key      string
	stream         int64
	episode, first uint64
	request        uint64
	created        int64
	claim          string
}

func (id crRequestIdentity) valid() bool {
	return id.stream > 0 && id.key != "" && id.first > 0 && id.created != 0 && (id.kind != crEntryGiveUp || id.request > 0)
}

type crColdHeads struct {
	From                   time.Time `json:"from"`
	Before                 time.Time `json:"before"`
	DistinctNewVerifyHeads int       `json:"distinct_new_verify_request_heads"`
	Minimum                int       `json:"minimum_distinct_new_verify_request_heads"`
}

type crEvidenceSet struct {
	run              crRunRecord
	at               time.Time
	observers        []crBoundaryObserver
	caughtUp         bool
	boundary         *crEvidenceSet
	observerEvidence crObserverEvidence
	warmEnd          time.Time
	coldK            time.Time
	resolvedK        bool
	sources          []crSourceFault
	kv               []crKVEntry
	notes            []crNotification
	history          []crHeadEvent
	calls            []crGitHubRequest
	arrivals         []crArrival
	deliveries       []crWebhookLine
	prepared         []crArrival
	coldPrepared     []crArrival
	coldArrivals     []crArrival
	leases           []crLeaseSample
	records          []crRecordRow
	listener         []crLogLine
	dispatch         []crLogLine
}

func (ev *crEvidenceSet) until(t time.Time) time.Time {
	if ev.caughtUp {
		return t
	}
	return t.Add(-crCatchUpBound)
}

func (ev *crEvidenceSet) kvTail(end time.Time) time.Time {
	kv, _ := crKVAt(ev.observers)
	return kv.tailFrom(end)
}

func (ev *crEvidenceSet) observerProblems(at time.Time, phase, boundary string) []string {
	var out []string
	target := ev.boundary
	if target == nil && ev.caughtUp {
		target = ev
	}
	if target != nil {
		if len(target.observers) == 0 {
			out = append(out, "no "+phase+" catch-up was recorded at "+boundary)
		}
		for _, o := range target.observers {
			out = append(out, o.catchUpProblems(at)...)
		}
		for _, source := range target.sources {
			if (source.file == crFileKV || source.file == crFileNotifications) && !source.from.After(at) {
				out = append(out, source.describe())
			}
		}
	}
	observed := ev.observerEvidence
	if !observed.assembled {
		observed = crAssembleObservers(nil, nil, ev)
	}
	out = append(out, observed.problems(at)...)
	return out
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

func crSealedExit(run *crRunRecord, name string, pid int, confirmed time.Time) time.Time {
	if i := slices.IndexFunc(run.Processes, func(p crProcessRecord) bool { return p.Name == name && p.PID == pid && !p.Exited.IsZero() }); i >= 0 {
		return run.Processes[i].Exited
	}
	return confirmed
}

func crColdK(run *crRunRecord, ev *crEvidenceSet) time.Time {
	if ev != nil && ev.resolvedK {
		return ev.coldK
	}
	if !run.Cold.SignalAt.IsZero() || ev == nil {
		return run.Cold.SignalAt
	}
	return crArrivalK(run, ev)
}

func crArrivalK(run *crRunRecord, ev *crEvidenceSet) time.Time {
	if !ev.holds(crOfFiles(crFileColdArrivals)) {
		return time.Time{}
	}
	return crArrivalKWithin(run, ev.coldArrivals, func(time.Time) time.Time { return ev.at })
}

func crArrivalKWithin(run *crRunRecord, arrivals []crArrival, until func(time.Time) time.Time) time.Time {
	number := crColdArrivalBase
	in := run.Options.Inputs
	for _, cohort := range []struct {
		kind crHeadKind
		rate float64
	}{
		{crKindSettled, in.VerifyHeadsPerHour}, {crKindWithheld, in.ReadHeadsPerHour},
		{crKindEmpty, in.EmptyPushedPerHour}, {crKindFailing, in.FailingPushedPerHour},
	} {
		if cohort.rate <= 0 {
			continue
		}
		for _, a := range arrivals {
			if a.Number == number && a.Kind == string(cohort.kind) && !a.Scheduled.IsZero() &&
				!a.Finished.IsZero() && !a.Finished.After(until(a.Scheduled)) {
				return a.Scheduled
			}
		}
		number++
	}
	return time.Time{}
}

func crHourOneKill(run *crRunRecord) []string {
	k := run.Kill
	exited := crSealedExit(run, k.Name, k.PID, k.ExitedAt)
	var invalid []string
	if k.SignalAt.IsZero() || k.Sample.Holders != 1 || k.Sample.Holder != k.Name || k.Signal != "SIGKILL" || exited.IsZero() || k.SignalAt.Before(k.Scheduled) || k.SignalAt.Sub(k.Scheduled) > 65*time.Second || k.SignalAt.Sub(k.Sample.T) > time.Second {
		invalid = append(invalid, "missing/wrong ci-verify lease-holder kill evidence at hour one")
	}
	if !k.SignalAt.IsZero() && !exited.IsZero() && exited.Sub(k.SignalAt) > crExitBound {
		invalid = append(invalid, fmt.Sprintf("the hour-one exit was confirmed %s after its signal, past %s: a missed harness bound", exited.Sub(k.SignalAt), crExitBound))
	}
	if !slices.ContainsFunc(run.Processes, func(p crProcessRecord) bool { return p.Name == k.Name && p.PID == k.PID }) {
		invalid = append(invalid, "killed PID was not the harness-started Dispatch named by pg_locks/application_name")
	}
	return invalid
}

func crMissedBounds(ev *crEvidenceSet) []crInterval {
	run := &ev.run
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
	signal("hour-one", run.Kill.SignalAt, crSealedExit(run, run.Kill.Name, run.Kill.PID, run.Kill.ExitedAt))
	coldExit := crSealedExit(run, run.Cold.Name, run.Cold.PID, run.Cold.ExitedAt)
	if survivor := crSurvivor(run); run.Cold.Name == "" && !survivor.Unexpected {
		coldExit = survivor.Exited
	}
	signal("cold", crColdK(run, ev), coldExit)
	if !coldExit.IsZero() {
		started := run.Replacement.Started
		if i := slices.IndexFunc(run.Processes, func(p crProcessRecord) bool { return p.Name == crDispatchC }); started.IsZero() && i >= 0 {
			started = run.Processes[i].Started
		}
		switch {
		case started.IsZero():
			out = append(out, crInterval{From: coldExit.Add(crStartBound), Reason: "no replacement started after the cold exit"})
		case started.Sub(coldExit) > crStartBound:
			out = append(out, crInterval{From: coldExit.Add(crStartBound), Until: started, Reason: fmt.Sprintf("the replacement started %s after the cold exit, past %s", started.Sub(coldExit), crStartBound)})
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
	sources   []crSourceFault
}

func crFaults(kv []crKVEntry, gaps []crGap, tail time.Time, bounds []crInterval, calls []crGitHubRequest, end time.Time, sources []crSourceFault) crPhaseFaults {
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
	if !tail.IsZero() && !tail.After(end) {
		f.intervals = append(f.intervals, crInterval{From: tail, Reason: "the KV observer's record is not known whole from " + crTimeText(tail)})
	}
	for _, call := range calls {
		if call.Done.After(end) || call.SHA == "" || !call.Injected && (call.Status < 400 || call.Route == crRouteUnmodelled) {
			continue
		}
		if _, seen := f.errors[call.SHA]; !seen {
			f.errors[call.SHA] = fmt.Sprintf("GitHub %d on %s at %s", call.Status, call.Route, crTimeText(call.T))
		}
	}
	for _, s := range sources {
		if !s.from.After(end) {
			f.sources = append(f.sources, s)
		}
	}
	return f
}

func (f crPhaseFaults) exclusions(kind, head string, written time.Time) []string {
	var why []string
	if e, ok := f.errors[crHeadSHAFromKey(head)]; ok {
		why = append(why, "its head received a harness-made "+e)
	}
	for _, s := range f.sources {
		if (s.from.IsZero() || s.file == crFileCalls) && slices.Contains(s.kinds, kind) {
			why = append(why, s.describe())
		}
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
	for _, s := range f.sources {
		if !s.from.IsZero() && s.file != crFileCalls && slices.Contains(s.kinds, kind) && (crInterval{From: s.from}).meets(written, to) {
			why = append(why, s.describe())
		}
	}
	return why
}

func (f crPhaseFaults) problems() []string {
	var out []string
	for _, s := range f.sources {
		out = append(out, s.describe())
	}
	return out
}

func crEntries(j *crJudgment, episodes []*crVerifyEpisode, kv []crKVEntry, from time.Time, f crPhaseFaults, window func(time.Time) string, until time.Time) []crCensusEntry {
	var out []crCensusEntry
	if n := len(j.Verify) + len(j.Reads) + len(j.GiveUps); n > 0 {
		out = make([]crCensusEntry, 0, n)
	}
	for _, ep := range j.Verify {
		out = append(out, crCensusEntry{Kind: crKeyVerify, Key: ep.Key, Head: ep.Head, Episode: ep.Episode, Written: ep.Created, Window: window(ep.Created),
			Outcome: ep.Outcome, AnsweredAt: ep.AcceptedAt, AnswerMs: ep.AnswerMs, GaveUpAt: ep.GaveUpAt, PastBound: ep.PastBound,
			Fails: ep.Outcome != "settled", Excluded: f.exclusions(crKeyVerify, ep.Head, ep.Created)})
		if len(ep.Requests) > 0 {
			out[len(out)-1].native = crRequestIdentity{kind: crKeyVerify, key: ep.Key, stream: ep.Stream,
				episode: ep.Episode, first: ep.Requests[0].Rev, request: ep.Requests[len(ep.Requests)-1].Rev, created: ep.Created.UnixNano()}
		}
	}
	for _, r := range j.Reads {
		past := r.Delete.Rev == 0 && f.end.Sub(r.Created) >= crAnswerBound || r.Delete.Rev != 0 && !crWithinBound(r.Created, r.Delete.T)
		out = append(out, crCensusEntry{Kind: crKeyRead, Key: r.Key, Head: r.Head, Rev: r.Rev, Written: r.Created, Window: window(r.Created),
			Outcome: r.Outcome, AnsweredAt: r.Delete.T, AnswerMs: r.AnswerMs, PastBound: past,
			Fails: r.Outcome != "answered", Excluded: f.exclusions(crKeyRead, r.Head, r.Created),
			native: crRequestIdentity{kind: crKeyRead, key: r.Key, stream: r.Stream, first: r.Rev, created: r.Created.UnixNano()}})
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
		e := crCensusEntry{Kind: crEntryGiveUp, Key: "verify." + head, Head: head, Rev: request, Window: window(l.T), Outcome: "gave_up", GaveUpAt: l.T, Fails: true}
		if ep != nil {
			e.Episode, e.Written, e.PastBound = ep.Episode, ep.Created, l.T.Sub(ep.Created) >= crAnswerBound
			if len(ep.Requests) > 0 {
				e.native = crRequestIdentity{kind: crEntryGiveUp, key: ep.Key, stream: ep.Stream,
					episode: ep.Episode, first: ep.Requests[0].Rev, request: request, created: ep.Created.UnixNano()}
			}
		}
		e.Excluded = f.exclusions(e.Kind, head, e.Written)
		out = append(out, e)
	}
	for i := range out {
		out[i].until = until
	}
	crBindClaims(out, kv)
	return out
}

func crBindClaims(entries []crCensusEntry, kv []crKVEntry) {
	var pending map[uint64][]int
	for i := range entries {
		e := &entries[i]
		if e.Kind == crKeyRead || !e.native.valid() || !e.Fails || !e.PastBound || len(e.Excluded) != 0 {
			continue
		}
		if pending == nil {
			pending = map[uint64][]int{}
		}
		pending[e.native.request] = append(pending[e.native.request], i)
	}
	if len(pending) == 0 {
		return
	}
	for _, row := range kv {
		indices := pending[row.Rev]
		if len(indices) == 0 || row.Kind != crKeyVerify || row.Op != "put" {
			continue
		}
		var request struct {
			ClaimID string `json:"claim_id"`
		}
		valid := len(row.Value) == 0 || json.Unmarshal(row.Value, &request) == nil
		for _, i := range indices {
			e := &entries[i]
			if !valid {
				e.native = crRequestIdentity{}
				continue
			}
			e.native.claim = request.ClaimID
			if e.Kind == crKeyVerify && request.ClaimID != "" {
				e.native.request = 0
			}
		}
		delete(pending, row.Rev)
		if len(pending) == 0 {
			break
		}
	}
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
		if e.Kind == crEntryGiveUp || !e.GaveUpAt.IsZero() {
			giveUps = append(giveUps, what)
		} else {
			requests = append(requests, what)
		}
	}
	if len(requests) > 0 {
		invalid = append(invalid, fmt.Sprintf("%d requests are not judged, since a KV observer gap, a missed harness bound or a harness-made GitHub error falls in their ten minutes or on their head, or a source of their kind is not whole in the seal they are judged from; the first: %s", len(requests), requests[0]))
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
		e.Stands = head && e.Fails && judged && e.PastBound && !e.Written.IsZero() && !e.Written.Add(crAnswerBound).After(e.until)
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

func crColdSamples(passes []crReconcilePass, kv []crKVEntry, run *crRunRecord, k time.Time, required bool) []crBackgroundCase {
	survivor := crSurvivor(run).Name
	last := crBackgroundCase{Case: "survivor's last completed reconcile pass before the cold signal", Holder: survivor, Before: k, Required: required}
	for _, pass := range passes {
		if survivor != "" && !k.IsZero() && pass.Process == survivor && pass.T.Before(k) && (last.Pass == nil || pass.T.After(last.Pass.T)) {
			last.Pass = &pass
		}
	}
	if last.Pass != nil {
		last.VerifyRequests, last.ReadRequests = crPassRequests(*last.Pass, kv)
		last.Qualified = crLived(run.Processes, *last.Pass) && last.Pass.HeadsHeld > 0 && last.Pass.HeadsWaiting > 0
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
			what = fmt.Sprintf("its pass started at %s and logged at %s has heads_held=%d heads_waiting=%d, and needs both above 0 inside its process's recorded lifetime; no older pass substitutes", crTimeText(c.Pass.Started), crTimeText(c.Pass.T), c.Pass.HeadsHeld, c.Pass.HeadsWaiting)
		}
		invalid = append(invalid, fmt.Sprintf("retry-state sample missing: the %s (%s, from %s, before %s): %s", c.Case, c.Holder, crTimeText(c.From), crTimeText(c.Before), what))
	}
	return invalid
}

func crInRange(n int, r [2]int) bool { return r[0] > 0 && n >= r[0] && n <= r[1] }

func crJudgeWarmView(dir string) (*crJudgment, error) {
	files := map[string][]byte{}
	for _, name := range []string{"summary.json", "census.json", "reproduction.json"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil && name != "reproduction.json" {
			return nil, err
		}
		if err == nil {
			files[name] = raw
		}
	}
	return crWarmJudgmentOf(files)
}

func crWarmJudgmentOf(files map[string][]byte) (*crJudgment, error) {
	var j crJudgment
	if err := json.Unmarshal(files["summary.json"], &j); err != nil {
		return nil, fmt.Errorf("no readable summary.json: %w", err)
	}
	var census crCensusFile
	if err := json.Unmarshal(files["census.json"], &census); err != nil {
		return nil, fmt.Errorf("no readable census.json: %w", err)
	}
	j.Entries, j.Verify, j.Reads, j.GiveUps = census.Entries, census.Verify, census.Read, census.GiveUps
	if raw, ok := files["reproduction.json"]; ok {
		var r crReproduction
		if err := json.Unmarshal(raw, &r); err == nil {
			j.Reproduction = &r
		}
	}
	return &j, nil
}

func crJudgeWarm(ev *crEvidenceSet) (*crJudgment, []string) {
	run := &ev.run
	t := run.Timing
	w := run.ObservationEnd
	end := w
	window := func(at time.Time) string { return crWindow(at, run.T0, run.Kill.SignalAt, run.MeasuredEnd) }
	c := crCensus(ev, crCensusSpec{phase: "warm", end: end, window: window, names: crWindowNames, required: crWarmRequiredWindows,
		holders: crDispatchNames, failUntil: run.T0.Add(t.InjectedFailures)})
	j := c.j
	invalid := crFaultTexts(run.Errors)
	if !run.Completed {
		invalid = append(invalid, fmt.Sprintf("the warm phase was truncated: its observation ended at %s, before W", crTimeText(w)))
	}
	if run.KVIdentity == 0 {
		invalid = append(invalid, "missing CI bucket stream identity")
	}
	if len(run.Resources) == 0 {
		invalid = append(invalid, "missing resource evidence")
	}
	invalid = append(invalid, ev.observerProblems(w, "warm", "W")...)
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
	observed := crAssembleObservers(nil, nil, ev)
	faults := crFaults(observed.kv, observed.gaps, ev.kvTail(end), crMissedBounds(ev), ev.calls, end, ev.sources)
	invalid = append(invalid, faults.problems()...)
	j.Entries = crEntries(j, c.episodes, ev.kv, time.Time{}, faults, window, ev.until(w))
	return j, invalid
}

func crJudgeCold(ev *crEvidenceSet) (*crJudgment, []string) {
	run := &ev.run
	t := run.Timing
	w, k := run.WarmEnd, crColdK(run, ev)
	if !ev.warmEnd.IsZero() {
		w = ev.warmEnd
	}
	trafficEnd := k.Add(t.ColdTraffic)
	end := ev.at
	if w.IsZero() || !ev.at.After(w) {
		return &crJudgment{Phase: "cold", End: end}, append([]string{"the appended phase never began: no seal holds evidence after W"}, crFaults(nil, nil, time.Time{}, nil, nil, end, ev.sources).problems()...)
	}
	window := func(at time.Time) string { return crColdWindow(at, k, trafficEnd) }
	after := func(at time.Time) bool { return at.After(w) }
	c := crCensus(ev, crCensusSpec{phase: "cold", from: w, end: end, window: window, names: crColdWindowNames, required: []string{"10m-after-cold"},
		rowIn: after, holders: crDispatchNames, failUntil: run.T0.Add(t.InjectedFailures)})
	j := c.j
	var invalid []string
	switch {
	case !run.Completed:
		invalid = append(invalid, fmt.Sprintf("the appended phase was truncated: its seal is at %s, before O = K + %s + %s", crTimeText(end), t.ColdTraffic, t.Drain))
	case !k.IsZero() && (!run.ColdTrafficEnd.Equal(trafficEnd) || run.ObservationEnd.Before(trafficEnd.Add(t.Drain)) || run.RealElapsedSeconds < trafficEnd.Add(t.Drain).Sub(run.T0).Seconds()):
		invalid = append(invalid, "appended traffic or the cold drain was truncated")
	}
	invalid = append(invalid, ev.observerProblems(end, "cold", "O")...)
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
	exited := crSealedExit(run, cold.Name, cold.PID, cold.ExitedAt)
	switch {
	case k.IsZero():
	case exited.IsZero():
		invalid = append(invalid, "the cold exit was not confirmed")
	case exited.Sub(k) > crExitBound:
		invalid = append(invalid, fmt.Sprintf("the cold exit was confirmed %s after its signal, past %s: a missed harness bound", exited.Sub(k), crExitBound))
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
	case r.Started.Before(exited):
		invalid = append(invalid, "the replacement started before the cold exit was confirmed")
	case r.Started.Sub(exited) > crStartBound || !r.StartedWithinBound:
		invalid = append(invalid, fmt.Sprintf("the replacement started %s after the cold exit, past %s: a missed harness bound", r.Started.Sub(exited), crStartBound))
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
	j.Background = crColdSamples(c.passes, ev.kv, run, k, run.Mode == "baseline" || run.InheritsRetryState)
	if !run.Preflight {
		invalid = append(invalid, crRequiredWindows(j.Windows)...)
		invalid = append(invalid, crSampleProblems(j.Background)...)
		if j.ColdHeads.DistinctNewVerifyHeads < j.ColdHeads.Minimum {
			invalid = append(invalid, fmt.Sprintf("the appended half-hour had %d distinct new verify-request heads, below Verification v28's %d; warm and preparation heads do not count", j.ColdHeads.DistinctNewVerifyHeads, j.ColdHeads.Minimum))
		}
	}
	observed := crAssembleObservers(nil, nil, ev)
	faults := crFaults(observed.kv, observed.gaps, ev.kvTail(end), crMissedBounds(ev), ev.calls, end, ev.sources)
	invalid = append(invalid, faults.problems()...)
	j.Entries = crEntries(j, c.episodes, ev.kv, w, faults, window, ev.until(end))
	return j, invalid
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
	sent, answered, completed := map[string]time.Time{}, map[string]time.Time{}, map[string]time.Time{}
	for _, d := range ev.deliveries {
		if shas[d.SHA] && d.Event != "check_run" && d.Event != "check_suite" {
			invalid = append(invalid, fmt.Sprintf("appended preparation head %s received a %s webhook; only its CI webhooks may be sent", d.SHA, d.Event))
		}
		if shas[d.SHA] && (sent[d.SHA].IsZero() || d.T.Before(sent[d.SHA])) {
			sent[d.SHA] = d.T
		}
		if shas[d.SHA] && d.Done.After(answered[d.SHA]) {
			answered[d.SHA] = d.Done
		}
	}
	for _, h := range ev.history {
		if shas[h.SHA] && h.Event == "completed" {
			completed[h.SHA] = h.T
		}
	}
	after, late := run.Options.Inputs.WithheldCompleteAfter, run.Options.MaxArrivalLateness
	for _, a := range prepared {
		first := sent[a.SHA]
		switch {
		case first.IsZero() && ev.at.After(a.Scheduled.Add(late)):
			invalid = append(invalid, fmt.Sprintf("appended preparation head %d sent no webhook by %s, though it was scheduled at %s, within -max-arrival-lateness %s", a.Number, crTimeText(ev.at), crTimeText(a.Scheduled), late))
		case !first.IsZero() && (first.Before(a.Scheduled) || first.Sub(a.Scheduled) > late || !k.IsZero() && !first.Before(k)):
			invalid = append(invalid, fmt.Sprintf("appended preparation head %d sent its first webhook at %s, not within -max-arrival-lateness %s of its schedule at %s and before the cold signal at %s", a.Number, crTimeText(first), late, crTimeText(a.Scheduled), crTimeText(k)))
		}
		last := answered[a.SHA]
		if last.IsZero() {
			continue
		}
		due := last.Add(after)
		done, ok := completed[a.SHA]
		switch {
		case !ok && ev.at.After(due.Add(late)):
			invalid = append(invalid, fmt.Sprintf("GitHub had not finished appended preparation head %d's run by %s, though its last webhook was answered at %s: it finishes %s after that answer, within -max-arrival-lateness %s", a.Number, crTimeText(ev.at), crTimeText(last), after, late))
		case ok && (done.Before(due) || done.Sub(due) > late):
			invalid = append(invalid, fmt.Sprintf("GitHub finished appended preparation head %d's run %s after its last webhook was answered at %s, not %s after it within -max-arrival-lateness %s", a.Number, done.Sub(last), crTimeText(last), after, late))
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

func crFrozenWarm(dir, digest string, w *crSeal) (*crJudgment, *crRunRecord, []string) {
	archive, err := os.ReadFile(filepath.Join(dir, crWarmArchive))
	if err != nil {
		return nil, nil, []string{fmt.Sprintf("no retained warm census: %v", err)}
	}
	var problems []string
	sum := sha256Hex(archive)
	if written, err := os.ReadFile(filepath.Join(dir, crWarmDigest)); err == nil && !strings.HasPrefix(string(written), sum+" ") {
		problems = append(problems, fmt.Sprintf("%s does not name the archive's sha256 %s", crWarmDigest, sum))
	}
	if sum != digest {
		return nil, nil, append(problems, fmt.Sprintf("%s has sha256 %s, not the %q the seal written before its copy holds: the retained warm census is not the frozen one, so it decides nothing", crWarmArchive, sum, digest))
	}
	unpacked, members, err := crUnpackWarm(archive, crWarmDir+"/run.json", crWarmDir+"/summary.json", crWarmDir+"/census.json", crWarmDir+"/reproduction.json")
	if err != nil {
		return nil, nil, append(problems, "the retained warm census is no readable archive: "+err.Error())
	}
	for _, src := range crSources {
		if src.cold || w == nil {
			continue
		}
		sealed := w.source(src.file)
		if got := members[crWarmDir+"/"+src.file]; got.size != sealed.Bytes || got.sha256 != sealed.SHA256 {
			return nil, nil, append(problems, fmt.Sprintf("the retained warm census holds %d bytes of %s with sha256 %s, not the prefix of %d bytes with sha256 %s that %s holds, so it decides nothing", got.size, src.file, got.sha256, sealed.Bytes, sealed.SHA256, w.describe()))
		}
	}
	files := map[string][]byte{}
	for name, raw := range unpacked {
		files[strings.TrimPrefix(name, crWarmDir+"/")] = raw
	}
	j, err := crWarmJudgmentOf(files)
	if err != nil {
		return nil, nil, append(problems, "the retained warm census has "+err.Error())
	}
	var run crRunRecord
	if err := json.Unmarshal(files["run.json"], &run); err != nil {
		return j, nil, problems
	}
	return j, &run, problems
}

type crSealKey struct {
	number int
	at     int64
}

type crSealReader struct {
	dir     string
	seals   []crSeal
	read    map[crSealKey]*crEvidenceSet
	end     time.Time
	warmEnd time.Time
	coldK   time.Time
}

func newCrSealReader(dir string, seals []crSeal) *crSealReader {
	return &crSealReader{dir: dir, seals: seals, read: map[crSealKey]*crEvidenceSet{}}
}

func (r *crSealReader) phase(end time.Time) *crSealReader {
	if end.IsZero() || r.end.Equal(end) {
		return r
	}
	phase := newCrSealReader(r.dir, crSealsAt(r.seals, end))
	phase.end, phase.warmEnd, phase.coldK = end, r.warmEnd, r.coldK
	return phase
}

func crKeyOf(s *crSeal) crSealKey { return crSealKey{number: s.Number, at: s.At.UnixNano()} }

func (r *crSealReader) evidence(s *crSeal) *crEvidenceSet {
	if ev := r.read[crKeyOf(s)]; ev != nil {
		return ev
	}
	ev := crReadSealed(r.dir, s, r.seals, nil)
	r.read[crKeyOf(s)] = ev
	return ev
}

func (r *crSealReader) at(s *crSeal, end time.Time) *crEvidenceSet {
	phase := r.phase(end)
	cut := *s
	cut.phase = end
	if !cut.cutFrom.IsZero() {
		cut.At, cut.cutFrom = cut.cutFrom, time.Time{}
	}
	if !end.IsZero() && cut.At.After(end) {
		cut.At, cut.cutFrom = end, cut.At
	}
	return phase.evidence(&cut)
}

func crWitnessRows[T any](r *crSealReader, s *crSeal, end time.Time, file string, keep func(crCut, T) bool) ([]T, bool) {
	at := s.At
	if !end.IsZero() && at.After(end) {
		at = end
	}
	var rows []T
	cut := crCut{At: at}
	problem := crReadSealedSource(filepath.Join(r.dir, file), s.source(file),
		crKeepInto(&rows, func(row T) bool { return keep(cut, row) }), nil)
	return rows, problem == ""
}

func (r *crSealReader) actualK(seals []crSeal, end time.Time) time.Time {
	var inputs *crRunRecord
	for i := len(seals) - 1; i >= 0; i-- {
		rows, ok := crWitnessRows(r, &seals[i], end, crFileRecord, crRecordKept)
		if !ok {
			continue
		}
		run, _ := crFoldRecord(rows, nil)
		if inputs == nil {
			inputs = &run
		}
		if k := run.Cold.SignalAt; !k.IsZero() && (end.IsZero() || !k.After(end)) {
			return k
		}
	}
	if inputs != nil {
		actualEnd := end
		if actualEnd.IsZero() {
			actualEnd, _ = r.phaseEnd(seals, true, time.Time{}, inputs.Timing.Drain)
		}
		until := func(k time.Time) time.Time {
			if !actualEnd.IsZero() {
				return actualEnd
			}
			cut, _ := r.phaseEnd(seals, true, k.Add(inputs.Timing.ColdTraffic), inputs.Timing.Drain)
			return cut
		}
		for i := len(seals) - 1; i >= 0; i-- {
			rows, ok := crWitnessRows(r, &seals[i], time.Time{}, crFileColdArrivals, func(crCut, crArrival) bool { return true })
			if !ok {
				continue
			}
			if k := crArrivalKWithin(inputs, rows, until); !k.IsZero() {
				return k
			}
		}
	}
	return time.Time{}
}

func (f crSourceFault) mismatch() bool { return f.from.IsZero() }

func crOfFiles(files ...string) func(crSourceFault) bool {
	return func(f crSourceFault) bool { return slices.Contains(files, f.file) }
}

func crOfKind(kind string) func(crSourceFault) bool {
	return func(f crSourceFault) bool { return slices.Contains(f.kinds, kind) }
}

func (ev *crEvidenceSet) holds(of func(crSourceFault) bool) bool {
	return !slices.ContainsFunc(ev.sources, func(f crSourceFault) bool { return f.mismatch() && of(f) })
}

func (r *crSealReader) latest(seals []crSeal, of func(crSourceFault) bool) *crEvidenceSet {
	for i := len(seals) - 1; i >= 0; i-- {
		if ev := r.evidence(&seals[i]); ev.holds(of) {
			return ev
		}
	}
	return nil
}

type crObserverEvidence struct {
	kv         []crKVEntry
	gaps       []crGap
	gapSource  *crEvidenceSet
	noteSource *crEvidenceSet
	assembled  bool
}

func crAssembleObservers(r *crSealReader, eligible []crSeal, capture *crEvidenceSet) crObserverEvidence {
	observed := crObserverEvidence{assembled: true}
	if r != nil {
		observed.gapSource = r.latest(eligible, crOfFiles(crFileKV, crFileRecord))
		observed.noteSource = r.latest(eligible, crOfFiles(crFileRecord))
	} else {
		observed.gapSource, observed.noteSource = capture, capture
	}
	if source := observed.gapSource; source != nil {
		kv, _ := crKVAt(source.observers)
		observed.kv, observed.gaps = source.kv, kv.Gaps
	}
	return observed
}

func (observed crObserverEvidence) problems(at time.Time) []string {
	var out []string
	if source := observed.gapSource; source != nil {
		for _, observer := range source.observers {
			if source != observed.noteSource {
				observer.Errors = nil
			}
			out = append(out, observer.gapProblems(at)...)
		}
	}
	if source := observed.noteSource; source != nil && source != observed.gapSource {
		for _, observer := range source.observers {
			observer.Gaps = nil
			out = append(out, observer.gapProblems(at)...)
		}
	}
	return out
}

func (r *crSealReader) run(seals []crSeal) (crRunRecord, bool) {
	if ev := r.latest(seals, crOfFiles(crFileRecord)); ev != nil {
		return ev.run, true
	}
	return crRunRecord{}, false
}

func crJudgePhase(r *crSealReader, seals []crSeal, end time.Time, sealed *crSeal, judge func(*crEvidenceSet) (*crJudgment, []string)) (*crJudgment, []string, []crSeal) {
	if len(seals) == 0 {
		return nil, nil, nil
	}
	if end.IsZero() {
		end = seals[len(seals)-1].At
		if sealed != nil {
			end = sealed.At
		}
	}
	r = r.phase(end)
	held := r.seals
	last := &held[len(held)-1]
	ev := r.evidence(last)
	captures := map[int]*crEvidenceSet{len(held) - 1: ev}
	captureAt := func(i int) *crEvidenceSet {
		if known := captures[i]; known != nil {
			return known
		}
		known := crReadSealed(r.dir, &held[i], held[:i+1], nil)
		captures[i] = known
		return known
	}
	var boundary *crEvidenceSet
	if sealed != nil && sealed.At.Equal(end) {
		if i := slices.IndexFunc(held, func(s crSeal) bool { return crKeyOf(&s) == crKeyOf(sealed) }); i >= 0 {
			boundary = captureAt(i)
		}
	}
	judgeAt := func(ev *crEvidenceSet, eligible []crSeal) (*crJudgment, []string) {
		view := *ev
		view.warmEnd, view.coldK, view.resolvedK = r.warmEnd, r.coldK, true
		view.boundary = boundary
		observed := crAssembleObservers(r, eligible, nil)
		view.observerEvidence = observed
		return judge(&view)
	}
	j, invalid := judgeAt(ev, held)
	if last.Boundaries == nil {
		invalid = append(invalid, "the selected seal has no explicit boundary-attempt witness: legacy absence is unknown and cannot qualify a pass or negative control")
	}
	judged := map[crSealKey]*crJudgment{}
	selected := map[string]int{}
	for _, kind := range crEveryKind {
		selected[kind] = len(held) - 1
		if ev.holds(crOfKind(kind)) {
			continue
		}
		i := len(held) - 2
		for i >= 0 && !r.evidence(&held[i]).holds(crOfKind(kind)) {
			i--
		}
		if i < 0 {
			continue
		}
		earlier := judged[crKeyOf(&held[i])]
		if earlier == nil {
			earlier, _ = judgeAt(r.evidence(&held[i]), held[i:i+1])
			judged[crKeyOf(&held[i])] = earlier
		}
		k := time.Time{}
		if j.Phase == "cold" {
			k = r.coldK
		}
		later := r.exclusions(held[i+1:], last.At, k)
		for n := range earlier.Entries {
			e := &earlier.Entries[n]
			if e.Kind != kind {
				continue
			}
			for _, f := range later {
				for _, why := range f.exclusions(e.Kind, e.Head, e.Written) {
					if !slices.Contains(e.Excluded, why) {
						e.Excluded = append(e.Excluded, why)
					}
				}
			}
		}
		crTakeKind(j, earlier, kind)
		selected[kind] = i
		invalid = append(invalid, fmt.Sprintf("the %s requests are judged from %s, the latest seal whose sources of their kind match", kind, held[i].describe()))
	}
	crCarryHorizons(j, held, selected, captureAt, func(ev *crEvidenceSet) *crJudgment {
		view := *ev
		view.warmEnd, view.coldK, view.resolvedK, view.boundary = r.warmEnd, r.coldK, true, nil
		earlier, _ := judge(&view)
		return earlier
	})
	return j, invalid, held
}

func crCarryHorizons(j *crJudgment, held []crSeal, selected map[string]int, captureAt func(int) *crEvidenceSet, judge func(*crEvidenceSet) *crJudgment) {
	var pending map[crRequestIdentity][]int
	before := 0
	for i := range j.Entries {
		e := &j.Entries[i]
		if !e.native.valid() || !e.Fails || !e.PastBound || len(e.Excluded) != 0 || e.Written.IsZero() ||
			!e.Written.Add(crAnswerBound).After(e.until) {
			continue
		}
		if pending == nil {
			pending = map[crRequestIdentity][]int{}
		}
		pending[e.native] = append(pending[e.native], i)
		before = max(before, selected[e.Kind])
	}
	for i := before - 1; i >= 0 && len(pending) > 0; i-- {
		until := held[i].At
		if !held[i].caughtUp() {
			until = until.Add(-crCatchUpBound)
		}
		needed := false
		for _, entries := range pending {
			e := &j.Entries[entries[0]]
			if i < selected[e.Kind] && !e.Written.Add(crAnswerBound).After(until) {
				needed = true
				break
			}
		}
		if !needed {
			continue
		}
		ev := captureAt(i)
		earlier := judge(ev)
		for _, proof := range earlier.Entries {
			entries := pending[proof.native]
			if len(entries) == 0 || i >= selected[proof.Kind] || !ev.holds(crOfKind(proof.Kind)) ||
				!proof.Fails || !proof.PastBound || len(proof.Excluded) != 0 || proof.Written.IsZero() ||
				proof.Written.Add(crAnswerBound).After(proof.until) {
				continue
			}
			for _, n := range entries {
				e := &j.Entries[n]
				if proof.until.After(e.until) {
					e.until = proof.until
				}
			}
			delete(pending, proof.native)
		}
	}
}

func crTakeKind(dst, src *crJudgment, kind string) {
	dst.Entries = slices.DeleteFunc(dst.Entries, func(e crCensusEntry) bool { return e.Kind == kind })
	for _, e := range src.Entries {
		if e.Kind == kind {
			dst.Entries = append(dst.Entries, e)
		}
	}
	if len(dst.Windows) == 0 {
		for _, w := range src.Windows {
			dst.Windows = append(dst.Windows, &crWindowSummary{Name: w.Name, Required: w.Required})
		}
	}
	if len(dst.Hours) == 0 {
		for _, h := range src.Hours {
			dst.Hours = append(dst.Hours, crHourSummary{Hour: h.Hour})
		}
	}
	windows := map[string]crWindowSummary{}
	for _, w := range src.Windows {
		windows[w.Name] = *w
	}
	hours := map[int]crHourSummary{}
	for _, h := range src.Hours {
		hours[h.Hour] = h
	}
	for _, w := range dst.Windows {
		switch kind {
		case crKeyVerify:
			w.crWindowVerify = windows[w.Name].crWindowVerify
		case crKeyRead:
			w.crWindowRead = windows[w.Name].crWindowRead
		}
	}
	for i := range dst.Hours {
		h := &dst.Hours[i]
		switch kind {
		case crKeyVerify:
			h.crHourVerify = hours[h.Hour].crHourVerify
		case crKeyRead:
			h.crHourRead = hours[h.Hour].crHourRead
		}
	}
	switch kind {
	case crKeyVerify:
		dst.crVerifyResults = src.crVerifyResults
	case crKeyRead:
		dst.crReadResults = src.crReadResults
	case crEntryGiveUp:
		dst.crGiveUpResults = src.crGiveUpResults
	}
}

func (r *crSealReader) exclusions(later []crSeal, end, k time.Time) []crPhaseFaults {
	var out []crPhaseFaults
	observed := crAssembleObservers(r, later, nil)
	if observed.gapSource != nil {
		out = append(out, crFaults(observed.kv, observed.gaps, time.Time{}, nil, nil, end, nil))
	}
	if source := observed.noteSource; source != nil {
		view := *source
		view.coldK, view.resolvedK = k, true
		out = append(out, crFaults(nil, nil, time.Time{}, crMissedBounds(&view), nil, end, nil))
	}
	if ev := r.latest(later, crOfFiles(crFileCalls)); ev != nil {
		sources := slices.DeleteFunc(slices.Clone(ev.sources), func(s crSourceFault) bool { return s.file != crFileCalls })
		out = append(out, crFaults(nil, nil, time.Time{}, nil, ev.calls, end, sources))
	}
	return out
}

func crSealsAt(seals []crSeal, end time.Time) []crSeal {
	held := slices.Clone(seals)
	for i := range held {
		s := &held[i]
		s.phase = end
		if !s.cutFrom.IsZero() {
			s.At, s.cutFrom = s.cutFrom, time.Time{}
		}
		if !end.IsZero() && s.At.After(end) {
			s.At, s.cutFrom = end, s.At
		}
	}
	return held
}

func crSealsUpTo(seals []crSeal, bound *crSeal) []crSeal {
	var held []crSeal
	for _, s := range seals {
		if s.Number > bound.Number {
			continue
		}
		if s.At.After(bound.At) {
			s.At, s.cutFrom = bound.At, s.At
		}
		held = append(held, s)
	}
	return held
}

func crJudgeWarmSeal(ev *crEvidenceSet) (*crJudgment, []string) {
	view := *ev
	view.run = crWarmView(ev.run, ev.at)
	return crJudgeWarm(&view)
}

func crWarmPhase(r *crSealReader, seals []crSeal, w time.Time, warm *crSeal, mode string) *crJudgment {
	j, invalid, held := crJudgePhase(r, seals, w, warm, crJudgeWarmSeal)
	if j == nil {
		j := &crJudgment{Phase: "warm", Invalid: []string{"no seal at or before W holds the warm phase"}}
		crDecide(j, mode, false)
		return j
	}
	j.Invalid = crSettle(j, append([]string{fmt.Sprintf("no retained warm census matches the digest a seal recorded before its copy and the W seal's bytes: the warm phase is judged from the seals up to %s over the run's files, and only its failures that stand are final", held[len(held)-1].describe())}, invalid...))
	crDecide(j, mode, false)
	return j
}

func (r *crSealReader) phaseEnd(seals []crSeal, cold bool, trafficEnd time.Time, drain time.Duration) (time.Time, []string) {
	implied := time.Time{}
	if !trafficEnd.IsZero() {
		implied = trafficEnd.Add(drain)
	}
	field := func(b crBoundaries) time.Time {
		if cold {
			return b.Cold
		}
		return b.Warm
	}
	var actual, earliest, notAttempted time.Time
	conflict := false
	witness := func(at, seen time.Time) {
		if at.IsZero() {
			return
		}
		if earliest.IsZero() || at.Before(earliest) {
			earliest = at
		}
		if actual.IsZero() {
			actual = at
		} else if !actual.Equal(at) {
			conflict = true
		}
		if at.After(seen) || !implied.IsZero() && at.Before(implied) {
			conflict = true
		}
	}
	extended := implied
	for _, s := range seals {
		if s.Boundaries != nil {
			at := field(*s.Boundaries)
			if s.Kind == crSealKindWarm && !cold || s.Kind == crSealKindCold && cold {
				if !at.Equal(s.At) {
					conflict = true
				}
			}
			if at.IsZero() && s.Kind != crSealKindFinal {
				if notAttempted.IsZero() || s.At.After(notAttempted) {
					notAttempted = s.At
				}
				if s.Kind == crSealKindTick && s.At.After(extended) && !implied.IsZero() {
					extended = s.At
				}
			} else if !at.IsZero() {
				witness(at, s.At)
			}
		}
		rows, ok := crWitnessRows(r, &s, time.Time{}, crFileRecord, crRecordKept)
		if !ok {
			continue
		}
		for _, row := range rows {
			if row.Record == nil {
				continue
			}
			stamp := row.Record.WarmEnd
			if cold {
				stamp = row.Record.ObservationEnd
			}
			witness(stamp, row.T)
		}
	}
	if !actual.IsZero() && !notAttempted.Before(actual) {
		conflict = true
	}
	if conflict {
		end := implied
		if end.IsZero() || !earliest.IsZero() && earliest.Before(end) {
			end = earliest
		}
		name := "W"
		if cold {
			name = "O"
		}
		return end, []string{"conflicting boundary-attempt witnesses for " + name + ": the phase cannot extend its implied cut or qualify a verdict"}
	}
	if !actual.IsZero() {
		return actual, nil
	}
	return extended, nil
}

func crBeforeBoundary(seals []crSeal, cold bool) time.Time {
	var horizon time.Time
	for _, s := range seals {
		if s.Kind == crSealKindFinal || s.Boundaries == nil {
			continue
		}
		at := s.Boundaries.Warm
		if cold {
			at = s.Boundaries.Cold
		}
		if at.IsZero() && s.At.After(horizon) {
			horizon = s.At
		}
	}
	return horizon
}

func (r *crSealReader) coldStartFaults(seals []crSeal, w time.Time) crPhaseFaults {
	if w.IsZero() {
		return crPhaseFaults{}
	}
	for i := len(seals) - 1; i >= 0; i-- {
		rows, ok := crWitnessRows(r, &seals[i], time.Time{}, crFileRecord, crRecordKept)
		if !ok {
			continue
		}
		var run crRunRecord
		for _, row := range rows {
			if row.Record != nil {
				run = *row.Record
			}
		}
		binary := run.Options.Binaries.Dispatch
		var a, b, c, aExit, bExit, cExit crProcessRecord
		bad := false
		for _, row := range rows {
			p := row.Process
			if p == nil || p.Name != crDispatchA && p.Name != crDispatchB && p.Name != crDispatchC {
				continue
			}
			if p.PID <= 0 || binary == "" || p.Binary != binary || p.Started.IsZero() {
				bad = true
				break
			}
			start, exit := &a, &aExit
			switch p.Name {
			case crDispatchB:
				start, exit = &b, &bExit
			case crDispatchC:
				start, exit = &c, &cExit
			}
			if p.Exited.IsZero() {
				if !row.T.Equal(p.Started) || start.PID != 0 && *start != *p {
					bad = true
					break
				}
				*start = *p
			} else {
				if !row.T.Equal(p.Exited) || !p.Exited.After(p.Started) || exit.PID != 0 && *exit != *p {
					bad = true
					break
				}
				*exit = *p
			}
		}
		if bad {
			return crPhaseFaults{}
		}
		if a.PID == 0 || b.PID == 0 || c.PID == 0 {
			continue
		}
		if !a.Started.Before(w) || !b.Started.Before(w) || !c.Started.After(w) ||
			a.PID == b.PID || a.PID == c.PID || b.PID == c.PID {
			return crPhaseFaults{}
		}
		for _, pair := range [3][2]crProcessRecord{{a, aExit}, {b, bExit}, {c, cExit}} {
			start, exit := pair[0], pair[1]
			if exit.PID != 0 && (exit.Name != start.Name || exit.PID != start.PID ||
				exit.Binary != start.Binary || !exit.Started.Equal(start.Started)) {
				bad = true
			}
		}
		for _, row := range rows {
			if p := row.Process; p != nil && p.Name != crDispatchA && p.Name != crDispatchB && p.Name != crDispatchC &&
				(p.PID == a.PID || p.PID == b.PID || p.PID == c.PID) {
				bad = true
			}
		}
		killed, killedExit, survivorExit := a, aExit, bExit
		if run.Kill.Name == crDispatchB {
			killed, killedExit, survivorExit = b, bExit, aExit
		}
		kill := run.Kill
		if bad || kill.Name != killed.Name || kill.PID != killed.PID || kill.Signal != "SIGKILL" ||
			kill.Sample.Holders != 1 || kill.Sample.Holder != kill.Name ||
			kill.SignalAt.IsZero() || kill.SignalAt.Before(killed.Started) || !kill.SignalAt.Before(w) ||
			killedExit.Exited.IsZero() || killedExit.Exited.Before(kill.SignalAt) || !killedExit.Exited.Before(w) {
			return crPhaseFaults{}
		}
		if survivorExit.Exited.IsZero() {
			continue
		}
		if survivorExit.Unexpected || !survivorExit.Exited.After(w) || c.Started.Before(survivorExit.Exited) {
			return crPhaseFaults{}
		}
		if delay := c.Started.Sub(survivorExit.Exited); delay > crStartBound {
			return crPhaseFaults{end: c.Started, intervals: []crInterval{{
				From: survivorExit.Exited.Add(crStartBound), Until: c.Started,
				Reason: fmt.Sprintf("the replacement started %s after the cold exit, past %s", delay, crStartBound),
			}}}
		}
		return crPhaseFaults{}
	}
	return crPhaseFaults{}
}

func crJudgeArm(dir string) *crJudgment {
	seals, arm := crReadSeals(dir)
	var warm, retain, o *crSeal
	for i := range seals {
		switch s := &seals[i]; s.Kind {
		case crSealKindWarm:
			warm = s
		case crSealKindRetain:
			retain = s
		case crSealKindCold:
			o = s
		}
	}
	r := newCrSealReader(dir, seals)
	var warmPhase *crJudgment
	var archived *crRunRecord
	var problems []string
	if warm != nil && retain != nil {
		warmPhase, archived, problems = crFrozenWarm(dir, retain.Archive, warm)
	}
	upTo := seals
	if o != nil {
		upTo = crSealsUpTo(seals, o)
	}
	run, recorded := r.run(upTo)
	w, warmProblems := r.phaseEnd(seals, false, run.MeasuredEnd, run.Timing.Drain)
	for _, s := range upTo {
		if s.Boundaries == nil {
			arm = append(arm, "a seal has no explicit boundary-attempt witness: legacy absence is unknown and cannot qualify a pass or negative control")
			break
		}
	}
	if warmPhase == nil {
		warmBound := warm
		if warm != nil && !w.IsZero() && !warm.At.Equal(w) {
			warmBound = nil
		}
		warmPhase = crWarmPhase(r, seals, w, warmBound, run.Mode)
		if len(warmProblems) > 0 {
			warmPhase.Invalid = append(warmPhase.Invalid, warmProblems...)
			crDecide(warmPhase, run.Mode, false)
		}
	} else {
		w = warmPhase.End
	}
	arm = append(arm, warmProblems...)
	if len(seals) > 0 && warm == nil {
		arm = append(arm, "no W seal: the warm phase was never sealed at W, so the arm is INVALID and only the failures that stand in its seals are final")
	}
	if len(seals) > 0 && o == nil {
		arm = append(arm, fmt.Sprintf("no O seal: the arm is judged from the seals up to %s, the newest, so it is INVALID and only the failures that stand in them are final", seals[len(seals)-1].describe()))
	}
	kLimit := time.Time{}
	if o != nil {
		kLimit = o.At
	}
	k := r.actualK(upTo, kLimit)
	coldTrafficEnd := run.ColdTrafficEnd
	if !k.IsZero() {
		coldTrafficEnd = k.Add(run.Timing.ColdTraffic)
	}
	end, coldProblems := r.phaseEnd(seals, true, coldTrafficEnd, run.Timing.Drain)
	r.warmEnd, r.coldK = w, r.actualK(upTo, end)
	if !r.coldK.Equal(k) {
		coldTrafficEnd = time.Time{}
		if !r.coldK.IsZero() {
			coldTrafficEnd = r.coldK.Add(run.Timing.ColdTraffic)
		}
		end, coldProblems = r.phaseEnd(seals, true, coldTrafficEnd, run.Timing.Drain)
	}
	coldBound := o
	if o != nil && !end.IsZero() && !o.At.Equal(end) {
		coldBound = nil
	}
	horizon := end
	if horizon.IsZero() {
		horizon = crBeforeBoundary(seals, true)
		coldProblems = append(coldProblems, "the observation end O is unknown: only positively before-O producer evidence may be judged, and no pass or negative control qualifies")
	}
	phase := r.phase(horizon)
	if !horizon.IsZero() {
		run, recorded = phase.run(phase.seals)
	}
	switch {
	case len(seals) == 0:
		arm = append(arm, "no seal: nothing of the run is recorded")
	case !recorded && archived != nil:
		run.Mode, run.Preflight, run.Options.Inputs = archived.Mode, archived.Preflight, archived.Options.Inputs
		arm = append(arm, "no seal holds a run record that matches it: the mode, preflight flag and inputs are those of the run record in the retained warm census")
	case !recorded:
		arm = append(arm, "no seal holds a run record that matches it")
	}
	arm = append(arm, crFaultTexts(run.Errors)...)
	if want := crScenarioTiming(run.Options.Drain, run.Options.Inputs.InjectedFailureWindow, run.Preflight); run.Timing != want {
		arm = append(arm, fmt.Sprintf("the recorded chronology %+v is not the scenario's %+v", run.Timing, want))
	}
	if run.Options.Drain < crMinDrain {
		arm = append(arm, fmt.Sprintf("-drain is %s, under Verification v28's %s: the drain D after each phase's traffic is at least 31 minutes, so this record's phases end too early", run.Options.Drain, crMinDrain))
	}
	arm = append(arm, crIdentityProblems(&run)...)
	if !run.Preflight {
		arm = append(arm, run.Options.Inputs.departures()...)
		if d := run.Options.latenessDeparture(); d != "" {
			arm = append(arm, d)
		}
	}
	arm = append(arm, problems...)
	if retained := run.WarmCensus.Retain; !retained.retained() || run.Retained.IsZero() {
		arm = append(arm, fmt.Sprintf("the warm census was not retained outside the pod: the retain command ended with exit %d %s at %s", retained.Exit, retained.Error, crTimeText(retained.Ended)))
	}
	coldPhase, invalid := &crJudgment{Phase: "cold"}, []string{"the appended phase never began: no seal holds evidence after W"}
	if !horizon.IsZero() {
		if j, inv, _ := crJudgePhase(phase, seals, horizon, coldBound, crJudgeCold); j != nil {
			coldPhase, invalid = j, inv
		}
	}
	if end.IsZero() {
		faults := r.coldStartFaults(seals, w)
		for i := range coldPhase.Entries {
			e := &coldPhase.Entries[i]
			for _, why := range faults.exclusions(e.Kind, e.Head, e.Written) {
				if !slices.Contains(e.Excluded, why) {
					e.Excluded = append(e.Excluded, why)
				}
			}
		}
	}
	invalid = append(invalid, coldProblems...)
	arm = append(arm, coldProblems...)
	coldPhase.Invalid = crSettle(coldPhase, invalid)
	valid := len(arm) == 0 && len(warmPhase.Invalid) == 0 && len(coldPhase.Invalid) == 0
	crDecide(coldPhase, run.Mode, valid)
	return crCombine(&run, warmPhase, coldPhase, arm, valid)
}

func crCombine(run *crRunRecord, warm, cold *crJudgment, arm []string, valid bool) *crJudgment {
	j := &crJudgment{Inputs: run.InputLines, Binaries: run.BinaryRecords, Resources: run.Resources, T0: run.T0, MeasuredEnd: run.MeasuredEnd, End: run.ObservationEnd,
		Kill: run.Kill, Unmodelled: map[string]int{}, WorkloadInterpretation: crStressInterpretation,
		GitHubLatencyMs: float64(run.Options.Inputs.GitHubLatency) / float64(time.Millisecond),
		Warm:            warm, Cold: cold, WarmEnd: run.WarmEnd, Retained: run.Retained, WarmCensusSHA256: run.WarmCensus.SHA256,
		ColdSignal: run.Cold, Replacement: run.Replacement, NoDispatch: run.NoDispatch, Invalid: arm,
		Chronology: warm.Chronology, Preparation: warm.Preparation, Hours: warm.Hours}
	j.ColdHeads = cold.ColdHeads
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
