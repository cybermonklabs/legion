package store

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

// callerSteps is parent carrying a commit step in each slot, a request write's
// (WithBeforeRequestWriteCommit) and an ordinary one (WithBeforeCommit), as a keyed request's
// context carries its mark of its key, and took, which answers the slot of each step that ran.
func callerSteps(parent context.Context) (ctx context.Context, took func() []string) {
	var mu sync.Mutex
	var ran []string
	step := func(slot string) BeforeCommit {
		return func(context.Context, pgx.Tx) error {
			mu.Lock()
			defer mu.Unlock()
			ran = append(ran, slot)
			return nil
		}
	}
	ctx = WithBeforeRequestWriteCommit(WithBeforeCommit(parent, step("ordinary")), step("request write"))
	return ctx, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(ran)
	}
}

// githubStepsClaimant is the refresh claim a refresh's end and release are made under.
const githubStepsClaimant = "6d0f4b8e-2c3a-4f1e-9b7d-5a8c1e2f3d40"

// Each claim of the GitHub work - a connection's refresh, a link flow, a shared read - and each end
// of a refresh's claim or of a read's is a transaction of that work alone, no part of a write of
// the request that made it: under a caller's context that carries a commit step in each slot, as a
// keyed request's carries its mark of its key (api's markRequestKeyCommitted), each commits what
// it writes and takes neither step.
func TestTheGitHubClaimsTakeNoCommitStepOfTheirCaller(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	connections := NewGitHubConnections(database.Pool, testSigningKey)
	snippets := GitHubSnippets{Pool: database.Pool}
	principal := auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}
	expired := func(t *testing.T) { expiredConnection(t, database) }
	claimed := func(t *testing.T) {
		expiredConnection(t, database)
		githubAuthorityExec(t, database, `update github_connections set refresh_claimant = $1,
			refresh_claim_until = now() + interval '1 minute' where subject = 'alice'`, githubStepsClaimant)
	}
	var released GitHubReadClaim
	for _, write := range []struct {
		name  string
		setup func(t *testing.T)
		write func(ctx context.Context) error
		// stands answers true once what write wrote stands.
		stands string
	}{
		{name: "a refresh's claim", setup: expired,
			write: func(ctx context.Context) error {
				c, err := connections.Get(ctx, principal)
				if err != nil {
					return err
				}
				_, err = connections.Refresh(ctx, c, &heldProvider{answer: rotatedPair})
				return err
			},
			stands: `select state = 'connected' and token_generation = 4 and refresh_claimant is null from github_connections where subject = 'alice'`},
		{name: "a refresh's end", setup: claimed,
			write: func(ctx context.Context) error {
				c, err := connections.Get(ctx, principal)
				if err != nil {
					return err
				}
				_, err = connections.endRefresh(ctx, c, githubStepsClaimant, nil)
				return err
			},
			stands: `select state = 'reconnect_required' and refresh_claimant is null from github_connections where subject = 'alice'`},
		{name: "a refresh's release", setup: claimed,
			write: func(ctx context.Context) error {
				c, err := connections.Get(ctx, principal)
				if err != nil {
					return err
				}
				_, err = connections.releaseRefresh(ctx, c, githubStepsClaimant, nil)
				return err
			},
			stands: `select state = 'connected' and refresh_claimant is null from github_connections where subject = 'alice'`},
		{name: "a link flow's claim",
			setup: func(t *testing.T) {
				if err := connections.StartLink(t.Context(), "n1", "alice@example.com", principal, time.Hour); err != nil {
					t.Fatal(err)
				}
			},
			write: func(ctx context.Context) error {
				_, err := connections.ClaimLink(ctx, "n1", "alice@example.com", principal, time.Hour)
				return err
			},
			stands: `select consumed_at is not null from github_pending_links where nonce = 'n1'`},
		{name: "a read's claim",
			write: func(ctx context.Context) error {
				if _, won, err := snippets.Claim(ctx, "acme/widgets", "read-claimed"); err != nil || !won {
					return errors.Join(errors.New("the claim was not won"), err)
				}
				return nil
			},
			stands: `select lease_until > now() from github_read_claims where read_key = 'read-claimed'`},
		{name: "a read's release",
			setup: func(t *testing.T) {
				var won bool
				var err error
				if released, won, err = snippets.Claim(t.Context(), "acme/widgets", "read-released"); err != nil || !won {
					t.Fatalf("claim the read to release: %t, %v", won, err)
				}
			},
			write:  func(ctx context.Context) error { return snippets.Release(ctx, released) },
			stands: `select not exists (select 1 from github_read_claims where read_key = 'read-released')`},
	} {
		t.Run(write.name, func(t *testing.T) {
			if write.setup != nil {
				write.setup(t)
			}
			ctx, took := callerSteps(t.Context())
			if err := write.write(ctx); err != nil {
				t.Fatalf("%s: %v", write.name, err)
			}
			if ran := took(); len(ran) > 0 {
				t.Errorf("%s took its caller's commit steps %q, want none", write.name, ran)
			}
			var stands bool
			if err := database.Pool.QueryRow(t.Context(), write.stands).Scan(&stands); err != nil || !stands {
				t.Errorf("%s: what it wrote stands %t, %v; want true", write.name, stands, err)
			}
		})
	}
}
