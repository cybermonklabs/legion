package metrics

import (
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A process identity numbers each record of its lifetime once, from 1 with no gap, whichever of
// many writers asks at once, and stamps each with the lifetime's one id and start. Each writer
// stands for a record producer: it takes its record's number, and its logger reads the identity
// as a scrape does before it writes the record, so the number that read serves already covers the
// record. An identity made again, as a restarted process makes it, is a new lifetime: a new id, a
// start no earlier, and a sequence that starts again from 0, while the first lifetime keeps its
// own.
func TestTheProcessIdentityIssuesEachRecordBeforeItIsWritten(t *testing.T) {
	t.Parallel()
	before := time.Now()
	process := NewProcessIdentity()
	after := time.Now()
	opened := process.Snapshot()
	if raw, err := hex.DecodeString(opened.Lifetime()); err != nil || len(raw) != 16 {
		t.Fatalf("the lifetime id %q is not 128 bits in hexadecimal (%d bytes, %v)", opened.Lifetime(), len(raw), err)
	}
	if start := opened.Start(); start.Location() != time.UTC || start.Before(before) || start.After(after) {
		t.Fatalf("the lifetime started at %v; want the UTC wall clock between %v and %v", start, before.UTC(), after.UTC())
	}
	if opened.Sequence() != 0 {
		t.Fatalf("a new lifetime has issued up to %d; want 0", opened.Sequence())
	}

	// written is a record as the simulated logger writes it: its stamp, and the stamp of the read
	// of the identity the logger made before it wrote the record.
	type written struct{ record, served ProcessStamp }
	const writers, each = 8, 500
	logs := make([][]written, writers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for w := range logs {
		logs[w] = make([]written, each)
		wg.Go(func() {
			<-start
			for i := range logs[w] {
				record := process.Issue()
				served := process.Snapshot()
				logs[w][i] = written{record: record, served: served}
			}
		})
	}
	close(start)
	wg.Wait()

	seen := make([]bool, writers*each+1)
	for _, lines := range logs {
		for _, line := range lines {
			n := line.record.Sequence()
			if n == 0 || n > writers*each || seen[n] {
				t.Fatalf("a record was numbered %d, which is 0, past %d records or a number already issued", n, writers*each)
			}
			seen[n] = true
			for _, stamp := range []ProcessStamp{line.record, line.served} {
				if stamp.Lifetime() != opened.Lifetime() || !stamp.Start().Equal(opened.Start()) {
					t.Fatalf("record %d's stamps name the lifetime %s started at %v; want %s started at %v",
						n, stamp.Lifetime(), stamp.Start(), opened.Lifetime(), opened.Start())
				}
			}
			if line.served.Sequence() < n {
				t.Fatalf("before record %d was written, the identity served %d as the highest issued", n, line.served.Sequence())
			}
		}
	}
	if closed := process.Snapshot(); closed.Sequence() != writers*each || closed.Lifetime() != opened.Lifetime() || !closed.Start().Equal(opened.Start()) {
		t.Fatalf("after %d records the identity serves %d of the lifetime %s started at %v; want %d of %s started at %v",
			writers*each, closed.Sequence(), closed.Lifetime(), closed.Start(), writers*each, opened.Lifetime(), opened.Start())
	}

	restarted := NewProcessIdentity()
	reopened := restarted.Snapshot()
	if reopened.Lifetime() == opened.Lifetime() || reopened.Start().Before(opened.Start()) || reopened.Sequence() != 0 {
		t.Fatalf("the identity made again serves %d of the lifetime %s started at %v; want 0 of a new lifetime started no earlier than %s's %v",
			reopened.Sequence(), reopened.Lifetime(), reopened.Start(), opened.Lifetime(), opened.Start())
	}
	if first := restarted.Issue(); first.Sequence() != 1 || first.Lifetime() != reopened.Lifetime() || !first.Start().Equal(reopened.Start()) {
		t.Fatalf("the new lifetime's first record is %d of the lifetime %s started at %v; want 1 of %s started at %v",
			first.Sequence(), first.Lifetime(), first.Start(), reopened.Lifetime(), reopened.Start())
	}
	if kept := process.Snapshot(); kept.Sequence() != writers*each {
		t.Fatalf("after the new lifetime's first record, the first lifetime serves %d; want its own %d", kept.Sequence(), writers*each)
	}
}

// The lifetime series serve the identity's id as four 32-bit parts that give it back exactly, and
// its start in Unix seconds, each series once.
func TestTheProcessLifetimeIsServedAsItsIDPartsAndStart(t *testing.T) {
	t.Parallel()
	process := NewProcessIdentity()
	r := New()
	RegisterProcessLifetime(r, process)
	text := string(r.Text(LifetimeIDMetric, LifetimeStartMetric))
	var id strings.Builder
	for _, part := range LifetimeParts {
		series := LifetimeIDMetric + `{part="` + part + `"} `
		if strings.Count(text, "\n"+series) != 1 {
			t.Fatalf("the series %s is served %d times, want once:\n%s", series, strings.Count(text, "\n"+series), text)
		}
		value, err := strconv.ParseUint(strings.Fields(text[strings.Index(text, "\n"+series)+len(series)+1:])[0], 10, 32)
		if err != nil {
			t.Fatalf("part %s is no unsigned 32-bit number: %v\n%s", part, err, text)
		}
		fmt.Fprintf(&id, "%08x", value)
	}
	if id.String() != process.Snapshot().Lifetime() {
		t.Fatalf("the parts give back the id %s, want %s", id.String(), process.Snapshot().Lifetime())
	}
	if strings.Count(text, "\n"+LifetimeStartMetric+" ") != 1 {
		t.Fatalf("the start is served %d times, want once:\n%s", strings.Count(text, "\n"+LifetimeStartMetric+" "), text)
	}
	start, err := strconv.ParseFloat(strings.Fields(text[strings.Index(text, "\n"+LifetimeStartMetric+" ")+len(LifetimeStartMetric)+2:])[0], 64)
	if want := float64(process.Snapshot().Start().UnixNano()) / 1e9; err != nil || math.Abs(start-want) > 1e-6 {
		t.Fatalf("the start is served as %v (%v), want %v", start, err, want)
	}
}
