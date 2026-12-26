//go:build natslive

package markcheck

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/turnon"
	"github.com/sjawhar/envoy/listenerwire"
)

var infra8633Series = []string{listenerwire.FanoutStandingMarksSeries, listenerwire.FanoutStandingMarkOldestAgeSeries, turnon.PartitionLagSeries}

// FanoutTarget is the scrape target of one fan-out replica on the rig: the replica's own /metrics,
// with a stand-in for INFRA-8633's export of envoy_fanout_standing_marks,
// envoy_fanout_standing_mark_oldest_age_seconds and envoy_fanout_partition_lag_seconds{partition},
// which the fan-out in this tree does not serve. The stand-in gives what INFRA-8633's export
// reports: the count of standing marks and the age of the oldest from its marked_at, as the
// replica's RegisterStandingMark reader (service.Service.StandingMarks) answers them over the
// partitions it runs, both left out where that reader errs; and each partition the replica runs
// at the lag its owner's own lag reading gives (scan.OwedRead.Lag), left out while that reading is
// unknown. A scrape of a replica that serves any of the three itself fails the test, so the
// stand-in goes once INFRA-8633's export serves them. Drop leaves series out of every later scrape,
// a series missing, until Keep.
type FanoutTarget struct {
	t             testing.TB
	f             *Fanout
	dropped       []string
	lagPartitions uint32
	lagAt         time.Time
	lagReads      []partitionLagObservation
}

type partitionLagObservation struct {
	Partition      uint32        `json:"partition"`
	Owned          bool          `json:"owned"`
	OwnerPresent   bool          `json:"owner_present"`
	Term           uint64        `json:"term"`
	Read           scan.OwedRead `json:"published_read"`
	Answered       bool          `json:"answered"`
	Exported       bool          `json:"exported"`
	LagSeconds     float64       `json:"lag_seconds"`
	ScrapedSeconds *float64      `json:"scraped_seconds"`
}

// NewFanoutTarget is f's scrape target, failing t on a scrape where f serves one of INFRA-8633's
// three series itself.
func NewFanoutTarget(t testing.TB, f *Fanout) *FanoutTarget { return &FanoutTarget{t: t, f: f} }

// Drop leaves each series of names out of the target's later scrapes.
func (x *FanoutTarget) Drop(names ...string) { x.dropped = append(x.dropped, names...) }

// Keep undoes every Drop.
func (x *FanoutTarget) Keep() { x.dropped = nil }

// ServeHTTP answers the replica's /metrics with the stand-in's series, less the dropped ones.
func (x *FanoutTarget) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	recorder := httptest.NewRecorder()
	x.f.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		http.Error(w, recorder.Body.String(), recorder.Code)
		return
	}
	text := recorder.Body.String()
	for line := range strings.Lines(text) {
		if name := seriesName(line); slices.Contains(infra8633Series, name) {
			x.t.Errorf("%s's /metrics serves %s itself, from INFRA-8633's export: delete FanoutTarget's stand-in of it", x.f.Holder, name)
		}
	}
	var out strings.Builder
	for line := range strings.Lines(text + x.standIn(time.Now())) {
		if !slices.Contains(x.dropped, seriesName(line)) {
			out.WriteString(line)
		}
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	_, _ = io.WriteString(w, out.String())
}

func (x *FanoutTarget) standIn(now time.Time) string {
	var b strings.Builder
	if x.lagPartitions != 0 {
		x.lagAt = now
		x.lagReads = make([]partitionLagObservation, x.lagPartitions)
		for p := range x.lagPartitions {
			x.lagReads[p].Partition = p
		}
	}
	if marks, err := x.f.StandingMarks(); err == nil {
		var oldest time.Duration
		for _, m := range marks {
			oldest = max(oldest, now.Sub(m.MarkedAt))
		}
		fmt.Fprintf(&b, "%s %d\n%s %g\n", listenerwire.FanoutStandingMarksSeries, len(marks), listenerwire.FanoutStandingMarkOldestAgeSeries, oldest.Seconds())
	}
	for _, p := range x.f.Owned() {
		if x.lagPartitions != 0 {
			x.lagReads[p].Owned = true
		}
		owner := x.f.Owner(p)
		if owner == nil {
			continue
		}
		read, answered := owner.LastOwedRead()
		lag, exported := read.Lag(now)
		if exported {
			fmt.Fprintf(&b, "%s{partition=%q} %g\n", turnon.PartitionLagSeries, listenerwire.PartitionToken(p), lag.Seconds())
		}
		if x.lagPartitions != 0 {
			x.lagReads[p] = partitionLagObservation{
				Partition: p, Owned: true, OwnerPresent: true, Term: owner.Term(),
				Read: read, Answered: answered, Exported: exported, LagSeconds: lag.Seconds(),
			}
		}
	}
	return b.String()
}

func seriesName(line string) string {
	fields := strings.Fields(line)
	switch {
	case len(fields) == 0:
		return ""
	case fields[0] == "#":
		if len(fields) < 3 {
			return ""
		}
		return fields[2]
	}
	name, _, _ := strings.Cut(fields[0], "{")
	return name
}
