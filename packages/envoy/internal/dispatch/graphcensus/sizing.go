package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const sizingWindowDays = 28

const sizingYearDays = 365

const measurableRows = 10_000

const (
	measuredBytesARow int64 = 783
	measuredFrom            = "1,050,010 tuples at pg_total_relation_size 822,673,408 bytes" +
		" on PostgreSQL 18.6, table, seven indexes and TOAST"
)

var sizingWindow = fmt.Sprintf("now() - interval '%d days'", sizingWindowDays)

var eventRateQuery = fmt.Sprintf(`select type, count(*) / %d.0 as per_day
	from events where created_at > %s group by type order by 2 desc`, sizingWindowDays, sizingWindow)

var branchTables = []struct {
	name    string
	altered bool
}{
	{"graph_nodes", false},
	{"graph_tuples", false},
	{"block_index_event_cursors", false},
	{"graph_backfill_horizon", false},
	{"block_refs", true},
	{"comments", true},
	{"document_block_versions", true},
	{"document_blocks", true},
	{"server_build_announcements", true},
}

type EventRate struct {
	Type   string
	PerDay float64
}

type TableSize struct {
	Name    string
	Altered bool
	Rows    int64
	Bytes   int64
	Held    bool
}

type StoreTableGrowth struct {
	Name            string
	Bytes, Rows     int64
	RowsADay        float64
	BytesARow       int64
	BytesARowSource string
	YearBytes       int64
}

type SizingReport struct {
	Events  []EventRate
	Tables  []TableSize
	Kinds   []StoreKind
	Growth  []StoreTableGrowth
	Backlog BlockIndexBacklog
}

var (
	errNoBlockHistory = errNotMigrated("no view document_block_history")
	errNoMovedPosts   = errNotMigrated("no column comments.moved")
)

func errNotMigrated(lacks string) error {
	return errors.New("the database holds " + lacks + ", which the growth report reads, so this build has not migrated it: " +
		"migrate it, or take the report with the release that did")
}

func readSizing(ctx context.Context, tx pgx.Tx) (*SizingReport, error) {
	report := &SizingReport{}
	form, err := versions.ReadForm(ctx, tx)
	if err != nil {
		return nil, err
	}
	events, err := readEventRates(ctx, tx)
	if err != nil {
		return nil, err
	}
	report.Events = events
	sizes := make(map[string]TableSize, len(branchTables))
	for _, table := range branchTables {
		size, err := readTableSize(ctx, tx, table.name)
		if err != nil {
			return nil, err
		}
		size.Altered = table.altered
		sizes[table.name] = size
		report.Tables = append(report.Tables, size)
	}
	var history, moved bool
	if err := tx.QueryRow(ctx, `
		select to_regclass('document_block_history') is not null,
		       exists (select from pg_attribute where attrelid = to_regclass('comments') and attname = 'moved' and not attisdropped)
	`).Scan(&history, &moved); err != nil {
		return nil, fmt.Errorf("look up what the growth report reads: %w", err)
	}
	switch {
	case !history:
		return nil, errNoBlockHistory
	case !moved:
		return nil, errNoMovedPosts
	}
	kinds, err := readStoreKinds(ctx, tx, form)
	if err != nil {
		return nil, err
	}
	report.Kinds = kinds
	var tuplesADay, nodesADay float64
	for _, kind := range kinds {
		tuplesADay += kind.TuplesADay
		nodesADay += kind.NodeRowsADay
	}
	for index := range report.Kinds {
		if tuplesADay > 0 {
			report.Kinds[index].Share = report.Kinds[index].TuplesADay / tuplesADay
		}
	}
	for _, growth := range []struct {
		name     string
		rowsADay float64
	}{{"graph_tuples", tuplesADay}, {"graph_nodes", nodesADay}} {
		size, measured := sizes[growth.name]
		if !measured {
			return nil, fmt.Errorf("the sizing projects %s, which branchTables does not name", growth.name)
		}
		projected := StoreTableGrowth{
			Name: growth.name, Bytes: size.Bytes, Rows: size.Rows, RowsADay: growth.rowsADay,
		}
		projected.BytesARow, projected.BytesARowSource = bytesARow(size)
		projected.YearBytes = size.Bytes + int64(growth.rowsADay*sizingYearDays)*projected.BytesARow
		report.Growth = append(report.Growth, projected)
	}
	backlog, err := readBlockIndexBacklog(ctx, tx, form)
	if err != nil {
		return nil, err
	}
	report.Backlog = backlog
	return report, nil
}

func bytesARow(size TableSize) (int64, string) {
	if size.Held && size.Rows >= measurableRows {
		return size.Bytes / size.Rows, "measured from this database"
	}
	return measuredBytesARow, "measured when the store was built (" + measuredFrom +
		"), the table here holding too few rows to measure"
}

