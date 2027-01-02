//go:build testhooks

package github

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Aging names the stored GitHub state that AgeForTest moves in time, by its kind and the fields that
// kind reads.
type Aging struct {
	Kind         string
	Repository   string
	GitHubUserID string
	Person       string
	AgeMS        *int64
	ExpiresInMS  *int64
}

// Complete reports whether a has a kind, and each field that its kind reads.
func (a Aging) Complete() bool {
	_, _, ok := a.statement()
	return ok
}

func (a Aging) statement() (statement string, args []any, ok bool) {
	id, idErr := strconv.ParseInt(a.GitHubUserID, 10, 64)
	if a.Kind != "token" && a.Kind != "read_claim" && (a.AgeMS == nil || *a.AgeMS < 0) {
		return "", nil, false
	}
	switch a.Kind {
	case "visibility":
		return `update github_repository_generations set visibility_checked_at = now() - ($2::double precision / 1000) * interval '1 second' where repository = $1 and visibility is not null`,
			[]any{a.Repository, *a.AgeMS}, a.Repository != ""
	case "proof", "denial":
		if a.GitHubUserID == "" && a.Kind == "denial" {
			return `update github_repository_generations set visibility_checked_at = now() - ($2::double precision / 1000) * interval '1 second' where repository = $1 and visibility = ''`,
				[]any{a.Repository, *a.AgeMS}, a.Repository != ""
		}
		return `update github_reader_proofs set validated_at = now() - ($3::double precision / 1000) * interval '1 second'
				where repository = $1 and github_user_id = $2 and granted = $4`,
			[]any{a.Repository, id, *a.AgeMS, a.Kind == "proof"}, a.Repository != "" && idErr == nil && id > 0
	case "token":
		if a.ExpiresInMS == nil {
			return "", nil, false
		}
		return `update github_connections set access_expires_at = now() + ($2::double precision / 1000) * interval '1 second'
			where github_user_id = $1 and state = 'connected'`,
			[]any{id, *a.ExpiresInMS}, idErr == nil && id > 0
	case "pending_link":
		return `update github_pending_links set created_at = now() - ($2::double precision / 1000) * interval '1 second' where person = $1`,
			[]any{a.Person, *a.AgeMS}, a.Person != ""
	case "read_claim":
		return `update duty_holds set expires_at = now() where name like $1 and expires_at > now()`, []any{SnippetClaimPrefix + "%"}, true
	}
	return "", nil, false
}

// AgeForTest moves the rows that a names, and reports whether there was one. Only a test hook calls it.
func AgeForTest(ctx context.Context, tx pgx.Tx, a Aging) (bool, error) {
	statement, args, ok := a.statement()
	if !ok {
		return false, errors.New("age GitHub's state for a test: the kind lacks a field it reads")
	}
	tag, err := tx.Exec(ctx, statement, args...)
	return err == nil && tag.RowsAffected() > 0, err
}

// AuthorityRecord holds the Generation of the kind generation, and the ValidatedAt of the others.
type AuthorityRecord struct {
	Generation  string
	ValidatedAt time.Time
}

// AuthorityForTest reads repository's stored authority of a kind, visibility, proof or generation,
// and reports whether there is one. A proof is the user's newest grant under a current connection.
// Only a test hook calls it.
func AuthorityForTest(ctx context.Context, q store.Queryer, kind, repository string, githubUserID int64) (AuthorityRecord, bool, error) {
	var record AuthorityRecord
	var err error
	switch kind {
	case "generation":
		err = q.QueryRow(ctx, `select coalesce((select generation from github_repository_generations where repository = $1), 0)::text`, repository).Scan(&record.Generation)
	case "visibility":
		err = q.QueryRow(ctx, `select visibility_checked_at from github_repository_generations
			where repository = $1 and visibility is not null`, repository).Scan(&record.ValidatedAt)
	case "proof":
		err = q.QueryRow(ctx, `select p.validated_at from github_reader_proofs p
			join github_connections c on c.issuer = p.issuer and c.subject = p.subject and c.github_user_id = p.github_user_id
			and c.connection_generation = p.connection_generation and c.token_generation = p.token_generation
			where p.repository = $1 and p.github_user_id = $2 and p.granted order by p.validated_at desc limit 1`, repository, githubUserID).Scan(&record.ValidatedAt)
	default:
		err = fmt.Errorf("read GitHub's authority for a test: no kind %q", kind)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return record, false, nil
	}
	return record, err == nil, err
}
