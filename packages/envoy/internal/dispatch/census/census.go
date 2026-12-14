// Package census is the version census: a report, by document identity and with no document
// text, of what the capture records hold of each document's versions and decision Keeps.
// `envoy-dispatch census --versions` and the completion and daily log runner (cmd/dispatch's
// version_census_logs.go) read the same pages (ReadPage), add them up the same way (Totals) and
// render them with the same functions (WriteReport, WriteTotals, WriteLog, WriteLogTotals).
//
// The census writes nothing. It reads each document in a read-only repeatable-read transaction of
// its own, so each document's units stand at one cut, which the report names, and no transaction
// spans more than one document. It holds one page of identities at a time and no text.
package census

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Group is a class the census counts a version or a Keep in. Its String is the code the report
// and the logs name it by.
type Group uint8

const (
	// SourceWritten, SourceAuthDirectCut and SourceUploadPositiveOrigin are the Markdown versions
	// whose source holds that basis, each apart.
	SourceWritten Group = iota
	SourceAuthDirectCut
	SourceUploadPositiveOrigin
	// ClassifiedPreMigration and ClassifiedWindow are the Markdown versions with no source whose
	// classification records that bucket.
	ClassifiedPreMigration
	ClassifiedWindow
	// Unrecorded is a Markdown version with neither a source nor a classification.
	Unrecorded
	// FileVersion is a version that stores no Markdown. No source covers one, so it stays out of
	// the Markdown versions the groups above divide, and is no gap among them.
	FileVersion
	// LeadingMarkStamped and LeadingMarkUnstamped are the Markdown versions whose stored text
	// starts with U+FEFF, apart by whether the row carries its writer's renderer stamp.
	LeadingMarkStamped
	LeadingMarkUnstamped
	// KeepNative, KeepRecordedText and KeepUnconfirmed are the Keeps whose current input is of
	// that class. The class is the input's basis and its transfer outcome together, not whether
	// it holds a digest: a conversion whose transfer is unconfirmed is KeepUnconfirmed whatever
	// input and digest it captured.
	KeepNative
	KeepRecordedText
	KeepUnconfirmed
	// KeepOwed is a Keep with no current input that the Keep invalidation triggers owe
	// (decision_keep_owed), and KeepNoInput one with no input that nothing owes, as a Keep written
	// before the capture stands.
	KeepOwed
	KeepNoInput
	groupCount
)

var groupNames = [groupCount]string{
	"source_written", "source_auth_direct_cut", "source_upload_positive_origin",
	"classified_pre_migration", "classified_b_to_bprime_window", "unrecorded", "file_version",
	"leading_mark_stamped", "leading_mark_unstamped",
	"keep_native", "keep_recorded_text", "keep_unconfirmed_shown_changed", "keep_owed", "keep_no_input",
}

func (g Group) String() string { return groupNames[g] }

// Groups is every group, in the order the report and the totals list them.
func Groups() []Group {
	groups := make([]Group, groupCount)
	for i := range groups {
		groups[i] = Group(i)
	}
	return groups
}

// markdownVersion reports whether g divides the Markdown versions, the denominator of the source
// groups.
func (g Group) markdownVersion() bool { return g <= Unrecorded }

func (g Group) isKeep() bool { return g >= KeepNative }

// isKeepClass reports whether g is one of the three classes of a Keep's current input.
func (g Group) isKeepClass() bool { return g >= KeepNative && g <= KeepUnconfirmed }

// Unit is one version or Keep the census counted, by its identity.
type Unit struct {
	Group Group
	// Version is the version's number, for every group but the Keep groups.
	Version int
	// Renderer is a LeadingMarkStamped version's renderer stamp.
	Renderer int
	// BlockID is the Keep's block, for the Keep groups.
	BlockID string
	// Basis and Transfer are a Keep input's stored basis and transfer outcome, "" for a Keep that
	// is no conversion, for the three Keep class groups.
	Basis    store.KeepInputBasis
	Transfer store.KeepTransferOutcome
}

// Reason is why the census could not read a document.
type Reason string

// ReadCut is a document whose read the page's read deadline cut while it was the page's first:
// it had the page's whole budget, and the walk moves past it with its units unknown.
const ReadCut Reason = "read_cut"

// Observation is what the census read of one document, or why it could not read it.
type Observation struct {
	ArtifactID string
	// Cut is the document's snapshot as pg_current_snapshot writes it, the point each of its
	// units was read at; "" with Unknown.
	Cut string
	// Unknown is why the document was not read, "" where it was. A document not read is unknown,
	// never a document of no units.
	Unknown Reason
	Units   []Unit
	// Started is when the document's read transaction began, and Committed when it committed, on
	// the wall clock; a read that did not commit, Unknown's, has no Committed. A run that measures
	// a write beside the census compares them with its own times.
	Started, Committed time.Time
}

