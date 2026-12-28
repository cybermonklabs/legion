package refs

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"index/suffixarray"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/store"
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
// A save runs it while it holds the document's lock, and a valid document can repeat most of its
// text a hundred times over, one nested quote inside the next. So it indexes the text of the
// holders alone, which are separate pieces of the document and together never longer than it, and
// a text equal to an earlier row's takes that row's answer.
//
// The first scanHolders holders are searched one by one. strings.Index reads a holder byte by byte
// for a text longer than about quicklyScannedBytes, so the first such text that a holder lacks
// builds the holder's suffix array, and each later one asks that array first. The holders after
// them are joined into segments, with a byte between two that no UTF-8 text holds. A segment takes
// holders until it has segmentBytes, and only then gets its suffix array, so each holder is
// indexed once, and the last segment is short enough to read for each text.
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
	var later []holderSegment
	places := make(map[string]textPlace, len(order))
	for _, row := range order {
		text := *texts[row]
		place, known := places[text]
		if !known {
			place = firstPlace(holders, later, &searchedText{text: text})
		}
		if place.holder < 0 {
			places[text] = textPlace{holder: len(holders)}
			if len(holders) >= scanHolders {
				later = addToSegments(later, len(holders), text)
			}
			holders = append(holders, holder{row: row, text: text})
			continue
		}
		places[text] = place
		in := &holders[place.holder]
		spans[row] = BlockSpan{HeldIn: ids[in.row], Start: in.runesBefore(place.at), Length: utf8.RuneCountInString(text)}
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

const (
	holderPrefixBytes   = 4096
	quicklyScannedBytes = 64
	runeMarkBytes       = 1024
	scanHolders         = 8
	segmentBytes        = 64 << 10
	betweenHolders      = 0xff
)

type textPlace struct {
	holder, at int
}

type searchedText struct {
	text   string
	copied []byte
}

func (s *searchedText) bytes() []byte {
	if s.copied == nil {
		s.copied = []byte(s.text)
	}
	return s.copied
}

func firstPlace(holders []holder, later []holderSegment, wanted *searchedText) textPlace {
	for index := range holders[:min(len(holders), scanHolders)] {
		if at := holders[index].index(wanted); at >= 0 {
			return textPlace{holder: index, at: at}
		}
	}
	for index := range later {
		if place, found := later[index].first(wanted); found {
			return place
		}
	}
	return textPlace{holder: -1}
}

type holderSegment struct {
	firstHolder int
	starts      []int
	joined      []byte
	array       *suffixarray.Index
}

func addToSegments(segments []holderSegment, index int, text string) []holderSegment {
	if len(segments) == 0 || segments[len(segments)-1].array != nil {
		segments = append(segments, holderSegment{firstHolder: index})
	}
	open := &segments[len(segments)-1]
	open.starts = append(open.starts, len(open.joined))
	open.joined = append(append(open.joined, text...), betweenHolders)
	if len(open.joined) >= segmentBytes {
		open.array = suffixarray.New(open.joined)
	}
	return segments
}

func (s *holderSegment) first(wanted *searchedText) (textPlace, bool) {
	at := -1
	if s.array == nil {
		at = bytes.Index(s.joined, wanted.bytes())
	} else if places := s.array.Lookup(wanted.bytes(), -1); len(places) > 0 {
		at = slices.Min(places)
	}
	if at < 0 {
		return textPlace{}, false
	}
	in := sort.SearchInts(s.starts, at+1) - 1
	return textPlace{holder: s.firstHolder + in, at: at - s.starts[in]}, true
}

type holder struct {
	row   int
	text  string
	array *suffixarray.Index
	marks []runeMark
}

type runeMark struct {
	bytes, runes int
}

func (h *holder) index(wanted *searchedText) int {
	text := wanted.text
	long := len(text) > quicklyScannedBytes
	if long && h.array != nil && len(h.array.Lookup(wanted.bytes(), 1)) == 0 {
		return -1
	}
	prefix := min(len(h.text), holderPrefixBytes+len(text)-1)
	if at := strings.Index(h.text[:prefix], text); at >= 0 || !long && prefix == len(h.text) {
		return at
	}
	if h.array == nil {
		h.array = suffixarray.New([]byte(h.text))
	}
	if places := h.array.Lookup(wanted.bytes(), -1); len(places) > 0 {
		return slices.Min(places)
	}
	return -1
}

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

type blockTextsAsMainKey struct{}

// WriteBlockTextsAsMain is ctx under which a block index plans its texts as main's build writes
// them (PlanBlocks): each into document_block_texts by main's own statement, at the version it is
// recorded at (textVersions), no row of document_block_spans and no read of a version's other rows.
// Only a test sets it, to time the writer against main's (docs' three
// TestTheInRequestBlockIndex…KeepsItsBudget tests): no code of Dispatch does, so every index a
// deployment writes stores its texts by the rule.
func WriteBlockTextsAsMain(ctx context.Context) context.Context {
	return context.WithValue(ctx, blockTextsAsMainKey{}, true)
}

func writesBlockTextsAsMain(ctx context.Context) bool {
	asMain, _ := ctx.Value(blockTextsAsMainKey{}).(bool)
	return asMain
}

type versionRow struct {
	id, text      string
	stored        bool
	storedText    *string
	heldIn        string
	start, length int32
}

type storedVersion struct {
	ids, storedIDs, heldIn []string
	texts, storedTexts     []*string
	starts, lengths        []int32
}

func readVersionRows(ctx context.Context, q store.Queryer, artifactID string, version int) ([]versionRow, error) {
	var v storedVersion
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
	`, artifactID, version).Scan(&v.ids, &v.texts, &v.storedIDs, &v.storedTexts, &v.heldIn, &v.starts, &v.lengths); err != nil {
		return nil, fmt.Errorf("read the block texts of version %d of %s: %w", version, artifactID, err)
	}
	return v.rows(), nil
}

func (v storedVersion) rows() []versionRow {
	stored := make(map[string]int, len(v.storedIDs))
	for index, id := range v.storedIDs {
		stored[id] = index
	}
	holders := make(map[string]*RuneIndex)
	reads := func(at int) string {
		if v.heldIn[at] == "" {
			if v.storedTexts[at] == nil {
				return ""
			}
			return *v.storedTexts[at]
		}
		holder, seen := holders[v.heldIn[at]]
		if !seen {
			if in, found := stored[v.heldIn[at]]; found && v.storedTexts[in] != nil {
				holder = NewRuneIndex(*v.storedTexts[in])
			}
			holders[v.heldIn[at]] = holder
		}
		if holder == nil {
			return ""
		}
		return holder.Slice(int(v.starts[at]), int(v.lengths[at]))
	}
	rows := make([]versionRow, 0, len(v.ids))
	for index, id := range v.ids {
		if v.texts[index] == nil {
			continue
		}
		row := versionRow{id: id, text: *v.texts[index]}
		if at, found := stored[id]; found {
			row.stored, row.storedText, row.heldIn, row.start, row.length = true, v.storedTexts[at], v.heldIn[at], v.starts[at], v.lengths[at]
			if text := reads(at); text == row.text {
				row.text = text
			}
		}
		rows = append(rows, row)
	}
	return rows
}

type spanRows struct {
	ids, heldIn     []string
	versions        []int32
	texts           []*string
	starts, lengths []int32
}

func (r *spanRows) add(version int32, id string, text *string, span BlockSpan) {
	r.ids, r.versions, r.heldIn = append(r.ids, id), append(r.versions, version), append(r.heldIn, span.HeldIn)
	if span.HeldIn != "" {
		text = nil
	}
	r.texts = append(r.texts, text)
	r.starts, r.lengths = append(r.starts, int32(span.Start)), append(r.lengths, int32(span.Length))
}

func recordedVersions(textVersions []int32) []int32 {
	versions := slices.Clone(textVersions)
	slices.Sort(versions)
	return slices.Compact(versions)
}

func (b *BlockIndexing) readStoredTexts(ctx context.Context, q store.Queryer, index BlockIndex) error {
	b.asMain = writesBlockTextsAsMain(ctx)
	if b.asMain {
		return nil
	}
	newest := index.stand.newestText
	if latest := index.stand.latestIndexed; latest != nil {
		newest = max(newest, *latest)
	}
	for _, at := range recordedVersions(b.textVersions) {
		if int(at) > newest {
			break
		}
		rows, err := readVersionRows(ctx, q, b.artifactID, int(at))
		if err != nil {
			return err
		}
		if b.versionRows == nil {
			b.versionRows = make(map[int32][]versionRow)
		}
		b.versionRows[at] = rows
	}
	return nil
}

func (b *BlockIndexing) planSpans() spanRows {
	var spans spanRows
	positions := make([]int, len(b.textVersions))
	for index := range positions {
		positions[index] = index
	}
	byVersion := func(i, j int) int {
		return cmp.Or(cmp.Compare(b.textVersions[i], b.textVersions[j]), cmp.Compare(i, j))
	}
	slices.SortFunc(positions, byVersion)
	for start := 0; start < len(positions); {
		version := b.textVersions[positions[start]]
		end := start + 1
		for end < len(positions) && b.textVersions[positions[end]] == version {
			end++
		}
		b.planVersionSpans(&spans, version, positions[start:end])
		start = end
	}
	return spans
}

func (b *BlockIndexing) planVersionSpans(spans *spanRows, version int32, positions []int) {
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
		spans.add(version, ids[at], texts[at], form[at])
	}
	for at, index := range outside {
		row := &versionRows[index]
		span := form[writes+at]
		if !row.stored {
			if _, holds := holding[row.id]; holds {
				spans.add(version, row.id, &row.text, span)
			}
			continue
		}
		if !row.storedAs(span) {
			spans.add(version, row.id, &row.text, span)
		}
	}
}

func (r versionRow) storedAs(span BlockSpan) bool {
	if span.HeldIn != "" {
		return r.heldIn == span.HeldIn && int(r.start) == span.Start && int(r.length) == span.Length
	}
	return r.heldIn == "" && r.storedText != nil && *r.storedText == r.text
}

// RuneIndex reads pieces of one text by their place in characters, as Postgres's substr takes them,
// without counting from its start for each piece.
type RuneIndex struct {
	text  string
	marks []int
}

const runeIndexStep = 256

func NewRuneIndex(text string) *RuneIndex {
	index := &RuneIndex{text: text, marks: []int{0}}
	count := 0
	for offset := range text {
		if count > 0 && count%runeIndexStep == 0 {
			index.marks = append(index.marks, offset)
		}
		count++
	}
	return index
}

func (r *RuneIndex) offset(n int) int {
	mark := min(n/runeIndexStep, len(r.marks)-1)
	at := r.marks[mark]
	for left := n - mark*runeIndexStep; left > 0 && at < len(r.text); left-- {
		_, size := utf8.DecodeRuneInString(r.text[at:])
		at += size
	}
	return at
}

func (r *RuneIndex) Slice(start, length int) string {
	return r.text[r.offset(start):r.offset(start+length)]
}
