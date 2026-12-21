package main

import (
	"net/url"
	"strings"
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

// TestContinuationWritesRefusesADatabaseOutsideProductionsLocale holds the write phases' refusal of
// an unexpected database to its collation: production's locale passes in each spelling a server
// writes it, a copy's en_US.UTF8 among them, and any other locale or provider is refused before a
// write.
func TestContinuationWritesRefusesADatabaseOutsideProductionsLocale(t *testing.T) {
	t.Parallel()
	measurable := func(collate, ctype, provider string) writesMeta {
		return writesMeta{
			LCCollate: collate, LCCtype: ctype, LocaleProvider: provider,
			Side:        &writesMetaSide{Kind: "r", Persistence: "p", Reloptions: []string{"fillfactor=90"}},
			SideColumns: []writesColumn{{"key", "text"}, {"updated_at", "timestamp with time zone"}, {"closed_at", "timestamp with time zone"}},
			SideIndexes: []writesMetaIndex{{Primary: true, Valid: true, Definition: "CREATE UNIQUE INDEX issue_list_times_pkey ON public.issue_list_times USING btree (key)"}},
			Triggers:    map[string]string{"issues_issue_list_times_insert": "O", "issues_issue_list_times_update": "O"},
			Walinspect: &writesWalinspect{Schema: "public", Functions: []struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
				Allowed   bool   `json:"allowed"`
			}{{"pg_get_wal_records_info", "pg_lsn, pg_lsn", true}, {"pg_get_wal_block_info", "pg_lsn, pg_lsn, boolean", true}}},
		}
	}
	for _, locale := range []string{"en_US.UTF-8", "en_US.UTF8", "en_US.utf8"} {
		m := measurable(locale, locale, "c")
		if err := m.refusal(); err != nil {
			t.Errorf("a database in %s is refused: %v", locale, err)
		}
	}
	for _, c := range []struct{ collate, ctype, provider string }{
		{"C", "C", "c"}, {"en_US.UTF-8", "C", "c"}, {"en_GB.UTF-8", "en_GB.UTF-8", "c"}, {"en_US.UTF-8", "en_US.UTF-8", "i"},
	} {
		m := measurable(c.collate, c.ctype, c.provider)
		if err := m.refusal(); err == nil || !strings.Contains(err.Error(), "en_US.UTF-8") {
			t.Errorf("a database of collation %s, ctype %s and provider %s gives %v, want the refusal that names en_US.UTF-8", c.collate, c.ctype, c.provider, err)
		}
	}
}

// TestContinuationWritesRedactsThePasswordOfItsDatabase holds what the write phases keep from the
// -pg-file URL: the URL and its password, as the URL escapes it and decoded, are redacted from
// every text the run writes, and a value that is no postgres URL is refused.
func TestContinuationWritesRedactsThePasswordOfItsDatabase(t *testing.T) {
	t.Parallel()
	dsn := (&url.URL{Scheme: "postgres", User: url.UserPassword("writer", "s3cr@t x"), Host: "127.0.0.1:5432", Path: "/dispatch", RawQuery: "sslmode=disable"}).String()
	secrets, err := writesURLSecrets(dsn)
	if err != nil {
		t.Fatal(err)
	}
	w := &continuationWrites{secrets: secrets}
	said := w.redact("connect to " + dsn + " failed; the password s3cr@t x was refused, as was s3cr%40t%20x")
	for _, kept := range []string{"s3cr@t x", "s3cr%40t%20x", "127.0.0.1"} {
		if strings.Contains(said, kept) {
			t.Errorf("the redacted text %q still holds %q", said, kept)
		}
	}
	if _, err := writesURLSecrets("host=127.0.0.1 password=s3cret"); err == nil {
		t.Error("a keyword/value connection string was taken, want a refusal: the run reads one postgres:// URL")
	}
}

// TestContinuationWritesWALOfTableCountsItsIndexAndTOAST holds walOfTable, the side table's WAL of
// a phase: a table's WAL is its heap's, its indexes', its TOAST table's and the TOAST index's
// records and bytes, and no other table's.
func TestContinuationWritesWALOfTableCountsItsIndexAndTOAST(t *testing.T) {
	t.Parallel()
	text := func(s string) *string { return &s }
	row := func(relation, owner *string, records, bytes int64) walRelation {
		return walRelation{Relation: relation, OwningTable: owner, ResourceManager: "Heap", RecordType: "HOT_UPDATE", Records: records, Bytes: bytes}
	}
	side := text("issue_list_times")
	rows := []walRelation{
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
	if records, bytes := walOfTable(rows, "issue_list_times"); records != 5 || bytes != 142 {
		t.Errorf("issue_list_times's WAL is %d records and %d bytes, want 5 and 142: its heap, its index, its TOAST table and the TOAST index, and no row of issues, events, another table or an unresolved relation",
			records, bytes)
	}
}
