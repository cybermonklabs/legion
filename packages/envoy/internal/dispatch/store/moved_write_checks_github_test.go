package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func init() {
	movedWriteChecks = append(movedWriteChecks,
		movedWriteCheck{"relay/R46", refreshClaimCheck},
		movedWriteCheck{"relay/R47", refreshWriteCheck},
		movedWriteCheck{"relay/R48", refreshStandsCheck},
		movedWriteCheck{"relay/R49", refreshEndCheck},
		movedWriteCheck{"relay/R50", refreshReleaseCheck},
		movedWriteCheck{"relay/R51", linkStartCheck},
		movedWriteCheck{"relay/R52", linkClaimCheck},
		movedWriteCheck{"relay/R53", linkCompletionCheck},
		movedWriteCheck{"relay/R54", completionStandsCheck},
		movedWriteCheck{"relay/R55", snippetClaimCheck},
		movedWriteCheck{"relay/R56", snippetReleaseCheck},
		movedWriteCheck{"relay/R58", publicationCheck},
	)
}

// heldConnection is the lock of alice's connection row, which a link, an unlink, a refresh, an
// authority event or a publication holds.
var heldConnection = heldRow(`select 1 from github_connections where subject = 'alice' for update`)

// unlinking is alice's unlink in the holder's transaction: her flows deleted, her connection ended
// at the next connection generation.
var unlinking = changing(`with flows as (delete from github_pending_links where subject = 'alice')
	update github_connections set state = 'unlinked', github_user_id = null, github_login = null,
	access_token = null, refresh_token = null, access_expires_at = null, refresh_expires_at = null,
	refresh_claimant = null, refresh_claim_until = null,
	connection_generation = connection_generation + 1, updated_at = clock_timestamp()
	where subject = 'alice'`)

// githubAnswer is a one-value read of db's pool as a case's answer names it.
func githubAnswer(ctx context.Context, db *store.Store, name, query string, args ...any) string {
	var value any
	if err := db.Pool.QueryRow(ctx, query, args...).Scan(&value); err != nil {
		return name + "=" + storetest.CheckErr(err)
	}
	return fmt.Sprintf("%s=%v", name, value)
}

// claimedRefresh is a database whose alice's connection is claimed for a refresh by
// refreshClaimant, and that claim as its outcome writes take it.
func claimedRefresh(t *testing.T) (*store.Store, store.GitHubConnection) {
	t.Helper()
	db := githubStore(t)
	githubExec(t, db, `update github_connections set refresh_claimant = '`+refreshClaimant+`', refresh_claim_until = now() + interval '1 minute' where subject = 'alice'`)
	return db, store.GitHubConnection{ReaderKey: githubReader, State: store.GitHubConnected, Now: time.Now()}
}

// refreshClaimCheck: the claim of alice's refresh waits for her connection row, whose holder,
// another process's refresh, writes the next token generation meanwhile. The claim's update keeps
// its check of the token generation it read, so it claims nothing and answers the connection as
// the other refresh left it.
func refreshClaimCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := githubStore(t)
	connections := store.NewGitHubConnections(db.Pool, githubSealKey)
	c, err := connections.Get(t.Context(), githubPrincipal)
	if err != nil {
		t.Fatalf("read alice's connection: %v", err)
	}
	return db, storetest.CheckCase{
		Row:  "relay/R46",
		Form: "RunHolding",
		Lock: heldConnection,
		Write: func(ctx context.Context) string {
			next, err := connections.Refresh(ctx, c, nil)
			return fmt.Sprintf("err=%s state=%s token_generation=%d", storetest.CheckErr(err), next.State, next.TokenGeneration)
		},
		Change: changing(`update github_connections set access_token = $1, token_generation = token_generation + 1 where subject = 'alice'`, githubRefreshedAccess),
		Want:   "err=nil state=connected token_generation=4",
	}
}

