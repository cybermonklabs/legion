package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// agentTokenScopesExpansionVersion expands person into the granular scopes while keeping both
// shapes readable and writable by builds on either side of the migration.
const agentTokenScopesExpansionVersion = 20261211114441

// TestTheScopeExpansionKeepsEachTokensRoutesInBothShapes checks the stored rows, defaults and
// writes of both token tables. person adds each table's expansion, and only the complete expansion
// adds person. Neither grants approve or p0, and metadata writes leave the exact scopes intact.
func TestTheScopeExpansionKeepsEachTokensRoutesInBothShapes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, agentTokenScopesExpansionVersion-1)
	granularScopes := []string{
		"inbox", "asks", "messages", "people", "subscribers",
		"documents", "comments", "credentials", "claims", "results",
	}
	granularWith := func(scopes ...string) []string {
		return append(slices.Clone(granularScopes), scopes...)
	}
	assertScopes := func(t *testing.T, table, name string, want []string) {
		t.Helper()
		got := agentTokenRowScopes(t, store, table, name)
		want = slices.Clone(want)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s token %q holds %q, want exactly %q", table, name, got, want)
		}
	}
	assertRefused := func(t *testing.T, table, name string, scopes []string) {
		t.Helper()
		err := insertAgentTokenRow(ctx, store, table, name, scopes)
		var refusal *pgconn.PgError
		constraint := table + "_scopes_check"
		if !isSQLState(err, "23514") || !errors.As(err, &refusal) || refusal.ConstraintName != constraint {
			t.Errorf("insert %s token %q holding %q: %v, want SQLSTATE 23514 naming %s", table, name, scopes, err, constraint)
		}
	}

	// The earlier table's refusal supplies the actual constraint name the migration replaces.
	assertRefused(t, "agent_read_tokens", "before expansion forbidden approve", []string{"read", "approve"})

	stored := []struct {
		table   string
		name    string
		before  []string
		after   []string
		revoked bool
	}{
		{"agent_tokens", "stored person", []string{"person"}, granularWith("person", "issue-create"), false},
		{"agent_tokens", "stored person and approve", []string{"person", "approve"}, granularWith("person", "approve", "issue-create"), false},
		{"agent_tokens", "stored no scopes", []string{}, []string{}, false},
		{"agent_tokens", "stored revoked person", []string{"person"}, granularWith("person", "issue-create"), true},
		{"agent_tokens", "stored p0 alone", []string{"p0"}, []string{"p0"}, false},
		{"agent_tokens", "stored person approve p0", []string{"person", "approve", "p0"}, granularWith("person", "approve", "p0", "issue-create"), false},
		{"agent_tokens", "stored issue-create alone", []string{"issue-create"}, []string{"issue-create"}, false},
		{"agent_read_tokens", "stored read and person", []string{"read", "person"}, granularWith("read", "person"), false},
		{"agent_read_tokens", "stored read alone", []string{"read"}, []string{"read"}, false},
	}
	for _, row := range stored {
		if err := insertAgentTokenRow(ctx, store, row.table, row.name, row.before); err != nil {
			t.Fatalf("seed %s token %q before the migration: %v", row.table, row.name, err)
		}
	}
	revokedAt := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	if _, err := store.Pool.Exec(ctx, `
		update agent_tokens set revoked_at = $1 where name = 'stored revoked person'
	`, revokedAt); err != nil {
		t.Fatalf("revoke the stored person token before the migration: %v", err)
	}

	if err := store.migrate(ctx, migrationsThrough(t, agentTokenScopesExpansionVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", agentTokenScopesExpansionVersion, err)
	}

	metadataAt := revokedAt.Add(time.Hour)
	for _, row := range stored {
		t.Run("stored/"+row.table+"/"+row.name, func(t *testing.T) {
			assertScopes(t, row.table, row.name, row.after)
			var gotRevokedAt *time.Time
			if err := store.Pool.QueryRow(ctx, "select revoked_at from "+row.table+" where name = $1", row.name).Scan(&gotRevokedAt); err != nil {
				t.Fatalf("read the stored revocation: %v", err)
			}
			if row.revoked {
				if gotRevokedAt == nil || !gotRevokedAt.Equal(revokedAt) {
					t.Errorf("revoked_at = %v after the migration, want %v", gotRevokedAt, revokedAt)
				}
			} else if gotRevokedAt != nil {
				t.Errorf("revoked_at = %v after the migration, want null", gotRevokedAt)
			}

			var gotLastUsedAt time.Time
			if err := store.Pool.QueryRow(ctx, "update "+row.table+" set last_used_at = $1 where name = $2 returning last_used_at", metadataAt, row.name).Scan(&gotLastUsedAt); err != nil {
				t.Fatalf("update last_used_at without writing scopes: %v", err)
			}
			if !gotLastUsedAt.Equal(metadataAt) {
				t.Errorf("last_used_at = %v, want %v", gotLastUsedAt, metadataAt)
			}
			assertScopes(t, row.table, row.name, row.after)

			var updatedRevokedAt time.Time
			if err := store.Pool.QueryRow(ctx, "update "+row.table+" set revoked_at = $1 where name = $2 returning revoked_at", metadataAt, row.name).Scan(&updatedRevokedAt); err != nil {
				t.Fatalf("update revoked_at without writing scopes: %v", err)
			}
			if !updatedRevokedAt.Equal(metadataAt) {
				t.Errorf("revoked_at = %v, want %v", updatedRevokedAt, metadataAt)
			}
			assertScopes(t, row.table, row.name, row.after)
		})
	}

	t.Run("default", func(t *testing.T) {
		if _, err := store.Pool.Exec(ctx, `
			insert into agent_tokens (owner, name, token_hash, prefix)
			values ('alice', 'expanded default', $1, 'probe')
		`, []byte("expanded default")); err != nil {
			t.Fatalf("insert a token without naming scopes: %v", err)
		}
		assertScopes(t, "agent_tokens", "expanded default", granularWith("approve", "issue-create", "person"))
	})

	for _, table := range []string{"agent_tokens", "agent_read_tokens"} {
		t.Run(table, func(t *testing.T) {
			base := []string{}
			if table == "agent_read_tokens" {
				base = []string{"read"}
			}
			person := append(slices.Clone(base), "person")
			bothShapes := granularWith(person...)
			allTenWant := bothShapes
			if table == "agent_tokens" {
				bothShapes = append(bothShapes, "issue-create")
				allTenWant = granularScopes
			}
			type scopeWrite struct {
				name   string
				scopes []string
				want   []string
			}
			writes := []scopeWrite{
				{"person", person, bothShapes},
				{"all ten", granularWith(base...), allTenWant},
				{"no person", base, base},
			}
			for i, missing := range granularScopes {
				partial := append(slices.Clone(granularScopes[:i]), granularScopes[i+1:]...)
				partial = append(partial, base...)
				writes = append(writes, scopeWrite{"missing " + missing, partial, partial})
				if table == "agent_tokens" {
					withIssueCreate := append(slices.Clone(partial), "issue-create")
					writes = append(writes, scopeWrite{"issue-create missing " + missing, withIssueCreate, withIssueCreate})
				}
			}
			if table == "agent_tokens" {
				writes = append(writes,
					scopeWrite{"all ten and issue-create", granularWith("issue-create"), bothShapes},
					scopeWrite{"issue-create alone", []string{"issue-create"}, []string{"issue-create"}},
					scopeWrite{"approve alone", []string{"approve"}, []string{"approve"}},
					scopeWrite{"p0 alone", []string{"p0"}, []string{"p0"}},
				)
			}
			for _, write := range writes {
				t.Run(write.name, func(t *testing.T) {
					t.Run("insert", func(t *testing.T) {
						name := "insert " + write.name
						if err := insertAgentTokenRow(ctx, store, table, name, write.scopes); err != nil {
							t.Fatalf("insert scopes %q: %v", write.scopes, err)
						}
						assertScopes(t, table, name, write.want)
					})
					t.Run("update", func(t *testing.T) {
						name := "update " + write.name
						if err := insertAgentTokenRow(ctx, store, table, name, person); err != nil {
							t.Fatalf("seed the token through the legacy writer: %v", err)
						}
						// Replacing both shapes with a partial set must drop person; replacing them
						// with person must restore the table's whole expansion set.
						if _, err := store.Pool.Exec(ctx, "update "+table+" set scopes = $1 where name = $2", write.scopes, name); err != nil {
							t.Fatalf("update scopes to %q: %v", write.scopes, err)
						}
						assertScopes(t, table, name, write.want)
					})
				})
			}
		})
	}

	for _, row := range []struct {
		table  string
		name   string
		scopes []string
	}{
		{"agent_tokens", "unknown scope", granularWith("person", "unknown")},
		{"agent_read_tokens", "unknown scope", granularWith("read", "person", "unknown")},
		{"agent_read_tokens", "forbidden approve", granularWith("read", "person", "approve")},
		{"agent_read_tokens", "forbidden p0", granularWith("read", "person", "p0")},
		{"agent_read_tokens", "forbidden issue-create", []string{"read", "issue-create"}},
		{"agent_read_tokens", "missing read", granularWith("person")},
	} {
		t.Run("refused/"+row.table+"/"+row.name, func(t *testing.T) {
			assertRefused(t, row.table, row.name, row.scopes)
		})
	}
}
