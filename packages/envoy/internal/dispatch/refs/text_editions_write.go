package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// presentEdition is what the newest edition of a comment or a question says beside the blocks that
// ItemIndex lists. words are those of each present part, by its id, and are known where the comment or the
// question, or its first missed correction, still has the words that the edition was made from. open is why
// the text stands in table_copy_open, so that its earlier editions are not all here yet. late says that the
// item had words without an edition of them, so a reader saw it with the parts of older words.
//
// missed are the corrections of a comment that no edition has, in their order. The release before writes one
// without an edition where it leaves the index of the new words for later.
type presentEdition struct {
	open          *string
	missed        []replacedWords
	place         int
	known, late   bool
	words         map[string]string
	answeredBy    *string
	made, changed map[string]int
}

// partColumns is the parts of one edition as text_editions stores them, in the order of the parts.
type partColumns struct {
	ids, types    []string
	made, changed []int32
	from, to      []int32
}

func presentEditionStatement(tables itemTables) string {
	words := `i.body, (
			select json_agg(json_build_object('id', h.id, 'words', h.body, 'by', h.edited_by, 'at', h.edited_at) order by h.edited_at, h.id)
			from post_body_history h where h.comment_id = i.id and h.id > (select coalesce((
				select c.correction_id from text_editions c where c.comment_id = i.id and c.correction_id is not null order by c.place desc limit 1), 0))
		), null::jsonb`
	if tables.kind == ItemAsk {
		words = `i.question, i.options, i.answer`
	}
	return `
		select i.edited_at is not null, ` + words + `, coalesce(e.place, 0), coalesce(e.number, 0), coalesce(e.next_part, 1), coalesce(e.text_sha256, ''),
			e.part_ids, e.part_types, e.part_made, e.part_changed, e.part_from, e.part_to,
			text_editions_open('` + string(tables.kind) + `', i.id)
		from ` + tables.items + ` i left join text_editions e on e.` + tables.item + ` = i.id and e.words_in = 'item'
		where i.id = $1::uuid`
}

func scanPresentEdition(row pgx.Row, tables itemTables, itemID string) (ItemIndex, error) {
	index := ItemIndex{state: itemState{nextBlock: 1}, stored: []itemblocks.Stored{}}
	var words string
	var second, answer []byte
	var ids, types []string
	var made, changed []int
	var from, to []pgtype.Int4
	err := row.Scan(&index.state.edited, &words, &second, &answer, &index.edition.place, &index.state.revision, &index.state.nextBlock, &index.state.bodySHA256,
		&ids, &types, &made, &changed, &from, &to, &index.edition.open)
	if errors.Is(err, pgx.ErrNoRows) {
		return index, nil
	}
	if err != nil {
		return ItemIndex{}, fmt.Errorf("read the present edition of %s %s: %w", tables.kind, itemID, err)
	}
	index.state.indexed = index.state.revision > 0
	if tables.kind == ItemComment && len(second) > 0 {
		if err := json.Unmarshal(second, &index.edition.missed); err != nil {
			return ItemIndex{}, fmt.Errorf("decode the corrections of comment %s that no edition has: %w", itemID, err)
		}
	}
	if !index.state.indexed {
		return index, nil
	}
	index.edition.words = make(map[string]string, len(ids))
	index.edition.made, index.edition.changed = make(map[string]int, len(ids)), make(map[string]int, len(ids))
	var blocks []itemblocks.Block
	if tables.kind == ItemAsk {
		ask := model.Ask{ID: itemID, Question: words}
		if err := decodeAskWords(&ask, second, answer); err != nil {
			return ItemIndex{}, err
		}
		blocks = AskParts(ask)
		index.edition.known = len(blocks) == len(ids) && askPartsSum(blocks) == index.state.bodySHA256
		if ask.Answer != nil {
			index.edition.answeredBy = &ask.Answer.User
		}
	} else {
		said := []string{words}
		if len(index.edition.missed) > 0 {
			said = append(said, index.edition.missed[0].Words)
		}
		for _, words := range said {
			if index.edition.known = itemblocks.BodySHA256(words) == index.state.bodySHA256; index.edition.known {
				blocks = cutCharacters(words, types, from, to)
				break
			}
		}
	}
	index.edition.late = !index.edition.known || len(index.edition.missed) > 0
	for position, id := range ids {
		stored := itemblocks.Stored{ID: id, Type: types[position], Position: position}
		if index.edition.known {
			stored.Hash = blocks[position].Hash
			index.edition.words[id] = blocks[position].Text
		}
		index.stored = append(index.stored, stored)
		index.edition.made[id], index.edition.changed[id] = made[position], changed[position]
	}
	return index, nil
}

