package refs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type storedEditionPart struct {
	id, nodeType    string
	position        *int
	changedRevision int
	changedAt       time.Time
	madeAt          *time.Time
	removedAt       *time.Time

	revisions []int
	texts     []*partText
	unheard   bool
}

type replacedWording struct {
	id int64
	by []byte
	at time.Time
}

type wordingEvent struct {
	id      int64
	created bool
	sum     string
	at      time.Time
}

type storedComment struct {
	createdAt           time.Time
	editedAt, deletedAt *time.Time
	moved               bool

	revision, nextPart int
	bodySum            string

	wordings []*wordingCut
	replaced []replacedWording
	created  *wordingCut
	parts    []*storedEditionPart
	events   []wordingEvent
	stood    map[int]time.Time
	// firstEdit is the time of the first edit that the comment had as a comment.
	firstEdit *time.Time
}

const (
	wordingsReadAtOnce = 4 << 20
	partsWrittenAtOnce = 20_000
	buildSilentAtMost  = time.Second
)

type builtComment struct {
	id      string
	version string
	gone    bool
	behind  bool
	unread  bool
	rows    []builtRow
	gaveUp  int
	inexact bool
}

type builtRow struct {
	parts  int
	values []any
}

func buildCommentEditions(ctx context.Context, tx pgx.Tx, id string, awake func() error) (*builtComment, error) {
	built := &builtComment{id: id}
	var err error
	if built.version, err = textVersion(ctx, tx, ItemComment, id); err != nil {
		return nil, err
	}
	comment, err := readStoredComment(ctx, tx, id, awake)
	if errors.Is(err, pgx.ErrNoRows) {
		built.gone = true
		return built, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the comment %s for text_editions: %w", id, err)
	}
	if version, err := textVersion(ctx, tx, ItemComment, id); err != nil || version != built.version {
		return nil, err
	}
	if built.behind = comment.revision == 0; built.behind {
		return built, nil
	}
	if built.unread = comment.bodySum != comment.wordings[len(comment.wordings)-1].sum; built.unread {
		if built.behind = !comment.endAtIndexedWords(); built.behind {
			return built, nil
		}
	}
	match, err := comment.match(awake)
	if err != nil {
		return nil, fmt.Errorf("match the wordings of the comment %s: %w", id, err)
	}
	times := comment.times(match.rows)
	if comment.moved && len(comment.stood) == 0 && comment.hearNoFirstText(match.rows, times) {
		if match, err = comment.match(awake); err != nil {
			return nil, fmt.Errorf("match the wordings of the comment %s: %w", id, err)
		}
		times = comment.times(match.rows)
	}
	built.gaveUp, built.inexact = match.gaveUp, comment.inexact(match.rows, times)
	for index := range match.rows {
		if err := awake(); err != nil {
			return nil, err
		}
		built.rows = append(built.rows, comment.row(match.rows[index], index+1, times[index]))
	}
	return built, nil
}

func textVersion(ctx context.Context, tx pgx.Tx, kind ItemKind, id string) (string, error) {
	tables, err := kind.tables()
	if err != nil {
		return "", err
	}
	corrections := ""
	if kind == ItemComment {
		corrections = `(select count(*) || ' ' || coalesce(max(h.id), 0) from post_body_history h where h.comment_id = $1::uuid),`
	}
	var version string
	if err := tx.QueryRow(ctx, `
		select concat_ws(' ', `+corrections+`
			(select i.xmin::text from `+tables.items+` i where i.id = $1::uuid),
			(select s.xmin::text from `+tables.state+` s where s.`+tables.item+` = $1::uuid),
			(select string_agg(b.xmin::text, ',' order by b.block_id) from `+tables.blocks+` b where b.`+tables.item+` = $1::uuid),
			(select public.text_edition_sum(string_agg(t.xmin::text, ',' order by t.block_id, t.revision)) from `+tables.texts+` t where t.`+tables.item+` = $1::uuid),
			(select string_agg(e.xmin::text, ',' order by e.place) from text_editions e where e.`+tables.item+` = $1::uuid))`, id).Scan(&version); err != nil {
		return "", fmt.Errorf("read which version of the %s %s stands: %w", kind, id, err)
	}
	return version, nil
}

