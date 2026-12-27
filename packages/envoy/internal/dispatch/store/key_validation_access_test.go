package store_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestNoProjectTurnsPrivateUntilEveryKeyIsHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("missing_fill_catalog", func(t *testing.T) {
		database := openKeyActivationStore(t, ctx)
		if _, err := database.Pool.Exec(ctx, `drop table public.key_fills`); err != nil {
			t.Fatal(err)
		}
		requireKeyActivationRefused(t, ctx, beginKeyActivationTx(t, ctx, database.Pool))
	})
	t.Run("final_catalog", func(t *testing.T) {
		database, constraints := openActivationKeyCatalog(t, ctx)
		t.Run("complete_catalog", func(t *testing.T) {
			requireKeyActivationAllowed(t, ctx, beginKeyActivationTx(t, ctx, database.Pool))
		})
		for _, control := range []struct {
			name string
			sql  string
		}{
			{"missing_expected_relation", `drop table public.key_fills`},
			{"unlisted_relation", `create table public.unlisted_key_guard_relation (project_key text)`},
			{"unfinished_fill", `update public.key_fills set done_at = null
			where table_name = (select table_name from public.key_fills order by table_name collate "C" limit 1)`},
			{"missing_fill_record", `delete from public.key_fills
			where table_name = (select table_name from public.key_fills order by table_name collate "C" limit 1)`},
		} {
			t.Run(control.name, func(t *testing.T) {
				tx := beginKeyActivationTx(t, ctx, database.Pool)
				if tag, err := tx.Exec(ctx, control.sql); err != nil {
					t.Fatal(err)
				} else if (control.name == "unfinished_fill" || control.name == "missing_fill_record") && tag.RowsAffected() != 1 {
					t.Fatalf("fill control changed %d records, want one", tag.RowsAffected())
				}
				requireKeyActivationRefused(t, ctx, tx)
			})
		}
		t.Run("missing_policy", func(t *testing.T) {
			tx := beginKeyActivationTx(t, ctx, database.Pool)
			var table, policy string
			if err := tx.QueryRow(ctx, `
			select r.relname::text, p.polname::text
			from pg_catalog.pg_policy p
			join pg_catalog.pg_class r on r.oid = p.polrelid
			join pg_catalog.pg_namespace n on n.oid = r.relnamespace
			where n.nspname = 'public'
			order by r.relname collate "C", p.polname collate "C" limit 1
		`).Scan(&table, &policy); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, "drop policy "+pgx.Identifier{policy}.Sanitize()+" on "+pgx.Identifier{"public", table}.Sanitize()); err != nil {
				t.Fatal(err)
			}
			requireKeyActivationRefused(t, ctx, tx)
		})
		t.Run("missing_protection_column", func(t *testing.T) {
			tx := beginKeyActivationTx(t, ctx, database.Pool)
			var target *activationKeyConstraint
			for i := range constraints {
				candidate := &constraints[i]
				if candidate.kind == "c" && !candidate.partitioned &&
					!slices.Contains([]string{"projects", "events", "project_access_changes", "agent_sessions"}, candidate.table) {
					target = candidate
					break
				}
			}
			if target == nil {
				t.Fatal("complete catalog has no independent keyed table for the protection-column control")
			}
			columns := store.RowSecurityColumns(store.RowSecurityClasses, target.table)
			if len(columns) == 0 {
				t.Fatalf("public.%s has no canonical protection columns", target.table)
			}
			if _, err := tx.Exec(ctx, "alter table "+pgx.Identifier{"public", target.table}.Sanitize()+
				" rename column "+pgx.Identifier{columns[0].Name}.Sanitize()+" to activation_missing_protection"); err != nil {
				t.Fatal(err)
			}
			requireKeyActivationRefused(t, ctx, tx)
		})
		t.Run("missing_unvalidated_and_partially_validated_set", func(t *testing.T) {
			tx := beginKeyActivationTx(t, ctx, database.Pool)
			var check, foreign *activationKeyConstraint
			for i := range constraints {
				if constraints[i].kind == "c" && check == nil {
					check = &constraints[i]
				}
				if constraints[i].kind == "f" && !constraints[i].partitioned && foreign == nil {
					foreign = &constraints[i]
				}
			}
			if check == nil || foreign == nil {
				t.Fatal("complete catalog must hold both a key CHECK and a composite foreign key")
			}
			for _, constraint := range []*activationKeyConstraint{check, foreign} {
				if _, err := tx.Exec(ctx, constraint.dropSQL()); err != nil {
					t.Fatal(err)
				}
			}
			requireKeyActivationRefused(t, ctx, tx)
			for _, constraint := range []*activationKeyConstraint{check, foreign} {
				if _, err := tx.Exec(ctx, constraint.addNotValidSQL()); err != nil {
					t.Fatal(err)
				}
				requireActivationConstraintValidated(t, ctx, tx, *constraint, false)
			}
			requireKeyActivationRefused(t, ctx, tx)
			if _, err := tx.Exec(ctx, check.validateSQL()); err != nil {
				t.Fatal(err)
			}
			requireActivationConstraintValidated(t, ctx, tx, *check, true)
			requireActivationConstraintValidated(t, ctx, tx, *foreign, false)
			requireKeyActivationRefused(t, ctx, tx)
			if _, err := tx.Exec(ctx, foreign.validateSQL()); err != nil {
				t.Fatal(err)
			}
			requireActivationConstraintValidated(t, ctx, tx, *foreign, true)
			if err := store.CheckRowSecurityKeys(ctx, tx); err != nil {
				t.Fatalf("fully restored catalog: %v", err)
			}
			requireKeyActivationAllowed(t, ctx, tx)
		})
	})
}