func readEventRates(ctx context.Context, tx pgx.Tx) ([]EventRate, error) {
	rows, err := tx.Query(ctx, eventRateQuery)
	if err != nil {
		return nil, fmt.Errorf("read the write rate by kind: %w", err)
	}
	defer rows.Close()
	var rates []EventRate
	for rows.Next() {
		var rate EventRate
		if err := rows.Scan(&rate.Type, &rate.PerDay); err != nil {
			return nil, fmt.Errorf("read a write rate: %w", err)
		}
		rates = append(rates, rate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the write rate by kind: %w", err)
	}
	sort.SliceStable(rates, func(i, j int) bool {
		if rates[i].PerDay != rates[j].PerDay {
			return rates[i].PerDay > rates[j].PerDay
		}
		return rates[i].Type < rates[j].Type
	})
	return rates, nil
}

func readTableSize(ctx context.Context, tx pgx.Tx, name string) (TableSize, error) {
	size := TableSize{Name: name}
	var oid *uint32
	if err := tx.QueryRow(ctx, `select to_regclass($1)::oid`, name).Scan(&oid); err != nil {
		return TableSize{}, fmt.Errorf("look up %s: %w", name, err)
	}
	if oid == nil || *oid == 0 {
		return size, nil
	}
	size.Held = true
	if err := tx.QueryRow(ctx, `select pg_total_relation_size($1)`, name).Scan(&size.Bytes); err != nil {
		return TableSize{}, fmt.Errorf("read the size of %s: %w", name, err)
	}
	if err := tx.QueryRow(ctx, `select count(*) from `+name).Scan(&size.Rows); err != nil {
		return TableSize{}, fmt.Errorf("count the rows of %s: %w", name, err)
	}
	return size, nil
}

func (s *SizingReport) Write(w io.Writer) {
	fmt.Fprintf(w, "census: sizing window_days=%d year_days=%d\n", sizingWindowDays, sizingYearDays)
	for _, rate := range s.Events {
		fmt.Fprintf(w, "census: sizing write-rate type=%s per_day=%.2f\n", rate.Type, rate.PerDay)
	}
	if len(s.Events) == 0 {
		fmt.Fprintln(w, "census: sizing write-rate none (no event in the window)")
	}
	for _, table := range s.Tables {
		if !table.Held {
			fmt.Fprintf(w, "census: sizing table name=%s held=false\n", table.Name)
			continue
		}
		fmt.Fprintf(w, "census: sizing table name=%s altered=%t rows=%s bytes=%d\n",
			table.Name, table.Altered, pgmigrate.Thousands(table.Rows), table.Bytes)
	}
	for _, kind := range s.Kinds {
		fmt.Fprintf(w, "census: sizing tuples-a-write kind=%s tuples=%d nodes=%d rows_a_day=%.2f"+
			" tuples_a_day=%.2f nodes_a_day=%.2f driver=%s\n",
			kind.Name, kind.Tuples, kind.Nodes, kind.RowsADay, kind.TuplesADay, kind.NodeRowsADay, kind.Driver)
		note := ""
		switch {
		case kind.Name == movedParents:
			note = fmt.Sprintf(" versions_read=%d versions_unreadable=%d", kind.Replayed, kind.Unreadable)
		case kind.Assumed > 0:
			note = " rate=assumed"
		}
		fmt.Fprintf(w, "census: sizing share kind=%s moved_by=%s writes_in_window=%d share_of_tuples=%.4f%s\n",
			kind.Name, kind.MovedBy, kind.Writes, kind.Share, note)
	}
	for _, growth := range s.Growth {
		fmt.Fprintf(w, "census: sizing rows-a-day table=%s rows_a_day=%.2f\n", growth.Name, growth.RowsADay)
		fmt.Fprintf(w, "census: sizing bytes-a-row table=%s bytes_a_row=%d source=%s\n",
			growth.Name, growth.BytesARow, growth.BytesARowSource)
		fmt.Fprintf(w, "census: sizing year table=%s bytes_now=%d bytes_at_a_year=%d\n",
			growth.Name, growth.Bytes, growth.YearBytes)
	}
	fmt.Fprintf(w, "census: sizing backlog owed_documents=%d dated_by=%s\n",
		s.Backlog.Documents, backlogDatedBy)
	fmt.Fprintf(w, "census: sizing backlog oldest_owed_at=%s oldest_owed_age_seconds=%.2f against=%s\n",
		refs.OwedTimeText(s.Backlog.OldestOwedAt), s.Backlog.Age().Seconds(), refs.OwedTimeText(s.Backlog.ClockAt))
	fmt.Fprintln(w, "census: sizing ok")
}
