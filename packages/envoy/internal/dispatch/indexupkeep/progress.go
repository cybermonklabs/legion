package indexupkeep

import (
	"context"
	"sync"
	"time"
)

// progressInterval is how often a cycle cleanup's goroutine samples pg_stat_progress_vacuum. The
// cleanup runs without VERBOSE so it can outlive its process, so its samples are where its index
// scans come from.
const progressInterval = 5 * time.Second

// afterIndexPhase reports whether a sample in phase follows the vacuum's last index round, so its
// index_vacuum_count is the cleanup's index scans.
func afterIndexPhase(phase string) bool {
	switch phase {
	case "cleaning up indexes", "truncating heap", "performing final cleanup":
		return true
	}
	return false
}

// progressSamples holds a cleanup's last progress sample.
type progressSamples struct {
	mu    sync.Mutex
	phase string
	scans *int64
	at    *time.Time
}

func (s *progressSamples) set(phase string, scans int64, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.phase, s.scans, s.at = phase, &scans, &at
}

func (s *progressSamples) last() (string, *int64, *time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.phase, s.scans, s.at
}

// sampleProgress reads pg_stat_progress_vacuum for b's backend and table every progressEvery, from
// the first interval after the cleanup's start until done closes or ctx ends, as the process stops,
// and writes each sample into the record beside the cleanup's start, so a later pass that finds the
// cleanup's end reports its index scans too. A sample that fails to read or write is skipped.
func (u *Upkeep) sampleProgress(ctx context.Context, b *begun, samples *progressSamples, done <-chan struct{}) {
	every := u.progressEvery
	if every <= 0 {
		every = progressInterval
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		var phase string
		var scans int64
		var at time.Time
		if err := u.store.Pool.QueryRow(ctx, `select phase, index_vacuum_count, clock_timestamp() from pg_catalog.pg_stat_progress_vacuum
			where pid = $1 and relid = $2`, b.backend, b.table.oid).Scan(&phase, &scans, &at); err != nil {
			continue
		}
		samples.set(phase, scans, at)
		_ = u.exec(ctx, "record the cleanup's progress", `update public.index_upkeep_tables set cleanup_phase = $2,
			cleanup_index_scans = $3, cleanup_sampled_at = $4 where table_name = $1 and cleanup_backend = $5 and cleanup_backend_start = $6`,
			b.table.qualified(), phase, scans, at, b.backend, b.backendStart)
	}
}
