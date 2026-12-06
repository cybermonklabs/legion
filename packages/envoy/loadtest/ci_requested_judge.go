package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Judgment uses stored revisions, not the order files happened to flush. A verify stamp answers
// only the CURRENT requested revision in the same stream and claim generation. An old V0 written
// after a replacement is evidence of a stale answer, never an accepted answer. A successful
// settlement must also have its listener publication log and actual notification.
type crRevision struct {
	Rev uint64    `json:"rev"`
	T   time.Time `json:"t"`
}

type crStamp struct {
	RecordRev       uint64    `json:"record_rev"`
	T               time.Time `json:"t"`
	VerifiedRev     uint64    `json:"verified_rev"`
	Stream          int64     `json:"verified_stream"`
	CurrentRequest  uint64    `json:"current_request"`
	ClaimGeneration uint64    `json:"claim_generation"`
	Accepted        bool      `json:"answers_current_request"`
}

type crVerifyEpisode struct {
	Key            string       `json:"key"`
	Head           string       `json:"head"`
	Episode        uint64       `json:"episode"`
	Stream         int64        `json:"stream"`
	Created        time.Time    `json:"created"`
	Requests       []crRevision `json:"requests"`
	Stamps         []crStamp    `json:"stamps"`
	Deletes        []crRevision `json:"deletes"`
	AcceptedAt     time.Time    `json:"accepted_at"`
	SettlementAt   time.Time    `json:"settlement_at"`
	NotificationAt time.Time    `json:"notification_at"`
	GaveUpAt       time.Time    `json:"gave_up_at"`
	Outcome        string       `json:"outcome"`
	AnswerMs       float64      `json:"answer_ms"`
}

type crReadEvidence struct {
	Key               string            `json:"key"`
	Head              string            `json:"head"`
	Rev               uint64            `json:"rev"`
	Stream            int64             `json:"stream"`
	Created           time.Time         `json:"created"`
	Delete            crRevision        `json:"delete"`
	DispatchReadLog   time.Time         `json:"dispatch_read_log"`
	RecordRev         uint64            `json:"record_rev_before_delete"`
	RecordAt          time.Time         `json:"record_at"`
	GitHubRequests    []crGitHubRequest `json:"github_requests"`
	ObservationsMatch bool              `json:"observations_match_before_delete"`
	Outcome           string            `json:"outcome"`
	AnswerMs          float64           `json:"answer_ms"`
}

type crLogLine struct {
	T       time.Time         `json:"t"`
	Process string            `json:"process"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields"`
}

func (l crLogLine) uint(key string) uint64 {
	n, _ := strconv.ParseUint(l.Fields[key], 10, 64)
	return n
}
func (l crLogLine) head() string {
	owner, repo := l.Fields["owner"], l.Fields["repo"]
	number := l.Fields["number"]
	if owner == "" {
		owner, repo, _ = strings.Cut(l.Fields["repository"], "/")
		number = l.Fields["pr"]
	}
	if owner == "" || repo == "" || number == "" || l.Fields["sha"] == "" {
		return ""
	}
	return owner + "." + repo + ".pr" + number + "." + l.Fields["sha"]
}

// crLogFields reads slog's text handler, including quoted values with spaces and escapes.
func crLogFields(line string) map[string]string {
	out := map[string]string{}
	for rest := strings.TrimSpace(line); rest != ""; {
		key, value, ok := strings.Cut(rest, "=")
		if !ok || strings.ContainsAny(key, " \t") {
			break
		}
		var raw string
		if strings.HasPrefix(value, `"`) {
			i := 1
			for i < len(value) {
				if value[i] == '\\' {
					i += 2
					continue
				}
				if value[i] == '"' {
					i++
					break
				}
				i++
			}
			if i > len(value) {
				break
			}
			raw = value[:i]
			decoded, err := strconv.Unquote(raw)
			if err != nil {
				break
			}
			out[key], rest = decoded, strings.TrimSpace(value[i:])
		} else {
			raw, rest, _ = strings.Cut(value, " ")
			out[key], rest = raw, strings.TrimSpace(rest)
		}
	}
	return out
}

func crReadLogs(path, process string) ([]crLogLine, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []crLogLine
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 64<<10), 16<<20)
	for s.Scan() {
		raw := s.Text()
		fields := map[string]string{}
		if strings.HasPrefix(raw, "{") {
			var obj map[string]any
			dec := json.NewDecoder(strings.NewReader(raw))
			dec.UseNumber()
			if err := dec.Decode(&obj); err != nil {
				return nil, fmt.Errorf("%s: malformed JSON log: %w", path, err)
			}
			for k, value := range obj {
				fields[k] = fmt.Sprint(value)
			}
		} else if strings.HasPrefix(raw, "time=") {
			fields = crLogFields(raw)
		} else {
			continue
		}
		message := fields["msg"]
		if message == "" {
			message = fields["message"]
		}
		if !strings.HasPrefix(message, "checks ") && !strings.HasPrefix(message, "ci verify ") && message != "ci reconcile pass" && fields["lease"] != "ci-verify" && !strings.Contains(message, "ENVOY_CI_VERIFY=on") && !strings.Contains(message, "reconciling the CI records") {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, fields["time"])
		if err != nil {
			return nil, fmt.Errorf("%s: relevant log has no parseable time: %w", path, err)
		}
		out = append(out, crLogLine{T: t.UTC(), Process: process, Message: message, Fields: fields})
	}
	return out, s.Err()
}

