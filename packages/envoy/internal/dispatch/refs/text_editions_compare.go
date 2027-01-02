package refs

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	comparedTextEditions = "text_editions"

	compareEveryText    = "every"
	compareSkippedTexts = "skipped"

	skippedAsOpen    = "open"
	skippedAsBehind  = "behind"
	skippedAsLacking = "behind_and_lacking"
)

type textEditionsComparison struct {
	texts, remembered int
}

type textEditionsPlace struct {
	Step    string                `json:"step"`
	Kind    ItemKind              `json:"kind"`
	After   string                `json:"after"`
	Skipped map[ItemKind][]string `json:"skipped"`
}

func (c textEditionsComparison) next(ctx context.Context, tx pgx.Tx, place json.RawMessage) (store.TableCopyCompared, error) {
	at := textEditionsPlace{Step: compareEveryText, Kind: ItemAsk, Skipped: map[ItemKind][]string{}}
	if len(place) > 0 {
		if err := json.Unmarshal(place, &at); err != nil {
			return store.TableCopyCompared{}, fmt.Errorf("read the place of the comparison of text_editions: %w", err)
		}
	}
	compared := store.TableCopyCompared{Counts: map[string]int64{}}
	var err error
	switch at.Step {
	case compareEveryText:
		err = c.everyText(ctx, tx, &at, &compared)
	case compareSkippedTexts:
		err = c.skippedTexts(ctx, tx, &at, &compared)
	default:
		err = fmt.Errorf("the comparison of text_editions has no step %q", at.Step)
	}
	if err != nil {
		return store.TableCopyCompared{}, err
	}
	compared.Next, err = json.Marshal(at)
	return compared, err
}

func (c textEditionsComparison) everyText(ctx context.Context, tx pgx.Tx, at *textEditionsPlace, compared *store.TableCopyCompared) error {
	ids, err := comparedTextsAfter(ctx, tx, at.Kind, at.After, c.texts)
	if err != nil {
		return err
	}
	skipped, err := compareTexts(ctx, tx, at.Kind, ids, compared)
	if err != nil {
		return err
	}
	for _, text := range skipped {
		if len(at.Skipped[ItemAsk])+len(at.Skipped[ItemComment]) < c.remembered {
			at.Skipped[at.Kind] = append(at.Skipped[at.Kind], text.id)
			continue
		}
		compared.Waits = true
		compared.Counts[text.as]++
	}
	switch {
	case len(ids) == c.texts:
		at.After = ids[len(ids)-1]
	case at.Kind == ItemAsk:
		at.Kind, at.After = ItemComment, ""
	default:
		at.Step, at.Kind, at.After = compareSkippedTexts, ItemAsk, ""
	}
	return nil
}

func (c textEditionsComparison) skippedTexts(ctx context.Context, tx pgx.Tx, at *textEditionsPlace, compared *store.TableCopyCompared) error {
	ids := at.Skipped[at.Kind]
	batch := ids[:min(len(ids), c.texts)]
	skipped, err := compareTexts(ctx, tx, at.Kind, batch, compared)
	if err != nil {
		return err
	}
	for _, text := range skipped {
		compared.Waits = compared.Waits || text.as != skippedAsBehind
		compared.Counts[text.as]++
	}
	at.Skipped[at.Kind] = ids[len(batch):]
	switch {
	case len(ids) > len(batch):
	case at.Kind == ItemAsk:
		at.Kind = ItemComment
	default:
		compared.Done = true
	}
	return nil
}

