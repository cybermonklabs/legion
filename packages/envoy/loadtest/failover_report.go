package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	failoverRecordFile = "failover.json"
	failoverReportFile = "failover.md"

	failoverLimit = 60 * time.Second

	failoverPassed    = "PASSED"
	failoverFailed    = "FAILED"
	failoverNotJudged = "NOT JUDGED"

	failoverExitFailed    = 3
	failoverExitNotJudged = 4

	// A healthy run can leave a rarer route short, as when its one-time targets run out.
	failoverRouteRequests = 1000

	failoverNoIntakeMerge = "none"
	failoverIntakeWarning = "The server of this run does not hold %s. GitHub events that Dispatch's delivery intake took during the failover could be lost, and this run does not measure that."
)

type failoverLoad struct {
	Multiple    string    `json:"rate_multiple"`
	OfferedPerS float64   `json:"offered_per_s"`
	SentPerS    float64   `json:"sent_per_s"`
	Began       time.Time `json:"began"`
	Ended       time.Time `json:"ended,omitzero"`
	Error       string    `json:"error,omitempty"`

	SummaryError string `json:"summary_error,omitempty"`

	Asked  time.Time    `json:"asked_to_end,omitzero"`
	Window windowRecord `json:"window"`

	Minutes  []minuteFailures  `json:"minutes,omitempty"`
	Schedule *failoverSchedule `json:"schedule,omitempty"`
}

type failoverSchedule struct {
	Name          string              `json:"name"`
	SHA256        string              `json:"sha256"`
	Hour          time.Time           `json:"hour"`
	StartMinute   int                 `json:"start_minute"`
	PlannedMinute int                 `json:"planned_failover_minute"`
	Planned       time.Duration       `json:"planned_ns"`
	WindowStart   time.Time           `json:"window_start,omitzero"`
	MinutesSent   int                 `json:"minutes_sent"`
	WriteShare    float64             `json:"write_share"`
	ProbeNonce    int64               `json:"probe_nonce"`
	Failover      *failoverMinute     `json:"failover_minute,omitempty"`
	Minutes       []mixScheduleMinute `json:"minutes,omitempty"`
	Unmeasured    []shortEntry        `json:"unmeasured_routes,omitempty"`
	Rare          rareRoutes          `json:"rare_routes"`
}

type rareRoutes struct {
	Offered       int64 `json:"offered"`
	Sent          int64 `json:"sent"`
	WritesOffered int64 `json:"writes_offered"`
	WritesSent    int64 `json:"writes_sent"`
}

type failoverMinute struct {
	Minute             int     `json:"minute"`
	Factor             float64 `json:"factor"`
	OfferedPerS        float64 `json:"offered_per_s"`
	AcknowledgedWrites float64 `json:"acknowledged_writes_per_s"`
}

func (s *failoverSchedule) lasted(window windowRecord) time.Duration {
	return max(0, window.End.Sub(s.WindowStart))
}

func (s *failoverSchedule) ran(window windowRecord) string {
	part := s.lasted(window).Round(time.Second).String()
	if window.End.IsZero() {
		part = "an unknown part"
	}
	return fmt.Sprintf("%s of the %s planned", part, s.Planned)
}

func (s *failoverSchedule) index(at time.Time) (int, bool) {
	i := int(at.Sub(s.WindowStart) / time.Minute)
	return i, !at.Before(s.WindowStart) && i < len(s.Minutes)
}

func (s *failoverSchedule) minuteOf(started time.Time, writes []journalWrite) *failoverMinute {
	i, ok := s.index(started)
	if !ok {
		return nil
	}
	acknowledged := 0
	for _, w := range writes {
		if at, in := s.index(w.Answered); in && at == i && w.acknowledged() && !s.probed(w) {
			acknowledged++
		}
	}
	row := s.Minutes[i]
	return &failoverMinute{Minute: row.Minute, Factor: row.Factor, OfferedPerS: float64(row.Offered) / row.Seconds, AcknowledgedWrites: float64(acknowledged) / row.Seconds}
}

