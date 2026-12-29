package store

import (
	"context"
	"fmt"
	"testing"
)

// The deployment snapshot is captured when its migration applies, so it commutes with no
// migration that changes the schema graph. A schema change merged later below it runs after it
// on a deployed database and before it on a fresh one; the apply-order check must refuse that
// pair by the snapshot row, since a database never relabels the snapshot it captured.
func TestTheApplyOrderCheckFindsALateSchemaChangeAcrossTheDeploymentSnapshot(t *testing.T) {
	t.Parallel()
	const baseline = "20261229070415_render_schema_identity.up.sql"
	const earlier = "20261229070414_later_callout_default.up.sql"
	body, err := migrationFiles.ReadFile("migrations/" + baseline)
	if err != nil {
		t.Fatal(err)
	}
	base := map[string]string{
		"20261229070413_schema_inputs.up.sql": `
			create table graph_nodes (kind text, id text, state text, attributes jsonb);
			create table graph_tuples (
				seq bigint generated always as identity, from_kind text, from_id text,
				kind text, to_kind text, to_id text, asserted boolean, source_event bigint
			);
			create table artifact_version_forms (version_id integer primary key, schema_version integer);
			do $$ begin
				if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
					create role dispatch_reader nologin;
				end if;
			end $$;`,
		baseline: string(body),
	}
	seed := seedStatements(`
		insert into graph_nodes values
			('supertag', 'callout', 'live', '{"block_type":true,"version":25}'),
			('attribute', 'callout/kind', 'live', '{"name":"kind","default":"note"}');
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, asserted, source_event)
			values ('attribute', 'callout/kind', 'attribute_of', 'supertag', 'callout', true, 0);
		insert into artifact_version_forms values (1, 25);`)
	seen := map[string]int{}
	result := compareApplyOrders(t, t.Context(), craftedSet(base), craftedSet(base, map[string]string{
		earlier: `update graph_nodes set attributes = attributes || '{"default":"warning"}'
			where kind = 'attribute' and id = 'callout/kind';`,
	}), seed, func(ctx context.Context, order string, database *Store) error {
		var captured, current string
		var baselines, forms int
		if err := database.Pool.QueryRow(ctx, `select
			(select snapshot::jsonb -> 'attributes' -> 0 -> 'attributes' ->> 'default' from block_schema_baseline where singleton),
			(select attributes ->> 'default' from graph_nodes where kind = 'attribute' and id = 'callout/kind'),
			(select count(*) from block_schema_baseline), (select count(*) from artifact_version_forms)`).Scan(
			&captured, &current, &baselines, &forms); err != nil {
			return err
		}
		want := "warning"
		if order == "deployed" {
			want = "note"
		}
		if captured != want || current != "warning" || baselines != 1 || forms != 1 {
			return fmt.Errorf("%s: captured default %q, current default %q, %d baselines and %d version forms; want %q, warning, 1 and 1",
				order, captured, current, baselines, forms, want)
		}
		seen[order]++
		t.Logf("%s: captured default %q; current default %q; %d baseline row and %d version form", order, captured, current, baselines, forms)
		return nil
	})
	requirePairs(t, result, [2]string{earlier, baseline})
	requireDifferenceNames(t, result, earlier, baseline, "block_schema_baseline")
	if seen["deployed"] != 2 || seen["fresh"] != 1 {
		t.Fatalf("the comparison inspected orders %v, want both deployed clones and the fresh database", seen)
	}
}
