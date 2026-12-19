package envoyload

// binding_gauges.go is H10C's comparison of the live-session and role gauges (COUNTERS.md,
// "Binding freshness affects metrics only (H10C)"): comparison.binding_gauges, which keeps each
// process generation's evidence of the freshness cases (binding_gauge_cases.go); the rule of the
// class binding-fresh-contribution; the harness value of a gauge row; and the readers of
// traffic.binding-gauges and traffic.binding-freshness.
//
// A process contributes only while it owns delivery, is not stopping, and holds positive binding
// evidence of its current generation and subscription subject younger than 90 seconds on its
// metric-freshness clock, measured from the read's start. The readers derive that freshness from
// the positive reads the record keeps, never from a stamp the collector writes, and judge each
// expected contribution and each served sample again: a process that contributes nothing serves no
// sample, never a sample of 0.

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// BindingGaugeComparison is comparison.binding_gauges (comparison-v1's $defs.binding_gauges).
type BindingGaugeComparison struct {
	Processes []BindingGaugeProcess `json:"processes"`
	Verdict   RowVerdict            `json:"verdict"`
}

// NewBindingGaugeComparison is the comparison of the freshness cases' records: every process of
// each, and the cases' own verdict, which no reader takes.
func NewBindingGaugeComparison(records ...GaugeCaseRecord) BindingGaugeComparison {
	c := BindingGaugeComparison{Processes: []BindingGaugeProcess{}, Verdict: RowPass}
	for _, r := range records {
		c.Processes = append(c.Processes, r.Processes...)
		if r.Verdict != VerdictPass {
			c.Verdict = RowFail
		}
	}
	if len(records) == 0 {
		c.Verdict = RowIncomplete
	}
	return c
}

// ParseBindingGauges reads comparison.binding_gauges, nil where the record makes no such
// comparison.
func ParseBindingGauges(raw json.RawMessage) (*BindingGaugeComparison, error) {
	if !presentJSON(raw) {
		return nil, nil
	}
	var c BindingGaugeComparison
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("comparison.binding_gauges: %w", err)
	}
	return &c, nil
}

// Write stores c as rec's binding gauge comparison.
func (c BindingGaugeComparison) Write(rec *ComparisonRecord) error {
	data, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("comparison.binding_gauges: %w", err)
	}
	rec.BindingGauges = data
	return nil
}

// The kinds of result that refresh nothing (comparison-v1's no_refresh[].kind).
var bindingNoRefreshKinds = []string{"failed_read", "skipped", "old_generation", "old_subject", "nil_probe"}

// bindingCurrent is p's current binding generation and subject: those of its latest bind, which the
// private holder of its binds reports, or, where the record keeps none, of its latest positive read
// on its subscription subject. A read of another generation or subject refreshes nothing.
func bindingCurrent(p BindingGaugeProcess) (generation, subject string, ok bool) {
	var latest time.Time
	for _, e := range p.PositiveEvidence {
		if e.Kind == "bind" && (generation == "" || e.ReadStartedAt.After(latest)) {
			generation, subject, latest = e.Generation, e.Subject, e.ReadStartedAt
		}
	}
	if generation != "" {
		return generation, subject, true
	}
	for _, e := range p.PositiveEvidence {
		if e.Subject == p.SubscriptionSubject && (generation == "" || e.ReadStartedAt.After(latest)) {
			generation, latest = e.Generation, e.ReadStartedAt
		}
	}
	return generation, p.SubscriptionSubject, generation != ""
}

// bindingMetricAt is p's metric-freshness clock at host time at: the reading of its last move at or
// before at, and false where it had not moved by then.
func bindingMetricAt(p BindingGaugeProcess, at time.Time) (time.Time, bool) {
	var reading time.Time
	moved := false
	for _, m := range p.MetricClock {
		if !m.HostAt.After(at) && (!moved || m.MetricClockAt.After(reading)) {
			reading, moved = m.MetricClockAt, true
		}
	}
	return reading, moved
}

// bindingFreshness is p's freshness at host time at: whether a positive read of its current
// generation and subject started at or before its metric clock's reading then, the age of the
// latest such read from its start, and whether that age is under 90 seconds. On a clock that had
// not moved, which stands still in the observation build, every such read started at its one
// reading, so the age is 0.
type bindingFreshness struct {
	has   bool
	age   time.Duration
	fresh bool
	moved bool
}