func (s *failoverSchedule) probed(w journalWrite) bool {
	_, probe := parseMarker(w.Marker, s.ProbeNonce)
	return probe
}

func (s *failoverSchedule) during(i int, from, to time.Time) bool {
	first, ok := s.index(from)
	return ok && i >= first && !s.WindowStart.Add(time.Duration(i)*time.Minute).After(to)
}

func (s *failoverSchedule) withoutWrites(from, to time.Time) (minutes []string) {
	for i, row := range s.Minutes {
		if s.during(i, from, to) && float64(row.Offered)*s.WriteShare < 1 {
			minutes = append(minutes, fmt.Sprintf("%d (factor %g)", row.Minute, row.Factor))
		}
	}
	return minutes
}

type failoverSent struct {
	short, during, spared []string
	offered, sent         int64
}

func (s *failoverSchedule) sent(from, to time.Time) (l failoverSent) {
	var all int64
	for i, row := range s.Minutes {
		all += row.Offered
		switch {
		case s.during(i, from, to):
			l.offered, l.sent = l.offered+row.Offered, l.sent+row.Sent
			l.during = append(l.during, fmt.Sprintf("%d: %d of %d", row.Minute, row.Sent, row.Offered))
		case float64(row.Sent) < mixUnmeasuredBelow*float64(row.Offered):
			l.short = append(l.short, fmt.Sprintf("source minute %d sent %d of %d", row.Minute, row.Sent, row.Offered))
		}
	}
	for _, e := range s.Unmeasured {
		// The summary counts a route over the whole window, so the failover's minutes alone can leave it short, by its share of them at most.
		excused := min(float64(l.offered-l.sent), float64(e.Offered)*float64(l.offered)/float64(all))
		if e.Offered >= failoverRouteRequests && float64(e.Sent)+excused < mixUnmeasuredBelow*float64(e.Offered) {
			l.short = append(l.short, fmt.Sprintf("%s sent %d of %d", e.Entry, e.Sent, e.Offered))
		} else {
			l.spared = append(l.spared, fmt.Sprintf("`%s`: %d of %d, not judged", e.Entry, e.Sent, e.Offered))
		}
	}
	return l
}

type failoverMoments struct {
	Before      int `json:"before"`
	LastSeconds int `json:"last_seconds_before"`
	During      int `json:"during"`
	After       int `json:"after"`
	Probes      int `json:"probe_writes,omitempty"`
}

type earlierControl struct {
	Instance string     `json:"instance"`
	Total    matchCount `json:"total"`
	Blind    []string   `json:"blind_routes,omitempty"`
}

type failoverRecord struct {
	Verdict       string          `json:"verdict"`
	Failures      []string        `json:"failures,omitempty"`
	Unjudged      []string        `json:"unjudged,omitempty"`
	Instance      map[string]any  `json:"instance"`
	Databases     []string        `json:"databases"`
	ServerCommit  string          `json:"server_commit"`
	HarnessCommit string          `json:"harness_commit"`
	IntakeMerge   string          `json:"intake_merge"`
	IntakeRule    string          `json:"intake_requirement"`
	Workers       int             `json:"workers"`
	ProxyImage    string          `json:"proxy_image"`
	Load          failoverLoad    `json:"load"`
	Times         failoverTimes   `json:"times"`
	Waited        time.Duration   `json:"waited_ns"`
	Interrupted   string          `json:"interrupted,omitempty"`
	Later         []laterFailure  `json:"later_failures,omitempty"`
	JournalCut    int             `json:"journal_cut_lines"`
	JournalError  string          `json:"journal_error,omitempty"`
	Moments       failoverMoments `json:"moments"`
	SecondStart   *time.Time      `json:"second_start,omitempty"`
	MatchedServer *time.Time      `json:"matched_server_started"`
	Match         *matchResult    `json:"match"`
	MatchError    string          `json:"match_error,omitempty"`
	Earlier       *earlierControl `json:"earlier_control"`
	EarlierError  string          `json:"earlier_control_error,omitempty"`
	Double        *doubledControl `json:"double_control"`
	DoubleError   string          `json:"double_control_error,omitempty"`
}

