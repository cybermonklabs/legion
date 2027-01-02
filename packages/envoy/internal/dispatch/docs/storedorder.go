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

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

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
	UpdatesWithSameText                                 int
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

func CheckStoredOrder(ctx context.Context, db store.Snapshots, codec doctext.Codec, artifactID string, since time.Time) (StoredOrderReport, error) {
	report := StoredOrderReport{ArtifactID: artifactID}
	tx, err := db.Snapshot(ctx)
	if err != nil {
		return report, fmt.Errorf("begin stored-order check: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := store.AllowIdle(ctx, tx, store.CommandReadIdle); err != nil {
		return report, err
	}
	if err := checkStoredOrderTx(ctx, tx, codec, artifactID, since, &report); err != nil {
		return report, err
	}
	if err := tx.Commit(ctx); err != nil {
		return report, fmt.Errorf("commit stored-order check: %w", err)
	}
	return report, nil
}

func checkStoredOrderTx(ctx context.Context, tx pgx.Tx, codec doctext.Codec, artifactID string, since time.Time, report *StoredOrderReport) error {
	var ceiling int64
	switch err := tx.QueryRow(ctx, readPruneCheckpointStatement, artifactID).Scan(&ceiling); {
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
	return foldStoredOrder(ctx, tx, codec, artifactID, since, at, cuts, report)
}

const storedOrderVersionPage = 128

var storedVersionsRead = `
		select v.number, v.doc_update_version, v.created_at, md5(coalesce(` + versions.TextOf("v") + `, '')),
		       coalesce(` + versions.DocumentSizeOf("v") + `, 0), v.renderer_version
		from artifact_versions v
		where v.artifact_id = $1 and v.number > $2
		order by v.number
		limit $3
	`

func readStoredVersions(ctx context.Context, tx pgx.Tx, artifactID string) ([]storedVersion, error) {
	var out []storedVersion
	after := 0
	for {
		rows, err := tx.Query(ctx, storedVersionsRead, artifactID, after, storedOrderVersionPage)
		if err != nil {
			return nil, fmt.Errorf("read the document's versions: %w", err)
		}
		pageCount := 0
		for rows.Next() {
			var version storedVersion
			if err := rows.Scan(&version.number, &version.docUpdateVersion, &version.createdAt, &version.md5, &version.length, &version.rendererVersion); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan a document version: %w", err)
			}
			out = append(out, version)
			after = version.number
			pageCount++
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the document's versions: %w", err)
		}
		rows.Close()
		if pageCount < storedOrderVersionPage {
			return out, nil
		}
	}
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
	writer   int
	renders  bool
}

func (r storedRender) text() doctext.Text {
	return doctext.Text{Markdown: r.markdown, Writer: &r.writer}
}

func renderStoredFold(ctx context.Context, codec doctext.Codec, doc *crdt.Doc) (storedRender, error) {
	tree, err := readFragmentForRendering(doc.GetXmlFragment(fragmentName))
	if err != nil {
		return storedRender{}, nil
	}
	writings, err := codec.Write(ctx, []doctext.Run{{Blocks: tree.Children, Place: doctext.Whole}})
	if err != nil {
		return storedRender{}, fmt.Errorf("write the document that the stored updates make: %w", err)
	}
	written := writings[0]
	return storedRender{markdown: written.Markdown, writer: codec.Writer(), renders: written.Refused == nil || written.Markdown != ""}, nil
}

func foldStoredOrder(ctx context.Context, tx pgx.Tx, codec doctext.Codec, artifactID string, since time.Time, at map[int64][]storedVersion, cuts *guardedCuts, report *StoredOrderReport) error {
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
			if previous, err = renderStoredFold(ctx, codec, doc); err != nil {
				return err
			}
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
			if current, err = renderStoredFold(ctx, codec, doc); err != nil {
				return err
			}
		}
		switch {
		case base:
			base = false
		case !checked:
			report.UpdatesSkipped++
		default:
			report.UpdatesChecked++
			expected := !previous.renders || !current.renders || previous.markdown != current.markdown
			switch {
			case expected && !stored:
				report.Mismatches = append(report.Mismatches, StoredOrderMismatch{
					Kind: StoredOrderClass, Update: version, StoredClass: stored, ExpectedClass: expected,
				})
			case stored && !expected:
				report.UpdatesWithSameText++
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
			if current.renders {
				sum, read, err := doctext.DocumentSum(ctx, codec, current.text(), written.rendererVersion)
				if err != nil {
					return fmt.Errorf("read the document at version %d: %w", written.number, err)
				}
				if read {
					if respelled == nil {
						respelled = make(map[int][sha256.Size]byte)
					}
					respelled[written.number] = sum
				}
			}
			report.Mismatches = append(report.Mismatches, mismatch)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the document's stored updates: %w", err)
	}
	rows.Close()
	if err := judgeRespelledVersions(ctx, tx, codec, artifactID, respelled, report); err != nil {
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

func judgeRespelledVersions(ctx context.Context, tx pgx.Tx, codec doctext.Codec, artifactID string, respelled map[int][sha256.Size]byte, report *StoredOrderReport) error {
	if len(respelled) == 0 {
		return nil
	}
	numbers := make([]int, 0, len(respelled))
	for number := range respelled {
		numbers = append(numbers, number)
	}
	slices.Sort(numbers)
	readsAsFold, writer := make(map[int]bool, len(respelled)), codec.Writer()
	query := `
		select v.number, coalesce(` + versions.TextOf("v") + `, ''), coalesce(` + versions.SchemaVersionOf("v") + `, 0), v.renderer_version
		from artifact_versions v where v.artifact_id = $1 and v.number = any($2::int[])
	`
	for chunk := range slices.Chunk(numbers, storedOrderVersionPage) {
		rows, err := tx.Query(ctx, query, artifactID, chunk)
		if err != nil {
			return fmt.Errorf("read the markdown of the document's versions that are spelled in another way: %w", err)
		}
		for rows.Next() {
			var version versions.Stored
			if err := rows.Scan(&version.Number, &version.Text, &version.SchemaVersion, &version.RendererVersion); err != nil {
				rows.Close()
				return fmt.Errorf("scan a document version's markdown: %w", err)
			}
			if err := version.AdmitWith(ctx, codec); err != nil {
				if err := doctext.Unanswered(ctx, err); err != nil {
					rows.Close()
					return fmt.Errorf("read version %d of the document again: %w", version.Number, err)
				}
				continue
			}
			sum, read, err := doctext.DocumentSum(ctx, codec, doctext.Text{Markdown: version.Text, Writer: version.RendererVersion}, &writer)
			if err != nil {
				rows.Close()
				return fmt.Errorf("read version %d of the document again: %w", version.Number, err)
			}
			readsAsFold[version.Number] = read && sum == respelled[version.Number]
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("read the markdown of the document's versions that are spelled in another way: %w", err)
		}
		rows.Close()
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
