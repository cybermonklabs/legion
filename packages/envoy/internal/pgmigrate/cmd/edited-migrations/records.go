package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
)

// checkRecords checks the head's records and owner files against the database the added files left,
// in both directions: each table of public (relkind r or p) has a head record; each view,
// materialized view, sequence no column owns, type, domain and SQL or PL/pgSQL function of public has
// a head owner-file entry; each record and entry names an object of the database; each such
// object's mark is its record's or entry's owner; and no record or entry names objects of more than
// one schema (sharedNames), since it names an object by its kind and name alone. An object that an
// admitted file created (its kind and name in admitted) needs no record: the pull request that adds
// the file was opened before the rule, and TestEveryTableHasOneRecord holds its tables.
func (r *scratchRun) checkRecords(ctx context.Context, head *tables.Set, admitted map[[2]string]bool) ([]error, error) {
	conn, err := pgx.Connect(ctx, r.url)
	if err != nil {
		return nil, fmt.Errorf("connect to the scratch database: %w", err)
	}
	defer conn.Close(context.Background())
	live := map[string][]string{}
	tablesRead, err := catalogstore.ReadTables(ctx, conn)
	if err != nil {
		return nil, err
	}
	for _, table := range tablesRead {
		live["table"] = append(live["table"], table.Name)
	}
	views, err := catalogstore.ReadViews(ctx, conn)
	if err != nil {
		return nil, err
	}
	for _, view := range views {
		live["view"] = append(live["view"], view.Name)
	}
	sequences, err := catalogstore.ReadSequences(ctx, conn)
	if err != nil {
		return nil, err
	}
	for _, sequence := range sequences {
		if !sequence.TableOwned {
			live["sequence"] = append(live["sequence"], sequence.Name)
		}
	}
	types, err := catalogstore.ReadTypes(ctx, conn)
	if err != nil {
		return nil, err
	}
	for _, typ := range types {
		live["type"] = append(live["type"], typ.Name)
	}
	functions, err := catalogstore.ReadFunctions(ctx, conn)
	if err != nil {
		return nil, err
	}
	for _, fn := range functions {
		if fn.HasSQLBody() {
			live["function"] = append(live["function"], fn.Name)
		}
	}
	marks, err := r.publicMarks(ctx, conn)
	if err != nil {
		return nil, err
	}
	objects, err := readMarkable(ctx, conn, nil)
	if err != nil {
		return nil, err
	}
	shared := sharedNames(objects)
	var refusals []error
	for _, list := range [...]struct{ kind, missing, extra string }{
		{"table", "tables without records", "records without tables"},
		{"view", "views without owner files", "owner entries without catalog views"},
		{"sequence", "sequences without owner files", "owner entries without catalog sequences"},
		{"type", "types and domains without owner files", "owner entries without catalog types and domains"},
		{"function", "functions without owner files", "owner entries without SQL functions"},
	} {
		entries := headEntries(head, list.kind)
		seen := map[string]bool{}
		var missing, extra, misowned []string
		for _, name := range live[list.kind] {
			if seen[name] {
				continue
			}
			seen[name] = true
			owner, recorded := entries[name]
			switch {
			case !recorded && !admitted[[2]string{list.kind, name}]:
				missing = append(missing, name)
			case recorded:
				for _, mark := range marks[[2]string{list.kind, name}] {
					if mark != owner {
						misowned = append(misowned, fmt.Sprintf("%s %q is marked %q, and its entry names %q", list.kind, name, markName(mark), owner))
						break
					}
				}
			}
		}
		for name := range entries {
			if !seen[name] {
				extra = append(extra, name)
			}
		}
		for _, names := range [...]struct {
			label string
			names []string
		}{{list.missing, missing}, {list.extra, extra}} {
			if len(names.names) > 0 {
				slices.Sort(names.names)
				refusals = append(refusals, fmt.Errorf("%s: %s", names.label, strings.Join(names.names, ", ")))
			}
		}
		slices.Sort(misowned)
		for _, problem := range misowned {
			refusals = append(refusals, fmt.Errorf("%s", problem))
		}
		for _, name := range slices.Sorted(maps.Keys(entries)) {
			if named, ok := shared[[2]string{list.kind, name}]; ok {
				refusals = append(refusals, sharedNameRefusal(list.kind, name, named))
			}
		}
	}
	return refusals, nil
}

func markName(owner string) string {
	if owner == "" {
		return "with no owner's role"
	}
	return owner
}

// sharedNameRefusal names the objects of more than one schema that hold the name an entry of kind
// names: the one of public has the entry's owner, and each other none.
func sharedNameRefusal(kind, name string, named []markableObject) error {
	var objects []string
	public := false
	for _, o := range named {
		objects = append(objects, o.qualified)
		public = public || o.schema == "public"
	}
	slices.Sort(objects)
	if public {
		return fmt.Errorf("%s %q names objects of more than one schema, %s: its entry gives its owner to the one in public, and each other has none", kind, name, strings.Join(objects, ", "))
	}
	return fmt.Errorf("%s %q names objects of more than one schema, %s: none is in public, so none has its entry's owner", kind, name, strings.Join(objects, ", "))
}

// headEntries are the owners that head's records or owner files of kind name, by name.
func headEntries(head *tables.Set, kind string) map[string]string {
	switch kind {
	case "table":
		entries := make(map[string]string, len(head.Records))
		for name, record := range head.Records {
			entries[name] = record.Owner
		}
		return entries
	case "view":
		return maps.Clone(head.ViewOwners)
	case "sequence":
		return maps.Clone(head.SequenceOwners)
	case "type":
		return maps.Clone(head.TypeOwners)
	}
	return maps.Clone(head.FunctionOwners)
}

// publicMarks reads the owner of each object of public that the records and owner files name, by
// kind and name: each overload of a function's name has an owner of its own.
func (r *scratchRun) publicMarks(ctx context.Context, conn *pgx.Conn) (map[[2]string][]string, error) {
	rows, err := conn.Query(ctx, `
		select case when c.relkind in ('r', 'p') then 'table' when c.relkind in ('v', 'm') then 'view' else 'sequence' end, c.relname::text, c.relowner
		from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p', 'v', 'm', 'S')
		union all
		select 'function', p.proname::text, p.proowner
		from pg_catalog.pg_proc p join pg_catalog.pg_namespace n on n.oid = p.pronamespace
		where n.nspname = 'public'
		union all
		select 'type', t.typname::text, t.typowner
		from pg_catalog.pg_type t join pg_catalog.pg_namespace n on n.oid = t.typnamespace
		where n.nspname = 'public'`)
	if err != nil {
		return nil, fmt.Errorf("read the marks: %w", err)
	}
	marks := map[[2]string][]string{}
	var kind, name string
	var owner uint32
	_, err = pgx.ForEachRow(rows, []any{&kind, &name, &owner}, func() error {
		key := [2]string{kind, name}
		marks[key] = append(marks[key], r.owner(owner))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the marks: %w", err)
	}
	return marks, nil
}
