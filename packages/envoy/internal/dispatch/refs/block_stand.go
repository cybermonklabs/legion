package refs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type blockStand struct {
	held          bool
	version       *int
	storeVersion  *int
	owed          bool
	owedRule      int
	latestIndexed *int
}

func (s blockStand) admits(version, rule int) bool {
	return !s.held || s.version == nil || *s.version < version ||
		*s.version == version && s.owed && (s.owedRule <= rule || s.storeVersion == nil || *s.storeVersion < version)
}

func (s blockStand) stale() bool {
	if s.storeVersion == nil || s.latestIndexed == nil {
		return s.storeVersion != nil || s.latestIndexed != nil
	}
	return *s.storeVersion != *s.latestIndexed
}

func (s blockStand) indexedAt(version, rule int) blockStand {
	latest := version
	if s.latestIndexed != nil && *s.latestIndexed > latest {
		latest = *s.latestIndexed
	}
	stand := blockStand{held: true, version: &version, storeVersion: &version, latestIndexed: &latest}
	if s.owed && s.owedRule > rule {
		stand.owed, stand.owedRule = true, s.owedRule
	}
	return stand
}

func readBlockStand(ctx context.Context, q store.Queryer, artifactID string) (blockStand, error) {
	var stand blockStand
	if err := q.QueryRow(ctx, `
		select v.artifact_id is not null, v.version, v.store_version, v.store_owed_at is not null,
		       coalesce(v.store_owed_rule, 1),
		       (select max(i.version) from document_indexed_versions i where i.artifact_id = d.id)
		from (select $1::uuid as id) d
		left join document_block_versions v on v.artifact_id = d.id
	`, artifactID).Scan(&stand.held, &stand.version, &stand.storeVersion, &stand.owed, &stand.owedRule, &stand.latestIndexed); err != nil {
		return blockStand{}, fmt.Errorf("read the version the blocks of %s stand at: %w", artifactID, err)
	}
	return stand, nil
}

func (b BlockIndexing) queueStand(batch *store.WriteBatch) {
	batch.Queue(fmt.Sprintf("record the blocks of %s indexed at version %d", b.artifactID, b.version),
		RevisionFenceStatement, b.artifactID, b.version, b.rule).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(nil); !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return fmt.Errorf("the revision fence refused the block index of %s at version %d: its document_block_versions row moved after the pass read it, and the pass commits nothing",
			b.artifactID, b.version)
	})
}

// RevisionFenceStatement is the revision fence's statement (queueStand), which binds the document
// as $1, the version the pass indexes as $2 and the pass's marking rule as $3. Its arm at the
// version the row already stands at is OwedMarkListed over the row: that arm holds the row's
// version equal to excluded.version, so the condition the owed listing reads (docs'
// owedDocuments) decides there whether the pass wins, and a change to that rule lands in the
// fence too. It is one of the statements that decide what a build of a marking rule owes, and it
// is named so the test that holds the rule to them reads it (docs'
// TestTheMarkingRuleNamesTheStatementsItMarksWith).
var RevisionFenceStatement = `
		insert into document_block_versions (artifact_id, version, store_version, windows_owed_at) values ($1, $2, $2, now())
		on conflict (artifact_id) do update set version = excluded.version, store_version = excluded.store_version,
			store_owed_at = case when document_block_versions.store_owed_rule <= $3 then null
				else document_block_versions.store_owed_at end,
			windows_owed_at = coalesce(document_block_versions.windows_owed_at, excluded.windows_owed_at)
		where document_block_versions.version is null or document_block_versions.version < excluded.version
		   or document_block_versions.version = excluded.version and ` + OwedMarkListed("document_block_versions", "$3") + `
		returning 1
	`

