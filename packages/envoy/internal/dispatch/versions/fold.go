package versions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

const foldedFrom = 100

// FoldLimits bound one call of Fold: the documents that it claims, the sections that it writes, and the bytes of the words
// that it reads for them. A document that a call reaches gets at least one section.
type FoldLimits struct {
	Documents, Sections int
	WordBytes           int64
}

// DefaultFoldLimits are a call's limits in a deployment. A save of a document waits while its sections are written.
var DefaultFoldLimits = FoldLimits{Documents: 16, Sections: 16, WordBytes: 16 << 20}

// FoldReport is what one call of Fold did. Skipped counts the documents whose room another transaction held, and Failed
// those with a section that did not give its words back or whose work an error rolled back, named in FailedArtifacts. Left
// counts the versions in sections that the fold still has to look at.
type FoldReport struct {
	Documents, Sections, Versions, Skipped, Failed, Left int
	FailedArtifacts                                      []string
}

// Folded runs in the transaction that folded these versions of a document, after their rows are written.
type Folded func(ctx context.Context, tx pgx.Tx, artifactID string, numbers []int) error

// Fold moves the search words of old versions into sections of 20, each word once, in documents with at least 100 old
// versions. It claims documents, and for each it tries the room lock with tryRoom and writes the sections in one
// transaction. A section is written once all its versions have their words. In the same transaction each version's words are
// joined again and compared with the stored ones. A section that differs is taken back, its versions keep their own words,
// and it is not tried again. Any other error rolls back the document alone, whose claim then lapses after claimFor.
func Fold(ctx context.Context, db DB, tryRoom RoomTry, folded Folded, limits FoldLimits, logger *slog.Logger) (FoldReport, error) {
	var report FoldReport
	claims, err := claimFolds(ctx, db, limits.Documents)
	if err != nil {
		return report, err
	}
	budget := foldBudget{sections: limits.Sections, wordBytes: limits.WordBytes}
	var unreached []string
	for _, artifactID := range claims {
		if ctx.Err() != nil || budget.spent() {
			unreached = append(unreached, artifactID)
			continue
		}
		report.Documents++
		done, err := foldDocument(ctx, db, tryRoom, folded, artifactID, &budget, logger)
		if ctx.Err() != nil {
			unreached = append(unreached, artifactID)
			continue
		}
		if err != nil {
			logger.ErrorContext(ctx, "dispatch: version fold could not fold a document", "artifact", artifactID, "err", err)
		}
		if err != nil || done.failed {
			report.Failed++
			report.FailedArtifacts = append(report.FailedArtifacts, artifactID)
		}
		if done.skipped {
			report.Skipped++
			unreached = append(unreached, artifactID)
		}
		report.Sections += done.sections
		report.Versions += done.versions
	}
	if err := releaseFolds(ctx, db, unreached); err != nil {
		return report, err
	}
	if err := db.QueryRow(ctx, `select coalesce(sum(ends - folded_to), 0) from (`+foldableDocuments+`) foldable`).Scan(&report.Left); err != nil {
		return report, fmt.Errorf("count the versions that the version fold still has to look at: %w", err)
	}
	return report, nil
}

type foldBudget struct {
	sections  int
	wordBytes int64
}

func (b foldBudget) spent() bool { return b.sections <= 0 || b.wordBytes <= 0 }

func neverFoldedFrom(document string) string {
	return "(select kept.number from public.artifact_versions kept where kept.artifact_id = " + document + " and kept.search is not null order by kept.number desc limit 1)"
}

var foldableDocuments = `
	select c.artifact_id, coalesce(f.folded_to, 0) as folded_to, bound.ends, f.looked_at
	  from public.artifact_version_counts c
	  cross join lateral (select (` + neverFoldedFrom("c.artifact_id") + ` - 1) / ` + strconv.Itoa(sectionVersions) + ` * ` + strconv.Itoa(sectionVersions) + ` as ends) bound
	  left join public.artifact_version_folds f on f.artifact_id = c.artifact_id
	 where c.version_count > ` + strconv.Itoa(foldedFrom) + ` and bound.ends > coalesce(f.folded_to, 0)`

