package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	// SharedCataloguePolicyName admits a limited member's reads of the shared catalogue's own rows, and no write of them.
	SharedCataloguePolicyName = "dispatch_shared_catalogue"
	// SharedCatalogueTargetPolicyName admits a relation that ends at an entry or a source of the shared catalogue, under
	// every condition of the relation but the one that this target puts on it.
	SharedCatalogueTargetPolicyName = "dispatch_shared_catalogue_target"
)

// sharedCatalogueRelations are the tables whose rows are relations that can end at an entry or a source.
var sharedCatalogueRelations = []string{"ask_block_refs", "block_refs", "comment_block_refs", "graph_tuples", "message_block_refs", "refs"}

// A full member reads every catalogue row by the ordinary rule, so the first test keeps a full member's reads from the
// catalogue's functions. A caller with no person is no member.
const sharedCatalogueReader = "not (select public.dispatch_viewer_open()) and (select public.dispatch_viewer_person()) is not null"

var sharedCatalogueViewer = RowSecurityViewer{
	Projects: "(select public.dispatch_viewer_projects())",
	Open:     "(select public.dispatch_viewer_open())",
	Parties:  "(select public.dispatch_viewer_parties())",
}

// The catalogue is read in an uncorrelated subselect, so a statement reads it once and not for each row.
func sharedCatalogueNames(kind, id string) string {
	return kind + " in ('lens_kind', 'constraint') and (" + kind + " || '/' || " + id + ") = any((select public.dispatch_shared_catalogue())::text[])"
}

// sharedCataloguePolicies are the policies that the shared catalogue adds to name. Its migrations follow the repository
// items', so a registry of an earlier stage has none.
func sharedCataloguePolicies(classes RowSecurityList, name string) ([]RowSecurityPolicy, error) {
	if !classes["pull_request_items"].TargetOnly {
		return nil, nil
	}
	var policies []RowSecurityPolicy
	own := func(rows string) {
		policies = append(policies, RowSecurityPolicy{
			Name: SharedCataloguePolicyName, Command: "SELECT", Permissive: true, Roles: []string{RequestRole},
			Using: sharedCatalogueReader + " and " + rows,
		})
	}
	switch name {
	case "graph_nodes":
		own(sharedCatalogueNames(`"kind"`, `"id"`))
	case "graph_tuples":
		own(`"from_kind" in ('lens_kind', 'constraint') and "seq" = any((select public.dispatch_shared_catalogue_tuples())::bigint[])`)
	}
	if slices.Contains(sharedCatalogueRelations, name) {
		predicate, err := sharedCatalogueTargetPredicate(classes, name)
		if err != nil {
			return nil, err
		}
		policies = append(policies, RowSecurityPolicy{
			Name: SharedCatalogueTargetPolicyName, Command: "ALL", Permissive: true, Roles: []string{RequestRole},
			Using: predicate, WithCheck: predicate,
		})
	}
	return policies, nil
}

// sharedCatalogueTargetPredicate is name's ordinary rule with the protection that its copies put on a row in place of the
// protection that its copies and its target put on it together. The two differ by the target alone, which is the
// catalogue's.
func sharedCatalogueTargetPredicate(classes RowSecurityList, name string) (string, error) {
	table := classes[name]
	home := table
	home.Class, home.Targets, home.EachTarget, home.EveryProjectWhen = RowSecurityOwned, nil, false, ""
	alone := maps.Clone(classes)
	alone[name] = home
	owned, err := RowSecurityPredicate(alone, name, "", sharedCatalogueViewer)
	if err != nil {
		return "", err
	}
	column := func(name string) string {
		switch name {
		case "target_owner_required":
			name = "copied_owner_required"
		case "target_parties":
			name = "copied_parties"
		}
		return pgx.Identifier{name}.Sanitize()
	}
	copies := rowSecurityTargetPredicate(column(table.TargetColumn()), table.EachTarget, column, sharedCatalogueViewer)
	return sharedCatalogueReader + " and " + sharedCatalogueNames(`"to_kind"`, `"to_id"`) + " and " + owned + " and " + copies, nil
}

// A row that lacks a stored key fails these terms, since nothing says whose it is.
const (
	sharedCatalogueNodeTerms = `n.state <> 'gone' and n.owner = 'deployment' and n.subject_project is null
      and n.project_key is null and n.parties is null and n.visibility <> 'author' and n.reader_person is null
      and n.target_project_keys = '{}' and not n.target_owner_required
      and n.copied_project_keys = '{}' and not n.copied_owner_required and n.copied_reader_people = '{}'`
	sharedCatalogueTupleTerms = `newest.asserted and newest.owner = 'deployment' and newest.project_key is null
    and newest.reader_person is null and newest.target_project_keys = '{}'
    and newest.copied_project_keys = '{}' and not newest.copied_owner_required and newest.copied_reader_people = '{}'`
)

