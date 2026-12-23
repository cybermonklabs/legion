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
// settlement must also have its listener publication log and actual notification, and its
// accepted stamp a GitHub read of the head between the request it answers and the stamp
// (crHeadRead).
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
	HeadRead        bool      `json:"head_read_since_request"`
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
	// EndedAt is when the episode ended: its settlement, its give-up, the write of the head's next
	// episode, or the run's end.
	EndedAt time.Time `json:"ended_at"`
	// PastBound is whether its request waited past the answer bound (crBuildEpisodes).
	PastBound bool `json:"past_answer_bound"`
}

// waited is how long the episode's request waited: to its accepted answer, or, with none, to the
// episode's end.
func (ep *crVerifyEpisode) waited() time.Duration {
	if !ep.AcceptedAt.IsZero() {
		return ep.AcceptedAt.Sub(ep.Created)
	}
	return ep.EndedAt.Sub(ep.Created)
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
	// NextRequest is when the listener wrote the head's next read request while this one was not
	// yet deleted. It is posted, and decides no outcome.
	NextRequest time.Time `json:"next_request_before_delete"`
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

// count is the whole number a field of the line holds, as an int, and an error where the field
// holds none, or one below zero or past what an int holds: a counter the judge cannot read is
// never taken as zero.
func (l crLogLine) count(key string) (int, error) {
	n, err := strconv.Atoi(l.Fields[key])
	if err != nil || n < 0 {
		return 0, fmt.Errorf("its %s %q is no count", key, l.Fields[key])
	}
	return n, nil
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

func crStampAnswers(request, verified uint64, expectedStream, verifiedStream int64, episode, claim uint64) bool {
	return request > 0 && verified >= request && expectedStream != 0 && expectedStream == verifiedStream && episode == claim
}

func crWithinBound(start, answered time.Time) bool {
	return !answered.IsZero() && !answered.Before(start) && answered.Sub(start) <= crAnswerBound
}

// Window intervals are half-open. At a boundary, a request belongs to the new window. The
// second-hour windows start at the actual signal time, not the intended timer firing time. Before
// T0 is the listener-only preparation, never a Dispatch warm-up.
func crWindow(t, t0, kill, end time.Time) string {
	switch {
	case t.Before(t0):
		return "preparation"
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

// crWindowNames are the windows crWindow names, in time order.
var crWindowNames = []string{"preparation", "first-10m", "rest-first-hour", "10m-after-kill", "rest-second-hour", "drain"}

// crBackgroundCase is one of the two reconcile passes a baseline must show: a pass of the case's
// lease holder that starts in the case's span, logs heads_held and heads_waiting above 0, and has
// at least one listener verify request and one read request put between its start (its line time
// less its duration) and its line time. A pass logs only counts for its whole run, so its requests
// are read over that run; no window places them. Pass is the first such pass, nil where none is.
type crBackgroundCase struct {
	Case           string           `json:"case"`
	Holder         string           `json:"holder"`
	From           time.Time        `json:"starts_from"`
	Before         time.Time        `json:"starts_before"`
	Pass           *crReconcilePass `json:"pass,omitempty"`
	VerifyRequests int              `json:"verify_requests_in_pass"`
	ReadRequests   int              `json:"read_requests_in_pass"`
}

// crBackgroundCases finds the first pass of each case: the first lease holder (the killed process)
// in the rest of the first hour, and the new lease holder (the kill's takeover) starting within 10
// minutes of the kill.
func crBackgroundCases(passes []crReconcilePass, kv []crKVEntry, run *crRunRecord) []crBackgroundCase {
	kill := run.Kill.SignalAt
	cases := []crBackgroundCase{
		{Case: "first lease holder, rest of the first hour", Holder: run.Kill.Name, From: run.T0.Add(10 * time.Minute), Before: kill},
		{Case: "new lease holder, starting within 10 minutes of the kill", Holder: run.Kill.Takeover.Holder, From: kill, Before: kill.Add(10 * time.Minute)},
	}
	for i := range cases {
		c := &cases[i]
		for _, pass := range passes {
			if pass.Process != c.Holder || pass.Started.Before(c.From) || !pass.Started.Before(c.Before) || pass.HeadsHeld == 0 || pass.HeadsWaiting == 0 {
				continue
			}
			verify, read := 0, 0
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
			if verify > 0 && read > 0 {
				c.Pass, c.VerifyRequests, c.ReadRequests = &pass, verify, read
				break
			}
		}
	}
	return cases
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
	ReconcilePasses     int     `json:"reconcile_passes"`
	HeadsHeldMax        int     `json:"reconcile_heads_held_max"`
	HeadsWaitingMax     int     `json:"reconcile_heads_waiting_max"`
}

// crReconcilePass is one actual reconcile pass line of a Dispatch process, as the judge posts it,
// in the window of its line time, with its start: its line time less its duration. A pass logs its
// counters at its end, over its whole run, so the baseline's background state is judged per pass
// (crBackgroundCase), never by the window of its line.
type crReconcilePass struct {
	T            time.Time     `json:"t"`
	Started      time.Time     `json:"started"`
	Duration     time.Duration `json:"duration_ns"`
	Process      string        `json:"process"`
	Window       string        `json:"window"`
	HeadsUnread  int           `json:"heads_unread"`
	Heads        int           `json:"heads"`
	HeadsFailed  int           `json:"heads_failed"`
	HeadsWaiting int           `json:"heads_waiting"`
	HeadsHeld    int           `json:"heads_held"`
	Deadline     bool          `json:"deadline_reached"`
}

// crChronology is the run's chronology as the judge reads it from the evidence (crColdStart).
type crChronology struct {
	SchemaMigrated   time.Time       `json:"schema_migrated"`
	Seeded           time.Time       `json:"seeded"`
	ObserverAttached time.Time       `json:"observer_attached"`
	FirstWebhook     time.Time       `json:"first_webhook"`
	PreparationDone  time.Time       `json:"last_preparation_webhook_done"`
	T0               time.Time       `json:"t0"`
	DispatchStarts   []crProcessTime `json:"dispatch_starts"`
	Cold             bool            `json:"cold"`
}

// crPreparedHead is one prepared head as the judge posts it: when each of its webhooks went to
// the listener alone, when GitHub finished its run with no webhook, and when the listener wrote
// each real read request of it, with the window of the first.
type crPreparedHead struct {
	Number           int         `json:"number"`
	SHA              string      `json:"sha"`
	Webhooks         []time.Time `json:"webhooks"`
	Completed        time.Time   `json:"completed_on_github"`
	ReadRequests     []time.Time `json:"read_requests"`
	FirstReadRequest string      `json:"first_read_request_window"`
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
	Chronology             crChronology       `json:"chronology"`
	Preparation            []crPreparedHead   `json:"preparation"`
	Kill                   crKillRecord       `json:"kill"`
	Windows                []*crWindowSummary `json:"windows"`
	Hours                  []crHourSummary    `json:"achieved_distinct_request_heads_per_hour"`
	VerifyEpisodes         int                `json:"verify_episodes"`
	ReadRequests           int                `json:"read_requests"`
	VerifyFailures         int                `json:"verify_failures"`
	ReadFailures           int                `json:"read_failures"`
	LongestVerifyAnswerMs  float64            `json:"longest_verify_answer_ms"`
	VerifyPastBound        crPastBound        `json:"verify_requests_past_answer_bound"`
	VerifyUnansweredAtEnd  int                `json:"verify_requests_unanswered_at_end"`
	VerifyAnswersUnread    int                `json:"verify_answers_without_github_read"`
	LongestReadAnswerMs    float64            `json:"longest_read_answer_ms"`
	ReadsNotBeforeNext     int                `json:"read_requests_not_answered_before_next_request"`
	ListenerGiveUps        int                `json:"listener_give_ups"`
	SettledHeadGiveUps     int                `json:"give_ups_of_heads_already_settled_on_github"`
	StaleStamps            int                `json:"stale_verified_revision_observations"`
	GitHubAnswers          int                `json:"github_answers"`
	GitHubNotModified      int                `json:"github_304_answers"`
	InjectedFaults         int                `json:"injected_github_502_answers"`
	GitHubLatencyMs        float64            `json:"injected_github_latency_ms"`
	Unmodelled             map[string]int     `json:"unmodelled_github_routes"`
	ReconcilePasses        int                `json:"reconcile_passes"`
	ReconcileHeldMin       int                `json:"observed_reconcile_heads_held_min"`
	ReconcileHeldMax       int                `json:"observed_reconcile_heads_held_max"`
	ReconcileLines         []crReconcilePass  `json:"reconcile_pass_lines"`
	Background             []crBackgroundCase `json:"background_passes,omitempty"`
	Verify                 []*crVerifyEpisode `json:"-"`
	Reads                  []*crReadEvidence  `json:"-"`
	ListenerLogs           []crLogLine        `json:"-"`
	DispatchLogs           []crLogLine        `json:"-"`
	Reproduction           *crReproduction    `json:"-"`
}

// crPastBound counts the verify requests that waited past the answer bound (crBuildEpisodes):
// those Dispatch answered later, and those its episode ended with no answer, by how the episode
// ended. LongestMs is the longest of their waits (crVerifyEpisode.waited).
type crPastBound struct {
	Total      int     `json:"total"`
	Answered   int     `json:"answered_late"`
	Superseded int     `json:"unanswered_superseded"`
	GaveUp     int     `json:"unanswered_gave_up"`
	OpenAtEnd  int     `json:"unanswered_open_at_end"`
	LongestMs  float64 `json:"longest_wait_ms"`
}

// crReproduction is the first verify request past the answer bound with its evidence: its episode,
// its head's fake GitHub history, every KV entry of the head's requests and record, and the
// listener's lines naming the head.
type crReproduction struct {
	Episode  *crVerifyEpisode `json:"episode"`
	GitHub   []crHeadEvent    `json:"github_history"`
	KV       []crKVEntry      `json:"request_and_verified_timeline"`
	Listener []crLogLine      `json:"listener_events"`
}

// crReproductionOf builds the crReproduction of ep from the run's evidence: the fake GitHub
// history of the head's SHA, every KV bucket entry of the head's requests and record, and the
// listener lines that name the head.
func crReproductionOf(ep *crVerifyEpisode, history []crHeadEvent, kv []crKVEntry, listener []crLogLine) *crReproduction {
	r := &crReproduction{Episode: ep}
	sha := crHeadSHAFromKey(ep.Head)
	for _, h := range history {
		if h.SHA == sha {
			r.GitHub = append(r.GitHub, h)
		}
	}
	for _, e := range kv {
		if e.Key == ep.Head || crRecordKeyOf(e.Key) == ep.Head {
			r.KV = append(r.KV, e)
		}
	}
	for _, l := range listener {
		if l.head() == ep.Head {
			r.Listener = append(r.Listener, l)
		}
	}
	return r
}

// crHeadRead reports whether calls, the GitHub requests of one head, hold a listing of its check
// runs that GitHub answered with 200 or 304, sent no earlier than from and answered no later than
// to: the first request of a verify answer's whole read of the head, between the request it
// answers and its stamp. Dispatch looks the request up before that read begins and stamps only
// once it is whole, so a stamp with no such listing answered the request without reading GitHub
// after it.
func crHeadRead(calls []crGitHubRequest, from, to time.Time) bool {
	return slices.ContainsFunc(calls, func(call crGitHubRequest) bool {
		return call.Route == crRouteCheckRuns && (call.Status == 200 || call.Status == 304) && !call.T.Before(from) && !call.Done.After(to)
	})
}

func crBuildEpisodes(kv []crKVEntry, identity int64, logs []crLogLine, notes []crNotification, calls []crGitHubRequest, end time.Time) ([]*crVerifyEpisode, []string) {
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
	headCalls := map[string][]crGitHubRequest{}
	for _, call := range calls {
		if call.SHA != "" {
			headCalls[call.SHA] = append(headCalls[call.SHA], call)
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
		calls := headCalls[crHeadSHAFromKey(ep.Head)]
		answerRead := false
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
			var requestedAt time.Time
			for _, put := range ep.Requests {
				if put.Rev < e.Rev {
					requested, requestedAt = put.Rev, put.T
				}
			}
			stamp := crStamp{RecordRev: e.Rev, T: e.T, VerifiedRev: st.VerifiedRev, Stream: st.VerifiedStream, CurrentRequest: requested, ClaimGeneration: st.ClaimGeneration}
			stamp.Accepted = crStampAnswers(requested, st.VerifiedRev, identity, st.VerifiedStream, ep.Episode, st.ClaimGeneration)
			stamp.HeadRead = crHeadRead(calls, requestedAt, e.T)
			ep.Stamps = append(ep.Stamps, stamp)
			if stamp.Accepted && (settlementRequest == 0 || st.VerifiedRev >= settlementRequest) && ep.AcceptedAt.IsZero() {
				ep.AcceptedAt, answerRead = e.T, stamp.HeadRead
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
			} else if !answerRead {
				ep.Outcome = "answer_without_github_read"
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
		// Each verify request is answered within crAnswerBound of its write (crWithinBound). A
		// request its episode ended without answering, by the head's next episode, a give-up or
		// the run's end, is past the bound when it waited at least that long before the end, and
		// one whose episode ended sooner is not.
		ep.EndedAt = limit
		if ep.AcceptedAt.IsZero() {
			ep.PastBound = ep.waited() >= crAnswerBound
		} else {
			ep.PastBound = !crWithinBound(ep.Created, ep.AcceptedAt)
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
			// Dispatch deletes a read request only at its own revision (DoneReading), so a delete
			// after the head's next request answers that one, and this one goes unanswered.
			if earlier := pending[e.Key]; earlier != nil {
				earlier.NextRequest = e.T
			}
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
	if err := readJSONFile(filepath.Join(dir, "run.json"), &run); err != nil {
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
	prepared, err := crReadJSONL[crArrival](filepath.Join(dir, "preparation.jsonl"))
	if err != nil {
		return nil, err
	}
	for _, a := range prepared {
		if a.Error != "" {
			invalid = append(invalid, fmt.Sprintf("prepared head %d: %s", a.Number, a.Error))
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
	var problems []string
	j.Chronology, problems = crColdStart(&run, prepared, deliveries, arrivals, j.DispatchLogs)
	invalid = append(invalid, problems...)
	j.Verify, j.Reasons = crBuildEpisodes(kv, run.KVIdentity, j.ListenerLogs, notes, calls, run.ObservationEnd)
	invalid = append(invalid, j.Reasons...)
	j.Reasons = nil
	j.Reads = crBuildReads(kv, run.KVIdentity, j.DispatchLogs, history, calls, run.ObservationEnd)
	j.VerifyEpisodes, j.ReadRequests = len(j.Verify), len(j.Reads)
	windows := map[string]*crWindowSummary{}
	for _, name := range crWindowNames {
		w := &crWindowSummary{Name: name, Required: name == "first-10m" || name == "rest-first-hour" || name == "10m-after-kill"}
		windows[name] = w
		j.Windows = append(j.Windows, w)
	}
	// The background cohorts are Dispatch's reconcile's alone: a listener request of a cohort head,
	// or a planned 502 that reaches a head the listener asked about, would make the fault part of
	// the measured workload rather than of the interference beside it.
	kinds := map[string]crHeadKind{}
	for _, h := range history {
		if h.Event == "registered" {
			kinds[h.SHA] = crHeadKind(h.Kind)
		}
	}
	requested := map[string]time.Time{}
	for _, e := range kv {
		if e.Op != "put" || e.Kind != crKeyVerify && e.Kind != crKeyRead {
			continue
		}
		sha := crHeadSHAFromKey(e.Key)
		if _, seen := requested[sha]; seen {
			continue
		}
		requested[sha] = e.T
		if kinds[sha].background() {
			invalid = append(invalid, fmt.Sprintf("background cohort head %s (%s) became a listener %s request target at %s", sha, kinds[sha], e.Kind, e.T.Format(time.RFC3339Nano)))
		}
	}
	failUntil := run.T0.Add(run.Options.Inputs.InjectedFailureWindow)
	for _, call := range calls {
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
			case call.T.Before(run.T0) || !call.T.Before(failUntil):
				invalid = append(invalid, fmt.Sprintf("injected 502 for head %s at %s is outside the injected-failure window %s to %s", call.SHA, call.T.Format(time.RFC3339Nano), run.T0.Format(time.RFC3339Nano), failUntil.Format(time.RFC3339Nano)))
			case isRequested && !asked.After(call.T):
				invalid = append(invalid, fmt.Sprintf("injected 502 for head %s at %s reached a listener request target, asked about since %s", call.SHA, call.T.Format(time.RFC3339Nano), asked.Format(time.RFC3339Nano)))
			}
			continue
		}
		if call.Status >= 400 && call.Route != crRouteUnmodelled {
			invalid = append(invalid, fmt.Sprintf("modelled GitHub route %s returned an unexpected %d: %s", call.Route, call.Status, call.Note))
		}
	}
	// Every actual reconcile pass line, posted with its process, its start and the window it started
	// in (crReconcilePass). Its heads_held and heads_waiting are the process's own retry waits, never
	// seeded.
	for _, l := range j.DispatchLogs {
		if l.Message != "ci reconcile pass" {
			continue
		}
		duration, err := time.ParseDuration(l.Fields["duration"])
		if err != nil || duration < 0 {
			invalid = append(invalid, fmt.Sprintf("reconcile pass line of %s at %s has no readable duration %q, so its window is not known", l.Process, l.T.Format(time.RFC3339Nano), l.Fields["duration"]))
			continue
		}
		started := l.T.Add(-duration)
		counters := map[string]int{}
		for _, key := range []string{"heads_unread", "heads", "heads_failed", "heads_waiting", "heads_held"} {
			if counters[key], err = l.count(key); err != nil {
				break
			}
		}
		if err != nil {
			invalid = append(invalid, fmt.Sprintf("reconcile pass line of %s at %s: %v, so its background state is not known", l.Process, l.T.Format(time.RFC3339Nano), err))
			continue
		}
		pass := crReconcilePass{T: l.T, Started: started, Duration: duration, Process: l.Process, Window: crWindow(l.T, run.T0, run.Kill.SignalAt, run.MeasuredEnd),
			HeadsUnread: counters["heads_unread"], Heads: counters["heads"], HeadsFailed: counters["heads_failed"],
			HeadsWaiting: counters["heads_waiting"], HeadsHeld: counters["heads_held"], Deadline: l.Fields["deadline_reached"] == "true"}
		j.ReconcileLines = append(j.ReconcileLines, pass)
		if j.ReconcilePasses == 0 {
			j.ReconcileHeldMin = pass.HeadsHeld
		}
		j.ReconcileHeldMin, j.ReconcileHeldMax = min(j.ReconcileHeldMin, pass.HeadsHeld), max(j.ReconcileHeldMax, pass.HeadsHeld)
		j.ReconcilePasses++
		w := windows[pass.Window]
		w.ReconcilePasses++
		w.HeadsHeldMax, w.HeadsWaitingMax = max(w.HeadsHeldMax, pass.HeadsHeld), max(w.HeadsWaitingMax, pass.HeadsWaiting)
	}
	for _, l := range j.ListenerLogs {
		if !strings.HasPrefix(l.Message, "checks verify gave up;") {
			continue
		}
		j.ListenerGiveUps++
		if crFakeSettledBy(history, l.Fields["sha"], l.T) {
			j.SettledHeadGiveUps++
		}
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
		if ep.Outcome == "answer_without_github_read" {
			j.VerifyAnswersUnread++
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
			// A settlement no current answer authorized makes the run INVALID (crBuildEpisodes).
			continue
		}
		j.VerifyPastBound.Total++
		j.VerifyPastBound.LongestMs = math.Max(j.VerifyPastBound.LongestMs, durationMs(ep.waited()))
		if j.Reproduction == nil {
			j.Reproduction = crReproductionOf(ep, history, kv, j.ListenerLogs)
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
		if r.Delete.Rev != 0 {
			j.LongestReadAnswerMs = math.Max(j.LongestReadAnswerMs, r.AnswerMs)
		}
		if !r.NextRequest.IsZero() {
			j.ReadsNotBeforeNext++
		}
	}
	j.Hours = crCountActualHeads(kv, &run, windows)
	if run.Mode == "baseline" {
		j.Background = crBackgroundCases(j.ReconcileLines, kv, &run)
	}
	j.Preparation = crPreparedHeads(prepared, deliveries, history, kv, &run)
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
	requiredElapsed := crMeasuredDuration + run.Options.Drain
	if run.MeasuredEnd.Sub(run.T0) != crMeasuredDuration || run.ObservationEnd.Before(run.MeasuredEnd.Add(run.Options.Drain)) || run.RealElapsedSeconds < requiredElapsed.Seconds() {
		invalid = append(invalid, "two real measured hours or final drain was truncated")
	}
	for _, w := range j.Windows {
		if w.Required && (w.VerifyRequests < 1 || w.ReadRequests < 1) {
			invalid = append(invalid, fmt.Sprintf("window %s has verify=%d read=%d; both actual listener request kinds are required", w.Name, w.VerifyRequests, w.ReadRequests))
		}
	}
	for _, c := range j.Background {
		if c.Pass == nil {
			invalid = append(invalid, fmt.Sprintf("baseline background coverage missing for the %s (%s, a pass starting from %s and before %s): no pass logged heads_held and heads_waiting above 0 with a listener verify request and read request between its start and its line, so the fixture, not production, failed", c.Case, c.Holder, c.From.Format(time.RFC3339Nano), c.Before.Format(time.RFC3339Nano)))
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
		// The negative control: the base reproduces the defect when one verify request waited past
		// the answer bound. A give-up decides nothing here, since a listener that keeps its request
		// until Dispatch answers or deletes it gives no head up for a slow answer; nor does an
		// answer with no GitHub read of its head, a fixed run's failure, which is only counted
		// here (VerifyAnswersUnread): the defect the base reproduces is the answer's wait.
		j.OK = j.VerifyPastBound.Total > 0
		j.Verdict = "BASELINE_NOT_REPRODUCED"
		if j.OK {
			j.Verdict = "BASELINE_REPRODUCED"
		} else {
			j.Reasons = append(j.Reasons, fmt.Sprintf("every verify request was answered within %s of its write (longest %.3f ms), or its episode ended unanswered sooner: the base does not reproduce the defect, so the head run must not count; report non-reproduction before any production fix", crAnswerBound, j.LongestVerifyAnswerMs))
		}
		return j, nil
	}
	j.OK = j.VerifyFailures == 0 && j.VerifyPastBound.Total == 0 && j.ReadFailures == 0 && j.ListenerGiveUps == 0
	j.Verdict = "FIXED_PASS"
	if !j.OK {
		j.Verdict = "FIXED_FAIL"
		j.Reasons = append(j.Reasons, fmt.Sprintf("verify failures=%d (answers with no GitHub read of the head=%d); verify requests past the %s answer bound=%d; read failures=%d; listener give-ups=%d (no give-up counts as a head pass)", j.VerifyFailures, j.VerifyAnswersUnread, crAnswerBound, j.VerifyPastBound.Total, j.ReadFailures, j.ListenerGiveUps))
	}
	return j, nil
}

// crColdStartBound is how soon after T0 each tested Dispatch process must have started: the
// harness starts the two at T0, one after the other, with nothing between them.
const crColdStartBound = 10 * time.Second

// crColdStart judges the run's chronology and answers it with each way it is not cold. Measured
// time starts with the two tested Dispatch processes: each starts at T0 or within
// crColdStartBound after it, and no other process runs the tested Dispatch binary at all. Before
// T0, and so with no Dispatch process: the schema, a full run's seeded rows, the observers, and
// every webhook of the listener-only preparation, one prepared head for each -prepared-heads,
// whose webhooks are the only ones before T0. No Dispatch log line comes before T0, and no
// measured arrival is scheduled before it.
func crColdStart(run *crRunRecord, prepared []crArrival, deliveries []crWebhookLine, arrivals []crArrival, dispatchLogs []crLogLine) (crChronology, []string) {
	c := crChronology{SchemaMigrated: run.Schema.MigratedAt, Seeded: run.Seeded, ObserverAttached: run.ObserverAttached, T0: run.T0}
	if run.T0.IsZero() {
		return c, []string{"no measured T0: the tested Dispatch processes were never started"}
	}
	stamp := func(t time.Time) string { return t.Format(time.RFC3339Nano) }
	var problems []string
	if c.SchemaMigrated.IsZero() || !c.SchemaMigrated.Before(run.T0) {
		problems = append(problems, "the schema was not migrated before measured T0")
	}
	if !run.Probe && (c.Seeded.IsZero() || !c.Seeded.Before(run.T0)) {
		problems = append(problems, "the head rows were not seeded before measured T0")
	}
	starts := map[string]int{}
	for _, p := range run.Processes {
		measured := p.Name == crDispatchA || p.Name == crDispatchB
		if !measured {
			if p.Binary == run.Options.Binaries.Dispatch {
				problems = append(problems, fmt.Sprintf("process %s (pid %d) ran the tested Dispatch binary from %s: only the two measured Dispatch processes may run it", p.Name, p.PID, stamp(p.Started)))
			}
			continue
		}
		starts[p.Name]++
		c.DispatchStarts = append(c.DispatchStarts, crProcessTime{Name: p.Name, At: p.Started})
		if p.Started.Before(run.T0) || p.Started.Sub(run.T0) > crColdStartBound {
			problems = append(problems, fmt.Sprintf("%s started at %s, not within %s after measured T0 %s: measured time starts with both tested Dispatch processes", p.Name, stamp(p.Started), crColdStartBound, stamp(run.T0)))
		}
	}
	for _, name := range []string{crDispatchA, crDispatchB} {
		if starts[name] != 1 {
			problems = append(problems, fmt.Sprintf("%d processes named %s started, not one", starts[name], name))
		}
	}
	for _, l := range dispatchLogs {
		if l.T.Before(run.T0) {
			problems = append(problems, fmt.Sprintf("%s logged %q at %s, before measured T0", l.Process, l.Message, stamp(l.T)))
			break
		}
	}
	preparedSHA := map[string]bool{}
	for _, a := range prepared {
		preparedSHA[a.SHA] = true
		if crHeadKind(a.Kind) != crKindPrepared {
			problems = append(problems, fmt.Sprintf("preparation head %d is of kind %q, not %q", a.Number, a.Kind, crKindPrepared))
		}
	}
	want := run.Options.Inputs.PreparedHeads
	if run.Probe {
		want = 0
	}
	if len(prepared) != want {
		problems = append(problems, fmt.Sprintf("the listener-only preparation sent %d heads, not %d", len(prepared), want))
	}
	var lateSeen, strangerSeen bool
	for _, w := range deliveries {
		if c.FirstWebhook.IsZero() || w.T.Before(c.FirstWebhook) {
			c.FirstWebhook = w.T
		}
		switch {
		case preparedSHA[w.SHA]:
			if w.Done.After(c.PreparationDone) {
				c.PreparationDone = w.Done
			}
			if !w.Done.Before(run.T0) && !lateSeen {
				lateSeen = true
				problems = append(problems, fmt.Sprintf("preparation webhook %s ended at %s, not before measured T0", w.Delivery, stamp(w.Done)))
			}
		case w.T.Before(run.T0) && !strangerSeen:
			strangerSeen = true
			problems = append(problems, fmt.Sprintf("webhook %s of head %s went at %s, before measured T0, and the head is no prepared one", w.Delivery, w.SHA, stamp(w.T)))
		}
	}
	if c.ObserverAttached.IsZero() || c.ObserverAttached.After(run.T0) || !c.FirstWebhook.IsZero() && c.ObserverAttached.After(c.FirstWebhook) {
		problems = append(problems, "the observers were not attached before the first webhook and measured T0")
	}
	for _, a := range arrivals {
		if a.Scheduled.Before(run.T0) {
			problems = append(problems, fmt.Sprintf("measured arrival %d was scheduled at %s, before measured T0", a.Number, stamp(a.Scheduled)))
			break
		}
	}
	c.Cold = len(problems) == 0
	return c, problems
}

// crPreparedHeads posts each prepared head: when its webhooks went to the listener alone, when
// GitHub finished its run with no webhook, and when the listener wrote each read request of it,
// with the window of the first.
func crPreparedHeads(prepared []crArrival, deliveries []crWebhookLine, history []crHeadEvent, kv []crKVEntry, run *crRunRecord) []crPreparedHead {
	out := make([]crPreparedHead, 0, len(prepared))
	for _, a := range prepared {
		p := crPreparedHead{Number: a.Number, SHA: a.SHA}
		for _, w := range deliveries {
			if w.SHA == a.SHA {
				p.Webhooks = append(p.Webhooks, w.T)
			}
		}
		for _, h := range history {
			if h.SHA == a.SHA && h.Event == "completed" {
				p.Completed = h.T
			}
		}
		for _, e := range kv {
			if e.Op == "put" && e.Kind == crKeyRead && crHeadSHAFromKey(e.Key) == a.SHA {
				p.ReadRequests = append(p.ReadRequests, e.T)
			}
		}
		if len(p.ReadRequests) > 0 {
			p.FirstReadRequest = crWindow(p.ReadRequests[0], run.T0, run.Kill.SignalAt, run.MeasuredEnd)
		}
		out = append(out, p)
	}
	return out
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
	stamp := func(t time.Time) string { return t.Format(time.RFC3339Nano) }
	stamps := func(ts []time.Time) string {
		out := make([]string, len(ts))
		for i, t := range ts {
			out[i] = stamp(t)
		}
		return "[" + strings.Join(out, " ") + "]"
	}
	c := j.Chronology
	fmt.Fprintf(&text, "chronology cold=%t: schema migrated %s, rows seeded %s, observers attached %s, first webhook %s, last preparation webhook done %s, measured T0 %s\n",
		c.Cold, stamp(c.SchemaMigrated), stamp(c.Seeded), stamp(c.ObserverAttached), stamp(c.FirstWebhook), stamp(c.PreparationDone), stamp(c.T0))
	for _, start := range c.DispatchStarts {
		fmt.Fprintf(&text, "dispatch process %s started %s\n", start.Name, stamp(start.At))
	}
	for _, p := range j.Preparation {
		fmt.Fprintf(&text, "prepared head %d %s: webhooks %s; finished on GitHub %s; read requests %s (first in %s)\n", p.Number, p.SHA, stamps(p.Webhooks), stamp(p.Completed), stamps(p.ReadRequests), p.FirstReadRequest)
	}
	fmt.Fprintln(&text, "window\tverify requests\tverify distinct heads\tverify episodes\tsettled\tverify failed\tread requests\tread distinct heads\tread answered\tread failed\tverify max ms\tread max ms\treconcile passes\theads_held max\theads_waiting max")
	for _, w := range j.Windows {
		fmt.Fprintf(&text, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%.3f\t%.3f\t%d\t%d\t%d\n", w.Name, w.VerifyRequests, w.VerifyDistinctHeads, w.VerifyEpisodes, w.VerifySettled, w.VerifyFailed, w.ReadRequests, w.ReadDistinctHeads, w.ReadAnswered, w.ReadFailed, w.VerifyMaxMs, w.ReadMaxMs, w.ReconcilePasses, w.HeadsHeldMax, w.HeadsWaitingMax)
	}
	for _, c := range j.Background {
		if c.Pass == nil {
			fmt.Fprintf(&text, "background pass of the %s (%s): none\n", c.Case, c.Holder)
			continue
		}
		fmt.Fprintf(&text, "background pass of the %s (%s): started %s, line %s, heads_held=%d heads_waiting=%d, listener verify requests=%d read requests=%d in the pass\n", c.Case, c.Holder, stamp(c.Pass.Started), stamp(c.Pass.T), c.Pass.HeadsHeld, c.Pass.HeadsWaiting, c.VerifyRequests, c.ReadRequests)
	}
	for _, hour := range j.Hours {
		fmt.Fprintf(&text, "measured hour %d: distinct verify-request heads=%d (chosen minimum %d), distinct read-request heads=%d\n", hour.Hour, hour.VerifyDistinctHeads, hour.MinimumVerify, hour.ReadDistinctHeads)
	}
	fmt.Fprintf(&text, "give-ups=%d; already-settled-head give-ups=%d; stale-stamp observations=%d; injected GitHub 502 answers=%d\n", j.ListenerGiveUps, j.SettledHeadGiveUps, j.StaleStamps, j.InjectedFaults)
	p := j.VerifyPastBound
	fmt.Fprintf(&text, "longest verify answer=%.3f ms; verify requests past the %s answer bound=%d (answered late=%d; unanswered when superseded=%d, when given up=%d, open at the run's end=%d; longest wait %.3f ms); verify requests unanswered at the run's end, any age=%d; verify answers with no GitHub read of the head since the request=%d\n",
		j.LongestVerifyAnswerMs, crAnswerBound, p.Total, p.Answered, p.Superseded, p.GaveUp, p.OpenAtEnd, p.LongestMs, j.VerifyUnansweredAtEnd, j.VerifyAnswersUnread)
	fmt.Fprintf(&text, "longest read answer=%.3f ms; read requests not answered before the head's next read request=%d\n", j.LongestReadAnswerMs, j.ReadsNotBeforeNext)
	fmt.Fprintf(&text, "reconcile heads_held observed min=%d max=%d over %d pass lines (process-local retry waits, not listener waiting records)\n", j.ReconcileHeldMin, j.ReconcileHeldMax, j.ReconcilePasses)
	for _, pass := range j.ReconcileLines {
		fmt.Fprintf(&text, "reconcile pass %s %s %s (started %s): heads_held=%d heads_waiting=%d heads_failed=%d heads_unread=%d heads=%d deadline_reached=%t\n", stamp(pass.T), pass.Process, pass.Window, stamp(pass.Started), pass.HeadsHeld, pass.HeadsWaiting, pass.HeadsFailed, pass.HeadsUnread, pass.Heads, pass.Deadline)
	}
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