func bindingFreshAt(p BindingGaugeProcess, at time.Time) bindingFreshness {
	generation, subject, ok := bindingCurrent(p)
	if !ok {
		return bindingFreshness{}
	}
	metric, moved := bindingMetricAt(p, at)
	var latest time.Time
	for _, e := range p.PositiveEvidence {
		if e.Generation != generation || e.Subject != subject || moved && e.ReadStartedAt.After(metric) {
			continue
		}
		if e.ReadStartedAt.After(latest) {
			latest = e.ReadStartedAt
		}
	}
	if latest.IsZero() {
		return bindingFreshness{moved: moved}
	}
	f := bindingFreshness{has: true, moved: moved}
	if moved {
		f.age = metric.Sub(latest)
	}
	f.fresh = f.age < bindingEvidenceBound
	return f
}

// expired is whether the freshness ended at the 90-second bound: a read the moved clock left 90
// seconds or more behind.
func (f bindingFreshness) expired() bool { return f.has && f.moved && !f.fresh }

// bindingScrape is one scrape of a process: its host time and its samples.
type bindingScrape struct {
	at      time.Time
	samples []BindingGaugeSample
}

// bindingScrapesOf is p's samples grouped by the scrape they came from, in time order.
func bindingScrapesOf(p BindingGaugeProcess) []bindingScrape {
	var out []bindingScrape
	for _, s := range p.Samples {
		i := slices.IndexFunc(out, func(b bindingScrape) bool { return b.at.Equal(s.At) })
		if i < 0 {
			out = append(out, bindingScrape{at: s.At})
			i = len(out) - 1
		}
		out[i].samples = append(out[i].samples, s)
	}
	slices.SortStableFunc(out, func(a, b bindingScrape) int { return a.at.Compare(b.at) })
	return out
}

// serves is the scrape's present samples: the live sessions summed over their label sets, its
// roles, and whether it served any sample of either series.
func (s bindingScrape) serves() (sessions float64, roles *float64, present bool) {
	for _, x := range s.samples {
		if !x.Sample.Present || x.Sample.Value == nil {
			continue
		}
		present = true
		if x.Series == rolesHeldSeries {
			roles = new(*x.Sample.Value)
		} else {
			sessions += *x.Sample.Value
		}
	}
	return sessions, roles, present
}

// bindingPair is the scrape that shows expected contribution e: for a contribution the latest
// scrape at or before it, which met the stated counts; for none the first scrape at or after it,
// nil where the process served no later scrape.
func bindingPair(scrapes []bindingScrape, e BindingGaugeExpected) *bindingScrape {
	if e.Contributes {
		for i := len(scrapes) - 1; i >= 0; i-- {
			if !scrapes[i].at.After(e.At) {
				return &scrapes[i]
			}
		}
		return nil
	}
	for i := range scrapes {
		if !scrapes[i].at.Before(e.At) {
			return &scrapes[i]
		}
	}
	return nil
}

// otherContributor is whether a process of p's machine other than p was expected to contribute at
// at: its last expected entry at or before at says so.
func otherContributor(c BindingGaugeComparison, p BindingGaugeProcess, at time.Time) bool {
	for _, q := range c.Processes {
		if q.InstanceID == p.InstanceID || q.MachineID != p.MachineID {
			continue
		}
		var last *BindingGaugeExpected
		for i := range q.Expected {
			if !q.Expected[i].At.After(at) && (last == nil || !q.Expected[i].At.Before(last.At)) {
				last = &q.Expected[i]
			}
		}
		if last != nil && last.Contributes {
			return true
		}
	}
	return false
}

