package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	SnippetFilesBytes      = 32 << 20
	SnippetUndrawableBytes = 256 << 10
	SnippetEntryBytes      = 128
	SnippetBranchFresh     = 15 * time.Second
	SnippetBranchesMax     = 4096
)

const (
	SnippetReadTimeout = 30 * time.Second
	snippetClaimLease  = SnippetReadTimeout + 5*time.Second
)

type RepositoryAuthority struct {
	State
	RepositoryID int64
}

// Authority is what the database holds of repository's authority for reader, which Judge decides on.
func Authority(ctx context.Context, q store.Queryer, repository string, reader Reader) (RepositoryAuthority, error) {
	var a RepositoryAuthority
	a.Reader = reader
	var visibility *string
	var decided, proved *time.Time
	var generation *int64
	var granted *bool
	err := store.AsOwnerIn(ctx, q, OwnerReadsSnippetAuthority, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select clock_timestamp(), coalesce(g.generation, 0),
			coalesce(v.repository_id, 0), v.visibility, v.generation, v.validated_at, p.granted, p.validated_at
			from (select $1::text as repository) r
			left join github_repository_generations g using (repository)
			left join github_repository_visibility v using (repository)
			left join github_reader_proofs p on p.repository = r.repository and p.issuer = $2 and p.subject = $3
			and p.github_user_id = $4 and p.connection_generation = $5 and p.token_generation = $6
			and p.repository_generation = coalesce(g.generation, 0)`, repository, reader.Key.Issuer, reader.Key.Subject,
			reader.Key.GitHubUserID, reader.Key.ConnectionGeneration, reader.Key.TokenGeneration).
			Scan(&a.Now, &a.Generation, &a.RepositoryID, &visibility, &generation, &decided, &granted, &proved)
	})
	if err != nil {
		return a, err
	}
	if decided != nil && generation != nil && visibility != nil {
		a.Decision = &Decision{Visibility: Visibility(*visibility), DecidedAt: *decided, Generation: *generation}
	}
	if reader.Linked && proved != nil && granted != nil {
		a.Proof = &Proof{Granted: *granted, MadeAt: *proved}
	}
	return a, nil
}

type ReadClaim struct {
	Key, Repository, ID string
	StartedAt           time.Time
}

func CacheKey(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func Claim(ctx context.Context, pool *store.Pool, repository, key string) (ReadClaim, bool, error) {
	c := ReadClaim{Key: key, Repository: repository, ID: uuid.NewString()}
	ctx = store.AsideFromRequest(ctx)
	err := store.AsOwnerIn(ctx, pool, OwnerClaimsSnippetRead, func(q store.Queryer) error {
		if err := execOn(ctx, q, `insert into github_repository_generations (repository) values ($1) on conflict do nothing`, repository); err != nil {
			return err
		}
		return q.QueryRow(ctx, `insert into github_read_claims as c (read_key, repository, claimant, lease_until)
			values ($1, $2, $3::uuid, clock_timestamp() + make_interval(secs => $4))
			on conflict (read_key) do update set claimant = excluded.claimant, lease_until = excluded.lease_until
			where c.lease_until <= clock_timestamp() returning clock_timestamp()`, key, repository, c.ID, snippetClaimLease.Seconds()).Scan(&c.StartedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return c, false, nil
	}
	return c, err == nil, err
}

func Release(ctx context.Context, pool *store.Pool, c ReadClaim) error {
	ctx = store.AsideFromRequest(ctx)
	return store.AsOwnerIn(ctx, pool, OwnerClaimsSnippetRead, func(q store.Queryer) error {
		return releaseClaim(ctx, q, c)
	})
}

func releaseClaim(ctx context.Context, q store.Queryer, c ReadClaim) error {
	return execOn(ctx, q, `delete from github_read_claims where read_key = $1 and claimant = $2::uuid`, c.Key, c.ID)
}

func execOn(ctx context.Context, q store.Queryer, sql string, args ...any) error {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	rows.Close()
	return rows.Err()
}

type File struct {
	Commit, Path, Content string
	Undrawable            bool
}

// FileForNobody reads the cached file and marks it used. It judges no reader: its caller holds the
// file back until Authority lets the reader have it.
func FileForNobody(ctx context.Context, q store.Queryer, repository, commit, path string) (File, bool, error) {
	f := File{Commit: commit, Path: path}
	ctx = store.AsideFromRequest(ctx)
	err := store.AsOwnerIn(ctx, q, OwnerReadsSnippetCache, func(q store.Queryer) error {
		return q.QueryRow(ctx, `update github_snippet_files set used_at = clock_timestamp()
			where cache_key = $1 and repository = $2 and commit_sha = $3 and path = $4 returning content, undrawable`,
			CacheKey(repository, commit, path), repository, commit, path).Scan(&f.Content, &f.Undrawable)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return f, false, nil
	}
	return f, err == nil, err
}

// BranchForNobody is FileForNobody of a ref and path as a link names them, while the commit that ref
// was resolved to is still fresh at now.
func BranchForNobody(ctx context.Context, q store.Queryer, repository, blob string, now time.Time) (File, time.Time, bool, error) {
	var commit, path string
	var at time.Time
	err := store.AsOwnerIn(ctx, q, OwnerReadsSnippetCache, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select commit_sha, path, resolved_at from github_snippet_refs
			where cache_key = $1 and repository = $2 and blob = $3`, CacheKey(repository, blob), repository, blob).Scan(&commit, &path, &at)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return File{}, at, false, nil
	}
	if err != nil {
		return File{}, at, false, err
	}
	if !now.Before(at.Add(SnippetBranchFresh)) {
		return File{}, at, false, nil
	}
	file, held, err := FileForNobody(ctx, q, repository, commit, path)
	return file, at, held, err
}