func keepAwake(ctx context.Context, tx pgx.Tx, silent time.Duration) func() error {
	spoke := clock.Real().Now()
	return func() error {
		if clock.Real().Now().Sub(spoke) < silent {
			return nil
		}
		_, err := tx.Exec(ctx, `select`)
		spoke = clock.Real().Now()
		return err
	}
}

func readStoredComment(ctx context.Context, tx pgx.Tx, id string, awake func() error) (*storedComment, error) {
	comment := &storedComment{stood: map[int]time.Time{}}
	stoodWithoutText := map[string]int{}
	parts := map[string]*storedEditionPart{}
	var body string
	var sizes []int
	batch := &pgx.Batch{}
	batch.Queue(`
		select c.body, c.created_at, c.edited_at, c.deleted_at, c.moved,
			s.revision, s.next_block, coalesce(s.body_sha256, '')
		from comments c join comment_block_state s on s.comment_id = c.id where c.id = $1::uuid`, id).QueryRow(func(row pgx.Row) error {
		return row.Scan(&body, &comment.createdAt, &comment.editedAt, &comment.deletedAt, &comment.moved,
			&comment.revision, &comment.nextPart, &comment.bodySum)
	})
	batch.Queue(`select id, edited_by, edited_at, octet_length(body) from post_body_history where comment_id = $1::uuid order by edited_at, id`, id).Query(func(rows pgx.Rows) error {
		var wording replacedWording
		var size int
		_, err := pgx.ForEachRow(rows, []any{&wording.id, &wording.by, &wording.at, &size}, func() error {
			comment.replaced, sizes = append(comment.replaced, wording), append(sizes, size)
			return nil
		})
		return err
	})
	batch.Queue(`
		select e.number, e.at, array(
			select part.id from unnest(e.part_ids, e.part_from) as part (id, place) where part.place is null)
		from text_editions e where e.comment_id = $1::uuid and e.number is not null order by e.number desc`, id).Query(func(rows pgx.Rows) error {
		var number int
		var at *time.Time
		var without []string
		_, err := pgx.ForEachRow(rows, []any{&number, &at, &without}, func() error {
			comment.stood[number] = time.Time{}
			if at != nil {
				comment.stood[number] = *at
			}
			for _, part := range without {
				stoodWithoutText[part] = number
			}
			return nil
		})
		return err
	})
	batch.Queue(`
		select block_id, type, position, changed_revision, changed_at, made_at, removed_at
		from comment_blocks where comment_id = $1::uuid`, id).Query(func(rows pgx.Rows) error {
		var part storedEditionPart
		_, err := pgx.ForEachRow(rows, []any{&part.id, &part.nodeType, &part.position, &part.changedRevision, &part.changedAt, &part.madeAt, &part.removedAt}, func() error {
			read := part
			comment.parts, parts[read.id] = append(comment.parts, &read), &read
			return nil
		})
		return err
	})
	batch.Queue(`select block_id, revision, text from comment_block_texts where comment_id = $1::uuid order by revision`, id).Query(func(rows pgx.Rows) error {
		var block string
		var revision int
		var text *string
		_, err := pgx.ForEachRow(rows, []any{&block, &revision, &text}, func() error {
			if part := parts[block]; part != nil {
				var read *partText
				if text != nil {
					read = newPartText(*text)
				}
				part.revisions, part.texts = append(part.revisions, revision), append(part.texts, read)
			}
			return nil
		})
		return err
	})
	batch.Queue(`
		select id, type = 'comment.created', case when payload ->> 'body_truncated' is distinct from 'true' then payload ->> 'body' end,
			coalesce((payload ->> 'edited_at')::timestamptz, created_at)
		from events
		where type in ('comment.created', 'comment.edited') and payload ->> 'id' = $1
		order by id`, id).Query(func(rows pgx.Rows) error {
		var event wordingEvent
		var words *string
		_, err := pgx.ForEachRow(rows, []any{&event.id, &event.created, &words, &event.at}, func() error {
			if edit := event.at; !event.created && (comment.firstEdit == nil || edit.Before(*comment.firstEdit)) {
				comment.firstEdit = &edit
			}
			if words == nil {
				return nil
			}
			event.sum = itemblocks.BodySHA256(*words)
			if event.created && len(comment.events) == 0 {
				comment.created = keptWords(*words)
			}
			comment.events = append(comment.events, event)
			return nil
		})
		return err
	})
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	if err := comment.readWordings(ctx, tx, sizes, awake); err != nil {
		return nil, err
	}
	comment.wordings = append(comment.wordings, keptWords(body))
	for _, part := range comment.parts {
		edition, stood := stoodWithoutText[part.id]
		part.unheard = comment.deletedAt == nil && (stood && !part.hasTextSince(edition) || part.cameWithoutText(comment.createdAt))
	}
	slices.SortFunc(comment.parts, func(first, second *storedEditionPart) int {
		return compareBlockIDs(first.id, second.id)
	})
	return comment, nil
}