func (r *failoverRecord) moments(writes []journalWrite) {
	r.Moments = failoverMoments{}
	end, known := r.Times.end()
	s := r.Load.Schedule
	for _, w := range writes {
		if s != nil && w.acknowledged() && s.probed(w) {
			r.Moments.Probes++
		}
		switch {
		case !w.acknowledged():
		case !w.Answered.After(r.Times.lost()):
			r.Moments.Before++
			if w.Answered.After(r.Times.lost().Add(-failoverLastSeconds)) {
				r.Moments.LastSeconds++
			}
		case known && w.Answered.Before(end.earliest):
			r.Moments.During++
		default:
			r.Moments.After++
		}
	}
	if s != nil {
		s.Failover = s.minuteOf(r.Times.Started, writes)
	}
}

// A run that was cut short has no end of the load after the servers' return, so its window's end stands for it.
func (r *failoverRecord) loadAfterEnded() time.Time {
	return cmp.Or(r.Load.Asked, r.Load.Window.End)
}

func (r *failoverRecord) restarted() string {
	starts, known := r.Times.starts(), 1
	if r.Times.secondStart() != nil {
		known = 2
	}
	if at := r.MatchedServer; at != nil && len(starts) > 0 && !slices.ContainsFunc(starts, func(s databaseStart) bool { return s.Started.Equal(*at) }) {
		starts = append(starts, databaseStart{Started: *at})
	}
	direct, proxied := r.Times.Direct, r.Times.Proxied
	old := later(direct.LastOld, proxied.LastOld)
	switch {
	case len(starts) > known:
		return fmt.Sprintf("the database started %d times between the failover and the match, so its rows do not tell what the failover itself lost", len(starts))
	case direct.FirstNew == nil:
	case proxied.FirstNew == nil:
		return "no connection through the Auth Proxy reached the new server"
	case old != nil && (old.After(*direct.FirstNew) || old.After(*proxied.FirstNew)):
		return "the old server answered a probe that was sent after the new server had answered one"
	case known == 2 && starts[0].Asked.After(starts[1].Started):
		return "the server of the first start answered a probe that was sent after the second start"
	}
	return ""
}

func (r *failoverRecord) proof() *failoverLog {
	proof := &failoverLog{}
	starts := r.Times.starts()
	if len(starts) == 0 {
		return proof
	}
	proof.serverAfter = &starts[0].Started
	if r.Times.Direct.Accepted != nil && r.restarted() == "" {
		proof.acceptedFrom = &starts[len(starts)-1].Answered
		if len(starts) == 2 {
			proof.between = &betweenStarts{from: starts[0].Answered, until: starts[1].Started}
		}
	}
	return proof
}