func decodeAskWords(ask *model.Ask, options, answer []byte) error {
	if len(options) > 0 {
		if err := json.Unmarshal(options, &ask.Options); err != nil {
			return fmt.Errorf("decode the options of ask %s: %w", ask.ID, err)
		}
	}
	if len(answer) > 0 {
		if err := json.Unmarshal(answer, &ask.Answer); err != nil {
			return fmt.Errorf("decode the answer of ask %s: %w", ask.ID, err)
		}
	}
	return nil
}

// cutCharacters cuts words at the places of its parts, which count characters. A part without a place has
// no words.
func cutCharacters(words string, types []string, from, to []pgtype.Int4) []itemblocks.Block {
	blocks := make([]itemblocks.Block, len(types))
	characters, at := 0, 0
	reach := func(place int32) int {
		for characters < int(place) && at < len(words) {
			_, size := utf8.DecodeRuneInString(words[at:])
			at, characters = at+size, characters+1
		}
		return at
	}
	for position := range types {
		blocks[position].Type = types[position]
		if !from[position].Valid {
			continue
		}
		begin := reach(from[position].Int32)
		blocks[position].Text = words[begin:reach(to[position].Int32)]
		blocks[position].Hash = itemblocks.Hash(blocks[position].Text)
	}
	return blocks
}

// inCharacters is the place of each block in words, in characters.
func inCharacters(words string, blocks []itemblocks.Block) (from, to []int32) {
	from, to = make([]int32, len(blocks)), make([]int32, len(blocks))
	characters, reached := 0, 0
	for index, block := range blocks {
		characters += utf8.RuneCountInString(words[reached:block.From])
		from[index] = int32(characters)
		characters += utf8.RuneCountInString(words[block.From:block.To])
		to[index], reached = int32(characters), block.To
	}
	return from, to
}

// removedPartsStatement reads each part that an earlier edition had and the present one has not, by the last
// edition that had it and with the words of that edition, the newest edition first. A text whose numbers of
// parts are all in use has none.
func removedPartsStatement(tables itemTables) string {
	words := `text_edition_words(e), null::text[], null::text`
	if tables.kind == ItemAsk {
		words = `null::text, coalesce(e.part_words, (select text_edition_ask_words(v.payload ->> 'question', v.payload -> 'options', v.payload -> 'answer') from events v where v.id = e.words_event)),
			text_edition_answered_by(e)`
	}
	return `
		with present as (
			select p.part_ids from text_editions p
			where p.` + tables.item + ` = $1::uuid and p.words_in = 'item' and p.next_part - 1 > cardinality(p.part_ids)
		), part as (
			select distinct on (part.id) part.id, part.step::integer as step, e.place
			from present
			join text_editions e on e.` + tables.item + ` = $1::uuid and e.words_in <> 'item' and e.number is not null
			cross join unnest(e.part_ids) with ordinality as part (id, step)
			where part.id <> all (present.part_ids)
			order by part.id, e.number desc
		), gone as (
			select part.place, array_agg(part.step order by part.step) as steps from part group by part.place
		)
		select gone.steps, e.part_ids, e.part_types, e.part_made, e.part_from, e.part_to, ` + words + `
		from gone join text_editions e on e.` + tables.item + ` = $1::uuid and e.place = gone.place
		order by e.number desc`
}

func (i *ItemIndex) scanRemovedParts(rows pgx.Rows, tables itemTables, itemID string) error {
	defer rows.Close()
	for rows.Next() {
		var ids, types, partWords []string
		var steps, made []int
		var from, to []pgtype.Int4
		var words, answeredBy *string
		if err := rows.Scan(&steps, &ids, &types, &made, &from, &to, &words, &partWords, &answeredBy); err != nil {
			return fmt.Errorf("scan the removed parts of %s %s: %w", tables.kind, itemID, err)
		}
		var blocks []itemblocks.Block
		switch {
		case words != nil:
			blocks = cutCharacters(*words, types, from, to)
		case len(partWords) == len(types):
			blocks = askPartsOf(types, partWords, answeredBy)
		default:
			blocks = make([]itemblocks.Block, len(types))
		}
		for _, step := range steps {
			i.stored = append(i.stored, itemblocks.Stored{ID: ids[step-1], Type: types[step-1], Hash: blocks[step-1].Hash, Position: -1})
			i.edition.made[ids[step-1]] = made[step-1]
		}
	}
	return rows.Err()
}

func askPartsOf(types, words []string, answeredBy *string) []itemblocks.Block {
	blocks := make([]itemblocks.Block, len(types))
	for index, partType := range types {
		blocks[index] = askPart(partType, words[index])
		if partType == AskAnswerPart && answeredBy != nil {
			blocks[index] = answerPartBy(*answeredBy, words[index])
		}
	}
	return blocks
}

