package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
)

// GitHubSnippets is the shared byte cache, authority records and finite read leases. No method
// calls GitHub. A claimant releases its database connection before it starts HTTP.
type GitHubSnippets struct{ Pool *Pool }

// The bounds of the snippet's caches. Each process keeps hot copies of the files and of the
// answers of links at a branch or a tag (the api package's gitHubSnippetFiles), and
// github_snippet_files and github_snippet_refs keep the copies every process shares; each bound
// holds for both.
const (
	// GitHubSnippetFilesBytes bounds what the kept files are charged together: in each process, and
	// in github_snippet_files. Each is charged its bytes, its key's and GitHubSnippetEntryBytes; the
	// least recently read leaves first. A file is at most notes.MaxFileSize, 1 MiB, so at least 32
	// of the largest files fit, and a few hundred of the tens of kilobytes a source file usually
	// holds.
	GitHubSnippetFilesBytes = 32 << 20
	// GitHubSnippetUndrawableBytes bounds the keys of the paths kept as holding no lines to draw at
	// their commit, each charged its key's bytes and GitHubSnippetEntryBytes: some two thousand.
	GitHubSnippetUndrawableBytes = 256 << 10
	// GitHubSnippetEntryBytes is what one kept entry is charged beside its key and its bytes: in a
	// process, the cache's list element, its entry and its map slot; in github_snippet_files, the
	// row's hashed key and its other columns.
	GitHubSnippetEntryBytes = 128
	// GitHubSnippetBranchFresh is how long the commit and path a link at a branch or a tag was read
	// at stand for that link: fifteen seconds, as long as the GitHub proxy takes a pull request's
	// answer as fresh (githubapi's proxyFreshWindow). Draws within the window reuse the resolved
	// commit even after the shared read finishes. The first draw after the window resolves the
	// branch again.
	GitHubSnippetBranchFresh = 15 * time.Second
	// GitHubSnippetBranchesMax bounds the answers kept of links at a branch or a tag: a key, a
	// commit, a path and a time each. The limit counts entries, not bytes. At capacity, a process
	// first drops every expired answer, then one fresh answer if needed; github_snippet_refs keeps
	// the most recently resolved. Evicting a fresh answer costs that link one more read.
	GitHubSnippetBranchesMax = 4096
)

// The bounds of one shared read of GitHub: how long the read runs in its process, and how long its
// claim keeps every other process from starting the same read.
const (
	// GitHubSnippetReadTimeout ends a shared read whatever its waiters do, since no one waiter's
	// cancellation ends it: thirty seconds, the web app's request deadline, past the client's own
	// bound on each GitHub call (githubapp.RequestTimeout), as the GitHub proxy's shared reads end
	// (githubapi's proxySharedReadTimeout).
	GitHubSnippetReadTimeout = 30 * time.Second
	// gitHubSnippetClaimLease is how long a read claim holds its key (github_read_claims'
	// lease_until): GitHubSnippetReadTimeout and five seconds more. A claim is taken inside the
	// shared read it is for, so its Publish checks the lease before that read's timeout ends; the
	// five seconds are a margin for the trips to the database. So a live read's claim never lapses,
	// and no other process starts the same read beside it.
	gitHubSnippetClaimLease = GitHubSnippetReadTimeout + 5*time.Second
)

// GitHubAuthority contains current durable evidence. Now is the database's clock.
type GitHubAuthority struct {
	githubauthority.State
	RepositoryID int64
}

// Authority reads the current generation, visibility and the exact reader's proof in one snapshot.
func (s GitHubSnippets) Authority(ctx context.Context, repository string, reader githubauthority.Reader) (GitHubAuthority, error) {
	var a GitHubAuthority
	a.Reader = reader
	var visibility *string
	var decided, proved *time.Time
	var generation *int64
	var granted *bool
	err := s.Pool.QueryRow(ctx, `select clock_timestamp(), coalesce(g.generation, 0),
		coalesce(v.repository_id, 0), v.visibility, v.generation, v.validated_at, p.granted, p.validated_at
		from (select $1::text as repository) r
		left join github_repository_generations g using (repository)
		left join github_repository_visibility v using (repository)
		left join github_reader_proofs p on p.repository = r.repository and p.issuer = $2 and p.subject = $3
		and p.github_user_id = $4 and p.connection_generation = $5 and p.token_generation = $6
		and p.repository_generation = coalesce(g.generation, 0)`, repository, reader.Key.Issuer, reader.Key.Subject,
		reader.Key.GitHubUserID, reader.Key.ConnectionGeneration, reader.Key.TokenGeneration).
		Scan(&a.Now, &a.Generation, &a.RepositoryID, &visibility, &generation, &decided, &granted, &proved)
	if err != nil {
		return a, err
	}
	if decided != nil && generation != nil && visibility != nil {
		a.Decision = &githubauthority.Decision{Visibility: githubauthority.Visibility(*visibility), DecidedAt: *decided, Generation: *generation}
	}
	if reader.Linked && proved != nil && granted != nil {
		a.Proof = &githubauthority.Proof{Granted: *granted, MadeAt: *proved}
	}
	return a, nil
}

