package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	measureLoadSendingSessions     = "load.sending_sessions"
	measureLoadBusiestSessionShare = "load.busiest_session_share"
	measureLoadWithoutSessionShare = "load.requests_without_session_share"

	sessionSpreadFlag    = "session-spread"
	sendingSessionsFloor = 0.9
	busiestSessionFactor = 2
)

type sendingSessionsReading struct {
	Requests       int64  `json:"requests"`
	WithoutSession int64  `json:"without_session"`
	Sessions       int    `json:"sessions"`
	Busiest        int64  `json:"busiest"`
	Minutes        int    `json:"minutes"`
	MiddleMinute   int64  `json:"middle_minute"`
	LowestMinute   int64  `json:"lowest_minute"`
	HighestMinute  int64  `json:"highest_minute"`
	Unmeasured     string `json:"unmeasured,omitempty"`
}

type sessionTally struct {
	requests, withoutSession int64
	bySession                map[string]int64
	byMinute                 map[int64]map[string]bool
}

func (t *sessionTally) add(line requestLine) {
	t.requests++
	if line.CallerKind != accesslog.KindSession {
		t.withoutSession++
		return
	}
	if t.bySession == nil {
		t.bySession, t.byMinute = map[string]int64{}, map[int64]map[string]bool{}
	}
	t.bySession[line.Caller]++
	minute := line.At.Truncate(time.Minute).Unix()
	if t.byMinute[minute] == nil {
		t.byMinute[minute] = map[string]bool{}
	}
	t.byMinute[minute][line.Caller] = true
}

func (t *sessionTally) reading(window reportWindow) *sendingSessionsReading {
	r := &sendingSessionsReading{Requests: t.requests, WithoutSession: t.withoutSession, Sessions: len(t.bySession)}
	for _, n := range t.bySession {
		r.Busiest = max(r.Busiest, n)
	}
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

type sessionSpread struct {
	Hour              time.Time        `json:"hour"`
	SessionsThatSent  int              `json:"sessions_that_sent"`
	Requests          int64            `json:"requests"`
	ByCallerKind      map[string]int64 `json:"by_caller_kind"`
	RequestsBySession []int64          `json:"requests_by_session"`
}

func readSessionSpread(path string, plan *mixPlanFile) (*sessionSpread, error) {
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
	if a := plan.Doc.Agents; a != nil && !a.Hour.Equal(s.Hour) {
		return nil, fmt.Errorf("-%s %s is of the hour from %s, and the load is of the hour from %s", sessionSpreadFlag, filepath.Base(path),
			s.Hour.UTC().Format(time.RFC3339), a.Hour.UTC().Format(time.RFC3339))
	}
	return &s, nil
}

func (s *sessionSpread) busiestShare() float64 {
	var busiest int64
	for _, n := range s.RequestsBySession {
		busiest = max(busiest, n)
	}
	return float64(busiest) / float64(s.Requests)
}

func (s *sessionSpread) withoutSessionShare() float64 {
	return 1 - float64(s.ByCallerKind[accesslog.KindSession])/float64(s.Requests)
}

func (in judgeInput) sendingSessionMeasures() []measure {
	r, production := in.SendingSessions, in.SessionSpread
	why := judgeInputFile + " does not hold the sessions that sent the window's requests (sending_sessions)"
	if r != nil {
		why = r.Unmeasured
	}
	if why != "" {
		sessions, busiest := unmeasuredDiagnostic(measureLoadSendingSessions, unitSessions, why), unmeasuredDiagnostic(measureLoadBusiestSessionShare, unitRatio, why)
		sessions.Gated, busiest.Gated = production != nil, production != nil
		return []measure{sessions, busiest, unmeasuredDiagnostic(measureLoadWithoutSessionShare, unitRatio, why)}
	}
	sessions := diagnostic(measureLoadSendingSessions, float64(r.Sessions), unitSessions)
	busiest := diagnostic(measureLoadBusiestSessionShare, float64(r.Busiest)/float64(r.Requests), unitRatio)
	without := diagnostic(measureLoadWithoutSessionShare, float64(r.WithoutSession)/float64(r.Requests), unitRatio)
	besideSessions := "the judge was given no -" + sessionSpreadFlag + ", the file of production's sessions in the replayed hour, so the line has no limit"
	besideBusiest, besideWithout := besideSessions, besideSessions
	if production != nil {
		multiple, hour := in.Load.SessionMultiple, production.Hour.UTC().Format(time.RFC3339)
		floor := sendingSessionsFloor * float64(production.SessionsThatSent) * multiple
		sessions.Limit, sessions.Comparison, sessions.Gated = &floor, compareAtLeast, true
		if *sessions.Value < floor {
			sessions.State = measureFail
		}
		busiest = atMostMeasure(measureLoadBusiestSessionShare, *busiest.Value, busiestSessionFactor*production.busiestShare()/multiple, unitRatio)
		besideSessions = fmt.Sprintf("in production's hour from %s %d sessions sent one, and the load has %g times its sessions: at least %g%% of that", hour, production.SessionsThatSent, multiple, 100*sendingSessionsFloor)
		besideBusiest = fmt.Sprintf("in production's hour from %s the busiest sent %.1f%%, and the load has %g times its sessions: at most %d times that share divided by %[3]g", hour, 100*production.busiestShare(), multiple, busiestSessionFactor)
		besideWithout = fmt.Sprintf("in production's hour from %s the share was %.1f%%", hour, 100*production.withoutSessionShare())
	}
	sessions.Reason = fmt.Sprintf("different sessions that sent a request in the window; %d in the middle one of its %d whole clock minutes, %d in the lowest and %d in the highest; %s",
		r.MiddleMinute, r.Minutes, r.LowestMinute, r.HighestMinute, besideSessions)
	busiest.Reason = fmt.Sprintf("one session sent %d of the window's %d requests; %s", r.Busiest, r.Requests, besideBusiest)
	without.Reason = fmt.Sprintf("%d of the window's %d requests came from no session, but from a user, a token, a service or an anonymous caller; %s", r.WithoutSession, r.Requests, besideWithout)
	return []measure{sessions, busiest, without}
}