func (i *ItemIndex) readRemovedParts(ctx context.Context, q store.Queryer, tables itemTables, itemID string) error {
	if i.state.nextBlock-1 <= len(i.stored) {
		return nil
	}
	rows, err := q.Query(ctx, removedPartsStatement(tables), itemID)
	if err != nil {
		return fmt.Errorf("read the removed parts of %s %s: %w", tables.kind, itemID, err)
	}
	return i.scanRemovedParts(rows, tables, itemID)
}

// excerptChanges is whether the excerpt of row's block was another one. It is false where the index does
// not know what the block said.
func (i ItemIndex) excerptChanges(row itemBlockRow, origins text.Origins) bool {
	if excerpt, read := i.excerpts[row.id]; read {
		return excerpt != row.excerpt
	}
	words, known := i.edition.words[row.id]
	return known && words != row.text && BlockExcerpt(words, origins) != row.excerpt
}

// Replacing is the index of a comment whose words an edit or a delete by actor replaces: the write keeps
// them beside the edition that it closes.
func (i ItemIndexing) Replacing(words string, actor model.Actor) (ItemIndexing, error) {
	by, err := json.Marshal(actor)
	if err != nil {
		return ItemIndexing{}, fmt.Errorf("encode who replaced the words of %s %s: %w", i.kind, i.itemID, err)
	}
	i.replaced = append(slices.Clip(i.replaced), replacedWords{Words: words, By: by})
	return i, nil
}

// replacedWords is what an edit or a delete replaced. One that the old tables have has its ID and its time
// from there, and a new one gets both from the write.
type replacedWords struct {
	ID    *int64          `json:"id"`
	Words string          `json:"words"`
	By    json.RawMessage `json:"by"`
	At    *time.Time      `json:"at"`
}

// correction is replacedWords with their sum. again says that the next words are the same, so they are
// stored once.
type correction struct {
	replacedWords
	sum   string
	again bool
}

// corrections is what this write records of the words that were replaced since the last edition: closing are
// those of the present edition, which ends, and each of between gets a row without a number.
func (i ItemIndexing) corrections() (closing *correction, between []correction) {
	for _, words := range slices.Concat(i.index.edition.missed, i.replaced) {
		between = append(between, correction{replacedWords: words, sum: itemblocks.BodySHA256(words.Words)})
	}
	for index := range between {
		next := i.bodySHA256
		if index+1 < len(between) {
			next = between[index+1].sum
		}
		between[index].again = between[index].sum == next
	}
	if i.changed && i.index.edition.place > 0 && len(between) > 0 && between[0].sum == i.index.state.bodySHA256 {
		closing, between = &between[0], between[1:]
	}
	return closing, between
}

// presentPlace is the place of the present edition once the index is written, where it writes the
// corrections between two editions.
func (i ItemIndexing) presentPlace(between []correction) int {
	place := max(i.index.edition.place, 1) + len(between)
	if i.index.edition.place > 0 && i.changed {
		place++
	}
	return place
}

func (i ItemIndexing) queueEdition(b *store.WriteBatch) {
	b.QueueLockWait(fmt.Sprintf("lock the present edition of %s %s", i.kind, i.itemID), `
		select 1 from text_editions where `+i.tables.item+` = $1::uuid and words_in = 'item' for no key update
	`, i.itemID)
	closing, between := i.corrections()
	place := i.presentPlace(between)
	switch {
	case i.index.edition.place == 0:
	case i.changed:
		i.queueClose(b, closing, between)
	case len(between) > 0:
		b.Queue(fmt.Sprintf("move the present edition of %s %s", i.kind, i.itemID), `
			update text_editions set place = $2 where `+i.tables.item+` = $1::uuid and words_in = 'item'
		`, i.itemID, place)
	}
	for index, words := range between {
		i.queueWordsBetween(b, place-len(between)+index, words)
	}
	if i.changed {
		i.queuePresentEdition(b, place)
	}
}

func (c correction) stored() (wordsIn string, words *string) {
	if c.again {
		return wordsInNext, nil
	}
	return wordsInHere, &c.Words
}

