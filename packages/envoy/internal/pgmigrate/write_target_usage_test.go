package pgmigrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/jackc/pgx/v5"
)

// PostgreSQL leaves out of a name's lookup each schema of the search_path on which the current
// user lacks USAGE: "Any name that is not an existing schema, or is a schema for which the user
// does not have USAGE permission, is silently ignored" (the search_path setting's documentation).
// So for a login that is no superuser, under search_path hidden, public, where hidden holds tables
// of the same names that the login cannot use, an unqualified insert writes public's table. The
// census must judge the table that PostgreSQL writes. Before the write-target resolver, the
// census admitted the bounded insert into the triggerless nodes; it must still admit it, and it
// must admit the safe insert into guarded beside its unreviewed guard that cannot fire, as it
// does for the same insert spelled public.guarded. Each row first confirms its premise as the
// login: hidden is not usable, both spellings name public's table, and the qualified spelling
// is admitted. Then each admitted insert runs as the login in a transaction the test rolls back,
// and the row lands in public's table.
func TestCensusResolvesAWriteTargetPastASchemaTheLoginCannotUse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	admin := installedWriteTargetDatabase(t, ctx)
	config := admin.Config().Copy()
	// A role spans the cluster that every test shares, so the login takes a name derived from the
	// test's own database, which is random.
	sum := sha256.Sum256([]byte(config.Database))
	login := "census_usage_" + hex.EncodeToString(sum[:8])
	if _, err := admin.Exec(ctx, "create role "+login+" login password 'usage-test'; "+
		"create schema hidden; "+
		"create table hidden.nodes (like public.nodes including all); "+
		"create table hidden.guarded (like public.guarded including all); "+
		"grant select, insert on all tables in schema public to "+login); err != nil {
		t.Fatalf("install the login and the hidden schema: %v", err)
	}
	// Registered before the login connects, so its connection closes first. The login owns
	// nothing; its grants are revoked first, since a role that holds a privilege cannot be dropped,
	// and DROP OWNED needs a membership in the role that a login with CREATEROLE alone lacks.
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "revoke all on all tables in schema public from "+login+"; drop role "+login); err != nil {
			t.Errorf("drop the test's login: %v", err)
		}
	})
	loginConfig := config.Copy()
	loginConfig.User, loginConfig.Password = login, "usage-test"
	loginConfig.RuntimeParams["search_path"] = "hidden, public"
	conn, err := pgx.ConnectConfig(ctx, loginConfig)
	if err != nil {
		t.Fatalf("connect as the login: %v", err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })

	for _, row := range []struct {
		name, table, insert string
	}{
		{"a triggerless table", "nodes", "insert into nodes (kind, id, state) values ('issue', 'usage', 'open')"},
		{"beside an unreviewed guard that cannot fire", "guarded", "insert into guarded (id, kind, target) values (2, 'waits_on_person', 'value')"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var usable, bareIsPublic bool
			if err := conn.QueryRow(ctx, "select has_schema_privilege('hidden', 'USAGE'), to_regclass($1) = to_regclass('public.' || $1)", row.table).Scan(&usable, &bareIsPublic); err != nil {
				t.Fatalf("read the premise as the login: %v", err)
			}
			if usable || !bareIsPublic {
				t.Fatalf("premise: the login may use hidden = %v, %s names public.%s = %v; want false and true", usable, row.table, row.table, bareIsPublic)
			}
			qualified := censusOf(t, ctx, conn, []string{"insert into public." + row.insert[len("insert into "):]})[0]
			if table, found := writtenTable(qualified, row.table); !found || table.BoundedWrites != 1 || len(qualified.Refusals) != 0 {
				t.Fatalf("control: the census must admit the qualified insert: %+v", qualified)
			}

			entry := censusOf(t, ctx, conn, []string{row.insert})[0]
			table, found := writtenTable(entry, row.table)
			if !found || !table.Exists || table.Bytes <= 1 || table.BoundedWrites != 1 ||
				entry.TableSizeExemption != "" || entry.ConcurrentIndex || len(entry.Refusals) != 0 {
				t.Fatalf("the census refused or misread an insert that PostgreSQL writes into public.%s: refusals %q, table %+v (found %v)", row.table, entry.Refusals, table, found)
			}

			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, row.insert); err != nil {
				t.Fatalf("run the admitted insert as the login: %v", err)
			}
			var landed int
			if err := tx.QueryRow(ctx, "select count(*) from public."+row.table+" where xmin = pg_current_xact_id()::xid").Scan(&landed); err != nil || landed != 1 {
				t.Fatalf("rows the insert wrote into public.%s = %d (%v), want 1", row.table, landed, err)
			}
		})
	}
}

// writtenTable is the census of the table name among entry's tables, whether the census names it
// bare or with the schema public.
func writtenTable(entry MigrationCensus, name string) (TableCensus, bool) {
	if table, found := tableNamed(entry, name); found {
		return table, true
	}
	return tableNamed(entry, "public."+name)
}
