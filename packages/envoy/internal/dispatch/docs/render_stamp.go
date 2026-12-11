package docs

import (
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RenderStamp is the half of a version row's render stamp its writer holds in Go: the document
// token of the tree the version's markdown was rendered from, which a read answers beside that
// markdown, and the renderer version of the build that rendered it (pmdoc.RendererVersion), which
// a later build compares with its own before it serves the markdown. The other half - the head
// the tree stood at and the transaction that wrote the update row standing there - is read in the
// insert itself (RenderStampHead, RenderStampValues), so it is the head that insert's own appends
// left.
//
// Both are nil together: for a write holding no tree of the markdown it stores - an upload whose
// replacement changed nothing writes no tree - and for a tree holding a value no token encodes.
// The row then carries no token and no renderer version, and every read of it renders the
// document, as a read of a version written before the stamp existed does.
type RenderStamp struct {
	Token    *string
	Renderer *int
	sources  []byte
}

// Both post-commit stores use the same fence: finishing an older write late cannot replace
// a newer version's record.
const versionSourcesConflict = ` on conflict (artifact_id) do update
	set number = excluded.number, sources = excluded.sources, created_at = now()
	where artifact_version_sources.number < excluded.number`

func (s *Service) storeVersionSources(ctx context.Context, artifactID string, number int, sources []byte) error {
	_, err := s.store.Pool.Exec(ctx, `insert into artifact_version_sources (artifact_id, number, sources)
		values ($1, $2, $3)`+versionSourcesConflict, artifactID, number, sources)
	return err
}

// RenderStampHead is the `with` clause a version write opens its insert with: the head of the
// room $1 names, read once as every reader of the document reads it (headVersion), for the two
// values RenderStampValues takes from it.
const RenderStampHead = `with head as (select ` + headVersion + ` as version)`

// RenderStampColumns are the four columns of a version row's render stamp, in the order a write
// supplies their values: the two RenderStampValues answers, then the token and the renderer
// version of the write's RenderStamp.
const RenderStampColumns = `head_version, doc_update_row, document_token, renderer_version`

// RenderStampValues are the first two values of RenderStampColumns, read from the head
// RenderStampHead names and the room $1 names: the head itself, and the transaction that wrote
// the doc_updates row standing at it, Postgres's xmin, which is the writing transaction's own for
// a row it appended in this transaction and null where no row stands there. Both read head as a
// subquery, so a statement selecting them is free of it in its own `from` - a version write
// aggregating over artifact_versions has no group the head belongs to - and the two reads
// evaluate it once, since Postgres materialises a `with` query two references read.
const RenderStampValues = `(select version from head),
		(select u.xmin::text from doc_updates u
			where u.artifact_id = $1 and u.version = (select version from head))`

// renderStampOf is the stamp a version write of tree stores: the tree's document token and this
// build's renderer version. A nil tree, or one holding a value no token encodes (nodeToken), is
// the empty stamp, which stores neither and reads as an unstamped version does; the warning of
// such a tree goes to logger, the writing service's (logTo).
func renderStampOf(logger *slog.Logger, artifactID string, rendered renderedTree) RenderStamp {
	tree, markdown := rendered.tree, rendered.markdown
	if tree == nil {
		return RenderStamp{}
	}
	token, err := nodeToken(tree)
	if err != nil {
		logTo(logger).Warn("dispatch: a document version stored no render stamp: its tree has no document token",
			"artifact", artifactID, "error", err)
		return RenderStamp{}
	}
	renderer := pmdoc.RendererVersion
	stamp := RenderStamp{Token: &token, Renderer: &renderer}
	if rendered.sources != nil {
		stamp.sources = encodeVersionSources(*rendered.sources)
		return stamp
	}
	written, _, sources, err := renderTextSources(tree)
	if err != nil {
		logTo(logger).Warn("dispatch: render document version sources failed", "artifact", artifactID, "error", err)
	} else if written == markdown {
		stamp.sources = encodeVersionSources(sources)
	}
	return stamp
}

// RenderStampOf is the render stamp of a version row storing markdown, for a version a caller
// queues itself rather than through writeVersionTx (QueueVersion, which stamps its row with it):
// a document's text written whole (WriteDocumentText, which an upload and CreateDocument call)
// and an issue's first spec (api/issue_create.go). It stamps the tree this transaction's write of
// artifactID left, and only where that tree is what markdown was rendered from, as
// IndexDocumentReferences shares the write's rendering only where it is the version's markdown.
// Any other markdown takes the empty stamp.
func (l *Ledger) RenderStampOf(artifactID, markdown string) RenderStamp {
	rendered := l.writtenRendering(artifactID)
	if rendered.tree == nil || rendered.markdown != markdown {
		return RenderStamp{}
	}
	return renderStampOf(l.logger(), artifactID, rendered)
}

// storedVersionSQL reads, for the room $1 names, everything a stored text read weighs, in one
// statement so the version row and the document's stamp are of one snapshot: the latest version's
// markdown, its document token and its render stamp, beside the document's DocumentStamp now
// (documentStampSQL). Every value is null for a document with no version, as the markdown and the
// stamp are for a version written before the stamp existed or by a write holding no tree.
const storedVersionSQL = `
		select v.markdown, v.document_token, v.head_version, v.doc_update_row, v.renderer_version,
			s.version, s.row_xmin, v.number, r.sources
		from (` + documentStampSQL + `
		) s
		left join lateral (
			select markdown, document_token, head_version, doc_update_row, renderer_version, number
			from artifact_versions where artifact_id = $1 order by number desc limit 1
		) v on true
		left join artifact_version_sources r
			on $2 and r.artifact_id = $1 and r.number = v.number`

// storedText is the markdown and the document token the document's latest version stored, served
// as the document's own text without reading or rendering its tree, and whether they were served.
// A read not served here reads the document as it always has (readDocument).
//
// They are the document's text only while the document still stands where that version was
// written from, which is all of this:
//
//   - No transaction of this process holds a fork of the document. A read joined to a
//     transaction reads as it always has: the fork is the document for that transaction, and a
//     joined read holding no fork still takes the document's owner lock and waits for an open
//     writer (joinRead), neither of which this read does.
//   - The document's stamp now is the head and the row the version was written at
//     (DocumentStamp): every writer of doc_updates either moves the head or rewrites the row
//     standing at it, a compaction's fold included, so one stamp names one state.
//   - A room of this process holds the document, standing at that head through its cursor
//     (roomBehindHead's comparison), and holds no update it has not stored: an update a browser's
//     keystroke left it is counted from the moment a drain of the room's update log delivers it
//     to the room's classifier (classifyDrained, queueUpdateClass) until the room's persistence
//     has appended it (hasPendingUpdates, hasDurableAppend), and until then the room's tree is
//     ahead of everything durable. The tree is ahead before the count rises, too, from the
//     commit itself: the room's commit note gives the commit its class under the document's
//     write lock and ygo logs it there, so every read of the room answers the edit from then on
//     (readLive), but ygo runs the room's update observer only once that lock is released, and
//     the observer's drain takes the commit out of the log before it hands it to the classifier
//     (drain, takeEntries). So the room's rendering state is weighed too: every commit it has
//     taken must be classified (roomRendering.allClassified). A document no room holds is read
//     as it always has been, which is the read that folds its stored history: that fold is
//     where a history that cannot load is found, and a server that served such a document from
//     its version would never answer DOCUMENT_UNLOADABLE for it until a write failed (api's
//     TestAHistoryThatCannotLoadReadsAsDocumentUnloadable,
//     TestArtifactListsGiveANearCapDocumentsStoredSizeWithoutRenderingIt). Such a read costs the
//     fold once a stamp all the same: the renderings it makes are cached by that stamp
//     (documentReads), and every later read of it is already answered without rendering.
//   - The version was written by a build whose renderer is this one (pmdoc.RendererVersion): a
//     rendering an older renderer made is not what this build would answer.
//
// What the room holds is weighed after the version is read, the narrower order: an update a room
// took between the two either reached the store, which moved the stamp this read already holds,
// or is still owed here. The rendering state is weighed before the counts: a drain that delivers
// a commit meanwhile raises them before it lets go of deliver, where counts read first could be
// read before the drain raised them and the log after it let go, the commit in neither. That the
// room is there at all is read first, so a document no room holds costs this read nothing before
// it goes the way it always went.
func (s *Service) storedText(ctx context.Context, artifactID string, withSources bool) (*storedTextRead, error) {
	if _, joined := txFromContext(ctx); joined {
		return nil, nil
	}
	// A failed room's recovery is waited out first, as every read of the document waits for it
	// (heldTree), so a read of a room this process is rebuilding is refused rather than served
	// from a version written before the failure.
	if err := s.awaitRoomRecovery(ctx, artifactID); err != nil {
		return nil, err
	}
	live := s.srv.GetDoc(artifactID)
	if live == nil {
		return nil, nil
	}
	var markdown, token, row *string
	var head *int64
	var renderer, number *int
	read := storedTextRead{live: live}
	if err := s.store.Pool.QueryRow(ctx, storedVersionSQL, artifactID, withSources).Scan(
		&markdown, &token, &head, &row, &renderer, &read.stamp.Version, &read.stamp.Row, &number, &read.record,
	); err != nil {
		return nil, fmt.Errorf("read the document's stored version: %w", err)
	}
	if markdown == nil || token == nil || head == nil || row == nil || renderer == nil || number == nil {
		return nil, nil
	}
	if *renderer != pmdoc.RendererVersion || *head != read.stamp.Version || *row != read.stamp.Row ||
		!s.roomAtStoredText(artifactID, &read) {
		return nil, nil
	}
	read.markdown, read.token, read.number = *markdown, *token, *number
	return &read, nil
}

type storedTextRead struct {
	markdown, token string
	live            *crdt.Doc
	stamp           DocumentStamp
	number          int
	record          []byte
}

// A room evicted since the query has no instance for the live document, and so no cursor.
func (s *Service) roomAtStoredText(artifactID string, read *storedTextRead) bool {
	// A commit no drain has classified is in the room's log, or in the hands of the drain that
	// holds the room's deliver until it has counted it (takeEntries). deliver is only tried: this
	// read waits for no drain.
	if rendering := s.renderingOf(read.live); rendering == nil || !rendering.allClassified() {
		return false
	}
	if hook := s.commitHooks.beforeStoredTextCounts.Load(); hook != nil {
		(*hook)(artifactID)
	}
	// The counts are the room's state's, which outlives the room itself (roomState), so an
	// update a room that has since been evicted or failed still owes keeps its document off this
	// path.
	if s.hasPendingUpdates(artifactID) || s.hasDurableAppend(artifactID) {
		return false
	}
	cursor := s.cursorOf(read.live)
	return cursor != nil && cursor.heldThrough() == read.stamp.Version
}

// storedTextSources takes margin times from the same resident state the record describes.
// On a miss the render must prove both the exact bytes and the document token before it can
// supply sources or backfill the record. An unloadable-history fallback may only use a record.
func (s *Service) storedTextSources(ctx context.Context, id string, read *storedTextRead, backfill bool) (TextSources, bool) {
	sources, found := decodeVersionSources(read.record, len(read.markdown))
	if !found && !backfill {
		return TextSources{}, false
	}
	if found && len(sources.Anchors) == 0 {
		return sources, true
	}
	if read.live == nil {
		return TextSources{}, false
	}
	// The marks map is resolved before the read, which must take no lock of the document
	// (readLive).
	margin := s.marginOf(read.live)
	timeOf := func(view *crdt.ApplyView) func(id string) *string {
		return func(id string) *string { return marginTimeInView(view, margin, id) }
	}
	var snapshot *pmdoc.Node
	var times anchorTimes
	var readErr error
	if err := s.readLive(read.live, func(view *crdt.ApplyView, fragment *crdt.YXmlFragment) {
		if found {
			sources.setAnchorTimes(timeOf(view))
			return
		}
		snapshot, readErr = pmdoc.ReadOwnedInView(view, fragment)
		if readErr == nil {
			times = anchorTimesOf(snapshot, timeOf(view))
		}
	}); err != nil || !s.roomAtStoredText(id, read) {
		return TextSources{}, false
	}
	if found {
		return sources, true
	}
	valid, err := validOwnedTree(snapshot, readErr)
	if err != nil {
		return TextSources{}, false
	}
	tree := valid.Node()
	token, err := nodeToken(tree)
	if err != nil || token != read.token {
		return TextSources{}, false
	}
	markdown, _, sources, err := renderTextSources(tree)
	if err != nil || markdown != read.markdown {
		return TextSources{}, false
	}
	if len(read.record) == 0 && !store.HoldsPooledConnection(ctx) && s.roomAtStoredText(id, read) {
		// Verify the durable stamp and latest version in the upsert's own snapshot. Between
		// rendering and this statement another process can append or version the document.
		_, err := s.store.Pool.Exec(ctx, `insert into artifact_version_sources (artifact_id, number, sources)
			select $1::uuid, $2::integer, $3::bytea from (`+documentStampSQL+`) s
			where s.version = $4 and s.row_xmin = $5 and $2 =
				(select number from artifact_versions where artifact_id = $1 order by number desc limit 1)`+
			versionSourcesConflict, id, read.number, encodeVersionSources(sources), read.stamp.Version, read.stamp.Row)
		if err != nil {
			s.log().Warn("dispatch: store document version sources failed", "artifact", id, "version", read.number, "error", err)
		}
	}
	sources.setTimes(times)
	return sources, true
}

// renderTextSources renders a document and only records character ranges the anchor marks need.
// Its error is pmdoc's, unclassified: a caller that returns it renders through
// renderTreeWithSources or documentMarkdownWithSources, which classify it as their offsets twins
// do, and only a caller that logs the error or drops it calls this itself.
func renderTextSources(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, TextSources, error) {
	wants, segments := liveAnchorSegments(tree)
	markdown, blocks, top, ranges, err := pmdoc.RenderWithSources(tree, wants)
	countDocumentRender(markdown)
	if err != nil {
		return "", nil, TextSources{}, err
	}
	for i := range segments {
		segments[i].Range = ranges[i]
	}
	return markdown, blocks, TextSources{TopLevel: top, Anchors: segments}, nil
}

// renderValidTextSources records sources beside a validated fork's rendering and, for a warm
// fork, the layout the room's commit note takes. Both come from the same render of tree.
func renderValidTextSources(tree pmdoc.ValidDocument, warm bool) (renderedTree, error) {
	rendered, err := renderValidSources(tree, warm)
	return rendered, documentSchemaError(err)
}

// renderValidSources renders a validated tree once, leaving error classification to its caller.
func renderValidSources(tree pmdoc.ValidDocument, warm bool) (renderedTree, error) {
	wants, segments := liveAnchorSegments(tree.Node())
	markdown, offsets, layout, top, ranges, err := tree.RenderWithSources(wants, warm)
	countDocumentRender(markdown)
	if err != nil {
		return renderedTree{}, err
	}
	for i := range segments {
		segments[i].Range = ranges[i]
	}
	sources := TextSources{TopLevel: top, Anchors: segments}
	return renderedTree{tree: tree.Node(), markdown: markdown, offsets: offsets, layout: layout, sources: &sources}, nil
}

type anchorMarkKey struct{ markType, id, by, kind string }

func anchorKey(mark pmdoc.Mark) anchorMarkKey {
	key := anchorMarkKey{markType: mark.Type, id: mark.Attrs.ID().Value(), by: mark.Attrs.By().Value()}
	if suggestion, ok := mark.Attrs.Core.(pmdoc.SuggestionMarkAttrs); ok {
		key.kind = suggestion.Kind.Value()
	}
	return key
}

func (key anchorMarkKey) mark() pmdoc.Mark {
	id := pmdoc.Some(key.id)
	var by, kind pmdoc.Attr[string]
	if key.by != "" {
		by = pmdoc.Some(key.by)
	}
	if key.kind != "" {
		kind = pmdoc.Some(key.kind)
	}
	if key.markType == "proofSuggestion" {
		return pmdoc.Mark{Type: key.markType, Attrs: pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{ID: id, By: by, Kind: kind}}}
	}
	return pmdoc.Mark{Type: key.markType, Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: id, By: by}}}
}

