package main

import (
	"context"
	"fmt"
	"time"
)

// progressEvery is how often the run prints where it is while it sends and while it waits.
const progressEvery = 5 * time.Minute

// Sent counts the deliveries that went out, and of those the ones the listener did not take (it
// refused them, or it never answered). A withheld delivery went out in neither count.
func (s *Sender) Sent() (sent, failed int) {
	for i := range s.SentAt {
		if s.SentAt[i].Load() == 0 {
			continue
		}
		sent++
		if !s.Delivered(i) {
			failed++
		}
	}
	return sent, failed
}

// owedApplied counts the withheld objects a route owes, and those the record already holds.
func (ob *observers) owedApplied() (applied, owed int) {
	ob.mu.Lock()
	defer ob.mu.Unlock()
	for _, it := range ob.items {
		if it.Route == RouteNone {
			continue
		}
		owed++
		if it.Applied != nil {
			applied++
		}
	}
	return applied, owed
}

// progressLine is what one heartbeat says: the stage, how long it has run, the deliveries sent of
// the world's, and the withheld objects the record holds of those a route owes.
func progressLine(stage string, since time.Duration, sent, deliveries, applied, owed int) string {
	return fmt.Sprintf("progress: %s, %s in, %d of %d deliveries sent, %d of %d owed objects applied",
		stage, since.Round(time.Second), sent, deliveries, applied, owed)
}

// heartbeat prints a progress line every progressEvery until ctx ends. The pod's $OUT is gone when
// the Job ends, so a run its deadline kills leaves only what it printed.
func heartbeat(ctx context.Context, stage string, started time.Time, sender *Sender, obs *observers, deliveries int) {
	ticker := time.NewTicker(progressEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sent, failed := sender.Sent()
			applied, owed := obs.owedApplied()
			line := progressLine(stage, time.Since(started), sent, deliveries, applied, owed)
			if failed > 0 {
				line += fmt.Sprintf(", %d sends the listener refused", failed)
			}
			fmt.Println(line)
		}
	}
}
