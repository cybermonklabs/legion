package docs

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// WidenedLossReport is what `envoy-dispatch widened-losses` reads of one document (WidenedLosses).
type WidenedLossReport struct {
	ArtifactID, Key string
	// Versions is how many document versions of it were read: its first written at or after the
	// walk's since, and each one after it.
	Versions int
	// Latest is the number of the last version read, 0 where none was.
	Latest int
	// Unreadable is each version read that does not parse, in version order.
	Unreadable []UnreadableVersion
	// Lost is each block a version read held with widened content (pmdoc.WidenedBlocks) that the
	// latest version lacks or holds without any (lostWidenedBlocks), none where the latest version
	// does not parse, since nothing is left to compare with.
	Lost []LostWidenedBlock
	// SettlementOwed is whether the document owes a settlement (doc_settlements_pending): its live
	// text can be ahead of Latest.
	SettlementOwed bool
}

// UnreadableVersion is a version that does not parse, and why.
type UnreadableVersion struct {
	Number int
	Err    error
}

// LostWidenedBlock is a block's id and the newest version read that holds it widened, from which
// an operator restores it.
type LostWidenedBlock struct {
	Block  string
	Newest int
}

// nextWidenedDocument is the first document after the cursor $1 (every document where it is
// null), in id order, with a version written at or after $2: its id, its key, and whether it owes
// a settlement.
const nextWidenedDocument = `
	select a.id::text, a.ref_key, exists (select 1 from doc_settlements_pending p where p.artifact_id = a.id)
	from artifacts a
	where a.kind = 'doc' and ($1::uuid is null or a.id > $1::uuid)
		and exists (select 1 from artifact_versions s where s.artifact_id = a.id and s.created_at >= $2)
	order by a.id
	limit 1`

// widenedVersions is each document version of document $1 from its first version written at or
// after $2 on, its latest among them, in version order: its number, its text and the schema
// version it declares, 0 for none.
var widenedVersions = `
	select v.number, ` + versions.TextOf("v") + `, coalesce(` + versions.SchemaVersionOf("v") + `, 0)
	from artifact_versions v
	where v.artifact_id = $1::uuid and ` + versions.IsDocument("v") + `
		and v.number >= (select min(s.number) from artifact_versions s where s.artifact_id = $1::uuid and s.created_at >= $2)
	order by v.number`

// WidenedLosses yields the report of each document with a version written at or after since, in
// id order from a keyset cursor, each read in a read-only transaction of its own
// (widenedLossReport): it holds no transaction across documents and one document's versions in
// memory at a time, so it can read a database that serves. A read that fails is yielded as its
// error, and ends the walk.
func WidenedLosses(ctx context.Context, pool *store.Pool, since time.Time) iter.Seq2[WidenedLossReport, error] {
	return func(yield func(WidenedLossReport, error) bool) {
		var cursor *string
		for {
			report, found, err := widenedLossReport(ctx, pool, cursor, since)
			if err != nil {
				yield(WidenedLossReport{}, err)
				return
			}
			if !found || !yield(report, nil) {
				return
			}
			cursor = &report.ArtifactID
		}
	}
}

// widenedLossReport reads, in one read-only snapshot, the first document after cursor with a
// version written at or after since, and that document's versions from the first such one on,
// and reports it; found is false where no document is left. Each version is parsed as every parse
// of a stored version is (versions.Stored.Tree), against the installed schema, and its widened
// blocks noted with the newest version that holds each; once the latest version is read, the noted
// blocks are compared with its own (lostWidenedBlocks).
func widenedLossReport(ctx context.Context, pool *store.Pool, cursor *string, since time.Time) (report WidenedLossReport, found bool, err error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return report, false, fmt.Errorf("open a read-only transaction: %w", err)
	}
	defer tx.Rollback(context.Background())
	if err := tx.QueryRow(ctx, nextWidenedDocument, cursor, since).Scan(&report.ArtifactID, &report.Key, &report.SettlementOwed); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return report, false, nil
		}
		return report, false, fmt.Errorf("read the next document: %w", err)
	}
	rows, err := tx.Query(ctx, widenedVersions, report.ArtifactID, since)
	if err != nil {
		return report, false, fmt.Errorf("read the versions of %s: %w", report.Key, err)
	}
	defer rows.Close()
	var held []string
	newest := map[string]int{}
	var latest []string
	latestRead := false
	for rows.Next() {
		var stored versions.Stored
		var text *string
		if err := rows.Scan(&stored.Number, &text, &stored.SchemaVersion); err != nil {
			return report, false, fmt.Errorf("read a version of %s: %w", report.Key, err)
		}
		if text != nil {
			stored.Text = *text
		}
		report.Versions++
		report.Latest = stored.Number
		tree, err := stored.Tree()
		if err != nil {
			report.Unreadable = append(report.Unreadable, UnreadableVersion{Number: stored.Number, Err: err})
			latestRead = false
			continue
		}
		latest, latestRead = pmdoc.WidenedBlocks(tree), true
		for _, block := range latest {
			if _, noted := newest[block]; !noted {
				held = append(held, block)
			}
			newest[block] = stored.Number
		}
	}
	if err := rows.Err(); err != nil {
		return report, false, fmt.Errorf("read the versions of %s: %w", report.Key, err)
	}
	if latestRead {
		report.Lost = lostWidenedBlocks(held, newest, latest)
	}
	return report, true, nil
}

// lostWidenedBlocks is each block of held, the blocks the versions read held widened in the order
// they first held them, that latest, the latest version's widened blocks, does not hold, with the
// newest version newest names for it.
func lostWidenedBlocks(held []string, newest map[string]int, latest []string) []LostWidenedBlock {
	var lost []LostWidenedBlock
	for _, block := range held {
		if !slices.Contains(latest, block) {
			lost = append(lost, LostWidenedBlock{Block: block, Newest: newest[block]})
		}
	}
	return lost
}
