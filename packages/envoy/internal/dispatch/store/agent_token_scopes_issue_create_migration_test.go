package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
)

const agentTokenScopesIssueCreateVersion = 20261211035406

// The reader release admits the new scope without granting it to any stored token, changing
// the default, weakening approve's person requirement or widening the read-only table.
func TestTheIssueCreateMigrationKeepsStoredScopesAndAdmitsIssueCreate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, agentTokenScopesIssueCreateVersion-1)
	stored := map[string][]string{
		"no scope":           {},
		"person":             {"person"},
		"person and approve": {"person", "approve"},
		"p0 alone":           {"p0"},
		"all old scopes":     {"person", "approve", "p0"},
	}
	for name, scopes := range stored {
		if err := insertAgentTokenRow(ctx, store, "agent_tokens", name, scopes); err != nil {
			t.Fatalf("seed %s before the migration: %v", name, err)
		}
	}
	readOnly := []string{"read", "person"}
	if err := insertAgentTokenRow(ctx, store, "agent_read_tokens", "reader", readOnly); err != nil {
		t.Fatalf("seed the read-only token: %v", err)
	}
	if err := store.migrate(ctx, migrationsThrough(t, agentTokenScopesIssueCreateVersion)); err != nil {
		t.Fatalf("apply the issue-create migration: %v", err)
	}
	for name, want := range stored {
		if got := agentTokenRowScopes(t, store, "agent_tokens", name); !slices.Equal(got, want) {
			t.Errorf("%s holds %q after migration, want unchanged %q", name, got, want)
		}
	}
	if got := agentTokenRowScopes(t, store, "agent_read_tokens", "reader"); !slices.Equal(got, readOnly) {
		t.Errorf("the reader holds %q, want unchanged %q", got, readOnly)
	}
	for name, scopes := range map[string][]string{
		"issue-create alone":      {"issue-create"},
		"person and issue-create": {"person", "issue-create"},
		"all scopes":              {"person", "approve", "p0", "issue-create"},
	} {
		if err := insertAgentTokenRow(ctx, store, "agent_tokens", name, scopes); err != nil {
			t.Errorf("insert %s after migration: %v", name, err)
			continue
		}
		if got := agentTokenRowScopes(t, store, "agent_tokens", name); !slices.Equal(got, scopes) {
			t.Errorf("%s holds %q, want %q", name, got, scopes)
		}
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into agent_tokens (owner, name, token_hash, prefix)
		values ('alice', 'the default', $1, 'probe')
	`, []byte("the default")); err != nil {
		t.Fatalf("insert with the column default: %v", err)
	}
	if got, want := agentTokenRowScopes(t, store, "agent_tokens", "the default"), []string{"person", "approve"}; !slices.Equal(got, want) {
		t.Errorf("the default gave %q, want %q", got, want)
	}
	for name, scopes := range map[string][]string{
		"approve alone":            {"approve"},
		"approve and issue-create": {"approve", "issue-create"},
		"unknown":                  {"admin"},
		"read and issue-create":    {"read", "issue-create"},
	} {
		err := insertAgentTokenRow(ctx, store, "agent_tokens", name, scopes)
		if s := sqlstate.ReadSQLState(err); !s.Is(pgerrcode.CheckViolation) || s.PgError().ConstraintName != "agent_tokens_scopes_check" {
			t.Errorf("insert %s: %v, want SQLSTATE %s naming agent_tokens_scopes_check", name, err, pgerrcode.CheckViolation)
		}
	}
	if err := insertAgentTokenRow(ctx, store, "agent_read_tokens", "read and issue-create", []string{"read", "issue-create"}); !sqlstate.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Errorf("insert a read-only issue-create token: %v, want SQLSTATE %s", err, pgerrcode.CheckViolation)
	}
}
