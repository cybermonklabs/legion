package docs

import (
	"bytes"
	"cmp"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type StoredOrderDB interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

type StoredOrderMismatchKind string

const (
	StoredOrderClass   StoredOrderMismatchKind = "class"
	StoredOrderVersion StoredOrderMismatchKind = "version"
	StoredOrderPending StoredOrderMismatchKind = "pending"
)

type StoredOrderMismatch struct {
	Kind                            StoredOrderMismatchKind
	Update                          int64
	StoredClass, ExpectedClass      bool
	ParkedItems, ParkedDeleteRanges int
	Version                         int
	DocUpdateVersion                int64
	StoredMD5                       string
	StoredLength                    int
	FoldMD5                         string
	FoldLength                      int
	FoldRenders                     bool
}

func (m StoredOrderMismatch) String() string {
	switch m.Kind {
	case StoredOrderClass:
		return fmt.Sprintf("class update=%d stored=%t expected=%t", m.Update, m.StoredClass, m.ExpectedClass)
	case StoredOrderPending:
		return fmt.Sprintf("pending update=%d parked_items=%d parked_delete_ranges=%d", m.Update, m.ParkedItems, m.ParkedDeleteRanges)
	default:
		fold := fmt.Sprintf("fold_md5=%s fold_length=%d", m.FoldMD5, m.FoldLength)
		if !m.FoldRenders {
			fold = "fold_renders=false"
		}
		return fmt.Sprintf("version number=%d doc_update_version=%d stored_md5=%s stored_length=%d %s",
			m.Version, m.DocUpdateVersion, m.StoredMD5, m.StoredLength, fold)
	}
}

type StoredOrderReport struct {
	ArtifactID                                          string
	Base                                                int64
	UpdatesChecked, UpdatesSkipped                      int
	VersionsChecked, VersionsSkipped, VersionsCompacted int
	UpdatesAwaitingPredecessor                          int
	Refused                                             string
	Mismatches                                          []StoredOrderMismatch
}

func (r StoredOrderReport) Clean() bool {
	return r.Checked() && r.Refused == "" && len(r.Mismatches) == 0
}

func (r StoredOrderReport) Checked() bool {
	if r.VersionsCompacted > 0 && r.VersionsChecked == 0 {
		return false
	}
	return r.UpdatesChecked > 0 || r.VersionsChecked > 0
}

type storedVersion struct {
	number           int
	docUpdateVersion int64
	createdAt        time.Time
	md5              string
	length           int
	rendererVersion  *int
}

func CheckStoredOrder(ctx context.Context, db StoredOrderDB, artifactID string, since time.Time) (StoredOrderReport, error) {
	report := StoredOrderReport{ArtifactID: artifactID}
	err := inStoredStateTx(ctx, db, "stored-order check", func(tx pgx.Tx) error {
		return checkStoredOrderTx(ctx, tx, artifactID, since, &report)
	})
	return report, err
}

func checkStoredOrderTx(ctx context.Context, tx pgx.Tx, artifactID string, since time.Time, report *StoredOrderReport) error {
	var ceiling int64
	switch err := tx.QueryRow(ctx, `select ceiling from doc_checkpoints where artifact_id = $1`, artifactID).Scan(&ceiling); {
	case err == nil:
		report.Refused = fmt.Sprintf("a prune checkpoint stands at update %d: the history above it is being rewritten", ceiling)
		return nil
	case !errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("read the document's prune checkpoint: %w", err)
	}
	var first, last, count int64
	if err := tx.QueryRow(ctx, `
		select coalesce(min(version), 0), coalesce(max(version), 0), count(*) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&first, &last, &count); err != nil {
		return fmt.Errorf("read the document's stored updates: %w", err)
	}
	report.Base = first
	versions, err := readStoredVersions(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	if refusal := rewrittenHistory(versions, first, last, count); refusal != "" {
		report.Refused = refusal
		return nil
	}
	at := make(map[int64][]storedVersion)
	for _, version := range versions {
		switch {
		case count == 0 || version.createdAt.Before(since) || version.docUpdateVersion == 0:
			report.VersionsSkipped++
		case version.docUpdateVersion < first:
			report.VersionsCompacted++
		default:
			at[version.docUpdateVersion] = append(at[version.docUpdateVersion], version)
		}
	}
	if count == 0 {
		return nil
	}
	cuts, err := readGuardedCuts(ctx, tx, artifactID, last)
	if err != nil {
		return err
	}
	return foldStoredOrder(ctx, tx, artifactID, since, at, cuts, report)
}

var storedVersionsRead = `
		select v.number, v.doc_update_version, v.created_at, md5(coalesce(` + versions.TextOf("v") + `, '')),
		       coalesce(` + versions.DocumentSizeOf("v") + `, 0), v.renderer_version
		from artifact_versions v where v.artifact_id = $1 order by v.number
	`

func readStoredVersions(ctx context.Context, tx pgx.Tx, artifactID string) ([]storedVersion, error) {
	rows, err := tx.Query(ctx, storedVersionsRead, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the document's versions: %w", err)
	}
	defer rows.Close()
	var versions []storedVersion
	for rows.Next() {
		var version storedVersion
		if err := rows.Scan(&version.number, &version.docUpdateVersion, &version.createdAt, &version.md5, &version.length, &version.rendererVersion); err != nil {
			return nil, fmt.Errorf("scan a document version: %w", err)
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document's versions: %w", err)
	}
	return versions, nil
}

func rewrittenHistory(versions []storedVersion, first, last, count int64) string {
	if count > 0 && last-first+1 != count {
		return fmt.Sprintf("updates are missing between %d and %d: the history was pruned after its base", first, last)
	}
	var highest storedVersion
	for _, version := range versions {
		if version.docUpdateVersion > last {
			return fmt.Sprintf("version %d records update %d, past the stored head %d: the history was pruned after it", version.number, version.docUpdateVersion, last)
		}
		if count > 0 && highest.docUpdateVersion >= first && version.docUpdateVersion < highest.docUpdateVersion {
			return fmt.Sprintf("version %d records update %d, before version %d's update %d: the history was pruned and rewritten after it",
				version.number, version.docUpdateVersion, highest.number, highest.docUpdateVersion)
		}
		if version.docUpdateVersion >= highest.docUpdateVersion {
			highest = version
		}
	}
	return ""
}

type storedRender struct {
	markdown string
	renders  bool
}

func renderStoredFold(doc *crdt.Doc, schema pmdoc.SchemaContext) storedRender {
	markdown, err := renderFragmentMarkdown(doc.GetXmlFragment(fragmentName), schema)
	return storedRender{markdown: markdown, renders: err == nil}
}

func foldStoredOrder(ctx context.Context, tx pgx.Tx, artifactID string, since time.Time, at map[int64][]storedVersion, cuts *guardedCuts, report *StoredOrderReport) error {
	schema := operationSchema(ctx)
	rows, err := tx.Query(ctx, `
		select version, update, content_changed, created_at from doc_updates where artifact_id = $1 order by version
	`, artifactID)
	if err != nil {
		return fmt.Errorf("read the document's stored updates: %w", err)
	}
	defer rows.Close()
	doc := newDocumentCopy()
	defer doc.Destroy()
	var guardedIDs *crdt.IDSet
	var refusedGuarded map[crdt.ClientID]uint64
	doc.OnGuardedRefused(func(items []crdt.ID, _ error) {
		if refusedGuarded == nil {
			refusedGuarded = make(map[crdt.ClientID]uint64)
		}
		lowerRefusedClocks(refusedGuarded, items)
	})
	var previous storedRender
	rendered := false
	var parked crdt.ContentIDs
	base := true
	var waiting, resolved []*parkedRow
	var respelled map[int][sha256.Size]byte
	for rows.Next() {
		var version int64
		var update []byte
		var stored bool
		var createdAt time.Time
		if err := rows.Scan(&version, &update, &stored, &createdAt); err != nil {
			return fmt.Errorf("scan a stored document update: %w", err)
		}
		checked := !base && !createdAt.Before(since)
		if checked && !rendered {
			previous = renderStoredFold(doc, schema)
		}
		update, guarded, err := cuts.split(version, update)
		if err != nil {
			return err
		}
		if len(guarded) > 0 {
			ids, err := crdt.ContentIDsFromUpdateV1(guarded)
			if err != nil {
				return fmt.Errorf("read guarded content at update %d: %w", version, err)
			}
			guardedIDs = crdt.MergeIDSets(guardedIDs, ids.Inserts)
		}
		if err := decodeStoredState(doc, update); err != nil {
			report.Refused = fmt.Sprintf("update %d does not apply to the fold before it: %v", version, err)
			return nil
		}
		if err := restoreGuardedScratch(doc, guarded); err != nil {
			report.Refused = fmt.Sprintf("update %d's guarded part does not apply to the fold before it: %v", version, err)
			return nil
		}
		now := doc.PendingStats()
		var pending crdt.ContentIDs
		var clocks crdt.StateVector
		if now.Items > 0 || now.DeleteRanges > 0 {
			clocks = doc.StateVector()
			pending, err = crdt.ContentIDsFromUpdateV1(crdt.EncodeStateAsUpdateV1(doc, clocks))
			if err != nil {
				return fmt.Errorf("read parked content at update %d: %w", version, err)
			}
			pending.Deletes = crdt.ExcludeIDSet(pending.Deletes, crdt.DeleteSetFromDoc(doc))
		}
		if now.Guarded > 0 {
			if clocks == nil {
				clocks = doc.StateVector()
			}
			pending.Inserts = crdt.MergeIDSets(pending.Inserts, unlandedGuardedIDs(guardedIDs, clocks, refusedGuarded))
		}
		recorded := at[version]
		rendered = checked || len(recorded) > 0
		var current storedRender
		if rendered {
			current = renderStoredFold(doc, schema)
		}
		switch {
		case base:
			base = false
		case !checked:
			report.UpdatesSkipped++
		default:
			report.UpdatesChecked++
			expected := !previous.renders || !current.renders || previous.markdown != current.markdown
			if expected != stored {
				report.Mismatches = append(report.Mismatches, StoredOrderMismatch{
					Kind: StoredOrderClass, Update: version, StoredClass: stored, ExpectedClass: expected,
				})
			}
			if needed := addedParkedClocks(parked, pending); len(needed) > 0 {
				waiting = append(waiting, &parkedRow{
					mismatch: StoredOrderMismatch{
						Kind: StoredOrderPending, Update: version, ParkedItems: now.Items + now.Guarded, ParkedDeleteRanges: now.DeleteRanges,
					},
					needed: needed,
				})
			}
		}
		previous, parked = current, pending
		if len(waiting) > 0 {
			if clocks == nil {
				clocks = doc.StateVector()
			}
			unresolved := waiting[:0]
			for _, row := range waiting {
				if storedClocksReached(clocks, row.needed) {
					row.through = version
					resolved = append(resolved, row)
				} else {
					unresolved = append(unresolved, row)
				}
			}
			clear(waiting[len(unresolved):])
			waiting = unresolved
		}
		for _, written := range recorded {
			report.VersionsChecked++
			mismatch, differs := compareStoredVersion(written, current)
			if !differs {
				continue
			}
			if current.renders && pmdoc.OtherRenderer(written.rendererVersion) {
				if respelled == nil {
					respelled = make(map[int][sha256.Size]byte)
				}
				respelled[written.number] = pmdoc.RenderingSum(current.markdown)
			}
			report.Mismatches = append(report.Mismatches, mismatch)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the document's stored updates: %w", err)
	}
	rows.Close()
	if err := judgeRespelledVersions(ctx, tx, schema, artifactID, respelled, report); err != nil {
		return err
	}
	report.UpdatesAwaitingPredecessor += len(waiting)
	if len(resolved) == 0 {
		return nil
	}
	return judgeParkedRows(ctx, tx, artifactID, resolved, cuts, report)
}

func unlandedGuardedIDs(ids *crdt.IDSet, held crdt.StateVector, refused map[crdt.ClientID]uint64) *crdt.IDSet {
	pending := crdt.NewIDSet()
	for _, client := range ids.Clients() {
		for _, span := range ids.Ranges(client) {
			from, to := max(span.Clock, held[client]), span.Clock+span.Len
			if clock, ok := refused[client]; ok {
				to = min(to, clock)
			}
			if from < to {
				pending.Add(client, from, to-from)
			}
		}
	}
	return pending
}

func addedParkedClocks(was, now crdt.ContentIDs) crdt.StateVector {
	if now.Inserts == nil && now.Deletes == nil {
		return nil
	}
	var clocks crdt.StateVector
	for _, ids := range []*crdt.IDSet{crdt.ExcludeIDSet(now.Inserts, was.Inserts), crdt.ExcludeIDSet(now.Deletes, was.Deletes)} {
		for _, client := range ids.Clients() {
			ranges := ids.Ranges(client)
			last := ranges[len(ranges)-1]
			if clocks == nil {
				clocks = make(crdt.StateVector)
			}
			clocks[client] = max(clocks[client], last.Clock+last.Len)
		}
	}
	return clocks
}

func storedClocksReached(have, need crdt.StateVector) bool {
	for client, clock := range need {
		if have[client] < clock {
			return false
		}
	}
	return true
}

type parkedRow struct {
	mismatch StoredOrderMismatch
	needed   crdt.StateVector
	through  int64
}

func judgeParkedRows(ctx context.Context, tx pgx.Tx, artifactID string, resolved []*parkedRow, cuts *guardedCuts, report *StoredOrderReport) error {
	ordered := slices.Clone(resolved)
	slices.SortFunc(ordered, func(a, b *parkedRow) int {
		return cmp.Compare(a.mismatch.Update, b.mismatch.Update)
	})
	prefix := newDocumentCopy()
	defer prefix.Destroy()
	var through int64
	differs := make(map[*parkedRow]bool, len(resolved))
	for _, row := range ordered {
		before := row.mismatch.Update - 1
		if err := replayStoredRange(ctx, tx, artifactID, through, before, cuts, func(_ int64, update, guarded []byte) error {
			if err := decodeStoredState(prefix, update); err != nil {
				return err
			}
			return restoreGuardedScratch(prefix, guarded)
		}); err != nil {
			return err
		}
		through = before
		var err error
		differs[row], err = compareParkedPrefix(ctx, tx, artifactID, prefix, row, cuts)
		if err != nil {
			return err
		}
	}
	for _, row := range resolved {
		if differs[row] {
			report.Mismatches = append(report.Mismatches, row.mismatch)
		}
	}
	return nil
}

func compareParkedPrefix(ctx context.Context, tx pgx.Tx, artifactID string, prefix *crdt.Doc, omitted *parkedRow, cuts *guardedCuts) (bool, error) {
	full, without := newDocumentCopy(), newDocumentCopy()
	defer full.Destroy()
	defer without.Destroy()
	snapshot := crdt.EncodeStateAsUpdateV1(prefix, nil)
	for _, doc := range []*crdt.Doc{full, without} {
		if err := decodeStoredState(doc, snapshot); err != nil {
			return false, fmt.Errorf("copy the stored prefix: %w", err)
		}
	}
	applies := true
	err := replayStoredRange(ctx, tx, artifactID, omitted.mismatch.Update-1, omitted.through, cuts, func(version int64, update, guarded []byte) error {
		var unsubscribe func()
		if applies && version == omitted.mismatch.Update {
			unsubscribe = full.OnUpdate(func(integrated []byte, _ any) {
				applies = decodeStoredState(without, integrated) == nil
			})
		}
		err := decodeStoredState(full, update)
		if unsubscribe != nil {
			unsubscribe()
		}
		if err != nil {
			return err
		}
		if err := restoreGuardedScratch(full, guarded); err != nil {
			return err
		}
		if applies && version != omitted.mismatch.Update {
			applies = decodeStoredState(without, update) == nil
		}
		if applies {
			applies = restoreGuardedScratch(without, guarded) == nil
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return !applies || !sameStoredState(without, full), nil
}

func replayStoredRange(ctx context.Context, tx pgx.Tx, artifactID string, after, through int64, cuts *guardedCuts, apply func(version int64, kept, guarded []byte) error) error {
	if after >= through {
		return nil
	}
	rows, err := tx.Query(ctx, `
		select version, update from doc_updates where artifact_id = $1 and version <= $2 and version > $3 order by version
	`, artifactID, through, after)
	if err != nil {
		return fmt.Errorf("read the document's stored updates again: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var version int64
		var update []byte
		if err := rows.Scan(&version, &update); err != nil {
			return fmt.Errorf("scan a stored document update: %w", err)
		}
		kept, guarded, err := cuts.split(version, update)
		if err != nil {
			return err
		}
		if err := apply(version, kept, guarded); err != nil {
			return fmt.Errorf("replay the fold through update %d: %w", version, err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the document's stored updates again: %w", err)
	}
	return nil
}

func sameStoredState(a, b *crdt.Doc) bool {
	aParked, bParked := a.PendingStats(), b.PendingStats()
	aClocks, bClocks := a.StateVector(), b.StateVector()
	if aParked.Items != bParked.Items || aParked.DeleteRanges != bParked.DeleteRanges || !maps.Equal(aClocks, bClocks) {
		return false
	}
	if aParked.Items > 0 || aParked.DeleteRanges > 0 {
		return bytes.Equal(crdt.EncodeStateAsUpdateV1(a, aClocks), crdt.EncodeStateAsUpdateV1(b, bClocks))
	}
	return sameDeletes(crdt.DeleteSetFromDoc(a), crdt.DeleteSetFromDoc(b))
}

func sameDeletes(was, now *crdt.IDSet) bool {
	wasClients := was.Clients()
	if len(wasClients) != len(now.Clients()) {
		return false
	}
	for _, client := range wasClients {
		if !slices.Equal(was.Ranges(client), now.Ranges(client)) {
			return false
		}
	}
	return true
}

func compareStoredVersion(version storedVersion, fold storedRender) (StoredOrderMismatch, bool) {
	mismatch := StoredOrderMismatch{
		Kind:             StoredOrderVersion,
		Version:          version.number,
		DocUpdateVersion: version.docUpdateVersion,
		StoredMD5:        version.md5,
		StoredLength:     version.length,
		FoldRenders:      fold.renders,
	}
	if !fold.renders {
		return mismatch, true
	}
	sum := md5.Sum([]byte(fold.markdown))
	mismatch.FoldMD5, mismatch.FoldLength = hex.EncodeToString(sum[:]), len(fold.markdown)
	return mismatch, mismatch.FoldMD5 != version.md5 || mismatch.FoldLength != version.length
}

func judgeRespelledVersions(ctx context.Context, tx pgx.Tx, schema pmdoc.SchemaContext, artifactID string, respelled map[int][sha256.Size]byte, report *StoredOrderReport) error {
	if len(respelled) == 0 {
		return nil
	}
	numbers := make([]int, 0, len(respelled))
	for number := range respelled {
		numbers = append(numbers, number)
	}
	rows, err := tx.Query(ctx, `
		select v.number, coalesce(`+versions.TextOf("v")+`, ''), coalesce(`+versions.SchemaVersionOf("v")+`, 0)
		from artifact_versions v where v.artifact_id = $1 and v.number = any($2::int[])
	`, artifactID, numbers)
	if err != nil {
		return fmt.Errorf("read the markdown of the document's versions another renderer wrote: %w", err)
	}
	defer rows.Close()
	readsAsFold := make(map[int]bool, len(respelled))
	for rows.Next() {
		var version versions.Stored
		if err := rows.Scan(&version.Number, &version.Text, &version.SchemaVersion); err != nil {
			return fmt.Errorf("scan a document version's markdown: %w", err)
		}
		if schema.AdmitDeclared(version.SchemaVersion) != nil {
			continue
		}
		if again, rendered := renderAgain(schema, version.Text); rendered && pmdoc.RenderingSum(again) == respelled[version.Number] {
			readsAsFold[version.Number] = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the markdown of the document's versions another renderer wrote: %w", err)
	}
	kept := report.Mismatches[:0]
	for _, mismatch := range report.Mismatches {
		if mismatch.Kind != StoredOrderVersion || !readsAsFold[mismatch.Version] {
			kept = append(kept, mismatch)
		}
	}
	report.Mismatches = kept
	return nil
}

func StoredOrderDocuments(ctx context.Context, q store.Queryer) ([]string, error) {
	rows, err := q.Query(ctx, `select id::text from artifacts where kind = 'doc' order by created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("list documents: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan a document: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list documents: %w", err)
	}
	return ids, nil
}

// StoredTree is a document's state at one stored cursor, as TreesAtVersions reads it: the tree it
// folds to, where it folds to one, and how it was read.
type StoredTree struct {
	// Cursor is the stored update the state stands at (doc_updates.version), as it was asked for.
	Cursor int64
	// Tree is the document at that cursor, and nil where there is none: a cursor the stored
	// history no longer reaches and records no version of, one past its head, and one whose tree
	// or whose stored markdown was refused (Refused).
	Tree *pmdoc.Node
	// FromMarkdown says the state was read from the stored markdown of the version at the cursor
	// rather than folded from the stored updates, which is what a cursor below the base comes
	// back as. The parse of a rendering is not the tree that rendering was written from - a front
	// matter node that is not first never parses back, a fence's info string is trimmed - so such
	// a tree shows the state and proves nothing of what the live tree held.
	FromMarkdown bool
	// Refused is the refusal of the state's tree, and empty where nothing was refused: pmdoc's
	// refusal of the stored markdown of a cursor read back through the parse, the reader's
	// refusal of a folded tree outside the schema, or the fold's refusal of an update that does
	// not apply to the history before it. A refused state carries no tree.
	Refused string
	// Markdown is the stored rendering the state was read from, and "" where the state was
	// folded from the stored updates, which reads no version's markdown. A reader that renders
	// the state's own parse again and compares the two needs the bytes the version holds, which
	// no render of the tree gives back: another renderer version may have spelled the same tree
	// otherwise (the narrowed-share diagnostic of `envoy-dispatch agent-edit-share`).
	Markdown string
	// OtherRenderer says a renderer version other than this build's, or none, stamped that
	// markdown (renderer_version, pmdoc.OtherRenderer), so its spelling of a node may differ
	// from this build's with no misread behind it. It is false for a state the fold read.
	OtherRenderer bool
}

// TreesAtVersions is the document's state at each of cursors, in the order they were asked for,
// read in one repeatable-read, read-only transaction (CheckStoredOrder reads a document in one
// too). It folds the stored base and the updates after it, as the stored-order check folds them,
// and takes the tree at each cursor the fold reaches. A cursor the stored base already folds past
// - one a compaction left below the base (Compact) - is read instead from the stored markdown of
// the earliest version recorded at that cursor, parsed with pmdoc.ParseRendering and marked FromMarkdown; where
// pmdoc refuses that markdown, or no version stands at that cursor, the state comes back with no
// tree.
//
// The error is a failure to read the document; what the stored history itself breaks is in the
// states, so one document the fold refuses does not stop a caller reading the next. The measure
// of agent edits reads every state a request could have seen this way (`envoy-dispatch
// agent-edit-share`).
func TreesAtVersions(ctx context.Context, db StoredOrderDB, artifactID string, cursors []int64) ([]StoredTree, error) {
	trees := make([]StoredTree, len(cursors))
	for at, cursor := range cursors {
		trees[at].Cursor = cursor
	}
	if len(trees) == 0 {
		return trees, nil
	}
	if err := inStoredStateTx(ctx, db, "the fold of the document's states", func(tx pgx.Tx) error {
		return treesAtVersionsTx(ctx, tx, pmdoc.CurrentSchemaContext(), artifactID, trees)
	}); err != nil {
		return nil, err
	}
	return trees, nil
}

// treesAtVersionsTx reads each state of trees inside one transaction: the cursors the stored
// history still reaches are folded in one pass (foldTreesAtVersions), and every other one is read
// back from the earliest version recorded at that cursor (treeFromStoredMarkdown).
func treesAtVersionsTx(ctx context.Context, tx pgx.Tx, schema pmdoc.SchemaContext, artifactID string, trees []StoredTree) error {
	var base int64
	if err := tx.QueryRow(ctx, `
		select coalesce(min(version), 0) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&base); err != nil {
		return fmt.Errorf("read the document's stored base: %w", err)
	}
	folded := make(map[int64][]int, len(trees))
	for at := range trees {
		if base > 0 && trees[at].Cursor >= base {
			folded[trees[at].Cursor] = append(folded[trees[at].Cursor], at)
			continue
		}
		if err := treeFromStoredMarkdown(ctx, tx, schema, artifactID, &trees[at]); err != nil {
			return err
		}
	}
	if len(folded) == 0 {
		return nil
	}
	return foldTreesAtVersions(ctx, tx, schema, artifactID, folded, trees)
}

// foldTreesAtVersions folds the document's stored updates in version order, one row at a time, up
// to the highest cursor asked for, and reads the tree at each cursor folded names. An update that
// does not apply to the fold before it leaves it and every cursor after it refused: the states
// above such a row cannot be read.
func foldTreesAtVersions(ctx context.Context, tx pgx.Tx, schema pmdoc.SchemaContext, artifactID string, folded map[int64][]int, trees []StoredTree) error {
	var highest int64
	for cursor := range folded {
		highest = max(highest, cursor)
	}
	rows, err := tx.Query(ctx, `
		select version, update from doc_updates where artifact_id = $1 and version <= $2 order by version
	`, artifactID, highest)
	if err != nil {
		return fmt.Errorf("read the document's stored updates: %w", err)
	}
	defer rows.Close()
	doc := newDocumentCopy()
	for rows.Next() {
		var version int64
		var update []byte
		if err := rows.Scan(&version, &update); err != nil {
			return fmt.Errorf("scan a stored document update: %w", err)
		}
		if err := decodeStoredState(doc, update); err != nil {
			refusal := fmt.Sprintf("update %d does not apply to the fold before it: %v", version, err)
			for cursor, wanted := range folded {
				if cursor >= version {
					for _, at := range wanted {
						trees[at].Refused = refusal
					}
				}
			}
			return nil
		}
		wanted := folded[version]
		if len(wanted) == 0 {
			continue
		}
		// The tree is the fold's own copy (treeOfSchema), which the updates after it
		// cannot change: a state is kept while the later ones are folded.
		tree, err := treeOfSchema(doc, schema)
		if err != nil {
			for _, at := range wanted {
				trees[at].Refused = err.Error()
			}
			continue
		}
		for _, at := range wanted {
			trees[at].Tree = tree
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the document's stored updates: %w", err)
	}
	return nil
}

// treeFromStoredMarkdown reads one state back from the stored markdown of the earliest version
// recorded at its cursor, when the stored history no longer folds to that state, and keeps
// that markdown and the renderer version stamped on it beside the tree. A cursor no version
// stands at comes back with no tree and no markdown, and markdown pmdoc refuses comes back
// carrying its refusal and the bytes refused.
func treeFromStoredMarkdown(ctx context.Context, tx pgx.Tx, schema pmdoc.SchemaContext, artifactID string, state *StoredTree) error {
	var markdown string
	var stamp *int
	// The version's text where its row holds it whole (versions.IsWhole), and "" otherwise.
	switch err := tx.QueryRow(ctx, `
		select coalesce(case when `+versions.IsWhole("v")+` then `+versions.TextOf("v")+` end, ''), v.renderer_version
		  from artifact_versions v
		 where v.artifact_id = $1 and v.doc_update_version = $2 order by v.number limit 1
	`, artifactID, state.Cursor).Scan(&markdown, &stamp); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read the version stored at update %d: %w", state.Cursor, err)
	}
	state.FromMarkdown = true
	state.Markdown = markdown
	state.OtherRenderer = pmdoc.OtherRenderer(stamp)
	tree, err := schema.ParseRendering(markdown)
	if err != nil {
		state.Refused = err.Error()
		return nil
	}
	state.Tree = tree
	return nil
}
