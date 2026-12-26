package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type supersedeValueEvent struct {
	label string
	start time.Time
	until time.Time
	xid   string
}

type supersedeColumnCatalog struct {
	defaultExpr string
	typeName    string
	writable    bool
}

type supersedeValueFact struct {
	table      string
	write      int
	columns    []string
	cells      []*string
	parts      [][]supersedeCellPart
	normalized []string
	rendered   string
}

type supersedeCellPart struct {
	text string
	atom int
}

type supersedeClockAtom struct {
	class string
	raw   string
	uses  []string
	token string
}

type supersedeCellSource struct {
	table, column string
}

type supersedeTimeEvidence map[supersedeCellSource]map[string]bool

type supersedeTimeExpressions map[string]map[time.Time]string

const supersedeExpressionKind = "expression: "

var supersedeTimeCallPattern = regexp.MustCompile(`\bnow\s*\(|_timestamp\b`)

type supersedeValueHistory struct {
	facts      []supersedeValueFact
	atoms      []supersedeClockAtom
	tableFacts map[string][]int
	writeFacts map[string]map[int]int
}

var supersedeTimePattern = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}(?::\d{2})?)`)

func supersedeLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func supersedeCellText(cell *string) string {
	if cell == nil {
		return "null"
	}
	return strconv.Quote(*cell)
}

func supersedeMigrationEvent(ctx context.Context, q pgmigrate.Querier, version int, label string) (supersedeValueEvent, error) {
	event := supersedeValueEvent{label: label}
	err := q.QueryRow(ctx, `select m.applied_at, clock_timestamp(),
			(((pg_snapshot_xmax(pg_current_snapshot())::text::bigint >> 32) << 32) + m.xmin::text::bigint)::text
		from `+versionTable+` m where m.version = $1`, version).Scan(&event.start, &event.until, &event.xid)
	if err != nil {
		return supersedeValueEvent{}, fmt.Errorf("read migration timing for %s: %w", label, err)
	}
	return event, nil
}

func supersedeEntryWrite(ctx context.Context, database *supersedeDatabase, label, sql string) error {
	event := supersedeValueEvent{label: "entry rows of " + label}
	tx, err := database.store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tx.QueryRow(ctx, "select now(), pg_current_xact_id()::text").Scan(&event.start, &event.xid); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, sql); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, "select clock_timestamp()").Scan(&event.until); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	database.events = append(database.events, event)
	return nil
}

func supersedeFreezeDefaults(ctx context.Context, conn *pgx.Conn, plans []supersedeWritePlan) error {
	catalog, err := readSupersedeColumnCatalog(ctx, conn)
	if err != nil {
		return err
	}
	frozen := map[supersedeCellSource]string{}
	batch := &pgx.Batch{}
	var defaults []supersedeCellSource
	for _, plan := range plans {
		for _, column := range plan.table.columns {
			info := catalog[plan.table.name][column.name]
			if !info.writable || info.defaultExpr == "" {
				continue
			}
			switch column.typeName {
			case "timestamptz", "timestamp", "date":
				source := supersedeCellSource{plan.table.name, column.name}
				defaults = append(defaults, source)
				batch.Queue("select quote_nullable((" + info.defaultExpr + ")::text)")
			}
		}
	}
	if len(defaults) > 0 {
		results := conn.SendBatch(ctx, batch)
		for _, source := range defaults {
			var literal string
			if err := results.QueryRow().Scan(&literal); err != nil {
				_ = results.Close()
				return fmt.Errorf("freeze default input for %s.%s: %w", source.table, source.column, err)
			}
			frozen[source] = literal
		}
		if err := results.Close(); err != nil {
			return fmt.Errorf("freeze default inputs: %w", err)
		}
	}
	for i := range plans {
		table := plans[i].table
		for j, row := range plans[i].rows {
			merged := maps.Clone(row)
			for _, column := range table.columns {
				info := catalog[table.name][column.name]
				if _, given := seedEntryValue(table.name, column.name, row); given || !column.filled || !info.writable {
					continue
				}
				literal, ok := frozen[supersedeCellSource{table.name, column.name}]
				if !ok {
					expr := strings.ToLower(info.defaultExpr)
					if column.typeName != "uuid" || expr != "gen_random_uuid()" && expr != "pg_catalog.gen_random_uuid()" {
						continue
					}
					text, err := seedTypeValue(table.name, column, 3)
					if err != nil {
						return err
					}
					literal = supersedeLiteral(text)
				}
				if merged == nil {
					merged = map[string]string{}
				}
				merged[column.name] = literal
			}
			plans[i].rows[j] = merged
		}
	}
	return nil
}

func readSupersedeColumnCatalog(ctx context.Context, q pgmigrate.Querier) (map[string]map[string]supersedeColumnCatalog, error) {
	read, err := q.Query(ctx, `select c.oid::regclass::text, a.attname::text,
			coalesce(pg_get_expr(d.adbin, d.adrelid), ''), t.typname::text,
			a.attidentity = '' and a.attgenerated = ''
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		join pg_type t on t.oid = a.atttypid
		left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		where `+comparedRelations)
	if err != nil {
		return nil, fmt.Errorf("read column defaults and types: %w", err)
	}
	catalog := map[string]map[string]supersedeColumnCatalog{}
	var table, column string
	var info supersedeColumnCatalog
	if _, err := pgx.ForEachRow(read, []any{&table, &column, &info.defaultExpr, &info.typeName, &info.writable}, func() error {
		if catalog[table] == nil {
			catalog[table] = map[string]supersedeColumnCatalog{}
		}
		catalog[table][column] = info
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read column defaults and types: %w", err)
	}
	return catalog, nil
}

func supersedeCompareValues(ctx context.Context, set []pgmigrate.Migration, databases []supersedeDatabase, snapshots []supersedeFinalSnapshot, sequences runVaryingColumns) (result error) {
	doneValues := supersedeValueStage("semantic_comparison", databases)
	defer supersedeTraceReturned(doneValues, &result)
	for i := 1; i < len(databases); i++ {
		if diff := dbcompare.SchemaDiff(snapshots[0].schema, snapshots[i].schema); diff != "" {
			return fmt.Errorf("schema differs for %s against %s: %s", databases[0].history, databases[i].history, diff)
		}
		if !slices.Equal(snapshots[0].tables, snapshots[i].tables) {
			return fmt.Errorf("compared tables differ for %s", databases[i].history)
		}
	}
	var tables []string
	for _, table := range snapshots[0].tables {
		if table == versionTable {
			continue
		}
		for i := 1; i < len(snapshots); i++ {
			if snapshots[0].rows[table] != snapshots[i].rows[table] {
				tables = append(tables, table)
				break
			}
		}
	}
	doneCatalog := supersedeValueStage("catalog", databases)
	catalog, err := readSupersedeColumnCatalog(ctx, databases[0].store.Pool)
	doneCatalog(err)
	if err != nil {
		return err
	}
	doneFetch := supersedeValueStage("fetch_rows", databases)
	defer supersedeTraceReturned(doneFetch, &result)
	fetched := make([]map[string]supersedeFetchedTable, len(databases))
	if len(tables) > 0 {
		fetchErrors := make([]error, len(databases))
		var wg sync.WaitGroup
		for i, database := range databases {
			wg.Add(1)
			go func(i int, database supersedeDatabase) {
				defer wg.Done()
				fetched[i], fetchErrors[i] = readSupersedeTables(ctx, database.store.Pool, snapshots[i], tables)
			}(i, database)
		}
		wg.Wait()
		for _, err := range fetchErrors {
			if err != nil {
				return err
			}
		}
	}
	doneFetch()
	doneSources := supersedeValueStage("time_sources", databases)
	evidence, err := supersedeTimeSources(ctx, databases[0].store.Pool, databases[0].writeTables, catalog)
	doneSources(err)
	if err != nil {
		return err
	}
	doneExpected := supersedeValueStage("expected_times", databases)
	expected, err := supersedeExpectedTimes(ctx, databases, evidence)
	doneExpected(err)
	if err != nil {
		return err
	}
	if unexplained := supersedeUnexplainedTimeTables(databases, fetched, evidence, expected); len(unexplained) > 0 {
		doneMigrationSources := supersedeValueStage("migration_sources", databases)
		defer supersedeTraceReturned(doneMigrationSources, &result)
		if err := supersedeMigrationTimeSources(set, unexplained, evidence); err != nil {
			return err
		}
		doneMigrationSources()
		doneExpectedAgain := supersedeValueStage("expected_times_after_migration_sources", databases)
		defer supersedeTraceReturned(doneExpectedAgain, &result)
		if expected, err = supersedeExpectedTimes(ctx, databases, evidence); err != nil {
			return err
		}
		doneExpectedAgain()
	}
	doneRender := supersedeValueStage("build_histories", databases)
	defer supersedeTraceReturned(doneRender, &result)
	histories := make([]*supersedeValueHistory, len(databases))
	for i := range databases {
		history, err := buildSupersedeValueHistory(databases[i], fetched[i], tables, catalog, sequences, evidence, expected[i])
		if err != nil {
			return fmt.Errorf("%s: %w; source: recorded migration/entry/end-write transaction and the default, trigger and migration expressions", databases[i].history, err)
		}
		histories[i] = history
	}
	doneRender()
	donePrepare := supersedeValueStage("prepare_histories", databases)
	supersedePrepareValueHistories(histories)
	donePrepare()
	doneWritesCompare := supersedeValueStage("write_differences", databases)
	defer supersedeTraceReturned(doneWritesCompare, &result)
	for _, table := range databases[0].writeTables {
		for i := 1; i < len(databases); i++ {
			if err := supersedeWriteDifference(table, databases[0].writes[table.name], databases[i].writes[table.name], [2]*supersedeValueHistory{histories[0], histories[i]}); err != nil {
				var columns []pgmigrate.TableColumn
				for _, column := range table.columns {
					columns = append(columns, pgmigrate.TableColumn{Table: strings.TrimPrefix(table.name, "public."), Column: column.name})
				}
				return fmt.Errorf("end writes before listed removals for %s against %s: %w; %s", databases[0].history, databases[i].history, err, supersedeSourceSummary(set, columns))
			}
		}
	}
	doneWritesCompare()
	doneRowsCompare := supersedeValueStage("row_differences", databases)
	defer supersedeTraceReturned(doneRowsCompare, &result)
	for _, table := range tables {
		for i := 1; i < len(databases); i++ {
			if err := supersedeCompareTableHistory(set, table, databases[0].history, histories[0], databases[i].history, histories[i]); err != nil {
				return err
			}
		}
	}
	doneRowsCompare()
	doneValues()
	return nil
}

type supersedeFetchedTable struct {
	columns []string
	rows    [][]*string
}

func readSupersedeTables(ctx context.Context, q supersedeBatcher, snapshot supersedeFinalSnapshot, tables []string) (map[string]supersedeFetchedTable, error) {
	batch := &pgx.Batch{}
	tableColumns := make([][]string, len(tables))
	for i, table := range tables {
		columns := snapshot.columns[table]
		tableColumns[i] = columns
		projected := make([]string, len(columns))
		for j, column := range columns {
			projected[j] = pgx.Identifier{column}.Sanitize() + "::text"
		}
		batch.Queue("select array[" + strings.Join(projected, ", ") + "] from (" + snapshot.compared[table] + ") r")
	}
	results := q.SendBatch(ctx, batch)
	fetched := make(map[string]supersedeFetchedTable, len(tables))
	for i, table := range tables {
		read, err := results.Query()
		if err != nil {
			_ = results.Close()
			return nil, fmt.Errorf("read differing rows of %s: %w", table, err)
		}
		rows, err := pgx.CollectRows(read, pgx.RowTo[[]*string])
		if err != nil {
			_ = results.Close()
			return nil, fmt.Errorf("read differing rows of %s: %w", table, err)
		}
		fetched[table] = supersedeFetchedTable{columns: tableColumns[i], rows: rows}
	}
	if err := results.Close(); err != nil {
		return nil, fmt.Errorf("read differing rows of compared tables: %w", err)
	}
	return fetched, nil
}

func buildSupersedeValueHistory(database supersedeDatabase, fetched map[string]supersedeFetchedTable, tables []string, catalog map[string]map[string]supersedeColumnCatalog, sequences runVaryingColumns, evidence supersedeTimeEvidence, expected supersedeTimeExpressions) (*supersedeValueHistory, error) {
	history := &supersedeValueHistory{tableFacts: map[string][]int{}, writeFacts: map[string]map[int]int{}}
	atomByKey := map[string]int{}
	var sourceAmbiguity error
	addFact := func(table string, write int, columns []string, cells []*string) int {
		id := len(history.facts)
		fact := supersedeValueFact{table: table, write: write, columns: columns, cells: cells, parts: make([][]supersedeCellPart, len(cells))}
		for j, cell := range cells {
			if cell == nil {
				continue
			}
			if sequences[table][columns[j]] {
				fact.parts[j] = []supersedeCellPart{{text: "<sequence>", atom: -1}}
				continue
			}
			if catalog[table][columns[j]].typeName == "xid8" {
				for _, event := range database.events {
					if event.xid == *cell {
						fact.parts[j] = []supersedeCellPart{{text: "xid(" + event.label + ")", atom: -1}}
						break
					}
				}
				if len(fact.parts[j]) > 0 {
					continue
				}
			}
			supported := evidence[supersedeCellSource{table, columns[j]}]
			var times [][]int
			if len(supported) > 0 {
				times = supersedeTimePattern.FindAllStringIndex(*cell, -1)
			}
			cursor := 0
			for _, loc := range times {
				parsed, ok := supersedeParseTimestamp((*cell)[loc[0]:loc[1]])
				if !ok {
					continue
				}
				class, clock, matched := supersedeClassifyTime(database.events, parsed, supported, expected)
				if !matched {
					continue
				}
				if loc[0] > cursor {
					fact.parts[j] = append(fact.parts[j], supersedeCellPart{text: (*cell)[cursor:loc[0]], atom: -1})
				}
				if clock {
					key := parsed.UTC().Format(time.RFC3339Nano)
					atomID, found := atomByKey[key]
					if !found {
						atomID = len(history.atoms)
						atomByKey[key] = atomID
						history.atoms = append(history.atoms, supersedeClockAtom{class: class, raw: key})
					} else if history.atoms[atomID].class != class {
						sourceAmbiguity = fmt.Errorf("unresolved generated time source for %s.%s: %s matches %s and %s", table, columns[j], key, history.atoms[atomID].class, class)
					}
					fact.parts[j] = append(fact.parts[j], supersedeCellPart{atom: atomID})
				} else {
					fact.parts[j] = append(fact.parts[j], supersedeCellPart{text: class, atom: -1})
				}
				cursor = loc[1]
			}
			if cursor < len(*cell) {
				fact.parts[j] = append(fact.parts[j], supersedeCellPart{text: (*cell)[cursor:], atom: -1})
			}
		}
		history.facts = append(history.facts, fact)
		return id
	}
	for _, table := range tables {
		for _, row := range fetched[table].rows {
			id := addFact(table, -1, fetched[table].columns, row)
			history.tableFacts[table] = append(history.tableFacts[table], id)
		}
	}
	for _, table := range database.writeTables {
		columns := make([]string, len(table.columns))
		for j, column := range table.columns {
			columns[j] = column.name
		}
		history.writeFacts[table.name] = map[int]int{}
		for idx, outcome := range database.writes[table.name] {
			cells := make([]*string, len(columns))
			for j, column := range columns {
				cells[j] = outcome.row[column]
			}
			history.writeFacts[table.name][idx] = addFact(table.name, idx, columns, cells)
		}
	}
	if sourceAmbiguity != nil {
		return nil, sourceAmbiguity
	}
	for i := range history.facts {
		fact := &history.facts[i]
		anchor := history.renderAnchor(fact)
		for j, parts := range fact.parts {
			for slot, part := range parts {
				if part.atom >= 0 {
					history.atoms[part.atom].uses = append(history.atoms[part.atom].uses, fmt.Sprintf("%s#%d:%s:%d:%s", fact.table, fact.write, fact.columns[j], slot, anchor))
				}
			}
		}
	}
	used := map[string]int{}
	for i := range history.atoms {
		atom := &history.atoms[i]
		slices.Sort(atom.uses)
		encoded, _ := json.Marshal([]any{atom.class, atom.uses})
		atom.token = string(encoded)
		if other, ambiguous := used[atom.token]; ambiguous {
			return nil, fmt.Errorf("unresolved generated clock ambiguity: cells %s and %s have the same source and stable row context %s", history.atoms[other].raw, atom.raw, strings.Join(atom.uses, "; "))
		}
		used[atom.token] = i
	}
	return history, nil
}

func supersedePrepareValueHistories(histories []*supersedeValueHistory) {
	tokens := map[string]string{}
	for _, history := range histories {
		for i := range history.atoms {
			atom := &history.atoms[i]
			token, found := tokens[atom.token]
			if !found {
				token = strconv.Itoa(len(tokens))
				tokens[atom.token] = token
			}
			atom.token = token
		}
	}
	for _, history := range histories {
		for i := range history.facts {
			fact := &history.facts[i]
			fact.normalized = make([]string, len(fact.cells))
			for j := range fact.cells {
				fact.normalized[j] = history.renderCell(fact, j, false)
			}
			if fact.write < 0 {
				encoded, _ := json.Marshal(fact.normalized)
				fact.rendered = string(encoded)
			}
		}
	}
}

func (h *supersedeValueHistory) renderCell(fact *supersedeValueFact, column int, anchors bool) string {
	if fact.cells[column] == nil {
		return "NULL"
	}
	var parts []string
	for _, part := range fact.parts[column] {
		if part.atom < 0 {
			parts = append(parts, "literal:"+part.text)
		} else if anchors {
			parts = append(parts, "generated:"+h.atoms[part.atom].class)
		} else {
			parts = append(parts, "generated:"+h.atoms[part.atom].token)
		}
	}
	encoded, _ := json.Marshal(parts)
	return string(encoded)
}

func (h *supersedeValueHistory) renderAnchor(fact *supersedeValueFact) string {
	cells := make([]string, len(fact.cells))
	for j := range fact.cells {
		cells[j] = h.renderCell(fact, j, true)
	}
	encoded, _ := json.Marshal(cells)
	return string(encoded)
}

func (h *supersedeValueHistory) writeCell(table string, index int, column string) string {
	factID, ok := h.writeFacts[table][index]
	if !ok {
		return ""
	}
	fact := &h.facts[factID]
	colIdx := slices.Index(fact.columns, column)
	if colIdx < 0 {
		return ""
	}
	return fact.normalized[colIdx]
}

func supersedeParseTimestamp(text string) (time.Time, bool) {
	normalized := strings.Replace(text, " ", "T", 1)
	for _, layout := range []string{"2006-01-02T15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999Z07"} {
		if parsed, err := time.Parse(layout, normalized); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

func supersedeClassifyTime(events []supersedeValueEvent, parsed time.Time, supported map[string]bool, expected supersedeTimeExpressions) (string, bool, bool) {
	var expressions []string
	for source := range supported {
		if class := expected[source][parsed.UTC()]; class != "" {
			expressions = append(expressions, class)
		}
	}
	if len(expressions) > 0 {
		slices.Sort(expressions)
		return strings.Join(expressions, " = "), true, true
	}
	if !supported["clock"] && !supported["transaction"] {
		return "", false, false
	}
	for _, event := range events {
		if parsed.Equal(event.start) {
			return "transaction time(" + event.label + ")", false, true
		}
	}
	for _, event := range events {
		if supported["clock"] && !parsed.Before(event.start) && !parsed.After(event.until) {
			return "clock time(" + event.label + ")", true, true
		}
	}
	return "", false, false
}

func supersedeCompareTableHistory(set []pgmigrate.Migration, table, firstLabel string, first *supersedeValueHistory, otherLabel string, other *supersedeValueHistory) error {
	left := map[string][]int{}
	for _, id := range first.tableFacts[table] {
		rendered := first.facts[id].rendered
		left[rendered] = append(left[rendered], id)
	}
	var onlyOther []int
	for _, id := range other.tableFacts[table] {
		rendered := other.facts[id].rendered
		if list := left[rendered]; len(list) > 0 {
			left[rendered] = list[1:]
		} else {
			onlyOther = append(onlyOther, id)
		}
	}
	var onlyFirst []int
	for _, rendered := range slices.Sorted(maps.Keys(left)) {
		onlyFirst = append(onlyFirst, left[rendered]...)
	}
	if len(onlyFirst) == 0 && len(onlyOther) == 0 {
		return nil
	}
	if len(onlyFirst) == 0 || len(onlyOther) == 0 {
		return fmt.Errorf("rows of %s differ for %s against %s: %d rows / %d rows (%d unmatched / %d unmatched)", table, firstLabel, otherLabel, len(first.tableFacts[table]), len(other.tableFacts[table]), len(onlyFirst), len(onlyOther))
	}
	lf, rf := &first.facts[onlyFirst[0]], &other.facts[onlyOther[0]]
	best := len(lf.cells) + 1
	for _, l := range onlyFirst {
		for _, r := range onlyOther {
			x, y := &first.facts[l], &other.facts[r]
			n := 0
			for j := range x.cells {
				if x.normalized[j] != y.normalized[j] {
					n++
				}
			}
			if n < best {
				best, lf, rf = n, x, y
			}
		}
	}
	var details []string
	var columns []pgmigrate.TableColumn
	for j, column := range lf.columns {
		if lf.normalized[j] != rf.normalized[j] {
			details = append(details, fmt.Sprintf("column %s cell %s / %s", column, supersedeCellText(lf.cells[j]), supersedeCellText(rf.cells[j])))
			columns = append(columns, pgmigrate.TableColumn{Table: strings.TrimPrefix(table, "public."), Column: column})
		}
	}
	return fmt.Errorf("rows of %s differ for %s against %s: %s; unsupported or ambiguous generation is not ignored; %s", table, firstLabel, otherLabel, strings.Join(details, "; "), supersedeSourceSummary(set, columns))
}

func supersedeSourceSummary(set []pgmigrate.Migration, columns []pgmigrate.TableColumn) string {
	sources, err := pgmigrate.ColumnSources(set, columns)
	if err != nil {
		return "source lookup error: " + err.Error()
	}
	var parts []string
	for _, column := range columns {
		list := sources[column]
		if len(list) == 0 {
			parts = append(parts, fmt.Sprintf("source %s.%s: no static writer; inspect its default and trigger functions", column.Table, column.Column))
			continue
		}
		for _, source := range list {
			parts = append(parts, fmt.Sprintf("source %s.%s: %s:%d %s (calls: %s)", column.Table, column.Column, source.File, source.Line, source.Text, strings.Join(source.Calls, ", ")))
		}
	}
	return strings.Join(parts, "; ")
}

func supersedeTimeSources(ctx context.Context, q pgmigrate.Querier, tables []*seedTable, catalog map[string]map[string]supersedeColumnCatalog) (supersedeTimeEvidence, error) {
	evidence := supersedeTimeEvidence{}
	kinds := map[string]string{}
	add := func(table, column, expression string) error {
		kind, parsed := kinds[expression]
		if !parsed {
			tree, err := pgquery.Parse("select " + expression)
			if err != nil {
				return fmt.Errorf("read the time source of %s.%s, %s: %w", table, column, expression, err)
			}
			kind = supersedeTimeKind(tree.GetStmts()[0].GetStmt().GetSelectStmt().GetTargetList()[0].GetResTarget().GetVal(), tree.GetVersion())
			kinds[expression] = kind
		}
		evidence.add(supersedeCellSource{table, column}, kind)
		return nil
	}
	for _, table := range tables {
		for _, column := range table.columns {
			expression := catalog[table.name][column.name].defaultExpr
			if column.typeName != "timestamptz" || expression == "" {
				continue
			}
			if err := add(table.name, column.name, expression); err != nil {
				return nil, err
			}
		}
	}
	read, err := q.Query(ctx, `select distinct c.oid::regclass::text, p.prosrc
		from pg_trigger t join pg_class c on c.oid = t.tgrelid
		join pg_namespace n on n.oid = c.relnamespace join pg_proc p on p.oid = t.tgfoid
		where not t.tgisinternal and `+comparedRelations)
	if err != nil {
		return nil, fmt.Errorf("read generated-value trigger sources: %w", err)
	}
	type triggerSource struct{ table, body string }
	triggers, err := pgx.CollectRows(read, func(row pgx.CollectableRow) (triggerSource, error) {
		var source triggerSource
		err := row.Scan(&source.table, &source.body)
		return source, err
	})
	if err != nil {
		return nil, err
	}
	for _, trigger := range triggers {
		for column, info := range catalog[trigger.table] {
			if info.typeName != "timestamptz" {
				continue
			}
			pattern := `(?i)\bnew\s*\.\s*` + regexp.QuoteMeta(column) + `\s*(?::=|=)\s*((?:pg_catalog\.)?(?:clock_timestamp|statement_timestamp|now|transaction_timestamp)\s*\(\s*\))\s*;`
			for _, match := range regexp.MustCompile(pattern).FindAllStringSubmatch(trigger.body, -1) {
				if err := add(trigger.table, column, match[1]); err != nil {
					return nil, err
				}
			}
		}
	}
	return evidence, nil
}

func supersedeMigrationTimeSources(set []pgmigrate.Migration, tables []*seedTable, evidence supersedeTimeEvidence) error {
	listed := map[string]string{}
	timed := map[supersedeCellSource]bool{}
	var columns []pgmigrate.TableColumn
	for _, table := range tables {
		listed[table.relname] = table.name
		for _, column := range table.columns {
			if column.typeName == "timestamptz" {
				timed[supersedeCellSource{table.name, column.name}] = true
				columns = append(columns, pgmigrate.TableColumn{Table: table.relname, Column: column.name})
			}
		}
	}
	sources, err := pgmigrate.ColumnSources(set, columns)
	if err != nil {
		return fmt.Errorf("read generated transaction-time sources: %w", err)
	}
	for _, table := range tables {
		for _, column := range table.columns {
			for _, writer := range sources[pgmigrate.TableColumn{Table: table.relname, Column: column.name}] {
				if slices.ContainsFunc(writer.Calls, func(call string) bool {
					return call == "now" || call == "current_timestamp" || call == "transaction_timestamp"
				}) {
					evidence.add(supersedeCellSource{table.name, column.name}, "transaction")
				}
			}
		}
	}

	type copied struct{ target, source supersedeCellSource }
	var copies []copied
	write := func(relation *pg_query.RangeVar, column string, value *pg_query.Node, version int32) {
		table := listed[relation.GetRelname()]
		if table == "" || relation.GetSchemaname() != "" && relation.GetSchemaname() != "public" {
			return
		}
		target := supersedeCellSource{table, column}
		if kind := supersedeTimeKind(value, version); timed[target] || !strings.HasPrefix(kind, supersedeExpressionKind) {
			evidence.add(target, kind)
		}
		if fields := value.GetColumnRef().GetFields(); len(fields) > 0 {
			if source := fields[len(fields)-1].GetString_().GetSval(); source != "" {
				copies = append(copies, copied{target, supersedeCellSource{table, source}})
			}
		}
	}
	defaults := func(relation *pg_query.RangeVar, definition *pg_query.ColumnDef, version int32) {
		for _, node := range definition.GetConstraints() {
			if constraint := node.GetConstraint(); constraint.GetContype() == pg_query.ConstrType_CONSTR_DEFAULT {
				write(relation, definition.GetColname(), constraint.GetRawExpr(), version)
			}
		}
	}
	var visit func(protoreflect.Message, int32)
	visit = func(m protoreflect.Message, version int32) {
		switch statement := m.Interface().(type) {
		case *pg_query.UpdateStmt:
			for _, node := range statement.GetTargetList() {
				target := node.GetResTarget()
				write(statement.GetRelation(), target.GetName(), target.GetVal(), version)
			}
		case *pg_query.CreateStmt:
			for _, element := range statement.GetTableElts() {
				defaults(statement.GetRelation(), element.GetColumnDef(), version)
			}
		case *pg_query.AlterTableStmt:
			for _, node := range statement.GetCmds() {
				switch command := node.GetAlterTableCmd(); command.GetSubtype() {
				case pg_query.AlterTableType_AT_AddColumn:
					defaults(statement.GetRelation(), command.GetDef().GetColumnDef(), version)
				case pg_query.AlterTableType_AT_ColumnDefault:
					write(statement.GetRelation(), command.GetName(), command.GetDef(), version)
				}
			}
		}
		m.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			switch {
			case field.IsList() && field.Message() != nil:
				for i := range value.List().Len() {
					visit(value.List().Get(i).Message(), version)
				}
			case field.Message() != nil && !field.IsMap():
				visit(value.Message(), version)
			}
			return true
		})
	}
	for _, migration := range set {
		if migration.Baseline != nil {
			continue
		}
		lowerFile := strings.ToLower(migration.SQL)
		if !slices.ContainsFunc(tables, func(table *seedTable) bool {
			return strings.Contains(lowerFile, strings.ToLower(table.relname)) || strings.ContainsAny(table.relname, " \t\r\n\f\v")
		}) {
			continue
		}
		for _, sql := range pgmigrate.Statements(migration.SQL) {
			lower := strings.ToLower(sql)
			writes := strings.Contains(lower, "update") && strings.Contains(lower, "set") || supersedeTimeCallPattern.MatchString(lower)
			if !writes || !slices.ContainsFunc(tables, func(table *seedTable) bool { return strings.Contains(lower, strings.ToLower(table.relname)) }) {
				continue
			}
			tree, err := pgquery.Parse(sql)
			if err != nil {
				return fmt.Errorf("read copied timestamp source in %s: %w", migration.Name, err)
			}
			visit(tree.ProtoReflect(), tree.GetVersion())
		}
	}
	for range len(copies) + 1 {
		changed := false
		for _, pair := range copies {
			for kind := range evidence[pair.source] {
				changed = evidence.add(pair.target, kind) || changed
			}
		}
		if !changed {
			break
		}
	}
	return nil
}

func (e supersedeTimeEvidence) add(source supersedeCellSource, kind string) bool {
	if kind == "" || e[source][kind] {
		return false
	}
	if e[source] == nil {
		e[source] = map[string]bool{}
	}
	e[source][kind] = true
	return true
}

func supersedeTimeKind(node *pg_query.Node, version int32) string {
	if node == nil {
		return ""
	}
	if kind := supersedeDirectTimeKind(node); kind != "" {
		return kind
	}
	expression := proto.Clone(node).(*pg_query.Node)
	if used, ok := supersedeBindStart(expression); !used || !ok {
		return ""
	}
	selected := &pg_query.SelectStmt{
		TargetList:  []*pg_query.Node{pg_query.MakeResTargetNodeWithVal(expression, -1)},
		Op:          pg_query.SetOperation_SETOP_NONE,
		LimitOption: pg_query.LimitOption_LIMIT_OPTION_DEFAULT,
	}
	tree := &pg_query.ParseResult{Version: version, Stmts: []*pg_query.RawStmt{{Stmt: &pg_query.Node{Node: &pg_query.Node_SelectStmt{SelectStmt: selected}}}}}
	sql, err := pgquery.Deparse(tree)
	if err != nil {
		return ""
	}
	return supersedeExpressionKind + strings.TrimPrefix(sql, "SELECT ")
}

func supersedeBindStart(node *pg_query.Node) (used, ok bool) {
	if fn := node.GetSqlvalueFunction(); fn != nil && fn.GetOp() == pg_query.SQLValueFunctionOp_SVFOP_CURRENT_TIMESTAMP_N {
		return false, false
	}
	if supersedeDirectTimeKind(node) == "transaction" {
		node.Node = pg_query.MakeColumnRefNode([]*pg_query.Node{pg_query.MakeStrNode("supersede_start")}, -1).Node
		return true, true
	}
	switch value := node.GetNode().(type) {
	case *pg_query.Node_AConst:
		return false, true
	case *pg_query.Node_TypeCast:
		return supersedeBindStart(value.TypeCast.GetArg())
	case *pg_query.Node_AExpr:
		if value.AExpr.GetKind() != pg_query.A_Expr_Kind_AEXPR_OP {
			return false, false
		}
		used, ok = supersedeBindStart(value.AExpr.GetRexpr())
		if left := value.AExpr.GetLexpr(); ok && left != nil {
			leftUsed, leftOK := supersedeBindStart(left)
			used, ok = used || leftUsed, leftOK
		}
		return used, ok
	}
	return false, false
}

func supersedeDirectTimeKind(node *pg_query.Node) string {
	if call := node.GetFuncCall(); call != nil && len(call.GetArgs()) == 0 && len(call.GetFuncname()) > 0 {
		names := call.GetFuncname()
		if len(names) != 1 && (len(names) != 2 || names[0].GetString_().GetSval() != "pg_catalog") {
			return ""
		}
		switch names[len(names)-1].GetString_().GetSval() {
		case "now", "transaction_timestamp":
			return "transaction"
		case "clock_timestamp", "statement_timestamp":
			return "clock"
		}
	}
	if strings.HasPrefix(node.GetSqlvalueFunction().GetOp().String(), "SVFOP_CURRENT_TIMESTAMP") {
		return "transaction"
	}
	return ""
}

func supersedeExpectedTimes(ctx context.Context, databases []supersedeDatabase, evidence supersedeTimeEvidence) ([]supersedeTimeExpressions, error) {
	found := map[string]bool{}
	for _, kinds := range evidence {
		for kind := range kinds {
			if strings.HasPrefix(kind, supersedeExpressionKind) {
				found[kind] = true
			}
		}
	}
	expected := make([]supersedeTimeExpressions, len(databases))
	if len(found) == 0 {
		return expected, nil
	}
	expressions := slices.Sorted(maps.Keys(found))
	values := make([]string, len(expressions))
	for i, expression := range expressions {
		values[i] = fmt.Sprintf("(%d, (%s)::timestamptz)", i, strings.TrimPrefix(expression, supersedeExpressionKind))
	}
	query := "select e.n, x.source, x.value from unnest($1::timestamptz[]) with ordinality e(supersede_start, n), lateral (values " +
		strings.Join(values, ", ") + ") x(source, value) order by e.n"
	for i, database := range databases {
		starts := make([]time.Time, len(database.events))
		for j, event := range database.events {
			starts[j] = event.start
		}
		read, err := database.store.Pool.Query(ctx, query, starts)
		if err != nil {
			return nil, fmt.Errorf("%s: evaluate time sources %v: %w", database.history, expressions, err)
		}
		expected[i] = supersedeTimeExpressions{}
		var event, source int
		var value *time.Time
		if _, err := pgx.ForEachRow(read, []any{&event, &source, &value}, func() error {
			if value == nil {
				return nil
			}
			expression := expressions[source]
			if expected[i][expression] == nil {
				expected[i][expression] = map[time.Time]string{}
			}
			key := value.UTC()
			class := "transaction time(" + database.events[event-1].label + ") as " + strings.TrimPrefix(expression, supersedeExpressionKind)
			if previous := expected[i][expression][key]; previous != "" && previous != class {
				return fmt.Errorf("ambiguous time source %s: %s and %s both produce %s", expression, previous, class, key)
			}
			expected[i][expression][key] = class
			return nil
		}); err != nil {
			return nil, fmt.Errorf("%s: evaluate time sources %v: %w", database.history, expressions, err)
		}
	}
	return expected, nil
}

func supersedeUnexplainedTimeTables(databases []supersedeDatabase, fetched []map[string]supersedeFetchedTable, evidence supersedeTimeEvidence, expected []supersedeTimeExpressions) []*seedTable {
	type heldTime struct {
		column string
		at     time.Time
	}
	var unexplained []*seedTable
tables:
	for _, table := range databases[0].writeTables {
		held := make([]map[heldTime]bool, len(databases))
		for i, database := range databases {
			held[i] = map[heldTime]bool{}
			hold := func(column string, cell *string) {
				if cell == nil {
					return
				}
				for _, text := range supersedeTimePattern.FindAllString(*cell, -1) {
					if parsed, ok := supersedeParseTimestamp(text); ok {
						held[i][heldTime{column, parsed.UTC()}] = true
					}
				}
			}
			rows := fetched[i][table.name]
			for _, row := range rows.rows {
				for j, cell := range row {
					hold(rows.columns[j], cell)
				}
			}
			for _, outcome := range database.writes[table.name] {
				for column, cell := range outcome.row {
					hold(column, cell)
				}
			}
		}
		for i, database := range databases {
			for value := range held[i] {
				if !slices.ContainsFunc(held, func(other map[heldTime]bool) bool { return !other[value] }) {
					continue
				}
				source := supersedeCellSource{table.name, value.column}
				if _, _, explained := supersedeClassifyTime(database.events, value.at, evidence[source], expected[i]); !explained {
					unexplained = append(unexplained, table)
					continue tables
				}
			}
		}
	}
	return unexplained
}
