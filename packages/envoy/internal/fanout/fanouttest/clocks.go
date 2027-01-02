package fanouttest

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// ClockReading is how far the clock of each server's machine stood ahead of this process's, in seconds, and
// how much each answer can be wrong, which is half of the time that it took. The log's own servers come last.
// Beside services that run already it holds the clocks of two servers alone: the one that leads the log and so
// dates its messages, and the one that leads the mailboxes. Failed says why such a reading has no clocks.
type ClockReading struct {
	At      time.Time `json:"at"`
	Ahead   []float64 `json:"ahead"`
	Unknown []float64 `json:"unknown"`
	Failed  string    `json:"failed,omitempty"`
}

const clockTries = 5

func (r ClockReading) read(i int, ask func() (time.Time, error)) error {
	for try := range clockTries {
		asked := time.Now()
		there, err := ask()
		if err != nil {
			return err
		}
		half := time.Since(asked) / 2
		if try == 0 || half.Seconds() < r.Unknown[i] {
			r.Ahead[i], r.Unknown[i] = there.Sub(asked.Add(half)).Seconds(), half.Seconds()
		}
	}
	return nil
}

func (r *Rig) readClocks(ctx context.Context) (ClockReading, error) {
	reading := ClockReading{Ahead: make([]float64, len(r.hosts)), Unknown: make([]float64, len(r.hosts))}
	for i := range r.hosts {
		err := reading.read(i, func() (there time.Time, err error) {
			err = r.ask(ctx, i, askClock, memberAsk{}, &there)
			return there, err
		})
		if err != nil {
			return reading, err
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
	return watchClocks(ctx, s.readClocks)
}

func watchClocks(ctx context.Context, read func(context.Context) (ClockReading, error)) (stop func() ([]ClockReading, error), err error) {
	first, err := read(ctx)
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
			reading, err := read(watching)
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
		last, lastErr := read(context.WithoutCancel(ctx))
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
