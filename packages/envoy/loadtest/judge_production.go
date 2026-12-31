package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

const liveSessionsDefinition = "a session that wrote an event in the 24 hours before the snapshot (a distinct actor id of the events whose actor is a session;" +
	" on the copy, those 24 hours moved by its time shift); a session that only polls and writes no event is not counted"

type reportProduction struct {
	AtSnapshot reportAtSnapshot `json:"at_snapshot"`
	Peak       reportPeak       `json:"peak"`
}

type reportAtSnapshot struct {
	Snapshot      *time.Time           `json:"snapshot,omitempty"`
	SnapshotField string               `json:"snapshot_field,omitempty"`
	Issues        *reportSnapshotCount `json:"issues,omitempty"`
	Events        *reportSnapshotCount `json:"events,omitempty"`
	LiveSessions  *reportSnapshotCount `json:"live_sessions,omitempty"`
	Reason        string               `json:"reason,omitempty"`
}

type reportSnapshotCount struct {
	Source     *int64        `json:"source,omitempty"`
	Copy       *int64        `json:"copy,omitempty"`
	Multiple   *float64      `json:"multiple,omitempty"`
	Window     *reportWindow `json:"window,omitempty"`
	CopyWindow *reportWindow `json:"copy_window,omitempty"`
	Definition string        `json:"definition,omitempty"`
	Unread     string        `json:"unread,omitempty"`
}

type reportPeak struct {
	Hour               *time.Time `json:"hour,omitempty"`
	Source             string     `json:"source,omitempty"`
	PickedBy           string     `json:"picked_by,omitempty"`
	Requests           *int64     `json:"requests,omitempty"`
	PerSecond          *float64   `json:"per_second,omitempty"`
	RunPerSecond       *float64   `json:"run_per_second,omitempty"`
	RunWindowSeconds   *float64   `json:"run_window_s,omitempty"`
	RateMultiple       *float64   `json:"rate_multiple,omitempty"`
	ListenerPeak       *float64   `json:"listener_peak,omitempty"`
	ListenerMean       *float64   `json:"listener_mean,omitempty"`
	ListenerDefinition string     `json:"listener_definition,omitempty"`
	RunSessions        *int64     `json:"run_sessions,omitempty"`
	SessionsMultiple   *float64   `json:"sessions_multiple,omitempty"`
	RunUnread          []string   `json:"run_unread,omitempty"`
	Reason             string     `json:"reason,omitempty"`
}

func productionAtSnapshot(c *copyFacts) reportAtSnapshot {
	switch {
	case c == nil:
		return reportAtSnapshot{Reason: "the step holds no " + copyRecordFile}
	case c.SourceKind == copySourceSeed:
		return reportAtSnapshot{Reason: "the copy is of a seed, which holds no dump of production"}
	}
	out := reportAtSnapshot{Issues: kindAtSnapshot(c.Issues, copyKindIssues), Events: kindAtSnapshot(c.Events, copyKindEvents)}
	switch {
	case c.SnapshotTime != nil:
		out.Snapshot, out.SnapshotField = c.SnapshotTime, "source.snapshot_time"
	case c.RecoveryPoint != nil:
		out.Snapshot, out.SnapshotField = c.RecoveryPoint, "clone.recovery_point"
	}
	if ls := c.LiveSessions; ls != nil {
		out.LiveSessions = countBesideCopy(ls.Clone.Count, ls.Copy.Count)
		out.LiveSessions.Window = &reportWindow{From: ls.Clone.From, To: ls.Clone.To}
		out.LiveSessions.CopyWindow = &reportWindow{From: ls.Copy.From, To: ls.Copy.To}
		out.LiveSessions.Definition = liveSessionsDefinition
	} else {
		out.LiveSessions = &reportSnapshotCount{Unread: copyRecordFile + " from before the count"}
	}
	return out
}

func kindAtSnapshot(k *copyKindCount, kind string) *reportSnapshotCount {
	if k == nil {
		return &reportSnapshotCount{Unread: copyRecordFile + "'s kinds count no " + kind}
	}
	return countBesideCopy(k.Clone, k.Copy)
}

func countBesideCopy(source, cp int64) *reportSnapshotCount {
	return &reportSnapshotCount{Source: &source, Copy: &cp, Multiple: multipleOf(float64(cp), float64(source))}
}

func multipleOf(v, of float64) *float64 {
	if of <= 0 {
		return nil
	}
	m, _ := twoSignificant(v / of)
	return &m
}