// ReportPage is the unit the CLI and the log runner walk the census in: at most the limit it was
// read with of observations, their grouped counts, the cursor the next page reads after, and
// whether the walk ends with it.
type ReportPage struct {
	Observations []Observation
	Deltas       Totals
	Next         string
	Complete     bool
}

func (p *ReportPage) add(o Observation) {
	p.Observations = append(p.Observations, o)
	p.Next = o.ArtifactID
	if o.Unknown != "" {
		p.Deltas.Unknown++
		return
	}
	p.Deltas.Documents++
	for _, u := range o.Units {
		p.Deltas.Groups[u.Group]++
	}
}

// ReadPage reads the documents after afterID, "" for the first, in id order, at most limit of
// them, each in a read-only repeatable-read transaction of its own; restorable documents, which
// the API hides, are among them.
//
// ctx's deadline is the page's read deadline, which its caller owns: the CLI gives each page 5 s,
// the log runner its claim's 4.5 s. Once it has passed, the page starts no further read. A
// document whose read it cuts ends the page before that document, which the next page reads
// first, unless it is the page's first, which had the whole budget: that document is an
// observation of ReadCut, and the page's cursor moves past it. Any other failure is an error,
// and a cancelled ctx is its error.
func ReadPage(ctx context.Context, db *store.Store, afterID string, limit int) (ReportPage, error) {
	if limit < 1 {
		return ReportPage{}, fmt.Errorf("read a census page of %d documents: a page holds one at least", limit)
	}
	ids, more, err := documentsAfter(ctx, db, afterID, limit)
	if err != nil {
		return ReportPage{}, err
	}
	page := ReportPage{Next: afterID}
	for i, id := range ids {
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return page, nil
			}
			return ReportPage{}, err
		}
		observation, err := readDocument(ctx, db, id)
		if err != nil {
			switch {
			case !errors.Is(ctx.Err(), context.DeadlineExceeded):
				return ReportPage{}, err
			case i > 0:
				return page, nil
			}
			page.add(Observation{ArtifactID: id, Unknown: ReadCut, Started: observation.Started})
			return page, nil
		}
		page.add(observation)
	}
	page.Complete = !more
	return page, nil
}

