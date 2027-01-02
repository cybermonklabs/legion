package fanouttest

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// ClockReading is how far the clock of each server's machine stood ahead of this process's, in seconds, and
// how much each answer can be wrong, which is half of the time that it took. The log's own servers come last.
type ClockReading struct {
	At      time.Time `json:"at"`
	Ahead   []float64 `json:"ahead"`
	Unknown []float64 `json:"unknown"`
}

const clockTries = 5

func (r *Rig) readClocks(ctx context.Context) (ClockReading, error) {
	reading := ClockReading{Ahead: make([]float64, len(r.hosts)), Unknown: make([]float64, len(r.hosts))}
	for i := range r.hosts {
		for try := range clockTries {
			var there time.Time
			asked := time.Now()
			if err := r.ask(ctx, i, askClock, memberAsk{}, &there); err != nil {
				return reading, err
			}
			half := time.Since(asked) / 2
			if try == 0 || half.Seconds() < reading.Unknown[i] {
				reading.Ahead[i], reading.Unknown[i] = there.Sub(asked.Add(half)).Seconds(), half.Seconds()
			}
		}
	}
	return reading, nil
}

// ReadClocks asks the members at hosts, which want to hear word, for nothing but their clocks.
func ReadClocks(ctx context.Context, word string, hosts []string) (ClockReading, error) {
	at := time.Now()
	reading, err := (&Rig{hosts: hosts, word: word, client: http.DefaultClient}).readClocks(ctx)
	reading.At = at
	return reading, err
}

func (s *Sets) readClocks(ctx context.Context) (ClockReading, error) {
	all := ClockReading{At: time.Now()}
	for _, r := range s.each() {
		reading, err := r.readClocks(ctx)
		if err != nil {
			return all, err
		}
		all.Ahead, all.Unknown = append(all.Ahead, reading.Ahead...), append(all.Unknown, reading.Unknown...)
	}
	return all, nil
}

// WatchClocks reads the clocks at once, every ten seconds, and at the stop that it returns.
func (s *Sets) WatchClocks(ctx context.Context) (stop func() ([]ClockReading, error), err error) {
	first, err := s.readClocks(ctx)
	if err != nil {
		return nil, err
	}
	readings := []ClockReading{first}
	watching, end := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		for {
			select {
			case <-time.After(10 * time.Second):
			case <-watching.Done():
				done <- nil
				return
			}
			reading, err := s.readClocks(watching)
			if watching.Err() != nil {
				done <- nil
				return
			}
			if err != nil {
				done <- err
				return
			}
			readings = append(readings, reading)
		}
	}()
	return func() ([]ClockReading, error) {
		end()
		err := <-done
		last, lastErr := s.readClocks(context.WithoutCancel(ctx))
		if lastErr == nil {
			readings = append(readings, last)
		}
		return readings, errors.Join(err, lastErr)
	}, nil
}

// ClocksApart is the largest difference that two of the machines' clocks can have had in one of the
// readings, this process's among them.
func ClocksApart(readings []ClockReading) time.Duration {
	most := 0.0
	for _, reading := range readings {
		low, high := 0.0, 0.0
		for i, ahead := range reading.Ahead {
			low, high = min(low, ahead-reading.Unknown[i]), max(high, ahead+reading.Unknown[i])
		}
		most = max(most, high-low)
	}
	return time.Duration(most * float64(time.Second))
}
