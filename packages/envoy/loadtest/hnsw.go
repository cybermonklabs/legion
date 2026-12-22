package main

// loadgen hnsw-count: each HNSW index the search walks, its bytes and the distinct values it holds.
// A copy that multiplies the rows can leave a graph near its source's size: pgvector keeps the rows
// of one value in one element where its insert finds that element, so a copy whose rows repeat
// their source's vectors adds rows and few values. The count at the run's multiple against the
// count at multiple 1 tells such a copy from one whose search walks a graph of the multiple's size.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

// hnswCompareTenths is the share of the copy's multiple over the compared count's that an index's
// bytes and distinct values must each grow by, in tenths: nine tenths, so a source whose own rows
// share a vector still passes, at whatever multiple the copy was made (9 times at 10, 6.3 at 7).
const hnswCompareTenths = 9

// hnswGateDistinct is the fewest distinct values at the compared count a meaning graph needs for its
// growth to refuse the copy: a smaller meaning graph, like every index of embeddings, is compared and
// recorded, ungated, since a graph of a near-empty project keeps its few pages at any multiple.
const hnswGateDistinct = 1000

// The bases a comparison holds an index to: its bytes and its distinct values, each.
const (
	hnswBasisBytes    = "bytes"
	hnswBasisDistinct = "distinct"
)

// hnswCountOut is hnsw-count's file; Compare is the comparison -compare made, absent without it.
type hnswCountOut struct {
	At       time.Time        `json:"at"`
	Multiple int              `json:"multiple"`
	Database string           `json:"database"`
	Indexes  []hnswIndexCount `json:"indexes"`
	Compare  *hnswCompare     `json:"compare,omitempty"`
}

// hnswIndexCount is one HNSW index: its schema-qualified name and table's, its operator class, its
// key expression and predicate as the catalogue gives them ("" for no predicate), whether pgvector
// normalizes its values (a cosine operator class), whether it is a meaning graph (an index on a
// partition of meaning_vectors), its bytes, and the distinct values the statement SQL counted over
// its key and predicate.
type hnswIndexCount struct {
	Name       string `json:"name"`
	Table      string `json:"table"`
	Opclass    string `json:"opclass"`
	Key        string `json:"key"`
	Predicate  string `json:"predicate"`
	Normalized bool   `json:"normalized"`
	Meaning    bool   `json:"meaning"`
	Bytes      int64  `json:"bytes"`
	Distinct   int64  `json:"distinct"`
	SQL        string `json:"sql"`
}

// hnswCompare is each index of the compared file held to Factor times its bytes and its distinct
// values there: nine tenths of this count's multiple over the compared file's.
type hnswCompare struct {
	File    string              `json:"file"`
	Factor  float64             `json:"factor"`
	Indexes []hnswComparedIndex `json:"indexes"`
}

// hnswComparedIndex is one index's comparison on one basis: its value in the compared file, its
// value now (null for an index no longer found), whether it holds the factor's times, and whether
// that decides the copy (Gated), with why not where it does not.
type hnswComparedIndex struct {
	Name    string `json:"name"`
	Basis   string `json:"basis"`
	Earlier int64  `json:"earlier"`
	Now     *int64 `json:"now"`
	Passed  bool   `json:"passed"`
	Gated   bool   `json:"gated"`
	Ungated string `json:"ungated,omitempty"`
}