func TestEveryExpectedKeyHoldsAccessActivationGroup0(t *testing.T) {
	t.Parallel()
	checkActivationKeyCatalogGroup(t, 0)
}

func TestEveryExpectedKeyHoldsAccessActivationGroup1(t *testing.T) {
	t.Parallel()
	checkActivationKeyCatalogGroup(t, 1)
}

func TestEveryExpectedKeyHoldsAccessActivationGroup2(t *testing.T) {
	t.Parallel()
	checkActivationKeyCatalogGroup(t, 2)
}

func TestEveryExpectedKeyHoldsAccessActivationGroup3(t *testing.T) {
	t.Parallel()
	checkActivationKeyCatalogGroup(t, 3)
}

func TestEveryExpectedKeyHoldsAccessActivationGroup4(t *testing.T) {
	t.Parallel()
	checkActivationKeyCatalogGroup(t, 4)
}

func TestEveryExpectedKeyHoldsAccessActivationGroup5(t *testing.T) {
	t.Parallel()
	checkActivationKeyCatalogGroup(t, 5)
}

func TestEveryExpectedKeyHoldsAccessActivationGroup6(t *testing.T) {
	t.Parallel()
	checkActivationKeyCatalogGroup(t, 6)
}

func TestEveryExpectedKeyHoldsAccessActivationGroup7(t *testing.T) {
	t.Parallel()
	checkActivationKeyCatalogGroup(t, 7)
}

const activationKeyCatalogGroups = 8

type activationKeyConstraint struct {
	table       string
	name        string
	kind        string
	definition  string
	partitioned bool
}

func (constraint activationKeyConstraint) dropSQL() string {
	return "alter table " + pgx.Identifier{"public", constraint.table}.Sanitize() +
		" drop constraint " + pgx.Identifier{constraint.name}.Sanitize()
}

func (constraint activationKeyConstraint) addNotValidSQL() string {
	return "alter table " + pgx.Identifier{"public", constraint.table}.Sanitize() +
		" add constraint " + pgx.Identifier{constraint.name}.Sanitize() + " " + constraint.definition + " not valid"
}