// endAtIndexedWords leaves out the words that no index has read, and the corrections that replaced them. So the
// editions end with the one that the old tables have last, and a save that comes next counts on from it.
func (c *storedComment) endAtIndexedWords() (found bool) {
	if c.deletedAt != nil {
		return false
	}
	for last := len(c.replaced) - 1; last >= 0; last-- {
		if c.wordings[last].sum != c.bodySum {
			continue
		}
		c.editedAt = nil
		if last > 0 {
			c.editedAt = &c.replaced[last-1].at
		}
		for index := range c.events {
			if event := &c.events[index]; !event.created && event.sum == c.bodySum && !event.at.After(c.replaced[last].at) {
				c.editedAt = &event.at
			}
		}
		c.wordings, c.replaced = c.wordings[:last+1], c.replaced[:last]
		return true
	}
	return false
}

func keptWords(words string) *wordingCut {
	return newWordingCut(words, func() (string, error) { return words, nil })
}

func (c *storedComment) readWordings(ctx context.Context, tx pgx.Tx, sizes []int, awake func() error) error {
	for from := 0; from < len(sizes); {
		to, bytes := from, 0
		var ids []int64
		for ; to < len(sizes) && (to == from || bytes+sizes[to] <= wordingsReadAtOnce); to++ {
			ids, bytes = append(ids, c.replaced[to].id), bytes+sizes[to]
		}
		rows, err := tx.Query(ctx, `
			select h.body from unnest($1::bigint[]) with ordinality as wording (id, step)
			join post_body_history h on h.id = wording.id order by wording.step`, ids)
		if err != nil {
			return err
		}
		read, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(read) != len(ids) {
			return fmt.Errorf("%d of %d earlier wordings are there", len(read), len(ids))
		}
		for index, words := range read {
			c.wordings = append(c.wordings, newWordingCut(words, func() (words string, err error) {
				err = tx.QueryRow(ctx, `select body from post_body_history where id = $1`, ids[index]).Scan(&words)
				return words, err
			}))
			if err := awake(); err != nil {
				return err
			}
		}
		from = to
	}
	return nil
}

func compareBlockIDs(first, second string) int {
	return cmp.Or(cmp.Compare(len(first), len(second)), cmp.Compare(first, second))
}

func (p *storedEditionPart) hasTextSince(edition int) bool {
	return len(p.revisions) > 0 && p.revisions[0] <= edition
}

func (p *storedEditionPart) cameWithoutText(created time.Time) bool {
	if len(p.texts) == 0 {
		return p.position != nil
	}
	return p.texts[0] == nil || p.revisions[0] > 1 && p.madeAt != nil && !p.madeAt.After(created)
}

func (p *storedEditionPart) textAt(edition int) (text *partText, since int) {
	for index := len(p.revisions) - 1; index >= 0; index-- {
		if p.revisions[index] <= edition {
			if p.texts[index] == nil {
				return nil, 0
			}
			return p.texts[index], p.revisions[index]
		}
	}
	if p.unheard {
		return nil, 1
	}
	return nil, 0
}

func (p *storedEditionPart) made() int {
	switch {
	case p.unheard:
		return 1
	case p.madeAt == nil || len(p.revisions) == 0:
		return 0
	}
	return p.revisions[0]
}

