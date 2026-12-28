package store

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestGitHubRepositoryObservationSchemaKeepsEvidenceSeparateFromGrants(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	var cycle int64
	var after string
	if err := database.Pool.QueryRow(ctx, `select cycle,after_repository from github_repository_identity_cursor where singleton`).Scan(&cycle, &after); err != nil {
		t.Fatal(err)
	}
	if cycle != 0 || after != "" {
		t.Fatalf("new identity cursor = %d %q, want zero and empty", cycle, after)
	}
	githubAuthorityExec(t, database, `insert into github_repository_observations
		(source,source_key,repository_id,repository,previous_repository,queried_repository,action,visibility,observed_at,last_observed_at)
		values ('github_delivery','guid',3130,'CanonicalOrg/New-Name','CanonicalOrg/Old-Name','','renamed','',
		'2026-12-26T00:00:00Z','2026-12-26T00:00:00Z'),
		('repository_authority_rest','rest-fact',44,'','','stored/query','','PUBLIC','2026-12-26T00:00:00Z','2026-12-26T00:00:00Z')`)
	for _, relation := range []string{"github_repository_observations", "github_repository_identity_cursor"} {
		if entry := RowSecurityClasses[relation]; entry.Class != RowSecurityServer || entry.Requests {
			t.Fatalf("%s class=%+v, want server-only with no request consumer", relation, entry)
		}
		var enabled, held bool
		if err := database.Pool.QueryRow(ctx, `select c.relrowsecurity,
			has_table_privilege('dispatch_app', c.oid, 'SELECT,INSERT,UPDATE,DELETE')
			from pg_class c where c.oid = $1::regclass`, relation).Scan(&enabled, &held); err != nil {
			t.Fatal(err)
		}
		if !enabled || held {
			t.Fatalf("%s row_security=%t request rights=%t, want row security and no right", relation, enabled, held)
		}
		var row []byte
		if err := database.Pool.QueryRow(ctx, `select to_jsonb(t) from `+relation+` t limit 1`).Scan(&row); err != nil {
			t.Fatal(err)
		}
		for _, viewer := range []relationshipPolicyCase{
			{name: "full", person: "reader", open: true},
			{name: "limited", person: "party"},
			{name: "unset", unset: true},
		} {
			tx := relationshipProbeTransaction(t, database)
			relationshipGrantRequestRights(t, tx, relation)
			relationshipSetViewer(t, tx, viewer)
			var count int
			if err := tx.QueryRow(ctx, `select count(*) from `+relation).Scan(&count); err != nil || count != 0 {
				t.Fatalf("%s %s request read %d rows: %v", relation, viewer.name, count, err)
			}
			if tag, err := tx.Exec(ctx, `delete from `+relation); err != nil || tag.RowsAffected() != 0 {
				t.Fatalf("%s %s request delete = %v, %v", relation, viewer.name, tag, err)
			}
			_, denied := tx.Exec(ctx, `insert into `+relation+` select * from jsonb_populate_record(null::`+relation+`, $1::jsonb)`, row)
			var privilege *pgconn.PgError
			if !errors.As(denied, &privilege) || privilege.Code != "42501" {
				t.Fatalf("%s %s request insert returned %v, want insufficient privilege", relation, viewer.name, denied)
			}
		}
	}
	var grants int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from github_repository_visibility) +
		(select count(*) from github_reader_proofs)`).Scan(&grants); err != nil || grants != 0 {
		t.Fatalf("observation storage created %d grants: %v", grants, err)
	}
}

func TestGitHubRepositoryObservationSchemaRefusesInventedOrIncompleteIdentity(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, values := range []string{
		`'github_delivery','missing-prior',3130,'owner/new','','','renamed',''`,
		`'github_delivery','missing-current',3130,'','owner/old','','renamed',''`,
		`'github_delivery','unrelated-action',3130,'owner/new','owner/old','','privatized',''`,
		`'repository_authority_rest','canonical-guess',3130,'guessed/current','','stored/query','','PUBLIC'`,
		`'repository_authority_rest','unknown-id',0,'','','stored/query','','PUBLIC'`,
		`'repository_authority_rest','missing-query',3130,'','','','','PUBLIC'`,
	} {
		_, err := database.Pool.Exec(t.Context(), `insert into github_repository_observations
			(source,source_key,repository_id,repository,previous_repository,queried_repository,action,visibility,observed_at,last_observed_at)
			values (`+values+`,'2026-12-26T00:00:00Z','2026-12-26T00:00:00Z')`)
		var constraint *pgconn.PgError
		if !errors.As(err, &constraint) || constraint.Code != "23514" {
			t.Errorf("incomplete/invented observation %s returned %v, want check violation", values, err)
		}
	}
}
