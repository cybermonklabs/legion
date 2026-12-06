package refs

import (
	"cmp"
	"context"
	"fmt"
	"index/suffixarray"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// BlockSpan is how one block text of a document version is stored in document_block_spans: as its
// own text where HeldIn is empty, or else as Length characters of the text of the version's row
// HeldIn, from character Start (0-based). A read gets substr(holder.text, Start + 1, Length), which
// is the row's text byte for byte, since the holder's text holds it there.
type BlockSpan struct {
	HeldIn        string
	Start, Length int
}

// HoldTexts is the stored form of one version's block texts: for each row, ids[i] with texts[i],
// how document_block_spans stores it. It is the one rule the writer (BlockIndexing.Queue) and the
// copy of the old rows both store by, so the two cannot differ.
//
// The rows with a text are taken longest first in bytes, and by block id where two are as long
// (HoldOrder). A row is held in the first holder in that order whose text contains it
// (strings.Index, its first match), and a row no holder contains is a holder itself, so no holder
// is ever held. An empty text is stored as its own text and holds nothing. Start and Length count
// runes, as Postgres's substr counts the characters of a UTF-8 database, where Go's indexes count
// bytes. A row with no text (texts[i] nil), which records its block deleted, answers the zero
// BlockSpan and takes no part. A text that occurs in a holder by coincidence, a paragraph repeated
// in the version say, is held too: any occurrence gives the same text. ids are the version's block
// ids, each once.
//
// A holder longer than holderPrefixBytes is searched past that prefix through a suffix array of
// its text, and its rune offsets are counted from marks along it (holder), so a list of 2,000
// items, each held in the list's text, costs about as much as the list is long rather than its
// length for each item. Past the first scanHolders holders, a row is looked up in a suffix array
// of every text of the version (versionTexts), so a version of many holders, a document of 2,000
// paragraphs of its own, costs about as much as its texts are long rather than their number for
// each row. The answer is the rule's as above, strings.Index's and utf8.RuneCountInString's.
func HoldTexts(ids []string, texts []*string) []BlockSpan {
	order := make([]int, 0, len(texts))
	for row, text := range texts {
		if text != nil && *text != "" {
			order = append(order, row)
		}
	}
	slices.SortFunc(order, func(a, b int) int { return HoldOrder(ids[a], *texts[a], ids[b], *texts[b]) })
	spans := make([]BlockSpan, len(texts))
	holders := make([]holder, 0, len(order))
	// holderAt is, beside each rank of order, the index in holders of the row at that rank, or -1
	// where it is held; version is built at the first row past scanHolders holders.
	holderAt := make([]int, len(order))
	var version *versionTexts
	for rank, row := range order {
		text := *texts[row]
		in, at := -1, -1
		for index := range holders[:min(len(holders), scanHolders)] {
			if at = holders[index].index(text); at >= 0 {
				in = index
				break
			}
		}
		if in < 0 && len(holders) > scanHolders {
			if version == nil {
				version = newVersionTexts(texts, order)
			}
			in, at = version.first(text, rank, holderAt)
		}
		if in < 0 {
			holderAt[rank] = len(holders)
			holders = append(holders, holder{row: row, text: text})
			continue
		}
		holderAt[rank] = -1
		spans[row] = BlockSpan{HeldIn: ids[holders[in].row], Start: holders[in].runesBefore(at), Length: utf8.RuneCountInString(text)}
	}
	return spans
}

// HoldOrder is the order HoldTexts takes the rows of a version in, comparing row a, block aID
// with text aText, with row b: the longer text in bytes first, and by block id where two are as
// long. The copy of the old rows writes a version's keys in the same order, so each holder is
// written before every row held in it.
func HoldOrder(aID, aText, bID, bText string) int {
	if byLength := cmp.Compare(len(bText), len(aText)); byLength != 0 {
		return byLength
	}
	return strings.Compare(aID, bID)
}

// holderPrefixBytes is how much of a holder's text HoldTexts searches with strings.Index for
// each row before it looks the rest up in the holder's suffix array; runeMarkBytes is how far
// apart the marks are that a long holder counts its rune offsets from; scanHolders is how many
// holders, in order, HoldTexts searches one by one for a row before it looks the row up in the
// version's texts (versionTexts).
const (
	holderPrefixBytes = 4096
	runeMarkBytes     = 1024
	scanHolders       = 8
)

// versionTexts is every text of a version with a text, in HoldTexts' order, one after the other
// in one string, with its suffix array and each text's start in it (starts, with the end of all
// of them last).
type versionTexts struct {
	array  *suffixarray.Index
	starts []int
}

// newVersionTexts is versionTexts of texts' rows in order.
func newVersionTexts(texts []*string, order []int) *versionTexts {
	total := 0
	for _, row := range order {
		total += len(*texts[row])
	}
	all := make([]byte, 0, total)
	starts := make([]int, len(order)+1)
	for rank, row := range order {
		starts[rank] = len(all)
		all = append(all, *texts[row]...)
	}
	starts[len(order)] = len(all)
	return &versionTexts{array: suffixarray.New(all), starts: starts}
}

// first is the first holder, in order, whose text holds text, the row at rank, and the byte
// offset of text's first occurrence in it: the holder's index in holders (by holderAt, beside
// each rank before this one) and the offset, or -1 and -1. An occurrence counts only inside one
// text, so none runs across two texts that follow each other.
func (v *versionTexts) first(text string, rank int, holderAt []int) (int, int) {
	in, at := -1, -1
	for _, offset := range v.array.Lookup([]byte(text), -1) {
		owner := sort.Search(len(v.starts)-1, func(index int) bool { return v.starts[index+1] > offset })
		if owner >= rank || holderAt[owner] < 0 || offset+len(text) > v.starts[owner+1] {
			continue
		}
		if index, inside := holderAt[owner], offset-v.starts[owner]; in < 0 || index < in || index == in && inside < at {
			in, at = index, inside
		}
	}
	return in, at
}

// holder is one holder of HoldTexts: its row and text, and, built the first time it needs
// them, the suffix array of its text and the rune count at a mark every runeMarkBytes or so.
type holder struct {
	row   int
	text  string
	array *suffixarray.Index
	marks []runeMark
}

// runeMark is a rune boundary of a holder's text: its byte offset and the runes before it.
type runeMark struct {
	bytes, runes int
}

// index is strings.Index(h.text, text): the byte offset of text's first occurrence in h's text,
// or -1. An occurrence that starts in the first holderPrefixBytes is found there; past them every
// occurrence is in the suffix array's answer, and the first is the least.
func (h *holder) index(text string) int {
	prefix := min(len(h.text), holderPrefixBytes+len(text)-1)
	if at := strings.Index(h.text[:prefix], text); at >= 0 || prefix == len(h.text) {
		return at
	}
	if h.array == nil {
		h.array = suffixarray.New([]byte(h.text))
	}
	first := -1
	for _, at := range h.array.Lookup([]byte(text), -1) {
		if first < 0 || at < first {
			first = at
		}
	}
	return first
}

// runesBefore is utf8.RuneCountInString(h.text[:at]) for at, the offset of an occurrence: the
// count at the last mark at or before at, and the runes from that mark on.
func (h *holder) runesBefore(at int) int {
	if at <= 2*runeMarkBytes {
		return utf8.RuneCountInString(h.text[:at])
	}
	if h.marks == nil {
		runes, next := 0, runeMarkBytes
		for offset := range h.text {
			if offset >= next {
				h.marks = append(h.marks, runeMark{bytes: offset, runes: runes})
				next = offset + runeMarkBytes
			}
			runes++
		}
	}
	mark := sort.Search(len(h.marks), func(index int) bool { return h.marks[index].bytes > at }) - 1
	if mark < 0 {
		return utf8.RuneCountInString(h.text[:at])
	}
	return h.marks[mark].runes + utf8.RuneCountInString(h.text[h.marks[mark].bytes:at])
}

// blockTextsAsMainKey is the context key WriteBlockTextsAsMain stores its switch under.
type blockTextsAsMainKey struct{}

// WriteBlockTextsAsMain is ctx under which a block index plans its texts as main's build writes
// them (PlanBlocks): each into document_block_texts by main's own statement, at the version it is
// recorded at (textVersions), no row of document_block_spans and no read of a version's other rows.
// Only a test sets it, to time the writer against main's (docs'
// TestTheInRequestBlockIndexKeepsItsBudget): no code of Dispatch does, so every index a deployment
// writes stores its texts by the rule.
func WriteBlockTextsAsMain(ctx context.Context) context.Context {
	return context.WithValue(ctx, blockTextsAsMainKey{}, true)
}

// writesBlockTextsAsMain reports whether ctx carries WriteBlockTextsAsMain.
func writesBlockTextsAsMain(ctx context.Context) bool {
	asMain, _ := ctx.Value(blockTextsAsMainKey{}).(bool)
	return asMain
}

// versionRow is one row of a version a pass records texts at that the document's history already
// holds with a text (readVersionRows): its block id and its text as document_block_history reads
// it, and how document_block_spans stores the key, where it does (stored): its own text
// (storedText), or a span of the row heldIn.
type versionRow struct {
	id, text      string
	stored        bool
	storedText    *string
	heldIn        string
	start, length int32
}

// readVersionRows reads the rows of version of document artifactID that hold a text, through
// document_block_history, so from either table, each with how document_block_spans stores it. The
// plan runs it only for a version it records texts at that a pass indexed, or one after it
// (PlanBlocks): no pass records a text at a version past the one it indexes, so a version past the
// latest one indexed holds no row before the write. The history's rows and the spans' rows of the
// version are each read from the document's range of its table's key, (artifact_id, block_id,
// version), which Postgres reads by skipping between the blocks' runs of versions where they are
// long, each range into arrays of one row, and matched here: so the read probes neither table once
// for each row whatever plan the database makes of a join, and a version of 2,000 rows comes back
// as one row of arrays.
func readVersionRows(ctx context.Context, q Queryer, artifactID string, version int) ([]versionRow, error) {
	var ids, storedIDs, heldIn []string
	var texts, storedTexts []*string
	var starts, lengths []int32
	if err := q.QueryRow(ctx, `
		select h.ids, h.texts, s.ids, s.texts, s.held_in, s.starts, s.lengths
		from (
			select array_agg(block_id) as ids, array_agg(text) as texts from document_block_history
			where artifact_id = $1 and version = $2 and present
		) h, (
			select array_agg(block_id) as ids, array_agg(text) as texts, array_agg(coalesce(held_in, '')) as held_in,
			       array_agg(coalesce(start, 0)) as starts, array_agg(coalesce(length, 0)) as lengths
			from document_block_spans where artifact_id = $1 and version = $2
		) s
	`, artifactID, version).Scan(&ids, &texts, &storedIDs, &storedTexts, &heldIn, &starts, &lengths); err != nil {
		return nil, fmt.Errorf("read the block texts of version %d of %s: %w", version, artifactID, err)
	}
	stored := make(map[string]int, len(storedIDs))
	for index, id := range storedIDs {
		stored[id] = index
	}
	read := make([]versionRow, 0, len(ids))
	for index, id := range ids {
		if texts[index] == nil {
			continue
		}
		row := versionRow{id: id, text: *texts[index]}
		if at, found := stored[id]; found {
			row.stored, row.storedText, row.heldIn, row.start, row.length = true, storedTexts[at], heldIn[at], starts[at], lengths[at]
		}
		read = append(read, row)
	}
	return read, nil
}

// spanRows is what a pass writes to document_block_spans (planSpans), one entry a row: its block
// id and its version, its own text (nil for a span or a deletion), and for a span its holder,
// start and length (heldIn empty for any other row).
type spanRows struct {
	ids, heldIn     []string
	versions        []int32
	texts           []*string
	starts, lengths []int32
}

// add appends the row id of version stored as span says, with text its own where span holds it
// in nothing.
func (r *spanRows) add(version int32, id string, text *string, span BlockSpan) {
	r.ids, r.versions, r.heldIn = append(r.ids, id), append(r.versions, version), append(r.heldIn, span.HeldIn)
	if span.HeldIn != "" {
		text = nil
	}
	r.texts = append(r.texts, text)
	r.starts, r.lengths = append(r.starts, int32(span.Start)), append(r.lengths, int32(span.Length))
}

// recordedVersions is each version of textVersions once, in ascending order: the versions a pass
// records texts at, which is its own alone on the request path, and more than one where it covers
// versions no pass indexed (textSince). It sorts a copy and compacts adjacent versions, without
// searching the versions already seen for each text or changing the write's order.
func recordedVersions(textVersions []int32) []int32 {
	versions := slices.Clone(textVersions)
	if !slices.IsSorted(versions) {
		slices.Sort(versions)
	}
	return slices.Compact(versions)
}

// planSpans decides the rows the pass writes to document_block_spans. It groups the positions of
// textVersions by version, ascending, keeping each group's positions in the write's order, then
// plans each group's stored form (planVersionSpans). Already ordered positions, as on the request
// path where every text is at one version, need no sort. Each version's form holds its rows alone,
// since a row is held only in a row of its own version.
func (b *BlockIndexing) planSpans() {
	b.spans = spanRows{}
	if b.asMain || len(b.textIDs) == 0 {
		return
	}
	positions := make([]int, len(b.textVersions))
	for index := range positions {
		positions[index] = index
	}
	byVersion := func(i, j int) int {
		return cmp.Or(cmp.Compare(b.textVersions[i], b.textVersions[j]), cmp.Compare(i, j))
	}
	if !slices.IsSortedFunc(positions, byVersion) {
		slices.SortFunc(positions, byVersion)
	}
	for start := 0; start < len(positions); {
		version := b.textVersions[positions[start]]
		end := start + 1
		for end < len(positions) && b.textVersions[positions[end]] == version {
			end++
		}
		b.planVersionSpans(version, positions[start:end])
		start = end
	}
}

// planVersionSpans adds the rows the pass writes to document_block_spans at version. positions
// names only that version's texts, in the write's order. Scratch is sized from that group and the
// version's versionRows, not the whole write. The version's stored form (HoldTexts) covers those
// texts and the history's rows outside the write (versionRows at version). It writes:
//
//   - each row of the write at version, as the form stores it, and a deleted block's row with no
//     text;
//   - each holder the form holds a row of the spans in that the spans lack, a row only the old
//     table holds before the copy reaches the version, as its own text read through
//     document_block_history (installed);
//   - each other row the spans hold whose storage the form now gives otherwise: one held in a
//     holder this write rewrites or deletes that no longer holds it there, one whose own text a row
//     of the write now holds, one held where the form holds it no longer, and a holder whose spans
//     text differs from the history's, as after a build of an earlier release rewrote it at this
//     version, which the old table's text wins. A row the form holds where it is held already is
//     left as it is, and its holder's new text holds it at the same place.
//
// A row of the version only the old table holds, and that holds no row of the spans, stays where
// it is: the copy stores it when it reaches the version. The rows are written in one statement
// (Queue), so every held row finds its holder when the statement's foreign key checks run, and the
// statement reads no holder's text before it changes: each row it writes carries its own storage,
// decided here from the texts the plan read.
func (b *BlockIndexing) planVersionSpans(version int32, positions []int) {
	versionRows := b.versionRows[version]
	written := make(map[string]struct{}, len(positions))
	ids := make([]string, 0, len(positions)+len(versionRows))
	texts := make([]*string, 0, cap(ids))
	for _, index := range positions {
		id := b.textIDs[index]
		written[id] = struct{}{}
		ids, texts = append(ids, id), append(texts, b.texts[index])
	}
	writes := len(ids)
	// outside is, beside each row after the write's, its index in versionRows.
	outside := make([]int, 0, len(versionRows))
	for index := range versionRows {
		row := &versionRows[index]
		if _, in := written[row.id]; in {
			continue
		}
		ids, texts = append(ids, row.id), append(texts, &row.text)
		outside = append(outside, index)
	}
	form := HoldTexts(ids, texts)
	// The holders a row of the spans is held in once the write is done: each row of the write's,
	// and each row outside it that the spans hold.
	holding := make(map[string]struct{})
	for _, span := range form[:writes] {
		if span.HeldIn != "" {
			holding[span.HeldIn] = struct{}{}
		}
	}
	for at, index := range outside {
		if span := form[writes+at]; versionRows[index].stored && span.HeldIn != "" {
			holding[span.HeldIn] = struct{}{}
		}
	}
	for at := range writes {
		b.spans.add(version, ids[at], texts[at], form[at])
	}
	for at, index := range outside {
		row := &versionRows[index]
		span := form[writes+at]
		if !row.stored {
			if _, holds := holding[row.id]; holds {
				b.spans.add(version, row.id, &row.text, span)
			}
			continue
		}
		if !row.storedAs(span) {
			b.spans.add(version, row.id, &row.text, span)
		}
	}
}

// storedAs reports whether the spans store the row as span says: held in the same holder at the
// same place, or as its own text where it is the history's text.
func (r versionRow) storedAs(span BlockSpan) bool {
	if span.HeldIn != "" {
		return r.heldIn == span.HeldIn && int(r.start) == span.Start && int(r.length) == span.Length
	}
	return r.heldIn == "" && r.storedText != nil && *r.storedText == r.text
}