func liveAnchorSegments(tree *pmdoc.Node) ([]pmdoc.RenderSourceSegment, []TextAnchorSegment) {
	var wants []pmdoc.RenderSourceSegment
	var segments []TextAnchorSegment
	var last map[anchorMarkKey]int
	textblock := 0
	pmdoc.Walk(tree, func(block *pmdoc.Node) bool {
		if !pmdoc.IsTextblock(block.Type) {
			return true
		}
		clear(last)
		cursor, at := 0, 0
		for index, node := range block.Children {
			if node.Type != "text" || node.Text == "" {
				continue
			}
			to := 0
			for _, mark := range node.Marks {
				if !pmdoc.IsAnchorMark(mark.Type) {
					continue
				}
				if to == 0 {
					// Text after the last anchor, or in a block with no anchor, needs no offsets.
					for ; cursor < index; cursor++ {
						at += anchorTextUnits(block.Children[cursor])
					}
					to = at + anchorTextUnits(node)
				}
				key := anchorKey(mark)
				if i, ok := last[key]; ok && wants[i].To == at {
					wants[i].To = to
					continue
				}
				if last == nil {
					last = make(map[anchorMarkKey]int)
				}
				last[key] = len(wants)
				wants = append(wants, pmdoc.RenderSourceSegment{Textblock: textblock, From: at, To: to})
				segments = append(segments, TextAnchorSegment{AnchorMarkSegment: pmdoc.AnchorMarkSegment{Mark: key.mark()}})
			}
			if to != 0 {
				at, cursor = to, index+1
			}
		}
		textblock++
		return true
	})
	return wants, segments
}