// bindingGaugeParts is the parts of both clauses from c: traffic.binding-gauges judges each
// expected contribution against its scrape, a process expected to contribute serving the stated
// counts and one expected to contribute nothing serving no sample, which a process of a machine
// whose other process contributes, or one whose evidence did not expire, fails there;
// traffic.binding-freshness judges each expected contribution's freshness again from the positive
// reads, a process whose evidence expired serving no sample, and the checks that the metric clock
// moved nothing else.
func bindingGaugeParts(c BindingGaugeComparison) (gauges, freshness []ClauseVerdict) {
	const g, f = "traffic.binding-gauges", "traffic.binding-freshness"
	add := func(into *[]ClauseVerdict, clause string, status ClauseStatus, format string, args ...any) {
		*into = append(*into, ClauseVerdict{ID: clause, Status: status, Detail: fmt.Sprintf(format, args...)})
	}
	machines := map[string]int{}
	expiry := false
	for _, p := range c.Processes {
		machines[p.MachineID]++
		who := p.InstanceID
		valid := true
		for _, e := range p.PositiveEvidence {
			if e.Generation == "" || e.Subject == "" || e.ReadStartedAt.IsZero() {
				add(&freshness, f, ClauseIncomplete, "%s keeps a positive read with no generation, subject or read start: it cannot be told from an old generation's, so no freshness of it is judged", who)
				valid = false
			}
		}
		for _, n := range p.NoRefresh {
			if !slices.Contains(bindingNoRefreshKinds, n.Kind) {
				add(&freshness, f, ClauseIncomplete, "%s keeps a result of the kind %q, none that refreshes nothing", who, n.Kind)
			}
		}
		if !p.Unchanged.RealAPICutTime || !p.Unchanged.RealCensusBaselineTime {
			add(&freshness, f, ClauseFail, "%s's served API cut time or census baseline time moved with the metric clock (real API cut time %t, real baseline time %t)",
				who, p.Unchanged.RealAPICutTime, p.Unchanged.RealCensusBaselineTime)
		}
		if len(p.MetricClock) > 0 && (!p.Unchanged.DeliveryOwned || !p.Unchanged.NoRelayingFalse) {
			add(&freshness, f, ClauseFail, "%s's metric clock moved and its delivery ownership changed or it logged relaying=false (owned %t, no relaying=false %t): metric expiry changes nothing else",
				who, p.Unchanged.DeliveryOwned, p.Unchanged.NoRelayingFalse)
		}
		scrapes := bindingScrapesOf(p)
		for _, e := range p.Expected {
			at := e.At.Format(time.RFC3339Nano)
			fresh := bindingFreshness{}
			if valid {
				fresh = bindingFreshAt(p, e.At)
			}
			s := bindingPair(scrapes, e)
			if e.Contributes {
				switch {
				case !valid:
				case !fresh.has:
					add(&freshness, f, ClauseFail, "%s is expected to contribute at %s and holds no positive read of its current generation and subject by then", who, at)
				case !fresh.fresh:
					add(&freshness, f, ClauseFail, "%s is expected to contribute at %s, %s after its last positive read started: past the 90-second bound", who, at, fresh.age)
				default:
					add(&freshness, f, ClausePass, "%s's last positive read is %s old at %s", who, fresh.age, at)
				}
				switch {
				case e.Sessions == nil || e.Roles == nil:
					add(&gauges, g, ClauseIncomplete, "%s's expected contribution at %s states no counts", who, at)
				case s == nil:
					add(&gauges, g, ClauseIncomplete, "%s has no scrape at or before its expected contribution at %s", who, at)
				default:
					sessions, roles, _ := s.serves()
					if sessions != float64(*e.Sessions) || roles == nil || *roles != float64(*e.Roles) {
						add(&gauges, g, ClauseFail, "%s serves %v live sessions and %s roles at %s, and contributes %d and %d", who, sessions, ptrString(roles), s.at.Format(time.RFC3339Nano), *e.Sessions, *e.Roles)
					} else {
						add(&gauges, g, ClausePass, "%s serves the stated %d live sessions and %d roles", who, *e.Sessions, *e.Roles)
					}
				}
				continue
			}
			if fresh.expired() {
				expiry = true
			}
			var served bool
			var sessions float64
			var roles *float64
			if s != nil {
				sessions, roles, served = s.serves()
			}
			switch {
			case !served && fresh.expired():
				add(&freshness, f, ClausePass, "%s serves no sample at %s, %s after its last positive read started", who, at, fresh.age)
			case !served:
				add(&gauges, g, ClausePass, "%s serves no sample at %s, when it contributes nothing", who, at)
			case fresh.expired():
				add(&freshness, f, ClauseFail, "%s serves %v live sessions and %s roles at %s, %s after its last positive read started: expired evidence contributes nothing, and no sample is no sample of 0",
					who, sessions, ptrString(roles), at, fresh.age)
			case otherContributor(c, p, e.At):
				add(&gauges, g, ClauseFail, "%s serves %v live sessions and %s roles at %s while another process of machine %s contributes: a machine's processes are never counted by its id",
					who, sessions, ptrString(roles), at, p.MachineID)
			default:
				add(&gauges, g, ClauseFail, "%s serves %v live sessions and %s roles at %s, when it contributes nothing: no sample is no sample of 0", who, sessions, ptrString(roles), at)
			}
		}
	}
	if !slices.ContainsFunc(c.Processes, func(p BindingGaugeProcess) bool { return machines[p.MachineID] > 1 }) {
		add(&gauges, g, ClauseIncomplete, "the comparison holds no second process of a machine: runs/h-v-traffic-binding-owned.yaml makes it")
	}
	if !expiry {
		add(&freshness, f, ClauseIncomplete, "the comparison shows no evidence reaching the 90-second bound: runs/h-v-traffic-binding-expiry.yaml makes it")
	}
	return gauges, freshness
}

