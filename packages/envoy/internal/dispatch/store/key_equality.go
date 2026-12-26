package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// KeyEqualityCategory identifies the independent parent-key and last-writer counts.
type KeyEqualityCategory string

const (
	// KeyEqualityParent compares every stored protection column with its canonical parent-derived value.
	KeyEqualityParent KeyEqualityCategory = "parent"
	// KeyEqualityWriter counts writer-decided rows whose stored author names another project.
	KeyEqualityWriter KeyEqualityCategory = "writer"
)

// KeyEqualityCount includes the category's population even when no row differs.
type KeyEqualityCount struct {
	Table      string
	Category   KeyEqualityCategory
	Rows       int64
	Mismatches int64
}

// KeyEqualityPartition records every live public partition in the catalog census. CountedThrough
// names the keyed root whose counts include its rows, or is empty for a nonkeyed partition.
type KeyEqualityPartition struct {
	Table          string
	CountedThrough string
}

// KeyEqualitySnapshot contains both counts for every keyed base table in one database snapshot.
// A successful read is an observation, not authorization to validate constraints or change data.
type KeyEqualitySnapshot struct {
	ObservedAt time.Time
	Snapshot   string
	Counts     []KeyEqualityCount
	Partitions []KeyEqualityPartition
}

// KeyEqualitySQL renders parent rows, parent mismatches, writer rows, writer mismatches and unknown
// rows, in that order, for one canonical keyed root table. It executes no SQL and does not authorize
// validation or data changes.
func KeyEqualitySQL(classes RowSecurityList, table string) (string, error) {
	metadata, err := RowSecurityMetadataFor(classes, table)
	if err != nil {
		return "", fmt.Errorf("%w: public.%s canonical equality metadata: %w", ErrKeysNotHeld, table, err)
	}
	return keyEqualityTableSQL(classes, table, metadata)
}

func keyEqualityTableSQL(classes RowSecurityList, name string, metadata RowSecurityMetadata) (string, error) {
	table, ok := classes[name]
	if !ok {
		return "", keyNotHeld(name, "relation has no row security class")
	}
	switch table.Class {
	case RowSecurityProject, RowSecurityOwned, RowSecurityLink, RowSecurityServer, RowSecurityNone:
	default:
		return "", keyNotHeld(name, "unknown row security class")
	}
	if table.Unkeyed {
		return "", keyNotHeld(name, "key expansion is absent")
	}
	if !table.Keyed() || table.View || table.PartitionOf != "" {
		return "", keyNotHeld(name, "equality counts require a keyed base table, not a view or partition")
	}
	placement := metadata.Placement
	if len(metadata.Columns) == 0 || strings.TrimSpace(metadata.ExpectedKeys) == "" ||
		strings.TrimSpace(metadata.Complete) == "" || strings.TrimSpace(placement.WriterDecides) == "" ||
		strings.TrimSpace(placement.WriterProject) == "" || strings.TrimSpace(placement.WriterProjectKnown) == "" ||
		strings.TrimSpace(placement.RowProject) == "" {
		return "", keyNotHeld(name, "canonical expected keys, completeness or per-row writer source is absent")
	}
	if !slices.Equal(metadata.Columns, RowSecurityColumns(classes, name)) {
		return "", keyNotHeld(name, "canonical protection columns differ from the row security inventory")
	}
	differs := make([]string, 0, len(metadata.Columns)+2)
	differs = append(differs, "source.key_equality_complete is distinct from true", "expected.key_equality_present is distinct from true")
	for _, column := range metadata.Columns {
		if column.Name == "" || strings.TrimSpace(column.Type) == "" {
			return "", keyNotHeld(name, "canonical protection column name or type is absent")
		}
		differs = append(differs, pgx.Identifier{"t", column.Name}.Sanitize()+" is distinct from ("+
			pgx.Identifier{"expected", "key_" + column.Name}.Sanitize()+")::"+column.Type)
	}
	writerDiffers := "source.writer_project_known is true and source.writer_project is not null and source.row_project is distinct from source.writer_project"
	unknown := "source.writer_decides is null or (source.writer_decides is true and source.writer_project_known is distinct from true)"
	// OFFSET 0 prevents PostgreSQL from repeating provenance subqueries for each aggregate filter.
	return fmt.Sprintf(`select
		count(*) filter (where source.writer_decides is false),
		count(*) filter (where source.writer_decides is false and (%s)),
		count(*) filter (where source.writer_decides is true),
		count(*) filter (where source.writer_decides is true and (%s)),
		count(*) filter (where %s)
	from %s t
	cross join lateral (select (%s)::boolean as writer_decides, (%s)::text as writer_project,
		(%s)::boolean as writer_project_known, (%s)::text as row_project,
		(%s)::boolean as key_equality_complete offset 0) source
	left join lateral (select keys.*, true as key_equality_present from (%s) keys) expected on true`,
		strings.Join(differs, " or "), writerDiffers, unknown, pgx.Identifier{"public", name}.Sanitize(),
		placement.WriterDecides, placement.WriterProject, placement.WriterProjectKnown, placement.RowProject,
		metadata.Complete, metadata.ExpectedKeys), nil
}