// Each relation and each value is read at its newest record of all, which its reader may not see, so a retraction hidden
// from a reader never leaves an older assertion standing for them.
const sharedCatalogueFunctionsSQL = `create function public.dispatch_shared_catalogue() returns text[]
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  with entries as materialized (
    select n.id from public.graph_nodes n
    where n.kind = 'lens_kind' and ` + sharedCatalogueNodeTerms + `
  ), sources as (
    select distinct n.id from entries
    cross join lateral (
      select distinct on (t.to_id) t.to_id, t.asserted
      from public.graph_tuples t
      where t.from_kind = 'lens_kind' and t.from_id = entries.id and t.kind = 'constrained_by'
        and t.to_kind = 'constraint' and t.to_kind <> 'value'
      order by t.to_id, t.seq desc
    ) named
    join public.graph_nodes n on n.kind = 'constraint' and n.id = named.to_id
    where named.asserted and ` + sharedCatalogueNodeTerms + `
  )
  select array(select 'lens_kind/' || id from entries union all select 'constraint/' || id from sources)
$$;
revoke all on function public.dispatch_shared_catalogue() from public;
grant execute on function public.dispatch_shared_catalogue() to dispatch_app;

create function public.dispatch_shared_catalogue_tuples() returns bigint[]
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  with shared as materialized (
    select named.address, split_part(named.address, '/', 1) as kind, split_part(named.address, '/', 2) as id
    from unnest(public.dispatch_shared_catalogue()) as named(address)
  ), newest as (
    select word.* from shared
    cross join lateral (
      select distinct on (t.kind) t.*
      from public.graph_tuples t
      where t.from_kind = shared.kind and t.from_id = shared.id and t.to_kind = 'value'
      order by t.kind, t.seq desc
    ) word
    union all
    select named.* from shared
    cross join lateral (
      select distinct on (t.to_id) t.*
      from public.graph_tuples t
      where t.from_kind = shared.kind and t.from_id = shared.id and t.kind = 'constrained_by'
        and t.to_kind = 'constraint' and t.to_kind <> 'value'
      order by t.to_id, t.seq desc
    ) named
    where shared.kind = 'lens_kind' and exists (select from shared source where source.address = 'constraint/' || named.to_id)
  )
  select array(select newest.seq from newest where ` + sharedCatalogueTupleTerms + `)
$$;
revoke all on function public.dispatch_shared_catalogue_tuples() from public;
grant execute on function public.dispatch_shared_catalogue_tuples() to dispatch_app;
`

// SharedCatalogueMigration is one rendered migration of the shared catalogue and its reverse.
type SharedCatalogueMigration struct {
	Name     string
	Up, Down string
}

// SharedCatalogueMigrations renders the catalogue's functions and then each table's policies, in migration order. A
// policy takes an exclusive lock on its table, so each table that long reads hold has a migration of its own. The
// migration that restates graph_edges follows them and is not rendered.
func SharedCatalogueMigrations() ([]SharedCatalogueMigration, error) {
	migrations := []SharedCatalogueMigration{{
		Name: "20261227055630_shared_catalogue",
		Up: "-- The lens catalogue's current entries and sources, and their current words and relations, that limited members may read.\n" +
			"set local lock_timeout = '500ms';\n" + sharedCatalogueFunctionsSQL,
		Down: "drop function public.dispatch_shared_catalogue_tuples();\ndrop function public.dispatch_shared_catalogue();\n",
	}}
	tables := append(slices.Clone(sharedCatalogueRelations), "graph_nodes")
	slices.Sort(tables)
	for index, table := range tables {
		policies, err := sharedCataloguePolicies(RowSecurityClasses, table)
		if err != nil {
			return nil, err
		}
		relation := pgx.Identifier{"public", table}.Sanitize()
		var up, down strings.Builder
		fmt.Fprintf(&up, "-- Limited members reach the shared catalogue through %s; this locks no other existing table.\nset local lock_timeout = '500ms';\nlock table only %s in access exclusive mode nowait;\n", table, relation)
		for _, policy := range policies {
			fmt.Fprintf(&up, "create policy %s on %s for %s to %s using (%s)", policy.Name, relation, policy.Command, strings.Join(policy.Roles, ", "), policy.Using)
			if policy.WithCheck != "" {
				fmt.Fprintf(&up, " with check (%s)", policy.WithCheck)
			}
			up.WriteString(";\n")
			fmt.Fprintf(&down, "drop policy %s on %s;\n", policy.Name, relation)
		}
		migrations = append(migrations, SharedCatalogueMigration{
			Name: fmt.Sprintf("202612270556%02d_shared_catalogue_%s", index+31, table), Up: up.String(), Down: down.String(),
		})
	}
	return migrations, nil
}
