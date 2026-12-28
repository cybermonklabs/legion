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
	out := &reportSnapshotCount{Source: &source, Copy: &cp}
	if source > 0 {
		m, _ := twoSignificant(float64(cp) / float64(source))
		out.Multiple = &m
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
	a := p.AtSnapshot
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

func countBesideCopyText(c *reportSnapshotCount) string {
	switch {
	case c.Unread != "":
		return "not counted (" + c.Unread + ")"
	case c.Multiple == nil:
		return fmt.Sprintf("%d, the copy %d (no multiple of 0)", *c.Source, *c.Copy)
	}
	_, m := twoSignificant(*c.Multiple)
	return fmt.Sprintf("%d, the copy %d (%s×)", *c.Source, *c.Copy, m)
}
