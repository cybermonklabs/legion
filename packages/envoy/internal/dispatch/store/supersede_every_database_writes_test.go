package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type supersedeWriteOutcome struct {
	operation string
	state     string
	row       map[string]*string
	event     supersedeValueEvent
}

type supersedeWriteTarget struct {
	predicate string
	args      []any
}

type supersedeKeyColumn struct {
	name    string
	sqlType string
}

type supersedeWritePlan struct {
	table     *seedTable
	keys      []supersedeKeyColumn
	mutable   string
	orderExpr string
	rows      []map[string]string
	fallback  supersedeWriteTarget
}

func supersedeEndWrites(t *testing.T, ctx context.Context, databases []supersedeDatabase, varying runVaryingColumns) error {
	t.Helper()
	metadata := make([]map[string]*seedTable, len(databases))
	connections := make([]*pgx.Conn, len(databases))
	for i, database := range databases {
		pooled, err := database.store.Pool.Acquire(ctx)
		if err != nil {
			return err
		}
		connections[i] = pooled.Conn()
		defer pooled.Release()
	}
	var reading sync.WaitGroup
	readErrors := make([]error, len(databases))
	for i, conn := range connections {
		reading.Add(1)
		go func(i int, conn *pgx.Conn) {
			defer reading.Done()
			if i == 0 {
				metadata[i], readErrors[i] = seedTables(ctx, conn)
				return
			}
			schema, err := readSupersedeSchemaFacts(ctx, conn)
			if err != nil {
				readErrors[i] = err
				return
			}
			metadata[i] = make(map[string]*seedTable, len(schema.tables))
			for _, name := range schema.tables {
				table := &seedTable{name: name}
				for _, column := range schema.columns[name] {
					table.columns = append(table.columns, seedColumn{name: column})
				}
				metadata[i][name] = table
			}
		}(i, conn)
	}
	reading.Wait()
	for _, err := range readErrors {
		if err != nil {
			return err
		}
	}
	common := map[string]*seedTable{}
	for name, table := range metadata[0] {
		copy := *table
		copy.columns = slices.Clone(table.columns)
		present := true
		for _, other := range metadata[1:] {
			if other[name] == nil {
				present = false
				break
			}
			copy.columns = slices.DeleteFunc(copy.columns, func(column seedColumn) bool {
				return !slices.ContainsFunc(other[name].columns, func(c seedColumn) bool { return c.name == column.name })
			})
		}
		if present {
			common[name] = &copy
		}
	}
	order, err := seedOrder(common)
	if err != nil {
		return err
	}
	plans, err := supersedeWritePlans(ctx, connections[0], order, varying)
	if err != nil {
		return err
	}
	if err := supersedeFreezeDefaults(ctx, connections[0], plans); err != nil {
		return err
	}
	parents := make([]map[string]map[string][][]string, len(databases))
	writePlans := make([][]supersedeWritePlan, len(databases))
	var snapshotting sync.WaitGroup
	parentErrors := make([]error, len(databases))
	for i, conn := range connections {
		snapshotting.Add(1)
		go func(i int, conn *pgx.Conn) {
			defer snapshotting.Done()
			parents[i], parentErrors[i] = supersedeParentSnapshot(ctx, conn, order)
			if parentErrors[i] == nil {
				writePlans[i], databases[i].events, parentErrors[i] = supersedeSnapshotWritePlans(ctx, conn, plans, databases[i].events)
			}
		}(i, conn)
	}
	snapshotting.Wait()
	for _, err := range parentErrors {
		if err != nil {
			return err
		}
	}
	targets := make([]map[string]supersedeWriteTarget, len(databases))
	outcomes := make([]map[string][]supersedeWriteOutcome, len(databases))
	writeErrors := make([]error, len(databases))
	var writing sync.WaitGroup
	for i, conn := range connections {
		targets[i] = map[string]supersedeWriteTarget{}
		outcomes[i] = map[string][]supersedeWriteOutcome{}
		writing.Add(1)
		go func(i int, conn *pgx.Conn) {
			defer writing.Done()
			writeErrors[i] = supersedeWriteClone(ctx, conn, writePlans[i], parents[i], targets[i], outcomes[i])
		}(i, conn)
	}
	writing.Wait()
	for _, err := range writeErrors {
		if err != nil {
			return err
		}
	}
	for i, conn := range connections {
		var until time.Time
		if err := conn.QueryRow(ctx, "select clock_timestamp()").Scan(&until); err != nil {
			return err
		}
		for _, plan := range writePlans[i] {
			for _, outcome := range outcomes[i][plan.table.name] {
				if !outcome.event.start.IsZero() {
					event := outcome.event
					event.label = "end write " + plan.table.name + " " + outcome.operation
					databases[i].events = append(databases[i].events, event)
				}
			}
		}
		slices.SortFunc(databases[i].events, func(a, b supersedeValueEvent) int { return a.start.Compare(b.start) })
		for j := range databases[i].events {
			if databases[i].events[j].until.IsZero() {
				databases[i].events[j].until = until
				if j+1 < len(databases[i].events) {
					databases[i].events[j].until = databases[i].events[j+1].start
				}
			}
		}
		databases[i].writes = outcomes[i]
		databases[i].writeTables = order
	}
	t.Logf("supersede: persistent insert/update/delete checked %d common tables using intersection columns", len(order))
	return nil
}

