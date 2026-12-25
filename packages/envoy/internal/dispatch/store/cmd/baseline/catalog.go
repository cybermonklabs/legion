package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// catalogFacts are what a schema dump does not show: the extensions' versions, the indexes that are
// not valid or not ready, each sequence's state, and each table's indexes in the order of their
// OIDs, the order the planner reads them in and breaks a tie of two plans' costs by.
type catalogFacts struct {
	extensions map[string]string
	invalid    []string
	sequences  map[string]string
	indexes    map[string][]string
}

// indexOrder is how compareCatalogs compares each table's indexes. Two databases a runner built
// from empty build them in one order, so the history half compares that order (inOIDOrder). A
// database a release migrated and this runner then moved forward builds a late lower-version
// file's index after the indexes of higher files, and holds the right schema all the same, so the
// upgrade half compares only which indexes each table has (asASet); the schema check compares
// their definitions in both halves.
type indexOrder bool

const (
	inOIDOrder indexOrder = true
	asASet     indexOrder = false
)

func readCatalog(ctx context.Context, databaseURL string) (catalogFacts, error) {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return catalogFacts{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	facts := catalogFacts{extensions: map[string]string{}, sequences: map[string]string{}, indexes: map[string][]string{}}
	pairs := func(query string, into map[string]string) error {
		rows, err := conn.Query(ctx, query)
		if err != nil {
			return err
		}
		read, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]string, error) {
			var pair [2]string
			err := r.Scan(&pair[0], &pair[1])
			return pair, err
		})
		for _, pair := range read {
			into[pair[0]] = pair[1]
		}
		return err
	}
	if err := pairs("select extname, extversion from pg_extension", facts.extensions); err != nil {
		return catalogFacts{}, fmt.Errorf("read the extensions: %w", err)
	}
	rows, err := conn.Query(ctx, "select indexrelid::regclass::text from pg_index where not indisvalid or not indisready order by 1")
	if err != nil {
		return catalogFacts{}, fmt.Errorf("read the indexes: %w", err)
	}
	if facts.invalid, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return catalogFacts{}, fmt.Errorf("read the indexes: %w", err)
	}
	rows, err = conn.Query(ctx, `select i.indrelid::regclass::text, i.indexrelid::regclass::text
		from pg_index i join pg_class c on c.oid = i.indrelid join pg_namespace n on n.oid = c.relnamespace
		where `+dbcompare.UserSchema("n.nspname")+` and i.indrelid <> 'public.schema_migrations'::regclass
		order by i.indrelid, i.indexrelid`)
	if err != nil {
		return catalogFacts{}, fmt.Errorf("read the indexes' order: %w", err)
	}
	indexes, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]string, error) {
		var pair [2]string
		err := r.Scan(&pair[0], &pair[1])
		return pair, err
	})
	if err != nil {
		return catalogFacts{}, fmt.Errorf("read the indexes' order: %w", err)
	}
	for _, pair := range indexes {
		facts.indexes[pair[0]] = append(facts.indexes[pair[0]], pair[1])
	}
	sequences := map[string]string{}
	if err := pairs(`select c.oid::regclass::text, quote_ident(n.nspname) || '.' || quote_ident(c.relname)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind = 'S' and `+dbcompare.UserSchema("n.nspname"), sequences); err != nil {
		return catalogFacts{}, fmt.Errorf("read the sequences: %w", err)
	}
	for name, sql := range sequences {
		var last int64
		var called bool
		if err := conn.QueryRow(ctx, "select last_value, is_called from "+sql).Scan(&last, &called); err != nil {
			return catalogFacts{}, fmt.Errorf("read the sequence %s: %w", name, err)
		}
		facts.sequences[name] = fmt.Sprintf("last_value %d, is_called %t", last, called)
	}
	return facts, nil
}