func comparedTextsAfter(ctx context.Context, tx pgx.Tx, kind ItemKind, after string, limit int) ([]string, error) {
	tables, err := kind.tables()
	if err != nil {
		return nil, err
	}
	holders := []string{tables.state, tables.blocks, tables.texts, comparedTextEditions}
	if kind == ItemComment {
		holders = append(holders, "post_body_history")
	}
	for index, holder := range holders {
		holders[index] = `(select h.` + tables.item + ` from ` + holder + ` h where h.` + tables.item + ` > w.id order by h.` + tables.item + ` limit 1)`
	}
	rows, err := tx.Query(ctx, `
		with recursive walk (id) as (
			select $1::uuid
			union all
			select least(`+strings.Join(holders, `, `)+`) from walk w where w.id is not null
		)
		select id::text from walk where id is not null offset 1 limit $2`, uuidAfter(after), limit)
	if err != nil {
		return nil, fmt.Errorf("read the next %ss to compare in text_editions: %w", kind, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the next %ss to compare in text_editions: %w", kind, err)
	}
	return ids, nil
}

type skippedText struct{ id, as string }

func compareTexts(ctx context.Context, tx pgx.Tx, kind ItemKind, ids []string, compared *store.TableCopyCompared) ([]skippedText, error) {
	var skipped []skippedText
	err := readComparedTexts(ctx, tx, kind, ids, func(text *comparedText) {
		switch {
		case text.open():
			skipped = append(skipped, skippedText{text.ID, skippedAsOpen})
			return
		case text.gone():
		case text.behind() && text.lacking():
			skipped = append(skipped, skippedText{text.ID, skippedAsLacking})
			return
		case text.behind():
			skipped = append(skipped, skippedText{text.ID, skippedAsBehind})
			return
		default:
			text.compare(compared.Counts)
		}
		if len(text.differs) > 0 {
			compared.Differs = append(compared.Differs, text.item(strings.Join(text.differs[:min(len(text.differs), 3)], ", ")))
		}
	})
	return skipped, err
}

func readComparedTexts(ctx context.Context, tx pgx.Tx, kind ItemKind, ids []string, each func(*comparedText)) error {
	if len(ids) == 0 {
		return nil
	}
	tables, err := kind.tables()
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, comparedTextsStatement(tables), ids, comparedTextEditions, string(kind))
	if err != nil {
		return fmt.Errorf("read both sides of %d %ss of text_editions: %w", len(ids), kind, err)
	}
	var text *comparedText
	var facts, edition []byte
	var words *string
	if _, err := pgx.ForEachRow(rows, []any{&facts, &edition, &words}, func() error {
		if edition == nil {
			if text != nil {
				each(text)
			}
			text = &comparedText{kind: kind}
			if err := json.Unmarshal(facts, text); err != nil {
				return err
			}
			text.prepare()
			return nil
		}
		var row comparedRow
		if err := json.Unmarshal(edition, &row); err != nil {
			return err
		}
		if words != nil {
			row.Words = *words
		}
		text.add(row)
		return nil
	}); err != nil {
		return fmt.Errorf("read both sides of %d %ss of text_editions: %w", len(ids), kind, err)
	}
	each(text)
	return nil
}

