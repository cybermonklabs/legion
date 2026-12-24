package metrics

import (
	"encoding/hex"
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

// A process identity made from a lifetime the process already has, as the listener makes it from
// its eventline Log's stamp, names that lifetime's id and start, the start in UTC, and numbers its
// records from 1 as a new identity does.
func TestAProcessIdentityOfAGivenLifetimeNamesItAndNumbersFromOne(t *testing.T) {
	t.Parallel()
	const lifetime = "0123456789abcdef0123456789abcdef"
	start := time.Date(2026, 12, 22, 11, 30, 5, 0, time.FixedZone("UTC+2", 2*60*60))
	process := NewProcessIdentityOf(lifetime, start)
	opened := process.Snapshot()
	if opened.Lifetime() != lifetime || opened.Start().Location() != time.UTC || !opened.Start().Equal(start) || opened.Sequence() != 0 {
		t.Fatalf("the identity serves %d of the lifetime %s started at %v; want 0 of %s started at %v in UTC",
			opened.Sequence(), opened.Lifetime(), opened.Start(), lifetime, start.UTC())
	}
	if first := process.Issue(); first.Sequence() != 1 || first.Lifetime() != lifetime || first.Start() != start.UTC() {
		t.Fatalf("the identity's first record is %d of the lifetime %s started at %v; want 1 of %s started at %v",
			first.Sequence(), first.Lifetime(), first.Start(), lifetime, start.UTC())
	}
}