// compareCatalogs is the findings of the extensions, indexes and sequences checks over the catalog
// facts of the databases a and b name, each read once.
func compareCatalogs(ctx context.Context, aLabel, a, bLabel, b string, order indexOrder) ([]finding, error) {
	fa, err := readCatalog(ctx, a)
	if err != nil {
		return nil, fmt.Errorf("read the catalog of %s: %w", aLabel, err)
	}
	fb, err := readCatalog(ctx, b)
	if err != nil {
		return nil, fmt.Errorf("read the catalog of %s: %w", bLabel, err)
	}
	var findings []finding
	differ := func(check, what string, x, y map[string]string) {
		names := slices.Collect(maps.Keys(x))
		for name := range y {
			if _, ok := x[name]; !ok {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		for _, name := range names {
			vx, okx := x[name]
			vy, oky := y[name]
			if okx != oky || vx != vy {
				findings = append(findings, finding{check, fmt.Sprintf("%s %s: %s in %s, %s in %s", what, name, orAbsent(vx, okx), aLabel, orAbsent(vy, oky), bLabel)})
			}
		}
	}
	differ("extensions", "extension", fa.extensions, fb.extensions)
	differ("sequences", "sequence", fa.sequences, fb.sequences)
	indexesOf, what := func(names []string) string { return strings.Join(names, ", ") }, "the indexes, in the order of their OIDs, of"
	if order == asASet {
		indexesOf, what = func(names []string) string { return strings.Join(slices.Sorted(slices.Values(names)), ", ") }, "the indexes of"
	}
	aIndexes, bIndexes := map[string]string{}, map[string]string{}
	for table, names := range fa.indexes {
		aIndexes[table] = indexesOf(names)
	}
	for table, names := range fb.indexes {
		bIndexes[table] = indexesOf(names)
	}
	differ("indexes", what, aIndexes, bIndexes)
	for _, index := range fa.invalid {
		findings = append(findings, finding{"indexes", fmt.Sprintf("the index %s of %s is not valid or not ready", index, aLabel)})
	}
	for _, index := range fb.invalid {
		findings = append(findings, finding{"indexes", fmt.Sprintf("the index %s of %s is not valid or not ready", index, bLabel)})
	}
	return findings, nil
}

// compareIndexUse finds each index of built, a database the baseline built, that has
// pg_index.indcheckxmin while the same index of other, which the files migrated, has not: the
// planner leaves such an index out of every plan while a transaction that holds a transaction ID
// older than its pg_index row runs in any database of the server, so built would plan otherwise
// than other on a busy server. An index gets it where its build meets a row a HOT update left
// dead, in the build's own transaction or while a running transaction may still see it, as indexes
// of a baseline whose UPDATE statements run before its indexes can.
func compareIndexUse(ctx context.Context, builtLabel, built, otherLabel, other string) ([]finding, error) {
	builtHeld, err := indexesHoldingXmin(ctx, built)
	if err != nil {
		return nil, fmt.Errorf("read which indexes of %s have indcheckxmin: %w", builtLabel, err)
	}
	otherHeld, err := indexesHoldingXmin(ctx, other)
	if err != nil {
		return nil, fmt.Errorf("read which indexes of %s have indcheckxmin: %w", otherLabel, err)
	}
	var findings []finding
	for _, name := range builtHeld {
		if !slices.Contains(otherHeld, name) {
			findings = append(findings, finding{"indexes", fmt.Sprintf("the index %s of %s has indcheckxmin, so a transaction that holds a transaction ID older than its pg_index row keeps it out of plans, and the same index of %s has not", name, builtLabel, otherLabel)})
		}
	}
	return findings, nil
}

// indexesHoldingXmin is the name of each index of the database databaseURL names that has
// pg_index.indcheckxmin, in name order.
func indexesHoldingXmin(ctx context.Context, databaseURL string) ([]string, error) {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, "select indexrelid::regclass::text from pg_index where indcheckxmin order by 1")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func orAbsent(value string, ok bool) string {
	if !ok {
		return "absent"
	}
	return value
}
