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

type GitHubSnippets struct{ Pool *Pool }

const (
	GitHubSnippetFilesBytes      = 32 << 20
	GitHubSnippetUndrawableBytes = 256 << 10
	GitHubSnippetEntryBytes      = 128
	GitHubSnippetBranchFresh     = 15 * time.Second
	GitHubSnippetBranchesMax     = 4096
)

const (
	GitHubSnippetReadTimeout = 30 * time.Second
	gitHubSnippetClaimLease  = GitHubSnippetReadTimeout + 5*time.Second
)

type GitHubAuthority struct {
	githubauthority.State
	RepositoryID int64
}

func (s GitHubSnippets) Authority(ctx context.Context, repository string, reader githubauthority.Reader) (GitHubAuthority, error) {
	var a GitHubAuthority
	a.Reader = reader
	var visibility *string
	var decided, proved *time.Time
	var generation *int64
	var granted *bool
	var cachedAppOnly bool
	err := AsOwnerIn(ctx, s.Pool, OwnerReadsGitHubSnippetAuthority, func(q Queryer) error {
		return q.QueryRow(ctx, `select clock_timestamp(), coalesce(g.generation, 0),
			coalesce(v.repository_id, 0), v.visibility, v.generation, v.validated_at, p.granted, p.validated_at,
			$7::boolean and pending.cached_app_only is null and exists (
				select from github_connections c where c.issuer = $2 and c.subject = $3 and c.github_user_id = $4
				and c.connection_generation = $5 and c.token_generation = $6 and c.state = 'connected'
				and (c.access_expires_at is null or clock_timestamp() < c.access_expires_at)
			), coalesce(pending.cached_app_only, false)
			from (select $1::text as repository) r
			cross join (select bool_or(cached_app_only) as cached_app_only
				from github_revocations_pending where github_user_id = $4) pending
			left join github_repository_generations g using (repository)
			left join github_repository_visibility v using (repository)
			left join github_reader_proofs p on p.repository = r.repository and p.issuer = $2 and p.subject = $3
			and p.github_user_id = $4 and p.connection_generation = $5 and p.token_generation = $6
			and p.repository_generation = coalesce(g.generation, 0)`, repository, reader.Key.Issuer, reader.Key.Subject,
			reader.Key.GitHubUserID, reader.Key.ConnectionGeneration, reader.Key.TokenGeneration, reader.Linked && !reader.CachedAppOnly).
			Scan(&a.Now, &a.Generation, &a.RepositoryID, &visibility, &generation, &decided, &granted, &proved, &a.Reader.Linked, &cachedAppOnly)
	})
	if err != nil {
		return a, err
	}
	a.Reader.CachedAppOnly = reader.CachedAppOnly || cachedAppOnly
	if decided != nil && generation != nil && visibility != nil {
		a.Decision = &githubauthority.Decision{Visibility: githubauthority.Visibility(*visibility), DecidedAt: *decided, Generation: *generation}
	}
	if a.Reader.Linked && proved != nil && granted != nil {
		a.Proof = &githubauthority.Proof{Granted: *granted, MadeAt: *proved}
	}
	return a, nil
}

type GitHubReadClaim struct {
	Key, Repository, ID string
	StartedAt           time.Time
}

