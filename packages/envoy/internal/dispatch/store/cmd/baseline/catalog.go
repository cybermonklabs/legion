package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type catalogFacts struct {
	extensions    map[string]string
	invalid       []string
	sequences     map[string]string
	settings      map[string]string
	versionRights map[string]map[string]string
	indexes       map[string][]string
}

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
	facts := catalogFacts{extensions: map[string]string{}, sequences: map[string]string{}, settings: map[string]string{}, versionRights: map[string]map[string]string{}, indexes: map[string][]string{}}
	pairs := func(query string, into map[string]string, args ...any) error {
		rows, err := conn.Query(ctx, query, args...)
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
	if err := pairs(`select case when s.setrole = 0 then 'every role' else pg_get_userbyid(s.setrole)::text end, s.setconfig::text
		from pg_db_role_setting s join pg_database d on d.oid = s.setdatabase where d.datname = current_database()`, facts.settings); err != nil {
		return catalogFacts{}, fmt.Errorf("read the settings of the database's roles: %w", err)
	}
	for _, table := range runnerTables {
		var stands bool
		if err := conn.QueryRow(ctx, "select to_regclass('public.' || $1::text) is not null", table).Scan(&stands); err != nil {
			return catalogFacts{}, fmt.Errorf("read whether %s stands: %w", table, err)
		}
		if !stands {
			continue
		}
		rights := map[string]string{}
		if err := pairs(`select $1::text || o.part || ' of ' || case when x.grantee = 0 then 'PUBLIC' else pg_get_userbyid(x.grantee)::text end,
				string_agg(x.privilege_type || case when x.is_grantable then ' WITH GRANT OPTION' else '' end, ', ' order by x.privilege_type, x.is_grantable)
			from (
				select '' as part, coalesce(c.relacl, acldefault('r', c.relowner)) as acl from pg_class c where c.oid = to_regclass('public.' || $1::text)
				union all
				select '(' || quote_ident(a.attname) || ')', a.attacl from pg_attribute a
					where a.attrelid = to_regclass('public.' || $1::text) and a.attnum > 0 and not a.attisdropped
			) o cross join lateral aclexplode(o.acl) x
			where o.part = '' or x.privilege_type <> 'SELECT' or x.is_grantable or pg_get_userbyid(x.grantee) <> 'dispatch_reader'
			group by o.part, x.grantee`, rights, table); err != nil {
			return catalogFacts{}, fmt.Errorf("read the rights on %s: %w", table, err)
		}
		facts.versionRights[table] = rights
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
		where `+userSchema("n.nspname")+` and not (n.nspname = 'public' and c.relname = any($1))
		order by i.indrelid, i.indexrelid`, runnerTables)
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
		where c.relkind = 'S' and `+userSchema("n.nspname"), sequences); err != nil {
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

// compareCatalogs compares what two databases hold beside their dumps: the extensions, the
// sequences, the roles' settings in the database, the rights on schema_migrations and
// index_build_declarations, and the indexes. The proof does not compare a row policy, a
// constraint, an index or a trigger that a file which the baseline does not name puts on one of
// those two tables, so it can miss one that such a file makes in only one of the databases. On
// those two tables it leaves out which columns dispatch_reader may read, since the runner of each
// build that knows the role gives those itself. It also leaves out each right on a system column of
// those two tables, such as ctid.
func compareCatalogs(ctx context.Context, log io.Writer, aLabel, a, bLabel, b string, order indexOrder) ([]finding, error) {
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
	differ("settings", "the settings in the database of", fa.settings, fb.settings)
	for _, table := range runnerTables {
		x, y := fa.versionRights[table], fb.versionRights[table]
		if x == nil {
			_, _ = fmt.Fprintf(log, "version rights: %s has no %s, so its rights are not compared\n", aLabel, table)
		}
		if y == nil {
			_, _ = fmt.Fprintf(log, "version rights: %s has no %s, so its rights are not compared\n", bLabel, table)
		}
		if x != nil && y != nil {
			differ("version rights", "the rights on", x, y)
		}
	}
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