// refreshWriteCheck: the write of a refreshed pair under refreshClaimant's claim waits for alice's
// connection row, whose holder unlinks her meanwhile. The write keeps its check that the claim
// stands on a connected row and writes nothing.
func refreshWriteCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, claimed := claimedRefresh(t)
	return db, storetest.CheckCase{
		Row:  "relay/R47",
		Form: "RunHolding",
		Lock: heldConnection,
		Write: func(ctx context.Context) string {
			wrote, err := store.NewGitHubConnections(db.Pool, githubSealKey).WriteRefreshForTest(ctx, claimed, refreshClaimant, githubRefreshedAccess, githuboauth.Tokens{})
			return fmt.Sprintf("wrote=%t err=%s %s", wrote, storetest.CheckErr(err), aliceConnection(ctx, db))
		},
		Change: unlinking,
		Want:   "wrote=false err=nil state=unlinked generation=3",
	}
}

// refreshStandsCheck: the read that settles a refresh's lost COMMIT waits for alice's connection
// row, whose holder is that refresh's transaction, which commits its token meanwhile. The read,
// made after the row is let go, finds the token it wrote.
func refreshStandsCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := githubStore(t)
	return db, storetest.CheckCase{
		Row:  "relay/R48",
		Form: "RunHolding",
		Lock: heldConnection,
		Write: func(ctx context.Context) string {
			stands, err := store.NewGitHubConnections(db.Pool, githubSealKey).RefreshStandsForTest(ctx, githubPrincipal, githubCommittedAccess)
			return fmt.Sprintf("stands=%t err=%s", stands, storetest.CheckErr(err))
		},
		Change: changing(`update github_connections set access_token = $1, token_generation = 4 where subject = 'alice'`, githubCommittedAccess),
		Want:   "stands=true err=nil",
	}
}

// refreshEndCheck: a refresh's end, which makes the connection reconnect_required under
// refreshClaimant's claim, waits for alice's connection row, whose holder unlinks her meanwhile.
// The end keeps its check that the claim stands on a connected row and changes nothing.
func refreshEndCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, claimed := claimedRefresh(t)
	return db, storetest.CheckCase{
		Row:  "relay/R49",
		Form: "RunHolding",
		Lock: heldConnection,
		Write: func(ctx context.Context) string {
			_, err := store.NewGitHubConnections(db.Pool, githubSealKey).EndRefreshForTest(ctx, claimed, refreshClaimant, nil)
			return "err=" + storetest.CheckErr(err) + " " + aliceConnection(ctx, db)
		},
		Change: unlinking,
		Want:   "err=nil state=unlinked generation=3",
	}
}

// refreshReleaseCheck: the release of refreshClaimant's claim waits for alice's connection row,
// whose holder, another process, takes the claim over once it lapsed meanwhile. The release keeps
// its check of its own claimant and leaves the other process's claim.
func refreshReleaseCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, claimed := claimedRefresh(t)
	const other = "7c1e2d3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f"
	return db, storetest.CheckCase{
		Row:  "relay/R50",
		Form: "RunHolding",
		Lock: heldConnection,
		Write: func(ctx context.Context) string {
			_, err := store.NewGitHubConnections(db.Pool, githubSealKey).ReleaseRefreshForTest(ctx, claimed, refreshClaimant, nil)
			return "err=" + storetest.CheckErr(err) + " " +
				githubAnswer(ctx, db, "claimant", `select coalesce(refresh_claimant::text, 'none') from github_connections where subject = 'alice'`)
		},
		Change: changing(`update github_connections set refresh_claimant = $1, refresh_claim_until = now() + interval '1 minute' where subject = 'alice'`, other),
		Want:   "err=nil claimant=" + other,
	}
}

