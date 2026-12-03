package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

type replayCountSample struct {
	At    time.Time `json:"at"`
	Count int       `json:"count"`
}

// Choose once, before the window opens. The count and its timestamp come from one statement.
func replayPendingQuery(ctx context.Context, conn *pgx.Conn) (string, error) {
	head, err := replayUsesEmbeddingQueue(ctx, conn)
	if err != nil {
		return "", err
	}
	rows := baseEmbeddingRows
	if head {
		rows = headEmbeddingRows
	}
	return `select count(*), clock_timestamp()` + rows, nil
}

func readReplayPending(ctx context.Context, conn *pgx.Conn, query string) (replayCountSample, error) {
	var sample replayCountSample
	err := conn.QueryRow(ctx, query).Scan(&sample.Count, &sample.At)
	sample.At = sample.At.UTC()
	return sample, err
}

func readReplayPendingAt(ctx context.Context, conn *pgx.Conn, query string, windowEnd time.Time) (replayCountSample, error) {
	if !sleepUntil(ctx, windowEnd) {
		return replayCountSample{}, ctx.Err()
	}
	read, cancel := context.WithTimeout(ctx, pgReadTimeout)
	defer cancel()
	return readReplayPending(read, conn, query)
}

type replayWindowBacklog struct {
	WindowEnd          time.Time `json:"window_end"`
	PendingAtWindowEnd *int      `json:"pending_at_window_end,omitempty"`
	PendingReadAt      time.Time `json:"pending_read_at,omitzero"`
}

func recordReplayEmbeddingDrain(step string, samples []replayCountSample) error {
	path := filepath.Join(step, replayDrainFile)
	var drain replayDrain
	if err := readJSONFile(path, &drain); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil // The load failed before run-step.sh could run the drain.
		}
		return err
	}
	var window replayWindowBacklog
	if err := readJSONFile(filepath.Join(step, "meta.json"), &window); err != nil {
		return err
	}
	drain.PendingAtWindowEnd, drain.PendingReadAt = window.PendingAtWindowEnd, window.PendingReadAt
	if window.PendingAtWindowEnd != nil && *window.PendingAtWindowEnd > 0 && !window.PendingReadAt.IsZero() && !window.WindowEnd.IsZero() {
		for _, sample := range samples {
			if sample.Count == 0 && sample.At.After(window.PendingReadAt) {
				at := sample.At
				seconds := math.Round(at.Sub(window.WindowEnd).Seconds()*1000) / 1000
				drain.EmbeddingDrainedAt, drain.EmbeddingDrainSecs = &at, &seconds
				break
			}
		}
	}
	return writePGJSON(path, drain)
}

// runReplaySampler samples until interrupted or until run-step.sh creates the stop file. The
// file is checked after the read so that even if the drain finishes between ticks, there is
// a sample of the emptied queue. Both clocks run in the same local stack.
func runReplaySampler(name string, args []string) error {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	step := fs.String("step", "", "step directory (required)")
	ready := fs.String("ready-file", "", "create after the first reading")
	stopFile := fs.String("stop-file", "", "finish after the file appears")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *step == "" {
		return fmt.Errorf("%s needs -step", name)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	setup, cancel := context.WithTimeout(ctx, pgReadTimeout)
	conn, _, err := localReplayDB(setup, "dispatch")
	if err != nil {
		cancel()
		return err
	}
	defer conn.Close(context.Background())
	var query string
	if name == "embed-pending" {
		query, err = replayPendingQuery(setup, conn)
	}
	cancel()
	if err != nil {
		return err
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	samples := []replayCountSample{}
	for ctx.Err() == nil {
		read, cancel := context.WithTimeout(ctx, pgReadTimeout)
		var sample replayCountSample
		if query != "" {
			sample, err = readReplayPending(read, conn, query)
		} else {
			sample.Count, sample.At, err = textversions.ReadLoadSignal(read, conn)
		}
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			return err
		}
		samples = append(samples, sample)
		if *ready != "" && len(samples) == 1 {
			if err := os.WriteFile(*ready, nil, 0o600); err != nil {
				return err
			}
		}
		if *stopFile != "" {
			if _, err := os.Stat(*stopFile); err == nil {
				break
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
		}
	}
	if name == "load-signal" {
		var window struct {
			Start time.Time `json:"window_start"`
			End   time.Time `json:"window_end"`
		}
		if err := readJSONFile(filepath.Join(*step, "meta.json"), &window); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		within := samples[:0]
		for _, sample := range samples {
			if !sample.At.Before(window.Start) && sample.At.Before(window.End) {
				within = append(within, sample)
			}
		}
		samples = within
	}
	if err := writePGJSON(filepath.Join(*step, name+".json"), samples); err != nil {
		return err
	}
	if name == "embed-pending" {
		return recordReplayEmbeddingDrain(*step, samples)
	}
	return nil
}
