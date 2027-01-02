package main

import (
	"cmp"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	measureCopySnapshotToBuild   = "copy.snapshot_to_build_hours"
	measureRunReadyToStart       = "run.ready_to_start_hours"
	measureRunWarmup             = "run.warmup_minutes"
	measureLoadRateMultiple      = "load.rate_multiple"
	measureLoadShare             = "load.share"
	measureLoadOneProject        = "load.one_project"
	measureLoadSentOverOffered   = "load.sent_over_offered"
	measureLoadWebhooksMissed    = "load.webhooks_window_missed"
	measureLoadWebhooksSent      = "load.webhooks_sent_over_planned"
	measureLoadWebhooksRate      = "load.webhooks_planned_rate"
	measureLoadLiveSessions      = "load.live_sessions"
	measureLoadSessionsScheduled = "load.live_sessions_over_scheduled"
	measureLoadSessionsOff       = "load.live_sessions_off_schedule"
	measureLoadRegistered        = "load.registered_sessions"
	measureLoadRegisteredOff     = "load.registered_sessions_off_schedule"
	floorsTenfold                = "tenfold"
	tenfoldSentOverOffered       = 0.95
	tenfoldWebhooksSent          = 0.95
	tenfoldWebhooksMultiple      = 10
	tenfoldLiveSessions          = 22890
	tenfoldRegisteredSessions    = 2289
	tenfoldSessionsOffSchedule   = 0.05
	tenfoldSessionsOverScheduled = 0.95
	tenfoldWarmupMinutes         = 30
	unitHours                    = "h"
	unitMinutes                  = "min"
	unitSessions                 = "sessions"
	unitMultiple                 = "multiple"
	unitDeliveriesPerSecond      = "deliveries/s"
	floorsReportedReason         = "reported; held to its limit under loadgen judge -floors tenfold"
)

type loadFacts struct {
	RunStart            time.Time          `json:"run_start"`
	WarmupS             float64            `json:"warmup_s"`
	Offered             int64              `json:"offered"`
	Sent                int64              `json:"sent"`
	WindowSeconds       float64            `json:"window_s"`
	MixSHA256           string             `json:"mix_sha256"`
	MixChanges          []string           `json:"mix_changes,omitempty"`
	OneProject          string             `json:"one_project,omitempty"`
	LeftOut             []mixLeftOut       `json:"left_out,omitempty"`
	RateMultiple        float64            `json:"rate_multiple"`
	Share               float64            `json:"share,omitempty"`
	SessionMultiple     float64            `json:"session_multiple"`
	MixHour             string             `json:"mix_hour,omitempty"`
	BusiestHour         int                `json:"busiest_hour"`
	SessionsHeld        *int64             `json:"sessions_held,omitempty"`
	SessionsHeldReason  string             `json:"sessions_held_reason,omitempty"`
	SessionsScheduled   int                `json:"sessions_scheduled"`
	RegisteredScheduled int                `json:"registered_scheduled,omitempty"`
	SessionsListed      *listedSessions    `json:"sessions_listed,omitempty"`
	Subscribers         *int64             `json:"subscribers,omitempty"`
	SubscribersReason   string             `json:"subscribers_reason,omitempty"`
	SocketsMean         map[string]float64 `json:"sockets_mean,omitempty"`
	NotServed           []addressNotServed `json:"not_served"`
	Addresses           []mixAddressMoved  `json:"addresses,omitempty"`
}

type loadLine func(id, unit string, comparison measureComparison, limit float64, value *float64, reason string) measure

