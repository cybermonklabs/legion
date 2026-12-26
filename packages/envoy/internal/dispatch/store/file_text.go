package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/filetext"
)

const WriteFileText = `
	update file_text set state = $3, text = $4, claimed_at = null
	 where artifact_id = $1 and number = $2 and state = 'pending'`

func FileTextColumns(content []byte) (state string, text *string) {
	if text, isText := filetext.Text(content); isText {
		return "text", &text
	}
	return "not_text", nil
}

type FileObjectOpener func(ctx context.Context, sha string) (io.ReadCloser, int64, error)

const FileTextBatch = 16

const claimFileTextsQuery = `
	update file_text set claimed_at = now()
	 where artifact_id in (
	       select artifact_id from file_text
	        where state = 'pending' and (claimed_at is null or claimed_at < now() - interval '1 minute')
	        order by owed_at desc, artifact_id
	        limit $1
	          for update skip locked)
	returning artifact_id::text, number`

const fileVersionBytesQuery = `select content, sha256, size from artifact_versions where artifact_id = $1 and number = $2`

const fileTextFailedQuery = `
	update file_text
	   set failures = failures + 1,
	       claimed_at = now() + least(interval '1 minute' * power(2, least(failures, 11)), interval '1 day') - interval '1 minute'
	 where artifact_id = $1 and number = $2 and state = 'pending'
	returning failures`

const fileReadTimeout = 50 * time.Second

type fileTextClaim struct {
	artifactID string
	number     int
}

func (s *Store) ExtractFileTexts(ctx context.Context, objects FileObjectOpener) (int, error) {
	claims, err := s.claimFileTexts(ctx)
	if err != nil {
		return 0, err
	}
	for _, claim := range claims {
		state, text, err := s.readFileText(ctx, objects, claim)
		if err != nil {
			if ctx.Err() != nil {
				return len(claims), ctx.Err()
			}
			var failures int
			switch err := s.Pool.QueryRow(ctx, fileTextFailedQuery, claim.artifactID, claim.number).Scan(&failures); {
			case errors.Is(err, pgx.ErrNoRows):
				continue
			case err != nil:
				return len(claims), fmt.Errorf("record the failed read of version %d of %s: %w", claim.number, claim.artifactID, err)
			}
			log := slog.Warn
			if failures <= 1 {
				log = slog.Error
			}
			log("dispatch: the file text extractor could not read a file version's bytes; it stays owed and is read again after its backoff",
				"artifact", claim.artifactID, "version", claim.number, "failures", failures, "error", err)
			continue
		}
		if _, err := s.Pool.Exec(ctx, WriteFileText, claim.artifactID, claim.number, state, text); err != nil {
			return len(claims), fmt.Errorf("write the file text of version %d of %s: %w", claim.number, claim.artifactID, err)
		}
	}
	return len(claims), nil
}

func (s *Store) claimFileTexts(ctx context.Context) ([]fileTextClaim, error) {
	rows, err := s.Pool.Query(ctx, claimFileTextsQuery, FileTextBatch)
	if err != nil {
		return nil, fmt.Errorf("claim the owed file texts: %w", err)
	}
	defer rows.Close()
	var claims []fileTextClaim
	for rows.Next() {
		var claim fileTextClaim
		if err := rows.Scan(&claim.artifactID, &claim.number); err != nil {
			return nil, fmt.Errorf("read a claimed file text: %w", err)
		}
		claims = append(claims, claim)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("claim the owed file texts: %w", err)
	}
	return claims, nil
}

var errNoFileBytes = errors.New("the version's row holds no bytes and names no object a file store holds")

func (s *Store) readFileText(ctx context.Context, objects FileObjectOpener, claim fileTextClaim) (string, *string, error) {
	var content []byte
	var sha *string
	var size *int64
	if err := s.Pool.QueryRow(ctx, fileVersionBytesQuery, claim.artifactID, claim.number).Scan(&content, &sha, &size); err != nil {
		return "", nil, fmt.Errorf("read the version's row: %w", err)
	}
	if content != nil {
		state, text := FileTextColumns(content)
		return state, text, nil
	}
	if objects == nil || sha == nil {
		return "", nil, errNoFileBytes
	}
	readCtx, cancel := context.WithTimeout(ctx, fileReadTimeout)
	defer cancel()
	body, objectSize, err := objects(readCtx, *sha)
	if err != nil {
		return "", nil, fmt.Errorf("open the object %s: %w", *sha, err)
	}
	defer body.Close()
	if size != nil && objectSize != *size {
		return "", nil, fmt.Errorf("the object %s is %d bytes and the row records %d", *sha, objectSize, *size)
	}
	text, isText, err := filetext.ReadText(body, objectSize)
	if err != nil {
		return "", nil, fmt.Errorf("read the object %s: %w", *sha, err)
	}
	if !isText {
		return "not_text", nil, nil
	}
	return "text", &text, nil
}
