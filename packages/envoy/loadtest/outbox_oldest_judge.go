package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"time"
)

func readOutboxOldest(path string) ([]outboxOldestRead, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	var out []outboxOldestRead
	for scanner.Scan() {
		var r outboxOldestRead
		if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("read %s: %w", outboxOldestFile, err)
		}
		out = append(out, r)
	}
	return out, scanner.Err()
}

func outboxOldestMeasure(readings []outboxOldestRead, from, to time.Time, windowReason string, uncertainty float64) measure {
	return outboxOldestWindowMeasure(readings, from, to, windowReason, "outbox.oldest_owner_destination.age.p99", "busiest request minute", uncertainty)
}

func outboxOldestWindowMeasure(readings []outboxOldestRead, from, to time.Time, windowReason, id, context string, uncertainty float64) measure {
	m := measure{ID: id, Unit: unitSeconds, Limit: new(2.0), Comparison: compareAtMost, State: measureUnmeasured}
	m.Reason = "bounded server OldestOwed reads (2 s each), every 5 s; owner and destination keys remain in private " + outboxOldestFile
	unavailable := func(why string) measure {
		m.Reason += "; " + why
		return m
	}
	if windowReason != "" {
		return unavailable(windowReason)
	}
	var reads []outboxOldestRead
	if uncertainty < 0 || math.IsNaN(uncertainty) || math.IsInf(uncertainty, 0) {
		return unavailable("start/end measured clock uncertainty is missing or invalid")
	}
	for _, r := range readings {
		if !r.ObservedAt.Before(from) && r.ObservedAt.Before(to) {
			reads = append(reads, r)
		}
	}
	if len(reads) == 0 {
		return unavailable("no bounded oldest-owner observation in this minute")
	}
	slices.SortFunc(reads, func(a, b outboxOldestRead) int { return a.ObservedAt.Compare(b.ObservedAt) })
	previous, peak, below := from, -1.0, int64(0)
	var ages []float64
	var oldest outboxOldestRead
	for _, r := range reads {
		if r.ObservedAt.Sub(previous) > 10*time.Second {
			return unavailable("oldest-owner reads leave a gap above 10 s")
		}
		previous = r.ObservedAt
		age := 0.0
		switch r.State {
		case "none":
			if r.EventID != nil || r.Owner != nil || r.Since != nil || len(r.Destinations) != 0 || r.Error != nil {
				return unavailable("a none reading contains a partial oldest owner")
			}
		case "owed":
			if r.Since == nil || r.Since.IsZero() || r.EventID == nil || r.Owner == nil || len(r.Destinations) == 0 || r.Error != nil {
				return unavailable("an owed reading lacks a complete owner and destination observation")
			}
			if r.ReadDurationSeconds == nil || r.ReadDurationSeconds.Total == nil || *r.ReadDurationSeconds.Total <= 0 || math.IsNaN(*r.ReadDurationSeconds.Total) || math.IsInf(*r.ReadDurationSeconds.Total, 0) {
				return unavailable("an owed reading has no valid measured read duration")
			}
			if r.Since.Sub(r.ObservedAt).Seconds() > *r.ReadDurationSeconds.Total+uncertainty {
				return unavailable("an owed timestamp is ahead of the measured read interval and clock bound")
			}
			for _, d := range r.Destinations {
				if !slices.Contains(outboxDestinationKinds, d.Kind) {
					return unavailable("an owed reading has an unsupported destination kind")
				}
			}
			age = max(0, r.ObservedAt.Sub(*r.Since).Seconds()) + uncertainty
		default:
			return unavailable("an oldest-owner read failed or was unavailable")
		}
		if age > peak {
			peak, oldest = age, r
		}
		if age <= 2 {
			below++
		}
		ages = append(ages, age)
	}
	if to.Sub(previous) > 10*time.Second {
		return unavailable("oldest-owner reads do not cover this minute's end within 10 s")
	}
	slices.Sort(ages)
	value := ages[len(ages)-1]
	m.Value, m.State = &value, measurePass
	if value > 2 {
		m.State = measureFail
	}
	m.Basis = &measureBasis{AtOrBelow: below, Total: int64(len(ages))}
	var kinds []string
	for _, d := range oldest.Destinations {
		kinds = append(kinds, d.Kind)
	}
	m.Reason += fmt.Sprintf("; %s [%s, %s); %d observations; nearest-rank p99 is their maximum; oldest owner's state %s at %s, destination kinds %v; find the owner and keys by observed_at in the private file",
		context, from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano), len(ages), oldest.State, oldest.ObservedAt.Format(time.RFC3339Nano), kinds)
	return m
}