func (r *failoverRecord) judge() {
	r.Failures, r.Unjudged = nil, nil
	fail := func(format string, args ...any) { r.Failures = append(r.Failures, fmt.Sprintf(format, args...)) }
	unjudged := func(format string, args ...any) { r.Unjudged = append(r.Unjudged, fmt.Sprintf(format, args...)) }

	slowest, served := r.Times.slowest()
	_, ended := r.Times.end()
	switch {
	case r.Times.Started.IsZero():
		unjudged("the run has no record of a failover")
	case r.Times.Direct.Accepted == nil:
		unjudged("no new connection reached a server that started after the failover did, so the run saw no failover")
	case !ended:
		unjudged("the end of the failover is not known")
	case !served && r.Interrupted != "" && (r.Load.Schedule == nil || r.Load.Asked.IsZero()):
		unjudged("web server %s had not served a read and acknowledged a write after its last failed probe when the run was cut short", slowest.server.Name)
	case !served:
		fail("web server %s served no read or acknowledged no write after its last failed probe, in the %s that the run waited and the load after it", slowest.server.Name, r.Waited.Round(time.Millisecond))
	case slowest.least > failoverLimit && slowest.server.Returned != nil:
		fail("web server %s served a read and acknowledged a write after its last failed probe only at %s, after the %s that the run waited and the load after it",
			slowest.server.Name, clockText(*slowest.server.Returned), r.Waited.Round(time.Millisecond))
	case slowest.least > failoverLimit:
		fail("web server %s served again %s or more after the failover's end, and the limit is %s", slowest.server.Name, tenths(slowest.least), failoverLimit)
	case slowest.atMost > failoverLimit:
		unjudged("web server %s served again %s to %s after the failover's end, which is not known closely enough for the limit of %s",
			slowest.server.Name, tenths(slowest.least), tenths(slowest.atMost), failoverLimit)
	}
	if why := r.restarted(); why != "" {
		unjudged("%s", why)
	}
	r.SecondStart = nil
	if second := r.Times.secondStart(); second != nil {
		r.SecondStart = &second.Started
	}
	for _, path := range r.Times.paths() {
		if path.WindowEndError != "" {
			unjudged("%s could not be read at the end of the window: %s", path.name, withheld(path.WindowEndError, "window_end_error"))
		}
		if path.Before != nil && path.WindowEnd != nil && path.Before.Started.Equal(path.WindowEnd.Started) {
			unjudged("%s is still the server that started at %s: the failover did not change its start time", path.name, path.Before.Started.Format(time.RFC3339Nano))
		}
		for _, read := range []*databaseServer{path.Before, path.FirstGood, path.WindowEnd} {
			if read != nil && read.Database != failoverDatabase {
				unjudged("%s was %q and not %s at %s", path.name, read.Database, failoverDatabase, clockText(read.Read))
			}
			if read != nil && read.SynchronousCommit == "off" {
				unjudged("%s had synchronous_commit off at %s, so PostgreSQL could lose a write that it had acknowledged", path.name, clockText(read.Read))
			}
		}
	}
	switch {
	case r.Times.OperationError != "":
		unjudged("the end of the failover's operation is not known: %s", r.Times.OperationError)
	case !r.Times.Started.IsZero() && r.Times.Operation == nil:
		unjudged("the failover's operation had not ended when the run stopped waiting")
	}
	switch {
	case r.Load.SummaryError != "":
		unjudged("the load's summary is not readable: %s", r.Load.SummaryError)
	case r.Load.OfferedPerS <= 0 || r.Load.SentPerS <= 0:
		unjudged("the load's summary counts %.1f requests/s offered and %.1f sent", r.Load.OfferedPerS, r.Load.SentPerS)
	case r.Interrupted == "" && (r.Load.Asked.IsZero() || r.Load.Window.End.Before(r.Load.Asked)):
		unjudged("the load offered requests until %s, and the servers' return and the load after it lasted until %s", clockText(r.Load.Window.End), clockText(r.Load.Asked))
	}
	if s := r.Load.Schedule; s != nil {
		if r.Load.Window.EndedBy != windowEndedByDuration {
			unjudged("the load ran for %s", s.ran(r.Load.Window))
		}
		if minutes := s.withoutWrites(r.Times.Started, r.Load.Asked); len(minutes) > 0 {
			unjudged("the schedule offered less than one write in source minutes %s, so no write load ran through the failover and the load after it, whatever the server did", strings.Join(minutes, ", "))
		}
		if sent := s.sent(r.Times.Started, r.loadAfterEnded()); len(sent.short) > 0 {
			unjudged("the load sent under %.0f%% of the requests that it offered: %s", mixUnmeasuredBelow*100, strings.Join(sent.short, "; "))
		}
	}
	for _, f := range r.Later {
		unjudged("%s failed %d probes from %s to %s, after the wait for the failover had ended or %s or more after the failover's end", f.Name, f.Failed, clockText(f.First), clockText(f.Last), failoverLimit)
	}
	if r.Interrupted != "" {
		unjudged("%s", r.Interrupted)
	}
	if r.JournalError != "" {
		unjudged("the journal is not whole: %s", r.JournalError)
	}
	if r.JournalCut > 0 {
		unjudged("the journal ends in %d cut lines, whose writes are not known", r.JournalCut)
	}
	if r.Moments.LastSeconds == 0 {
		unjudged("no write was acknowledged in the last %s before the database went away", failoverLastSeconds)
	}
	if r.Moments.After == 0 {
		unjudged("no write was acknowledged after the failover")
	}
	if r.Match == nil {
		unjudged("the journal was not matched with the database: %s", cmp.Or(withheld(r.MatchError, "match_error"), "the run ended before the match"))
	} else {
		if n := r.Match.Total.Missing; n > 0 {
			if gates := len(r.Match.LostGates); gates > 0 {
				fail("at least %d acknowledged writes are missing: %d issues each lost one gate write or more, and their rows do not tell which or how many", n, gates)
			} else {
				fail("%d acknowledged writes have no row", n)
			}
		}
		if n := r.Match.Total.Doubled; n > 0 {
			fail("%d acknowledged writes have more than one row", n)
		}
		if n := r.Match.Total.Unexplained; n > 0 {
			unjudged("%d rows or events are there that no write explains", n)
		}
		for _, route := range r.Match.Routes {
			if route.NotJudged > 0 {
				unjudged("%d writes of `%s` are not judged: %s", route.NotJudged, route.Name, whyText(route.Why))
			}
		}
	}
	switch {
	case r.Earlier == nil:
		unjudged("the control on the earlier copy did not run: %s", cmp.Or(withheld(r.EarlierError, "earlier_control_error"), "no earlier copy was read"))
	case r.Earlier.Total.Missing == 0:
		unjudged("the control on the earlier copy shows no missing write, so the match is not shown to find one")
	case len(r.Earlier.Blind) > 0:
		unjudged("the control on the earlier copy does not show each write of %s missing", strings.Join(r.Earlier.Blind, ", "))
	}
	switch {
	case r.Double == nil:
		unjudged("the control with a write added twice did not run: %s", cmp.Or(withheld(r.DoubleError, "double_control_error"), "nothing was matched"))
	case !r.Double.shown():
		unjudged("the control with a write added twice counts %d doubled writes and not one more than %d", r.Double.After.Doubled, r.Double.Before.Doubled)
	}
	switch {
	case len(r.Failures) > 0:
		r.Verdict = failoverFailed
	case len(r.Unjudged) > 0:
		r.Verdict = failoverNotJudged
	default:
		r.Verdict = failoverPassed
	}
}