// bindingGaugesReader reads clause from rec's binding gauge comparison.
func bindingGaugesReader(clause string) CountersClauseReader {
	return func(rec *ComparisonRecord) ClauseVerdict {
		c, err := ParseBindingGauges(rec.BindingGauges)
		switch {
		case err != nil:
			return ClauseVerdict{ID: clause, Status: ClauseIncomplete, Detail: err.Error()}
		case c == nil || len(c.Processes) == 0:
			return ClauseVerdict{ID: clause, Status: ClauseIncomplete, Detail: "the record holds no binding gauge comparison: binding_gauges.go fills comparison.binding_gauges"}
		}
		gauges, freshness := bindingGaugeParts(*c)
		parts := gauges
		if clause == "traffic.binding-freshness" {
			parts = freshness
		}
		return worstVerdict(clause, parts)
	}
}

// BindingContributor is one listener process at a scrape, as the harness's ledgers and its own
// reads of the process's binding evidence give it: whether it owns delivery, is stopping, and
// holds positive evidence younger than 90 seconds, and the ledger's count of the row's label set
// that it would contribute.
type BindingContributor struct {
	InstanceID string
	Owned      bool
	Stopping   bool
	Fresh      bool
	Count      float64
}

// BindingGaugeRowEvidence is what the rule of a live-session or role row reads beside its values:
// the instance ids of the fresh contributing processes the harness's value counts, and of every
// process.
type BindingGaugeRowEvidence struct {
	Contributors []string
	Processes    []string
}

// BindingGaugeHarnessValue is the harness's value of series with labels, envoy_live_sessions or
// envoy_roles_held: the counts of the fresh contributing processes alone, each owning delivery, not
// stopping and holding fresh evidence, never every process sharing a machine id.
func BindingGaugeHarnessValue(series string, labels map[string]string, processes []BindingContributor) HarnessValue {
	v := HarnessValue{Program: cmdListener, Series: series, Labels: labels}
	ev := BindingGaugeRowEvidence{}
	var sum float64
	for _, p := range processes {
		ev.Processes = append(ev.Processes, p.InstanceID)
		if p.Owned && !p.Stopping && p.Fresh {
			ev.Contributors = append(ev.Contributors, p.InstanceID)
			sum += p.Count
		}
	}
	v.Value, v.Extension = new(sum), ev
	return v
}

// bindingRowRule is the rule of binding-fresh-contribution: no process outside the fresh
// contributing set serves a sample, and the served total is within 1% of the contributors' counts.
func bindingRowRule(ev SeriesEvidence) Judgement {
	j := Judgement{Tolerance: classTolerance(ev.Class), ProgramValue: ev.Program}
	verdict := func(v RowVerdict, format string, args ...any) Judgement {
		j.Verdict, j.Reason = v, fmt.Sprintf(format, args...)
		return j
	}
	row, ok := ev.Extension.(BindingGaugeRowEvidence)
	if !ok {
		return verdict(RowIncomplete, "binding_gauges.go reads the row's contributing processes, which its harness value lacks")
	}
	for _, s := range ev.Listeners {
		if s.Value != nil && !slices.Contains(row.Contributors, s.InstanceID) {
			return verdict(RowFail, "%s serves a sample and is no fresh contributing process: a machine's processes are never counted by its id", s.InstanceID)
		}
	}
	switch {
	case ev.Program == nil:
		return verdict(RowIncomplete, "the program served no sample")
	case ev.Harness == nil:
		return verdict(RowIncomplete, "the harness has no count of the contributing processes")
	}
	p, h := *ev.Program, *ev.Harness
	if d := p - h; d > relativeTolerance*h || -d > relativeTolerance*h {
		return verdict(RowFail, "%v differs from the fresh contributing processes' %v by more than 1%%", p, h)
	}
	return verdict(RowPass, "%v is within 1%% of the fresh contributing processes' %v", p, h)
}

func init() {
	RegisterEvidenceClassRule(ClassBindingFreshContribution, bindingRowRule)
	for _, clause := range []string{"traffic.binding-gauges", "traffic.binding-freshness"} {
		RegisterCountersClauseReader(clause, bindingGaugesReader(clause))
	}
}