func outboxOldestTimingMeasures(readings []outboxOldestRead, window reportWindow) []measure {
	if len(readings) == 0 || !window.To.After(window.From) {
		return nil
	}
	to := window.To
	if limit := window.From.Add(time.Hour); limit.Before(to) {
		to = limit
	}
	elapsed := to.Sub(window.From).Seconds()
	phases := []struct {
		name string
		get  func(*outboxOldestDurations) *float64
	}{
		{"total", func(d *outboxOldestDurations) *float64 { return d.Total }},
		{"postgres", func(d *outboxOldestDurations) *float64 { return d.Postgres }},
		{"role_claim", func(d *outboxOldestDurations) *float64 { return d.RoleClaim }},
		{"session", func(d *outboxOldestDurations) *float64 { return d.Session }},
	}
	var samples, unavailable, timeouts int
	var firstAt, lastAt time.Time
	series := make([][]float64, len(phases))
	totals := make([]float64, len(phases))
	missingTiming := false
	for _, r := range readings {
		if r.ObservedAt.Before(window.From) || !r.ObservedAt.Before(to) {
			continue
		}
		samples++
		if firstAt.IsZero() || r.ObservedAt.Before(firstAt) {
			firstAt = r.ObservedAt
		}
		if r.ObservedAt.After(lastAt) {
			lastAt = r.ObservedAt
		}
		if r.State != "none" && r.State != "owed" {
			unavailable++
			if r.Error != nil && (*r.Error == "timeout" || strings.Contains(*r.Error, "deadline exceeded")) {
				timeouts++
			}
		}
		if r.ReadDurationSeconds == nil {
			missingTiming = true
			continue
		}
		for i, p := range phases {
			v := p.get(r.ReadDurationSeconds)
			if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 || (p.name == "total" && *v <= 0) {
				missingTiming = true
				continue
			}
			series[i] = append(series[i], *v)
			totals[i] += *v
		}
	}
	var out []measure
	observedSpan := 0.0
	if !firstAt.IsZero() && lastAt.After(firstAt) {
		observedSpan = lastAt.Sub(firstAt).Seconds()
	}
	context := fmt.Sprintf("first-hour window [%s, %s), window wall %.3f s, observed span %.3f s; %d samples, %d unavailable, %d timeouts",
		window.From.UTC().Format(time.RFC3339Nano), to.UTC().Format(time.RFC3339Nano), elapsed, observedSpan, samples, unavailable, timeouts)
	for i, p := range phases {
		id := "outbox.oldest_owner_destination.read_duration." + p.name + ".p95"
		if samples == 0 || missingTiming || len(series[i]) != samples {
			out = append(out, measure{ID: id, Unit: unitSeconds, State: measureUnmeasured,
				Reason: context + "; phase timing unavailable (missing or invalid read_duration_seconds)"})
			continue
		}
		slices.Sort(series[i])
		idx := max(0, int(math.Ceil(0.95*float64(len(series[i]))))-1)
		m := diagnostic(id, series[i][idx], unitSeconds)
		m.Reason = fmt.Sprintf("%s; summed %s phase %.6f s, nearest-rank p95 %.6f s (parallel phase sums may exceed total)",
			context, p.name, totals[i], series[i][idx])
		out = append(out, m)
	}
	sm := diagnostic("outbox.oldest_owner_destination.read_duration.samples", float64(samples), unitCount)
	sm.Reason = context
	tm := diagnostic("outbox.oldest_owner_destination.read_duration.timeouts", float64(timeouts), unitCount)
	tm.Reason = context
	return append(out, sm, tm)
}
