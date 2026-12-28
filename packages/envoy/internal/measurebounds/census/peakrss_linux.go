package main

import (
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const rssSampling = 50 * time.Millisecond

type rssWatch struct {
	sampledKB atomic.Int64
	done      chan struct{}
	stopped   chan struct{}
}

func watchRSS() *rssWatch {
	w := &rssWatch{done: make(chan struct{}), stopped: make(chan struct{})}
	if _, ok := statusKB("VmHWM:"); ok {
		close(w.stopped)
		return w
	}
	go func() {
		defer close(w.stopped)
		ticker := time.NewTicker(rssSampling)
		defer ticker.Stop()
		for {
			select {
			case <-w.done:
				return
			case <-ticker.C:
				w.sample()
			}
		}
	}()
	return w
}

func (w *rssWatch) sample() {
	if kB, ok := statusKB("VmRSS:"); ok && kB > w.sampledKB.Load() {
		w.sampledKB.Store(kB)
	}
}

func (w *rssWatch) peak() (int64, bool) {
	close(w.done)
	<-w.stopped
	if kB, ok := statusKB("VmHWM:"); ok {
		return kB / 1024, true
	}
	w.sample()
	kB := w.sampledKB.Load()
	return kB / 1024, kB > 0
}

func statusKB(field string) (int64, bool) {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(status), "\n") {
		if size, ok := strings.CutPrefix(line, field); ok {
			if fields := strings.Fields(size); len(fields) == 2 && fields[1] == "kB" {
				kB, err := strconv.ParseInt(fields[0], 10, 64)
				return kB, err == nil
			}
		}
	}
	return 0, false
}