func comparedTextsStatement(tables itemTables) string {
	item := `i.question, i.options, i.answer, i.created_at, i.edited_at`
	event := `v.payload -> 'question' as question, v.payload -> 'options' as options, v.payload -> 'answer' as answer`
	edits := `'ask.opened', 'ask.edited'`
	history, firstEdit := `null`, `null`
	if tables.kind == ItemComment {
		item = `i.body, i.created_at, i.edited_at, i.deleted_at, i.moved`
		event = `v.payload -> 'body' as body, v.payload -> 'body_truncated' as body_truncated`
		edits = `'comment.created', 'comment.edited'`
		history = `(select json_agg(json_build_object('id', h.id, 'edited_by', h.edited_by, 'edited_at', h.edited_at,
			'sum', encode(sha256(convert_to(h.body, 'UTF8')), 'hex')) order by h.edited_at, h.id) from post_body_history h where h.comment_id = t.id)`
		firstEdit = `(select min((v.payload ->> 'edited_at')::timestamptz) filter (where v.type = 'comment.edited')
			from comments i join events v on v.type in (` + edits + `) and v.payload ->> 'id' = t.id::text
			where i.id = t.id and i.moved)`
	}
	return `
	select piece.facts, piece.edition, piece.words
	from unnest($1::uuid[]) with ordinality as t (id, step)
	cross join lateral (
		select null::integer as place, json_build_object(
			'id', t.id,
			'open', (select o.why from table_copy_open o where o.copy = $2 and o.kind = $3 and o.id = t.id::text),
			'state', (select to_json(s) from ` + tables.state + ` s where s.` + tables.item + ` = t.id),
			'item', (select to_json(w) from (select ` + item + ` from ` + tables.items + ` i where i.id = t.id) w),
			'blocks', (select json_agg(b order by b.position) from ` + tables.blocks + ` b where b.` + tables.item + ` = t.id),
			'texts', (select json_agg(x order by x.revision) from ` + tables.texts + ` x where x.` + tables.item + ` = t.id),
			'history', ` + history + `,
			'first_edit', ` + firstEdit + `,
			'editions', (select count(*) from text_editions r where r.` + tables.item + ` = t.id)) as facts,
			null::json as edition, null::text as words
		union all
		select r.place, null, json_build_object(
			'place', r.place, 'number', r.number, 'at', r.at, 'text_sha256', r.text_sha256, 'next_part', r.next_part,
			'words_in', r.words_in, 'part_words', r.part_words, 'words_event', r.words_event, 'answered_by', r.answered_by,
			'correction_id', r.correction_id, 'replaced_by', r.replaced_by, 'replaced_at', r.replaced_at,
			'part_ids', r.part_ids, 'part_types', r.part_types, 'part_made', r.part_made, 'part_changed', r.part_changed,
			'part_from', r.part_from, 'part_to', r.part_to,
			'event', (select to_json(w) from (select ` + event + ` from events v where v.id = r.words_event) w),
			'saves', case when r.words_in = 'item' and r.at <> (select i.edited_at from ` + tables.items + ` i where i.id = t.id) then (
				select json_agg(w) from (select ` + event + ` from events v
					where v.type in (` + edits + `) and v.payload ->> 'id' = t.id::text and (v.payload ->> 'edited_at')::timestamptz = r.at order by v.id) w) end), r.words
		from text_editions r where r.` + tables.item + ` = t.id
	) piece
	order by t.step, piece.place desc nulls first`
}

type comparedText struct {
	ID, Open string
	State    *struct {
		Revision   int
		NextBlock  int    `json:"next_block"`
		BodySHA256 string `json:"body_sha256"`
	}
	Item     comparedItem
	Blocks   []comparedBlock
	Texts    []comparedBlockText
	History  []comparedCorrection
	Editions int
	// FirstEdit is the time of the first edit that a comment that was a message had as a comment.
	FirstEdit *time.Time `json:"first_edit"`

	kind     ItemKind
	present  *comparedWords
	blocks   map[string]comparedBlock
	texts    map[string][]comparedBlockText
	rows     []comparedRow
	numbered int
	differs  []string
	counts   map[string]int64
	// numbersToBuild says that words of a message have a number, as an earlier release gave it. The job of this one
	// builds such a comment right.
	numbersToBuild bool
}

type comparedItem struct {
	Body      string
	Question  string
	Options   []model.AskOption
	Answer    *model.AskAnswer
	CreatedAt time.Time  `json:"created_at"`
	EditedAt  *time.Time `json:"edited_at"`
	DeletedAt *time.Time `json:"deleted_at"`
	Moved     bool
	Truncated bool `json:"body_truncated"`
}

type comparedBlock struct {
	ID              string `json:"block_id"`
	Position        *int
	Type            string
	MadeAt          *time.Time           `json:"made_at"`
	MadeBy          *struct{ ID string } `json:"made_by"`
	ChangedRevision int                  `json:"changed_revision"`
	ChangedAt       time.Time            `json:"changed_at"`
	RemovedAt       *time.Time           `json:"removed_at"`
}

type comparedBlockText struct {
	Block    string `json:"block_id"`
	Revision int
	Text     *string
}

type comparedCorrection struct {
	ID       int64
	Sum      string
	EditedBy json.RawMessage `json:"edited_by"`
	EditedAt time.Time       `json:"edited_at"`
}

