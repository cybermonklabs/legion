package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// githubApplication names the pool of the GitHub snippet and account writes a test holds a lock
// against.
const githubApplication = "github-writes"

// The principal, the GitHub account and the repository of these tests.
const (
	githubIssuer = "https://issuer.example"
	githubRepo   = "acme/widgets"
)

var (
	githubPrincipal = auth.Principal{Issuer: githubIssuer, Subject: "alice"}
	githubReader    = githubauthority.ReaderKey{Issuer: githubIssuer, Subject: "alice", GitHubUserID: 10, ConnectionGeneration: 2, TokenGeneration: 3}
	githubSealKey   = auth.SingleSigningKey("signing-key")
)

// The sealed values the tests store as alice's tokens: the connection's pair, the access value a
// refresh writes, and the one a lost COMMIT's transaction writes. No write here opens them.
const (
	githubStoredAccess    = "gh1:access_not_a_secret"
	githubStoredRefresh   = "gh1:refresh_not_a_secret"
	githubRefreshedAccess = "gh1:refreshed_access_not_a_secret"
	githubCommittedAccess = "gh1:written_not_a_secret"
)

// githubExec runs each of statements on db's pool, failing t on the first that fails.
func githubExec(t *testing.T, db *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := db.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// githubTrue fails t unless query, with args, answers true on db's pool.
func githubTrue(t *testing.T, db *store.Store, what, query string, args ...any) {
	t.Helper()
	var holds bool
	if err := db.Pool.QueryRow(context.Background(), query, args...).Scan(&holds); err != nil || !holds {
		t.Fatalf("%s: %t, %v; want true", what, holds, err)
	}
}

// githubStore is a database of its own holding alice's GitHub connection, connected at connection
// generation 2 and token generation 3, with tokens no write here opens.
func githubStore(t *testing.T) *store.Store {
	t.Helper()
	db := store.OpenMigratedTestStoreForTest(t, store.LatestMigrationVersionForTest())
	if _, err := db.Pool.Exec(context.Background(), `insert into github_connections
		(issuer, subject, state, github_user_id, github_login, access_token, refresh_token, connection_generation, token_generation)
		values ($1, 'alice', 'connected', 10, 'alice', $2, $3, 2, 3)`, githubIssuer, githubStoredAccess, githubStoredRefresh); err != nil {
		t.Fatal(err)
	}
	return db
}

// githubWait is one write of the GitHub snippets or of a linked account beside one lock another
// writer holds against it: setup prepares the rows, hold takes the lock, tables are the tables its
// writes land in, call makes it through named, the store over the pool a witness follows, and done
// fails t unless what it wrote stands.
type githubWait struct {
	name   string
	setup  func(t *testing.T, db *store.Store)
	hold   storetest.InvocationHold
	tables []string
	call   func(ctx context.Context, named *store.Store) error
	done   func(t *testing.T, db *store.Store)
	// ownContext is a write made on a context of its own, which no end of its caller's context
	// ends (endRefresh and releaseRefresh, under githubRefreshOutcomeTimeout).
	ownContext bool
}

// The read claim of the publications: read-1, of githubRepo, taken in setup and live for the
// test.
const publicationClaim = "read-1"

// claimPublication takes publicationClaim on db and answers the publication of its read: a private
// repository, alice's proof at token generation 3, and one file, a.go at c1.
func claimPublication(t *testing.T, db *store.Store) (store.GitHubReadClaim, store.GitHubPublication) {
	t.Helper()
	var claim store.GitHubReadClaim
	if err := db.Pool.QueryRow(context.Background(), `select claimant::text, clock_timestamp() from github_read_claims where read_key = $1`,
		publicationClaim).Scan(&claim.ID, &claim.StartedAt); err != nil {
		t.Fatalf("read the publication's claim: %v", err)
	}
	claim.Key, claim.Repository = publicationClaim, githubRepo
	reader := githubReader
	return claim, store.GitHubPublication{RepositoryID: 3130,
		Decision: &githubauthority.Decision{Visibility: githubauthority.Private, DecidedAt: claim.StartedAt},
		Reader:   &reader, Proof: &githubauthority.Proof{Granted: true, MadeAt: claim.StartedAt},
		Files: []store.GitHubFile{{Commit: "c1", Path: "a.go", Content: "package a"}}}
}

// publicationSetup is the rows a publication meets: its live claim and the repository's
// generation row, alice's proof at an older token generation, which it deletes, and the file it
// writes, cached already.
func publicationSetup(t *testing.T, db *store.Store) {
	t.Helper()
	if _, won, err := (store.GitHubSnippets{Pool: db.Pool}).Claim(context.Background(), githubRepo, publicationClaim); err != nil || !won {
		t.Fatalf("claim %s: %t, %v", publicationClaim, won, err)
	}
	githubExec(t, db,
		`insert into github_reader_proofs (issuer, subject, github_user_id, connection_generation, token_generation, repository, repository_generation, granted, validated_at)
			values ('`+githubIssuer+`', 'alice', 10, 2, 2, '`+githubRepo+`', 0, true, now())`,
		fmt.Sprintf(`insert into github_snippet_files (cache_key, repository, commit_sha, path, content, undrawable, charge)
			values ('%s', '%s', 'c1', 'a.go', 'package a', false, 100)`, store.GitHubCacheKey(githubRepo, "c1", "a.go"), githubRepo))
}

// githubCaller is wait's call, or where it names none the publication of publicationClaim's read,
// whose claim it reads on db before the call.
func githubCaller(t *testing.T, wait githubWait, db *store.Store) func(ctx context.Context, named *store.Store) error {
	t.Helper()
	if wait.call != nil {
		return wait.call
	}
	claim, result := claimPublication(t, db)
	return func(ctx context.Context, named *store.Store) error {
		published, err := (store.GitHubSnippets{Pool: named.Pool}).Publish(ctx, claim, result)
		if err == nil && !published {
			err = errors.New("the publication answered false")
		}
		return err
	}
}

// requirePublished fails t unless the publication stands: its claim released, alice's proof at
// token generation 3 alone, and the file cached.
func requirePublished(t *testing.T, db *store.Store) {
	t.Helper()
	githubTrue(t, db, "the publication stands", `select
		not exists (select 1 from github_read_claims where read_key = '`+publicationClaim+`')
		and (select array_agg(token_generation) from github_reader_proofs where subject = 'alice') = '{3}'
		and exists (select 1 from github_snippet_files where commit_sha = 'c1' and path = 'a.go')`)
}

// githubRows is the hold of what statements lock in a transaction of the holder's.
func githubRows(statements ...string) storetest.InvocationHold {
	return storetest.InvocationRows(statements...)
}

// publicationTables are the tables a publication writes.
var publicationTables = []string{"github_read_claims", "github_repository_generations", "github_reader_proofs", "github_snippet_files"}

// githubWaits are the writes whose waits for another process's lock the GitHub snippet and
// account link work moves out of its transactions, each beside each lock another writer holds.
func githubWaits() []githubWait {
	publication := func(name string, hold storetest.InvocationHold) githubWait {
		return githubWait{name: "publication beside " + name, setup: publicationSetup, hold: hold, tables: publicationTables, done: requirePublished}
	}
	return []githubWait{
		publication("the cache's lock", storetest.InvocationKey(`hashtext('dispatch-github-snippet-cache'), 0`)),
		publication("its claim's row", githubRows(`select 1 from github_read_claims where read_key = '`+publicationClaim+`' for update`)),
		publication("the generation row", githubRows(`select 1 from github_repository_generations where repository = '`+githubRepo+`' for update`)),
		publication("the reader's connection row", githubRows(`select 1 from github_connections where subject = 'alice' for update`)),
		publication("an older proof's row", githubRows(`select 1 from github_reader_proofs where subject = 'alice' and token_generation = 2 for update`)),
		publication("the file's row", githubRows(`select 1 from github_snippet_files where commit_sha = 'c1' for update`)),
		{name: "claim beside a lapsed claim's row", tables: []string{"github_read_claims"},
			setup: func(t *testing.T, db *store.Store) {
				githubExec(t, db, `insert into github_repository_generations (repository) values ('`+githubRepo+`')`,
					`insert into github_read_claims (read_key, repository, claimant, lease_until)
						values ('read-2', '`+githubRepo+`', gen_random_uuid(), now() - interval '1 minute')`)
			},
			hold: githubRows(`select 1 from github_read_claims where read_key = 'read-2' for update`),
			call: claimRead2,
			done: func(t *testing.T, db *store.Store) {
				githubTrue(t, db, "the claim replaced the lapsed one", `select lease_until > now() from github_read_claims where read_key = 'read-2'`)
			}},
		{name: "claim beside another claim's insert of the generation row", tables: []string{"github_repository_generations", "github_read_claims"},
			hold: githubRows(`insert into github_repository_generations (repository) values ('` + githubRepo + `')`),
			call: claimRead2,
			done: func(t *testing.T, db *store.Store) {
				githubTrue(t, db, "the claim and its generation row stand", `select exists (select 1 from github_read_claims where read_key = 'read-2')
					and exists (select 1 from github_repository_generations where repository = '`+githubRepo+`')`)
			}},
		{name: "release beside a replacing claim", tables: []string{"github_read_claims"},
			setup: publicationSetup,
			hold:  githubRows(`select 1 from github_read_claims where read_key = '` + publicationClaim + `' for update`),
			call: func(ctx context.Context, named *store.Store) error {
				claim := store.GitHubReadClaim{Key: publicationClaim, Repository: githubRepo}
				if err := named.Pool.QueryRow(ctx, `select claimant::text from github_read_claims where read_key = $1`, publicationClaim).Scan(&claim.ID); err != nil {
					return err
				}
				return (store.GitHubSnippets{Pool: named.Pool}).Release(ctx, claim)
			},
			done: func(t *testing.T, db *store.Store) {
				githubTrue(t, db, "the claim is released", `select not exists (select 1 from github_read_claims where read_key = '`+publicationClaim+`')`)
			}},
		{name: "link start beside a lapsed flow's row", tables: []string{"github_pending_links"},
			setup: func(t *testing.T, db *store.Store) {
				githubExec(t, db, `insert into github_pending_links (nonce, person, issuer, subject, connection_generation, created_at)
					values ('lapsed', 'alice@example.com', '`+githubIssuer+`', 'alice', 2, now() - interval '1 day')`)
			},
			hold: githubRows(`select 1 from github_pending_links where nonce = 'lapsed' for update`),
			call: func(ctx context.Context, named *store.Store) error {
				return store.NewGitHubConnections(named.Pool, githubSealKey).StartLink(ctx, "n2", "alice@example.com", githubPrincipal, time.Hour)
			},
			done: func(t *testing.T, db *store.Store) {
				githubTrue(t, db, "the lapsed flow is gone and the new one recorded", `select
					not exists (select 1 from github_pending_links where nonce = 'lapsed')
					and exists (select 1 from github_pending_links where nonce = 'n2')`)
			}},
		{name: "link claim beside the flow's row", tables: []string{"github_pending_links"},
			setup: pendingLink(false),
			hold:  githubRows(`select 1 from github_pending_links where nonce = 'n1' for update`),
			call: func(ctx context.Context, named *store.Store) error {
				_, err := store.NewGitHubConnections(named.Pool, githubSealKey).ClaimLink(ctx, "n1", "alice@example.com", githubPrincipal, time.Hour)
				return err
			},
			done: func(t *testing.T, db *store.Store) {
				githubTrue(t, db, "the flow is claimed", `select consumed_at is not null from github_pending_links where nonce = 'n1'`)
			}},
		completion("the flow's row", githubRows(`select 1 from github_pending_links where nonce = 'n1' for update`)),
		completion("the connection's row", githubRows(`select 1 from github_connections where subject = 'alice' for update`)),
		{name: "unlink beside the connection's row", tables: []string{"github_connections"},
			hold: githubRows(`select 1 from github_connections where subject = 'alice' for update`),
			call: func(ctx context.Context, named *store.Store) error {
				_, err := store.NewGitHubConnections(named.Pool, githubSealKey).Unlink(ctx, githubPrincipal, nil)
				return err
			},
			done: func(t *testing.T, db *store.Store) {
				githubTrue(t, db, "the connection is unlinked", `select state = 'unlinked' from github_connections where subject = 'alice'`)
			}},
		{name: "refresh claim beside the connection's row", tables: []string{"github_connections"},
			hold: githubRows(`select 1 from github_connections where subject = 'alice' for update`),
			call: func(ctx context.Context, named *store.Store) error {
				connections := store.NewGitHubConnections(named.Pool, githubSealKey)
				c, err := connections.Get(ctx, githubPrincipal)
				if err != nil {
					return err
				}
				// The refresh token here opens under no key, so the claimed refresh ends the
				// connection (endRefresh) without asking GitHub.
				_, err = connections.Refresh(ctx, c, nil)
				if errors.Is(err, context.Canceled) {
					return err
				}
				return nil
			},
			done: func(t *testing.T, db *store.Store) {
				githubTrue(t, db, "the refresh ended the connection", `select state = 'reconnect_required' and refresh_claimant is null from github_connections where subject = 'alice'`)
			}},
		refreshOutcome("its write", false, func(ctx context.Context, c *store.GitHubConnections, claimed store.GitHubConnection) error {
			wrote, err := c.WriteRefreshForTest(ctx, claimed, refreshClaimant, githubRefreshedAccess, githuboauth.Tokens{})
			if err == nil && !wrote {
				err = errors.New("the refresh's write answered false")
			}
			return err
		}, `access_token = $1 and token_generation = 4`, githubRefreshedAccess),
		refreshOutcome("its end", true, func(ctx context.Context, c *store.GitHubConnections, claimed store.GitHubConnection) error {
			_, err := c.EndRefreshForTest(ctx, claimed, refreshClaimant, nil)
			return err
		}, `state = 'reconnect_required'`),
		refreshOutcome("its release", true, func(ctx context.Context, c *store.GitHubConnections, claimed store.GitHubConnection) error {
			_, err := c.ReleaseRefreshForTest(ctx, claimed, refreshClaimant, nil)
			return err
		}, `state = 'connected' and refresh_claimant is null`),
	}
}

// claimRead2 claims read-2 of githubRepo through named.
func claimRead2(ctx context.Context, named *store.Store) error {
	_, won, err := (store.GitHubSnippets{Pool: named.Pool}).Claim(ctx, githubRepo, "read-2")
	if err == nil && !won {
		err = errors.New("the claim answered false")
	}
	return err
}

// pendingLink is setup of alice's flow n1, started at connection generation 2, claimed where
// claimed says so.
func pendingLink(claimed bool) func(t *testing.T, db *store.Store) {
	return func(t *testing.T, db *store.Store) {
		t.Helper()
		consumed := "null"
		if claimed {
			consumed = "now()"
		}
		githubExec(t, db, `insert into github_pending_links (nonce, person, issuer, subject, connection_generation, consumed_at)
			values ('n1', 'alice@example.com', '`+githubIssuer+`', 'alice', 2, `+consumed+`)`)
	}
}

// completion is a relink's completion of alice's claimed flow n1 beside hold.
func completion(name string, hold storetest.InvocationHold) githubWait {
	return githubWait{name: "link completion beside " + name, setup: pendingLink(true), hold: hold,
		tables: []string{"github_pending_links", "github_connections"},
		call: func(ctx context.Context, named *store.Store) error {
			claim := store.GitHubLinkClaim{Nonce: "n1", Principal: githubPrincipal, ConnectionGeneration: 2, ClaimedAt: time.Now()}
			return store.NewGitHubConnections(named.Pool, githubSealKey).CompleteLink(ctx, claim,
				githuboauth.User{ID: 10, Login: "alice"}, githuboauth.Tokens{AccessToken: "throwaway_access_not_a_secret", RefreshToken: "throwaway_refresh_not_a_secret"}, nil)
		},
		done: func(t *testing.T, db *store.Store) {
			githubTrue(t, db, "the relink wrote the connection and ended the flow", `select connection_generation = 3
				and not exists (select 1 from github_pending_links where nonce = 'n1') from github_connections where subject = 'alice'`)
		}}
}

// refreshClaimant is the refresh claim the outcome writes are made under.
const refreshClaimant = "3f9c1a4e-7d1b-4b3a-9d55-2c8f6e1b7a10"

// refreshOutcome is a write of a refresh's outcome under refreshClaimant's claim on alice's
// connection beside a transaction that holds the connection's row (githubWait.ownContext for
// ownContext); stands is what the row holds once it has written.
func refreshOutcome(name string, ownContext bool, write func(ctx context.Context, c *store.GitHubConnections, claimed store.GitHubConnection) error, stands string, standsArgs ...any) githubWait {
	return githubWait{name: "refresh's outcome, " + name + ", beside the connection's row", tables: []string{"github_connections"}, ownContext: ownContext,
		setup: func(t *testing.T, db *store.Store) {
			githubExec(t, db, `update github_connections set refresh_claimant = '`+refreshClaimant+`', refresh_claim_until = now() + interval '1 minute' where subject = 'alice'`)
		},
		hold: githubRows(`select 1 from github_connections where subject = 'alice' for update`),
		call: func(ctx context.Context, named *store.Store) error {
			claimed := store.GitHubConnection{ReaderKey: githubReader, State: store.GitHubConnected, Now: time.Now()}
			return write(ctx, store.NewGitHubConnections(named.Pool, githubSealKey), claimed)
		},
		done: func(t *testing.T, db *store.Store) {
			githubTrue(t, db, "the refresh's outcome stands", `select `+stands+` from github_connections where subject = 'alice'`, standsArgs...)
		}}
}

// githubCase is the database of wait, its rows prepared, and the store a witness follows.
func githubCase(t *testing.T, wait githubWait) (*store.Store, *store.Store) {
	t.Helper()
	db := githubStore(t)
	if wait.setup != nil {
		wait.setup(t, db)
	}
	return db, storetest.InvocationStore(t, db, githubApplication)
}

// Each write of the GitHub snippets and of a linked account, beside each lock another writer
// holds against it for 6 s, waits for it before its transaction begins or outside it (Verification
// v30, a moved lock wait's head test): from before the wait until the write commits, every
// transaction of it ends within 5 s, its bounded tries included; no transaction that waited is one
// that wrote; each that wrote began after the holder let go; and what it writes stands.
func TestTheGitHubWritesWaitForTheirLocksOutsideTheirTransactions(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	for _, wait := range githubWaits() {
		t.Run(wait.name, func(t *testing.T) {
			db, named := githubCase(t, wait)
			call := githubCaller(t, wait, db)
			storetest.RecordInvocationWrites(t, db, wait.tables...)
			err, invocation := storetest.WitnessInvocation(t, db, githubApplication, wait.hold, func(ctx context.Context) error {
				return call(ctx, named)
			})
			if err != nil {
				t.Fatalf("the write: %v", err)
			}
			invocation.RequireMovedWait(t)
			wait.done(t, db)
		})
	}
}

// Each of those writes whose context ends while it waits behind each lock answers the
// cancellation, leaves no transaction open and no lock held, and writes once the holder let go.
// A write on a context of its own (githubWait.ownContext) is one a refresh must record even for a
// request that stopped waiting: under its caller's ended context it still waits outside its
// transaction and writes once the holder let go.
func TestTheGitHubWritesCancelledInTheirWaitsLeaveNothing(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	for _, wait := range githubWaits() {
		t.Run(wait.name, func(t *testing.T) {
			db, named := githubCase(t, wait)
			call := githubCaller(t, wait, db)
			if wait.ownContext {
				storetest.RecordInvocationWrites(t, db, wait.tables...)
				err, invocation := storetest.WitnessInvocation(t, db, githubApplication, wait.hold, func(ctx context.Context) error {
					ended, cancel := context.WithCancel(ctx)
					cancel()
					return call(ended, named)
				})
				if err != nil {
					t.Fatalf("the write under an ended context: %v", err)
				}
				invocation.RequireMovedWait(t)
				wait.done(t, db)
				return
			}
			storetest.CancelledInvocation(t, db, githubApplication, wait.hold, func(ctx context.Context) error {
				return call(ctx, named)
			})
			if err := call(context.Background(), db); err != nil {
				t.Fatalf("the write once the holder let go: %v", err)
			}
			wait.done(t, db)
		})
	}
}

// A cache hit of a file, beside a publication's transaction that holds the file's row for 6 s,
// waits for nothing: it answers the file before the holder lets go, every transaction of it ends
// within 5 s, and it writes nothing; once the holder has let go, the next hit marks the file read.
func TestAGitHubCacheHitAnswersAtOnceBesideAHeldFileRow(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	db := githubStore(t)
	publicationSetup(t, db)
	githubExec(t, db, `update github_snippet_files set used_at = '2026-01-01T00:00:00Z'`)
	storetest.RecordInvocationWrites(t, db, "github_snippet_files")
	named := storetest.InvocationStore(t, db, githubApplication)
	type hit struct {
		file store.GitHubFile
		held bool
		err  error
	}
	got, invocation := storetest.WitnessInvocation(t, db, githubApplication,
		githubRows(`select 1 from github_snippet_files where commit_sha = 'c1' for update`), func(ctx context.Context) hit {
			file, held, err := (store.GitHubSnippets{Pool: named.Pool}).File(ctx, githubRepo, "c1", "a.go")
			return hit{file, held, err}
		})
	if got.err != nil || !got.held || got.file.Content != "package a" {
		t.Fatalf("the hit beside the held row = %+v; want the file", got)
	}
	invocation.RequireNoWait(t)
	if _, held, err := (store.GitHubSnippets{Pool: db.Pool}).File(context.Background(), githubRepo, "c1", "a.go"); err != nil || !held {
		t.Fatalf("the hit once the holder let go: %t, %v", held, err)
	}
	githubTrue(t, db, "the hit marked the file read", `select used_at > '2026-01-01T00:00:00Z' from github_snippet_files where commit_sha = 'c1'`)
}

// commitInFlight is a transaction of the holder's that writes, with statement and args, as a
// completion or a refresh whose COMMIT answer was lost writes, and then commits where it lets go.
func commitInFlight(statement string, args ...any) storetest.InvocationHold {
	return storetest.InvocationHold{
		Hold: func(ctx context.Context, conn *pgx.Conn) error {
			if _, err := conn.Exec(ctx, "begin"); err != nil {
				return err
			}
			if _, err := conn.Exec(ctx, statement, args...); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
			return nil
		},
		Release: `commit`,
	}
}

// The reads that settle a lost COMMIT of a link's completion and of a refresh's write, beside the
// transaction of that write, open for 6 s and then committed, wait for it outside any transaction
// of theirs (Verification v30's read witness): every transaction of the read ends within 5 s, its
// bounded tries included; it was seen waiting and answered only once the write's transaction had
// ended; and its answer is the write's committed outcome, which it reads after that end.
func TestTheGitHubOutcomeReadsWaitForTheWriteOutsideTheirTransactions(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	for _, read := range []struct {
		name  string
		setup func(t *testing.T, db *store.Store)
		write storetest.InvocationHold
		call  func(ctx context.Context, c *store.GitHubConnections) (bool, error)
	}{
		{"the completion's outcome", pendingLink(true), commitInFlight(
			`with taken as (delete from github_pending_links where nonce = 'n1')
			update github_connections set access_token = $1, connection_generation = 3 where subject = 'alice'`, githubCommittedAccess),
			func(ctx context.Context, c *store.GitHubConnections) (bool, error) {
				return c.CompletionStandsForTest(ctx, store.GitHubLinkClaim{Nonce: "n1", Principal: githubPrincipal, ConnectionGeneration: 2}, githubCommittedAccess)
			}},
		{"the refresh's outcome", nil, commitInFlight(
			`update github_connections set access_token = $1, token_generation = 4 where subject = 'alice'`, githubCommittedAccess),
			func(ctx context.Context, c *store.GitHubConnections) (bool, error) {
				return c.RefreshStandsForTest(ctx, githubPrincipal, githubCommittedAccess)
			}},
	} {
		t.Run(read.name, func(t *testing.T) {
			db := githubStore(t)
			if read.setup != nil {
				read.setup(t, db)
			}
			storetest.RecordInvocationWrites(t, db, "github_connections", "github_pending_links")
			named := storetest.InvocationStore(t, db, githubApplication)
			type outcome struct {
				stands bool
				err    error
			}
			got, invocation := storetest.WitnessInvocation(t, db, githubApplication, read.write, func(ctx context.Context) outcome {
				stands, err := read.call(ctx, store.NewGitHubConnections(named.Pool, githubSealKey))
				return outcome{stands, err}
			})
			t.Logf("%s", invocation)
			if got.err != nil || !got.stands {
				t.Errorf("the read answered %t, %v; want the committed write standing", got.stands, got.err)
			}
			switch {
			case invocation.Problem != "" || invocation.Longest >= 5*time.Second:
				t.Errorf("a transaction of the read was open %v (%q), want under 5 s", invocation.Longest, invocation.Problem)
			case len(invocation.Waiting) == 0:
				t.Errorf("no sample saw the read wait for the write's transaction")
			case invocation.Answered:
				t.Errorf("the read answered before the write's transaction ended")
			}
		})
	}
}
