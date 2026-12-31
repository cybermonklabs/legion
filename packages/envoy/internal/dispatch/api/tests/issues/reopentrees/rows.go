//go:build testhooks

package reopentrees

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Relation is every row of one table, or the state of one sequence, of a database: Rows holds
// each row as the text of its to_jsonb, every column of it, sorted, once for each copy of it.
type Relation struct {
	Name string   `json:"name"`
	Kind string   `json:"kind"`
	Rows []string `json:"rows"`
}

// relationsSQL lists every table, partitioned table, materialized view and sequence of every
// schema but the system's, by name. A partition is left out: its partitioned table's rows hold its
// rows.
const relationsSQL = `
	select format('%I.%I', n.nspname, c.relname), c.relkind::text
	from pg_class c
	join pg_namespace n on n.oid = c.relnamespace
	where c.relkind in ('r', 'p', 'm', 'S') and not c.relispartition
	  and n.nspname not in ('pg_catalog', 'information_schema')
	  and n.nspname not like 'pg\_toast%' and n.nspname not like 'pg\_temp%'
	order by 1`

// rowsSQL is the read of every row of the relation name of kind: each column of a table's row, or
// a sequence's last value and whether nextval has handed it out.
func rowsSQL(name, kind string) string {
	switch kind {
	case "S":
		return "select jsonb_build_object('last_value', last_value, 'is_called', is_called)::text from " + name
	case "r":
		// ONLY: a table that another inherits does not answer the other's rows twice.
		return "select to_jsonb(t)::text from only " + name + " t"
	default:
		return "select to_jsonb(t)::text from " + name + " t"
	}
}

// Beginner opens a transaction: a store's pool (store.Pool) or one connection (pgx.Conn).
type Beginner interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

// ReadRows reads every row of every relation of the database on from (relationsSQL), in one
// read-only snapshot, with the session settings that fix the text of a value: UTC, ISO dates, full
// float digits and hex bytea.
func ReadRows(ctx context.Context, from Beginner) (relations []Relation, err error) {
	tx, err := from.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin the read of every row: %w", err)
	}
	defer func() { err = errors.Join(err, tx.Rollback(context.WithoutCancel(ctx))) }()
	for _, setting := range []string{
		"set local timezone = 'UTC'", "set local datestyle = 'ISO, YMD'", "set local intervalstyle = 'postgres'",
		"set local extra_float_digits = 3", "set local bytea_output = 'hex'",
	} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, fmt.Errorf("%s: %w", setting, err)
		}
	}
	listed, err := tx.Query(ctx, relationsSQL)
	if err != nil {
		return nil, fmt.Errorf("list the relations: %w", err)
	}
	relations, err = pgx.CollectRows(listed, func(row pgx.CollectableRow) (Relation, error) {
		var relation Relation
		err := row.Scan(&relation.Name, &relation.Kind)
		return relation, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the relations: %w", err)
	}
	if len(relations) == 0 {
		return nil, errors.New("the database lists no relation, so a comparison of its rows would prove nothing")
	}
	batch := &pgx.Batch{}
	for _, relation := range relations {
		batch.Queue(rowsSQL(relation.Name, relation.Kind))
	}
	results := tx.SendBatch(ctx, batch)
	for index := range relations {
		rows, err := results.Query()
		if err != nil {
			_ = results.Close()
			return nil, fmt.Errorf("read the rows of %s: %w", relations[index].Name, err)
		}
		texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			_ = results.Close()
			return nil, fmt.Errorf("read the rows of %s: %w", relations[index].Name, err)
		}
		slices.Sort(texts)
		relations[index].Rows = texts
	}
	if err := results.Close(); err != nil {
		return nil, fmt.Errorf("end the read of every row: %w", err)
	}
	return relations, nil
}

// WriteRows writes relations to path, gzip-compressed, one JSON line for each relation.
func WriteRows(path string, relations []Relation) (err error) {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	compressed := gzip.NewWriter(file)
	encoder := json.NewEncoder(compressed)
	encoder.SetEscapeHTML(false)
	for _, relation := range relations {
		if err := encoder.Encode(relation); err != nil {
			return fmt.Errorf("write the rows of %s: %w", relation.Name, err)
		}
	}
	return compressed.Close()
}

// LoadRows reads the relations WriteRows wrote to path.
func LoadRows(path string) (relations []Relation, err error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	defer func() { err = errors.Join(err, compressed.Close()) }()
	decoder := json.NewDecoder(bufio.NewReader(compressed))
	for decoder.More() {
		var relation Relation
		if err := decoder.Decode(&relation); err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		relations = append(relations, relation)
	}
	if len(relations) == 0 {
		return nil, fmt.Errorf("%s holds no relation", path)
	}
	return relations, nil
}

// shownPerRelation bounds the lines a diff prints for one relation.
const shownPerRelation = 12