func (constraint activationKeyConstraint) validateSQL() string {
	return "alter table " + pgx.Identifier{"public", constraint.table}.Sanitize() +
		" validate constraint " + pgx.Identifier{constraint.name}.Sanitize()
}

func openKeyActivationStore(t *testing.T, ctx context.Context) *store.Store {
	t.Helper()
	database := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ('key-owner@example.com', 'full'), ('key-member@example.com', 'full');
		insert into projects (key, name, default_assignee, visibility)
			values ('KEYGUARD', 'Key guard', 'key-owner@example.com', 'public');
	`); err != nil {
		t.Fatal(err)
	}
	return database
}

func openActivationKeyCatalog(t *testing.T, ctx context.Context) (*store.Store, []activationKeyConstraint) {
	t.Helper()
	database := openKeyActivationStore(t, ctx)
	if err := database.FillKeys(ctx, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatalf("complete canonical key fills: %v", err)
	}
	if done, err := database.KeyFillsDone(ctx); err != nil || !done {
		t.Fatalf("canonical key fills done = %t, %v", done, err)
	}
	if err := store.CheckRowSecurityKeys(ctx, database.Pool); err != nil {
		t.Fatalf("final migrated catalog with completed fills must permit activation: %v", err)
	}
	wanted := map[[2]string]string{}
	for _, table := range slices.Sorted(maps.Keys(store.RowSecurityClasses)) {
		class := store.RowSecurityClasses[table]
		if class.View || class.PartitionOf != "" {
			continue
		}
		if class.Keyed() {
			name, _, ok := store.RowSecurityKeyCheck(store.RowSecurityClasses, table)
			if !ok {
				name = table + "_row_security_key_check"
			}
			wanted[[2]string{table, name}] = "c"
		}
		foreignKeys, err := store.RowSecurityForeignKeys(store.RowSecurityClasses, table)
		if err != nil {
			t.Fatal(err)
		}
		for _, foreignKey := range foreignKeys {
			if foreignKey.Eligible {
				wanted[[2]string{table, foreignKey.Name + "_row_security_fkey"}] = "f"
			}
		}
	}
	rows, err := database.Pool.Query(ctx, `
		select r.relname::text, c.conname::text, c.contype::text,
			pg_catalog.pg_get_constraintdef(c.oid, false), r.relkind = 'p',
			c.convalidated, c.conenforced
		from pg_catalog.pg_constraint c
		join pg_catalog.pg_class r on r.oid = c.conrelid
		join pg_catalog.pg_namespace n on n.oid = r.relnamespace
		where n.nspname = 'public' and c.contype in ('c', 'f') and c.conparentid = 0
		order by r.relname collate "C", c.conname collate "C"
	`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var constraints []activationKeyConstraint
	for rows.Next() {
		var constraint activationKeyConstraint
		var validated, enforced bool
		if err := rows.Scan(&constraint.table, &constraint.name, &constraint.kind, &constraint.definition,
			&constraint.partitioned, &validated, &enforced); err != nil {
			t.Fatal(err)
		}
		key := [2]string{constraint.table, constraint.name}
		kind, expected := wanted[key]
		if !expected {
			continue
		}
		if constraint.kind != kind || !validated || !enforced {
			t.Fatalf("public.%s.%s: kind=%s validated=%t enforced=%t, want enforced validated %s",
				constraint.table, constraint.name, constraint.kind, validated, enforced, kind)
		}
		delete(wanted, key)
		constraints = append(constraints, constraint)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(wanted) != 0 {
		t.Fatalf("final migrated catalog is missing canonical key constraints: %v", wanted)
	}
	if len(constraints) < activationKeyCatalogGroups {
		t.Fatalf("complete catalog has %d key constraints, fewer than its %d control groups", len(constraints), activationKeyCatalogGroups)
	}
	return database, constraints
}

func checkActivationKeyCatalogGroup(t *testing.T, group int) {
	t.Helper()
	ctx := context.Background()
	database, constraints := openActivationKeyCatalog(t, ctx)
	for i, constraint := range constraints {
		if i%activationKeyCatalogGroups != group {
			continue
		}
		t.Run(constraint.table+"/"+constraint.name, func(t *testing.T) {
			t.Run("missing", func(t *testing.T) {
				tx := beginKeyActivationTx(t, ctx, database.Pool)
				if _, err := tx.Exec(ctx, constraint.dropSQL()); err != nil {
					t.Fatal(err)
				}
				requireKeyActivationRefused(t, ctx, tx)
			})
			t.Run("not_valid", func(t *testing.T) {
				tx := beginKeyActivationTx(t, ctx, database.Pool)
				if _, err := tx.Exec(ctx, constraint.dropSQL()); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, constraint.addNotValidSQL()); err != nil {
					t.Fatal(err)
				}
				requireActivationConstraintValidated(t, ctx, tx, constraint, false)
				requireKeyActivationRefused(t, ctx, tx)
			})
		})
	}
}

func beginKeyActivationTx(t *testing.T, ctx context.Context, beginner interface {
	Begin(context.Context) (pgx.Tx, error)
}) pgx.Tx {
	t.Helper()
	tx, err := beginner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("roll back activation control: %v", err)
		}
	})
	return tx
}

func requireActivationConstraintValidated(t *testing.T, ctx context.Context, tx pgx.Tx, constraint activationKeyConstraint, want bool) {
	t.Helper()
	var validated bool
	if err := tx.QueryRow(ctx, `
		select c.convalidated from pg_catalog.pg_constraint c
		join pg_catalog.pg_class r on r.oid = c.conrelid
		join pg_catalog.pg_namespace n on n.oid = r.relnamespace
		where n.nspname = 'public' and r.relname = $1 and c.conname = $2
	`, constraint.table, constraint.name).Scan(&validated); err != nil {
		t.Fatal(err)
	}
	if validated != want {
		t.Fatalf("public.%s.%s validated=%t, want %t", constraint.table, constraint.name, validated, want)
	}
}

func keyActivationState(t *testing.T, ctx context.Context, tx pgx.Tx) string {
	t.Helper()
	var state string
	if err := tx.QueryRow(ctx, `
		select pg_catalog.jsonb_build_array(
			(select to_jsonb(p) from public.projects p where key = 'KEYGUARD'),
			(select to_jsonb(p) from public.people p where email = 'key-member@example.com'),
			(select coalesce(jsonb_agg(to_jsonb(e) order by e.id), '[]'::jsonb) from public.events e),
			(select coalesce(jsonb_agg(to_jsonb(c) order by c.event_id), '[]'::jsonb) from public.project_access_changes c),
			(select coalesce(jsonb_agg(to_jsonb(r) order by r.email), '[]'::jsonb) from public.machine_login_revocations r),
			(select coalesce(jsonb_agg(to_jsonb(s) order by s.id), '[]'::jsonb) from public.agent_sessions s)
		)::text
	`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

type keyActivationTransition struct {
	name       string
	visibility string
	kind       string
	events     int
	write      func(pgx.Tx) error
}

func keyActivationTransitions(ctx context.Context) []keyActivationTransition {
	return []keyActivationTransition{
		{"private", model.ProjectPrivate, string(model.MemberFull), 1, func(tx pgx.Tx) error {
			written, event, err := access.SetVisibility(ctx, tx, events.NewBroker(), "KEYGUARD", model.ProjectPrivate, model.Actor{Kind: "user", ID: "key-owner@example.com"}, func(context.Context, pgx.Tx) error { return nil })
			if err == nil && (written.Visibility != model.ProjectPrivate || event.ID == 0 || event.Type != "project.access_changed") {
				return fmt.Errorf("private transition returned project=%+v event=%+v", written, event)
			}
			return err
		}},
		{"restricted", model.ProjectPublic, string(model.MemberRestricted), 0, func(tx pgx.Tx) error {
			written, err := access.SetMemberKind(ctx, tx, "key-member@example.com", model.MemberRestricted, func(context.Context, pgx.Tx) error { return nil })
			if err == nil && written.MemberKind != string(model.MemberRestricted) {
				return fmt.Errorf("restricted transition returned member=%+v", written)
			}
			return err
		}},
	}
}

func requireKeyActivationRefused(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	for _, transition := range keyActivationTransitions(ctx) {
		t.Run(transition.name, func(t *testing.T) {
			attempt := beginKeyActivationTx(t, ctx, tx)
			before := keyActivationState(t, ctx, attempt)
			if err := transition.write(attempt); !errors.Is(err, store.ErrKeysNotHeld) {
				t.Fatalf("transition = %v, want ErrKeysNotHeld", err)
			}
			if _, err := attempt.Exec(ctx, `set constraints all immediate`); err != nil {
				t.Fatalf("refused transition left deferred writes: %v", err)
			}
			if after := keyActivationState(t, ctx, attempt); after != before {
				t.Fatalf("refused transition changed state:\nbefore=%s\nafter=%s", before, after)
			}
		})
	}
}

func requireKeyActivationAllowed(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	for _, transition := range keyActivationTransitions(ctx) {
		t.Run(transition.name, func(t *testing.T) {
			attempt := beginKeyActivationTx(t, ctx, tx)
			var before int
			if err := attempt.QueryRow(ctx, `select count(*) from public.events`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if err := transition.write(attempt); err != nil {
				t.Fatalf("complete-catalog transition: %v", err)
			}
			if _, err := attempt.Exec(ctx, `set constraints all immediate`); err != nil {
				t.Fatalf("complete-catalog deferred constraints: %v", err)
			}
			var visibility, kind string
			var after int
			if err := attempt.QueryRow(ctx, `select
				(select visibility from public.projects where key = 'KEYGUARD'),
				(select member_kind from public.people where email = 'key-member@example.com'),
				(select count(*) from public.events)`).Scan(&visibility, &kind, &after); err != nil {
				t.Fatal(err)
			}
			if visibility != transition.visibility || kind != transition.kind || after != before+transition.events {
				t.Fatalf("complete-catalog transition: visibility=%s kind=%s events=%d->%d, want %s %s events=%d",
					visibility, kind, before, after, transition.visibility, transition.kind, before+transition.events)
			}
		})
	}
}

func TestIncompleteKeyCatalogDoesNotHoldPublicOrFullTransitions(t *testing.T) {
	t.Parallel()
	database := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ('key-owner@example.com', 'full'), ('key-member@example.com', 'restricted');
		insert into projects (key, name, default_assignee, visibility)
			values ('KEYGUARD', 'Key guard', 'key-owner@example.com', 'private');
		create table public.unlisted_key_guard_relation (project_key text);
	`); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	written, _, err := access.SetVisibility(ctx, tx, events.NewBroker(), "KEYGUARD", model.ProjectPublic, model.Actor{Kind: "user", ID: "key-owner@example.com"}, func(context.Context, pgx.Tx) error { return nil })
	if err != nil || written.Visibility != model.ProjectPublic {
		t.Fatalf("make public = %+v, %v", written, err)
	}
	member, err := access.SetMemberKind(ctx, tx, "key-member@example.com", model.MemberFull, func(context.Context, pgx.Tx) error { return nil })
	if err != nil || member.MemberKind != string(model.MemberFull) {
		t.Fatalf("make full = %+v, %v", member, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var visibility, kind string
	if err := database.Pool.QueryRow(ctx, `select
		(select visibility from projects where key = 'KEYGUARD'),
		(select member_kind from people where email = 'key-member@example.com')`).Scan(&visibility, &kind); err != nil {
		t.Fatal(err)
	}
	if visibility != model.ProjectPublic || kind != string(model.MemberFull) {
		t.Fatalf("committed transitions = %s, %s, want public, full", visibility, kind)
	}
}
