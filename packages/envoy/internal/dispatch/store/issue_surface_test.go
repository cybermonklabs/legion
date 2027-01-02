//go:build testhooks

package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func init() {
	registerRowSecurityKeyCases("issues", issueRowSecurityKeyCases)
}

func issueRowSecurityKeyCases(t *testing.T, _ *Store) []rowSecurityKeyCase {
	t.Helper()
	return []rowSecurityKeyCase{{
		Name:              "self-stated-project",
		Tables:            []string{"issues"},
		Seed:              seedIssuePolicy,
		MoveNotApplicable: "issues.project_key is the original NOT NULL project identity, not a key inherited from parent_key or a writing credential. The production issue patch updates neither project_key nor the issue key, so no source parent can move this identity.",
		WriteOld: func(t *testing.T, database *Store) {
			t.Helper()
			tag, err := database.Pool.Exec(context.Background(), `update issues set title = title || ' updated' where key in ('PUB-1', 'PRIV-1')`)
			if err != nil || tag.RowsAffected() != 2 {
				t.Fatalf("legacy issue title update affected %d rows (%v), want 2", tag.RowsAffected(), err)
			}
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			t.Helper()
			ctx := context.Background()
			var held []string
			if err := database.Pool.QueryRow(ctx, `select array_agg(key || ' ' || project_key || ' ' || coalesce(parent_key, '-') || ' ' || title order by key) from issues`).Scan(&held); err != nil {
				t.Fatal(err)
			}
			want := []string{"PRIV-1 PRIV PUB-1 Hidden", "PUB-1 PUB - Visible"}
			if phase == "old-write" {
				want = []string{"PRIV-1 PRIV PUB-1 Hidden updated", "PUB-1 PUB - Visible updated"}
			}
			if !slices.Equal(held, want) {
				t.Errorf("issues in phase %s = %v, want %v", phase, held, want)
			}
			request, err := openRequestPool(ctx, database.Pool, asRequestRole, 1)
			if err != nil {
				t.Fatal(err)
			}
			outsider := WithViewer(ctx, Viewer{Person: "outsider@example.com", Sees: []string{"PUB"}, Open: true})
			member := WithViewer(ctx, Viewer{Person: "member@example.com", Sees: []string{"PUB", "PRIV"}})
			policyIssueKeys(t, outsider, request, []string{"PUB-1"})
			policyIssueKeys(t, member, request, []string{"PRIV-1", "PUB-1"})
			policyIssueKeys(t, WithViewer(ctx, Viewer{}), request, nil)
			policyIssueKeys(t, ctx, request.pool, nil)
		},
	}}
}

func TestIssueRowSecurityMetadataMatchesInstalledPolicies(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	metadata := rowSecurityMetadataOf(t, "issues")
	var enabled, forced bool
	if err := database.Pool.QueryRow(t.Context(), `select relrowsecurity, relforcerowsecurity from pg_class where oid = 'public.issues'::regclass`).Scan(&enabled, &forced); err != nil {
		t.Fatal(err)
	}
	if !enabled || forced {
		t.Errorf("issues RLS enabled=%t forced=%t, want enabled and not forced", enabled, forced)
	}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		differences, err := contentPolicyDifferences(t.Context(), tx, "issues", metadata.Policies)
		for _, difference := range differences {
			t.Error(difference)
		}
		return err
	}); err != nil {
		t.Fatalf("compare installed issues policies: %v", err)
	}
}

func TestIssueRowSecurityActivationSchedulesNoRewriteFill(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	provider := rowSecurityKeyCaseProviders["issues"]
	if provider == nil {
		t.Fatal("the issues surface has no registered key case provider")
	}
	fixtures := provider(t, database)
	requireRowSecurityKeyCoverage(t, "issues", []string{"issues"}, fixtures)
	if len(fixtures) != 1 {
		t.Fatalf("issues key cases = %d, want one self-stated project case", len(fixtures))
	}
	fixture := fixtures[0]
	fixture.Seed(t, database)
	fixture.Verify(t, database, "seed")

	fills := rowSecurityKeyFills()
	index := slices.IndexFunc(fills, func(fill keyFill) bool { return fill.table == "issues" })
	if index < 0 {
		t.Fatal("the installed issues relation is absent from the canonical key fill schedule")
	}
	issueFill := fills[index]
	if issueFill.progress != "" && issueFill.progress != "issues" {
		t.Fatalf("issues fill progress = %q, want issues", issueFill.progress)
	}
	remaining := slices.DeleteFunc(slices.Clone(fills), func(fill keyFill) bool { return fill.table == "issues" })
	if len(remaining) != len(fills)-1 {
		t.Fatal("the canonical key fill schedule repeats issues")
	}
	changeRow(t, database, `delete from key_fills`)
	if err := database.fillKeys(ctx, discardLog, RowSecurityClasses, remaining); err != nil {
		t.Fatalf("finish the other scheduled key fills: %v", err)
	}
	if rows := countRowSecurityRows(t, database, "key_fills", "t.table_name = 'issues'"); rows != 0 {
		t.Fatalf("issues progress rows = %d before its fill, want 0", rows)
	}
	if done, err := database.KeyFillsDone(ctx); err != nil || done {
		t.Fatalf("KeyFillsDone without issues progress = %t (%v), want false", done, err)
	}

	fullRows := func(table string) (string, []string) {
		return "jsonb_build_object('row', to_jsonb(t) - $1::text[], 'ctid', t.ctid::text, 'xmin', t.xmin::text)", []string{}
	}
	before := rowSecurityRows(t, database, fixture.Tables, fullRows)["issues"]
	if err := database.fillTable(ctx, discardLog, RowSecurityClasses, issueFill); err != nil {
		t.Fatalf("run the scheduled issues key fill: %v", err)
	}
	if record := readKeyFill(t, database, "issues"); !record.done || record.next != 0 || record.filled != 0 {
		t.Errorf("issues fill progress = %+v, want done at block zero with no rewritten rows", record)
	}
	if after := rowSecurityRows(t, database, fixture.Tables, fullRows)["issues"]; after != before {
		t.Errorf("the issues fill changed full rows, keys or tuple identities\nbefore: %s\nafter: %s", before, after)
	}
	requireRowSecurityExpectedKeys(t, database, fixture.Tables)
	fixture.Verify(t, database, "filled")
	if done, err := database.KeyFillsDone(ctx); err != nil || !done {
		left, _ := keyFillsLeft(ctx, database.Pool)
		t.Errorf("KeyFillsDone after all scheduled fills = %t (%v) with %q left, want true", done, err, left)
	}
}
