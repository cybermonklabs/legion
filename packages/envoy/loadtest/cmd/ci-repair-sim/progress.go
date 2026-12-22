package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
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

// heartbeat prints a progress line every progressEvery until ctx ends: the counts, then the
// listener's refusals and the notification stream's fill (streamText). The pod's $OUT is gone when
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
			if since, answer := sender.Refusing(time.Now()); since > 0 {
				line += fmt.Sprintf(", every send refused for %s (last answer: %s)", since.Round(time.Second), answer)
			}
			fmt.Println(line + "; " + obs.streamState())
		}
	}
}

// notificationStream is the stream the listener stores each delivery's copy on, which a full
// stream makes it refuse.
const notificationStream = "ENVOY_NOTIFICATIONS"

// streamState is streamText of the notification stream as the hub answers now.
func (ob *observers) streamState() string {
	if ob.nc == nil {
		return streamText(nil, errors.New("no NATS connection"))
	}
	js, err := ob.nc.JetStream()
	if err != nil {
		return streamText(nil, err)
	}
	return streamText(js.StreamInfo(notificationStream, nats.MaxWait(10*time.Second)))
}

// streamText is a stream's messages, its bytes against its byte limit in GiB, and its retention;
// UNKNOWN with the reason for a stream that could not be read.
func streamText(info *nats.StreamInfo, err error) string {
	if err != nil || info == nil {
		return fmt.Sprintf("stream %s UNKNOWN: %v", notificationStream, err)
	}
	const gib = 1 << 30
	return fmt.Sprintf("stream %s %d msgs, %.2f of %.2f GiB, %s retention", info.Config.Name, info.State.Msgs,
		float64(info.State.Bytes)/gib, float64(info.Config.MaxBytes)/gib, info.Config.Retention)
}

// watchRefusals checks refusing every interval until ctx ends, and calls stop once, naming the time
// and the listener's last answer, when the listener has refused every send for limit: a run whose
// every send is refused measures nothing more, and stopping it keeps its files, which a Job
// deadline's kill loses.
func watchRefusals(ctx context.Context, refusing func(time.Time) (time.Duration, string), limit, every time.Duration, stop func(reason string)) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if since, answer := refusing(now); since >= limit {
				stop(fmt.Sprintf("the listener refused every send for %s, from %s; its last answer: %s",
					since.Round(time.Second), now.Add(-since).UTC().Format(time.RFC3339), answer))
				return
			}
		}
	}
}