func prSubscribersHeld(rec prSubscribersRecord, we time.Time) (*int64, string) {
	n := len(rec.Sessions)
	switch {
	case rec.Ended == nil || rec.Delivery == nil:
		return nil, fmt.Sprintf("%s holds no end of loadgen pr-subscribers, so it says nothing of its %d sessions at the window's end", prSubscribersFile, n)
	case rec.Ended.Before(we):
		return nil, fmt.Sprintf("loadgen pr-subscribers ended at %s, before the window's end at %s (%s)", rec.Ended.UTC().Format(time.RFC3339), we.UTC().Format(time.RFC3339), prSubscribersFile)
	case rec.HeartbeatErrors > 0:
		return nil, fmt.Sprintf("the listener refused %d of loadgen pr-subscribers' heartbeats, so %s cannot say how many of its %d sessions it held at the window's end", rec.HeartbeatErrors, prSubscribersFile, n)
	case rec.Delivery.ConsumerSessions != n:
		return nil, fmt.Sprintf("%s has %d of its %d sessions on consumer delivery at their last registration, so it cannot say how many the listener held at the window's end", prSubscribersFile, rec.Delivery.ConsumerSessions, n)
	}
	return new(int64(n)), ""
}

func shareVerdict(share float64) string {
	if share <= 0 || share >= 1 {
		return ""
	}
	return fmt.Sprintf("a share of %g of the load: this decides nothing about the run at ten times", share)
}

func oneProjectVerdict(project string) string {
	return fmt.Sprintf("extra requests to the one project %s: this decides nothing about the run at ten times", project)
}

func (run reportRun) loadVerdicts() []string {
	var verdicts []string
	if verdict := shareVerdict(run.Multiples.Share); verdict != "" {
		verdicts = append(verdicts, verdict)
	}
	if run.OneProject != nil {
		verdicts = append(verdicts, oneProjectVerdict(run.OneProject.Project))
	}
	if run.SearchHeader.Name != "" {
		verdicts = append(verdicts, searchHeaderVerdict(run.SearchHeader))
	}
	if s := run.Schedule; s.atMeanRate() {
		verdicts = append(verdicts, "a step after the measured hour, "+s.MeanRate+": it decides nothing about that hour")
	}
	return verdicts
}

func (in judgeInput) oneProjectMeasures(line loadLine) []measure {
	if in.Load.OneProject == "" {
		return nil
	}
	m := line(measureLoadOneProject, unitCount, compareAtMost, 0, nil, "")
	m.Gated, m.Reason = true, oneProjectVerdict(in.Load.OneProject)+"; each other line keeps its value and its limit, and the extra requests count in the planned and the sent requests of their routes"
	return []measure{m}
}

func (in judgeInput) shareMeasures(line loadLine) []measure {
	share, sender := in.Load.Share, in.Background.Webhooks
	if share == 0 && (sender == nil || sender.Share == 0) {
		return nil
	}
	share = cmp.Or(share, 1)
	m := line(measureLoadShare, unitRatio, compareEqual, 1, &share, "the run sent the whole planned load")
	if verdict := shareVerdict(share); verdict != "" {
		m.Gated, m.State, m.Reason = true, measureUnmeasured, verdict+"; each other line keeps its value and its limit, and each route is held to that share of its planned rate"
	}
	if sender != nil && cmp.Or(sender.Share, 1) != share {
		m.Gated, m.State, m.Reason = true, measureFail, fmt.Sprintf("the run's requests were sent at a share of %g of the load and its webhooks at a share of %g, so the step holds no one load", share, cmp.Or(sender.Share, 1))
	}
	return []measure{m}
}

func (w *webhooksSummary) windowMissed(window reportWindow) (*float64, string) {
	if w.Started.IsZero() || w.PlannedUntil == nil {
		return nil, webhooksFile + " does not say from when until when its sender planned deliveries, so whether they covered the window is unknown"
	}
	late, early := max(w.Started.Sub(window.From), 0), max(window.To.Sub(*w.PlannedUntil), 0)
	missed := min(late+early, window.To.Sub(window.From)).Seconds()
	return &missed, fmt.Sprintf("the sender planned deliveries from %s to %s, and the window runs from %s to %s",
		w.Started.UTC().Format(time.RFC3339Nano), w.PlannedUntil.UTC().Format(time.RFC3339Nano), window.From.UTC().Format(time.RFC3339Nano), window.To.UTC().Format(time.RFC3339Nano))
}