func (p *storedEditionPart) changedIn(edition int, moved bool) time.Time {
	var at time.Time
	if p.changedRevision == edition {
		at = p.changedAt
	}
	if len(p.revisions) == 0 {
		return at
	}
	if p.madeAt != nil && !p.unheard && !moved && p.revisions[0] == edition && p.madeAt.After(at) {
		at = *p.madeAt
	}
	if p.removedAt != nil && p.revisions[len(p.revisions)-1] == edition && p.removedAt.After(at) {
		at = *p.removedAt
	}
	return at
}

func (c *storedComment) match(awake func() error) (textEditionsMatch, error) {
	editions := make([][]editionPart, c.revision)
	if c.deletedAt == nil {
		for number := 1; number <= c.revision; number++ {
			for _, part := range c.parts {
				if text, since := part.textAt(number); since > 0 {
					editions[number-1] = append(editions[number-1], editionPart{id: part.id, nodeType: part.nodeType, text: text})
				}
			}
		}
		positions := map[string]int{}
		for _, part := range c.parts {
			if part.position != nil {
				positions[part.id] = *part.position
			}
		}
		slices.SortStableFunc(editions[c.revision-1], func(first, second editionPart) int {
			return positions[first.id] - positions[second.id]
		})
	}
	return matchTextEditions(storedWordings{
		wordings: c.wordings, created: c.created, deleted: c.deletedAt != nil, moved: c.moved, ofTheMessage: c.replacedInTheMessage(),
	}, editions, awake)
}

// replacedInTheMessage counts the wordings that were replaced before the comment was one. Every edit of a comment has
// an event comment.edited at its time, and the edit of a message has none of that type.
func (c *storedComment) replacedInTheMessage() int {
	if !c.moved {
		return 0
	}
	first := slices.IndexFunc(c.replaced, func(wording replacedWording) bool {
		return c.firstEdit != nil && !wording.at.Before(*c.firstEdit) || c.deletedAt != nil && !wording.at.Before(*c.deletedAt)
	})
	if first < 0 {
		return len(c.replaced)
	}
	return first
}

type editionTime struct {
	event *wordingEvent
	at    *time.Time
}

func (c *storedComment) times(rows []textEditionRow) []editionTime {
	until := make([]*time.Time, len(rows))
	for index := len(rows) - 1; index >= 0; index-- {
		if wording := rows[index].wording; wording >= 0 && wording < len(c.replaced) {
			until[index] = &c.replaced[wording].at
		} else if index+1 < len(rows) {
			until[index] = until[index+1]
		}
	}
	times := make([]editionTime, len(rows))
	next := 0
	for index, row := range rows {
		if row.number == 0 {
			continue
		}
		if row.sum != "" {
			for step := next; step < len(c.events); step++ {
				event := &c.events[step]
				if event.sum == row.sum && (until[index] == nil || !event.at.After(*until[index])) {
					times[index].event, next = event, step+1
					break
				}
			}
		}
		var changed time.Time
		for _, part := range c.parts {
			if at := part.changedIn(row.number, c.moved); at.After(changed) {
				changed = at
			}
		}
		stood := c.stood[row.number]
		switch {
		case !changed.IsZero():
			times[index].at = &changed
		case row.wordsIn == wordsInItem:
			times[index].at = &c.createdAt
			if c.deletedAt != nil {
				times[index].at = c.deletedAt
			} else if c.editedAt != nil {
				times[index].at = c.editedAt
			}
		case times[index].event != nil:
			times[index].at = &times[index].event.at
		case !stood.IsZero():
			times[index].at = &stood
		}
	}
	return times
}

func (c *storedComment) hearNoFirstText(rows []textEditionRow, times []editionTime) bool {
	found := false
	for _, part := range c.parts {
		if event := c.firstTextEvent(part, rows, times); event != nil && part.madeAt.Before(event.at) {
			part.unheard, found = true, true
		}
	}
	return found
}

func (c *storedComment) firstTextEvent(part *storedEditionPart, rows []textEditionRow, times []editionTime) *wordingEvent {
	if c.deletedAt != nil || part.unheard || part.madeAt == nil || len(part.revisions) == 0 || part.revisions[0] == 1 {
		return nil
	}
	index := slices.IndexFunc(rows, func(row textEditionRow) bool { return row.number == part.revisions[0] })
	if index < 0 {
		return nil
	}
	return times[index].event
}