func crReadJSONL[T any](path string) ([]T, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []T
	dec := json.NewDecoder(bufio.NewReaderSize(f, 64<<10))
	for {
		var row T
		err := dec.Decode(&row)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%s: truncated or malformed evidence after %d values: %w", path, len(out), err)
		}
		out = append(out, row)
	}
}

func crReadJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func crStampAnswers(request, verified uint64, expectedStream, verifiedStream int64, episode, claim uint64) bool {
	return request > 0 && verified >= request && expectedStream != 0 && expectedStream == verifiedStream && episode == claim
}

func crWithinBound(start, answered time.Time) bool {
	return !answered.IsZero() && !answered.Before(start) && answered.Sub(start) <= crAnswerBound
}

// Window intervals are half-open. At a boundary, a request belongs to the new window. The
// second-hour windows start at the actual signal time, not the intended timer firing time.
func crWindow(t, t0, kill, end time.Time) string {
	switch {
	case t.Before(t0):
		return "warmup"
	case t.Before(t0.Add(10 * time.Minute)):
		return "first-10m"
	case t.Before(kill):
		return "rest-first-hour"
	case t.Before(kill.Add(10 * time.Minute)):
		return "10m-after-kill"
	case t.Before(end):
		return "rest-second-hour"
	default:
		return "drain"
	}
}

func crFakeSettledBy(history []crHeadEvent, sha string, at time.Time) bool {
	known, settled := false, false
	for _, h := range history {
		if h.SHA != sha || h.T.After(at) {
			continue
		}
		if h.Event == "registered" {
			known, settled = true, len(h.UnfinishedRuns) == 0 && len(h.UnfinishedSuites) == 0
		}
		if h.Event == "completed" && known {
			settled = true
		}
	}
	return known && settled
}

func crHeadSHAFromKey(key string) string {
	i := strings.LastIndexByte(key, '.')
	if i < 0 {
		return ""
	}
	return key[i+1:]
}

type crWindowSummary struct {
	Name                string  `json:"name"`
	Required            bool    `json:"required"`
	VerifyRequests      int     `json:"verify_requests_including_rewrites"`
	VerifyDistinctHeads int     `json:"verify_distinct_request_heads"`
	VerifyEpisodes      int     `json:"verify_episodes"`
	VerifySettled       int     `json:"verify_settled"`
	VerifyFailed        int     `json:"verify_failed"`
	ReadRequests        int     `json:"read_requests"`
	ReadDistinctHeads   int     `json:"read_distinct_request_heads"`
	ReadAnswered        int     `json:"read_answered"`
	ReadFailed          int     `json:"read_failed"`
	VerifyMaxMs         float64 `json:"verify_max_ms"`
	ReadMaxMs           float64 `json:"read_max_ms"`
}

type crHourSummary struct {
	Hour                int `json:"measured_hour"`
	VerifyDistinctHeads int `json:"distinct_verify_request_heads"`
	ReadDistinctHeads   int `json:"distinct_read_request_heads"`
	MinimumVerify       int `json:"minimum_distinct_verify_request_heads"`
}

// crMeasuredHead is the head a request key counts as when the judge measures distinct heads: its
// canonical repository (owner/repo, lower-cased) and its lower-cased head SHA. The pull-request
// number is not part of it, so one commit requested on two pull requests is one measured head. The
// protocol's own identities (crRecordKeyOf, crLogLine.head) keep the number, since cistore keeps
// one record per pull request. cistore writes each key segment losslessly (keyCleaner: a '.' in a
// name is spelled '='), so the owner and repo tokens tell repositories apart as their names do; a
// verify or read key has crKeyKind's five tokens.
func crMeasuredHead(requestKey string) string {
	_, rest, _ := strings.Cut(requestKey, ".")
	owner, rest, _ := strings.Cut(rest, ".")
	repo, rest, _ := strings.Cut(rest, ".")
	_, sha, _ := strings.Cut(rest, ".")
	return strings.ToLower(owner + "/" + repo + "@" + sha)
}

