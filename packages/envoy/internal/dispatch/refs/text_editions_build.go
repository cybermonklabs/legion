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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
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
	id                  string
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
}

const (
	countLost     = "lost"
	countUnplaced = "parts_without_places"
	countGaveUp   = "gave_up"
	countInexact  = "inexact"

	wordingsReadAtOnce = 4 << 20
	buildSilentAtMost  = time.Second
)

type builtComment struct {
	id      string
	version string
	comment *storedComment
	gone    bool
	behind  bool
	rows    []textEditionRow
	times   []editionTime
	counts  map[string]int
}

func buildCommentEditions(ctx context.Context, tx pgx.Tx, id string, awake func() error) (*builtComment, error) {
	built := &builtComment{id: id}
	var err error
	if built.version, err = commentVersion(ctx, tx, id); err != nil {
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
	if version, err := commentVersion(ctx, tx, id); err != nil || version != built.version {
		return nil, err
	}
	built.comment = comment
	if built.behind = comment.revision == 0 || comment.bodySum != comment.wordings[len(comment.wordings)-1].sum; built.behind {
		return built, nil
	}
	match, err := comment.match(awake)
	if err != nil {
		return nil, fmt.Errorf("match the wordings of the comment %s: %w", id, err)
	}
	built.times = comment.times(match.rows)
	if comment.moved && len(comment.stood) == 0 && comment.hearNoFirstText(match.rows, built.times) {
		if match, err = comment.match(awake); err != nil {
			return nil, fmt.Errorf("match the wordings of the comment %s: %w", id, err)
		}
		built.times = comment.times(match.rows)
	}
	built.rows = match.rows
	built.counts = map[string]int{
		countLost: match.lost, countUnplaced: match.unplaced, countGaveUp: match.gaveUp, countInexact: comment.inexact(match.rows, built.times),
	}
	return built, nil
}

func commentVersion(ctx context.Context, tx pgx.Tx, id string) (string, error) {
	var version string
	err := tx.QueryRow(ctx, `
		select concat_ws(' ',
			(select c.xmin::text from comments c where c.id = $1::uuid),
			(select s.xmin::text from comment_block_state s where s.comment_id = $1::uuid),
			(select count(*) || ' ' || coalesce(max(h.id), 0) from post_body_history h where h.comment_id = $1::uuid),
			(select string_agg(b.xmin::text, ',' order by b.block_id) from comment_blocks b where b.comment_id = $1::uuid),
			(select public.text_edition_sum(string_agg(t.xmin::text, ',' order by t.block_id, t.revision)) from comment_block_texts t where t.comment_id = $1::uuid),
			(select string_agg(e.xmin::text, ',' order by e.place) from text_editions e where e.comment_id = $1::uuid))`, id).Scan(&version)
	if err != nil {
		return "", fmt.Errorf("read which version of the comment %s stands: %w", id, err)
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
	comment := &storedComment{id: id, stood: map[int]time.Time{}}
	unheard := map[string]bool{}
	parts := map[string]*storedEditionPart{}
	var body string
	var sizes []int
	batch := &pgx.Batch{}
	batch.Queue(`
		select c.body, c.created_at, c.edited_at, c.deleted_at, exists (select from messages m where m.id = c.id),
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
		from text_editions e where e.comment_id = $1::uuid and e.number is not null`, id).Query(func(rows pgx.Rows) error {
		var number int
		var at *time.Time
		var without []string
		_, err := pgx.ForEachRow(rows, []any{&number, &at, &without}, func() error {
			comment.stood[number] = time.Time{}
			if at != nil {
				comment.stood[number] = *at
			}
			for _, part := range without {
				unheard[part] = true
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
		select id, type = 'comment.created', payload ->> 'body', coalesce((payload ->> 'edited_at')::timestamptz, created_at)
		from events
		where type in ('comment.created', 'comment.edited') and payload ->> 'id' = $1 and payload ->> 'body_truncated' is distinct from 'true'
			and payload ->> 'body' is not null
		order by id`, id).Query(func(rows pgx.Rows) error {
		var event wordingEvent
		var words string
		_, err := pgx.ForEachRow(rows, []any{&event.id, &event.created, &words, &event.at}, func() error {
			event.sum = itemblocks.BodySHA256(words)
			if event.created && len(comment.events) == 0 {
				comment.created = keptWords(words)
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
		part.unheard = comment.deletedAt == nil && (unheard[part.id] || part.cameWithoutText(comment.createdAt))
	}
	slices.SortFunc(comment.parts, func(first, second *storedEditionPart) int {
		return compareBlockIDs(first.id, second.id)
	})
	return comment, nil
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

func (p *storedEditionPart) changedIn(edition int) time.Time {
	var at time.Time
	if p.changedRevision == edition {
		at = p.changedAt
	}
	if len(p.revisions) == 0 {
		return at
	}
	if p.madeAt != nil && !p.unheard && p.revisions[0] == edition && p.madeAt.After(at) {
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
	return matchTextEditions(c.wordings, editions, c.created, c.deletedAt != nil, awake)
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
			if at := part.changedIn(row.number); at.After(changed) {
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

func (c *storedComment) inexact(rows []textEditionRow, times []editionTime) int {
	if slices.ContainsFunc(rows, func(row textEditionRow) bool { return row.number == 0 && row.wordsIn != wordsInNext }) {
		return 1
	}
	if !c.moved || c.deletedAt != nil {
		return 0
	}
	for _, part := range c.parts {
		if part.unheard && rows[0].number == 0 ||
			!part.unheard && len(c.stood) == 0 && len(part.revisions) > 0 && part.revisions[0] > 1 && c.firstTextEvent(part, rows, times) == nil {
			return 1
		}
	}
	return 0
}

var errHeldTooLong = errors.New("the rows of the comment took longer than a save may wait")

const stopStatementsAt = `select set_config('statement_timeout',
	greatest(1, ceil(1000 * extract(epoch from $1::timestamptz - clock_timestamp())))::integer::text, true)`

func (b *builtComment) write(ctx context.Context, tx pgx.Tx, deadline *time.Time) error {
	c := b.comment
	batch := &pgx.Batch{}
	batch.Queue(`delete from text_editions where comment_id = $1::uuid`, c.id)
	for index, row := range b.rows {
		var number, nextPart *int
		var sum *string
		var event, correction *int64
		var replacedBy []byte
		var replacedAt *time.Time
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
			correction, replacedBy, replacedAt = &wording.id, wording.by, &wording.at
		}
		var ids, types []string
		var made, changed []int
		var from, to []*int
		if row.number > 0 {
			number = &row.number
			ids, types, made, changed, from, to = []string{}, []string{}, []int{}, []int{}, []*int{}, []*int{}
		}
		for _, placed := range row.parts {
			part := c.part(placed.id)
			_, since := part.textAt(row.number)
			ids, types = append(ids, placed.id), append(types, placed.nodeType)
			made, changed = append(made, part.made()), append(changed, since)
			if placed.from < 0 {
				from, to = append(from, nil), append(to, nil)
			} else {
				from, to = append(from, &placed.from), append(to, &placed.to)
			}
		}
		if deadline != nil {
			batch.Queue(stopStatementsAt, *deadline)
		}
		batch.Queue(`
			insert into text_editions (comment_id, place, number, at, text_sha256, next_part, words_in, words, words_event,
				correction_id, replaced_by, replaced_at, part_ids, part_types, part_made, part_changed, part_from, part_to)
			select $1::uuid, $2::integer, $3::integer, $4::timestamptz, $5::text, $6::integer, $7::text,
				case when $7::text = 'here' then (select h.body from post_body_history h where h.id = $9::bigint) end, $8::bigint,
				$9::bigint, $10::jsonb, $11::timestamptz, $12::text[], $13::text[], $14::integer[], $15::integer[], $16::integer[], $17::integer[]
			where $18::timestamptz is null or clock_timestamp() < $18::timestamptz`,
			c.id, index+1, number, b.times[index].at, sum, nextPart, row.wordsIn, event,
			correction, replacedBy, replacedAt, ids, types, made, changed, from, to, deadline).Exec(func(written pgconn.CommandTag) error {
			if written.RowsAffected() == 0 {
				return errHeldTooLong
			}
			return nil
		})
	}
	return tx.SendBatch(ctx, batch).Close()
}

func (c *storedComment) part(id string) *storedEditionPart {
	index, _ := slices.BinarySearchFunc(c.parts, id, func(part *storedEditionPart, id string) int { return compareBlockIDs(part.id, id) })
	return c.parts[index]
}
