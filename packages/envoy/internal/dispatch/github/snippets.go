package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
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
	// SnippetClaimPrefix begins the name of each claim's row in duty_holds.
	SnippetClaimPrefix = "github-read:"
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

// ReadClaim is one process's turn to ask GitHub about Repository. It began at StartedAt, on the
// database's clock. Release or Publish ends it.
type ReadClaim struct {
	Repository string
	StartedAt  time.Time
	held       duty.Claim
	stored     *time.Time
}

func CacheKey(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Claim takes the turn of key. It reads which visibility is stored before it takes the turn, so that
// Publish can tell whether another read stored one while this turn lasted.
func Claim(ctx context.Context, pool *store.Pool, repository, key string) (ReadClaim, bool, error) {
	ctx = store.AsideFromRequest(ctx)
	c, won := ReadClaim{Repository: repository}, false
	err := store.AsOwnerIn(ctx, pool, OwnerClaimsSnippetRead, func(q store.Queryer) error {
		err := q.QueryRow(ctx, `with started as (insert into github_repository_generations (repository) values ($1) on conflict do nothing)
			select (select validated_at from github_repository_visibility where repository = $1)`, repository).Scan(&c.stored)
		if err != nil {
			return err
		}
		c.held, won, err = duty.TakeClaim(ctx, q, SnippetClaimPrefix+key, snippetClaimLease)
		c.StartedAt = c.held.StartedAt
		return err
	})
	return c, won && err == nil, err
}

func Release(ctx context.Context, pool *store.Pool, c ReadClaim) error {
	ctx = store.AsideFromRequest(ctx)
	return store.AsOwnerIn(ctx, pool, OwnerClaimsSnippetRead, func(q store.Queryer) error {
		return c.held.End(ctx, q)
	})
}

type File struct {
	RepositoryID          int64
	Commit, Path, Content string
	Undrawable            bool
}

// FileForNobody reads the cached file, with the id of its repository, and marks it used. It judges no
// reader: its caller holds the file back until Authority lets the reader have files of that id.
func FileForNobody(ctx context.Context, q store.Queryer, repository, commit, path string) (File, bool, error) {
	f := File{Commit: commit, Path: path}
	ctx = store.AsideFromRequest(ctx)
	err := store.AsOwnerIn(ctx, q, OwnerReadsSnippetCache, func(q store.Queryer) error {
		return q.QueryRow(ctx, `update github_snippet_files set used_at = clock_timestamp()
			where cache_key = $1 and repository = $2 and commit_sha = $3 and path = $4 returning content, undrawable,
			coalesce((select repository_id from github_repository_visibility where repository = $2), 0)`,
			CacheKey(repository, commit, path), repository, commit, path).Scan(&f.Content, &f.Undrawable, &f.RepositoryID)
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

// Publish stores what the read under c learned and ends c, or answers false where c was lost: then
// another read has its turn, and only what c's read learned of the repository counts.
//
// Where another read stored a different visibility while c's read ran, nobody can say which one is the
// newer. So Publish ends the repository's evidence, and every reader asks GitHub again. It stores an
// overtaken answer all the same, as evidence that has ended, so that a third read which overlaps both
// still finds the difference. Each store moves validated_at on, which Claim reads to tell one stored
// answer from the next.
//
// Another repository id than the stored one means that the name has passed to another repository. It
// always ends the evidence, and the stored files of the name go, so that each stored file is of the
// repository whose id is stored. The first id of a name that has stored files and no stored visibility
// counts as another one, because nobody can say whose files they are. An answer without an id leaves
// the stored id as it is. An installation event of GitHub names a repository by its id alone, so until
// an answer with the new id stands, the name keeps no id and an event of any repository ends its
// evidence.
//
// Publish locks the repository's generation before the claim's row. The row of a lost claim belongs to
// the read that took over, which deletes it at the end of its own Publish, so in the other order the
// two could each wait for the other.
func Publish(ctx context.Context, pool *store.Pool, c ReadClaim, result Publication) (bool, error) {
	ctx = store.AsideFromRequest(ctx)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	published := false
	err = store.AsOwner(ctx, tx, OwnerPublishesSnippetRead, func(tx pgx.Tx) error {
		var generation int64
		if err := tx.QueryRow(ctx, `select generation from github_repository_generations where repository = $1 for update`, c.Repository).Scan(&generation); err != nil {
			return err
		}
		lost := c.held.Check(ctx, tx)
		if lost != nil && !errors.Is(lost, duty.ErrHoldLost) {
			return lost
		}
		stands := generation == result.Generation
		if result.Decision != nil {
			if stands, err = storeVisibility(ctx, tx, c, result, stands); err != nil {
				return err
			}
		}
		if lost != nil {
			return nil
		}
		if stands {
			if k, proof := result.Reader, result.Proof; k != nil && proof != nil {
				var current bool
				err = tx.QueryRow(ctx, `select true`+currentConnection+` for share`,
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
		if err := c.held.End(ctx, tx); err != nil {
			return err
		}
		published = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return published, tx.Commit(ctx)
}

func storeVisibility(ctx context.Context, tx pgx.Tx, c ReadClaim, result Publication, current bool) (bool, error) {
	learned := result.Decision
	var passed, contradicted bool
	err := tx.QueryRow(ctx, `select $3::bigint <> 0 and coalesce(v.repository_id <> $3, exists (select from github_snippet_files where repository = $1)),
		coalesce(v.validated_at is distinct from $2::timestamptz and v.visibility <> $4, false)
		from (values ($1::text)) as named (repository) left join github_repository_visibility v using (repository)`,
		c.Repository, c.stored, result.RepositoryID, string(learned.Visibility)).Scan(&passed, &contradicted)
	if err != nil {
		return false, err
	}
	if passed {
		if err := lockSnippetCachePublication(ctx, tx); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `with refs as (delete from github_snippet_refs where repository = $1)
			delete from github_snippet_files where repository = $1`, c.Repository); err != nil {
			return false, err
		}
	}
	if passed || contradicted {
		if _, err := EndAuthority(ctx, tx, AuthorityChange{Repositories: []string{c.Repository}}); err != nil {
			return false, err
		}
	}
	_, err = tx.Exec(ctx, `insert into github_repository_visibility as v
		(repository, repository_id, visibility, generation, validated_at) values ($1, $2, $3, $4, $5)
		on conflict (repository) do update set repository_id = coalesce(nullif(excluded.repository_id, 0), v.repository_id),
		visibility = excluded.visibility, generation = greatest(v.generation, excluded.generation),
		validated_at = greatest(excluded.validated_at, v.validated_at + interval '1 microsecond')`,
		c.Repository, result.RepositoryID, string(learned.Visibility), result.Generation, learned.DecidedAt)
	if err != nil {
		return false, err
	}
	stands := current && !passed && !contradicted
	_, err = tx.Exec(ctx, `update github_repository_generations
		set repository_id = case when $3 or repository_id = $2 then nullif($2::bigint, 0) end where repository = $1`,
		c.Repository, result.RepositoryID, stands)
	return stands, err
}

func lockSnippetCachePublication(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtext('dispatch-github-snippet-cache'), 0)`)
}