func anchorTextUnits(node *pmdoc.Node) int {
	if node.Type == "hardbreak" {
		return 1
	}
	if node.Type != "text" {
		return 0
	}
	return itemblocks.Units16(node.Text)
}

type anchorTimes map[string]*string

func markCreationTime(margin *crdt.YMap, id string) *string {
	entry, _ := margin.Get(id)
	return marginEntryCreationTime(entry)
}

func marginEntryCreationTime(entry any) *string {
	fields, _ := entry.(map[string]any)
	raw := fields["createdAt"]
	if raw == nil {
		raw = fields["at"]
	}
	if value, ok := raw.(string); ok {
		return &value
	}
	return nil
}

func readAnchorTimes(doc *crdt.Doc, tree *pmdoc.Node) anchorTimes {
	var margin *crdt.YMap
	return anchorTimesOf(tree, func(id string) *string {
		if margin == nil {
			margin = doc.GetMap(marksMapName)
		}
		return markCreationTime(margin, id)
	})
}

func anchorTimesOf(tree *pmdoc.Node, timeOf func(id string) *string) anchorTimes {
	var times anchorTimes
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		for _, mark := range node.Marks {
			if !pmdoc.IsAnchorMark(mark.Type) {
				continue
			}
			id := mark.Attrs.ID().Value()
			if _, seen := times[id]; !seen {
				if times == nil {
					times = make(anchorTimes)
				}
				times[id] = timeOf(id)
			}
		}
		return true
	})
	return times
}

