package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

// VersionWithoutWords names a stored document version whose search words are not made yet.
type VersionWithoutWords struct {
	ID, ArtifactID string
	Number         int
}

// VersionsWithoutWords is what one read of the document versions without search words found. Others is how many of them
// the caller did not ask to leave out. Of those it reads the oldest thousand alone, so where more wait, Versions, Others
// and Bytes say how much waits at least. Oldest is the time of the oldest version that it read. Full is whether so many
// versions or so much text waits, or one for so long, that a save makes its own words (document_version_words_may_wait).
type VersionsWithoutWords struct {
	Versions, Others int
	Bytes            int64
	Oldest           time.Time
	Full             bool
}

const versionsWithoutWordsQuery = `
	select count(*), count(*) filter (where v.other), coalesce(sum(v.bytes), 0),
	       coalesce(min(v.created_at), 'epoch'), not document_version_words_may_wait()
	  from ((select true as other, v.created_at, octet_length(v.markdown) as bytes
	           from artifact_versions v
	          where v.search is null and v.mime is null and v.id <> all($1::uuid[])
	          order by v.created_at limit 1000)
	        union all
	        select false, v.created_at, octet_length(v.markdown)
	          from artifact_versions v
	         where v.id = any($1::uuid[]) and v.search is null and v.mime is null) v`

// VersionsWithoutWords reads the document versions that stand without their search words, and takes no lock.
func (s *Store) VersionsWithoutWords(ctx context.Context, beside ...string) (waiting VersionsWithoutWords, err error) {
	err = s.Pool.QueryRow(ctx, versionsWithoutWordsQuery, append([]string{}, beside...)).
		Scan(&waiting.Versions, &waiting.Others, &waiting.Bytes, &waiting.Oldest, &waiting.Full)
	if err != nil {
		return VersionsWithoutWords{}, fmt.Errorf("read the document versions without search words: %w", err)
	}
	return waiting, nil
}

const versionWordsLease = "version-words:"

const oldestVersionsWithoutWordsQuery = `
	select v.id::text, v.artifact_id::text, v.number
	  from artifact_versions v
	 where v.search is null and v.mime is null and v.id <> all($1::uuid[])
	 order by v.created_at limit 32`

var fillVersionWordsQuery = `
	with made as materialized (
	  select v.id, document_version_words(coalesce(` + versions.TextOf("v") + `, '')) as words
	    from artifact_versions v where v.id = $1::uuid and v.search is null
	)
	update artifact_versions v set search = made.words from made where v.id = made.id and v.search is null`

const fillNewestVersionWordsQuery = `
	update document_search d set search = v.search
	  from artifact_versions v
	 where d.artifact_id = $1::uuid and d.number = $2 and d.search is null
	   and v.artifact_id = d.artifact_id and v.number = d.number`

// FillVersionWords makes the search words of the document version that waits longest for them, in a transaction of its
// own, and answers which one it was: none where each version that waits is in the hands of another transaction. It leaves
// out the versions of beside. A failure to make a version's words names the version too.
//
// The transaction holds a lease of the version's own (duty.TryTransactionLease), which only this function takes, so two
// never make the same words. It makes them before it locks a row: a large text takes a second or more, and a request that
// writes the version's row, such as the delete of a comment, must not wait for that. The row, and that of document_search,
// which the next save of the document writes, are locked only while the finished words are stored. Where such a save came
// first, document_search names the newer version and keeps what that save wrote.
func (s *Store) FillVersionWords(ctx context.Context, beside ...string) (filled VersionWithoutWords, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return VersionWithoutWords{}, fmt.Errorf("begin the search words of a document version: %w", err)
	}
	defer tx.Rollback(ctx)
	filled, err = claimVersionWithoutWords(ctx, tx, beside)
	if err != nil || filled.ID == "" {
		return VersionWithoutWords{}, err
	}
	if _, err := tx.Exec(ctx, fillVersionWordsQuery, filled.ID); err != nil {
		return filled, fmt.Errorf("make the search words of version %d of document %s: %w", filled.Number, filled.ArtifactID, err)
	}
	if err := fillNewestVersionWords(ctx, tx, filled); err != nil {
		return filled, err
	}
	if err := tx.Commit(ctx); err != nil {
		return filled, fmt.Errorf("commit the search words of version %d of document %s: %w", filled.Number, filled.ArtifactID, err)
	}
	return filled, nil
}

func claimVersionWithoutWords(ctx context.Context, tx pgx.Tx, beside []string) (VersionWithoutWords, error) {
	rows, err := tx.Query(ctx, oldestVersionsWithoutWordsQuery, append([]string{}, beside...))
	if err != nil {
		return VersionWithoutWords{}, fmt.Errorf("read the oldest document versions without search words: %w", err)
	}
	waiting, err := pgx.CollectRows(rows, pgx.RowToStructByPos[VersionWithoutWords])
	if err != nil {
		return VersionWithoutWords{}, fmt.Errorf("read the oldest document versions without search words: %w", err)
	}
	for _, version := range waiting {
		if held, err := duty.TryTransactionLease(ctx, tx, versionWordsLease+version.ID); err != nil || held {
			return version, err
		}
	}
	return VersionWithoutWords{}, nil
}

func fillNewestVersionWords(ctx context.Context, tx pgx.Tx, filled VersionWithoutWords) error {
	if _, err := tx.Exec(ctx, fillNewestVersionWordsQuery, filled.ArtifactID, filled.Number); err != nil {
		return fmt.Errorf("give the search words of version %d to the searches of document %s: %w", filled.Number, filled.ArtifactID, err)
	}
	return nil
}
