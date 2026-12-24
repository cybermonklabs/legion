package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
)

const agentTokenScopesSettingsVersion = 20261222194902

// The settings migration admits the new scope without granting it to any stored token, changing
// the default, weakening approve's person requirement, widening the read-only table or dropping
// issue-create, which the migration before it admitted.
func TestTheSettingsMigrationKeepsStoredScopesAndAdmitsSettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, agentTokenScopesSettingsVersion-1)
	stored := map[string][]string{
		"no scope":           {},
		"person":             {"person"},
		"person and approve": {"person", "approve"},
		"p0 alone":           {"p0"},
		"issue-create alone": {"issue-create"},
		"all old scopes":     {"person", "approve", "p0", "issue-create"},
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
	if err := store.migrate(ctx, migrationsThrough(t, agentTokenScopesSettingsVersion)); err != nil {
		t.Fatalf("apply the settings migration: %v", err)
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
		"settings alone":            {"settings"},
		"person and settings":       {"person", "settings"},
		"issue-create after":        {"issue-create"},
		"settings and issue-create": {"settings", "issue-create"},
		"all scopes":                {"person", "approve", "p0", "settings", "issue-create"},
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
		"approve and settings": {"approve", "settings"},
		"unknown":              {"admin"},
		"read and settings":    {"read", "settings"},
	} {
		err := insertAgentTokenRow(ctx, store, "agent_tokens", name, scopes)
		if s := ReadSQLState(err); !s.Is(pgerrcode.CheckViolation) || s.PgError().ConstraintName != "agent_tokens_scopes_check" {
			t.Errorf("insert %s: %v, want SQLSTATE %s naming agent_tokens_scopes_check", name, err, pgerrcode.CheckViolation)
		}
	}
	if err := insertAgentTokenRow(ctx, store, "agent_read_tokens", "read and settings", []string{"read", "settings"}); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Errorf("insert a read-only settings token: %v, want SQLSTATE %s", err, pgerrcode.CheckViolation)
	}
}
