package store

import (
	"log/slog"
	"sort"
	"sync"
	"time"
)

var zzPhases struct {
	sync.Mutex
	d map[string]time.Duration
	n map[string]int
}

func zzAdd(name string, start time.Time) {
	zzPhases.Lock()
	defer zzPhases.Unlock()
	if zzPhases.d == nil {
		zzPhases.d = map[string]time.Duration{}
		zzPhases.n = map[string]int{}
	}
	zzPhases.d[name] += time.Since(start)
	zzPhases.n[name]++
}

func zzReport() {
	zzPhases.Lock()
	defer zzPhases.Unlock()
	names := make([]string, 0, len(zzPhases.d))
	for k := range zzPhases.d {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		slog.Info("zz phase", "name", k, "total", zzPhases.d[k].String(), "count", zzPhases.n[k])
	}
}
