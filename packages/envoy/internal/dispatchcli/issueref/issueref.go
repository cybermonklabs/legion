// Package issueref gives the issue a dispatch command acts on: the default of --issue from
// LEGION_ISSUE, and the Dispatch key of an issue that an external owner/repo#n reference names.
package issueref

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatchcli"
)

// Default returns the issue that LEGION_ISSUE names.
func Default(ctx context.Context, x dispatchcli.Exec) (string, error) {
	return "", nil
}

// Key returns the Dispatch key of the issue that ref names.
func Key(ctx context.Context, x dispatchcli.Exec, step, ref string) (string, error) {
	return "", nil
}

// ExistingKey is Key for a command that posts on the issue.
func ExistingKey(ctx context.Context, x dispatchcli.Exec, step, ref string) (string, error) {
	return "", nil
}