// Deduplicate actual listener KV puts by measured head (crMeasuredHead), separately for each kind,
// in each window and each measured hour. Rewrites, retry episodes and the same commit requested on
// another pull request count once in a window or an hour, never as arrivals.
func crCountActualHeads(kv []crKVEntry, run *crRunRecord, windows map[string]*crWindowSummary) []crHourSummary {
	windowSets := [2]map[string]map[string]struct{}{{}, {}}
	var hourSets [2][2]map[string]struct{}
	for kind := range 2 {
		for name := range windows {
			windowSets[kind][name] = map[string]struct{}{}
		}
		for hour := range 2 {
			hourSets[kind][hour] = map[string]struct{}{}
		}
	}
	for _, e := range kv {
		if e.Op != "put" || e.Kind != crKeyVerify && e.Kind != crKeyRead {
			continue
		}
		kind := 0
		if e.Kind == crKeyRead {
			kind = 1
		}
		head := crMeasuredHead(e.Key)
		window := crWindow(e.T, run.T0, run.Kill.SignalAt, run.MeasuredEnd)
		windowSets[kind][window][head] = struct{}{}
		if !e.T.Before(run.T0) && e.T.Before(run.MeasuredEnd) {
			hour := int(e.T.Sub(run.T0) / time.Hour)
			if hour < 2 {
				hourSets[kind][hour][head] = struct{}{}
			}
		}
	}
	for name, w := range windows {
		w.VerifyDistinctHeads, w.ReadDistinctHeads = len(windowSets[0][name]), len(windowSets[1][name])
	}
	if run.Probe {
		return nil
	}
	hours := make([]crHourSummary, 2)
	for hour := range 2 {
		hours[hour] = crHourSummary{Hour: hour + 1, VerifyDistinctHeads: len(hourSets[0][hour]), ReadDistinctHeads: len(hourSets[1][hour]), MinimumVerify: run.Options.Inputs.MinimumDistinctVerifyPerHour}
	}
	return hours
}

type crJudgment struct {
	Verdict                string             `json:"verdict"`
	OK                     bool               `json:"ok"`
	Reasons                []string           `json:"reasons"`
	WorkloadInterpretation string             `json:"workload_interpretation"`
	Inputs                 []crInputLine      `json:"inputs"`
	Binaries               []crBinaryRecord   `json:"binaries"`
	Resources              map[string]string  `json:"resources"`
	T0                     time.Time          `json:"t0"`
	MeasuredEnd            time.Time          `json:"measured_end"`
	Kill                   crKillRecord       `json:"kill"`
	Windows                []*crWindowSummary `json:"windows"`
	Hours                  []crHourSummary    `json:"achieved_distinct_request_heads_per_hour"`
	VerifyEpisodes         int                `json:"verify_episodes"`
	ReadRequests           int                `json:"read_requests"`
	VerifyFailures         int                `json:"verify_failures"`
	ReadFailures           int                `json:"read_failures"`
	ListenerGiveUps        int                `json:"listener_give_ups"`
	SettledHeadGiveUps     int                `json:"give_ups_of_heads_already_settled_on_github"`
	StaleStamps            int                `json:"stale_verified_revision_observations"`
	GitHubAnswers          int                `json:"github_answers"`
	GitHubNotModified      int                `json:"github_304_answers"`
	GitHubLatencyMs        float64            `json:"injected_github_latency_ms"`
	Unmodelled             map[string]int     `json:"unmodelled_github_routes"`
	ReconcilePasses        int                `json:"reconcile_passes"`
	ReconcileHeldMin       int                `json:"observed_reconcile_heads_held_min"`
	ReconcileHeldMax       int                `json:"observed_reconcile_heads_held_max"`
	Verify                 []*crVerifyEpisode `json:"-"`
	Reads                  []*crReadEvidence  `json:"-"`
	ListenerLogs           []crLogLine        `json:"-"`
	DispatchLogs           []crLogLine        `json:"-"`
	Reproduction           any                `json:"-"`
}