func (r *failoverRecord) exit() error {
	switch r.Verdict {
	case failoverPassed:
		return nil
	case failoverFailed:
		return exitStatusError{status: failoverExitFailed, err: fmt.Errorf("the failover run failed: %s", strings.Join(r.Failures, "; "))}
	}
	return exitStatusError{status: failoverExitNotJudged, err: fmt.Errorf("the failover run is not judged: %s", strings.Join(r.Unjudged, "; "))}
}

func (r *failoverRecord) save(dir string) error {
	text, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, failoverRecordFile), append(text, '\n'), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, failoverReportFile), []byte(r.markdown()), 0o600)
}

func readFailoverRecord(dir string) (*failoverRecord, error) {
	text, err := os.ReadFile(filepath.Join(dir, failoverRecordFile))
	if err != nil {
		return nil, err
	}
	var r failoverRecord
	if err := json.Unmarshal(text, &r); err != nil {
		return nil, fmt.Errorf("read %s: %w", failoverRecordFile, err)
	}
	return &r, nil
}

func (r *failoverRecord) markdown() string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("**Failover of the scratch Cloud SQL instance under load: %s**\n", cmp.Or(r.Verdict, failoverNotJudged))
	for _, why := range r.Failures {
		line("- Failed: %s.", why)
	}
	for _, why := range r.Unjudged {
		line("- Not judged: %s.", why)
	}
	if len(r.Failures)+len(r.Unjudged) > 0 {
		line("")
	}
	if slowest, ok := r.Times.slowest(); ok {
		end, _ := r.Times.end()
		line("The slowest web server, %s, served again at most %s and at least %s after the failover's end (limit %s). At the earliest, the end is %s.\n",
			slowest.server.Name, tenths(slowest.atMost), tenths(slowest.least), failoverLimit, end.by)
	}
	r.timesTable(line)
	r.countsTable(line)
	r.controls(line)
	line("| Run | |")
	line("| --- | --- |")
	line("| Server | commit `%s`, %d web servers, %d workers, Auth Proxy `%s` |", r.ServerCommit, len(r.Times.Servers), r.Workers, r.ProxyImage)
	line("| Harness | commit `%s` |", r.HarnessCommit)
	line("| Load | rate multiple %s, %.1f requests/s offered until %s, %.1f sent |", r.Load.Multiple, r.Load.OfferedPerS, clockText(r.Load.Window.End), r.Load.SentPerS)
	if s := r.Load.Schedule; s != nil {
		line("| Schedule | `%s` from its minute %d: the load ran for %s, and sent requests in %d of the %d minutes |", s.Name, s.StartMinute,
			s.ran(r.Load.Window), s.MinutesSent, len(s.Minutes))
		if at := s.Failover; at != nil {
			line("| Load in the failover's minute | source minute %d, planned for source minute %d, factor %.4g: %.1f requests/s offered, %.2f writes/s acknowledged, without the run's own probes |",
				at.Minute, s.PlannedMinute, at.Factor, at.OfferedPerS, at.AcknowledgedWrites)
		} else {
			line("| Load in the failover's minute | not known, planned for source minute %d |", s.PlannedMinute)
		}
		sent := s.sent(r.Times.Started, r.loadAfterEnded())
		if len(sent.during) > 0 {
			line("| Requests sent from the failover's minute to the end of the load after it, not judged | %d of %d offered in all |", sent.sent, sent.offered)
			line("| Requests sent in each of those minutes | source minute %s offered |", strings.Join(sent.during, ", "))
		}
		if len(sent.spared) > 0 {
			line("| Routes that sent under %.0f%%, too rare or short by no more than their share of what those minutes left unsent | %s |", mixUnmeasuredBelow*100, strings.Join(sent.spared, "; "))
		}
		if rare := s.Rare; rare.Offered > 0 {
			line("| Routes of under %d requests each, not judged | %d of %d requests sent, and %d of %d of the writes among them |", failoverRouteRequests,
				rare.Sent, rare.Offered, rare.WritesSent, rare.WritesOffered)
		}
	}
	line("| Instance | %s |", instanceText(r.Instance))
	line("| Databases | %s |", strings.Join(r.Databases, ", "))
	if r.Load.Error != "" {
		line("\nThe load's own judgement of its step, which this verdict does not use: %s.", withheld(r.Load.Error, "load.error"))
	}
	if r.IntakeMerge == failoverNoIntakeMerge {
		line("\n"+failoverIntakeWarning, r.IntakeRule)
	} else {
		line("\nThe server of this run holds %s, merged as `%s`.", r.IntakeRule, r.IntakeMerge)
	}
	r.minutesTable(line)
	return b.String()
}