type comparedRow struct {
	Place        int
	Number       *int
	At           *time.Time
	TextSHA256   string          `json:"text_sha256"`
	NextPart     *int            `json:"next_part"`
	WordsIn      string          `json:"words_in"`
	Words        string          `json:"-"`
	PartWords    []string        `json:"part_words"`
	WordsEvent   int64           `json:"words_event"`
	AnsweredBy   string          `json:"answered_by"`
	CorrectionID *int64          `json:"correction_id"`
	ReplacedBy   json.RawMessage `json:"replaced_by"`
	ReplacedAt   *time.Time      `json:"replaced_at"`
	PartIDs      []string        `json:"part_ids"`
	PartTypes    []string        `json:"part_types"`
	PartMade     []*int          `json:"part_made"`
	PartChanged  []int           `json:"part_changed"`
	PartFrom     []*int          `json:"part_from"`
	PartTo       []*int          `json:"part_to"`
	Event        *comparedItem
	Saves        []comparedItem

	says *comparedWords
}

type comparedWords struct {
	characters []rune
	parts      []itemblocks.Block
	answeredBy string
	sum        string
}

func (t *comparedText) prepare() {
	t.present, t.counts = t.wordsOf(t.Item), map[string]int64{}
	t.blocks, t.texts = map[string]comparedBlock{}, map[string][]comparedBlockText{}
	for _, block := range t.Blocks {
		t.blocks[block.ID] = block
	}
	for _, text := range t.Texts {
		t.texts[text.Block] = append(t.texts[text.Block], text)
	}
}

func (t *comparedText) item(detail string) store.OpenTableCopyItem {
	why := store.TableCopyDiffers
	if t.numbersToBuild && len(t.differs) == 1 {
		why = store.TableCopyToBuild
	}
	return store.OpenTableCopyItem{Kind: string(t.kind), ID: t.ID, Why: why, Detail: detail}
}

func (t *comparedText) open() bool {
	return t.Open == store.TableCopyFailed || t.Open == store.TableCopyToBuild
}

func (t *comparedText) gone() bool {
	return t.State == nil && len(t.Blocks)+len(t.Texts)+len(t.History)+t.Editions == 0
}

func (t *comparedText) behind() bool {
	if t.State == nil {
		return t.Editions == 0
	}
	return t.State.Revision == 0 || t.State.BodySHA256 != t.present.sum
}

func (t *comparedText) lacking() bool {
	return t.State != nil && t.numbered < t.State.Revision
}

func (t *comparedText) check(holds bool, column string) {
	if !holds && !slices.Contains(t.differs, column) {
		t.differs = append(t.differs, column)
	}
}

func (t *comparedText) add(row comparedRow) {
	if row.Number != nil {
		t.numbered++
	}
	if t.State == nil || t.open() || t.behind() {
		return
	}
	var later *comparedRow
	if len(t.rows) > 0 {
		later = &t.rows[len(t.rows)-1]
	}
	row.says = t.wordsOfRow(&row, later)
	if row.says == nil {
		lost := row.WordsIn == wordsLost && t.kind == ItemComment
		t.check(lost && !t.heldByTheNextWording(&row, later), t.wordsColumn(&row))
	} else {
		t.check(row.TextSHA256 == row.says.sum, "text_sha256")
	}
	if row.Number != nil && t.Item.DeletedAt == nil {
		t.checkParts(&row, later == nil)
		t.checkAnswerer(&row)
	}
	if later != nil && later.says != nil && later.says != row.says && later.says != t.present {
		later.says.characters = nil
	}
	row.Words, row.Event = "", nil
	t.rows = append(t.rows, row)
}

func (t *comparedText) heldByTheNextWording(row, later *comparedRow) bool {
	if row.Number == nil || t.Item.DeletedAt != nil || later == nil || later.says == nil {
		return false
	}
	var held []string
	for _, id := range row.PartIDs {
		text := t.newestText(id, *row.Number)
		if text == nil || text.Text == nil {
			return false
		}
		held = append(held, itemblocks.Hash(*text.Text))
	}
	var next []string
	for _, block := range itemblocks.Split(string(later.says.characters)) {
		next = append(next, block.Hash)
	}
	slices.Sort(held)
	slices.Sort(next)
	return slices.Equal(held, next)
}

