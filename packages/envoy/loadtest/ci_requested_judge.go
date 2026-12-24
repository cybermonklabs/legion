package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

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
	EndedAt        time.Time    `json:"ended_at"`
	PastBound      bool         `json:"past_answer_bound"`
	Problems       []string     `json:"problems,omitempty"`
}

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
	NextRequest       time.Time         `json:"next_request_before_delete"`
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

func crSkipJSONSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
		i++
	}
	return i
}

func crJSONDigits(s string, i int) int {
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return i
}

func crPlainJSONString(s string, i int) (string, int, bool) {
	if i >= len(s) || s[i] != '"' {
		return "", i, false
	}
	end := strings.IndexByte(s[i+1:], '"')
	if end < 0 {
		return "", i, false
	}
	v := s[i+1 : i+1+end]
	for j := range len(v) {
		if v[j] < 0x20 || v[j] == '\\' {
			return "", i, false
		}
	}
	return v, i + 2 + end, utf8.ValidString(v)
}

func crJSONNumberEnd(s string, i int) int {
	j := i
	if j < len(s) && s[j] == '-' {
		j++
	}
	switch {
	case j < len(s) && s[j] == '0':
		j++
	case j < len(s) && s[j] >= '1' && s[j] <= '9':
		j = crJSONDigits(s, j)
	default:
		return i
	}
	if j < len(s) && s[j] == '.' {
		if k := crJSONDigits(s, j+1); k > j+1 {
			j = k
		} else {
			return i
		}
	}
	if j < len(s) && (s[j] == 'e' || s[j] == 'E') {
		k := j + 1
		if k < len(s) && (s[k] == '+' || s[k] == '-') {
			k++
		}
		if m := crJSONDigits(s, k); m > k {
			j = m
		} else {
			return i
		}
	}
	return j
}

func crJSONScalar(s string, i int) (string, int, bool) {
	switch {
	case i >= len(s):
		return "", i, false
	case s[i] == '"':
		return crPlainJSONString(s, i)
	case strings.HasPrefix(s[i:], "true"):
		return "true", i + 4, true
	case strings.HasPrefix(s[i:], "false"):
		return "false", i + 5, true
	}
	end := crJSONNumberEnd(s, i)
	return s[i:end], end, end > i
}

func crFlatJSONFields(raw string) (map[string]string, bool) {
	fields := make(map[string]string, 16)
	i := crSkipJSONSpace(raw, 1)
	if i < len(raw) && raw[i] == '}' {
		return fields, crSkipJSONSpace(raw, i+1) == len(raw)
	}
	for {
		key, next, ok := crPlainJSONString(raw, i)
		if i = crSkipJSONSpace(raw, next); !ok || i >= len(raw) || raw[i] != ':' {
			return nil, false
		}
		value, next, ok := crJSONScalar(raw, crSkipJSONSpace(raw, i+1))
		if _, seen := fields[key]; !ok || seen {
			return nil, false
		}
		fields[key] = value
		if i = crSkipJSONSpace(raw, next); i >= len(raw) {
			return nil, false
		}
		switch raw[i] {
		case ',':
			i = crSkipJSONSpace(raw, i+1)
		case '}':
			return fields, crSkipJSONSpace(raw, i+1) == len(raw)
		default:
			return nil, false
		}
	}
}

func crJSONLogFields(raw string) (map[string]string, error) {
	if fields, ok := crFlatJSONFields(raw); ok {
		return fields, nil
	}
	var obj map[string]any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil {
		return nil, err
	}
	fields := make(map[string]string, len(obj))
	for k, value := range obj {
		fields[k] = fmt.Sprint(value)
	}
	return fields, nil
}