func (w *webhooksSummary) sentInWindow(window reportWindow) (*float64, string) {
	if len(w.Minutes) == 0 {
		return nil, webhooksFile + " holds no minutes of its deliveries, so how many of those planned in the window were sent is unknown"
	}
	var minutes, planned, sent, dropped int
	for _, m := range w.Minutes {
		if m.Minute.Before(window.From) || m.Minute.Add(time.Minute).After(window.To) {
			continue
		}
		minutes++
		planned += m.Planned
		sent += m.Sent
		dropped += m.Dropped
	}
	if planned == 0 {
		return nil, "the sender planned no delivery in a minute that lies wholly in the window"
	}
	share := float64(sent) / float64(planned)
	reason := fmt.Sprintf("%d sent of the %d deliveries planned in the %d minutes that lie wholly in the window, %d of them dropped at the sender's cap", sent, planned, minutes, dropped)
	if w.Hour != "" {
		reason += "; the sender planned them " + w.planText()
	}
	return &share, reason
}

func (in judgeInput) webhookRateMeasure(sender *webhooksSummary, line loadLine) measure {
	peak, planned := sender.Peak, sender.PlannedRate
	if peak == nil || peak.PerSecond <= 0 || planned <= 0 {
		m := line(measureLoadWebhooksRate, unitDeliveriesPerSecond, "", 0, nil,
			fmt.Sprintf("%s holds no peak hour of the sender's rates file or no planned rate, as the record of an older program holds neither, so whether the sender planned %d times that hour is unknown", webhooksFile, tenfoldWebhooksMultiple))
		m.Limit = nil
		return m
	}
	share := cmp.Or(in.Load.Share, 1)
	fewest := tenfoldWebhooksMultiple * peak.PerSecond * share
	if mixSame(planned, fewest) {
		planned = fewest
	}
	return line(measureLoadWebhooksRate, unitDeliveriesPerSecond, compareAtLeast, fewest, &planned,
		fmt.Sprintf("the sender planned %.6g deliveries/s; the fewest is %d times the peak hour of its rates file, at the run's share of %g: hour %s UTC holds %.0f deliveries, %.6g/s of the events that it sends",
			planned, tenfoldWebhooksMultiple, share, peak.Hour, peak.Deliveries, peak.PerSecond))
}

func (in judgeInput) webhookMeasures(line loadLine) []measure {
	sender := in.Background.Webhooks
	if sender == nil {
		return nil
	}
	missed, missedReason := sender.windowMissed(in.Measured)
	share, shareReason := sender.sentInWindow(in.Measured)
	return []measure{
		line(measureLoadWebhooksMissed, unitSeconds, compareAtMost, 0, missed, missedReason),
		line(measureLoadWebhooksSent, unitRatio, compareAtLeast, tenfoldWebhooksSent, share, shareReason),
		in.webhookRateMeasure(sender, line),
	}
}