func (t *comparedText) compare(counts map[string]int64) {
	slices.Reverse(t.rows)
	t.count(counts)
	if t.State == nil {
		t.check(false, string(t.kind)+"_id")
		return
	}
	t.checkOrder()
	t.checkHistory()
	for index, row := range t.rows {
		if row.Number != nil && (t.Item.DeletedAt == nil || index == len(t.rows)-1) {
			t.checkTime(index)
		}
	}
	for name, count := range t.counts {
		counts[name] += count
	}
}

func (t *comparedText) count(counts map[string]int64) {
	if t.kind == ItemAsk {
		counts["questions"]++
	} else {
		counts["comments"]++
	}
	if t.Item.Moved {
		counts["moved_comments"]++
	}
	var newest int64
	for _, row := range t.rows {
		if row.Number == nil {
			continue
		}
		counts["editions"]++
		switch {
		case row.WordsIn == wordsLost:
			counts["lost"]++
		case t.kind == ItemAsk && row.WordsIn == wordsInHere:
			counts["here"]++
		case t.kind == ItemAsk && row.WordsIn == wordsInEvent && row.WordsEvent < newest:
			counts["earlier_event"]++
		}
		newest = max(newest, row.WordsEvent)
	}
}

func (t *comparedText) checkOrder() {
	editions := 0
	for index, row := range t.rows {
		t.check(row.Place == index+1, "place")
		if row.Number != nil {
			editions++
			ofTheMessage := t.numbersWordsOfTheMessage(&row)
			t.numbersToBuild = t.numbersToBuild || ofTheMessage
			t.check(*row.Number == editions && !ofTheMessage, "number")
		}
	}
	t.check(editions == t.State.Revision, "number")
	if len(t.rows) == 0 {
		return
	}
	last := t.rows[len(t.rows)-1]
	t.check(last.WordsIn == wordsInItem, "words_in")
	t.check(last.NextPart == nil || *last.NextPart == t.State.NextBlock, "next_part")
}

// numbersWordsOfTheMessage says that row gives a number to words that were replaced while the comment still was a
// message, though nothing says that the edition had them: its parts have no text, or the comment is deleted.
func (t *comparedText) numbersWordsOfTheMessage(row *comparedRow) bool {
	if !t.Item.Moved || row.ReplacedAt == nil || t.FirstEdit != nil && !row.ReplacedAt.Before(*t.FirstEdit) {
		return false
	}
	if t.Item.DeletedAt != nil {
		return row.ReplacedAt.Before(*t.Item.DeletedAt)
	}
	return slices.Contains(row.PartFrom, nil)
}

func (t *comparedText) wordsOfRow(row, later *comparedRow) *comparedWords {
	switch {
	case row.WordsIn == wordsInItem:
		return t.present
	case row.WordsIn == wordsInNext && later != nil:
		return later.says
	case row.WordsIn == wordsInEvent && row.Event != nil:
		return t.wordsOf(*row.Event)
	case row.WordsIn == wordsInHere && t.kind == ItemComment:
		return t.wordsOf(comparedItem{Body: row.Words})
	case row.WordsIn == wordsInHere && len(row.PartTypes) == len(row.PartWords):
		return row.askedHere()
	}
	return nil
}

func (t *comparedText) wordsOf(item comparedItem) *comparedWords {
	if t.kind == ItemComment {
		return &comparedWords{characters: []rune(item.Body), sum: itemblocks.BodySHA256(item.Body)}
	}
	words := &comparedWords{parts: AskParts(model.Ask{Question: item.Question, Options: item.Options, Answer: item.Answer})}
	if item.Answer != nil {
		words.answeredBy = item.Answer.User
	}
	words.sum = askPartsSum(words.parts)
	return words
}

func (r *comparedRow) askedHere() *comparedWords {
	words := &comparedWords{answeredBy: r.AnsweredBy}
	for index, text := range r.PartWords {
		part := askPart(r.PartTypes[index], text)
		if part.Type == AskAnswerPart {
			part = askAnswerPart(model.AskAnswer{User: r.AnsweredBy, Text: &text})
		}
		words.parts = append(words.parts, part)
	}
	words.sum = askPartsSum(words.parts)
	return words
}

