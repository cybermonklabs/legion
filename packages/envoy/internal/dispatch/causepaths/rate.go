package causepaths

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

// RequestMessage is the message of the access log's line, which Dispatch writes once for each
// request it served when the request ends (cmd/dispatch's README, "Access log").
const RequestMessage = "dispatch: request"

// Rate is the access log's request count over [From, To).
type Rate struct {
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Requests int64     `json:"requests"`
	// PerSecond is Requests over the span's seconds.
	PerSecond float64 `json:"per_second"`
	// BySource is each process's share of Requests.
	BySource map[string]int64 `json:"by_source"`
}

// CountRequests counts the access log's lines of logs whose time is in [from, to), reading each log
// whole (longtx.Each).
func CountRequests(logs []longtx.Log, from, to time.Time) (Rate, error) {
	if !to.After(from) {
		return Rate{}, fmt.Errorf("the span %s to %s is empty", longtx.Stamp(from), longtx.Stamp(to))
	}
	reading, err := readSpan(logs, from, to)
	if err != nil {
		return Rate{}, err
	}
	return reading.rate(), nil
}

// rate is the access log's count of a reading.
func (r spanReading) rate() Rate {
	rate := Rate{From: r.from, To: r.to, BySource: r.requests}
	for _, count := range r.requests {
		rate.Requests += count
	}
	rate.PerSecond = float64(rate.Requests) / r.to.Sub(r.from).Seconds()
	return rate
}

// LoadWait is how long after a roll the check looks for a qualifying hour before it reports the
// production-load proof as pending.
const LoadWait = 7 * 24 * time.Hour

// FirstHour is the first whole hour after roll: the hour that starts at roll, where roll is on the
// hour, and otherwise the next.
func FirstHour(roll time.Time) time.Time {
	hour := roll.UTC().Truncate(time.Hour)
	if hour.Before(roll) {
		hour = hour.Add(time.Hour)
	}
	return hour
}

// HourEvidence is one hour's logs: at least the lines of the access log and of the observer's
// lifecycle that every process wrote from longtx.After before the hour to longtx.After after it.
type HourEvidence struct {
	From time.Time
	Logs []longtx.Log
}

// Hour is one hour as ChooseHour judged it.
type Hour struct {
	Rate Rate `json:"rate"`
	// Processes is every process that served or stopped in the hour (Enumerate).
	Processes Enumeration `json:"processes"`
	// Qualifies is whether the hour is as busy as the baseline and every process of it writes
	// the transaction log; Why says why not.
	Qualifies bool     `json:"qualifies"`
	Why       []string `json:"why,omitempty"`
}

// The values of Load.Status.
const (
	// LoadQualified is a load with a qualifying hour, the first.
	LoadQualified = "qualified"
	// LoadPending is a load whose hours reach LoadWait after the roll with none qualifying.
	LoadPending = "pending"
	// LoadMore is a load with no qualifying hour among the hours given, which end before
	// LoadWait after the roll: the next hour must be read.
	LoadMore = "more"
)

// Load is the choice of the hour the production check judges: the sampled interval's request rate,
// the roll, each hour after it in turn up to the first that qualifies, and that hour.
type Load struct {
	Baseline Rate      `json:"baseline"`
	Roll     time.Time `json:"roll"`
	Hours    []Hour    `json:"hours"`
	Status   string    `json:"status"`
	// Chosen is the first qualifying hour's start, zero where none qualifies.
	Chosen time.Time `json:"chosen,omitzero"`
}

// ChosenHour answers the hour Chosen names, and false where none does.
func (l Load) ChosenHour() (Hour, bool) {
	for _, hour := range l.Hours {
		if !l.Chosen.IsZero() && hour.Rate.From.Equal(l.Chosen) {
			return hour, true
		}
	}
	return Hour{}, false
}

// ChooseHour judges each hour of hours in turn, from the first whole hour after roll (FirstHour),
// which hours must start at, one hour after another, and stops at the first in which requests per
// second are at least baseline's and every process that served or stopped in it (Enumerate, from
// events and the hour's logs) writes the transaction log. Where none qualifies it is pending once
// the hours reach LoadWait after roll, and otherwise wants the next hour (LoadMore).
func ChooseHour(baseline Rate, roll time.Time, hours []HourEvidence, events []Event, prefix string) (Load, error) {
	load := Load{Baseline: baseline, Roll: roll, Hours: []Hour{}}
	want := FirstHour(roll)
	for _, evidence := range hours {
		if !evidence.From.Equal(want) {
			return Load{}, fmt.Errorf("the hours must run one after another from %s, the first whole hour after the roll, and the next is %s, not %s", longtx.Stamp(FirstHour(roll)), longtx.Stamp(want), longtx.Stamp(evidence.From))
		}
		to := want.Add(time.Hour)
		reading, err := readSpan(evidence.Logs, want, to)
		if err != nil {
			return Load{}, err
		}
		hour := Hour{Rate: reading.rate(), Processes: reading.enumerate(prefix, events)}
		if hour.Rate.PerSecond < baseline.PerSecond {
			hour.Why = append(hour.Why, fmt.Sprintf("%.3f requests per second, below the baseline's %.3f", hour.Rate.PerSecond, baseline.PerSecond))
		}
		if len(hour.Processes.Processes) == 0 {
			hour.Why = append(hour.Why, "no process served")
		}
		for _, process := range hour.Processes.Processes {
			if !process.Logger {
				hour.Why = append(hour.Why, process.Source+" writes no transaction log")
			}
		}
		hour.Qualifies = len(hour.Why) == 0
		load.Hours = append(load.Hours, hour)
		if hour.Qualifies {
			load.Status, load.Chosen = LoadQualified, want
			return load, nil
		}
		want = to
	}
	load.Status = LoadMore
	if !want.Before(roll.Add(LoadWait)) {
		load.Status = LoadPending
	}
	return load, nil
}
