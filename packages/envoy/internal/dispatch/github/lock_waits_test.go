package github

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestEachLockWaitOutlastsTheRolesDefaultStatementTimeout(t *testing.T) {
	database := storetest.Open(t)
	claim := LinkClaim{Nonce: "lock-wait-nonce", Principal: auth.Principal{Issuer: "https://issuer.example.test", Subject: "lock-wait-subject"}}
	exec(t, database, `insert into github_pending_links (nonce, person, issuer, subject, connection_generation)
		values ($1, 'waiter@example.test', $2, $3, 0)`, claim.Nonce, claim.Principal.Issuer, claim.Principal.Subject)
	pendingLink := func(ctx context.Context, tx pgx.Tx) error { return lockPendingLink(ctx, tx, claim) }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the snippet cache's publication (lockSnippetCachePublication)", Hold: lockSnippetCachePublication, Wait: lockSnippetCachePublication},
		{Name: "a pending GitHub link's row (lockPendingLink)", Hold: pendingLink, Wait: pendingLink},
	})
}