func crLogLineOf(path, process, raw string) (l crLogLine, timed, relevant bool, err error) {
	var fields map[string]string
	switch {
	case strings.HasPrefix(raw, "{"):
		if fields, err = crJSONLogFields(raw); err != nil {
			return l, false, false, fmt.Errorf("%s: malformed JSON log: %w", path, err)
		}
	case strings.HasPrefix(raw, "time="):
		fields = crLogFields(raw)
	default:
		return l, false, false, nil
	}
	l = crLogLine{Process: process, Message: fields["msg"], Fields: fields}
	if l.Message == "" {
		l.Message = fields["message"]
	}
	relevant = strings.HasPrefix(l.Message, "checks ") || strings.HasPrefix(l.Message, "ci verify ") || l.Message == "ci reconcile pass" || fields["lease"] == "ci-verify" || l.Message == crListenerGuardOn
	t, terr := time.Parse(time.RFC3339Nano, fields["time"])
	if terr != nil && relevant {
		return l, false, true, fmt.Errorf("%s: relevant log has no parseable time: %w", path, terr)
	}
	l.T = t.UTC()
	return l, terr == nil, relevant, nil
}

func crReadLogs(path, process string) ([]crLogLine, time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer f.Close()
	var out []crLogLine
	var last time.Time
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 64<<10), 16<<20)
	for s.Scan() {
		l, timed, relevant, err := crLogLineOf(path, process, s.Text())
		if err != nil {
			return out, last, err
		}
		if timed {
			last = l.T
		}
		if relevant {
			out = append(out, l)
		}
	}
	return out, last, s.Err()
}

func crReadJSONL[T any](path string) ([]T, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []T
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := crReadLine(r)
		if err != nil && !errors.Is(err, io.EOF) {
			return out, fmt.Errorf("%s: truncated or malformed evidence after %d values: %w", path, len(out), err)
		}
		if len(bytes.TrimSpace(line)) != 0 {
			var row T
			if err := json.Unmarshal(line, &row); err != nil {
				return out, fmt.Errorf("%s: truncated or malformed evidence after %d values: %w", path, len(out), err)
			}
			out = append(out, row)
		}
		if err != nil {
			return out, nil
		}
	}
}

func crStampAnswers(request, verified uint64, expectedStream, verifiedStream int64, episode, claim uint64) bool {
	return request > 0 && verified >= request && expectedStream != 0 && expectedStream == verifiedStream && episode == claim
}

func crWithinBound(start, answered time.Time) bool {
	return !answered.IsZero() && !answered.Before(start) && answered.Sub(start) <= crAnswerBound
}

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

var crWindowNames = []string{"preparation", "first-10m", "rest-first-hour", "10m-after-kill", "rest-second-hour", "drain"}

type crBackgroundCase struct {
	Case           string           `json:"case"`
	Holder         string           `json:"holder"`
	From           time.Time        `json:"starts_from"`
	Before         time.Time        `json:"starts_before"`
	Pass           *crReconcilePass `json:"pass,omitempty"`
	VerifyRequests int              `json:"verify_requests_in_pass"`
	ReadRequests   int              `json:"read_requests_in_pass"`
	Required       bool             `json:"required,omitempty"`
	Qualified      bool             `json:"qualified,omitempty"`
}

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

