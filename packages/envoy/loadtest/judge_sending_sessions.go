package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	measureLoadSendingSessions     = "load.sending_sessions"
	measureLoadBusiestSessionShare = "load.busiest_session_share"
	measureLoadBusiestAtStart      = "load.busiest_session_share_at_start"
	measureLoadWithoutSessionShare = "load.requests_without_session_share"

	sessionSpreadFlag       = "session-spread"
	sessionsFloorFlag       = "sessions-floor"
	busiestSessionLimitFlag = "busiest-session-limit"

	loadStartLength = 10 * time.Minute
)

type sendingSessionsReading struct {
	Requests       int64             `json:"requests"`
	WithoutSession int64             `json:"without_session"`
	Sessions       int               `json:"sessions"`
	Busiest        int64             `json:"busiest"`
	Minutes        int               `json:"minutes"`
	MiddleMinute   int64             `json:"middle_minute"`
	LowestMinute   int64             `json:"lowest_minute"`
	HighestMinute  int64             `json:"highest_minute"`
	AtStart        *loadStartReading `json:"at_start,omitempty"`
	Unmeasured     string            `json:"unmeasured,omitempty"`
}

// loadStartReading is of the replay's own requests in the first ten minutes of its load, which begins at
// the first of them, in the warm-up.
type loadStartReading struct {
	From     time.Time `json:"from"`
	Requests int64     `json:"requests"`
	Sessions int       `json:"sessions"`
	Busiest  int64     `json:"busiest"`
}

const noSession = -1

type sessionTally struct {
	requests, withoutSession int64
	ids                      map[string]int
	bySession                map[int]int64
	byMinute                 map[int64]map[int]bool
	began                    time.Time
	start                    []startRequest
}

type startRequest struct {
	at      time.Time
	session int
}

// session numbers a line's session, so that the tally keeps one copy of its name and no line's text.
func (t *sessionTally) session(line requestLine) int {
	if line.CallerKind != accesslog.KindSession {
		return noSession
	}
	id, known := t.ids[line.Caller]
	if !known {
		if t.ids == nil {
			t.ids = map[string]int{}
		}
		id = len(t.ids)
		t.ids[strings.Clone(line.Caller)] = id
	}
	return id
}

// addStart takes the lines of each pod's log in turn, so a later pod can still show an earlier start.
func (t *sessionTally) addStart(line requestLine) {
	if agent, _, _ := strings.Cut(line.UserAgent, "/"); agent != mixReplayAgent {
		return
	}
	if t.began.IsZero() || line.At.Before(t.began) {
		t.began = line.At
	}
	if line.At.Before(t.began.Add(loadStartLength)) {
		t.start = append(t.start, startRequest{line.At, t.session(line)})
	}
}

func (t *sessionTally) add(line requestLine) {
	t.requests++
	id := t.session(line)
	if id == noSession {
		t.withoutSession++
		return
	}
	if t.bySession == nil {
		t.bySession, t.byMinute = map[int]int64{}, map[int64]map[int]bool{}
	}
	t.bySession[id]++
	minute := line.At.Truncate(time.Minute).Unix()
	if t.byMinute[minute] == nil {
		t.byMinute[minute] = map[int]bool{}
	}
	t.byMinute[minute][id] = true
}

func (t *sessionTally) reading(window reportWindow) *sendingSessionsReading {
	r := &sendingSessionsReading{Requests: t.requests, WithoutSession: t.withoutSession, Sessions: len(t.bySession), Busiest: busiestOf(t.bySession), AtStart: t.atStart()}
	from := window.From.Truncate(time.Minute)
	if from.Before(window.From) {
		from = from.Add(time.Minute)
	}
	var minutes []int64
	for ; !from.Add(time.Minute).After(window.To); from = from.Add(time.Minute) {
		minutes = append(minutes, int64(len(t.byMinute[from.Unix()])))
	}
	if r.Minutes = len(minutes); r.Minutes > 0 {
		r.MiddleMinute = quantileInt(minutes, 0.5)
		r.LowestMinute, r.HighestMinute = minutes[0], minutes[len(minutes)-1]
	}
	return r
}

func (t *sessionTally) atStart() *loadStartReading {
	if t.began.IsZero() {
		return nil
	}
	r, bySession := &loadStartReading{From: t.began}, map[int]int64{}
	for _, sent := range t.start {
		if !sent.at.Before(t.began.Add(loadStartLength)) {
			continue
		}
		r.Requests++
		if sent.session != noSession {
			bySession[sent.session]++
		}
	}
	r.Sessions, r.Busiest = len(bySession), busiestOf(bySession)
	return r
}

func busiestOf(bySession map[int]int64) int64 {
	var busiest int64
	for _, n := range bySession {
		busiest = max(busiest, n)
	}
	return busiest
}

// sessionLimits is what the judge holds the load's sessions to. A limit of 0 was not given, and its line
// is reported alone. Production is the replayed hour's own numbers, which the reasons give beside the run's.
type sessionLimits struct {
	Floor      int
	Busiest    float64
	Production *sessionSpread
}

func (l sessionLimits) check() error {
	switch {
	case l.Floor < 0:
		return fmt.Errorf("-%s %d is no number of sessions", sessionsFloorFlag, l.Floor)
	case !(l.Busiest >= 0 && l.Busiest <= 1):
		return fmt.Errorf("-%s %g is no share from 0 to 1: 2.2%% is 0.022", busiestSessionLimitFlag, l.Busiest)
	}
	return nil
}