func GitHubCacheKey(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s GitHubSnippets) Claim(ctx context.Context, repository, key string) (GitHubReadClaim, bool, error) {
	c := GitHubReadClaim{Key: key, Repository: repository, ID: uuid.NewString()}
	err := AsOwnerIn(ctx, s.Pool, OwnerClaimsGitHubSnippetRead, func(q Queryer) error {
		if err := execOn(ctx, q, `insert into github_repository_generations (repository) values ($1) on conflict do nothing`, repository); err != nil {
			return err
		}
		return q.QueryRow(ctx, `insert into github_read_claims as c (read_key, repository, claimant, lease_until)
			values ($1, $2, $3::uuid, clock_timestamp() + make_interval(secs => $4))
			on conflict (read_key) do update set claimant = excluded.claimant, lease_until = excluded.lease_until
			where c.lease_until <= clock_timestamp() returning clock_timestamp()`, key, repository, c.ID, gitHubSnippetClaimLease.Seconds()).Scan(&c.StartedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return c, false, nil
	}
	return c, err == nil, err
}

func (s GitHubSnippets) Release(ctx context.Context, c GitHubReadClaim) error {
	return AsOwnerIn(ctx, s.Pool, OwnerClaimsGitHubSnippetRead, func(q Queryer) error {
		return execOn(ctx, q, `delete from github_read_claims where read_key = $1 and claimant = $2::uuid`, c.Key, c.ID)
	})
}

func execOn(ctx context.Context, q Queryer, sql string, args ...any) error {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	rows.Close()
	return rows.Err()
}

type GitHubFile struct {
	Commit, Path, Content string
	Undrawable            bool
}

func (s GitHubSnippets) File(ctx context.Context, repository, commit, path string) (GitHubFile, bool, error) {
	f := GitHubFile{Commit: commit, Path: path}
	err := AsOwnerIn(ctx, s.Pool, OwnerReadsGitHubSnippetCache, func(q Queryer) error {
		return q.QueryRow(ctx, `update github_snippet_files set used_at = clock_timestamp()
			where cache_key = $1 and repository = $2 and commit_sha = $3 and path = $4 returning content, undrawable`,
			GitHubCacheKey(repository, commit, path), repository, commit, path).Scan(&f.Content, &f.Undrawable)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return f, false, nil
	}
	return f, err == nil, err
}

func (s GitHubSnippets) Ref(ctx context.Context, repository, blob string, now time.Time) (GitHubFile, time.Time, bool, error) {
	var commit, path string
	var at time.Time
	err := AsOwnerIn(ctx, s.Pool, OwnerReadsGitHubSnippetCache, func(q Queryer) error {
		return q.QueryRow(ctx, `select commit_sha, path, resolved_at from github_snippet_refs
			where cache_key = $1 and repository = $2 and blob = $3`, GitHubCacheKey(repository, blob), repository, blob).Scan(&commit, &path, &at)
	})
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

func (s GitHubSnippets) Publish(ctx context.Context, c GitHubReadClaim, result GitHubPublication) (bool, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	published := false
	err = AsOwner(ctx, tx, OwnerPublishesGitHubSnippetRead, func(tx pgx.Tx) error {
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
					and (access_expires_at is null or clock_timestamp() < access_expires_at)
					and not exists (select from github_revocations_pending pending where pending.github_user_id = $3) for share`,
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
					_, err = tx.Exec(ctx, `delete from github_reader_proofs where ctid = any (array(select p.ctid from github_reader_proofs p
						where p.validated_at <= clock_timestamp() - make_interval(secs => $1)
						and not exists (select from github_revocations_pending pending where pending.github_user_id = p.github_user_id)
						for update skip locked))`,
						githubauthority.ProofLifetime.Seconds())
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
				charge := len(c.Repository) + len(f.Commit) + len(f.Path) + len(f.Content) + GitHubSnippetEntryBytes
				_, err = tx.Exec(ctx, `insert into github_snippet_files (cache_key, repository, commit_sha, path, content, undrawable, charge)
					values ($1,$2,$3,$4,$5,$6,$7) on conflict (cache_key) do update set used_at = clock_timestamp()`,
					GitHubCacheKey(c.Repository, f.Commit, f.Path), c.Repository, f.Commit, f.Path, f.Content, f.Undrawable, charge)
				if err != nil {
					return err
				}
			}
			_, err = tx.Exec(ctx, `delete from github_snippet_files where cache_key in (
				select cache_key from (select cache_key, undrawable,
				 sum(charge) over (partition by undrawable order by used_at desc, cache_key) as bytes
				 from github_snippet_files) ranked where bytes > case when undrawable then $1::bigint else $2::bigint end)`,
				GitHubSnippetUndrawableBytes, GitHubSnippetFilesBytes)
			if err != nil {
				return err
			}
			if result.Blob != "" {
				f := result.Files[0]
				_, err = tx.Exec(ctx, `insert into github_snippet_refs (cache_key, repository, blob, commit_sha, path, resolved_at)
					values ($1,$2,$3,$4,$5,$6) on conflict (cache_key) do update set commit_sha = excluded.commit_sha, path = excluded.path, resolved_at = excluded.resolved_at`,
					GitHubCacheKey(c.Repository, result.Blob), c.Repository, result.Blob, f.Commit, f.Path, result.ResolvedAt)
				if err != nil {
					return err
				}
				_, err = tx.Exec(ctx, `delete from github_snippet_refs where cache_key in (
					select cache_key from github_snippet_refs order by resolved_at desc, cache_key offset $1)`, GitHubSnippetBranchesMax)
				if err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(ctx, `delete from github_read_claims where read_key = $1 and claimant = $2::uuid`, c.Key, c.ID); err != nil {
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
	return ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtext('dispatch-github-snippet-cache'), 0)`)
}