func claimFolds(ctx context.Context, db DB, documents int) ([]string, error) {
	rows, err := db.Query(ctx, `
		insert into public.artifact_version_folds as held (artifact_id, claimed_until)
		select foldable.artifact_id, now() + make_interval(secs => $2)
		  from (`+foldableDocuments+` and (f.claimed_until is null or f.claimed_until < now())) foldable
		 order by foldable.looked_at nulls first, foldable.artifact_id
		 limit $1
		on conflict (artifact_id) do update set claimed_until = excluded.claimed_until
		 where held.claimed_until is null or held.claimed_until < now()
		returning artifact_id::text`, documents, claimFor.Seconds())
	if err != nil {
		return nil, fmt.Errorf("claim the documents to fold: %w", err)
	}
	claims, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("claim the documents to fold: %w", err)
	}
	return claims, nil
}

func releaseFolds(ctx context.Context, db DB, artifactIDs []string) error {
	if len(artifactIDs) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := db.Exec(ctx, `update public.artifact_version_folds set claimed_until = null, looked_at = now() where artifact_id = any($1::uuid[])`, artifactIDs); err != nil {
		return fmt.Errorf("release the documents that the version fold did not reach: %w", err)
	}
	return nil
}

type foldOutcome struct {
	sections, versions int
	skipped, failed    bool
}