func (r *failoverRecord) minutesTable(line func(string, ...any)) {
	if len(r.Load.Minutes) == 0 {
		return
	}
	line("\n| Minute of the load | Requests | Answered 5xx | Connection reset | No whole answer | Reads answered | Their p50, ms | Their p95, ms |")
	line("| --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, m := range r.Load.Minutes {
		var reads stat
		if m.Reads != nil {
			reads = *m.Reads
		}
		line("| %s | %d | %d | %d | %d | %d | %.1f | %.1f |", clockText(m.Minute), m.Requests, m.FiveXX, m.Resets, m.Aborted, reads.N, reads.P50, reads.P95)
	}
}

func answeredAt(probe *failoverProbe) *time.Time {
	if probe == nil {
		return nil
	}
	return &probe.Answered
}

func (r *failoverRecord) timesTable(line func(string, ...any)) {
	t := r.Times
	at := func(name string, when *time.Time, resolution string) {
		if when == nil {
			line("| %s | not seen | | %s |", name, resolution)
			return
		}
		line("| %s | %s | %s | %s |", name, clockText(*when), tenths(when.Sub(t.Started)), resolution)
	}
	if t.Started.IsZero() {
		return
	}
	probe := fmt.Sprintf("a new attempt each %s", t.ProbeEvery)
	line("| Moment, by the driver's clock | UTC | After the start | Resolution |")
	line("| --- | --- | --- | --- |")
	at("Failover's command started", &t.Started, "exact")
	var ended *time.Time
	if end, ok := t.Operation.end(); ok {
		ended = &end
	}
	at("Failover's operation ended, as Google gives it", ended, "exact, by Google's clock")
	at("Failover's command read that it had ended", t.OperationRead, "exact")
	for _, database := range []struct {
		name  string
		times databaseTimes
	}{{"Database at its own address", t.Direct}, {"Database through the Auth Proxy", t.Proxied}} {
		at(database.name+": refused new connections from", database.times.Refused, probe)
		at(database.name+": last attempt that found no new server", database.times.LastWithout, probe)
		at(database.name+": first accepted a new connection again", answeredAt(database.times.Accepted), probe)
	}
	for _, s := range t.Servers {
		at(s.Name+": last probe that failed", s.LastFailed, "")
		at(s.Name+": first read served after it", answeredAt(s.Served), probe)
		at(s.Name+": first write acknowledged after it", answeredAt(s.Acknowledged), fmt.Sprintf("a new attempt each %s", t.WriteProbeEvery))
		if s.Returned != nil {
			at(s.Name+": read served and write acknowledged, after the load that follows", s.Returned, probe)
		}
	}
	line("")
	r.readingsTable(line)
}