func loadMeasures(in judgeInput) []measure {
	if in.Load == nil {
		return nil
	}
	gated := in.Floors == floorsTenfold
	line := func(id, unit string, comparison measureComparison, limit float64, value *float64, reason string) measure {
		l := limit
		m := measure{ID: id, Unit: unit, Limit: &l, Comparison: comparison, Gated: gated, State: measureUnmeasured, Value: value}
		if value != nil {
			held := *value <= limit
			switch comparison {
			case compareAtLeast:
				held = *value >= limit
			case compareEqual:
				held = *value == limit
			case compareWithin:
				held = math.Abs(*value-limit) <= openSocketsTolerance*limit
			}
			m.State = measureFail
			if held {
				m.State = measurePass
			}
		}
		m.Reason = reason
		if !gated {
			m.Reason = joinReasons(reason, floorsReportedReason)
		}
		return m
	}
	f := in.Load
	var out []measure
	built, builtReason := snapshotToBuildHours(in.Copy)
	ready, readyReason := readyToStartHours(in.Copy, f.RunStart)
	out = append(out,
		ageMeasure(measureCopySnapshotToBuild, built, joinReasons(builtReason, in.Copy.acceptedDumpReason())),
		ageMeasure(measureRunReadyToStart, ready, readyReason))
	warm := f.WarmupS / 60
	out = append(out, line(measureRunWarmup, unitMinutes, compareAtLeast, tenfoldWarmupMinutes, &warm, "the same load before the window"))
	out = append(out, in.shareMeasures(line)...)
	out = append(out, in.oneProjectMeasures(line)...)
	out = append(out, planMeasures(in, line)...)
	out = append(out, in.routeCallsMeasures(line)...)
	out = append(out, in.noAddressMeasures()...)
	out = append(out, in.notServedMeasures()...)
	out = append(out, in.sendingSessionMeasures()...)
	if f.Offered > 0 {
		share := float64(f.Sent) / float64(f.Offered)
		out = append(out, line(measureLoadSentOverOffered, unitRatio, compareAtLeast, tenfoldSentOverOffered, &share,
			fmt.Sprintf("%d sent of %d offered", f.Sent, f.Offered)))
	} else {
		out = append(out, line(measureLoadSentOverOffered, unitRatio, compareAtLeast, tenfoldSentOverOffered, nil, "the schedule offered no request in the window"))
	}
	out = append(out, in.webhookMeasures(line)...)
	var held *float64
	var heldReason, of string
	switch {
	case f.SessionsHeld == nil:
		heldReason = joinReasons(f.SessionsHeldReason, f.SubscribersReason)
	case f.SubscribersReason != "":
		heldReason = f.SubscribersReason
	case f.Subscribers != nil:
		held = new(float64(*f.SessionsHeld - *f.Subscribers))
		of = fmt.Sprintf(" (the listener's %d live sessions at the window's end less the %d of loadgen pr-subscribers, which are no session of the mix)", *f.SessionsHeld, *f.Subscribers)
		heldReason = fmt.Sprintf("%.0f%s; the schedule named %d", *held, of, f.SessionsScheduled)
	default:
		held = new(float64(*f.SessionsHeld))
		heldReason = fmt.Sprintf("the listener's live sessions at the window's end; the schedule named %d", f.SessionsScheduled)
	}
	if f.RegisteredScheduled > 0 {
		off := func(schedule int64, counts ...*int64) *float64 {
			var most float64
			for _, n := range counts {
				if n == nil {
					return nil
				}
				most = max(most, math.Abs(float64(*n-schedule))/float64(schedule))
			}
			return &most
		}
		lowest, highest, listed := f.SessionsListed.span()
		var fewest *float64
		ofMix := listed
		switch {
		case f.SubscribersReason != "":
			ofMix = joinReasons(listed, f.SubscribersReason)
		case lowest != nil && f.Subscribers != nil:
			fewest = new(float64(*lowest - *f.Subscribers))
			ofMix = fmt.Sprintf("%s; the fewest less the %d of loadgen pr-subscribers, which are no session of the mix: %.0f", listed, *f.Subscribers, *fewest)
		case lowest != nil:
			fewest = new(float64(*lowest))
		}
		var registered *int64
		if held != nil {
			registered = new(int64(*held))
		}
		heldReason = fmt.Sprintf("%s; the run was to register %d of its %d sessions", heldReason, f.RegisteredScheduled, f.SessionsScheduled)
		return append(out,
			line(measureLoadLiveSessions, unitSessions, compareAtLeast, tenfoldLiveSessions, fewest, ofMix),
			line(measureLoadSessionsOff, unitRatio, compareAtMost, tenfoldSessionsOffSchedule, off(tenfoldLiveSessions, lowest, highest), listed),
			line(measureLoadRegistered, unitSessions, compareAtLeast, tenfoldRegisteredSessions, held, heldReason),
			line(measureLoadRegisteredOff, unitRatio, compareAtMost, tenfoldSessionsOffSchedule, off(tenfoldRegisteredSessions, registered), heldReason))
	}
	out = append(out, line(measureLoadLiveSessions, unitSessions, compareAtLeast, tenfoldLiveSessions, held, heldReason))
	switch {
	case f.SessionsScheduled <= 0:
		out = append(out, line(measureLoadSessionsScheduled, unitRatio, compareAtLeast, tenfoldSessionsOverScheduled, nil, "the schedule named no live session"))
	case held == nil:
		out = append(out, line(measureLoadSessionsScheduled, unitRatio, compareAtLeast, tenfoldSessionsOverScheduled, nil, heldReason))
	default:
		share := *held / float64(f.SessionsScheduled)
		out = append(out, line(measureLoadSessionsScheduled, unitRatio, compareAtLeast, tenfoldSessionsOverScheduled, &share,
			fmt.Sprintf("%.0f held%s of the %d the schedule named", *held, of, f.SessionsScheduled)))
	}
	return out
}