type sessionSpread struct {
	Hour              time.Time        `json:"hour"`
	SessionsThatSent  int              `json:"sessions_that_sent"`
	Requests          int64            `json:"requests"`
	ByCallerKind      map[string]int64 `json:"by_caller_kind"`
	RequestsBySession []int64          `json:"requests_by_session"`
}

// readSessionSpread refuses a file of another hour than the load's, where that hour is given.
func readSessionSpread(path string, loadHour time.Time) (*sessionSpread, error) {
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-%s: %w", sessionSpreadFlag, err)
	}
	var s sessionSpread
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("-%s %s: %w", sessionSpreadFlag, filepath.Base(path), err)
	}
	if s.Hour.IsZero() || s.Requests <= 0 || s.SessionsThatSent <= 0 || len(s.RequestsBySession) != s.SessionsThatSent {
		return nil, fmt.Errorf("-%s %s does not hold an hour with its requests and the requests of each of its sessions_that_sent", sessionSpreadFlag, filepath.Base(path))
	}
	if !loadHour.IsZero() && !loadHour.Equal(s.Hour) {
		return nil, fmt.Errorf("-%s %s is of the hour from %s, and the load is of the hour from %s", sessionSpreadFlag, filepath.Base(path),
			s.Hour.UTC().Format(time.RFC3339), loadHour.UTC().Format(time.RFC3339))
	}
	return &s, nil
}

func (s *sessionSpread) busiestShare() float64 {
	return float64(slices.Max(s.RequestsBySession)) / float64(s.Requests)
}

func (s *sessionSpread) withoutSessionShare() float64 {
	return 1 - float64(s.ByCallerKind[accesslog.KindSession])/float64(s.Requests)
}

func (in judgeInput) sendingSessionMeasures() []measure {
	r, limits := in.SendingSessions, in.SessionLimits
	unread := judgeInputFile + " does not hold the sessions that sent the window's requests (sending_sessions)"
	if r != nil {
		unread = r.Unmeasured
	}
	line := func(id, unit, unread string, value func() float64, comparison measureComparison, limit float64, reason func() string) measure {
		m := unmeasuredDiagnostic(id, unit, unread)
		if unread == "" {
			m = diagnostic(id, value(), unit)
			m.Reason = reason()
		}
		if limit > 0 {
			m.Limit, m.Comparison, m.Gated = &limit, comparison, true
			if m.Value != nil && (comparison == compareAtLeast && *m.Value < limit || comparison == compareAtMost && *m.Value > limit) {
				m.State = measureFail
			}
		}
		return m
	}
	beside := func(production func(*sessionSpread) string) string {
		if limits.Production == nil {
			return "the judge was given no -" + sessionSpreadFlag + ", the file of production's sessions in the replayed hour"
		}
		return "in production's hour from " + limits.Production.Hour.UTC().Format(time.RFC3339) + " " + production(limits.Production)
	}
	busiest := func(s *sessionSpread) string { return fmt.Sprintf("the busiest sent %.1f%%", 100*s.busiestShare()) }
	atStart := unread
	if atStart == "" && r.AtStart == nil {
		atStart = "the Dispatch pods' logs hold no request of the replay, by its User-Agent " + mixReplayAgent
	}
	return []measure{
		line(measureLoadSendingSessions, unitSessions, unread, func() float64 { return float64(r.Sessions) }, compareAtLeast, float64(limits.Floor), func() string {
			return fmt.Sprintf("different sessions that sent a request in the window; %d in the middle one of its %d whole clock minutes, %d in the lowest and %d in the highest; %s",
				r.MiddleMinute, r.Minutes, r.LowestMinute, r.HighestMinute, beside(func(s *sessionSpread) string { return fmt.Sprintf("%d sessions sent one", s.SessionsThatSent) }))
		}),
		line(measureLoadBusiestAtStart, unitRatio, atStart, func() float64 { return float64(r.AtStart.Busiest) / float64(r.AtStart.Requests) }, compareAtMost, limits.Busiest, func() string {
			return fmt.Sprintf("one of %d sessions sent %d of the replay's %d requests in the %g minutes from its first, at %s; %s", r.AtStart.Sessions, r.AtStart.Busiest, r.AtStart.Requests,
				loadStartLength.Minutes(), r.AtStart.From.UTC().Format(time.RFC3339), beside(busiest))
		}),
		line(measureLoadBusiestSessionShare, unitRatio, unread, func() float64 { return float64(r.Busiest) / float64(r.Requests) }, compareAtMost, limits.Busiest, func() string {
			return fmt.Sprintf("one session sent %d of the window's %d requests; %s", r.Busiest, r.Requests, beside(busiest))
		}),
		line(measureLoadWithoutSessionShare, unitRatio, unread, func() float64 { return float64(r.WithoutSession) / float64(r.Requests) }, compareAtMost, 0, func() string {
			return fmt.Sprintf("%d of the window's %d requests came from no session, but from a user, a token, a service or an anonymous caller; %s", r.WithoutSession, r.Requests,
				beside(func(s *sessionSpread) string { return fmt.Sprintf("the share was %.1f%%", 100*s.withoutSessionShare()) }))
		}),
	}
}