func crBuildEpisodes(kv []crKVEntry, identity int64, logs []crLogLine, notes []crNotification, end time.Time) ([]*crVerifyEpisode, []string) {
	byHead := map[string][]*crVerifyEpisode{}
	current := map[string]*crVerifyEpisode{}
	var episodes []*crVerifyEpisode
	var problems []string
	for _, e := range kv {
		if e.Kind != crKeyVerify {
			continue
		}
		if e.Op == "put" {
			active := current[e.Key]
			if active == nil || active.Episode != e.Generation {
				active = &crVerifyEpisode{Key: e.Key, Head: crRecordKeyOf(e.Key), Episode: e.Generation, Stream: identity, Created: e.T}
				current[e.Key] = active
				episodes = append(episodes, active)
				byHead[active.Head] = append(byHead[active.Head], active)
			}
			active.Requests = append(active.Requests, crRevision{Rev: e.Rev, T: e.T})
		} else if active := current[e.Key]; active != nil {
			active.Deletes = append(active.Deletes, crRevision{Rev: e.Rev, T: e.T})
		}
	}
	records := map[string][]crKVEntry{}
	for _, e := range kv {
		if e.Kind == crKeyRecord && e.Rec != nil {
			records[e.Key] = append(records[e.Key], e)
		}
	}
	headLogs := map[string][]crLogLine{}
	for _, l := range logs {
		head := l.head()
		if head != "" {
			headLogs[head] = append(headLogs[head], l)
		}
	}
	notificationTimes := map[string]time.Time{}
	for _, n := range notes {
		if at, ok := notificationTimes[n.DedupeKey]; !ok || n.T.Before(at) {
			notificationTimes[n.DedupeKey] = n.T
		}
	}
	for _, ep := range episodes {
		limit := end
		superseded := false
		for _, next := range byHead[ep.Head] {
			if next.Created.After(ep.Created) && next.Created.Before(limit) {
				limit, superseded = next.Created, true
			}
		}
		var settlementRequest uint64
		for _, l := range headLogs[ep.Head] {
			if l.T.Before(ep.Created) {
				continue
			}
			if l.Message == "checks settlement published" && l.uint("generation") == ep.Episode {
				ep.SettlementAt, settlementRequest = l.T, l.uint("verify_request")
				limit, superseded = l.T, false
			}
			if strings.HasPrefix(l.Message, "checks verify gave up;") {
				if slices.ContainsFunc(ep.Requests, func(r crRevision) bool { return r.Rev == l.uint("request") }) {
					ep.GaveUpAt, limit, superseded = l.T, l.T, false
				}
			}
		}
		var previousVerified uint64
		var previousStream int64
		for _, e := range records[ep.Head] {
			st := e.Rec
			changed := st.VerifiedRev != previousVerified || st.VerifiedStream != previousStream
			previousVerified, previousStream = st.VerifiedRev, st.VerifiedStream
			if !changed || st.VerifiedRev == 0 || e.Rev < ep.Requests[0].Rev || e.T.After(limit) {
				continue
			}
			var requested uint64
			for _, put := range ep.Requests {
				if put.Rev < e.Rev {
					requested = put.Rev
				}
			}
			stamp := crStamp{RecordRev: e.Rev, T: e.T, VerifiedRev: st.VerifiedRev, Stream: st.VerifiedStream, CurrentRequest: requested, ClaimGeneration: st.ClaimGeneration}
			stamp.Accepted = crStampAnswers(requested, st.VerifiedRev, identity, st.VerifiedStream, ep.Episode, st.ClaimGeneration)
			ep.Stamps = append(ep.Stamps, stamp)
			if stamp.Accepted && (settlementRequest == 0 || st.VerifiedRev >= settlementRequest) && ep.AcceptedAt.IsZero() {
				ep.AcceptedAt = e.T
			}
		}
		switch {
		case !ep.GaveUpAt.IsZero():
			ep.Outcome = "gave_up"
		case !ep.SettlementAt.IsZero():
			ep.Outcome = "settled"
			if ep.AcceptedAt.IsZero() {
				ep.Outcome = "settlement_without_current_answer"
				problems = append(problems, fmt.Sprintf("settlement %s episode %d has no matching current-revision/stream/claim answer", ep.Head, ep.Episode))
			}
			if !crWithinBound(ep.Created, ep.AcceptedAt) {
				ep.Outcome = "late_answer"
			}
			// The settlement log's verify_request must still be the current request.
			latest := ep.Requests[len(ep.Requests)-1].Rev
			if settlementRequest != latest {
				problems = append(problems, fmt.Sprintf("settlement %s episode %d names request %d, but its latest request was %d", ep.Head, ep.Episode, settlementRequest, latest))
			}
			parts := strings.Split(ep.Head, ".")
			if len(parts) == 4 {
				dedupe := fmt.Sprintf("github.checks.%s/%s.pr.%s.%s.g%d", parts[0], parts[1], strings.TrimPrefix(parts[2], "pr"), parts[3], ep.Episode)
				ep.NotificationAt = notificationTimes[dedupe]
			}
			if ep.NotificationAt.IsZero() {
				problems = append(problems, fmt.Sprintf("settlement %s episode %d has no actual notification", ep.Head, ep.Episode))
			}
		case superseded:
			ep.Outcome = "superseded_without_answer"
		case end.Sub(ep.Created) >= crAnswerBound:
			ep.Outcome = "unanswered"
		default:
			ep.Outcome = "open_at_end"
		}
		if !ep.AcceptedAt.IsZero() {
			ep.AnswerMs = float64(ep.AcceptedAt.Sub(ep.Created)) / float64(time.Millisecond)
		}
	}
	return episodes, problems
}