func supersedeWritePlans(ctx context.Context, conn *pgx.Conn, order []*seedTable, varying runVaryingColumns) ([]supersedeWritePlan, error) {
	names := make([]string, len(order))
	for i, table := range order {
		names[i] = table.name
	}
	read, err := conn.Query(ctx, `select c.oid::regclass::text,
			coalesce((select array_agg(a.attname::text order by a.attnum) from pg_attribute a
				where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
				and a.attgenerated = '' and a.attidentity = ''), '{}'),
			coalesce((select array_agg(a.attname::text order by k.at) from pg_index i
				cross join lateral unnest(i.indkey) with ordinality k(attnum, at)
				join pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum
				where i.indrelid = c.oid and i.indisprimary), '{}')
		from pg_class c where c.oid = any($1::text[]::regclass[])`, names)
	if err != nil {
		return nil, fmt.Errorf("read the writable columns and primary keys of the common tables: %w", err)
	}
	type shape struct {
		table    string
		writable []string
		keys     []string
	}
	shapes := map[string]shape{}
	var current shape
	if _, err := pgx.ForEachRow(read, []any{&current.table, &current.writable, &current.keys}, func() error {
		shapes[current.table] = current
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the writable columns and primary keys of the common tables: %w", err)
	}
	plans := make([]supersedeWritePlan, 0, len(order))
	for _, table := range order {
		shape, ok := shapes[table.name]
		if !ok {
			return nil, fmt.Errorf("end writes: the catalog did not describe common table %s", table.name)
		}
		plan := supersedeWritePlan{table: table, orderExpr: supersedeCommonOrderExpr(table, varying[table.name])}
		for _, name := range shape.writable {
			if slices.ContainsFunc(table.columns, func(column seedColumn) bool { return column.name == name }) {
				plan.mutable = name
				break
			}
		}
		colTypes := make(map[string]string, len(table.columns))
		for _, column := range table.columns {
			colTypes[column.name] = column.sqlType
		}
		allKeysCommon := len(shape.keys) > 0
		for _, name := range shape.keys {
			sqlType, ok := colTypes[name]
			if !ok {
				allKeysCommon = false
				break
			}
			plan.keys = append(plan.keys, supersedeKeyColumn{name: name, sqlType: sqlType})
		}
		if !allKeysCommon {
			plan.keys = nil
		}
		plan.rows = []map[string]string{nil}
		if entry, ok := seedEntryRows(table.name); ok {
			plan.rows = nil
			for _, row := range entry {
				copy := maps.Clone(row)
				for _, key := range plan.keys {
					if literal, ok := copy[key.name]; ok && strings.HasPrefix(literal, "'") && strings.HasSuffix(literal, "'") {
						copy[key.name] = strings.TrimSuffix(literal, "'") + "3'"
					}
				}
				plan.rows = append(plan.rows, copy)
			}
			plan.rows = append(plan.rows, entry...)
		}
		plans = append(plans, plan)
	}
	return plans, nil
}

func supersedeParentSnapshot(ctx context.Context, conn *pgx.Conn, order []*seedTable) (map[string]map[string][][]string, error) {
	type request struct {
		table string
		key   seedForeignKey
	}
	batch := &pgx.Batch{}
	var requests []request
	for _, table := range order {
		for _, key := range table.keys {
			if key.parent == table.name {
				continue
			}
			texts := make([]string, len(key.parentColumns))
			set := make([]string, len(key.parentColumns))
			for i, column := range key.parentColumns {
				quoted := pgx.Identifier{column}.Sanitize()
				texts[i] = quoted + "::text"
				set[i] = quoted + " is not null"
			}
			batch.Queue("select array[" + strings.Join(texts, ", ") + "] from " + key.parent +
				" where " + strings.Join(set, " and ") + " order by 1 limit 2")
			requests = append(requests, request{table: table.name, key: key})
		}
	}
	parents := map[string]map[string][][]string{}
	if len(requests) == 0 {
		return parents, nil
	}
	results := conn.SendBatch(ctx, batch)
	for _, request := range requests {
		read, err := results.Query()
		if err != nil {
			_ = results.Close()
			return nil, fmt.Errorf("read the parent rows of %s for key %s: %w", request.key.parent, request.key.name, err)
		}
		rows, err := pgx.CollectRows(read, pgx.RowTo[[]string])
		if err != nil {
			_ = results.Close()
			return nil, fmt.Errorf("read the parent rows of %s for key %s: %w", request.key.parent, request.key.name, err)
		}
		if parents[request.table] == nil {
			parents[request.table] = map[string][][]string{}
		}
		parents[request.table][request.key.name] = rows
	}
	if err := results.Close(); err != nil {
		return nil, fmt.Errorf("read every foreign key's parent rows: %w", err)
	}
	return parents, nil
}

func supersedeSnapshotWritePlans(ctx context.Context, conn *pgx.Conn, plans []supersedeWritePlan, events []supersedeValueEvent) ([]supersedeWritePlan, []supersedeValueEvent, error) {
	type request struct {
		plan, row int
		columns   []string
	}
	snapshots := slices.Clone(plans)
	batch := &pgx.Batch{}
	batch.Queue("select now(), pg_current_xact_id()::text")
	var requests []request
	for i, plan := range plans {
		snapshots[i].rows = make([]map[string]string, len(plan.rows))
		for j, row := range plan.rows {
			var columns, expressions []string
			for _, column := range plan.table.columns {
				if literal, ok := seedEntryValue(plan.table.name, column.name, row); ok {
					columns = append(columns, column.name)
					expressions = append(expressions, "quote_nullable(("+literal+")::text)")
				}
			}
			if len(columns) > 0 {
				batch.Queue("select array[" + strings.Join(expressions, ", ") + "]")
				requests = append(requests, request{plan: i, row: j, columns: columns})
			}
		}
	}
	batch.Queue("select clock_timestamp()")
	for _, plan := range plans {
		batch.Queue("select tableoid::text, ctid::text, " + supersedeKeyExpr(plan.keys) +
			" from " + plan.table.name + " order by " + plan.orderExpr + " limit 1")
	}
	results := conn.SendBatch(ctx, batch)
	event := supersedeValueEvent{label: "frozen end-write inputs"}
	if err := results.QueryRow().Scan(&event.start, &event.xid); err != nil {
		_ = results.Close()
		return nil, events, err
	}
	for _, request := range requests {
		var literals []string
		if err := results.QueryRow().Scan(&literals); err != nil {
			_ = results.Close()
			return nil, events, fmt.Errorf("snapshot the end-write values of %s row %d: %w", plans[request.plan].table.name, request.row+1, err)
		}
		row := make(map[string]string, len(request.columns))
		for i, column := range request.columns {
			row[column] = literals[i]
		}
		snapshots[request.plan].rows[request.row] = row
	}
	if err := results.QueryRow().Scan(&event.until); err != nil {
		_ = results.Close()
		return nil, events, err
	}
	events = append(events, event)
	for i, plan := range plans {
		var oid, physical string
		var keyValues []*string
		err := results.QueryRow().Scan(&oid, &physical, &keyValues)
		if err == nil {
			snapshots[i].fallback = supersedeTargetFor(plan.keys, oid, physical, keyValues)
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			_ = results.Close()
			return nil, events, fmt.Errorf("snapshot the fallback row of %s: %w", plan.table.name, err)
		}
	}
	if err := results.Close(); err != nil {
		return nil, events, fmt.Errorf("snapshot every end-write entry's values: %w", err)
	}
	return snapshots, events, nil
}

func supersedeWriteClone(ctx context.Context, conn *pgx.Conn, plans []supersedeWritePlan, parents map[string]map[string][][]string, targets map[string]supersedeWriteTarget, outcomes map[string][]supersedeWriteOutcome) error {
	for _, plan := range plans {
		table := plan.table
		for _, key := range table.keys {
			if key.parent == table.name || !seedWritesKey(table, key) || len(parents[table.name][key.name]) > 0 {
				continue
			}
			rows, err := parentKeys(ctx, conn, key)
			if err != nil {
				return fmt.Errorf("end writes of %s: read the parent rows of %s for key %s: %w", table.name, key.parent, key.name, err)
			}
			parents[table.name][key.name] = rows
		}
		var target supersedeWriteTarget
		for attempt, row := range plan.rows {
			insert, args, err := seedInsert(table, row, 3, parents[table.name])
			if err != nil {
				return fmt.Errorf("end writes of %s: %w", table.name, err)
			}
			outcome, inserted, err := supersedeRunWrite(ctx, conn, table, insert, args, plan.keys)
			if err != nil {
				return err
			}
			outcome.operation = "insert " + strconv.Itoa(attempt+1)
			outcomes[table.name] = append(outcomes[table.name], outcome)
			if outcome.state == "accepted" {
				target = inserted
				break
			}
		}
		if target.predicate == "" {
			target = plan.fallback
		}
		if target.predicate == "" {
			target.predicate = "(tableoid, ctid) = (select tableoid, ctid from " + table.name + " order by " + plan.orderExpr + " limit 1)"
		}
		if plan.mutable != "" {
			column := pgx.Identifier{plan.mutable}.Sanitize()
			update := "update " + table.name + " set " + column + " = " + column + " where " + target.predicate
			outcome, updated, err := supersedeRunWrite(ctx, conn, table, update, target.args, plan.keys)
			if err != nil {
				return err
			}
			outcome.operation = "update"
			outcomes[table.name] = append(outcomes[table.name], outcome)
			if outcome.state == "accepted" {
				target = updated
			}
		}
		targets[table.name] = target
	}
	for _, plan := range slices.Backward(plans) {
		table := plan.table
		target := targets[table.name]
		outcome, _, err := supersedeRunWrite(ctx, conn, table, "delete from "+table.name+" where "+target.predicate, target.args, nil)
		if err != nil {
			return err
		}
		outcome.operation = "delete"
		outcomes[table.name] = append(outcomes[table.name], outcome)
	}
	return nil
}

func supersedeCommonOrderExpr(table *seedTable, varying map[string]bool) string {
	var parts []string
	for _, column := range table.columns {
		quoted := pgx.Identifier{column.name}.Sanitize()
		if varying[column.name] {
			parts = append(parts, "("+quoted+" is null)::text")
		} else {
			parts = append(parts, "coalesce("+quoted+"::text, '') collate \"C\"")
		}
	}
	if len(parts) == 0 {
		return "ctid"
	}
	return strings.Join(parts, ", ")
}

func supersedeKeyExpr(keys []supersedeKeyColumn) string {
	if len(keys) == 0 {
		return "'{}'::text[]"
	}
	parts := make([]string, len(keys))
	for i, key := range keys {
		parts[i] = pgx.Identifier{key.name}.Sanitize() + "::text"
	}
	return "array[" + strings.Join(parts, ", ") + "]"
}

func supersedeTargetFor(keys []supersedeKeyColumn, oid, physical string, keyValues []*string) supersedeWriteTarget {
	if len(keys) == 0 {
		return supersedeWriteTarget{
			predicate: "tableoid = $1::oid and ctid = $2::tid",
			args:      []any{oid, physical},
		}
	}
	conditions := make([]string, len(keys))
	args := make([]any, len(keys))
	for i, key := range keys {
		conditions[i] = fmt.Sprintf("%s is not distinct from $%d::text::%s", pgx.Identifier{key.name}.Sanitize(), i+1, key.sqlType)
		args[i] = keyValues[i]
	}
	return supersedeWriteTarget{predicate: strings.Join(conditions, " and "), args: args}
}

func supersedeRunWrite(ctx context.Context, conn *pgx.Conn, table *seedTable, sql string, args []any, keys []supersedeKeyColumn) (supersedeWriteOutcome, supersedeWriteTarget, error) {
	var physical, oid *string
	var stored []*string
	var keyValues []*string
	outcome := supersedeWriteOutcome{state: "accepted"}
	var cells []string
	for _, column := range table.columns {
		cells = append(cells, pgx.Identifier{column.name}.Sanitize()+"::text")
	}
	query := "with written as (" + sql + " returning tableoid::text as __supersede_oid, ctid::text as __supersede_tid, " + supersedeKeyExpr(keys) + " as __supersede_keys, *) " +
		"select w.*, now(), pg_current_xact_id()::text from (values (1)) marker(n) left join lateral (" +
		"select array[" + strings.Join(cells, ", ") + "]::text[], __supersede_oid, __supersede_tid, __supersede_keys from written limit 1) w on true"
	queryArgs := make([]any, len(args)+1)
	queryArgs[0] = pgx.QueryExecModeExec
	copy(queryArgs[1:], args)
	err := conn.QueryRow(ctx, query, queryArgs...).Scan(&stored, &oid, &physical, &keyValues, &outcome.event.start, &outcome.event.xid)
	if err != nil {
		if pg := ReadSQLState(err).PgError(); pg != nil {
			return supersedeWriteOutcome{state: pg.Code}, supersedeWriteTarget{}, nil
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return supersedeWriteOutcome{state: "no row"}, supersedeWriteTarget{}, nil
		}
		return supersedeWriteOutcome{}, supersedeWriteTarget{}, fmt.Errorf("end write of %s: %w", table.name, err)
	}
	if oid == nil {
		outcome.state = "no row"
		return outcome, supersedeWriteTarget{}, nil
	}
	outcome.row = make(map[string]*string, len(table.columns))
	for i, column := range table.columns {
		outcome.row[column.name] = stored[i]
	}
	return outcome, supersedeTargetFor(keys, *oid, *physical, keyValues), nil
}

func supersedeWriteDifference(table *seedTable, first, other []supersedeWriteOutcome, values [2]*supersedeValueHistory) error {
	if len(first) != len(other) {
		return fmt.Errorf("writes of %s accepted different insert attempts", table.name)
	}
	for i, a := range first {
		b := other[i]
		if a.state != b.state || a.operation != b.operation {
			return fmt.Errorf("%s %s outcomes differ: %s / %s", table.name, a.operation, a.state, b.state)
		}
		for _, column := range table.columns {
			x := values[0].writeCell(table.name, i, column.name)
			y := values[1].writeCell(table.name, i, column.name)
			if x == y {
				continue
			}
			return fmt.Errorf("%s %s column %s stored %s / %s", table.name, a.operation, column.name, supersedeCellText(a.row[column.name]), supersedeCellText(b.row[column.name]))
		}
	}
	return nil
}