func crMeasuredHead(requestKey string) string {
	_, rest, _ := strings.Cut(requestKey, ".")
	owner, rest, _ := strings.Cut(rest, ".")
	repo, rest, _ := strings.Cut(rest, ".")
	_, sha, _ := strings.Cut(rest, ".")
	return strings.ToLower(owner + "/" + repo + "@" + sha)
}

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
	Verdict                string              `json:"verdict"`
	OK                     bool                `json:"ok"`
	Reasons                []string            `json:"reasons"`
	Version1Verdict        string              `json:"version_1_verdict,omitempty"`
	Phase                  string              `json:"phase,omitempty"`
	End                    time.Time           `json:"end"`
	Invalid                []string            `json:"invalid,omitempty"`
	FinalFailures          int                 `json:"final_failures"`
	StandingFailures       int                 `json:"standing_failures"`
	ExcludedRequests       int                 `json:"excluded_requests"`
	QualifyingVerify       int                 `json:"qualifying_verify_failures"`
	Warm                   *crJudgment         `json:"warm,omitempty"`
	Cold                   *crJudgment         `json:"cold,omitempty"`
	WarmEnd                time.Time           `json:"warm_end"`
	Retained               time.Time           `json:"retained"`
	WarmCensusSHA256       string              `json:"warm_census_sha256,omitempty"`
	ColdSignal             crColdRecord        `json:"cold_signal"`
	Replacement            crReplacementRecord `json:"replacement"`
	NoDispatch             crInterval          `json:"no_dispatch"`
	ColdHeads              *crColdHeads        `json:"achieved_distinct_cold_verify_request_heads,omitempty"`
	WorkloadInterpretation string              `json:"workload_interpretation"`
	Inputs                 []crInputLine       `json:"inputs"`
	Binaries               []crBinaryRecord    `json:"binaries"`
	Resources              map[string]string   `json:"resources"`
	T0                     time.Time           `json:"t0"`
	MeasuredEnd            time.Time           `json:"measured_end"`
	Chronology             crChronology        `json:"chronology"`
	Preparation            []crPreparedHead    `json:"preparation"`
	Kill                   crKillRecord        `json:"kill"`
	Windows                []*crWindowSummary  `json:"windows"`
	Hours                  []crHourSummary     `json:"achieved_distinct_request_heads_per_hour"`
	VerifyEpisodes         int                 `json:"verify_episodes"`
	ReadRequests           int                 `json:"read_requests"`
	VerifyFailures         int                 `json:"verify_failures"`
	ReadFailures           int                 `json:"read_failures"`
	LongestVerifyAnswerMs  float64             `json:"longest_verify_answer_ms"`
	VerifyPastBound        crPastBound         `json:"verify_requests_past_answer_bound"`
	VerifyUnansweredAtEnd  int                 `json:"verify_requests_unanswered_at_end"`
	LongestReadAnswerMs    float64             `json:"longest_read_answer_ms"`
	ReadsNotBeforeNext     int                 `json:"read_requests_not_answered_before_next_request"`
	ListenerGiveUps        int                 `json:"listener_give_ups"`
	SettledHeadGiveUps     int                 `json:"give_ups_of_heads_already_settled_on_github"`
	StaleStamps            int                 `json:"stale_verified_revision_observations"`
	GitHubAnswers          int                 `json:"github_answers"`
	GitHubNotModified      int                 `json:"github_304_answers"`
	InjectedFaults         int                 `json:"injected_github_502_answers"`
	GitHubLatencyMs        float64             `json:"injected_github_latency_ms"`
	Unmodelled             map[string]int      `json:"unmodelled_github_routes"`
	ReconcilePasses        int                 `json:"reconcile_passes"`
	ReconcileHeldMin       int                 `json:"observed_reconcile_heads_held_min"`
	ReconcileHeldMax       int                 `json:"observed_reconcile_heads_held_max"`
	ReconcileLines         []crReconcilePass   `json:"reconcile_pass_lines"`
	Background             []crBackgroundCase  `json:"background_passes,omitempty"`
	Verify                 []*crVerifyEpisode  `json:"-"`
	Reads                  []*crReadEvidence   `json:"-"`
	ListenerLogs           []crLogLine         `json:"-"`
	DispatchLogs           []crLogLine         `json:"-"`
	Reproduction           *crReproduction     `json:"-"`
	Entries                []crCensusEntry     `json:"-"`
	GiveUps                []crLogLine         `json:"-"`
}

type crPastBound struct {
	Total      int     `json:"total"`
	Answered   int     `json:"answered_late"`
	Superseded int     `json:"unanswered_superseded"`
	GaveUp     int     `json:"unanswered_gave_up"`
	OpenAtEnd  int     `json:"unanswered_open_at_end"`
	LongestMs  float64 `json:"longest_wait_ms"`
}

type crReproduction struct {
	Episode  *crVerifyEpisode `json:"episode"`
	GitHub   []crHeadEvent    `json:"github_history"`
	KV       []crKVEntry      `json:"request_and_verified_timeline"`
	Listener []crLogLine      `json:"listener_events"`
}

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