// documentsAfter is the ids of at most limit documents after afterID in id order, and whether
// more follow them. The first page has a statement of its own, so the keyset's always reads the
// primary key from afterID on, whatever plan a prepared statement settles on.
func documentsAfter(ctx context.Context, db *store.Store, afterID string, limit int) ([]string, bool, error) {
	var rows pgx.Rows
	var err error
	if afterID == "" {
		rows, err = db.Pool.Query(ctx, `select id::text from artifacts order by id limit $1`, limit+1)
	} else {
		rows, err = db.Pool.Query(ctx, `select id::text from artifacts where id > $1::uuid order by id limit $2`, afterID, limit+1)
	}
	if err != nil {
		return nil, false, fmt.Errorf("list the documents after %q: %w", afterID, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, false, fmt.Errorf("list the documents after %q: %w", afterID, err)
	}
	if len(ids) > limit {
		return ids[:limit], true, nil
	}
	return ids, false, nil
}

// readDocument reads artifactID's versions and Keeps against their capture records in one
// read-only repeatable-read transaction. The leading mark is read from the stored Markdown's
// first character alone (substr reads a slice of a stored value, where left reads it whole), so
// no text leaves the database. A read that fails still answers when it began.
func readDocument(ctx context.Context, db *store.Store, artifactID string) (Observation, error) {
	o := Observation{ArtifactID: artifactID, Started: time.Now()}
	tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return o, fmt.Errorf("open the census snapshot of document %s: %w", artifactID, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := tx.QueryRow(ctx, `select pg_current_snapshot()::text`).Scan(&o.Cut); err != nil {
		return o, fmt.Errorf("read the census snapshot of document %s: %w", artifactID, err)
	}
	if err := readVersions(ctx, tx, &o); err != nil {
		return o, err
	}
	if err := readKeeps(ctx, tx, &o); err != nil {
		return o, err
	}
	if err := tx.Commit(ctx); err != nil {
		return o, fmt.Errorf("end the census snapshot of document %s: %w", artifactID, err)
	}
	o.Committed = time.Now()
	return o, nil
}

func readVersions(ctx context.Context, tx pgx.Tx, o *Observation) error {
	rows, err := tx.Query(ctx, `
		select v.number, v.markdown is null, coalesce(substr(v.markdown, 1, 1) = chr(65279), false), v.renderer_version,
			s.basis, c.bucket
		from artifact_versions v
		left join artifact_version_sources s on s.artifact_id = v.artifact_id and s.version_number = v.number
		left join version_source_classifications c on c.artifact_id = v.artifact_id and c.version_number = v.number
		where v.artifact_id = $1::uuid
		order by v.number`, o.ArtifactID)
	if err != nil {
		return fmt.Errorf("read the versions of document %s: %w", o.ArtifactID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			number        int
			file, marked  bool
			renderer      *int
			basis, bucket *string
		)
		if err := rows.Scan(&number, &file, &marked, &renderer, &basis, &bucket); err != nil {
			return fmt.Errorf("read the versions of document %s: %w", o.ArtifactID, err)
		}
		group, err := versionGroup(file, basis, bucket)
		if err != nil {
			return fmt.Errorf("version %d of document %s: %w", number, o.ArtifactID, err)
		}
		o.Units = append(o.Units, Unit{Group: group, Version: number})
		switch {
		case !marked:
		case renderer != nil:
			o.Units = append(o.Units, Unit{Group: LeadingMarkStamped, Version: number, Renderer: *renderer})
		default:
			o.Units = append(o.Units, Unit{Group: LeadingMarkUnstamped, Version: number})
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the versions of document %s: %w", o.ArtifactID, err)
	}
	return nil
}

// versionGroup is the group of a version: a file version's, else its source's basis, else its
// classification's bucket, else Unrecorded. A basis or a bucket the census has no group for is an
// error, never a count in another group.
func versionGroup(file bool, basis, bucket *string) (Group, error) {
	switch {
	case file:
		return FileVersion, nil
	case basis != nil:
		switch store.SourceBasis(*basis) {
		case store.SourceWritten:
			return SourceWritten, nil
		case store.SourceAuthDirectCut:
			return SourceAuthDirectCut, nil
		case store.SourceUploadPositiveOrigin:
			return SourceUploadPositiveOrigin, nil
		}
		return 0, fmt.Errorf("its source holds basis %q, which this census has no group for", *basis)
	case bucket != nil:
		switch store.ClassificationBucket(*bucket) {
		case store.BucketPreMigration:
			return ClassifiedPreMigration, nil
		case store.BucketBToBPrimeWindow:
			return ClassifiedWindow, nil
		}
		return 0, fmt.Errorf("its classification holds bucket %q, which this census has no group for", *bucket)
	}
	return Unrecorded, nil
}

func readKeeps(ctx context.Context, tx pgx.Tx, o *Observation) error {
	rows, err := tx.Query(ctx, `
		select k.block_id, i.basis, i.transfer_outcome, o.block_id is not null
		from decision_keeps k
		left join decision_keep_inputs i on i.artifact_id = k.artifact_id and i.block_id = k.block_id
		left join decision_keep_owed o on o.artifact_id = k.artifact_id and o.block_id = k.block_id
		where k.artifact_id = $1::uuid
		order by k.block_id`, o.ArtifactID)
	if err != nil {
		return fmt.Errorf("read the Keeps of document %s: %w", o.ArtifactID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			block           string
			basis, transfer *string
			owed            bool
		)
		if err := rows.Scan(&block, &basis, &transfer, &owed); err != nil {
			return fmt.Errorf("read the Keeps of document %s: %w", o.ArtifactID, err)
		}
		unit := Unit{BlockID: block}
		switch {
		case basis != nil:
			unit.Basis = store.KeepInputBasis(*basis)
			if transfer != nil {
				unit.Transfer = store.KeepTransferOutcome(*transfer)
			}
			unit.Group, err = keepClass(unit.Basis, unit.Transfer)
			if err != nil {
				return fmt.Errorf("the Keep of block %q of document %s: %w", block, o.ArtifactID, err)
			}
		case owed:
			unit.Group = KeepOwed
		default:
			unit.Group = KeepNoInput
		}
		o.Units = append(o.Units, unit)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the Keeps of document %s: %w", o.ArtifactID, err)
	}
	return nil
}

// keepClass is the class of a Keep input of basis whose transfer outcome is transfer.
func keepClass(basis store.KeepInputBasis, transfer store.KeepTransferOutcome) (Group, error) {
	switch transfer {
	case "", store.KeepTransferMatched:
	case store.KeepTransferUnconfirmed:
		return KeepUnconfirmed, nil
	default:
		return 0, fmt.Errorf("its input holds transfer outcome %q, which this census has no group for", transfer)
	}
	switch basis {
	case store.KeepInputNative:
		return KeepNative, nil
	case store.KeepInputRecordedText:
		return KeepRecordedText, nil
	case store.KeepInputUnconfirmedShownChanged:
		return KeepUnconfirmed, nil
	}
	return 0, fmt.Errorf("its input holds basis %q, which this census has no group for", basis)
}
