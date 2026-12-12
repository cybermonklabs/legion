package graphcensus

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The store census's reading of a document that is not retired (refs.DocumentRetired) and still
// owes its block index (document_block_versions.version null). Until the block-index
// reconciliation indexes such a document, the write that accepted its latest version leaves
// nodes and tuples that no row projects yet, and rows of the blocks it removed.
// The census leaves out each difference of the block and block_ref kinds in such a document and
// counts it (projection.nodeLeftOut,
// projection.rowLeftOut, KindReport.LeftOut), which refuses nothing, and names as a difference of
// its own each such document whose debt is older than its bound (StoreReport.Overdue).

// OwedDebt is one document's block-index debt as the census dates it (owedSinceRead): the
// document's id, when the uninterrupted debt began, and its age at the census's snapshot.
type OwedDebt struct {
	Document string
	Since    time.Time
	Age      time.Duration
}

// owedSince is the time a document's uninterrupted block-index debt runs from, an expression over
// the names owedSinceRead reads: the earlier of the debt's mark, store_owed_at, where the document
// holds one, and the created_at of its first markdown version above the newest version
// document_indexed_versions records for it; where it holds neither, its latest markdown version's;
// and where it holds no markdown version at all, its own created_at.
const owedSince = `coalesce(least(b.store_owed_at, first_owed.created_at), latest.created_at, a.created_at)`

// owedDating is the expression the census dates each block-index debt by and the documents whose
// debts it dates, under hooks: owedSince, and leftOutIn, the documents it left a difference out of,
// unless hooks name others (censusHooks.owedSince, censusHooks.owedDocuments).
func (h censusHooks) owedDating(leftOutIn []string) (string, []string) {
	since, documents := owedSince, leftOutIn
	if h.owedSince != "" {
		since = h.owedSince
	}
	if h.owedDocuments != nil {
		documents = h.owedDocuments
	}
	return since, documents
}

// readOverdue is each of documents, by the census's own reading the documents it left a
// difference out of, whose block-index debt is older than bound at the census's snapshot, oldest
// first, each dated by since (owedSinceRead) and aged against the snapshot's own time. Every
// document the census left a difference out of still owes its block index, since only such a
// document has a difference left out.
func readOverdue(ctx context.Context, tx pgx.Tx, documents []string, bound time.Duration, since string) ([]OwedDebt, error) {
	if len(documents) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, owedSinceRead(since), documents)
	if err != nil {
		return nil, fmt.Errorf("date the block-index debts of the documents the census left differences out of: %w", err)
	}
	defer rows.Close()
	var overdue []OwedDebt
	for rows.Next() {
		var debt OwedDebt
		var at time.Time
		if err := rows.Scan(&debt.Document, &debt.Since, &at); err != nil {
			return nil, fmt.Errorf("date a document's block-index debt: %w", err)
		}
		if debt.Age = at.Sub(debt.Since); debt.Age > bound {
			overdue = append(overdue, debt)
		}
	}
	return overdue, rows.Err()
}

// owedSinceRead dates the uninterrupted block-index debt of each document of $1 that is not
// retired (refs.DocumentRetired) and still owes its block index (document_block_versions.version
// null) by since, an expression over its names: b, the document's document_block_versions row; a,
// its artifacts row; first_owed, its first markdown version numbered above the newest version
// document_indexed_versions records for it, or
// its first where that table records none; and latest, its latest markdown version - answering
// (artifact_id, since, now) in order of since: now is the census's transaction's own time, the
// snapshot's.
//
// The census dates it by owedSince. A mark keeps the time it holds once it stands (docs'
// oweDocumentIndexStatement, refs.RebuildMarkStatement, docs' roll, StaleBatchMarkStatement and
// BlockBatchMarkStatement), and every index writes document_indexed_versions, so neither a later
// write nor a mark with no new version moves that time. A document that holds no markdown version
// is dated from its own created_at, as the block-index tick dates such a debt
// (refs.OwedBlockIndexDebts): such a document holds no block, so nothing is left out of it, and the
// census dates no debt of it. That is not the age the tick logs, which runs from the latest
// markdown version.
func owedSinceRead(since string) string {
	return `
		select b.artifact_id::text, ` + since + ` as since, now()
		from document_block_versions b
		join artifacts a on a.id = b.artifact_id
		left join lateral (
			select v.created_at from artifact_versions v
			where v.artifact_id = b.artifact_id and v.markdown is not null
			  and v.number > coalesce((select max(i.version) from document_indexed_versions i
			                           where i.artifact_id = b.artifact_id), 0)
			order by v.number limit 1
		) first_owed on true
		left join lateral (
			select v.created_at from artifact_versions v
			where v.artifact_id = b.artifact_id and v.markdown is not null
			order by v.number desc limit 1
		) latest on true
		where b.artifact_id = any($1::uuid[]) and b.version is null
		  and not ` + refs.DocumentRetired("b.artifact_id") + `
		order by since, b.artifact_id`
}