func productionPeakLine(p *productionPeak, load *loadFacts) reportPeak {
	if p == nil {
		return reportPeak{Reason: "the step holds no " + productionPeakFile + " (loadgen production-peak, cluster.sh --production-peak)"}
	}
	b, s := p.Busiest, p.Sessions
	out := reportPeak{Hour: &b.Hour, Source: p.Source, PickedBy: b.PickedBy, Requests: &b.Requests, PerSecond: &b.PerSecond,
		ListenerPeak: &s.Peak, ListenerMean: &s.Mean, ListenerDefinition: s.Definition}
	switch {
	case load == nil:
		out.RunUnread = append(out.RunUnread, summaryFileName+" holds no mix, so the run's rate and live sessions are not known")
		return out
	case load.WindowSeconds <= 0:
		out.RunUnread = append(out.RunUnread, "the run names no measured window, so its rate is not known")
	default:
		rate := float64(load.Sent) / load.WindowSeconds
		out.RunPerSecond, out.RunWindowSeconds, out.RateMultiple = &rate, &load.WindowSeconds, multipleOf(rate, b.PerSecond)
	}
	if load.SessionsHeld == nil {
		out.RunUnread = append(out.RunUnread, load.SessionsHeldReason)
	} else {
		out.RunSessions, out.SessionsMultiple = load.SessionsHeld, multipleOf(float64(*load.SessionsHeld), s.Peak)
	}
	return out
}

func twoSignificant(v float64) (float64, string) {
	e := strconv.FormatFloat(v, 'e', 1, 64)
	r, _ := strconv.ParseFloat(e, 64)
	exp, _ := strconv.Atoi(e[strings.IndexByte(e, 'e')+1:])
	return r, strconv.FormatFloat(r, 'f', max(1-exp, 0), 64)
}

func renderProductionMarkdown(b *strings.Builder, p reportProduction) {
	renderAtSnapshotMarkdown(b, p.AtSnapshot)
	renderPeakMarkdown(b, p.Peak, p.AtSnapshot.LiveSessions)
}

func renderAtSnapshotMarkdown(b *strings.Builder, a reportAtSnapshot) {
	if a.Reason != "" {
		fmt.Fprintf(b, "Production at the snapshot: none; %s.\n\n", a.Reason)
		return
	}
	snapshot := copyRecordFile + " names neither source.snapshot_time nor clone.recovery_point"
	if a.Snapshot != nil {
		snapshot = a.Snapshot.UTC().Format(time.RFC3339) + ", " + copyRecordFile + " " + a.SnapshotField
	}
	fmt.Fprintf(b, "Production at the snapshot (%s), reported and deciding nothing: issues %s; events %s; live sessions %s. A live session is %s.\n\n",
		snapshot, countBesideCopyText(a.Issues), countBesideCopyText(a.Events), countBesideCopyText(a.LiveSessions), liveSessionsDefinition)
}

func renderPeakMarkdown(b *strings.Builder, p reportPeak, eventSessions *reportSnapshotCount) {
	if p.Reason != "" {
		fmt.Fprintf(b, "Production's busiest hour: not given; %s.\n\n", p.Reason)
		return
	}
	unread := strings.Join(p.RunUnread, "; ")
	rate := "the run's rate is not known: " + unread
	if p.RunPerSecond != nil {
		rate = fmt.Sprintf("the run sent %.1f a second over its %.0f s window, %s that", *p.RunPerSecond, *p.RunWindowSeconds, timesText(p.RateMultiple))
	}
	sessions := "the run's live sessions are not known: " + unread
	if p.RunSessions != nil {
		sessions = fmt.Sprintf("the run's listener held %d at the window's end (%s sessions.active_at_window_end), %s that", *p.RunSessions, summaryFileName, timesText(p.SessionsMultiple))
	}
	beside := ""
	if eventSessions != nil && eventSessions.Source != nil {
		beside = fmt.Sprintf(", beside the %d that wrote an event in the 24 hours before the snapshot", *eventSessions.Source)
	}
	fmt.Fprintf(b, "Production's busiest hour, reported and deciding nothing: %s of the 24 hours before the snapshot, %.1f requests a second (source %s: %s); %s. "+
		"The listener's peak live sessions over those hours: %g (mean %.1f), %s%s; %s.\n\n",
		p.Hour.UTC().Format(productionHourLayout), *p.PerSecond, p.Source, p.PickedBy, rate, *p.ListenerPeak, *p.ListenerMean, p.ListenerDefinition, beside, sessions)
}

func timesText(m *float64) string {
	if m == nil {
		return "no multiple of 0"
	}
	_, s := twoSignificant(*m)
	return s + "×"
}

func countBesideCopyText(c *reportSnapshotCount) string {
	if c.Unread != "" {
		return "not counted (" + c.Unread + ")"
	}
	return fmt.Sprintf("%d, the copy %d (%s)", *c.Source, *c.Copy, timesText(c.Multiple))
}