func ageMeasure(id string, hours *float64, reason string) measure {
	if hours == nil {
		return unmeasuredDiagnostic(id, unitHours, reason)
	}
	m := diagnostic(id, *hours, unitHours)
	m.Reason = reason
	return m
}

const seedHoldsNoDump = "the copy is of a seed, which holds no dump of production, so no dump's snapshot precedes its build"

func snapshotToBuildHours(c *copyFacts) (*float64, string) {
	switch {
	case c == nil:
		return nil, "the step holds no copy.json, so the source's snapshot and the copy's build start are unknown"
	case c.SourceKind == copySourceSeed:
		return nil, seedHoldsNoDump
	case c.SnapshotTime == nil:
		return nil, "copy.json names no source snapshot time"
	case c.BuildStartedAt == nil:
		return nil, "copy.json names no start of the copy's build"
	}
	hours := c.BuildStartedAt.Sub(*c.SnapshotTime).Hours()
	return &hours, fmt.Sprintf("the %s snapshot at %s, the copy's build started at %s", c.SourceKind,
		c.SnapshotTime.UTC().Format(time.RFC3339), c.BuildStartedAt.UTC().Format(time.RFC3339))
}

func readyToStartHours(c *copyFacts, start time.Time) (*float64, string) {
	switch {
	case c == nil:
		return nil, "the step holds no copy.json, so the time the copy was ready is unknown"
	case c.ReadyAt == nil:
		return nil, "copy.json names no time the copy was ready"
	case start.IsZero():
		return nil, "the run names no start"
	}
	hours := start.Sub(*c.ReadyAt).Hours()
	return &hours, fmt.Sprintf("the copy ready at %s, the run's start at %s", c.ReadyAt.UTC().Format(time.RFC3339), start.UTC().Format(time.RFC3339))
}

const (
	migrateJobsFile                 = "migrate-jobs.json"
	measureMigrateJobDurationFormat = "copy.migrate_job.%s.duration"
	measureMigrateJobPassFormat     = "copy.migrate_job.%s.task_run_starts_fill"
	migratePassRan                  = "ran"
	migratePassSkipped              = "skipped"
)

type migrateJobsRecord struct {
	Jobs []migrateJobRecord `json:"jobs"`
}

type migrateJobRecord struct {
	Job               string            `json:"job"`
	Deployment        string            `json:"deployment"`
	Image             string            `json:"image"`
	DeadlineSeconds   int               `json:"deadline_seconds"`
	StartedAt         *time.Time        `json:"started_at"`
	EndedAt           *time.Time        `json:"ended_at"`
	End               string            `json:"end"`
	Seconds           *float64          `json:"seconds"`
	Log               string            `json:"log"`
	TaskRunStartsFill migratePassRecord `json:"task_run_starts_fill"`
}

type migratePassRecord struct {
	State    string     `json:"state"`
	Rows     *int64     `json:"rows,omitempty"`
	From     *time.Time `json:"from,omitempty"`
	FromLine string     `json:"from_line,omitempty"`
	At       *time.Time `json:"at,omitempty"`
	Seconds  *float64   `json:"seconds,omitempty"`
	Why      string     `json:"why,omitempty"`
}