// queueClose queues the end of the present edition. Its words are those that closing replaced. Without
// closing, they stand only where the next row has the same.
func (i ItemIndexing) queueClose(b *store.WriteBatch, closing *correction, between []correction) {
	present := i.index.edition
	what := fmt.Sprintf("close edition %d of %s %s", i.index.state.revision, i.kind, i.itemID)
	if i.kind == ItemAsk {
		var words []string
		for _, part := range i.index.stored {
			if present.known && part.Position >= 0 {
				words = append(words, present.words[part.ID])
			}
		}
		b.Queue(what, `select text_editions_close_ask($1::uuid, $2::text[], $3::text)`, i.itemID, words, present.answeredBy)
		return
	}
	if closing != nil {
		wordsIn, words := closing.stored()
		b.Queue(what, `
			update text_editions set next_part = null, words_in = $2, words = $3, correction_id = coalesce($4::bigint, text_editions_next_correction()),
				replaced_by = $5::jsonb, replaced_at = coalesce($6::timestamptz, clock_timestamp())
			where comment_id = $1::uuid and words_in = 'item'
		`, i.itemID, wordsIn, words, closing.ID, string(closing.By), closing.At)
		return
	}
	next := i.bodySHA256
	if len(between) > 0 {
		next = between[0].sum
	}
	if next == i.index.state.bodySHA256 {
		b.Queue(what, `
			update text_editions set next_part = null, words_in = 'next' where comment_id = $1::uuid and words_in = 'item'
		`, i.itemID)
		return
	}
	b.Queue(what, `
		update text_editions set next_part = null, words_in = 'lost', text_sha256 = null,
			part_from = array_fill(null::integer, array[cardinality(part_ids)]), part_to = array_fill(null::integer, array[cardinality(part_ids)])
		where comment_id = $1::uuid and words_in = 'item'
	`, i.itemID)
}

func (i ItemIndexing) queueWordsBetween(b *store.WriteBatch, place int, replaced correction) {
	wordsIn, words := replaced.stored()
	b.Queue(fmt.Sprintf("record the replaced words of %s %s", i.kind, i.itemID), `
		insert into text_editions (comment_id, place, text_sha256, words_in, words, correction_id, replaced_by, replaced_at)
		values ($1::uuid, $2, $3, $4, $5, coalesce($6::bigint, text_editions_next_correction()), $7::jsonb, coalesce($8::timestamptz, clock_timestamp()))
	`, i.itemID, place, replaced.sum, wordsIn, words, replaced.ID, string(replaced.By), replaced.At)
}

func (i ItemIndexing) queuePresentEdition(b *store.WriteBatch, place int) {
	parts := i.partColumns()
	b.Queue(fmt.Sprintf("record edition %d of %s %s", i.revision, i.kind, i.itemID), `
		insert into text_editions (`+i.tables.item+`, place, number, at, text_sha256, next_part, words_in,
			part_ids, part_types, part_made, part_changed, part_from, part_to)
		values ($1::uuid, $2, $3, $4, $5, $6, 'item', $7, $8, $9, $10, $11, $12)
	`, i.itemID, place, i.revision, i.at, i.bodySHA256, i.nextBlock, parts.ids, parts.types, parts.made, parts.changed, parts.from, parts.to)
}

func (i ItemIndexing) partColumns() partColumns {
	rows := make([]itemBlockRow, len(i.written)+len(i.kept))
	changedNow := make([]bool, len(rows))
	for _, row := range i.written {
		rows[row.position], changedNow[row.position] = row, true
	}
	for _, row := range i.kept {
		rows[row.position] = row
	}
	parts := partColumns{
		ids: make([]string, len(rows)), types: make([]string, len(rows)), made: make([]int32, len(rows)), changed: make([]int32, len(rows)),
	}
	if i.kind == ItemComment {
		parts.from, parts.to = i.from, i.to
	}
	firstMade := i.revision
	if i.madeAt == nil {
		firstMade = 0
	}
	for position, row := range rows {
		made, held := i.index.edition.made[row.id]
		if !held {
			made = firstMade
		}
		changed := i.index.edition.changed[row.id]
		if changedNow[position] {
			changed = i.revision
		}
		parts.ids[position], parts.types[position] = row.id, row.nodeType
		parts.made[position], parts.changed[position] = int32(made), int32(changed)
	}
	return parts
}

// nextEdition is the present edition once the index is written, for a second index of the same transaction.
func (i ItemIndexing) nextEdition() presentEdition {
	_, between := i.corrections()
	next := presentEdition{
		place: i.presentPlace(between), known: true, answeredBy: i.answeredBy,
		words: map[string]string{}, made: maps.Clone(i.index.edition.made), changed: map[string]int{},
	}
	if next.made == nil {
		next.made = map[string]int{}
	}
	for _, rows := range [][]itemBlockRow{i.written, i.kept} {
		for _, row := range rows {
			next.words[row.id] = row.text
		}
	}
	parts := i.partColumns()
	for position, id := range parts.ids {
		next.made[id], next.changed[id] = int(parts.made[position]), int(parts.changed[position])
	}
	return next
}