func crBuildReads(kv []crKVEntry, identity int64, logs []crLogLine, history []crHeadEvent, calls []crGitHubRequest, end time.Time) []*crReadEvidence {
	var reads []*crReadEvidence
	pending := map[string]*crReadEvidence{}
	records := map[string][]crKVEntry{}
	for _, e := range kv {
		if e.Rec != nil {
			records[e.Key] = append(records[e.Key], e)
		}
	}
	successfulReads := map[uint64]crLogLine{}
	for _, l := range logs {
		if l.Message == "ci verify read a held head from GitHub" {
			successfulReads[l.uint("request")] = l
		}
	}
	headHistory := map[string][]crHeadEvent{}
	for _, h := range history {
		headHistory[h.SHA] = append(headHistory[h.SHA], h)
	}
	headCalls := map[string][]crGitHubRequest{}
	for _, call := range calls {
		if call.SHA != "" {
			headCalls[call.SHA] = append(headCalls[call.SHA], call)
		}
	}
	for _, e := range kv {
		if e.Kind != crKeyRead {
			continue
		}
		if e.Op == "put" {
			r := &crReadEvidence{Key: e.Key, Head: crRecordKeyOf(e.Key), Rev: e.Rev, Stream: identity, Created: e.T}
			pending[e.Key] = r
			reads = append(reads, r)
		} else if r := pending[e.Key]; r != nil {
			r.Delete = crRevision{Rev: e.Rev, T: e.T}
			delete(pending, e.Key)
		}
	}
	for _, r := range reads {
		r.Outcome = "unanswered"
		if r.Delete.Rev == 0 {
			if end.Sub(r.Created) < crAnswerBound {
				r.Outcome = "open_at_end"
			}
			continue
		}
		if l, ok := successfulReads[r.Rev]; ok && l.head() == r.Head {
			r.DispatchReadLog = l.T
		}
		var latest *crKVEntry
		for i := range records[r.Head] {
			e := &records[r.Head][i]
			if e.Rev < r.Delete.Rev {
				latest = e
			}
		}
		if latest != nil {
			r.RecordRev, r.RecordAt = latest.Rev, latest.T
		}
		sha := crHeadSHAFromKey(r.Head)
		finals := map[string]bool{}
		var snapshotAt time.Time
		for _, call := range headCalls[sha] {
			if call.T.Before(r.Created) || call.Done.After(r.Delete.T) || call.Status != 200 && call.Status != 304 {
				continue
			}
			if call.Route != crRouteCheckRuns && call.Route != crRouteCheckSuites && call.Route != crRouteStatus {
				continue
			}
			r.GitHubRequests = append(r.GitHubRequests, call)
			if (call.Page-1)*call.PerPage+call.Objects >= call.Total {
				finals[call.Route] = true
			}
			if call.Route == crRouteCheckRuns && (snapshotAt.IsZero() || call.T.After(snapshotAt)) {
				snapshotAt = call.T
			}
		}
		// Every read fixture finishes on GitHub before its quiet timeout. A record already equal to
		// those observations is valid too: an unchanged successful Record call need not write KV.
		var shape crHeadEvent
		for _, h := range headHistory[sha] {
			if h.Event == "registered" {
				shape = h
				break
			}
		}
		if latest != nil && len(finals) == 3 && crFakeSettledBy(headHistory[sha], sha, snapshotAt) {
			st := latest.Rec
			r.ObservationsMatch = st.AllSuccessful && st.Checks == shape.Runs && len(st.UnfinishedRuns) == 0 && st.Suites == shape.Suites && len(st.UnfinishedSuites) == 0 && st.Statuses == shape.Statuses
		}
		r.AnswerMs = float64(r.Delete.T.Sub(r.Created)) / float64(time.Millisecond)
		switch {
		case r.DispatchReadLog.IsZero():
			r.Outcome = "delete_without_successful_read"
		case !r.ObservationsMatch:
			r.Outcome = "delete_without_matching_github_observations"
		case !crWithinBound(r.Created, r.Delete.T):
			r.Outcome = "late_answer"
		default:
			r.Outcome = "answered"
		}
	}
	return reads
}

