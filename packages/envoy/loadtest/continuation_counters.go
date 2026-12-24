package main

import (
	"bufio"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// tableCounters are one table's counters as pg_stat_user_tables and pg_statio_user_tables hold
// them, each a whole count since the statistics were reset: the rows its scans read, the rows
// deleted, the blocks of its heap, its indexes, its TOAST table and the TOAST index hit and read,
// and the vacuums (vacuum_count plus autovacuum_count) and analyzes (analyze_count plus
// autoanalyze_count) that ended on it. A vacuum or an analyze counts the blocks it read too, and
// reports them when it ends, so a window in which one ended holds reads no request made.
type tableCounters struct {
	SeqTupRead, IdxTupFetch, NTupDel int64
	HeapBlksHit, HeapBlksRead        int64
	IdxBlksHit, IdxBlksRead          int64
	ToastBlksHit, ToastBlksRead      int64
	TidxBlksHit, TidxBlksRead        int64
	Vacuums, Analyzes                int64
}

// fields are the counters in the order of table-counters.tsv's columns.
func (t *tableCounters) fields() []*int64 {
	return []*int64{&t.SeqTupRead, &t.IdxTupFetch, &t.NTupDel, &t.HeapBlksHit, &t.HeapBlksRead, &t.IdxBlksHit, &t.IdxBlksRead,
		&t.ToastBlksHit, &t.ToastBlksRead, &t.TidxBlksHit, &t.TidxBlksRead, &t.Vacuums, &t.Analyzes}
}

// counterColumns are the columns of table-counters.tsv, which capture-counters.sql writes too:
// the reading's window, the window's try, its phase (before or after the request) and the read's
// number in that phase, the boundary that opened the window and the one this read saw (Unix
// microseconds, 0 for no row), whether the maintenance lease was held, the table, and its counters.
var counterColumns = []string{"window", "try", "phase", "read", "opened_us", "boundary_us", "lease_held", "relname",
	"seq_tup_read", "idx_tup_fetch", "n_tup_del", "heap_blks_hit", "heap_blks_read", "idx_blks_hit", "idx_blks_read",
	"toast_blks_hit", "toast_blks_read", "tidx_blks_hit", "tidx_blks_read", "vacuums", "analyzes"}

// counterColumnAt is the place of the column name in counterColumns. readCounterReadings reads
// each cell through the places below, each found by its column's name, so a column moved in
// counterColumns is read where it stands, and one renamed or dropped stops the program as it
// starts rather than a cell being read as another column.
func counterColumnAt(name string) int {
	at := slices.Index(counterColumns, name)
	if at < 0 {
		panic("table-counters.tsv has no column " + name)
	}
	return at
}

// The places in counterColumns of a reading's cells, and of the first of a table's counters, which
// the others follow in the order of tableCounters.fields(), as writeCounterReadings writes them.
var (
	counterWindowAt   = counterColumnAt("window")
	counterTryAt      = counterColumnAt("try")
	counterPhaseAt    = counterColumnAt("phase")
	counterReadAt     = counterColumnAt("read")
	counterOpenedAt   = counterColumnAt("opened_us")
	counterBoundaryAt = counterColumnAt("boundary_us")
	counterLeaseAt    = counterColumnAt("lease_held")
	counterTableAt    = counterColumnAt("relname")
	counterFieldsAt   = counterColumnAt("seq_tup_read")
)

// counterReading is one read of the two tables' counters, with the maintenance pass's state at it.
type counterReading struct {
	Window     string
	Try        int
	Phase      string
	Read       int
	OpenedUs   int64
	BoundaryUs int64
	LeaseHeld  bool
	Tables     map[string]tableCounters
}

// sameCounters says whether r and o read the same counters of the same tables.
func (r counterReading) sameCounters(o counterReading) bool {
	if len(r.Tables) != len(o.Tables) {
		return false
	}
	for name, counters := range r.Tables {
		if other, ok := o.Tables[name]; !ok || other != counters {
			return false
		}
	}
	return true
}

// writeCounterReadings writes readings as rows of table-counters.tsv, a row for each table of each
// reading, the column names first where header is set.
func writeCounterReadings(w io.Writer, readings []counterReading, header bool) error {
	b := bufio.NewWriter(w)
	if header {
		_, _ = b.WriteString(strings.Join(counterColumns, "\t") + "\n")
	}
	for _, r := range readings {
		for _, name := range slices.Sorted(maps.Keys(r.Tables)) {
			counters := r.Tables[name]
			held := "f"
			if r.LeaseHeld {
				held = "t"
			}
			row := []string{r.Window, strconv.Itoa(r.Try), r.Phase, strconv.Itoa(r.Read), strconv.FormatInt(r.OpenedUs, 10),
				strconv.FormatInt(r.BoundaryUs, 10), held, name}
			for _, value := range counters.fields() {
				row = append(row, strconv.FormatInt(*value, 10))
			}
			_, _ = b.WriteString(strings.Join(row, "\t") + "\n")
		}
	}
	return b.Flush()
}

// readCounterReadings reads table-counters.tsv: its header, then a row for each table of each
// reading, the rows of one reading (its window, try, phase and read) together, in the order they
// were read. A row that does not read is refused by its line.
func readCounterReadings(r io.Reader) ([]counterReading, error) {
	scanner := bufio.NewScanner(r)
	if !scanner.Scan() || scanner.Text() != strings.Join(counterColumns, "\t") {
		return nil, fmt.Errorf("table-counters.tsv does not start with its columns %s", strings.Join(counterColumns, ","))
	}
	var readings []counterReading
	for line := 2; scanner.Scan(); line++ {
		cells := strings.Split(scanner.Text(), "\t")
		if len(cells) != len(counterColumns) {
			return nil, fmt.Errorf("table-counters.tsv line %d holds %d cells, not %d", line, len(cells), len(counterColumns))
		}
		numbers := make([]int64, len(cells))
		for i, cell := range cells {
			if i == counterWindowAt || i == counterPhaseAt || i == counterLeaseAt || i == counterTableAt {
				continue
			}
			n, err := strconv.ParseInt(cell, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("table-counters.tsv line %d: %s %q is no number", line, counterColumns[i], cell)
			}
			numbers[i] = n
		}
		reading := counterReading{Window: cells[counterWindowAt], Try: int(numbers[counterTryAt]), Phase: cells[counterPhaseAt], Read: int(numbers[counterReadAt]),
			OpenedUs: numbers[counterOpenedAt], BoundaryUs: numbers[counterBoundaryAt], LeaseHeld: cells[counterLeaseAt] == "t"}
		var counters tableCounters
		for i, field := range counters.fields() {
			*field = numbers[counterFieldsAt+i]
		}
		if n := len(readings); n > 0 {
			last := &readings[n-1]
			if last.Window == reading.Window && last.Try == reading.Try && last.Phase == reading.Phase && last.Read == reading.Read {
				last.Tables[cells[counterTableAt]] = counters
				continue
			}
		}
		reading.Tables = map[string]tableCounters{cells[counterTableAt]: counters}
		readings = append(readings, reading)
	}
	return readings, scanner.Err()
}

// counterWindow is one measured request: the window it was sent in, the try, the boundary that
// opened the window, and every reading before and after the request.
type counterWindow struct {
	Name     string
	Try      int
	OpenedUs int64
	Before   []counterReading
	After    []counterReading
}

// counterWindows groups readings by their window and try, in the order the windows were read.
func counterWindows(readings []counterReading) []counterWindow {
	var windows []counterWindow
	for _, r := range readings {
		if n := len(windows); n == 0 || windows[n-1].Name != r.Window || windows[n-1].Try != r.Try {
			windows = append(windows, counterWindow{Name: r.Window, Try: r.Try, OpenedUs: r.OpenedUs})
		}
		w := &windows[len(windows)-1]
		if r.Phase == "before" {
			w.Before = append(w.Before, r)
		} else {
			w.After = append(w.After, r)
		}
	}
	return windows
}

// tableRead is what one page read of one table: its rows (seq_tup_read plus idx_tup_fetch) and its
// bytes (every block of the heap, its indexes, its TOAST table and the TOAST index hit and read,
// 8,192 bytes each).
type tableRead struct {
	Rows  int64 `json:"rows"`
	Bytes int64 `json:"bytes"`
}

// pageRead is what the server's executions of one page read of the continuation: the header
// table's row, the key table's rows, and the two together.
type pageRead struct {
	Header tableRead `json:"header"`
	Keys   tableRead `json:"keys"`
	Total  tableRead `json:"total"`
}

// measure is what the window's request read: the deltas from its settled reading before the
// request (its last before) to its settled reading after (its last after), by table. again names
// why the window is measured again, empty for a window that measured its request: a maintenance
// pass that ended in it (duty_passes' boundary moved from the one that opened it), the lease held
// at any read (a pass under way, which records its boundary only once it has run), a phase whose
// last two readings disagree (it never settled, as continuationCost.settle requires), rows deleted
// from either table (n_tup_del moved), or a vacuum or an analyze of either table that ended in it,
// whose own block reads the counters then hold. A window that lacks a phase or a table is an error.
func (w counterWindow) measure() (read pageRead, again string, err error) {
	if len(w.Before) == 0 || len(w.After) == 0 {
		return read, "", fmt.Errorf("the window %s (try %d) holds no reading before or after its request", w.Name, w.Try)
	}
	for _, r := range slices.Concat(w.Before, w.After) {
		if r.BoundaryUs != w.OpenedUs {
			return read, fmt.Sprintf("a maintenance pass ended in it: duty_passes' boundary moved from %d to %d", w.OpenedUs, r.BoundaryUs), nil
		}
	}
	for _, r := range slices.Concat(w.Before, w.After) {
		if r.LeaseHeld {
			return read, fmt.Sprintf("the maintenance lease %s was held at the %s read %d", continuationLease, r.Phase, r.Read), nil
		}
	}
	before, after := w.Before[len(w.Before)-1], w.After[len(w.After)-1]
	for _, name := range []string{headerTable, keysTable} {
		_, okBefore := before.Tables[name]
		_, okAfter := after.Tables[name]
		if !okBefore || !okAfter {
			return read, "", fmt.Errorf("the window %s (try %d) holds no counters of %s before and after its request", w.Name, w.Try, name)
		}
	}
	for _, phase := range [][]counterReading{w.Before, w.After} {
		if n := len(phase); n < 2 || !phase[n-1].sameCounters(phase[n-2]) {
			return read, fmt.Sprintf("its counters %s its request did not settle: its last two readings there disagree", phase[0].Phase), nil
		}
	}
	reads := map[string]tableRead{}
	for _, name := range []string{headerTable, keysTable} {
		b, a := before.Tables[name], after.Tables[name]
		switch {
		case a.NTupDel != b.NTupDel:
			return read, fmt.Sprintf("n_tup_del of %s moved from %d to %d: rows were deleted in it", name, b.NTupDel, a.NTupDel), nil
		case a.Vacuums != b.Vacuums:
			return read, fmt.Sprintf("a vacuum of %s ended in it", name), nil
		case a.Analyzes != b.Analyzes:
			return read, fmt.Sprintf("an analyze of %s ended in it", name), nil
		}
		blocks := (a.HeapBlksHit - b.HeapBlksHit) + (a.HeapBlksRead - b.HeapBlksRead) + (a.IdxBlksHit - b.IdxBlksHit) + (a.IdxBlksRead - b.IdxBlksRead) +
			(a.ToastBlksHit - b.ToastBlksHit) + (a.ToastBlksRead - b.ToastBlksRead) + (a.TidxBlksHit - b.TidxBlksHit) + (a.TidxBlksRead - b.TidxBlksRead)
		reads[name] = tableRead{Rows: (a.SeqTupRead - b.SeqTupRead) + (a.IdxTupFetch - b.IdxTupFetch), Bytes: blocks * continuationBlockBytes}
	}
	read.Header, read.Keys = reads[headerTable], reads[keysTable]
	read.Total = tableRead{Rows: read.Header.Rows + read.Keys.Rows, Bytes: read.Header.Bytes + read.Keys.Bytes}
	return read, "", nil
}

// walReading is one read of pg_stat_wal: when, by its label, and its records, full-page images and
// bytes. pg-stat-wal.tsv holds one a row.
type walReading struct {
	At         string `json:"at"`
	WALRecords int64  `json:"wal_records"`
	WALFPI     int64  `json:"wal_fpi"`
	WALBytes   int64  `json:"wal_bytes"`
}

// walColumns are pg-stat-wal.tsv's columns, which capture-counters.sql writes too.
var walColumns = []string{"at", "wal_records", "wal_fpi", "wal_bytes"}

// walBytesBetween is the WAL bytes written from before to after.
func walBytesBetween(before, after walReading) int64 { return after.WALBytes - before.WALBytes }

// readWALReadings reads pg-stat-wal.tsv.
func readWALReadings(r io.Reader) ([]walReading, error) {
	scanner := bufio.NewScanner(r)
	if !scanner.Scan() || scanner.Text() != strings.Join(walColumns, "\t") {
		return nil, fmt.Errorf("pg-stat-wal.tsv does not start with its columns %s", strings.Join(walColumns, ","))
	}
	var readings []walReading
	for line := 2; scanner.Scan(); line++ {
		cells := strings.Split(scanner.Text(), "\t")
		if len(cells) != len(walColumns) {
			return nil, fmt.Errorf("pg-stat-wal.tsv line %d holds %d cells, not %d", line, len(cells), len(walColumns))
		}
		reading := walReading{At: cells[0]}
		for i, into := range []*int64{&reading.WALRecords, &reading.WALFPI, &reading.WALBytes} {
			n, err := strconv.ParseInt(cells[i+1], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("pg-stat-wal.tsv line %d: %s %q is no number", line, walColumns[i+1], cells[i+1])
			}
			*into = n
		}
		readings = append(readings, reading)
	}
	return readings, scanner.Err()
}