// Diff describes how got, the relations of a database, differ from want, those the API path wrote:
// each relation one holds and the other does not, and for each relation whose rows differ, the
// rows of one that the other lacks, paired by key (key answers a table's primary key columns,
// none for a sequence or a table without one) so a changed row shows the columns that differ and
// both of their values. It is empty where they hold the same rows.
func Diff(want, got []Relation, key func(relation string) []string) string {
	wanted := byName(want)
	held := byName(got)
	var lines []string
	for _, name := range slices.Sorted(maps.Keys(wanted)) {
		if _, ok := held[name]; !ok {
			lines = append(lines, fmt.Sprintf("%s: the API path wrote it, and the restored database has no such relation", name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(held)) {
		wantRelation, ok := wanted[name]
		if !ok {
			lines = append(lines, fmt.Sprintf("%s: the restored database has it, and the API path wrote no such relation", name))
			continue
		}
		lines = append(lines, relationDiff(name, wantRelation.Rows, held[name].Rows, key)...)
	}
	return strings.Join(lines, "\n")
}

func byName(relations []Relation) map[string]Relation {
	named := make(map[string]Relation, len(relations))
	for _, relation := range relations {
		named[relation.Name] = relation
	}
	return named
}

// relationDiff is Diff's lines for one relation: nothing where want and got hold the same rows.
func relationDiff(name string, want, got []string, key func(relation string) []string) []string {
	onlyWant, onlyGot := multisetDifference(want, got)
	if len(onlyWant) == 0 && len(onlyGot) == 0 {
		return nil
	}
	lines := []string{fmt.Sprintf("%s: %d rows written by the API path, %d restored; %d of the written rows are not restored and %d restored rows were not written",
		name, len(want), len(got), len(onlyWant), len(onlyGot))}
	columns := key(name)
	wantByKey := map[string][]map[string]json.RawMessage{}
	for _, text := range onlyWant {
		row := decodeRow(text)
		wantByKey[rowKey(row, columns)] = append(wantByKey[rowKey(row, columns)], row)
	}
	var shown []string
	paired := map[string]int{}
	for _, text := range onlyGot {
		row := decodeRow(text)
		identity := rowKey(row, columns)
		if candidates := wantByKey[identity]; len(columns) > 0 && paired[identity] < len(candidates) {
			written := candidates[paired[identity]]
			paired[identity]++
			for _, column := range slices.Sorted(maps.Keys(unionKeys(written, row))) {
				if string(written[column]) != string(row[column]) {
					shown = append(shown, fmt.Sprintf("  row %s: column %s: the API path wrote %s, restored %s", identity, column, orAbsent(written[column]), orAbsent(row[column])))
				}
			}
			continue
		}
		shown = append(shown, "  restored, not written: "+text)
	}
	for identity, rows := range wantByKey {
		for _, row := range rows[min(paired[identity], len(rows)):] {
			encoded, _ := json.Marshal(row)
			shown = append(shown, "  written, not restored: "+string(encoded))
		}
	}
	slices.Sort(shown)
	if len(shown) > shownPerRelation {
		shown = append(shown[:shownPerRelation], fmt.Sprintf("  and %d more lines", len(shown)-shownPerRelation))
	}
	return append(lines, shown...)
}

// multisetDifference answers the texts of want that got lacks, and those of got that want lacks,
// each once for each copy it lacks.
func multisetDifference(want, got []string) (onlyWant, onlyGot []string) {
	counts := map[string]int{}
	for _, text := range want {
		counts[text]++
	}
	for _, text := range got {
		if counts[text] > 0 {
			counts[text]--
			continue
		}
		onlyGot = append(onlyGot, text)
	}
	for _, text := range slices.Sorted(maps.Keys(counts)) {
		for range counts[text] {
			onlyWant = append(onlyWant, text)
		}
	}
	return onlyWant, onlyGot
}

func decodeRow(text string) map[string]json.RawMessage {
	var row map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &row); err != nil {
		return map[string]json.RawMessage{"?": json.RawMessage(fmt.Sprintf("%q", text))}
	}
	return row
}

// rowKey names a row by its key columns, as (a, b)=(1, "x"), or the empty string where columns is
// empty.
func rowKey(row map[string]json.RawMessage, columns []string) string {
	if len(columns) == 0 {
		return ""
	}
	values := make([]string, len(columns))
	for index, column := range columns {
		values[index] = orAbsent(row[column])
	}
	return "(" + strings.Join(columns, ", ") + ")=(" + strings.Join(values, ", ") + ")"
}

func unionKeys(a, b map[string]json.RawMessage) map[string]struct{} {
	keys := map[string]struct{}{}
	for key := range a {
		keys[key] = struct{}{}
	}
	for key := range b {
		keys[key] = struct{}{}
	}
	return keys
}

func orAbsent(value json.RawMessage) string {
	if value == nil {
		return "(no such column)"
	}
	return string(value)
}

// primaryKeySQL answers the columns of a table's primary key, in the key's order.
const primaryKeySQL = `
	select coalesce(array_agg(a.attname::text order by array_position(i.indkey::int2[], a.attnum)), '{}')
	from pg_index i
	join pg_attribute a on a.attrelid = i.indrelid and a.attnum = any(i.indkey::int2[])
	where i.indrelid = $1::regclass and i.indisprimary`

// PrimaryKeys answers Diff's key from database's catalog: a table's primary key columns, none for
// a relation without one or one the catalog does not resolve.
func PrimaryKeys(ctx context.Context, database *store.Store) func(relation string) []string {
	return func(relation string) []string {
		var columns []string
		if err := database.Pool.QueryRow(ctx, primaryKeySQL, relation).Scan(&columns); err != nil {
			return nil
		}
		return columns
	}
}