func (r *failoverRecord) readingsTable(line func(string, ...any)) {
	line("| Database server | Read at | pg_postmaster_start_time() | pg_is_in_recovery() | current_database() | synchronous_commit | System identifier | Bytes of WAL since the last checkpoint's redo point |")
	line("| --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, path := range r.Times.paths() {
		for _, at := range []struct {
			when string
			read *databaseServer
		}{{"before the failover", path.Before}, {"at the first good answer after it", path.FirstGood}, {"at the end of the window", path.WindowEnd}} {
			if s := at.read; s == nil {
				line("| %s, %s | not read | | | | | | |", path.name, at.when)
			} else {
				wal := ""
				if s.WALSinceRedo != nil {
					wal = strconv.FormatInt(*s.WALSinceRedo, 10)
				}
				line("| %s, %s | %s | %s | %t | %s | %s | %s | %s |", path.name, at.when, clockText(s.Read), s.Started.Format(time.RFC3339Nano), s.InRecovery, s.Database, s.SynchronousCommit, s.SystemIdentifier, wal)
			}
		}
	}
	line("")
	if second := r.SecondStart; second != nil {
		line("PostgreSQL started a second time at %s, %s after its first start in the failover. Cloud SQL can start it twice in one operation, so this is no fault.\n",
			clockText(*second), tenths(second.Sub(r.Times.starts()[0].Started)))
	}
}