func crBuildEpisodes(kv []crKVEntry, identity int64, logs []crLogLine, notes []crNotification, from, end time.Time) ([]*crVerifyEpisode, []string) {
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
			if active == nil || active.Episode != e.Generation || !from.IsZero() && e.T.After(from) && !active.Created.After(from) {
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
	records := map[string][]*crKVEntry{}
	for i := range kv {
		if e := &kv[i]; e.Kind == crKeyRecord && e.Rec != nil {
			records[e.Key] = append(records[e.Key], e)
		}
	}
	headLogs := map[string][]*crLogLine{}
	for i := range logs {
		if head := logs[i].head(); head != "" {
			headLogs[head] = append(headLogs[head], &logs[i])
		}
	}
	notificationTimes := map[string]time.Time{}
	for _, n := range notes {
		if at, ok := notificationTimes[n.DedupeKey]; !ok || n.T.Before(at) {
			notificationTimes[n.DedupeKey] = n.T
		}
	}
	for _, ep := range episodes {
		if !from.IsZero() && !ep.Created.After(from) {
			continue
		}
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
				ep.Problems = append(ep.Problems, fmt.Sprintf("settlement %s episode %d has no matching current-revision/stream/claim answer", ep.Head, ep.Episode))
			}
			if !crWithinBound(ep.Created, ep.AcceptedAt) {
				ep.Outcome = "late_answer"
			}
			latest := ep.Requests[len(ep.Requests)-1].Rev
			if settlementRequest != latest {
				ep.Problems = append(ep.Problems, fmt.Sprintf("settlement %s episode %d names request %d, but its latest request was %d", ep.Head, ep.Episode, settlementRequest, latest))
			}
			parts := strings.Split(ep.Head, ".")
			if len(parts) == 4 {
				dedupe := "github.checks." + parts[0] + "/" + parts[1] + ".pr." + strings.TrimPrefix(parts[2], "pr") + "." + parts[3] + ".g" + strconv.FormatUint(ep.Episode, 10)
				ep.NotificationAt = notificationTimes[dedupe]
			}
			if ep.NotificationAt.IsZero() {
				ep.Problems = append(ep.Problems, fmt.Sprintf("settlement %s episode %d has no actual notification", ep.Head, ep.Episode))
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
		ep.EndedAt = limit
		if ep.AcceptedAt.IsZero() {
			ep.PastBound = ep.waited() >= crAnswerBound
		} else {
			ep.PastBound = !crWithinBound(ep.Created, ep.AcceptedAt)
		}
		problems = append(problems, ep.Problems...)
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
	switch {
	case run.View == crWarmDir:
		phase, err := crJudgeWarmView(dir)
		if err != nil {
			return nil, err
		}
		return &crJudgment{Verdict: crWarmViewVerdict, Phase: phase.Phase, End: phase.End, Warm: phase, Reasons: append([]string{
			"a warm view is the frozen warm phase of an arm, not an arm: a record without both fault events neither qualifies nor carries under Verification v28; its warm phase verdict is " + phase.Verdict,
		}, phase.Reasons...)}, nil
	case run.Version == 1:
		j, err := crJudgeV1(dir, run)
		if err != nil {
			return nil, err
		}
		return crRefuseVersion1(j), nil
	case run.Version != crEvidenceVersion:
		return &crJudgment{Verdict: "INVALID", Reasons: []string{fmt.Sprintf("unsupported evidence version %d", run.Version)}}, nil
	case run.Probe:
		return crJudgeV1(dir, run)
	}
	return crJudgeArm(dir, run)
}

const crWarmViewVerdict = "WARM_VIEW_NOT_AN_ARM"

func crRefuseVersion1(j1 *crJudgment) *crJudgment {
	j := *j1
	j.Version1Verdict, j.Verdict, j.OK = j1.Verdict, "INVALID", false
	j.Reasons = append([]string{
		"version 1 evidence has no appended cold phase: no cold event and no replacement evidence, so it neither qualifies nor carries under Verification v28",
		"the version 1 judgment was " + j1.Verdict + "; its own reasons follow",
	}, j1.Reasons...)
	return &j
}

func crJudgeV1(dir string, run crRunRecord) (*crJudgment, error) {
	ev, missing, damaged := crLoadEvidence(dir, run, false, []string{crDispatchA, crDispatchB})
	if len(damaged) > 0 {
		return nil, damaged[0].err
	}
	if len(missing) != 0 {
		return nil, &fs.PathError{Op: "open", Path: filepath.Join(dir, missing[0]), Err: fs.ErrNotExist}
	}
	invalid := slices.Clone(run.Errors)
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
	invalid = append(invalid, crUnexpectedExits(run.Processes, func(time.Time) bool { return true })...)
	c := crCensus(ev, crCensusSpec{end: run.ObservationEnd, window: func(t time.Time) string { return crWindow(t, run.T0, run.Kill.SignalAt, run.MeasuredEnd) },
		names: crWindowNames, required: crWarmRequiredWindows, holders: []string{crDispatchA, crDispatchB}, failUntil: run.T0.Add(run.Options.Inputs.InjectedFailureWindow)})
	j := c.j
	invalid = append(invalid, c.invalid...)
	invalid = append(invalid, crListenerAndLoops(ev, true, crDispatchA, crDispatchB)...)
	var problems []string
	j.Chronology, problems = crColdStart(&run, ev.prepared, ev.deliveries, ev.arrivals, ev.dispatch)
	invalid = append(invalid, problems...)
	j.Hours = crCountActualHeads(ev.kv, &run, c.windows)
	if run.Mode == "baseline" {
		j.Background = crBackgroundCases(j.ReconcileLines, ev.kv, &run)
	}
	j.Preparation = crPreparedHeads(ev.prepared, ev.deliveries, ev.history, ev.kv, &run)
	if run.Probe {
		if len(j.Verify) == 0 || !slices.ContainsFunc(j.Verify, func(ep *crVerifyEpisode) bool { return ep.Outcome == "settled" && !ep.NotificationAt.IsZero() }) {
			invalid = append(invalid, "probe did not observe one listener verify request, current answer and actual settlement notification")
		}
		j.Verdict = "PROBE_OK_NOT_A_SCENARIO_PASS"
		if len(invalid) != 0 {
			j.Verdict = "PROBE_INVALID"
		}
		j.Reasons = append(invalid, "a probe record proves the machinery only: it is never a pass or a negative control, and its exit is non-zero")
		return j, nil
	}
	requiredElapsed := crMeasuredDuration + run.Options.Drain
	if run.MeasuredEnd.Sub(run.T0) != crMeasuredDuration || run.ObservationEnd.Before(run.MeasuredEnd.Add(run.Options.Drain)) || run.RealElapsedSeconds < requiredElapsed.Seconds() {
		invalid = append(invalid, "two real measured hours or final drain was truncated")
	}
	invalid = append(invalid, crRequiredWindows(j.Windows)...)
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
		j.Reasons = append(j.Reasons, fmt.Sprintf("verify failures=%d; verify requests past the %s answer bound=%d; read failures=%d; listener give-ups=%d (no give-up counts as a head pass)", j.VerifyFailures, crAnswerBound, j.VerifyPastBound.Total, j.ReadFailures, j.ListenerGiveUps))
	}
	return j, nil
}

const crColdStartBound = 10 * time.Second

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
	if j.Cold != nil {
		if err := crWriteJSON(filepath.Join(dir, "cold-census.json"), crCensusOf(j.Cold)); err != nil {
			return err
		}
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%s\n", j.Verdict)
	fmt.Fprintln(&text, j.WorkloadInterpretation)
	for _, input := range j.Inputs {
		fmt.Fprintf(&text, "%s=%s (default %s): %s\n", input.Flag, input.Value, input.Default, input.Source)
	}
	for _, p := range []*crJudgment{j.Warm, j.Cold} {
		if p != nil {
			fmt.Fprintf(&text, "%s phase %s to %s: final failures=%d (standing %d), requests not judged=%d, qualifying verify failures=%d, INVALID reasons=%d\n",
				p.Phase, p.Verdict, p.End.Format(time.RFC3339Nano), p.FinalFailures, p.StandingFailures, p.ExcludedRequests, p.QualifyingVerify, len(p.Invalid))
		}
	}
	if j.Warm != nil {
		fmt.Fprintf(&text, "warm end W %s; warm census sha256 %s retained F %s; cold signal %s to %s pid %d, exited %s; replacement %s pid %d started %s ready %s; no Dispatch from %s until %s\n",
			j.WarmEnd.Format(time.RFC3339Nano), j.WarmCensusSHA256, j.Retained.Format(time.RFC3339Nano), j.ColdSignal.SignalAt.Format(time.RFC3339Nano), j.ColdSignal.Name, j.ColdSignal.PID,
			j.ColdSignal.ExitedAt.Format(time.RFC3339Nano), j.Replacement.Name, j.Replacement.PID, j.Replacement.Started.Format(time.RFC3339Nano), j.Replacement.Ready.Format(time.RFC3339Nano),
			j.NoDispatch.From.Format(time.RFC3339Nano), j.NoDispatch.Until.Format(time.RFC3339Nano))
	}
	if j.ColdHeads != nil {
		fmt.Fprintf(&text, "appended half-hour from %s: distinct new verify-request heads=%d (minimum %d)\n", j.ColdHeads.From.Format(time.RFC3339Nano), j.ColdHeads.DistinctNewVerifyHeads, j.ColdHeads.Minimum)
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
	fmt.Fprintf(&text, "longest verify answer=%.3f ms; verify requests past the %s answer bound=%d (answered late=%d; unanswered when superseded=%d, when given up=%d, open at the run's end=%d; longest wait %.3f ms); verify requests unanswered at the run's end, any age=%d\n",
		j.LongestVerifyAnswerMs, crAnswerBound, p.Total, p.Answered, p.Superseded, p.GaveUp, p.OpenAtEnd, p.LongestMs, j.VerifyUnansweredAtEnd)
	fmt.Fprintf(&text, "longest read answer=%.3f ms; read requests not answered before the head's next read request=%d\n", j.LongestReadAnswerMs, j.ReadsNotBeforeNext)
	fmt.Fprintf(&text, "reconcile heads_held observed min=%d max=%d over %d pass lines (process-local retry waits, not listener waiting records)\n", j.ReconcileHeldMin, j.ReconcileHeldMax, j.ReconcilePasses)
	for _, pass := range j.ReconcileLines {
		fmt.Fprintf(&text, "reconcile pass %s %s %s (started %s): heads_held=%d heads_waiting=%d heads_failed=%d heads_unread=%d heads=%d deadline_reached=%t\n", stamp(pass.T), pass.Process, pass.Window, stamp(pass.Started), pass.HeadsHeld, pass.HeadsWaiting, pass.HeadsFailed, pass.HeadsUnread, pass.Heads, pass.Deadline)
	}
	for _, reason := range j.Reasons {
		fmt.Fprintln(&text, reason)
	}
	return crWriteAtomic(filepath.Join(dir, "summary.txt"), []byte(text.String()))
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
	fmt.Println(j.Verdict)
	if j.Verdict == crWarmViewVerdict {
		return fmt.Errorf("%s: %s is a warm view, whose frozen summary.json the judge leaves as the harness wrote it; its warm phase verdict is %s, and the arm is judged from the run's own directory", j.Verdict, *dir, j.Warm.Verdict)
	}
	if err := crSaveJudgment(*dir, j); err != nil {
		return err
	}
	if !j.OK {
		return fmt.Errorf("%s; see %s/summary.json", j.Verdict, *dir)
	}
	return nil
}