func migrateJobMeasures(jobs []migrateJobRecord) []measure {
	stamp := func(t *time.Time, layout string) string {
		if t == nil {
			return "an unread time"
		}
		return t.UTC().Format(layout)
	}
	const millis = "2006-01-02T15:04:05.000Z07:00"
	var out []measure
	for _, j := range jobs {
		job := fmt.Sprintf("the Job %s of %s, under activeDeadlineSeconds %d,", j.Job, j.Image, j.DeadlineSeconds)
		d := measure{ID: fmt.Sprintf(measureMigrateJobDurationFormat, j.Deployment), Unit: unitSeconds, State: measureUnmeasured}
		if j.Seconds != nil && j.StartedAt != nil && j.EndedAt != nil {
			d.Value, d.State = j.Seconds, measurePass
			d.Reason = fmt.Sprintf("%s ran from %s to %s and ended %s", job, stamp(j.StartedAt, time.RFC3339), stamp(j.EndedAt, time.RFC3339), j.End)
		} else {
			d.Reason = fmt.Sprintf("%s started at %s and ended %s, so its duration is not known", job, stamp(j.StartedAt, time.RFC3339), j.End)
		}
		pass := j.TaskRunStartsFill
		p := measure{ID: fmt.Sprintf(measureMigrateJobPassFormat, j.Deployment), Unit: unitSeconds, State: measureUnmeasured}
		switch {
		case pass.State == migratePassRan && pass.Seconds != nil:
			rows := "an unread number of"
			if pass.Rows != nil {
				rows = fmt.Sprint(*pass.Rows)
			}
			p.Value, p.State = pass.Seconds, measurePass
			p.Reason = fmt.Sprintf("the pass filled %s rows, timed from %s at %s to its own line at %s in %s", rows, pass.FromLine, stamp(pass.From, millis), stamp(pass.At, millis), j.Log)
		case pass.State == migratePassSkipped:
			p.Reason = fmt.Sprintf("skipped: %s holds no line of the pass, so its receipt skipped it", j.Log)
		default:
			p.Reason = fmt.Sprintf("%s holds no time of the pass: %s", j.Log, pass.Why)
		}
		out = append(out, d, p)
	}
	return out
}

const measureCopyCheckStateChanged = "copy.events.check_state_changed"

func checkStateChangedMeasure(c *copyFacts) measure {
	m := measure{ID: measureCopyCheckStateChanged, Unit: unitRatio, State: measureUnmeasured}
	switch {
	case c == nil:
		m.Reason = "the step holds no copy.json, so the copy's events by type are unknown"
		return m
	case c.EventTypes == nil || c.EventTypes.Clone.ByType == nil || c.EventTypes.Copy.ByType == nil:
		m.Reason = "copy.json's census counts no events by type at the dump and at the copy's multiple"
		return m
	case c.EventTypes.Clone.Total <= 0 || c.EventTypes.Copy.Total <= 0:
		m.Reason = fmt.Sprintf("copy.json's census counts %d events at the dump and %d at the copy's multiple, so no share is known", c.EventTypes.Clone.Total, c.EventTypes.Copy.Total)
		return m
	}
	clone, cp := c.EventTypes.Clone, c.EventTypes.Copy
	at := func(n, total int64) float64 { return float64(n) / float64(total) }
	share := at(cp.ByType[copyEventCheckStateChanged], cp.Total)
	m.Value, m.State = &share, measurePass
	m.Reason = fmt.Sprintf("%s is %d of the dump's %d events (%.2f%%) at multiple 1, and %d of the copy's %d (%.2f%%) at multiple %d",
		copyEventCheckStateChanged, clone.ByType[copyEventCheckStateChanged], clone.Total, 100*at(clone.ByType[copyEventCheckStateChanged], clone.Total),
		cp.ByType[copyEventCheckStateChanged], cp.Total, 100*share, c.Multiple)
	return m
}