func (r *failoverRecord) countsTable(line func(string, ...any)) {
	if r.Match == nil {
		return
	}
	c := r.Match.Total
	line("| Writes | Count |")
	line("| --- | --- |")
	probes := ""
	if r.Load.Schedule != nil {
		probes = fmt.Sprintf("; %d of them from the run's own probes", r.Moments.Probes)
	}
	line("| Acknowledged | %d: %d before the database went away (%d in the last %s of that), %d until the failover's end, %d after it%s |",
		c.Acknowledged, r.Moments.Before, r.Moments.LastSeconds, failoverLastSeconds, r.Moments.During, r.Moments.After, probes)
	line("| Matched: the row is there once | %d |", c.Matched)
	line("| Matched: the row is there, and a later write replaced the value | %d |", c.Replaced)
	line("| Acknowledged and stores no row by design | %d |", c.StoredNothing)
	line("| **Missing** | **%d** |", c.Missing)
	line("| **Doubled** | **%d** |", c.Doubled)
	line("| **Not judged** | **%d** |", c.NotJudged)
	line("| Rows or events that no write explains | %d |", c.Unexplained)
	line("| Not acknowledged | %d: %d with no answer, %d refused or failed |", c.Unacknowledged, c.NoAnswer, c.Unacknowledged-c.NoAnswer)
	line("| Not acknowledged, with a row | %d |", c.WithRow)
	line("| Not acknowledged, without a row | %d |", c.WithoutRow)
	line("| Not acknowledged, and the database cannot tell | %d |", c.RowUnknown)
	line("")
	line("| Route | Table, key | Acknowledged | Matched | Replaced | No row by design | Missing | Doubled | Not judged | Not acknowledged: row / no row / cannot tell |")
	line("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, route := range r.Match.Routes {
		table := "no rule"
		if route.Table != "" {
			table = route.Table + ", " + route.Key
		} else if route.NotJudged == 0 && route.StoredNothing > 0 {
			table = "none"
		}
		line("| `%s` | %s | %d | %d | %d | %d | %d | %d | %d | %d / %d / %d |", route.Name, table, route.Acknowledged, route.Matched, route.Replaced,
			route.StoredNothing, route.Missing, route.Doubled, route.NotJudged, route.WithRow, route.WithoutRow, route.RowUnknown)
	}
	line("")
	for _, route := range r.Match.Routes {
		if len(route.Why) > 0 {
			line("- `%s`: %s.", route.Name, whyText(route.Why))
		}
	}
	for _, kind := range []struct {
		name   string
		writes []journalWrite
		count  int
	}{{"Missing", r.Match.Missing, c.Missing}, {"Doubled", r.Match.Doubled, c.Doubled}} {
		for _, w := range kind.writes {
			line("- %s: `%s %s`, answered %d at %s, %s.", kind.name, w.Method, w.Path, w.Status, clockText(w.Answered), namedText(w))
		}
		if more := kind.count - len(kind.writes); more > 0 {
			line("- %s: %d more in the journal.", kind.name, more)
		}
	}
	line("")
}

func (r *failoverRecord) controls(line func(string, ...any)) {
	if e := r.Earlier; e != nil {
		shown := "and at least one of each route that stores a row"
		switch {
		case len(e.Blind) > 0:
			shown = "but not each write of `" + strings.Join(e.Blind, "`, `") + "`"
		case e.Total.Missing == 0:
			shown = "so it is not shown to find one"
		}
		line("Control on the copy `%s`, made before the later writes: the same match finds %d of %d acknowledged writes missing, %s.\n", e.Instance, e.Total.Missing, e.Total.Acknowledged, shown)
	}
	if d := r.Double; d != nil {
		line("Control with one acknowledged comment added a second time, then rolled back: the same match counts %d doubled (%d without it). The same id a second time is impossible: `%s` refuses it.\n",
			d.After.Doubled, d.Before.Doubled, d.Constraint)
	}
}

func instanceText(instance map[string]any) string {
	var parts []string
	for _, key := range failoverInstanceFields {
		if value, ok := instance[key]; ok && value != nil && value != "" {
			text, isText := value.(string)
			if !isText {
				encoded, _ := json.Marshal(value)
				text = string(encoded)
			}
			parts = append(parts, key+" `"+text+"`")
		}
	}
	return strings.Join(parts, ", ")
}

func namedText(w journalWrite) string {
	var parts []string
	for _, name := range slices.Sorted(maps.Keys(w.Named)) {
		parts = append(parts, name+" `"+w.Named[name]+"`")
	}
	return strings.Join(parts, ", ")
}

func whyText(why map[string]int) string {
	var parts []string
	for _, text := range slices.Sorted(maps.Keys(why)) {
		parts = append(parts, fmt.Sprintf("%s (%d)", text, why[text]))
	}
	return strings.Join(parts, "; ")
}

// The report is made to be posted, and a connection's error names the database's address and user.
func withheld(text, field string) string {
	if text == "" {
		return ""
	}
	return fmt.Sprintf("%s gives the error under `%s`", failoverRecordFile, field)
}

func clockText(t time.Time) string { return t.UTC().Format("15:04:05.000") }

func tenths(d time.Duration) string { return fmt.Sprintf("%.1f s", d.Seconds()) }