func foldDocument(ctx context.Context, db DB, tryRoom RoomTry, folded Folded, artifactID string, budget *foldBudget, logger *slog.Logger) (foldOutcome, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return foldOutcome{}, fmt.Errorf("begin the fold of document %s: %w", artifactID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	locked, err := tryRoom(ctx, tx, artifactID)
	if err != nil {
		return foldOutcome{}, fmt.Errorf("lock the room of document %s: %w", artifactID, err)
	}
	if !locked {
		return foldOutcome{skipped: true}, nil
	}
	var foldedTo, ends int
	if err := tx.QueryRow(ctx, `select f.folded_to, coalesce((`+neverFoldedFrom("f.artifact_id")+` - 1) / $2 * $2, 0) from public.artifact_version_folds f where f.artifact_id = $1::uuid`,
		artifactID, sectionVersions).Scan(&foldedTo, &ends); err != nil {
		return foldOutcome{}, fmt.Errorf("read how far document %s is folded: %w", artifactID, err)
	}
	var outcome foldOutcome
	var failed, numbers []int
	for first := foldedTo + 1; first < ends && !budget.spent(); first += sectionVersions {
		versions, bytes, waits, err := readSection(ctx, tx, artifactID, first)
		if err != nil {
			return foldOutcome{}, err
		}
		if waits {
			break
		}
		budget.sections--
		budget.wordBytes -= bytes
		wrote, err := foldSection(ctx, tx, artifactID, first, versions)
		var differs *wordsDifferError
		switch {
		case errors.As(err, &differs):
			logger.ErrorContext(ctx, "dispatch: version fold left a section as it was", "artifact", artifactID, "section", first, "err", err)
			failed = append(failed, first)
		case err != nil:
			return foldOutcome{}, fmt.Errorf("fold the versions of document %s from %d: %w", artifactID, first, err)
		case len(wrote) > 0:
			outcome.sections++
			numbers = append(numbers, wrote...)
		}
		foldedTo = first + sectionVersions - 1
		duringFold(artifactID, first)
	}
	if len(numbers) > 0 {
		if err := folded(ctx, tx, artifactID, numbers); err != nil {
			return foldOutcome{}, err
		}
	}
	if _, err := tx.Exec(ctx, `
		update public.artifact_version_folds set folded_to = $2, failed = failed || $3::integer[], claimed_until = null, looked_at = now()
		 where artifact_id = $1::uuid`, artifactID, foldedTo, failed); err != nil {
		return foldOutcome{}, fmt.Errorf("record how far document %s is folded: %w", artifactID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return foldOutcome{}, fmt.Errorf("commit the fold of document %s: %w", artifactID, err)
	}
	outcome.versions, outcome.failed = len(numbers), len(failed) > 0
	return outcome, nil
}

type unfoldedVersion struct {
	id     string
	number int
	sent   []byte
}

func readSection(ctx context.Context, tx pgx.Tx, artifactID string, first int) (versions []unfoldedVersion, bytes int64, waits bool, err error) {
	rows, err := tx.Query(ctx, `
		select v.id::text, v.number, v.search is null and `+IsDocument("v")+`, case when not `+IsFolded("v")+` then tsvectorsend(v.search) end
		  from public.artifact_versions v
		 where v.artifact_id = $1::uuid and v.number between $2 and $3
		 order by v.number`, artifactID, first, first+sectionVersions-1)
	if err != nil {
		return nil, 0, false, fmt.Errorf("read the words of document %s from version %d: %w", artifactID, first, err)
	}
	defer rows.Close()
	for rows.Next() {
		var version unfoldedVersion
		var waiting bool
		if err := rows.Scan(&version.id, &version.number, &waiting, &version.sent); err != nil {
			return nil, 0, false, fmt.Errorf("read the words of document %s from version %d: %w", artifactID, first, err)
		}
		waits = waits || waiting
		if version.sent != nil {
			versions = append(versions, version)
			bytes += int64(len(version.sent))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, fmt.Errorf("read the words of document %s from version %d: %w", artifactID, first, err)
	}
	return versions, bytes, waits, nil
}

type wordsDifferError struct{ reason error }

func (e *wordsDifferError) Error() string { return e.reason.Error() }

func (e *wordsDifferError) Unwrap() error { return e.reason }

const insertSectionRow = `
	insert into public.artifact_version_sections (artifact_id, section, word, words, spans, starts, places)
	values ($1::uuid, $2, $3, $4, $5, $6, $7)`

const insertVersionPieces = `
	insert into public.artifact_version_forms (version_id, word_pieces, word_starts) values ($1::uuid, $2, $3)
	on conflict (version_id) do update set word_pieces = excluded.word_pieces, word_starts = excluded.word_starts`

const markFoldedVersions = `
	update public.artifact_versions v set search = marker.search
	  from (select id, array_to_tsvector(array['` + foldedMarker + `' || id::text]) as search from unnest($1::uuid[]) as folded (id)) marker
	 where v.id = marker.id and v.search = public.artifact_version_folded_words(marker.search)
	returning v.number`

func foldSection(ctx context.Context, outer pgx.Tx, artifactID string, first int, versions []unfoldedVersion) ([]int, error) {
	if len(versions) == 0 {
		return nil, nil
	}
	section, batch, ids := newWordSection(first), &pgx.Batch{}, make([]string, len(versions))
	for i, version := range versions {
		words, err := parseWords(version.sent)
		if err != nil {
			return nil, fmt.Errorf("read the words of version %d: %w", version.number, err)
		}
		pieces, starts, err := section.add(version.number, words)
		if err != nil {
			return nil, &wordsDifferError{fmt.Errorf("version %d: %w", version.number, err)}
		}
		ids[i] = version.id
		batch.Queue(insertVersionPieces, version.id, pieces, starts)
	}
	for _, row := range section.rows() {
		batch.Queue(insertSectionRow, artifactID, first, row.words[0], row.words, row.spans, row.starts, row.places)
	}
	tx, err := outer.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, fmt.Errorf("write the section: %w", err)
	}
	rows, err := tx.Query(ctx, markFoldedVersions, ids)
	if err != nil {
		return nil, fmt.Errorf("compare the section with the words of its versions: %w", err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, fmt.Errorf("compare the section with the words of its versions: %w", err)
	}
	if len(numbers) != len(versions) {
		return nil, &wordsDifferError{fmt.Errorf("the section gives the words of %d of its %d versions back", len(numbers), len(versions))}
	}
	return numbers, tx.Commit(ctx)
}