// linkStartCheck: alice's link start waits for her lapsed flow's row, whose holder unlinks her
// meanwhile, which deletes her flows and moves her connection generation. The start reads the
// generation in its insert, made after the row is let go, and records the flow at the moved one.
func linkStartCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := githubStore(t)
	githubExec(t, db, `insert into github_pending_links (nonce, person, issuer, subject, connection_generation, created_at)
		values ('lapsed', 'alice@example.com', '`+githubIssuer+`', 'alice', 2, now() - interval '1 day')`)
	return db, storetest.CheckCase{
		Row:  "relay/R51",
		Form: "RunHolding",
		Lock: heldRow(`select 1 from github_pending_links where nonce = 'lapsed' for update`),
		Write: func(ctx context.Context) string {
			err := store.NewGitHubConnections(db.Pool, githubSealKey).StartLink(ctx, "n2", "alice@example.com", githubPrincipal, time.Hour)
			return "err=" + storetest.CheckErr(err) + " " +
				githubAnswer(ctx, db, "flows", `select string_agg(nonce || '@' || connection_generation, ',' order by nonce) from github_pending_links`)
		},
		Change: unlinking,
		Want:   "err=nil flows=n2@3",
	}
}

// linkClaimCheck: a completion's claim of alice's flow n1 waits for the flow's row, whose holder,
// another completion of the same flow, claims it meanwhile. The claim keeps its `consumed_at is
// null` check and answers that the flow is not pending.
func linkClaimCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := githubStore(t)
	pendingLink(false)(t, db)
	return db, storetest.CheckCase{
		Row:  "relay/R52",
		Form: "RunHolding",
		Lock: heldRow(`select 1 from github_pending_links where nonce = 'n1' for update`),
		Write: func(ctx context.Context) string {
			_, err := store.NewGitHubConnections(db.Pool, githubSealKey).ClaimLink(ctx, "n1", "alice@example.com", githubPrincipal, time.Hour)
			return "err=" + storetest.CheckErr(err)
		},
		Change: changing(`update github_pending_links set consumed_at = now() where nonce = 'n1'`),
		Want:   "err=" + store.ErrGitHubLinkNotPending.Error(),
	}
}

// linkCompletionCheck: a relink's completion of alice's claimed flow n1, started at connection
// generation 2, waits for her connection row, whose holder, another completion, moves the
// generation meanwhile. The completion's write keeps its generation check, links nothing and
// leaves the flow.
func linkCompletionCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := githubStore(t)
	pendingLink(true)(t, db)
	return db, storetest.CheckCase{
		Row:  "relay/R53",
		Form: "RunHolding",
		Lock: heldConnection,
		Write: func(ctx context.Context) string {
			claim := store.GitHubLinkClaim{Nonce: "n1", Principal: githubPrincipal, ConnectionGeneration: 2, ClaimedAt: time.Now()}
			err := store.NewGitHubConnections(db.Pool, githubSealKey).CompleteLink(ctx, claim, githuboauth.User{ID: 10, Login: "alice"},
				githuboauth.Tokens{AccessToken: "throwaway_access_not_a_secret", RefreshToken: "throwaway_refresh_not_a_secret"}, nil)
			return "err=" + storetest.CheckErr(err) + " " + aliceConnection(ctx, db) + " " +
				githubAnswer(ctx, db, "flows", `select count(*) from github_pending_links where nonce = 'n1'`)
		},
		Change: changing(`update github_connections set connection_generation = 3 where subject = 'alice'`),
		Want:   "err=" + store.ErrGitHubLinkEnded.Error() + " state=connected generation=3 flows=1",
	}
}

// completionStandsCheck: the read that settles a completion's lost COMMIT waits for its flow's
// row, whose holder is that completion's transaction, which deletes the flow and commits the
// connection meanwhile. The read, made after the row is let go, finds the completion's token at
// the next generation.
func completionStandsCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := githubStore(t)
	pendingLink(true)(t, db)
	return db, storetest.CheckCase{
		Row:  "relay/R54",
		Form: "RunHolding",
		Lock: heldRow(`select 1 from github_pending_links where nonce = 'n1' for update`),
		Write: func(ctx context.Context) string {
			stands, err := store.NewGitHubConnections(db.Pool, githubSealKey).CompletionStandsForTest(ctx,
				store.GitHubLinkClaim{Nonce: "n1", Principal: githubPrincipal, ConnectionGeneration: 2}, githubCommittedAccess)
			return fmt.Sprintf("stands=%t err=%s", stands, storetest.CheckErr(err))
		},
		Change: changing(`with taken as (delete from github_pending_links where nonce = 'n1')
			update github_connections set access_token = $1, connection_generation = 3 where subject = 'alice'`, githubCommittedAccess),
		Want: "stands=true err=nil",
	}
}

