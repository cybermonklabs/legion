package schemaclaims

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/lint/capabilitycensus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachForeignKeyAStopRestsOnHolds(t *testing.T) {
	t.Parallel()
	keys := readCensus(t).ForeignKeys()
	if len(keys) == 0 {
		t.Fatal("census foreign keys are empty")
	}
	database := storetest.Open(t)
	faults, err := foreignKeyFaults(testwait.Context(t), database.Pool, keys)
	if err != nil {
		t.Fatal(err)
	}
	for _, fault := range faults {
		t.Error(fault)
	}
}

func TestEachControlFailsTheForeignKeyCheck(t *testing.T) {
	t.Parallel()
	keys := readCensus(t).ForeignKeys()
	if len(keys) == 0 {
		t.Fatal("no stop rests on a foreign key, so no control can fail the check")
	}
	key := keys[0]
	table, column, _ := strings.Cut(key.Column, ".")
	target, targetColumn, _ := strings.Cut(key.Key, ".")
	constraint := func(ctx context.Context, q store.Queryer) string {
		var name string
		if err := q.QueryRow(ctx, foreignKeyRead, table, column, target, targetColumn).Scan(&name, new(string), new(bool), new(bool), new(bool)); err != nil {
			t.Fatalf("read the foreign key from %s to %s: %v", key.Column, key.Key, err)
		}
		return name
	}
	for _, row := range []struct {
		name    string
		keys    []capabilitycensus.ForeignKey
		changes func(name string) []string
		want    string
	}{
		{
			name: "the foreign key made to cascade a delete", keys: keys,
			changes: func(name string) []string {
				return []string{
					`alter table public.` + table + ` drop constraint ` + name,
					`alter table public.` + table + ` add constraint ` + name + ` foreign key (` + column + `) references public.` + target + ` (` + targetColumn + `) on delete cascade`,
				}
			},
			want: "deletes with the row it references",
		},
		{
			name: "the foreign key made deferrable", keys: keys,
			changes: func(name string) []string {
				return []string{`alter table public.` + table + ` alter constraint ` + name + ` deferrable initially deferred`}
			},
			want: "is deferrable",
		},
		{
			name: "a key the schema holds no foreign key to", keys: []capabilitycensus.ForeignKey{{Constraint: key.Constraint, Column: "schemaclaims_no_such_table.parent", Key: key.Key}},
			want: "the database has no foreign key " + key.Constraint + " from schemaclaims_no_such_table.parent to " + key.Key,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := testwait.Context(t)
			if row.changes != nil {
				faults, err := foreignKeyFaults(ctx, database.Pool, row.keys)
				if err != nil {
					t.Fatal(err)
				}
				if len(faults) > 0 {
					t.Fatalf("the check fails on the clone before its change:\n%s", strings.Join(faults, "\n"))
				}
				for _, change := range row.changes(constraint(ctx, database.Pool)) {
					if _, err := database.Pool.Exec(ctx, change); err != nil {
						t.Fatalf("%s: %v", change, err)
					}
				}
			}
			faults, err := foreignKeyFaults(ctx, database.Pool, row.keys)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, row.want) }) {
				t.Fatalf("no fault names %q; the check answered:\n%s", row.want, strings.Join(faults, "\n"))
			}
		})
	}
}

const foreignKeyRead = `
	select c.conname, c.confdeltype::text, c.condeferrable, a.attnotnull, c.convalidated
	from pg_constraint c
	join pg_class t on t.oid = c.conrelid
	join pg_namespace n on n.oid = t.relnamespace
	join pg_class r on r.oid = c.confrelid
	join pg_namespace rn on rn.oid = r.relnamespace
	join pg_attribute a on a.attrelid = c.conrelid and a.attnum = c.conkey[1]
	join pg_attribute ra on ra.attrelid = c.confrelid and ra.attnum = c.confkey[1]
	where c.contype = 'f' and cardinality(c.conkey) = 1
	  and n.nspname = 'public' and t.relname = $1 and a.attname = $2
	  and rn.nspname = 'public' and r.relname = $3 and ra.attname = $4`

func foreignKeyFaults(ctx context.Context, q store.Queryer, keys []capabilitycensus.ForeignKey) ([]string, error) {
	var faults []string
	for _, key := range keys {
		table, column, _ := strings.Cut(key.Column, ".")
		target, targetColumn, _ := strings.Cut(key.Key, ".")
		claim := fmt.Sprintf("a stop rests on the foreign key %s from %s to %s", key.Constraint, key.Column, key.Key)
		rows, err := q.Query(ctx, foreignKeyRead, table, column, target, targetColumn)
		if err != nil {
			return nil, fmt.Errorf("read the foreign keys from %s to %s: %w", key.Column, key.Key, err)
		}
		found := false
		for rows.Next() {
			var name, action string
			var deferrable, notNull, validated bool
			if err := rows.Scan(&name, &action, &deferrable, &notNull, &validated); err != nil {
				rows.Close()
				return nil, fmt.Errorf("read a foreign key from %s to %s: %w", key.Column, key.Key, err)
			}
			if name != key.Constraint {
				continue
			}
			found = true
			if !validated {
				faults = append(faults, fmt.Sprintf("%s, and its constraint %s is not validated, so a row may reference none: read the stop again", claim, name))
			}
			if action != "a" && action != "r" {
				faults = append(faults, fmt.Sprintf("%s, and its constraint %s deletes with the row it references or changes the column (confdeltype %q), "+
					"so the referencing row no longer keeps the row: read the stop again", claim, name, action))
			}
			if deferrable {
				faults = append(faults, fmt.Sprintf("%s, and its constraint %s is deferrable, so a transaction can delete the row it references "+
					"before the check: read the stop again", claim, name))
			}
			if !notNull && !key.Nullable {
				faults = append(faults, fmt.Sprintf("%s, and its column may be null, which references no row: read the stop again, and name the key "+
					"Nullable only where the code reads the column on its non-null branch alone", claim))
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read the foreign keys from %s to %s: %w", key.Column, key.Key, err)
		}
		if !found {
			faults = append(faults, fmt.Sprintf("%s, and the database has no foreign key %s from %s to %s", claim, key.Constraint, key.Column, key.Key))
		}
	}
	return faults, nil
}