func crJudgeRun(dir string) (*crJudgment, error) {
	var run crRunRecord
	if err := crReadJSON(filepath.Join(dir, "run.json"), &run); err != nil {
		return nil, err
	}
	j := &crJudgment{Verdict: "INVALID", Inputs: run.InputLines, Binaries: run.BinaryRecords, Resources: run.Resources, T0: run.T0, MeasuredEnd: run.MeasuredEnd, Kill: run.Kill, Unmodelled: map[string]int{}, GitHubLatencyMs: float64(run.Options.Inputs.GitHubLatency) / float64(time.Millisecond)}
	j.WorkloadInterpretation = crStressInterpretation
	invalid := slices.Clone(run.Errors)
	if run.Version != 1 {
		invalid = append(invalid, "unsupported evidence version")
	}
	if !run.Completed {
		invalid = append(invalid, "run did not complete (startup failure, cancellation or truncation)")
	}
	if run.ObservationEnd.IsZero() {
		invalid = append(invalid, "no completed observation interval")
	}
	if run.ObserverAttached.IsZero() || run.ObserverAttached.After(run.TrafficStart) {
		invalid = append(invalid, "observers were not attached before traffic")
	}
	if run.KVIdentity == 0 {
		invalid = append(invalid, "missing CI bucket stream identity")
	}
	if len(run.Resources) == 0 {
		invalid = append(invalid, "missing resource evidence")
	}
	for _, o := range []crObserverRecord{run.KVObserver, run.NotificationObserver} {
		if !o.CaughtUp || len(o.Gaps) != 0 || len(o.Errors) != 0 {
			invalid = append(invalid, fmt.Sprintf("observer %s: caught_up=%t, gaps=%d, errors=%v", o.Stream, o.CaughtUp, len(o.Gaps), o.Errors))
		}
	}
	for _, p := range run.Processes {
		if p.Unexpected {
			invalid = append(invalid, fmt.Sprintf("early child exit: %s pid=%d %s", p.Name, p.PID, p.Exit))
		}
	}
	kv, err := crReadJSONL[crKVEntry](filepath.Join(dir, "kv.jsonl"))
	if err != nil {
		return nil, err
	}
	for _, e := range kv {
		if e.Error != "" {
			invalid = append(invalid, fmt.Sprintf("KV revision %d: %s", e.Rev, e.Error))
		}
	}
	notes, err := crReadJSONL[crNotification](filepath.Join(dir, "notifications.jsonl"))
	if err != nil {
		return nil, err
	}
	for _, n := range notes {
		if n.Error != "" || n.DedupeKey == "" {
			invalid = append(invalid, fmt.Sprintf("notification sequence %d has no valid envelope", n.Seq))
		}
	}
	history, err := crReadJSONL[crHeadEvent](filepath.Join(dir, "github-heads.jsonl"))
	if err != nil {
		return nil, err
	}
	calls, err := crReadJSONL[crGitHubRequest](filepath.Join(dir, "github-requests.jsonl"))
	if err != nil {
		return nil, err
	}
	arrivals, err := crReadJSONL[crArrival](filepath.Join(dir, "arrivals.jsonl"))
	if err != nil {
		return nil, err
	}
	for _, a := range arrivals {
		if a.Error != "" {
			invalid = append(invalid, fmt.Sprintf("arrival %d: %s", a.Number, a.Error))
		}
	}
	deliveries, err := crReadJSONL[crWebhookLine](filepath.Join(dir, "webhooks.jsonl"))
	if err != nil {
		return nil, err
	}
	for _, w := range deliveries {
		if w.Status != 200 || w.Error != "" {
			invalid = append(invalid, fmt.Sprintf("webhook %s HTTP %d: %s", w.Delivery, w.Status, w.Error))
		}
	}
	leases, err := crReadJSONL[crLeaseSample](filepath.Join(dir, "lease.jsonl"))
	if err != nil {
		return nil, err
	}
	for _, l := range leases {
		if l.Error != "" || l.Holders > 1 || l.Holder != "" && l.Holder != crDispatchA && l.Holder != crDispatchB {
			invalid = append(invalid, fmt.Sprintf("invalid lease observation at %s: holder=%s holders=%d error=%s", l.T, l.Holder, l.Holders, l.Error))
		}
	}
	j.ListenerLogs, err = crReadLogs(filepath.Join(dir, "logs", "listener.log"), "listener")
	if err != nil {
		return nil, err
	}
	for _, process := range []string{crDispatchA, crDispatchB} {
		logs, err := crReadLogs(filepath.Join(dir, "logs", process+".log"), process)
		if err != nil {
			return nil, err
		}
		j.DispatchLogs = append(j.DispatchLogs, logs...)
	}
	sort.SliceStable(j.DispatchLogs, func(a, b int) bool { return j.DispatchLogs[a].T.Before(j.DispatchLogs[b].T) })
	if !slices.ContainsFunc(j.ListenerLogs, func(l crLogLine) bool { return strings.Contains(l.Message, "ENVOY_CI_VERIFY=on") }) {
		invalid = append(invalid, "listener did not report ENVOY_CI_VERIFY=on")
	}
	for _, name := range []string{crDispatchA, crDispatchB} {
		if !slices.ContainsFunc(j.DispatchLogs, func(l crLogLine) bool {
			return l.Process == name && strings.Contains(l.Message, "reconciling the CI records")
		}) {
			invalid = append(invalid, name+" did not enable its real CI reconcile/verify loops")
		}
	}
	j.Verify, j.Reasons = crBuildEpisodes(kv, run.KVIdentity, j.ListenerLogs, notes, run.ObservationEnd)
	invalid = append(invalid, j.Reasons...)
	j.Reasons = nil
	j.Reads = crBuildReads(kv, run.KVIdentity, j.DispatchLogs, history, calls, run.ObservationEnd)
	j.VerifyEpisodes, j.ReadRequests = len(j.Verify), len(j.Reads)
	for _, call := range calls {
		j.GitHubAnswers++
		if call.NotModified {
			j.GitHubNotModified++
		}
		if call.Route == crRouteUnmodelled {
			j.Unmodelled[call.Method+" "+call.Path]++
		}
		if call.Status >= 400 && call.Route != crRouteUnmodelled {
			invalid = append(invalid, fmt.Sprintf("modelled GitHub route %s returned %d: %s", call.Route, call.Status, call.Note))
		}
	}
	for _, l := range j.DispatchLogs {
		if l.Message != "ci reconcile pass" {
			continue
		}
		n := int(l.uint("heads_held"))
		if j.ReconcilePasses == 0 {
			j.ReconcileHeldMin = n
		}
		j.ReconcileHeldMin, j.ReconcileHeldMax = min(j.ReconcileHeldMin, n), max(j.ReconcileHeldMax, n)
		j.ReconcilePasses++
	}
	for _, l := range j.ListenerLogs {
		if !strings.HasPrefix(l.Message, "checks verify gave up;") {
			continue
		}
		j.ListenerGiveUps++
		if crFakeSettledBy(history, l.Fields["sha"], l.T) {
			j.SettledHeadGiveUps++
			if j.Reproduction == nil {
				sha, head := l.Fields["sha"], l.head()
				var hs []crHeadEvent
				for _, h := range history {
					if h.SHA == sha {
						hs = append(hs, h)
					}
				}
				var timeline []crKVEntry
				for _, e := range kv {
					if e.Key == head || crRecordKeyOf(e.Key) == head {
						timeline = append(timeline, e)
					}
				}
				var logs []crLogLine
				for _, event := range j.ListenerLogs {
					if event.head() == head {
						logs = append(logs, event)
					}
				}
				j.Reproduction = struct {
					GiveUp   crLogLine     `json:"give_up"`
					GitHub   []crHeadEvent `json:"github_history"`
					KV       []crKVEntry   `json:"request_and_verified_timeline"`
					Listener []crLogLine   `json:"listener_events"`
				}{l, hs, timeline, logs}
			}
		}
	}
	windows := map[string]*crWindowSummary{}
	for _, name := range []string{"warmup", "first-10m", "rest-first-hour", "10m-after-kill", "rest-second-hour", "drain"} {
		w := &crWindowSummary{Name: name, Required: name == "first-10m" || name == "rest-first-hour" || name == "10m-after-kill"}
		windows[name] = w
		j.Windows = append(j.Windows, w)
	}
	for _, ep := range j.Verify {
		w := windows[crWindow(ep.Created, run.T0, run.Kill.SignalAt, run.MeasuredEnd)]
		w.VerifyEpisodes++
		for _, req := range ep.Requests {
			windows[crWindow(req.T, run.T0, run.Kill.SignalAt, run.MeasuredEnd)].VerifyRequests++
		}
		if ep.Outcome == "settled" {
			w.VerifySettled++
			w.VerifyMaxMs = math.Max(w.VerifyMaxMs, ep.AnswerMs)
		} else {
			w.VerifyFailed++
			j.VerifyFailures++
		}
		for _, stamp := range ep.Stamps {
			if !stamp.Accepted {
				j.StaleStamps++
			}
		}
	}
	for _, r := range j.Reads {
		w := windows[crWindow(r.Created, run.T0, run.Kill.SignalAt, run.MeasuredEnd)]
		w.ReadRequests++
		if r.Outcome == "answered" {
			w.ReadAnswered++
			w.ReadMaxMs = math.Max(w.ReadMaxMs, r.AnswerMs)
		} else {
			w.ReadFailed++
			j.ReadFailures++
		}
	}
	j.Hours = crCountActualHeads(kv, &run, windows)
	if run.Probe {
		if len(j.Verify) == 0 || !slices.ContainsFunc(j.Verify, func(ep *crVerifyEpisode) bool { return ep.Outcome == "settled" && !ep.NotificationAt.IsZero() }) {
			invalid = append(invalid, "probe did not observe one listener verify request, current answer and actual settlement notification")
		}
		j.OK = len(invalid) == 0
		j.Verdict = "PROBE_OK_NOT_A_SCENARIO_PASS"
		if !j.OK {
			j.Verdict = "PROBE_INVALID"
		}
		j.Reasons = invalid
		return j, nil
	}
	requiredElapsed := run.Options.Warmup + crMeasuredDuration + run.Options.Drain
	if run.T0.Sub(run.TrafficStart) < 10*time.Minute || run.MeasuredEnd.Sub(run.T0) != crMeasuredDuration || run.ObservationEnd.Before(run.MeasuredEnd.Add(run.Options.Drain)) || run.RealElapsedSeconds < requiredElapsed.Seconds() {
		invalid = append(invalid, "warm-up, two real measured hours or final drain was truncated")
	}
	for _, w := range j.Windows {
		if w.Required && (w.VerifyRequests < 1 || w.ReadRequests < 1) {
			invalid = append(invalid, fmt.Sprintf("window %s has verify=%d read=%d; both actual listener request kinds are required", w.Name, w.VerifyRequests, w.ReadRequests))
		}
	}
	for _, hour := range j.Hours {
		if hour.VerifyDistinctHeads < hour.MinimumVerify {
			invalid = append(invalid, fmt.Sprintf("measured hour %d had %d distinct actual verify-request heads, below the chosen stress target %d; pushed events and retry lines do not count", hour.Hour, hour.VerifyDistinctHeads, hour.MinimumVerify))
		}
	}
	k := run.Kill
	if k.SignalAt.IsZero() || k.Sample.Holders != 1 || k.Sample.Holder != k.Name || k.Signal != "SIGKILL" || k.ExitedAt.IsZero() || k.SignalAt.Before(k.Scheduled) || k.SignalAt.Sub(k.Scheduled) > 65*time.Second || k.SignalAt.Sub(k.Sample.T) > time.Second {
		invalid = append(invalid, "missing/wrong ci-verify lease-holder kill evidence at hour one")
	}
	if !slices.ContainsFunc(run.Processes, func(p crProcessRecord) bool { return p.Name == k.Name && p.PID == k.PID }) {
		invalid = append(invalid, "killed PID was not the harness-started Dispatch named by pg_locks/application_name")
	}
	if k.Takeover.Holder == "" || k.Takeover.Holder == k.Name || k.Takeover.Holders != 1 || !crWithinBound(k.SignalAt, k.Takeover.T) {
		invalid = append(invalid, "surviving Dispatch did not demonstrably take ci-verify within ten minutes")
	}
	if j.ReconcilePasses == 0 {
		invalid = append(invalid, "no actual reconcile pass evidence")
	}
	if len(invalid) != 0 {
		j.Reasons = invalid
		return j, nil
	}
	if run.Mode == "baseline" {
		j.OK = j.SettledHeadGiveUps > 0
		j.Verdict = "BASELINE_NOT_REPRODUCED"
		if j.OK {
			j.Verdict = "BASELINE_REPRODUCED"
		} else {
			j.Reasons = append(j.Reasons, "listener never gave up a head that fake GitHub had already settled; report non-reproduction before any production fix")
		}
		return j, nil
	}
	j.OK = j.VerifyFailures == 0 && j.ReadFailures == 0 && j.ListenerGiveUps == 0
	j.Verdict = "FIXED_PASS"
	if !j.OK {
		j.Verdict = "FIXED_FAIL"
		j.Reasons = append(j.Reasons, fmt.Sprintf("verify failures=%d; read failures=%d; listener give-ups=%d (no give-up counts as a head pass)", j.VerifyFailures, j.ReadFailures, j.ListenerGiveUps))
	}
	return j, nil
}