// hnswIndexesQuery finds every index whose access method is hnsw on a table named embeddings or on
// a partition of a table named meaning_vectors (pg_inherits), any schema: its name, its table's,
// its operator class, its key expression and predicate, whether its operator class's family holds
// pgvector's norm support function (HNSW_NORM_PROC, 2, which a cosine class names and with which
// pgvector normalizes each value before it stores it), whether its table is such a partition, and
// its bytes.
const hnswIndexesQuery = `select format('%I.%I', ins.nspname, ic.relname), format('%I.%I', tns.nspname, tc.relname),
  opc.opcname, pg_catalog.pg_get_indexdef(i.indexrelid, 1, true), coalesce(pg_catalog.pg_get_expr(i.indpred, i.indrelid, true), ''),
  exists (select from pg_catalog.pg_amproc ap where ap.amprocfamily = opc.opcfamily and ap.amprocnum = 2),
  m.meaning,
  pg_catalog.pg_relation_size(i.indexrelid)
from pg_catalog.pg_index i
join pg_catalog.pg_class ic on ic.oid = i.indexrelid
join pg_catalog.pg_namespace ins on ins.oid = ic.relnamespace
join pg_catalog.pg_class tc on tc.oid = i.indrelid
join pg_catalog.pg_namespace tns on tns.oid = tc.relnamespace
join pg_catalog.pg_am am on am.oid = ic.relam
join pg_catalog.pg_opclass opc on opc.oid = i.indclass[0]
cross join lateral (select exists (select from pg_catalog.pg_inherits inh join pg_catalog.pg_class p on p.oid = inh.inhparent
                                   where inh.inhrelid = tc.oid and p.relname = 'meaning_vectors') as meaning) m
where am.amname = 'hnsw' and (tc.relname = 'embeddings' or m.meaning)
order by 1`

// hnswDistinctSQL is the count of the distinct values index ix holds: its key expression over its
// own table's rows, under its predicate, l2-normalized where pgvector normalizes the values of its
// operator class. NULL keys count for nothing, as the index holds none.
func hnswDistinctSQL(ix hnswIndexCount) string {
	value := ix.Key
	if ix.Normalized {
		value = "l2_normalize(" + ix.Key + ")"
	}
	sql := "select count(distinct " + value + ") from only " + ix.Table
	if ix.Predicate != "" {
		sql += " where " + ix.Predicate
	}
	return sql
}

