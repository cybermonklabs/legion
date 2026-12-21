package main

import (
	"testing"
	"time"
)

func TestContinuationWritesPercentilesAreNearestRank(t *testing.T) {
	t.Parallel()
	ms := func(values ...int) []time.Duration {
		var d []time.Duration
		for _, v := range values {
			d = append(d, time.Duration(v)*time.Millisecond)
		}
		return d
	}
	var thousand, twenty []int
	for v := 1000; v >= 1; v-- {
		thousand = append(thousand, v)
	}
	for v := 20; v >= 1; v-- {
		twenty = append(twenty, v)
	}
	for _, c := range []struct {
		name          string
		latencies     []time.Duration
		p50, p95, p99 time.Duration
	}{
		// Ranks 500, 950 and 990 of 1,000 writes, read from a list in falling order.
		{"1,000 writes", ms(thousand...), 500 * time.Millisecond, 950 * time.Millisecond, 990 * time.Millisecond},
		// ⌈0.95 × 20⌉ = 19: an index of ⌊0.95 × 20⌋ would read the 20th, an interpolation 19.05.
		{"20 writes", ms(twenty...), 10 * time.Millisecond, 19 * time.Millisecond, 20 * time.Millisecond},
		{"3 writes", ms(30, 10, 20), 20 * time.Millisecond, 30 * time.Millisecond, 30 * time.Millisecond},
	} {
		f := writesLatencies("02-append-on", c.latencies)
		if f.p50 != c.p50 || f.p95 != c.p95 || f.p99 != c.p99 || f.P95Ms != float64(c.p95)/float64(time.Millisecond) || f.Writes != len(c.latencies) {
			t.Errorf("%s: p50 %s, p95 %s (%g ms), p99 %s over %d writes, want %s, %s and %s over %d", c.name, f.p50, f.p95, f.P95Ms, f.p99, f.Writes,
				c.p50, c.p95, c.p99, len(c.latencies))
		}
	}
}

func TestContinuationWritesDailySideWALIsTenTimesProductionsDay(t *testing.T) {
	t.Parallel()
	kind := func(name string, sideBytes int64, writes int, walBytesPerWrite float64) writesKindReport {
		return writesKindReport{Kind: name, With: writesPhaseFigures{Phase: name + "-on", Writes: writes, WALBytesPerWrite: walBytesPerWrite}, SideBytes: sideBytes}
	}
	r := reportWrites([]writesKindReport{
		kind("append", 150000, 1000, 600),
		kind("status", 1000, 1000, 4),
		kind("close", 300000, 1000, 1200),
		kind("rank", 200000, 1000, 800),
		// Fewer writes than the others: its side WAL a write divides by its own.
		kind("create", 200000, 500, 1600),
	})
	for i, want := range []struct {
		perWrite, daily float64
		rate            int64
	}{
		{150, 150 * 10 * 111557, 111557},
		{1, 1 * 10 * 5177, 5177},
		{300, 300 * 10 * 334, 334},
		{200, 200 * 10 * 15, 15},
		{400, 400 * 10 * 467, 467},
	} {
		k := r.Kinds[i]
		if k.SideBytesPerWrite != want.perWrite || k.DailyBytes != want.daily || k.DailyRate != want.rate || k.SideShare != 0.25 {
			t.Errorf("%s: %g side bytes a write (%g of the phase's WAL), × 10 × %d a day = %.0f bytes; want %g bytes a write, a quarter of the WAL, × 10 × %d = %.0f",
				k.Kind, k.SideBytesPerWrite, k.SideShare, k.DailyRate, k.DailyBytes, want.perWrite, want.rate, want.daily)
		}
	}
	if want := float64(167335500 + 51770 + 1002000 + 30000 + 1868000); r.DailyBytes != want {
		t.Errorf("the kinds' days sum to %.0f bytes, want %.0f", r.DailyBytes, want)
	}
	if none := reportWrites([]writesKindReport{kind("rank", 0, 0, 0)}); none.DailyBytes != 0 || none.Kinds[0].SideBytesPerWrite != 0 || none.Kinds[0].SideShare != 0 {
		t.Errorf("a kind with no measured write reports %+v, want zero figures", none.Kinds[0])
	}
}

func TestContinuationWritesSideWALCountsIssueListTimesIndexAndTOAST(t *testing.T) {
	t.Parallel()
	text := func(s string) *string { return &s }
	row := func(relation, owner *string, records, bytes int64) writesRelationWAL {
		return writesRelationWAL{Relation: relation, OwningTable: owner, ResourceManager: "Heap", RecordType: "HOT_UPDATE", Records: records, Bytes: bytes}
	}
	side := text("issue_list_times")
	rows := []writesRelationWAL{
		row(text("issue_list_times"), side, 2, 100),
		row(text("issue_list_times_pkey"), side, 1, 30),
		row(text("pg_toast.pg_toast_4242"), side, 1, 7),
		row(text("pg_toast.pg_toast_4242_index"), side, 1, 5),
		row(text("issues"), text("issues"), 40, 1000),
		row(text("issues_list_order"), text("issues"), 20, 2000),
		row(text("pg_toast.pg_toast_17"), text("issues"), 3, 300),
		row(text("events"), text("events"), 10, 500),
		row(text("issue_list_times_archive"), text("issue_list_times_archive"), 6, 600),
		row(nil, nil, 9, 9999),
	}
	if records, bytes := writesSideTableWAL(rows, "issue_list_times"); records != 5 || bytes != 142 {
		t.Errorf("issue_list_times's WAL is %d records and %d bytes, want 5 and 142: its heap, its index, its TOAST table and the TOAST index, and no row of issues, events, another table or an unresolved relation",
			records, bytes)
	}
}