func crSaveJudgment(dir string, j *crJudgment) error {
	if err := crWriteJSON(filepath.Join(dir, "summary.json"), j); err != nil {
		return err
	}
	requests := struct {
		Verify []*crVerifyEpisode `json:"verify"`
		Read   []*crReadEvidence  `json:"read"`
	}{j.Verify, j.Reads}
	if err := crWriteJSON(filepath.Join(dir, "requests.json"), requests); err != nil {
		return err
	}
	if err := crWriteJSON(filepath.Join(dir, "listener-events.json"), j.ListenerLogs); err != nil {
		return err
	}
	if err := crWriteJSON(filepath.Join(dir, "dispatch-events.json"), j.DispatchLogs); err != nil {
		return err
	}
	if j.Reproduction != nil {
		if err := crWriteJSON(filepath.Join(dir, "reproduction.json"), j.Reproduction); err != nil {
			return err
		}
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%s\n", j.Verdict)
	fmt.Fprintln(&text, j.WorkloadInterpretation)
	for _, input := range j.Inputs {
		fmt.Fprintf(&text, "%s=%s (default %s): %s\n", input.Flag, input.Value, input.Default, input.Source)
	}
	fmt.Fprintln(&text, "window\tverify requests\tverify distinct heads\tverify episodes\tsettled\tverify failed\tread requests\tread distinct heads\tread answered\tread failed\tverify max ms\tread max ms")
	for _, w := range j.Windows {
		fmt.Fprintf(&text, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%.3f\t%.3f\n", w.Name, w.VerifyRequests, w.VerifyDistinctHeads, w.VerifyEpisodes, w.VerifySettled, w.VerifyFailed, w.ReadRequests, w.ReadDistinctHeads, w.ReadAnswered, w.ReadFailed, w.VerifyMaxMs, w.ReadMaxMs)
	}
	for _, hour := range j.Hours {
		fmt.Fprintf(&text, "measured hour %d: distinct verify-request heads=%d (chosen minimum %d), distinct read-request heads=%d\n", hour.Hour, hour.VerifyDistinctHeads, hour.MinimumVerify, hour.ReadDistinctHeads)
	}
	fmt.Fprintf(&text, "give-ups=%d; already-settled-head give-ups=%d; stale-stamp observations=%d\n", j.ListenerGiveUps, j.SettledHeadGiveUps, j.StaleStamps)
	fmt.Fprintf(&text, "reconcile heads_held observed min=%d max=%d over %d pass lines (process-local retry waits, not listener waiting records)\n", j.ReconcileHeldMin, j.ReconcileHeldMax, j.ReconcilePasses)
	for _, reason := range j.Reasons {
		fmt.Fprintln(&text, reason)
	}
	return os.WriteFile(filepath.Join(dir, "summary.txt"), []byte(text.String()), 0o600)
}

func runCIRequestedJudge(args []string) error {
	fs := flag.NewFlagSet("ci-requested-judge", flag.ExitOnError)
	dir := fs.String("out", "", "evidence directory from ci-requested (required)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if *dir == "" || fs.NArg() != 0 {
		return errors.New("usage: loadgen ci-requested-judge -out <evidence-directory>")
	}
	j, err := crJudgeRun(*dir)
	if err != nil {
		return err
	}
	if err := crSaveJudgment(*dir, j); err != nil {
		return err
	}
	fmt.Println(j.Verdict)
	if !j.OK {
		return fmt.Errorf("%s; see %s/summary.json", j.Verdict, *dir)
	}
	return nil
}