// BlockIndexMarkingRule is the version of the marking rule this build applies: what a block-index
// pass and the tick owe, which is which documents a build marks owed a block index
// (store_owed_at) and which comments its tick writes. A change of what a pass owes raises it, and
// TestTheMarkingRuleNamesTheStatementsItMarksWith holds it to the statements that decide it. A
// mark records the rule of the build that set it (store_owed_rule), and so do the block-index
// tick's cursor rows and the backfill's horizons (marking_rule, migration 20261120122600): a build
// starts reading the event log where a build or a backfill of its own rule left off and never
// where one of another rule did, since that build marked what its own rule owes and not what this
// one owes, and a pass of one rule clears no mark of a higher rule. Rule 1 is the first rule this
// code ships, so a build of rule 1 already honours the marks of every later rule. It is declared
// here, where docs and graphcensus both read it: docs' own tests import graphcensus, so graphcensus
// cannot import docs.
const BlockIndexMarkingRule = 1

// OwedMarkListed is the condition under which a pass of the marking rule rule, a SQL expression,
// lists as owed the document whose document_block_versions row row holds a mark of this build's
// (store_owed_at): a mark of rule or a lower rule (store_owed_rule), which is the pass's own to
// drain, and a mark of a higher rule only where the store last stated the document below its
// version (store_version null or below version), which is work of the pass's own there. A mark of
// a higher rule on a document whose stand is at its version is that rule's alone: a pass of a
// lower rule that listed it would index it, lose the fence's equal-version arm (queueStand) and
// list it again on every pass, and would count it in a backlog that only grows. The owed listing
// (docs' owedDocuments), its re-read under the owner's lock (docs' indexOwedDocument), the decisions
// step's restore (docs' issueRestore.indexHeldVersion), both readers of the backlog
// (OwedBlockIndexDebts, the count docs' ReconcileBlockIndex logs) and the revision fence at the
// version the row stands at (RevisionFenceStatement) read this one condition, so a build counts
// as its backlog exactly the documents it lists, and a pass wins the fence at that version exactly
// where a build of its rule lists the document.
func OwedMarkListed(row, rule string) string {
	return row + `.store_owed_at is not null and (` + row + `.store_owed_rule <= ` + rule +
		` or ` + row + `.store_version is null or ` + row + `.store_version < ` + row + `.version)`
}

// OwedRuleKept is the rule a statement that marks a document owed a block index at the marking
// rule rule, a SQL expression, writes into store_owed_rule of the document_block_versions row row:
// where a mark stands (store_owed_at), the higher of its rule and rule, so a mark of a higher rule
// stays that rule's to drain; where none stands, rule, whatever rule a mark cleared before left
// on the row, since the rule is read only where a mark stands. Every statement that keeps or
// raises the rule of a mark standing on the row reads this one text: docs'
// oweDocumentIndexStatement, RebuildMarkStatement and graphcensus's BlockBatchMarkStatement.
//
// row names the row as the statement reads it, or is empty where the statement names its columns
// unqualified.
func OwedRuleKept(row, rule string) string {
	return `case when ` + owedColumn(row, "store_owed_at") + ` is null then ` + rule +
		` else greatest(` + owedColumn(row, "store_owed_rule") + `, ` + rule + `) end`
}

// OwedMarkAbsent is the condition under which a statement that marks a document owed a block
// index at the marking rule rule, a SQL expression, reads the document_block_versions row row as
// holding no mark: the row holds none (store_owed_at null), or holds a mark of a lower rule, which
// the statement raises to rule and whose time it keeps. A mark of rule or a higher rule is left as
// it is, and so is its rule. docs' markVersionedDocuments, in its selection and its update alike,
// and graphcensus's StaleDocumentsStatement and StaleBatchMarkStatement read this one condition.
// row is as OwedRuleKept reads it.
func OwedMarkAbsent(row, rule string) string {
	return `(` + owedColumn(row, "store_owed_at") + ` is null or ` + owedColumn(row, "store_owed_rule") + ` < ` + rule + `)`
}

func owedColumn(row, column string) string {
	if row == "" {
		return column
	}
	return row + "." + column
}