func joinReasons(reasons ...string) string {
	out := ""
	for _, r := range reasons {
		switch {
		case r == "":
		case out == "":
			out = r
		default:
			out += "; " + r
		}
	}
	return out
}

const (
	artifactsRouteMethod  = "GET"
	artifactsRoutePattern = "/api/v1/projects/{key}/artifacts"
	artifactsReason       = "judged only with its family; reported here and not gated"
)

func isArtifactsRoute(method, pattern string) bool {
	return method == artifactsRouteMethod && pattern == artifactsRoutePattern
}

func artifactsRouteMeasures(in judgeInput) []measure {
	if in.Window.Unmeasured {
		return nil
	}
	h := in.Window.histogram(httpDurationMetric, keepRoute(artifactsRouteMethod, artifactsRoutePattern))
	if h.Count <= 0 && in.ArtifactsLargestBytes == nil {
		return nil
	}
	base := fmt.Sprintf("route.%s %s", artifactsRouteMethod, artifactsRoutePattern)
	var out []measure
	for _, p := range []struct {
		stat     string
		quantile float64
	}{{"p95", 0.95}, {"p99", 0.99}} {
		if v, ok := h.interpolatedPercentile(p.quantile); ok {
			m := diagnostic(base+"."+p.stat, v, unitSeconds)
			m.ValueKind, m.Reason = valueInterpolated, artifactsReason
			if edges := h.edgeReason(); edges != "" {
				m.Reason += "; " + edges
			}
			out = append(out, m)
		}
	}
	if in.ArtifactsLargestBytes != nil {
		m := diagnostic(base+".largest_answer_bytes", float64(*in.ArtifactsLargestBytes), "bytes")
		m.Reason = artifactsReason
		out = append(out, m)
	}
	return out
}

const (
	cpuJudgesPod = "The CPU lines judge Dispatch on a database of its own at production's tier: the case of the root's " +
		"database requirement where the instance's other databases are moved to an instance of their own. The database is " +
		"a Postgres pod with the CPU and memory of production's Cloud SQL tier; it has no Cloud SQL storage layer and none " +
		"of Cloud SQL's agents."
	cpuJudgesCloudSQL = "The CPU lines judge the Cloud SQL instance the run named, from Cloud Monitoring."
)

func reportCPUOf(cpu *cloudsqlCPUFile, file string) *reportCPU {
	if cpu == nil {
		return nil
	}
	r := &reportCPU{Source: cpu.Source, File: file, Instance: cpu.Instance, Metric: cpu.Metric, Judges: cpuJudgesCloudSQL}
	if cpu.Source == podCPUSource {
		r.Judges = cpuJudgesPod
	}
	return r
}

func renderCPUMarkdown(b *strings.Builder, c *reportCPU) {
	if c == nil {
		return
	}
	fmt.Fprintf(b, "\n## Database CPU\n\nThe CPU lines (%s, %s) read %s: source %s, %s, %s.\n\n%s\n",
		measureDBCPUP95, measureDBCPUMax, c.File, c.Source, c.Instance, c.Metric, c.Judges)
}

func renderArtifactsMarkdown(b *strings.Builder, measures []measure) {
	base := fmt.Sprintf("route.%s %s.", artifactsRouteMethod, artifactsRoutePattern)
	var parts []string
	for _, m := range measures {
		stat, ok := strings.CutPrefix(m.ID, base)
		if !ok || m.Gated || m.Value == nil || (stat != "p95" && stat != "p99" && stat != "largest_answer_bytes") {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s %g %s", strings.ReplaceAll(stat, "_", " "), *m.Value, m.Unit))
	}
	if len(parts) == 0 {
		return
	}
	fmt.Fprintf(b, "\n%s %s, judged only with its family: %s.\n", artifactsRouteMethod, artifactsRoutePattern, strings.Join(parts, ", "))
}