func keyEqualityPlanSQL(classes RowSecurityList, render func(RowSecurityList, string) (string, error)) (map[string]string, error) {
	tables, err := keyEqualityTables(classes)
	if err != nil {
		return nil, err
	}
	statements := make(map[string]string, len(tables))
	for _, name := range tables {
		statement, err := render(classes, name)
		if err != nil {
			return nil, err
		}
		statements[name] = statement
	}
	return statements, nil
}

func keyEqualityTables(classes RowSecurityList) ([]string, error) {
	if len(classes) == 0 {
		return nil, fmt.Errorf("%w: no row security inventory", ErrKeysNotHeld)
	}
	var tables []string
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		table := classes[name]
		switch table.Class {
		case RowSecurityProject, RowSecurityOwned, RowSecurityLink, RowSecurityServer, RowSecurityNone:
		default:
			return nil, keyNotHeld(name, "unknown row security class")
		}
		if table.Unkeyed {
			return nil, keyNotHeld(name, "key expansion is absent")
		}
		if !table.Keyed() || table.View {
			continue
		}
		if table.PartitionOf == "" {
			tables = append(tables, name)
			continue
		}
		root := table.PartitionOf
		for depth := 0; ; depth++ {
			parent, ok := classes[root]
			if !ok || depth >= len(classes) || parent.View || parent.Unkeyed || parent.Class != table.Class ||
				!slices.Equal(RowSecurityColumns(classes, name), RowSecurityColumns(classes, root)) {
				return nil, keyNotHeld(name, "partition has no compatible keyed root table")
			}
			if parent.PartitionOf == "" {
				break
			}
			root = parent.PartitionOf
		}
	}
	if len(tables) == 0 {
		return nil, fmt.Errorf("%w: no keyed base tables to count", ErrKeysNotHeld)
	}
	return tables, nil
}

// ReadKeyEquality observes every canonical keyed root table in the caller's owner transaction.
// The transaction must be read-only and repeatable-read or serializable; unknown metadata refuses
// the entire observation. The returned counts do not authorize validation or data changes.
func ReadKeyEquality(ctx context.Context, q Queryer) (KeyEqualitySnapshot, error) {
	return readKeyEquality(ctx, q, RowSecurityClasses, KeyEqualitySQL)
}