// snippetClaimCheck: a claim of read-2, whose last claim lapsed, waits for that claim's row, whose
// holder, another process's claim, replaces it with a live one meanwhile. The claim's upsert keeps
// its lapsed-lease check and wins nothing.
func snippetClaimCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := githubStore(t)
	githubExec(t, db, `insert into github_repository_generations (repository) values ('`+githubRepo+`')`,
		`insert into github_read_claims (read_key, repository, claimant, lease_until)
			values ('read-2', '`+githubRepo+`', gen_random_uuid(), now() - interval '1 minute')`)
	return db, storetest.CheckCase{
		Row:  "relay/R55",
		Form: "RunHolding",
		Lock: heldRow(`select 1 from github_read_claims where read_key = 'read-2' for update`),
		Write: func(ctx context.Context) string {
			_, won, err := (store.GitHubSnippets{Pool: db.Pool}).Claim(ctx, githubRepo, "read-2")
			return fmt.Sprintf("won=%t err=%s", won, storetest.CheckErr(err))
		},
		Change: changing(`update github_read_claims set claimant = gen_random_uuid(), lease_until = now() + interval '1 minute' where read_key = 'read-2'`),
		Want:   "won=false err=nil",
	}
}

// snippetReleaseCheck: the release of read-1's claim waits for the claim's row, whose holder,
// another process's claim, replaces it meanwhile. The delete keeps its check of its own claimant
// and leaves the replacing claim.
func snippetReleaseCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := githubStore(t)
	publicationSetup(t, db)
	claim, _ := claimPublication(t, db)
	return db, storetest.CheckCase{
		Row:  "relay/R56",
		Form: "RunHolding",
		Lock: heldRow(`select 1 from github_read_claims where read_key = $1 for update`, publicationClaim),
		Write: func(ctx context.Context) string {
			err := (store.GitHubSnippets{Pool: db.Pool}).Release(ctx, claim)
			return "err=" + storetest.CheckErr(err) + " " +
				githubAnswer(ctx, db, "claims", `select count(*) from github_read_claims where read_key = $1`, publicationClaim)
		},
		Change: changing(`update github_read_claims set claimant = gen_random_uuid() where read_key = $1`, publicationClaim),
		Want:   "err=nil claims=1",
	}
}

// publicationCheck: the publication of read-1's result, made at repository generation 0, waits for
// the snippet cache's lock, whose holder, an authority event, moves the repository's generation
// meanwhile. The publication reads the generation under its rows' locks, finds it moved and
// records no proof, while it caches the file and releases its claim.
func publicationCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := githubStore(t)
	publicationSetup(t, db)
	claim, result := claimPublication(t, db)
	return db, storetest.CheckCase{
		Row:  "relay/R58",
		Form: "RunHolding",
		Lock: storetest.HeldKey(store.GitHubSnippetCacheKey()),
		Write: func(ctx context.Context) string {
			published, err := (store.GitHubSnippets{Pool: db.Pool}).Publish(ctx, claim, result)
			return fmt.Sprintf("published=%t err=%s %s", published, storetest.CheckErr(err),
				githubAnswer(ctx, db, "proofs", `select string_agg(token_generation::text, ',') from github_reader_proofs where subject = 'alice'`))
		},
		Change: changing(`update github_repository_generations set generation = generation + 1 where repository = $1`, githubRepo),
		Want:   "published=true err=nil proofs=2",
	}
}