func (s TextSources) anchorTimes() anchorTimes {
	if len(s.Anchors) == 0 {
		return nil
	}
	times := make(anchorTimes)
	for _, segment := range s.Anchors {
		if segment.CreatedAt != nil {
			id := segment.Mark.Attrs.ID().Value()
			times[id] = segment.CreatedAt
		}
	}
	return times
}

func (s TextSources) setTimes(times anchorTimes) {
	s.setAnchorTimes(func(id string) *string { return times[id] })
}

func (s TextSources) takeMarginTimes(doc *crdt.Doc) {
	if len(s.Anchors) == 0 {
		return
	}
	margin := doc.GetMap(marksMapName)
	s.setAnchorTimes(func(id string) *string { return markCreationTime(margin, id) })
}

func (s TextSources) setAnchorTimes(timeOf func(id string) *string) {
	for i := range s.Anchors {
		id := s.Anchors[i].Mark.Attrs.ID().Value()
		s.Anchors[i].CreatedAt = timeOf(id)
	}
}

const versionSourcesEncoding = 1

// Version source records keep whole strings and byte ranges, never the tree or its margin map.
// A leading version byte lets a later reader decline an encoding it does not know.
func encodeVersionSources(sources TextSources) []byte {
	out := binary.AppendUvarint([]byte{versionSourcesEncoding}, uint64(len(sources.TopLevel)))
	appendString := func(s string) {
		out = binary.AppendUvarint(out, uint64(len(s)))
		out = append(out, s...)
	}
	appendRange := func(from, to int) {
		out = binary.AppendUvarint(out, uint64(from))
		out = binary.AppendUvarint(out, uint64(to))
	}
	for _, block := range sources.TopLevel {
		appendString(block.ID)
		appendString(block.Type)
		appendRange(block.From, block.To)
	}
	out = binary.AppendUvarint(out, uint64(len(sources.Anchors)))
	for _, segment := range sources.Anchors {
		key := anchorKey(segment.Mark)
		appendString(key.markType)
		appendString(key.id)
		appendString(key.by)
		appendString(key.kind)
		appendRange(segment.Range.From, segment.Range.To)
	}
	return out
}