func readKeyEquality(ctx context.Context, q Queryer, classes RowSecurityList, render func(RowSecurityList, string) (string, error)) (KeyEqualitySnapshot, error) {
	if _, ok := q.(pgx.Tx); !ok {
		return KeyEqualitySnapshot{}, fmt.Errorf("%w: equality counts require one owner transaction", ErrKeysNotHeld)
	}
	var observed KeyEqualitySnapshot
	var readOnly bool
	var isolation string
	if err := q.QueryRow(ctx, `select current_setting('transaction_read_only') = 'on',
		current_setting('transaction_isolation'), statement_timestamp(), pg_catalog.pg_current_snapshot()::text`).Scan(
		&readOnly, &isolation, &observed.ObservedAt, &observed.Snapshot); err != nil {
		return KeyEqualitySnapshot{}, fmt.Errorf("read equality snapshot: %w", err)
	}
	if !readOnly || isolation != "repeatable read" && isolation != "serializable" {
		return KeyEqualitySnapshot{}, fmt.Errorf("%w: equality counts require a read-only repeatable-read or serializable transaction", ErrKeysNotHeld)
	}
	statements, err := keyEqualityPlanSQL(classes, render)
	if err != nil {
		return KeyEqualitySnapshot{}, err
	}
	catalog, err := readKeyCatalog(ctx, q)
	if err != nil {
		return KeyEqualitySnapshot{}, err
	}
	if err := checkKeyCensus(classes, catalog); err != nil {
		return KeyEqualitySnapshot{}, err
	}
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		if name == "events_reader" && classes[name].Class == "" {
			continue
		}
		table, classKey, ok := effectiveRowSecurityTable(classes, catalog, name)
		if !ok {
			return KeyEqualitySnapshot{}, keyNotHeld(name, "relation has no row security class")
		}
		if table.Keyed() && !table.View {
			if err := checkKeyColumns(classes, classKey, name, catalog[name]); err != nil {
				return KeyEqualitySnapshot{}, err
			}
		}
	}
	var notOwner string
	if err := q.QueryRow(ctx, `select coalesce((
		select c.relname::text from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p', 'v')
			and not exists (select from pg_catalog.pg_depend d
				where d.classid = 'pg_catalog.pg_class'::pg_catalog.regclass and d.objid = c.oid
					and d.refclassid = 'pg_catalog.pg_extension'::pg_catalog.regclass and d.deptype = 'e')
			and (c.relowner <> (select oid from pg_catalog.pg_roles where rolname = current_user)
				or pg_catalog.row_security_active(c.oid))
		order by c.relname collate "C" limit 1), '')`).Scan(&notOwner); err != nil {
		return KeyEqualitySnapshot{}, fmt.Errorf("read equality table ownership: %w", err)
	}
	if notOwner != "" {
		return KeyEqualitySnapshot{}, keyNotHeld(notOwner, "equality reader must own the relation and bypass its row policies")
	}
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		if catalog[name].partitionOf == "" {
			continue
		}
		root := name
		for depth := 0; catalog[root].partitionOf != ""; depth++ {
			parent := catalog[root].partitionOf
			if depth >= len(catalog) || catalog[parent] == nil {
				return KeyEqualitySnapshot{}, keyNotHeld(name, "partition has no catalog root table")
			}
			root = parent
		}
		partition := KeyEqualityPartition{Table: name}
		if _, counted := statements[root]; counted {
			partition.CountedThrough = root
		}
		observed.Partitions = append(observed.Partitions, partition)
	}
	observed.Counts = make([]KeyEqualityCount, 0, len(statements)*2)
	for _, name := range slices.Sorted(maps.Keys(statements)) {
		parent := KeyEqualityCount{Table: name, Category: KeyEqualityParent}
		writer := KeyEqualityCount{Table: name, Category: KeyEqualityWriter}
		var unknown int64
		if err := q.QueryRow(ctx, statements[name]).Scan(&parent.Rows, &parent.Mismatches, &writer.Rows, &writer.Mismatches, &unknown); err != nil {
			return KeyEqualitySnapshot{}, fmt.Errorf("count public.%s key equality: %w", name, err)
		}
		if unknown != 0 {
			return KeyEqualitySnapshot{}, keyNotHeld(name, fmt.Sprintf("canonical writer source did not classify %d rows", unknown))
		}
		observed.Counts = append(observed.Counts, parent, writer)
	}
	return observed, nil
}
