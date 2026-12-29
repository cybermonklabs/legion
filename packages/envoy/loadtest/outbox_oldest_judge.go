package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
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

func outboxOldestMeasure(readings []outboxOldestRead, from, to time.Time, windowReason string) measure {
	m := measure{ID: "outbox.oldest_owner_destination.age.p99", Unit: unitSeconds, Limit: new(2.0), Comparison: compareAtMost, State: measureUnmeasured}
	m.Reason = "bounded server OldestOwed reads (2 s each), every 5 s; owner and destination keys remain in private " + outboxOldestFile
	unavailable := func(why string) measure {
		m.Reason += "; " + why
		return m
	}
	if windowReason != "" {
		return unavailable(windowReason)
	}
	var reads []outboxOldestRead
	for _, r := range readings {
		if !r.ObservedAt.Before(from) && r.ObservedAt.Before(to) {
			reads = append(reads, r)
		}
	}
	if len(reads) == 0 {
		return unavailable("no bounded oldest-owner observation in the busiest minute")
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
			if r.Since == nil || r.Since.IsZero() || r.Since.After(r.ObservedAt) || r.EventID == nil || r.Owner == nil || len(r.Destinations) == 0 || r.Error != nil {
				return unavailable("an owed reading lacks a complete owner and destination observation")
			}
			for _, d := range r.Destinations {
				if !slices.Contains(outboxDestinationKinds, d.Kind) {
					return unavailable("an owed reading has an unsupported destination kind")
				}
			}
			age = r.ObservedAt.Sub(*r.Since).Seconds()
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
		return unavailable("oldest-owner reads do not cover the busiest minute's end within 10 s")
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
	m.Reason += fmt.Sprintf("; busiest minute [%s, %s); %d observations; nearest-rank p99 is their maximum; oldest owner's state %s at %s, destination kinds %v; find the owner and keys by observed_at in the private file",
		from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano), len(ages), oldest.State, oldest.ObservedAt.Format(time.RFC3339Nano), kinds)
	return m
}