type Publication struct {
	Generation   int64
	RepositoryID int64
	Decision     *Decision
	Reader       *ReaderKey
	Proof        *Proof
	Files        []File
	Blob         string
	ResolvedAt   time.Time
}

func Publish(ctx context.Context, pool *store.Pool, c ReadClaim, result Publication) (bool, error) {
	ctx = store.AsideFromRequest(ctx)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	published := false
	err = store.AsOwner(ctx, tx, OwnerPublishesSnippetRead, func(tx pgx.Tx) error {
		var live bool
		err := tx.QueryRow(ctx, `select lease_until > clock_timestamp() from github_read_claims
			where read_key = $1 and claimant = $2::uuid for update`, c.Key, c.ID).Scan(&live)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || !live {
			return err
		}
		var generation int64
		if err := tx.QueryRow(ctx, `select generation from github_repository_generations where repository = $1 for update`, c.Repository).Scan(&generation); err != nil {
			return err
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
					return err
				}
				_, err = tx.Exec(ctx, `update github_repository_generations set repository_id = nullif($2::bigint, 0) where repository = $1`, c.Repository, result.RepositoryID)
				if err != nil {
					return err
				}
			}
			if k, proof := result.Reader, result.Proof; k != nil && proof != nil {
				var current bool
				err = tx.QueryRow(ctx, `select true from github_connections where issuer = $1 and subject = $2 and github_user_id = $3
					and connection_generation = $4 and token_generation = $5 and state = 'connected'
					and (access_expires_at is null or clock_timestamp() < access_expires_at) for share`,
					k.Issuer, k.Subject, k.GitHubUserID, k.ConnectionGeneration, k.TokenGeneration).Scan(&current)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				if current {
					_, err = tx.Exec(ctx, `delete from github_reader_proofs where issuer = $1 and subject = $2 and repository = $3
						and (connection_generation, token_generation, repository_generation) < ($4, $5, $6)`,
						k.Issuer, k.Subject, c.Repository, k.ConnectionGeneration, k.TokenGeneration, generation)
					if err != nil {
						return err
					}
					_, err = tx.Exec(ctx, `delete from github_reader_proofs where ctid = any (array(select ctid from github_reader_proofs
						where validated_at <= clock_timestamp() - make_interval(secs => $1) for update skip locked))`,
						ProofLifetime.Seconds())
					if err != nil {
						return err
					}
					_, err = tx.Exec(ctx, `insert into github_reader_proofs as p
						(issuer, subject, github_user_id, connection_generation, token_generation, repository, repository_generation, granted, validated_at)
						values ($1,$2,$3,$4,$5,$6,$7,$8,$9) on conflict (issuer, subject, github_user_id, connection_generation, token_generation, repository, repository_generation)
						do update set granted = excluded.granted, validated_at = excluded.validated_at where p.validated_at <= excluded.validated_at`,
						k.Issuer, k.Subject, k.GitHubUserID, k.ConnectionGeneration, k.TokenGeneration, c.Repository, generation, proof.Granted, proof.MadeAt)
					if err != nil {
						return err
					}
				}
			}
		}
		if len(result.Files) > 0 {
			if err := lockSnippetCachePublication(ctx, tx); err != nil {
				return err
			}
			for _, f := range result.Files {
				charge := len(c.Repository) + len(f.Commit) + len(f.Path) + len(f.Content) + SnippetEntryBytes
				_, err = tx.Exec(ctx, `insert into github_snippet_files (cache_key, repository, commit_sha, path, content, undrawable, charge)
					values ($1,$2,$3,$4,$5,$6,$7) on conflict (cache_key) do update set used_at = clock_timestamp()`,
					CacheKey(c.Repository, f.Commit, f.Path), c.Repository, f.Commit, f.Path, f.Content, f.Undrawable, charge)
				if err != nil {
					return err
				}
			}
			_, err = tx.Exec(ctx, `delete from github_snippet_files where cache_key in (
				select cache_key from (select cache_key, undrawable,
				 sum(charge) over (partition by undrawable order by used_at desc, cache_key) as bytes
				 from github_snippet_files) ranked where bytes > case when undrawable then $1::bigint else $2::bigint end)`,
				SnippetUndrawableBytes, SnippetFilesBytes)
			if err != nil {
				return err
			}
			if result.Blob != "" {
				f := result.Files[0]
				_, err = tx.Exec(ctx, `insert into github_snippet_refs (cache_key, repository, blob, commit_sha, path, resolved_at)
					values ($1,$2,$3,$4,$5,$6) on conflict (cache_key) do update set commit_sha = excluded.commit_sha, path = excluded.path, resolved_at = excluded.resolved_at`,
					CacheKey(c.Repository, result.Blob), c.Repository, result.Blob, f.Commit, f.Path, result.ResolvedAt)
				if err != nil {
					return err
				}
				_, err = tx.Exec(ctx, `delete from github_snippet_refs where cache_key in (
					select cache_key from github_snippet_refs order by resolved_at desc, cache_key offset $1)`, SnippetBranchesMax)
				if err != nil {
					return err
				}
			}
		}
		if err := releaseClaim(ctx, tx, c); err != nil {
			return err
		}
		published = true
		return nil
	})
	if err != nil || !published {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func lockSnippetCachePublication(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtext('dispatch-github-snippet-cache'), 0)`)
}
