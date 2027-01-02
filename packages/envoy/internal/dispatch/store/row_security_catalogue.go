//go:build testhooks

package store

import "github.com/jackc/pgx/v5"

const (
	// SharedCataloguePolicyName is the policy by which a limited member reads the shared catalogue, and writes nothing of it.
	SharedCataloguePolicyName = "dispatch_shared_catalogue"
	// SharedCatalogueTargetPolicyName is the policy by which a limited member reads and writes a relation that ends at an
	// entry or a source of the shared catalogue, under each condition of the relation but the one that this target puts on it.
	SharedCatalogueTargetPolicyName = "dispatch_shared_catalogue_target"

	limitedViewer = "not (select public.dispatch_viewer_open()) and (select public.dispatch_viewer_person()) is not null"
)

func sharedCatalogueHolds(kind, id string) string {
	return kind + " in ('lens_kind', 'constraint') and (" + kind + " || '/' || " + id + ") = any((select public.dispatch_shared_catalogue())::text[])"
}

func sharedCataloguePolicies(classes RowSecurityList, name string) []RowSecurityPolicy {
	own := func(rows string) RowSecurityPolicy {
		return RowSecurityPolicy{Name: SharedCataloguePolicyName, Command: "SELECT", Permissive: true,
			Roles: []string{RequestRole}, Using: limitedViewer + " and " + rows}
	}
	switch name {
	case "graph_nodes":
		return []RowSecurityPolicy{own(sharedCatalogueHolds(`"kind"`, `"id"`))}
	case "graph_tuples":
		return []RowSecurityPolicy{
			own(`"from_kind" in ('lens_kind', 'constraint') and "seq" = any((select public.dispatch_shared_catalogue_tuples())::bigint[])`),
			classes.sharedCatalogueTargetPolicy(name),
		}
	case "message_block_refs":
		return []RowSecurityPolicy{classes.sharedCatalogueTargetPolicy(name)}
	}
	return nil
}

func (l RowSecurityList) sharedCatalogueTargetPolicy(name string) RowSecurityPolicy {
	stored := func(column string) string { return pgx.Identifier{column}.Sanitize() }
	ofCopies := func(column string) string {
		switch column {
		case "target_owner_required":
			column = "copied_owner_required"
		case "target_parties":
			column = "copied_parties"
		}
		return stored(column)
	}
	rule := limitedViewer + " and " + sharedCatalogueHolds(`"to_kind"`, `"to_id"`) +
		" and (" + l.homePredicate(name, stored, requestRowViewer) + ") and " + rowSecurityTargetPredicate(l[name], ofCopies, requestRowViewer)
	return RowSecurityPolicy{Name: SharedCatalogueTargetPolicyName, Command: "ALL", Permissive: true,
		Roles: []string{RequestRole}, Using: rule, WithCheck: rule}
}

// A row that lacks a stored key fails these terms, since nothing says whose it is.
const (
	sharedCatalogueNodeTerms = `n.state <> 'gone' and n.owner = 'deployment' and n.subject_project is null
      and n.project_key is null and n.parties is null and n.visibility <> 'author'
      and n.target_project_keys = '{}' and not n.target_owner_required
      and n.copied_project_keys = '{}' and not n.copied_owner_required`
	sharedCatalogueTupleTerms = `newest.asserted and newest.owner = 'deployment' and newest.project_key is null
    and newest.target_project_keys = '{}'
    and newest.copied_project_keys = '{}' and not newest.copied_owner_required`
)

// Each relation and each value is read at its newest record of all, which its reader may not see, so a retraction hidden
// from a reader never leaves an older assertion standing for them.
const sharedCatalogueSQL = `-- The kinds of lens, their sources, and the newest words and relations of both, which a limited member reads too.
set local lock_timeout = '500ms';
create function public.dispatch_shared_catalogue() returns text[]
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
    from unnest((select public.dispatch_shared_catalogue())) as named(address)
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

const sharedCatalogueDownSQL = "drop function public.dispatch_shared_catalogue_tuples();\ndrop function public.dispatch_shared_catalogue();\n"
