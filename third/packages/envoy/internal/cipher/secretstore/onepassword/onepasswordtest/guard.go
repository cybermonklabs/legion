package onepasswordtest

import (
	"context"
	"fmt"
	"strings"
)

const ProtectedVault = "Agent"

func GuardLiveVault(ctx context.Context, vault string, resolve func(ctx context.Context, id string) (string, error)) error {
	if isProtected(vault) {
		return fmt.Errorf("the live vault is %q, which names the vault %s; it holds the agents' website logins, and the live tests write to their vault: make a vault of their own", vault, ProtectedVault)
	}
	title, err := resolve(ctx, vault)
	if err != nil {
		return fmt.Errorf("the live tests cannot confirm which vault %q is, so they refuse to write to it: %w", vault, err)
	}
	if isProtected(title) {
		return fmt.Errorf("the live vault %q is the vault %s, which holds the agents' website logins; the live tests write to their vault: make a vault of their own", vault, ProtectedVault)
	}
	return nil
}

func isProtected(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), ProtectedVault)
}