func (t *comparedText) wordsColumn(row *comparedRow) string {
	switch {
	case row.WordsIn == wordsInEvent:
		return "words_event"
	case row.WordsIn == wordsInHere && t.kind == ItemAsk:
		return "part_words"
	case row.WordsIn == wordsInHere:
		return "words"
	}
	return "words_in"
}

func (t *comparedText) checkHistory() {
	var corrections []int64
	for index := range t.rows {
		row := &t.rows[index]
		if row.CorrectionID == nil {
			t.check(row.Number != nil, "correction_id")
			continue
		}
		corrections = append(corrections, *row.CorrectionID)
		for _, correction := range t.History {
			if correction.ID != *row.CorrectionID {
				continue
			}
			t.check(row.says != nil && row.says.sum == correction.Sum, t.wordsColumn(row))
			t.check(bytes.Equal(row.ReplacedBy, correction.EditedBy), "replaced_by")
			t.check(row.ReplacedAt != nil && row.ReplacedAt.Equal(correction.EditedAt), "replaced_at")
		}
	}
	t.check(slices.EqualFunc(corrections, t.History, func(id int64, correction comparedCorrection) bool { return id == correction.ID }), "correction_id")
}

func (t *comparedText) checkTime(place int) {
	row, present := &t.rows[place], place == len(t.rows)-1
	if t.Item.Moved && *row.Number == 1 {
		return
	}
	var times []time.Time
	for _, block := range t.Blocks {
		if block.ChangedRevision == *row.Number {
			times = append(times, block.ChangedAt)
		}
		texts := t.texts[block.ID]
		if len(texts) == 0 {
			continue
		}
		if texts[0].Revision == *row.Number && block.MadeAt != nil && !t.Item.Moved {
			times = append(times, *block.MadeAt)
		}
		if last := texts[len(texts)-1]; last.Revision == *row.Number && last.Text == nil && block.RemovedAt != nil {
			times = append(times, *block.RemovedAt)
		}
	}
	if len(times) == 0 && present {
		saved := *cmp.Or(t.Item.DeletedAt, t.Item.EditedAt, &t.Item.CreatedAt)
		if row.At != nil && !row.At.Equal(saved) && t.savedEarlier(row) {
			t.counts["times_of_an_earlier_save"]++
			return
		}
		times = append(times, saved)
	}
	if len(times) == 0 {
		t.counts["times_unknown"]++
	}
	for _, at := range times {
		t.check(row.At != nil && row.At.Equal(at), "at")
	}
}

func (t *comparedText) savedEarlier(row *comparedRow) bool {
	if t.Item.DeletedAt != nil || slices.ContainsFunc(t.rows, func(other comparedRow) bool { return other.At != nil && other.At.After(*row.At) }) {
		return false
	}
	if slices.ContainsFunc(row.Saves, func(save comparedItem) bool {
		return save.Truncated && strings.HasPrefix(t.Item.Body, save.Body) || t.wordsOf(save).sum == t.present.sum
	}) {
		return true
	}
	return t.kind == ItemComment && row.At.Equal(t.Item.CreatedAt) && !slices.ContainsFunc(t.rows, func(earlier comparedRow) bool {
		return earlier.says == nil || earlier.says.sum != t.present.sum
	})
}

func (t *comparedText) newestText(block string, edition int) *comparedBlockText {
	var newest *comparedBlockText
	for index, text := range t.texts[block] {
		if text.Revision <= edition {
			newest = &t.texts[block][index]
		}
	}
	return newest
}