// GitHubReadClaim identifies one lease. Its random id prevents a dead claimant from publishing
// after another process replaces it. StartedAt bounds every decision made with this claim.
type GitHubReadClaim struct {
	Key, Repository, ID string
	StartedAt           time.Time
}

// GitHubCacheKey hashes a length-delimited key. It also bounds a database index's key size.
func GitHubCacheKey(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Claim attempts one finite lease, gitHubSnippetClaimLease long.
// No renewal or transaction survives this call. Expired leases can be replaced immediately.
// Its two writes are tries (TryWrite) in a transaction of their own: a generation row another
// claim is inserting, and a claim row a publication or a release holds, are waited for outside it,
// in tries that roll back, before it is made again (Pool.RunHolding). A claim is no part of the
// request that reads, so its transaction takes no commit step ctx carries (WithoutBeforeCommit),
// such as a keyed request's mark of its key.
func (s GitHubSnippets) Claim(ctx context.Context, repository, key string) (GitHubReadClaim, bool, error) {
	c := GitHubReadClaim{Key: key, Repository: repository, ID: uuid.NewString()}
	var won bool
	err := s.Pool.RunHolding(WithoutBeforeCommit(ctx), pgx.TxOptions{}, nil, func(tx pgx.Tx) error {
		won = false
		if _, err := TryWrite(ctx, tx, `insert into github_repository_generations (repository) values ($1) on conflict do nothing`, repository); err != nil {
			return err
		}
		return TryWriteRows(ctx, tx, func(rows pgx.Rows) error {
			started, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
			if len(started) == 1 {
				c.StartedAt, won = started[0], true
			}
			return err
		}, `insert into github_read_claims as c (read_key, repository, claimant, lease_until)
		values ($1, $2, $3::uuid, clock_timestamp() + make_interval(secs => $4))
		on conflict (read_key) do update set claimant = excluded.claimant, lease_until = excluded.lease_until
		where c.lease_until <= clock_timestamp() returning clock_timestamp()`, key, repository, c.ID, gitHubSnippetClaimLease.Seconds())
	})
	if err != nil {
		return c, false, err
	}
	return c, won, nil
}

// Release gives c's claim back where c still holds it. Its delete is a try (TryWrite) in a
// transaction of its own: a claim row a replacing claim holds is waited for outside it, in tries
// that roll back, before it is made again (Pool.RunHolding). As the claim's, its transaction takes
// no commit step ctx carries (WithoutBeforeCommit).
func (s GitHubSnippets) Release(ctx context.Context, c GitHubReadClaim) error {
	return s.Pool.RunHolding(WithoutBeforeCommit(ctx), pgx.TxOptions{}, nil, func(tx pgx.Tx) error {
		_, err := TryWrite(ctx, tx, `delete from github_read_claims where read_key = $1 and claimant = $2::uuid`, c.Key, c.ID)
		return err
	})
}

// GitHubFile is immutable bytes or an immutable missing-file fact. Neither grants read access.
type GitHubFile struct {
	Commit, Path, Content string
	Undrawable            bool
}

// File reads the cached file of repository at commit and path, and marks it read now (used_at),
// which orders the cache's prune. The mark is a try (Pool.TryQueryRow): where a publication holds
// the file's row, which marks it read itself or prunes it, the file is read with no mark, so a
// cache hit waits for no publication.
func (s GitHubSnippets) File(ctx context.Context, repository, commit, path string) (GitHubFile, bool, error) {
	f := GitHubFile{Commit: commit, Path: path}
	key := GitHubCacheKey(repository, commit, path)
	scan := func(row pgx.Row) error { return row.Scan(&f.Content, &f.Undrawable) }
	err := s.Pool.TryQueryRow(ctx, scan, `update github_snippet_files set used_at = clock_timestamp()
		where cache_key = $1 and repository = $2 and commit_sha = $3 and path = $4 returning content, undrawable`,
		key, repository, commit, path)
	if IsLockNotAvailable(err) {
		err = scan(s.Pool.QueryRow(ctx, `select content, undrawable from github_snippet_files
			where cache_key = $1 and repository = $2 and commit_sha = $3 and path = $4`, key, repository, commit, path))
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return f, false, nil
	}
	return f, err == nil, err
}

func (s GitHubSnippets) Ref(ctx context.Context, repository, blob string, now time.Time) (GitHubFile, time.Time, bool, error) {
	var commit, path string
	var at time.Time
	err := s.Pool.QueryRow(ctx, `select commit_sha, path, resolved_at from github_snippet_refs
		where cache_key = $1 and repository = $2 and blob = $3`, GitHubCacheKey(repository, blob), repository, blob).Scan(&commit, &path, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return GitHubFile{}, at, false, nil
	}
	if err != nil {
		return GitHubFile{}, at, false, err
	}
	if !now.Before(at.Add(GitHubSnippetBranchFresh)) {
		return GitHubFile{}, at, false, nil
	}
	file, held, err := s.File(ctx, repository, commit, path)
	return file, at, held, err
}

// GitHubPublication is the result of one claimed read. Decision is nil for transient failures or
// a user's denied read, which must not replace another reader's repository visibility.
type GitHubPublication struct {
	Generation   int64
	RepositoryID int64
	Decision     *githubauthority.Decision
	Reader       *githubauthority.ReaderKey
	Proof        *githubauthority.Proof
	Files        []GitHubFile
	Blob         string
	ResolvedAt   time.Time
}

// Publish conditionally commits the result and releases the claim. The generation and connection
// locks last only for this transaction, after HTTP. A stale result cannot restore authority.
//
// The transaction waits for no lock another transaction holds: it holds, from before it begins
// (Pool.RunHolding), the cache's lock (GitHubSnippetCacheKey) where it writes files, then the
// claim's row, the repository's generation row and, for a reader's proof, the reader's connection
// row, each taken NOWAIT in its first round trip and, where held, waited for on the held connection
// outside it; and it writes the proofs and the files by tries (TryWrite), so a row an unlink, an
// authority event or a cache hit holds is waited for outside it too, in tries that roll back,
// before the transaction is made again. The cache's lock comes first and is taken by publications
// alone, so no holder of these rows waits for it.
func (s GitHubSnippets) Publish(ctx context.Context, c GitHubReadClaim, result GitHubPublication) (bool, error) {
	step := HoldKeys()
	if len(result.Files) > 0 {
		step = HoldKeys(GitHubSnippetCacheKey())
	}
	step = step.AwaitingRows(snippetClaimRow, snippetClaimRow+` nowait`, c.Key, c.ID).
		AwaitingRows(snippetGenerationRow, snippetGenerationRow+` nowait`, c.Repository)
	if result.Reader != nil && result.Proof != nil {
		step = step.AwaitingRows(snippetConnectionRow, snippetConnectionRow+` nowait`, result.Reader.Issuer, result.Reader.Subject)
	}
	var published bool
	err := s.Pool.RunHolding(ctx, pgx.TxOptions{}, []HoldStep{step}, func(tx pgx.Tx) error {
		var err error
		published, err = s.publishIn(ctx, tx, c, result)
		return err
	})
	return published, err
}

// The rows a publication takes from before its transaction begins (Publish): its claim's, the
// repository's generation row, and a reader's connection row.
const (
	snippetClaimRow      = `select 1 from github_read_claims where read_key = $1 and claimant = $2::uuid for update`
	snippetGenerationRow = `select 1 from github_repository_generations where repository = $1 for update`
	snippetConnectionRow = `select 1 from github_connections where issuer = $1 and subject = $2 for share`
)

// publishIn is Publish's writes in tx, one attempt of its transaction.
func (s GitHubSnippets) publishIn(ctx context.Context, tx pgx.Tx, c GitHubReadClaim, result GitHubPublication) (bool, error) {
	var live bool
	err := tx.QueryRow(ctx, `select lease_until > clock_timestamp() from github_read_claims
		where read_key = $1 and claimant = $2::uuid for update`, c.Key, c.ID).Scan(&live)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil || !live {
		return false, err
	}
	var generation int64
	if err := tx.QueryRow(ctx, `select generation from github_repository_generations where repository = $1 for update`, c.Repository).Scan(&generation); err != nil {
		return false, err
	}
	if generation == result.Generation {
		if result.Decision != nil {
			_, err = tx.Exec(ctx, `insert into github_repository_visibility as v
				(repository, repository_id, visibility, generation, validated_at) values ($1, $2, $3, $4, $5)
				on conflict (repository) do update set repository_id = excluded.repository_id, visibility = excluded.visibility,
				generation = excluded.generation, validated_at = excluded.validated_at
				where v.generation < excluded.generation or (v.generation = excluded.generation and v.validated_at <= excluded.validated_at)`,
				c.Repository, result.RepositoryID, string(result.Decision.Visibility), generation, result.Decision.DecidedAt)
			if err != nil {
				return false, err
			}
			// An answer that named no repository id (an App's definitive absence) leaves the id
			// unknown, so an event that names repositories by id alone moves this generation too
			// (EndGitHubAuthority).
			_, err = tx.Exec(ctx, `update github_repository_generations set repository_id = nullif($2::bigint, 0) where repository = $1`, c.Repository, result.RepositoryID)
			if err != nil {
				return false, err
			}
		}
		if k, proof := result.Reader, result.Proof; k != nil && proof != nil {
			var current bool
			err = tx.QueryRow(ctx, `select true from github_connections where issuer = $1 and subject = $2 and github_user_id = $3
				and connection_generation = $4 and token_generation = $5 and state = 'connected'
				and (access_expires_at is null or clock_timestamp() < access_expires_at) for share`,
				k.Issuer, k.Subject, k.GitHubUserID, k.ConnectionGeneration, k.TokenGeneration).Scan(&current)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return false, err
			}
			if current {
				// A proof at older generations of this reader and repository decides no read any
				// more, nor does any proof past its lifetime, so each is deleted before the new
				// proof is written. The lifetime's delete skips a row another transaction holds
				// rather than wait for it, so it joins no deadlock with another publication, an
				// unlink or a revocation that takes the same rows in another order: the holder
				// deletes or rewrites the row, and a later publication deletes one a rollback leaves.
				_, err = TryWrite(ctx, tx, `delete from github_reader_proofs where issuer = $1 and subject = $2 and repository = $3
					and (connection_generation, token_generation, repository_generation) < ($4, $5, $6)`,
					k.Issuer, k.Subject, c.Repository, k.ConnectionGeneration, k.TokenGeneration, generation)
				if err != nil {
					return false, err
				}
				_, err = tx.Exec(ctx, `delete from github_reader_proofs where ctid = any (array(select ctid from github_reader_proofs
					where validated_at <= clock_timestamp() - make_interval(secs => $1) for update skip locked))`,
					githubauthority.ProofLifetime.Seconds())
				if err != nil {
					return false, err
				}
				_, err = TryWrite(ctx, tx, `insert into github_reader_proofs as p
					(issuer, subject, github_user_id, connection_generation, token_generation, repository, repository_generation, granted, validated_at)
					values ($1,$2,$3,$4,$5,$6,$7,$8,$9) on conflict (issuer, subject, github_user_id, connection_generation, token_generation, repository, repository_generation)
					do update set granted = excluded.granted, validated_at = excluded.validated_at where p.validated_at <= excluded.validated_at`,
					k.Issuer, k.Subject, k.GitHubUserID, k.ConnectionGeneration, k.TokenGeneration, c.Repository, generation, proof.Granted, proof.MadeAt)
				if err != nil {
					return false, err
				}
			}
		}
	}
	if len(result.Files) > 0 {
		for _, f := range result.Files {
			charge := len(c.Repository) + len(f.Commit) + len(f.Path) + len(f.Content) + GitHubSnippetEntryBytes
			_, err = TryWrite(ctx, tx, `insert into github_snippet_files (cache_key, repository, commit_sha, path, content, undrawable, charge)
				values ($1,$2,$3,$4,$5,$6,$7) on conflict (cache_key) do update set used_at = clock_timestamp()`,
				GitHubCacheKey(c.Repository, f.Commit, f.Path), c.Repository, f.Commit, f.Path, f.Content, f.Undrawable, charge)
			if err != nil {
				return false, err
			}
		}
		_, err = TryWrite(ctx, tx, `delete from github_snippet_files where cache_key in (
			select cache_key from (select cache_key, undrawable,
			 sum(charge) over (partition by undrawable order by used_at desc, cache_key) as bytes
			 from github_snippet_files) ranked where bytes > case when undrawable then $1::bigint else $2::bigint end)`,
			GitHubSnippetUndrawableBytes, GitHubSnippetFilesBytes)
		if err != nil {
			return false, err
		}
		if result.Blob != "" {
			f := result.Files[0]
			_, err = tx.Exec(ctx, `insert into github_snippet_refs (cache_key, repository, blob, commit_sha, path, resolved_at)
				values ($1,$2,$3,$4,$5,$6) on conflict (cache_key) do update set commit_sha = excluded.commit_sha, path = excluded.path, resolved_at = excluded.resolved_at`,
				GitHubCacheKey(c.Repository, result.Blob), c.Repository, result.Blob, f.Commit, f.Path, result.ResolvedAt)
			if err != nil {
				return false, err
			}
			_, err = tx.Exec(ctx, `delete from github_snippet_refs where cache_key in (
				select cache_key from github_snippet_refs order by resolved_at desc, cache_key offset $1)`, GitHubSnippetBranchesMax)
			if err != nil {
				return false, err
			}
		}
	}
	if _, err := tx.Exec(ctx, `delete from github_read_claims where read_key = $1 and claimant = $2::uuid`, c.Key, c.ID); err != nil {
		return false, err
	}
	return true, nil
}