// OwedBlockIndexDebtsOver is one row per document a build of the marking rule $1 owes a block
// index, read over a database that holds the mark's rule (store_owed_rule, migration
// 20261120122600) where markRule is true and holds artifact_retirements (migration
// 20261117002045) where retirements is true. Each row is dated by the write that owed it: the
// created_at of the latest markdown version the document holds, which is the version a tick would
// index, or the document's own created_at where it holds no markdown version at all.
//
// A document whose version is null is owed in every state. Where markRule is true, so is one that
// holds this build's own mark that such a build lists (store_owed_at, blockStand.owed,
// OwedMarkListed), and the text binds the marking rule as $1; where it is false, the text reads no
// mark and binds nothing. Where retirements is true, a retired document is no row of it, whatever
// its row holds (DocumentRetired): the block index's owed-document pass lists no retired
// document and writes nothing for it (docs' owedDocuments and indexOwedDocument), so a debt its
// row holds is counted by no reader of the backlog. Where it is false, the database holds no
// retired document, and the text leaves no document out. A statement that names a table or a
// column the database lacks fails as Postgres parses it, whatever its conditions, so the text names
// store_owed_rule only where markRule is true and artifact_retirements only where retirements is
// true.
//
// The window pass windows a retired document that holds block rows or an indexed version, from
// its latest version, and settles the window marker of one with neither, writing nothing else for
// it (documentsOwedWindowsQuery, SettleUnindexedDocumentWindows, docs' windowDocument).
//
// Nothing dates a null version - document_block_versions records no time it was set back to null
// (migration 0121) - so the date is derived, and this build's mark is dated the same way, which
// reads older than the mark, the safe direction for a backlog. The two readers of the backlog
// derive it from this one function: the tick's own logged figure (docs.ReconcileBlockIndex), which
// runs only on a migrated database and reads OwedBlockIndexDebts, and the one `envoy-dispatch
// census --store --sizing` prints for somebody holding the database and not the log
// (graphcensus's readBlockIndexBacklog). The sizing reads both schema flags and the version form
// from the catalogue. Each reader binds its marking rule as $1 where the text reads the mark.
func OwedBlockIndexDebtsOver(markRule, retirements bool, form versions.Form) string {
	owed := `b.version is null`
	if markRule {
		owed = `(` + owed + ` or ` + OwedMarkListed("b", "$1::integer") + `)`
	}
	debts := owedBlockIndexDebtsFrom(form) + `
		where ` + owed
	if retirements {
		debts += `
		  and not ` + DocumentRetired("b.artifact_id")
	}
	return debts
}

// OwedBlockIndexDebts is OwedBlockIndexDebtsOver a migrated database, which holds the mark's rule
// and artifact_retirements: the text the tick reads (docs.ReconcileBlockIndex), and the sizing
// reads on such a database. It binds the marking rule as $1.
var OwedBlockIndexDebts = OwedBlockIndexDebtsOver(true, true, versions.HeadForm)

func owedBlockIndexDebtsFrom(form versions.Form) string {
	return `
		select coalesce(
		         (select v.created_at from artifact_versions v
		          where v.artifact_id = b.artifact_id and ` + form.IsDocument("v") + `
		          order by v.number desc limit 1),
		         a.created_at) as owed_at
		from document_block_versions b
		left join artifacts a on a.id = b.artifact_id`
}

// OwedTimeText writes a time the block-index backlog is dated by as both of its readers print
// it - the tick's log line (docs.ReconcileBlockIndex) and the sizing's backlog lines
// (graphcensus) - so the two say one time in one spelling: UTC to the nanosecond, so two runs over
// one unchanged database print one byte sequence, and `none` where there is no such time, which a
// zero value would otherwise print as a date in the year 1.
func OwedTimeText(at time.Time) string {
	if at.IsZero() {
		return "none"
	}
	return at.UTC().Format(time.RFC3339Nano)
}