// foundSide is what one pass over a read of one direction's differences answers (foundCounts):
// how many differences it holds, how many it leaves out, and each document, by id, it left one
// out of.
type foundSide struct {
	Held      int64    `json:"held"`
	LeftOut   int64    `json:"left_out"`
	Documents []string `json:"documents"`
}

// foundCounts is one pass over found, a read of one direction's differences, that answers a
// foundSide as one jsonb value: the differences whose left_out column is null, which it holds,
// those whose column names a document, which it leaves out, and those documents, each once.
func foundCounts(found string) string {
	return `select jsonb_build_object(
			'held', count(*) filter (where found.left_out is null),
			'left_out', count(*) filter (where found.left_out is not null),
			'documents', coalesce(jsonb_agg(distinct found.left_out) filter (where found.left_out is not null), '[]'::jsonb))
		from (` + found + `) found`
}

// leftOutColumn is the left_out column of a read of differences: predicate, over that read's own
// names, one of a kind's left-out predicates (projection.nodeLeftOut, projection.rowLeftOut), which
// answers the id of the document the difference is left out in and null where it is not left out,
// or a null for a kind that leaves none out.
func leftOutColumn(predicate string) string {
	if predicate == "" {
		return `null::uuid as left_out`
	}
	return `(` + predicate + `) as left_out`
}

// writeOverdue prints the first reportedDifferences of the documents whose block-index debt is
// older than bound, each a difference named with its id, the time its debt began and its owed age
// in whole seconds, and how many more there are.
func writeOverdue(w io.Writer, bound time.Duration, overdue []OwedDebt) {
	for index, debt := range overdue {
		if index == reportedDifferences {
			fmt.Fprintf(w, "census: store owed_past_bound and %s more difference(s) not printed\n",
				pgmigrate.Thousands(int64(len(overdue)-index)))
			return
		}
		fmt.Fprintf(w, "census: store owed_past_bound difference at document %s: its block-index debt runs from %s, owed_age_seconds=%.0f past bound_seconds=%.0f\n",
			debt.Document, refs.OwedTimeText(debt.Since), debt.Age.Seconds(), bound.Seconds())
	}
}

// StoreCensusForTest is StoreCensus without the sizing, and answers beside its report the kinds
// as the same census reads them again in its own snapshot with the rule of the owed documents
// off, each difference it leaves out a difference as before the rule (withoutLeftOut). A test
// holds the census's count left out (StoreReport.LeftOut) to what that second read reports beyond
// the first, so a census that left out what it did not count, or counted what it did not leave
// out, fails it.
//
// since and documents are what the census dates the block-index debts by and of, as values a test
// changes to build a census that dates them otherwise: since is an expression over the names
// owedSinceRead reads, "" for the census's own (owedSince), and documents the documents whose
// debts it dates, nil for those the census left a difference out of.
func StoreCensusForTest(ctx context.Context, databaseURL string, declined ReturnDeclined, owedBound time.Duration, since string, documents []string) (*StoreReport, []KindReport, error) {
	var ruleOff []KindReport
	report, err := storeCensus(ctx, databaseURL, false, declined, owedBound, censusHooks{
		owedSince: since, owedDocuments: documents, ruleOff: &ruleOff,
	})
	return report, ruleOff, err
}

// withoutLeftOut is projected with no difference left out: each kind's left-out predicates
// cleared (projection.nodeLeftOut, projection.rowLeftOut), so every difference it read left out
// is a difference again. It is the census StoreCensusForTest reads beside its own.
func withoutLeftOut(projected []projection) []projection {
	cleared := slices.Clone(projected)
	for index := range cleared {
		cleared[index].nodeLeftOut, cleared[index].rowLeftOut = "", ""
	}
	return cleared
}