// countHNSWIndexes reads every HNSW index of hnswIndexesQuery on conn and counts its distinct
// values with hnswDistinctSQL.
func countHNSWIndexes(ctx context.Context, conn *pgx.Conn) (string, []hnswIndexCount, error) {
	var database string
	if err := conn.QueryRow(ctx, `select current_database()`).Scan(&database); err != nil {
		return "", nil, err
	}
	rows, err := conn.Query(ctx, hnswIndexesQuery)
	if err != nil {
		return "", nil, err
	}
	indexes := []hnswIndexCount{}
	for rows.Next() {
		var ix hnswIndexCount
		if err := rows.Scan(&ix.Name, &ix.Table, &ix.Opclass, &ix.Key, &ix.Predicate, &ix.Normalized, &ix.Meaning, &ix.Bytes); err != nil {
			rows.Close()
			return "", nil, err
		}
		indexes = append(indexes, ix)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	for i := range indexes {
		ix := &indexes[i]
		ix.SQL = hnswDistinctSQL(*ix)
		if err := conn.QueryRow(ctx, ix.SQL).Scan(&ix.Distinct); err != nil {
			return "", nil, fmt.Errorf("counting the distinct values of %s (%s): %w", ix.Name, ix.SQL, err)
		}
	}
	return database, indexes, nil
}

// compareHNSWCounts holds each index of earlier, read from path, to nine tenths of now's multiple
// over earlier's times its bytes and its distinct values there. A meaning graph of at least
// hnswGateDistinct distinct values there is gated: each value below the factor refuses the copy, as
// does the index's absence now. A smaller meaning graph and every index of embeddings are compared
// and recorded, ungated, and refuse nothing. The rule is held in whole numbers (now × 10 ×
// earlier's multiple against 9 × now's multiple × earlier), so a value at the factor exactly
// passes.
func compareHNSWCounts(earlier, now hnswCountOut, path string) (hnswCompare, error) {
	current := make(map[string]hnswIndexCount, len(now.Indexes))
	for _, ix := range now.Indexes {
		current[ix.Name] = ix
	}
	factor := float64(hnswCompareTenths) * float64(now.Multiple) / (10 * float64(earlier.Multiple))
	c := hnswCompare{File: path, Factor: factor, Indexes: []hnswComparedIndex{}}
	var refused []string
	for _, was := range earlier.Indexes {
		ix, found := current[was.Name]
		gated, ungated := was.Meaning && was.Distinct >= hnswGateDistinct, ""
		switch {
		case !was.Meaning:
			ungated = "not a meaning graph (no partition of meaning_vectors): its readings are posted ungated"
		case !gated:
			ungated = fmt.Sprintf("fewer than %d distinct values at multiple %d", hnswGateDistinct, earlier.Multiple)
		}
		if !found && gated {
			refused = append(refused, fmt.Sprintf("%s, of %d bytes and %d distinct values at multiple %d in %s, is no HNSW index the search walks now",
				was.Name, was.Bytes, was.Distinct, earlier.Multiple, path))
		}
		for _, b := range []struct {
			basis      string
			then, held int64
		}{{hnswBasisBytes, was.Bytes, ix.Bytes}, {hnswBasisDistinct, was.Distinct, ix.Distinct}} {
			cmp := hnswComparedIndex{Name: was.Name, Basis: b.basis, Earlier: b.then, Gated: gated, Ungated: ungated}
			if found {
				cmp.Now = new(b.held)
				cmp.Passed = b.held*10*int64(earlier.Multiple) >= hnswCompareTenths*int64(now.Multiple)*b.then
				if !cmp.Passed && gated {
					refused = append(refused, fmt.Sprintf("%s holds %d %s at multiple %d, below %g times its %d at multiple %d in %s",
						ix.Name, b.held, b.basis, now.Multiple, factor, b.then, earlier.Multiple, path))
				}
			}
			c.Indexes = append(c.Indexes, cmp)
		}
	}
	if len(refused) == 0 {
		return c, nil
	}
	return c, fmt.Errorf("HNSW indexes below %g times their bytes or distinct values of %s, nine tenths of multiple %d over %d: %s; a copy whose rows repeat their source's vectors adds rows and few values, since pgvector keeps the rows of one value in one element",
		factor, path, now.Multiple, earlier.Multiple, strings.Join(refused, "; "))
}

func runHNSWCount(args []string) error {
	fs := newCommandFlagSet("hnsw-count", "", "")
	pgFile := fs.String("pg-file", "", "file holding the database's Postgres URL, so no password reaches the command line; its login reads the catalogue and the indexed tables (required)")
	multiple := fs.Int("multiple", 0, "the copy's multiple, recorded in the file (required, at least 1)")
	out := fs.String("out", "", "where the JSON is written (required)")
	compare := fs.String("compare", "", "an earlier hnsw-count file, normally at multiple 1: a meaning graph (an index on a partition of meaning_vectors) of at least 1000 distinct values there whose bytes or distinct values are below nine tenths of this -multiple over that file's multiple times its own there, or that is no longer found, is refused, after the file is written with the comparison; a smaller meaning graph and every index of embeddings are compared and recorded, ungated (default: none)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen hnsw-count -pg-file <path> -multiple <n> -out <file> [-compare <earlier file>]")
		_, _ = fmt.Fprintln(fs.Output(), "Reads each HNSW index of the table embeddings and of each partition of meaning_vectors (any schema):")
		_, _ = fmt.Fprintln(fs.Output(), "its bytes (pg_relation_size) and the distinct values it holds, count(distinct <key>) over its own")
		_, _ = fmt.Fprintln(fs.Output(), "table under its own predicate, the key and predicate as pg_get_indexdef(indexrelid, 1, true) and")
		_, _ = fmt.Fprintln(fs.Output(), "pg_get_expr(indpred, indrelid) give them, casts included. For an operator class whose family holds")
		_, _ = fmt.Fprintln(fs.Output(), "pgvector's norm support function (2: vector_cosine_ops, halfvec_cosine_ops, sparsevec_cosine_ops)")
		_, _ = fmt.Fprintln(fs.Output(), "the key is counted as l2_normalize(<key>), since pgvector normalizes each value before a cosine index")
		_, _ = fmt.Fprintln(fs.Output(), "stores it, so values that differ only in length are one value there; every other class (the l2,")
		_, _ = fmt.Fprintln(fs.Output(), "inner product, l1 and bit classes) is counted as <key>. A zero vector is counted though a cosine")
		_, _ = fmt.Fprintln(fs.Output(), "index skips it. Each index's file entry holds the exact statement it was counted with.")
		_, _ = fmt.Fprintln(fs.Output(), "With -compare it holds each index to the factor times its bytes and its distinct values in the earlier")
		_, _ = fmt.Fprintln(fs.Output(), "file: the factor is nine tenths of this -multiple over the earlier file's multiple (9 at 10 against 1,")
		_, _ = fmt.Fprintln(fs.Output(), "6.3 at 7). A meaning graph, an index on a partition of meaning_vectors, of at least 1000 distinct values")
		_, _ = fmt.Fprintln(fs.Output(), "in the earlier file is gated: it exits 1 where such a graph's value is below the factor times its own,")
		_, _ = fmt.Fprintln(fs.Output(), "or the graph is gone, naming each graph, each value and its basis. A meaning graph of fewer, and every")
		_, _ = fmt.Fprintln(fs.Output(), "index of embeddings, is compared and recorded with gated false and why, and never refuses the copy.")
		_, _ = fmt.Fprintln(fs.Output(), `
The file's fields:
  at, multiple, database, indexes and, with -compare, compare.
  Each indexes entry has name and table (schema-qualified), opclass, key, predicate ("" for
  none), normalized (whether the key is counted as l2_normalize(key)), meaning (whether it is
  an index on a partition of meaning_vectors), bytes, distinct and sql, the statement distinct
  was counted with.
  compare has file, factor and indexes, an entry for each index and basis ("bytes" or
  "distinct"), each with name, basis, earlier, now (null for an index no longer found), passed,
  gated and, where not gated, ungated (why).`)
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	var pg string
	if err := readCredentials(credentialFile{"-pg", "-pg-file", *pgFile, &pg}); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case pg == "":
		return errors.New("-pg-file is required: the file holding the database's Postgres URL")
	case *multiple < 1:
		return fmt.Errorf("-multiple must be at least 1, not %d: the copy's multiple", *multiple)
	case *out == "":
		return errors.New("-out is required: where the count is written")
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg-file's %s is not a Postgres URL", redactPG(pg))
	}
	var earlier hnswCountOut
	if *compare != "" {
		b, err := os.ReadFile(*compare)
		if err != nil {
			return fmt.Errorf("-compare: %w", err)
		}
		if err := json.Unmarshal(b, &earlier); err != nil {
			return fmt.Errorf("-compare %s is not an hnsw-count file: %w", *compare, err)
		}
		if earlier.Multiple < 1 {
			return fmt.Errorf("-compare %s holds multiple %d, so no factor follows from it; an hnsw-count file holds a multiple of at least 1", *compare, earlier.Multiple)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	connect, cancel := context.WithTimeout(ctx, pgReadTimeout)
	defer cancel()
	conn, err := pgx.Connect(connect, pg)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	f := hnswCountOut{At: time.Now().UTC(), Multiple: *multiple}
	if f.Database, f.Indexes, err = countHNSWIndexes(ctx, conn); err != nil {
		return err
	}
	var refused error
	if *compare != "" {
		c, err := compareHNSWCounts(earlier, f, *compare)
		f.Compare, refused = &c, err
	}
	if err := writeIndentedJSON(*out, f); err != nil {
		return err
	}
	lg := newLogger("hnsw-count")
	for _, ix := range f.Indexes {
		lg.Printf("%s on %s: %d bytes, %d distinct values (%s)", ix.Name, ix.Table, ix.Bytes, ix.Distinct, ix.SQL)
	}
	if f.Compare != nil {
		for _, c := range f.Compare.Indexes {
			lg.Printf("%s against %s on its %s: %d then, %s now, passed %t", c.Name, f.Compare.File, c.Basis, c.Earlier, shownCount(c.Now), c.Passed)
		}
	}
	lg.Printf("wrote %s: %d HNSW indexes in %s at multiple %d", *out, len(f.Indexes), f.Database, f.Multiple)
	return refused
}

func shownCount(n *int64) string {
	if n == nil {
		return "none"
	}
	return strconv.FormatInt(*n, 10)
}