func (t *comparedText) checkParts(row *comparedRow, present bool) {
	words, edition := row.says, *row.Number
	stands := map[string]bool{}
	texts := make([]*string, len(row.PartIDs))
	t.check(words == nil || t.kind == ItemComment || len(words.parts) == len(row.PartIDs), t.wordsColumn(row))
	for index, id := range row.PartIDs {
		t.check(!stands[id], "part_ids")
		stands[id] = true
		block, known := t.blocks[id]
		newest := t.newestText(id, edition)
		made, changed := 1, 1
		switch {
		case newest != nil && newest.Text != nil:
			made, changed, texts[index] = t.texts[id][0].Revision, newest.Revision, newest.Text
			if block.MadeAt == nil {
				made = 0
			}
		case newest != nil || !known || !t.Item.Moved:
			t.check(false, "part_ids")
			continue
		}
		t.check(row.PartMade[index] != nil && (*row.PartMade[index] == made || t.Item.Moved && *row.PartMade[index] == 1), "part_made")
		t.check(row.PartChanged[index] == changed && (!present || block.ChangedRevision == changed), "part_changed")
		t.check(!present || row.PartTypes[index] == block.Type, "part_types")
		if t.kind == ItemAsk && words != nil && index < len(words.parts) {
			t.check(samePartText(words.parts[index].Text, *texts[index]), t.wordsColumn(row))
			t.check(words.parts[index].Type == row.PartTypes[index], "part_types")
		}
	}
	if t.kind == ItemComment {
		t.checkPlaces(row, texts)
	}
	for id := range t.texts {
		newest := t.newestText(id, edition)
		t.check(newest == nil || newest.Text == nil || stands[id], "part_ids")
	}
	t.checkPartsWithoutTexts(edition, stands)
	if present {
		var ids []string
		for _, block := range t.Blocks {
			if block.Position != nil {
				ids = append(ids, block.ID)
			}
		}
		t.check(slices.Equal(row.PartIDs, ids), "part_ids")
	}
}

func (t *comparedText) checkPlaces(row *comparedRow, texts []*string) {
	if row.says == nil {
		t.check(row.WordsIn != wordsLost || !slices.ContainsFunc(slices.Concat(row.PartFrom, row.PartTo), func(place *int) bool { return place != nil }), "part_from")
		return
	}
	characters, end, gaps := row.says.characters, 0, slices.Contains(row.PartFrom, nil)
	var stored []string
	unplaced := 0
	for index, text := range texts {
		from, to := row.PartFrom[index], row.PartTo[index]
		if text != nil {
			stored = append(stored, *text)
		}
		switch {
		case from == nil && to == nil:
			if text != nil {
				unplaced++
			}
		case from == nil || to == nil || text == nil || *from < end || *to < *from || *to > len(characters):
			t.check(false, "part_from")
		default:
			t.check(samePartText(string(characters[*from:*to]), *text), "part_from")
			t.check(gaps || isBlank(characters[end:*from]), "part_from")
			end = *to
		}
	}
	t.check(gaps || isBlank(characters[end:]), "part_from")
	if unplaced > 0 && unplaced == len(stored) && !holdsEach(string(characters), stored) {
		t.counts["parts_without_places"] += int64(unplaced)
	} else {
		t.check(unplaced == 0, "part_from")
	}
}

func holdsEach(words string, texts []string) bool {
	words = strings.ReplaceAll(words, "\r\n", "\n")
	return !slices.ContainsFunc(texts, func(text string) bool { return !strings.Contains(words, strings.ReplaceAll(text, "\r\n", "\n")) })
}

func isBlank(characters []rune) bool {
	return strings.TrimSpace(string(characters)) == ""
}

func samePartText(one, other string) bool {
	return strings.ReplaceAll(one, "\r\n", "\n") == strings.ReplaceAll(other, "\r\n", "\n")
}

func (t *comparedText) checkPartsWithoutTexts(edition int, stands map[string]bool) {
	if !t.Item.Moved {
		return
	}
	for _, block := range t.Blocks {
		unrecorded := t.newestText(block.ID, edition) == nil && block.ChangedRevision <= edition
		removedBefore := block.Position == nil && len(t.texts[block.ID]) == 0
		t.check(!unrecorded || removedBefore || stands[block.ID], "part_ids")
	}
}

func (t *comparedText) checkAnswerer(row *comparedRow) {
	words := row.says
	if words == nil {
		return
	}
	answer := slices.IndexFunc(words.parts, func(part itemblocks.Block) bool { return part.Type == AskAnswerPart })
	if answer < 0 {
		t.check(words.answeredBy == "", "answered_by")
		return
	}
	if answer < len(row.PartIDs) {
		maker := t.blocks[row.PartIDs[answer]].MadeBy
		t.check(maker == nil || maker.ID == words.answeredBy, "answered_by")
	}
}
