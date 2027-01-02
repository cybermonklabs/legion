package github

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// publishOfMain is Publish of main at 1bec3f7587, which a server of the older release runs.
func publishOfMain(ctx context.Context, pool *store.Pool, c ReadClaim, result Publication) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	published := false
	err = store.AsOwner(ctx, tx, OwnerPublishesSnippetRead, func(tx pgx.Tx) error {
		err := c.held.Check(ctx, tx)
		if errors.Is(err, duty.ErrHoldLost) {
			return nil
		}
		if err != nil {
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
	if err != nil || !published {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// A server of the older release holds its answer while a server of the new one stores another. Then the
// older release is gone, and the functions of the new release alone answer.
func TestZAfterTheOlderRelease(t *testing.T) {
	type publish = func(context.Context, *store.Pool, ReadClaim, Publication) (bool, error)
	for _, row := range []struct {
		name    string
		held    publish
		laterID int64
	}{
		{"control: both new, the name passes on", Publish, 8},
		{"control: both new, the repository turns private", Publish, 7},
		{"older release, the name passes on", publishOfMain, 8},
		{"older release, the repository turns private", publishOfMain, 7},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newOverlappingReads(t)
			old := r.claim(t, "private.go")
			r.of(row.laterID).publish(t, r.claim(t, "public.go"), "public.go", 0, Public)
			if ok, err := row.held(t.Context(), r.database.Pool, old, Publication{Generation: 0, RepositoryID: 7,
				Decision: &Decision{Visibility: Private, DecidedAt: old.StartedAt, Generation: 0},
				Files:    []File{{Commit: r.commit, Path: "private.go", Content: "the lines of private.go"}}}); err != nil {
				t.Fatalf("the held answer: %v %v", ok, err)
			}
			f, held, err := FileForNobody(t.Context(), r.database.Pool, r.repository, r.commit, "private.go")
			if err != nil {
				t.Fatal(err)
			}
			a, err := Authority(t.Context(), r.database.Pool, r.repository, Reader{})
			if err != nil {
				t.Fatal(err)
			}
			verdict, _ := Judge(a.State)
			t.Logf("held %v, file id %d, stored id %d, verdict %v, generation %d", held, f.RepositoryID, a.RepositoryID, verdict, a.Generation)
			if held && verdict == Serve && f.RepositoryID == a.RepositoryID && strings.Contains(f.Content, "private.go") {
				t.Error("the new release gives the private file to a reader without a GitHub account")
			}
		})
	}
}
