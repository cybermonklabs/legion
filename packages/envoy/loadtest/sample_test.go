package main

import (
	"slices"
	"time"
)

// fakeSample is an in-window sample at second at, with pgTotal connections ("idle|" state),
// goroutines and heap in MiB (0: not read), and the reads named in failed marked as failed. A heap
// read, one that worked or failed, ended at the sample's time.
func fakeSample(at, pgTotal, goroutines int, heapMiB float64, failed ...string) sample {
	t0 := time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)
	s := sample{
		At: t0.Add(time.Duration(at) * time.Second), InWindow: true,
		CPUTicks: map[string]float64{"dispatch": float64(at) * 50}, RSSKiB: map[string]float64{"dispatch": 1024},
		PGConns: map[string]int{"idle|": pgTotal}, PGTotal: pgTotal, Goroutines: goroutines, PoolWait: goroutines / 10,
		HeapLiveBytes: heapMiB * 1048576, FailedReads: failed,
	}
	if heapMiB > 0 || slices.Contains(failed, readHeap) {
		s.HeapAt, s.HeapInWindow = s.At, true
	}
	return s
}
