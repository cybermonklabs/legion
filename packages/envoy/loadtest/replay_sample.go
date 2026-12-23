package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

type replayCountSample struct {
	At    time.Time `json:"at"`
	Count int       `json:"count"`
}

type replayPendingReader func(context.Context, pgx.Tx) (int, error)

// Choose the queue's count once. Both samplers read it in the same kind of snapshot.
func replayPendingQuery(ctx context.Context, conn *pgx.Conn) (replayPendingReader, error) {
	head, err := replayUsesEmbeddingQueue(ctx, conn)
	if err != nil {
		return nil, err
	}
	if head {
		return readHeadReplayPending, nil
	}
	const query = `select count(*)` + baseEmbeddingRows
	return func(ctx context.Context, tx pgx.Tx) (int, error) {
		var count int
		err := tx.QueryRow(ctx, query).Scan(&count)
		return count, err
	}, nil
}

func readHeadReplayPending(ctx context.Context, tx pgx.Tx) (int, error) {
	var count int
	var keys []string
	err := tx.QueryRow(ctx, `with marked as (
		select distinct key from public.search_upkeep_marks
		where source = any($1) and source = 'issue_text'
		  and pg_visible_in_snapshot(xid, pg_current_snapshot())
	)
	select count(*), array(select key from marked)
	from public.embedding_queue q
	where not q.dead and not exists (
		select from marked m where q.kind = 'issue' and q.id = m.key
	)`, upkeep.OwnSources).Scan(&count, &keys)
	if err != nil {
		return 0, err
	}
	states, err := upkeep.ReadIssueTextStates(ctx, tx, keys, upkeep.IssueTextReadOptions{})
	if err != nil {
		return 0, err
	}
	for _, state := range states {
		_, end := upkeep.PlanIssueQueue(state.Start, state.Marks, state.CurrentHash)
		if end.Hash != nil && !end.Dead {
			count++
		}
	}
	return count, nil
}

func readReplayPending(ctx context.Context, conn *pgx.Conn, read replayPendingReader) (replayCountSample, error) {
	var sample replayCountSample
	err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		// The first statement establishes the snapshot and timestamps its start, not the end of
		// the count. A concurrent commit cannot move the timestamp and count to different snapshots.
		if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&sample.At); err != nil {
			return err
		}
		var err error
		sample.Count, err = read(ctx, tx)
		return err
	})
	if err != nil {
		return replayCountSample{}, err
	}
	sample.At = sample.At.UTC()
	return sample, nil
}

func readReplayPendingAt(ctx context.Context, conn *pgx.Conn, query replayPendingReader, windowEnd time.Time) (replayCountSample, error) {
	if !sleepUntil(ctx, windowEnd) {
		return replayCountSample{}, ctx.Err()
	}
	read, cancel := context.WithTimeout(ctx, pgReadTimeout)
	defer cancel()
	return readReplayPending(read, conn, query)
}

type replayWindowBacklog struct {
	WindowEnd          time.Time             `json:"window_end"`
	WindowEndBurst     *windowEndBurstRecord `json:"window_end_burst,omitempty"`
	StubLatency        string                `json:"stub_latency"`
	PendingAtWindowEnd *int                  `json:"pending_at_window_end,omitempty"`
	PendingReadAt      time.Time             `json:"pending_read_at,omitzero"`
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
	drain.WindowEndBurst, drain.StubLatency = window.WindowEndBurst, window.StubLatency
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
	var query replayPendingReader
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
		if query != nil {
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

// A bound may leave at most floor(n/100) readings at or above it. Walk down from the
// highest count until adding the next group would exceed that share.
func loadSignalBound(histogram map[int]int) int {
	total := 0
	for _, n := range histogram {
		total += n
	}
	keys := slices.Sorted(maps.Keys(histogram))
	tail := 0
	for _, count := range slices.Backward(keys) {
		tail += histogram[count]
		if tail > total/100 {
			return count + 1
		}
	}
	return 1
}

func runLoadSignalBound(paths []string) error {
	if len(paths) == 0 {
		return errors.New("load-signal-bound needs load-signal.json paths")
	}
	histogram := map[int]int{}
	for _, path := range paths {
		var samples []replayCountSample
		if err := readJSONFile(path, &samples); err != nil {
			return err
		}
		if len(samples) == 0 {
			return fmt.Errorf("%s: no load-signal readings", path)
		}
		for _, sample := range samples {
			if sample.Count < 0 {
				return fmt.Errorf("%s: negative load-signal count %d", path, sample.Count)
			}
			histogram[sample.Count]++
		}
	}
	_, err := fmt.Println(loadSignalBound(histogram))
	return err
}