func (c *storedComment) inexact(rows []textEditionRow, times []editionTime) bool {
	if slices.ContainsFunc(rows, func(row textEditionRow) bool { return row.number == 0 && row.wordsIn != wordsInNext }) {
		return true
	}
	if !c.moved || c.deletedAt != nil {
		return false
	}
	for _, part := range c.parts {
		if part.unheard && rows[0].number == 0 ||
			!part.unheard && len(c.stood) == 0 && len(part.revisions) > 0 && part.revisions[0] > 1 && c.firstTextEvent(part, rows, times) == nil {
			return true
		}
	}
	return false
}

func (b *builtComment) write(ctx context.Context, tx pgx.Tx, deadline time.Time) error {
	var mirrors string
	if err := tx.QueryRow(ctx, `select coalesce(current_setting('dispatch.copy_mirrors', true), '')`).Scan(&mirrors); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `select set_config('dispatch.copy_mirrors', 'on', true)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from text_editions where comment_id = $1::uuid`, b.id); err != nil {
		return err
	}
	for rows := b.rows; len(rows) > 0; {
		batch := &pgx.Batch{}
		for parts := 0; len(rows) > 0 && parts < partsWrittenAtOnce; rows = rows[1:] {
			parts += 1 + rows[0].parts
			batch.Queue(stopStatementsAt, deadline)
			batch.Queue(`
				insert into text_editions (comment_id, place, number, at, text_sha256, next_part, words_in, words, words_event,
					correction_id, replaced_by, replaced_at, part_ids, part_types, part_made, part_changed, part_from, part_to)
				select $2::uuid, $3::integer, $4::integer, $5::timestamptz, $6::text, $7::integer, $8::text,
					case when $8::text = 'here' then (select h.body from post_body_history h where h.id = $10::bigint) end, $9::bigint,
					$10::bigint, $11::jsonb, $12::timestamptz, $13::text[], $14::text[], $15::integer[], $16::integer[], $17::integer[], $18::integer[]
				where clock_timestamp() < $1::timestamptz`, append([]any{deadline, b.id}, rows[0].values...)...).Exec(func(written pgconn.CommandTag) error {
				if written.RowsAffected() == 0 {
					return store.ErrTableCopyHeldTooLong
				}
				return nil
			})
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `select set_config('dispatch.copy_mirrors', $1, true)`, mirrors)
	return err
}

func (c *storedComment) row(row textEditionRow, place int, time editionTime) builtRow {
	var number, nextPart *int
	var sum *string
	var event, correction *int64
	var replacedBy []byte
	var replacedAt any
	if row.sum != "" {
		sum = &row.sum
	}
	switch row.wordsIn {
	case wordsInItem:
		nextPart = &c.nextPart
	case wordsInEvent:
		event = &c.events[0].id
	}
	if row.wording >= 0 && row.wording < len(c.replaced) {
		wording := c.replaced[row.wording]
		correction, replacedBy, replacedAt = &wording.id, wording.by, wording.at
	}
	var ids, types []string
	var made, changed []int
	var from, to []pgtype.Int4
	if row.number > 0 {
		number = &row.number
		ids, types, made, changed, from, to = []string{}, []string{}, []int{}, []int{}, []pgtype.Int4{}, []pgtype.Int4{}
	}
	for _, placed := range row.parts {
		part := c.part(placed.id)
		_, since := part.textAt(row.number)
		ids, types = append(ids, placed.id), append(types, placed.nodeType)
		made, changed = append(made, part.made()), append(changed, since)
		hasPlace := placed.from >= 0
		from = append(from, pgtype.Int4{Int32: int32(placed.from), Valid: hasPlace})
		to = append(to, pgtype.Int4{Int32: int32(placed.to), Valid: hasPlace})
	}
	return builtRow{parts: len(ids), values: []any{
		place, number, time.at, sum, nextPart, row.wordsIn, event, correction, replacedBy, replacedAt, ids, types, made, changed, from, to,
	}}
}

func (c *storedComment) part(id string) *storedEditionPart {
	index, _ := slices.BinarySearchFunc(c.parts, id, func(part *storedEditionPart, id string) int { return compareBlockIDs(part.id, id) })
	return c.parts[index]
}
