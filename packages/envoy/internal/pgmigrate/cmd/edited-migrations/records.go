package main

import (
	"context"
	"fmt"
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
func (r *scratchRun) checkRecords(ctx context.Context, head *tables.Set, admitted map[ownerObject]bool) ([]error, error) {
	conn, err := pgx.Connect(ctx, r.url)
	if err != nil {
		return nil, fmt.Errorf("connect to the scratch database: %w", err)
	}
	defer conn.Close(context.Background())
	live := map[ownerKind][]string{}
	tablesRead, err := catalogstore.ReadTables(ctx, conn)
	if err != nil {
		return nil, err
	}
	for _, table := range tablesRead {
		live[ownerTable] = append(live[ownerTable], table.Name)
	}
	views, err := catalogstore.ReadViews(ctx, conn)
	if err != nil {
		return nil, err
	}
	for _, view := range views {
		live[ownerView] = append(live[ownerView], view.Name)
	}
	sequences, err := catalogstore.ReadSequences(ctx, conn)
	if err != nil {
		return nil, err
	}
	for _, sequence := range sequences {
		if !sequence.TableOwned {
			live[ownerSequence] = append(live[ownerSequence], sequence.Name)
		}
	}
	types, err := catalogstore.ReadTypes(ctx, conn)
	if err != nil {
		return nil, err
	}
	for _, typ := range types {
		live[ownerType] = append(live[ownerType], typ.Name)
	}
	functions, err := catalogstore.ReadFunctions(ctx, conn)
	if err != nil {
		return nil, err
	}
	for _, fn := range functions {
		if fn.HasSQLBody() {
			live[ownerFunction] = append(live[ownerFunction], fn.Name)
		}
	}
	objects, err := readMarkable(ctx, conn, nil)
	if err != nil {
		return nil, err
	}
	marks := map[ownerObject][]string{}
	for _, o := range objects {
		if o.schema == "public" {
			key := ownerObject{o.registry(), o.name}
			marks[key] = append(marks[key], r.owner(o.owner))
		}
	}
	shared := sharedNames(objects)
	var refusals []error
	for _, list := range [...]struct {
		kind           ownerKind
		missing, extra string
	}{
		{ownerTable, "tables without records", "records without tables"},
		{ownerView, "views without owner files", "owner entries without catalog views"},
		{ownerSequence, "sequences without owner files", "owner entries without catalog sequences"},
		{ownerType, "types and domains without owner files", "owner entries without catalog types and domains"},
		{ownerFunction, "functions without owner files", "owner entries without SQL functions"},
	} {
		seen := map[string]bool{}
		var missing, extra, misowned, sharedEntryNames []string
		for _, name := range live[list.kind] {
			if seen[name] {
				continue
			}
			seen[name] = true
			key := ownerObject{list.kind, name}
			owner, recorded := list.kind.lookup(head, name)
			switch {
			case !recorded && !admitted[key]:
				missing = append(missing, name)
			case recorded:
				for _, mark := range marks[key] {
					if mark != owner {
						misowned = append(misowned, fmt.Sprintf("%s %q is marked %q, and its entry names %q", list.kind, name, markName(mark), owner))
						break
					}
				}
			}
		}
		for name := range list.kind.entries(head) {
			if !seen[name] {
				extra = append(extra, name)
			}
			if _, ok := shared[ownerObject{list.kind, name}]; ok {
				sharedEntryNames = append(sharedEntryNames, name)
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
		slices.Sort(sharedEntryNames)
		for _, name := range sharedEntryNames {
			refusals = append(refusals, sharedNameRefusal(list.kind, name, shared[ownerObject{list.kind, name}]))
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
func sharedNameRefusal(kind ownerKind, name string, named []markableObject) error {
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
