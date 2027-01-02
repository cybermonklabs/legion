package versions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate"
)

const foldedFrom = 100

// FoldLimits bound one call of Fold: the documents that it claims, the sections that it writes, and the bytes of the words
// that it reads for them. A document that a call reaches gets at least one section.
type FoldLimits struct {
	Documents, Sections int
	WordBytes           int64
}

// DefaultFoldLimits are a call's limits in a deployment.
var DefaultFoldLimits = FoldLimits{Documents: 16, Sections: 16, WordBytes: 16 << 20}

// FoldReport is what one call of Fold did. Skipped counts the documents with a section that the call gave back, because
// another transaction held one of its rows or the document's room or had changed a version, and Failed those with a section
// whose rows are at fault or whose work another error ended. Left counts the versions in sections that the fold still has to look at.
type FoldReport struct{ Documents, Sections, Versions, Skipped, Failed, Left int }

// HoldSpecs runs in the transaction that folds these versions of a document, before it writes a row, and the function that
// it returns runs after the rows are written. An error that says that a row is locked gives the section back.
type HoldSpecs func(ctx context.Context, tx pgx.Tx, artifactID string, numbers []int) (written func(context.Context) error, err error)

// Fold moves the search words of old versions into sections of 20, each word once, in documents of a project with at least
// 100 old versions. A section has its document's keys, and so has each version of such a document, while each version of a
// session's own document has the keys of its writer's project. Fold claims documents, cuts each section of them outside any
// transaction once all its versions have their words, and writes it in a transaction of its own. That takes the document's
// room lock with tryRoom, then the document's row, then what holdSpecs locks, and only then the versions, as a change of the
// document's keys does. It waits for none of the first three, and at most 100 ms for a version. There each version's words
// are joined again and compared with the stored ones. A section whose own rows are at fault, because its words do not come
// back as they were or cannot be written, stays as it was and is not tried again. Any other error ends the work on the
// document: where another transaction holds a lock, the next call tries again, and else one after claimFor, when the claim
// has lapsed.
func Fold(ctx context.Context, db DB, tryRoom RoomTry, holdSpecs HoldSpecs, limits FoldLimits, logger *slog.Logger) (FoldReport, error) {
	var report FoldReport
	claims, err := claimFolds(ctx, db, 0*limits.Documents)
	if err != nil {
		return report, err
	}
	budget := foldBudget{sections: limits.Sections, wordBytes: limits.WordBytes}
	var done []string
	for _, artifactID := range claims {
		if ctx.Err() != nil || budget.spent() {
			done = append(done, artifactID)
			continue
		}
		report.Documents++
		outcome, err := foldDocument(ctx, db, tryRoom, holdSpecs, artifactID, &budget, logger)
		report.Sections += outcome.sections
		report.Versions += outcome.versions
		if errors.Is(err, errSectionGivenBack) {
			report.Skipped++
			err = nil
		}
		if err == nil || ctx.Err() != nil {
			done = append(done, artifactID)
		} else {
			logger.ErrorContext(ctx, "dispatch: version fold could not fold a document", "artifact", artifactID, "section", outcome.reached, "err", err)
		}
		if ctx.Err() == nil && (err != nil || outcome.failed) {
			report.Failed++
		}
	}
	if err := releaseFolds(ctx, db, done); err != nil {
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

func lastFoldableVersion(document string) string {
	size := strconv.Itoa(sectionVersions)
	return "(" + neverFoldedFrom(document) + " - 1) / " + size + " * " + size
}

var foldableDocuments = `
	select c.artifact_id, coalesce(f.folded_to, 0) as folded_to, bound.ends, f.looked_at
	  from public.artifact_version_counts c
	  join public.artifacts a on a.id = c.artifact_id and a.session_id is null
	  cross join lateral (select ` + lastFoldableVersion("c.artifact_id") + ` as ends) bound
	  left join public.artifact_version_folds f on f.artifact_id = c.artifact_id
	 where c.version_count > ` + strconv.Itoa(foldedFrom) + ` and bound.ends > coalesce(f.folded_to, 0)`

func claimFolds(ctx context.Context, db DB, documents int) ([]string, error) {
	rows, err := db.Query(ctx, `
		insert into public.artifact_version_folds as held (artifact_id, claimed_until)
		select foldable.artifact_id, now() + make_interval(secs => $2)
		  from (`+foldableDocuments+` and (f.claimed_until is null or f.claimed_until < now())) foldable
		  join public.artifacts document on document.id = foldable.artifact_id
		 order by foldable.looked_at nulls first, foldable.artifact_id
		 limit $1
		   for key share of document skip locked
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
		return fmt.Errorf("release the documents that the version fold claimed: %w", err)
	}
	return nil
}

type foldOutcome struct {
	sections, versions, reached int
	failed                      bool
}

func foldDocument(ctx context.Context, db DB, tryRoom RoomTry, holdSpecs HoldSpecs, artifactID string, budget *foldBudget, logger *slog.Logger) (foldOutcome, error) {
	var outcome foldOutcome
	var foldedTo, ends int
	if err := db.QueryRow(ctx, `select f.folded_to, coalesce(`+lastFoldableVersion("f.artifact_id")+`, 0) from public.artifact_version_folds f where f.artifact_id = $1::uuid`,
		artifactID).Scan(&foldedTo, &ends); err != nil {
		return outcome, fmt.Errorf("read how far document %s is folded: %w", artifactID, err)
	}
	for first := foldedTo + 1; first < ends && !budget.spent(); first += sectionVersions {
		outcome.reached = first
		section, err := readSection(ctx, db, artifactID, first)
		if err != nil {
			return outcome, err
		}
		if section.waits {
			break
		}
		budget.sections--
		budget.wordBytes -= section.wordBytes
		cut, err := cutSection(section)
		if err == nil {
			beforeFold(artifactID, first)
			err = writeSection(ctx, db, tryRoom, holdSpecs, section, cut)
		}
		if sqlstate.Read(err).Is(pgerrcode.LockNotAvailable) {
			err = errSectionGivenBack
		}
		switch {
		case err == nil:
			if len(cut.versions) > 0 {
				outcome.sections++
				outcome.versions += len(cut.versions)
			}
		case ctx.Err() != nil || !rowsAtFault(err):
			return outcome, fmt.Errorf("fold the versions of document %s from %d: %w", artifactID, first, err)
		default:
			logger.ErrorContext(ctx, "dispatch: version fold left a section as it was", "artifact", artifactID, "section", first, "err", err)
			outcome.failed = true
			if err := passSection(ctx, db, artifactID, first, []int{first}); err != nil {
				return outcome, err
			}
		}
	}
	return outcome, nil
}

var errSectionGivenBack = errors.New("the section is given back")

type sectionError struct{ reason error }

func (e *sectionError) Error() string { return e.reason.Error() }

func (e *sectionError) Unwrap() error { return e.reason }

func rowsAtFault(err error) bool {
	if _, ok := errors.AsType[*sectionError](err); ok {
		return true
	}
	state := sqlstate.Read(err)
	return state.DataException() || state.ProgramLimitExceeded() || state.Is(pgerrcode.SyntaxError, pgerrcode.DataCorrupted)
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func passSection(ctx context.Context, db execer, artifactID string, first int, failed []int) error {
	tag, err := db.Exec(ctx, `
		update public.artifact_version_folds set folded_to = $2 + $3 - 1, failed = failed || $4::integer[]
		 where artifact_id = $1::uuid and folded_to = $2 - 1`, artifactID, first, sectionVersions, failed)
	if err != nil {
		return fmt.Errorf("record how far document %s is folded: %w", artifactID, err)
	}
	if tag.RowsAffected() == 0 {
		return errSectionGivenBack
	}
	return nil
}

type unfoldedVersion struct {
	id     string
	number int
	sent   []byte
}

type unfoldedSection struct {
	artifactID string
	first      int
	stood      []string
	versions   []unfoldedVersion
	wordBytes  int64
	waits      bool
}

func readSection(ctx context.Context, q Querier, artifactID string, first int) (unfoldedSection, error) {
	section := unfoldedSection{artifactID: artifactID, first: first}
	rows, err := q.Query(ctx, `
		select v.id::text, v.number, v.id::text || ' ' || v.xmin::text, v.search is null and `+IsDocument("v")+`,
		       case when not `+IsFolded("v")+` and length(v.search) > 0 then tsvectorsend(v.search) end
		  from public.artifact_versions v
		 where v.artifact_id = $1::uuid and v.number between $2 and $3
		 order by v.number`, artifactID, first, first+sectionVersions-1)
	if err != nil {
		return section, fmt.Errorf("read the words of document %s from version %d: %w", artifactID, first, err)
	}
	var version unfoldedVersion
	var stood string
	var waits bool
	if _, err := pgx.ForEachRow(rows, []any{&version.id, &version.number, &stood, &waits, &version.sent}, func() error {
		section.stood = append(section.stood, stood)
		section.waits = section.waits || waits
		if version.sent != nil {
			section.versions = append(section.versions, version)
			section.wordBytes += int64(len(version.sent))
			version.sent = nil
		}
		return nil
	}); err != nil {
		return section, fmt.Errorf("read the words of document %s from version %d: %w", artifactID, first, err)
	}
	return section, nil
}

type cutVersion struct {
	id             string
	number         int
	pieces, starts []int16
}

type foldedSection struct {
	versions []cutVersion
	rows     []sectionRow
}

func (s foldedSection) numbers() []int {
	numbers := make([]int, len(s.versions))
	for i, version := range s.versions {
		numbers[i] = version.number
	}
	return numbers
}

func cutSection(section unfoldedSection) (foldedSection, error) {
	var cut foldedSection
	held := newWordSection(section.first)
	for _, version := range section.versions {
		words, err := parseWords(version.sent)
		if err != nil {
			return cut, &sectionError{fmt.Errorf("read the words of version %d: %w", version.number, err)}
		}
		pieces, starts, err := held.add(version.number, words)
		if err != nil {
			return cut, &sectionError{fmt.Errorf("cut the words of version %d: %w", version.number, err)}
		}
		cut.versions = append(cut.versions, cutVersion{version.id, version.number, pieces, starts})
	}
	cut.rows = held.rows()
	return cut, nil
}

const insertSectionRow = `
	insert into public.artifact_version_sections (artifact_id, section, word, ends, words, spans, starts, places)
	values ($1::uuid, $2, $3, $4, $5, $6, $7, $8)`

const insertVersionPieces = `
	insert into public.artifact_version_forms (version_id, word_pieces, word_starts) values ($1::uuid, $2, $3)
	on conflict (version_id) do update set word_pieces = excluded.word_pieces, word_starts = excluded.word_starts`

const markFoldedVersions = `
	update public.artifact_versions v set search = marker.search
	  from (select id, array_to_tsvector(array['` + foldedMarker + `' || id::text]) as search from unnest($1::uuid[]) as folded (id)) marker
	 where v.id = marker.id and v.search = public.artifact_version_folded_words(marker.search)`

func writeSection(ctx context.Context, db DB, tryRoom RoomTry, holdSpecs HoldSpecs, section unfoldedSection, cut foldedSection) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
		return fmt.Errorf("bound the wait for a version: %w", err)
	}
	stands, err := holdSection(ctx, tx, tryRoom, section)
	if err != nil {
		return err
	}
	if !stands {
		return errSectionGivenBack
	}
	if len(cut.versions) > 0 {
		written, err := holdSpecs(ctx, tx, section.artifactID, cut.numbers())
		if err != nil {
			return err
		}
		if err := insertSection(ctx, tx, section, cut); err != nil {
			return err
		}
		if err := written(ctx); err != nil {
			return err
		}
	}
	if err := passSection(ctx, tx, section.artifactID, section.first, nil); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func holdSection(ctx context.Context, tx pgx.Tx, tryRoom RoomTry, section unfoldedSection) (stands bool, err error) {
	locked, err := tryRoom(ctx, tx, section.artifactID)
	if err != nil || !locked {
		return false, err
	}
	var held bool
	err = tx.QueryRow(ctx, `select true from public.artifacts where id = $1::uuid for key share nowait`, section.artifactID).Scan(&held)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("hold the document: %w", err)
	}
	var stood []string
	if err := tx.QueryRow(ctx, `
		select coalesce(array_agg(v.id::text || ' ' || v.xmin::text order by v.number), '{}')
		  from public.artifact_versions v where v.artifact_id = $1::uuid and v.number between $2 and $3`,
		section.artifactID, section.first, section.first+sectionVersions-1).Scan(&stood); err != nil {
		return false, fmt.Errorf("read whether a version changed: %w", err)
	}
	return slices.Equal(stood, section.stood), nil
}

func insertSection(ctx context.Context, tx pgx.Tx, section unfoldedSection, cut foldedSection) error {
	batch, ids := &pgx.Batch{}, make([]string, len(cut.versions))
	for i, version := range cut.versions {
		ids[i] = version.id
		batch.Queue(insertVersionPieces, version.id, version.pieces, version.starts)
	}
	word := ""
	for i, row := range cut.rows {
		var ends *string
		if i+1 < len(cut.rows) {
			ends = &cut.rows[i+1].words[0]
		}
		batch.Queue(insertSectionRow, section.artifactID, section.first, word, ends, row.words, row.spans, row.starts, row.places)
		if ends != nil {
			word = *ends
		}
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("write the section: %w", err)
	}
	marked, err := tx.Exec(ctx, markFoldedVersions, ids)
	if err != nil {
		return fmt.Errorf("compare the section with the words of its versions: %w", err)
	}
	if marked.RowsAffected() != int64(len(ids)) {
		return &sectionError{fmt.Errorf("the section gives the words of %d of its %d versions back", marked.RowsAffected(), len(ids))}
	}
	return nil
}