func decodeVersionSources(encoded []byte, size int) (TextSources, bool) {
	if len(encoded) == 0 || encoded[0] != versionSourcesEncoding {
		return TextSources{}, false
	}
	b, valid := encoded[1:], true
	readNumber := func(bound int) int {
		if !valid {
			return 0
		}
		value, n := binary.Uvarint(b)
		if n <= 0 || value > uint64(bound) {
			valid = false
			return 0
		}
		b = b[n:]
		return int(value)
	}
	readString := func() string {
		length := readNumber(len(b))
		if length > len(b) {
			valid = false
			return ""
		}
		s := string(b[:length])
		b = b[length:]
		return s
	}
	readRange := func() (int, int) {
		from, to := readNumber(size), readNumber(size)
		valid = valid && from <= to
		return from, to
	}
	var out TextSources
	if n := readNumber(len(b) / 4); n > 0 {
		out.TopLevel = make([]pmdoc.BlockOffset, n)
	}
	for i := range out.TopLevel {
		id, kind := readString(), readString()
		from, to := readRange()
		out.TopLevel[i] = pmdoc.BlockOffset{ID: id, Type: kind, From: from, To: to}
	}
	if n := readNumber(len(b) / 6); n > 0 {
		out.Anchors = make([]TextAnchorSegment, n)
	}
	for i := range out.Anchors {
		key := anchorMarkKey{readString(), readString(), readString(), readString()}
		from, to := readRange()
		out.Anchors[i].Mark = key.mark()
		out.Anchors[i].Range = pmdoc.RenderSourceRange{From: from, To: to, OK: from < to}
	}
	return out, valid && len(b) == 0
}
