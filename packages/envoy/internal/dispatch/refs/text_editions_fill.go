package refs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// TextEditionsCopy is the name of the copy of the editions of comments and questions into text_editions.
	TextEditionsCopy = "text_editions"

	textEditionsMostTexts   = 500
	textEditionsBatchTarget = 200 * time.Millisecond
	textEditionsMostHeld    = 1 << 20
	textEditionsHold        = 2500 * time.Millisecond
	textEditionsSlice       = 20_000

	everyIDUpTo = "ffffffff-ffff-ffff-ffff-ffffffffffff"
)

// TextEditions copies the editions of comments and questions that stood in comment_blocks,
// comment_block_texts, post_body_history, ask_blocks and ask_block_texts before the triggers of
// text_editions, and compares both places. All wordings of a long comment with many editions take
// hundreds of megabytes, so each side reads and checks them one after another. To build such a comment,
// or one of very many parts, takes seconds, for which no save may wait: Fill leaves it to Again, and Again
// builds it before it asks for the lock of its owner. The server ends a session that is silent within a
// transaction for store.IdleTransactionTimeout, so a build sends a statement now and then. A TextEditions
// is for one caller at a time.
type TextEditions struct {
	ahead *builtComment
	hold  time.Duration
	slice int
}

type editedText struct{ Kind, ID string }

type textEditionsFillPlace struct {
	Walk   string         `json:"walk"`
	Owner  string         `json:"owner,omitempty"`
	Kind   string         `json:"kind,omitempty"`
	ID     string         `json:"id,omitempty"`
	Size   int            `json:"size,omitempty"`
	Counts map[string]int `json:"counts"`

	Left *store.OpenTableCopyItem `json:"left,omitempty"`
}

// Fill copies the next batch of texts after place. It walks the issues, then the documents of no issue,
// each under the lock that a save of their texts takes. Last it walks the texts that have no row yet.
// There it copies those that have no owner, and leaves to Again each one that moved meanwhile from an
// owner still to come to one already done. Few texts are left by then, so it looks for them in slices of
// the index. No lock of an owner orders the writes of a text that has none. So it locks the text itself,
// for which each new row of a part, a wording or an index has to wait, and the row of its index. A step
// ends before a text that it does not copy, and the next one marks that text and nothing else, as
// store.MarkTableCopyOpen asks. Fill counts what the old tables do not say in place.
func (c *TextEditions) Fill(ctx context.Context, tx pgx.Tx, place json.RawMessage) (next json.RawMessage, texts int, done bool, err error) {
	at := textEditionsFillPlace{Walk: walkIssues, Counts: map[string]int{}}
	if len(place) > 0 {
		if err := json.Unmarshal(place, &at); err != nil {
			return nil, 0, false, fmt.Errorf("read the place of the fill of text_editions: %w", err)
		}
	}
	if at.Walk == walkTexts {
		texts, done, err = c.fillUnowned(ctx, tx, &at)
	} else {
		texts, err = c.fillOwner(ctx, tx, &at)
	}
	if err != nil {
		return nil, 0, false, err
	}
	next, err = json.Marshal(at)
	return next, texts, done, err
}

func (c *TextEditions) fillOwner(ctx context.Context, tx pgx.Tx, at *textEditionsFillPlace) (int, error) {
	if at.Owner == "" {
		owner, err := nextTextOwner(ctx, tx, at.Walk, "")
		if err != nil {
			return 0, err
		}
		if owner == "" {
			at.Walk = afterWalk(at.Walk)
			return 0, nil
		}
		at.Owner = owner
	}
	owner, of := store.IssueOwner(at.Owner), "issue_key = $1"
	if at.Walk == walkDocuments {
		owner, of = store.ArtifactOwner(at.Owner), "artifact_id = $1::uuid"
	}
	if _, err := store.HoldOwner(ctx, tx, owner); err != nil {
		return 0, fmt.Errorf("hold %s for the fill of text_editions: %w", owner.LockKey(), err)
	}
	started := clock.Real().Now()
	at.Size = max(at.Size, 1)
	rows, err := tx.Query(ctx, `
		select kind, id::text from (
			(select 'ask' as kind, a.id from asks a where a.`+of+` and ('ask', a.id) > ($2, $3::uuid) order by a.id limit $4)
			union all
			(select 'comment', c.id from comments c where c.`+of+` and ('comment', c.id) > ($2, $3::uuid) order by c.id limit $4)
		) text order by kind, id limit $4`, at.Owner, at.Kind, max(at.ID, beforeEveryID), at.Size+1)
	if err != nil {
		return 0, fmt.Errorf("read the texts of %s: %w", owner.LockKey(), err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[editedText])
	if err != nil {
		return 0, fmt.Errorf("read the texts of %s: %w", owner.LockKey(), err)
	}
	batch := found[:min(len(found), at.Size)]
	if err := copyEditions(ctx, tx, batch, at.Counts); err != nil {
		return 0, err
	}
	at.Size = store.NextTimedBatch(at.Size, textEditionsMostTexts, clock.Real().Now().Sub(started), textEditionsBatchTarget, false)
	if len(batch) < len(found) {
		at.Kind, at.ID = batch[len(batch)-1].Kind, batch[len(batch)-1].ID
		return len(batch), nil
	}
	at.Kind, at.ID = "", ""
	if at.Owner, err = nextTextOwner(ctx, tx, at.Walk, at.Owner); err != nil {
		return 0, err
	}
	if at.Owner == "" {
		at.Walk = afterWalk(at.Walk)
	}
	return len(batch), nil
}

func (c *TextEditions) fillUnowned(ctx context.Context, tx pgx.Tx, at *textEditionsFillPlace) (int, bool, error) {
	if at.Kind == "" {
		at.Kind = string(ItemAsk)
	}
	tables, err := ItemKind(at.Kind).tables()
	if err != nil {
		return 0, false, err
	}
	if left := at.Left; left != nil {
		at.ID, at.Left = left.ID, nil
		return 0, false, store.MarkTableCopyOpen(ctx, tx, TextEditionsCopy, []store.OpenTableCopyItem{*left})
	}
	current := `true`
	if at.Kind == string(ItemComment) {
		current = `coalesce((select public.text_edition_sum(c.body) = s.body_sha256 from comments c where c.id = s.comment_id), false)`
	}
	from, end := max(at.ID, beforeEveryID), everyIDUpTo
	if err := tx.QueryRow(ctx, `select s.`+tables.item+`::text from `+tables.state+` s where s.`+tables.item+` > $1::uuid order by s.`+tables.item+` offset $2 limit 1`,
		from, cmp.Or(c.slice, textEditionsSlice)-1).Scan(&end); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, fmt.Errorf("read the next slice of the %ss: %w", at.Kind, err)
	}
	rows, err := tx.Query(ctx, `
		select s.`+tables.item+`::text, `+current+` from `+tables.state+` s
		where s.`+tables.item+` > $1::uuid and s.`+tables.item+` <= $5::uuid and s.revision > 0
			and not exists (select from text_editions e where e.`+tables.item+` = s.`+tables.item+` and e.words_in = 'item')
			and not exists (select from table_copy_open o where o.copy = $2 and o.kind = $3 and o.id = s.`+tables.item+`::text)
		order by s.`+tables.item+` limit $4`, from, TextEditionsCopy, at.Kind, textEditionsMostTexts, end)
	if err != nil {
		return 0, false, fmt.Errorf("read the %ss without editions: %w", at.Kind, err)
	}
	type indexedText struct {
		ID      string
		Current bool
	}
	missing, err := pgx.CollectRows(rows, pgx.RowToStructByPos[indexedText])
	if err != nil {
		return 0, false, fmt.Errorf("read the %ss without editions: %w", at.Kind, err)
	}
	if len(missing) == textEditionsMostTexts {
		end = missing[len(missing)-1].ID
	}
	started, texts := clock.Real().Now(), 0
	for _, text := range missing {
		if clock.Real().Now().Sub(started) > textEditionsBatchTarget {
			return texts, false, nil
		}
		if text.Current {
			left, err := copyUnowned(ctx, tx, tables, editedText{Kind: at.Kind, ID: text.ID}, at.Counts)
			if err != nil {
				return 0, false, err
			}
			if left != "" {
				at.Left = &store.OpenTableCopyItem{Kind: at.Kind, ID: text.ID, Why: store.TableCopyToBuild, Detail: left}
				return texts, false, nil
			}
			texts++
		}
		at.ID = text.ID
	}
	switch {
	case end != everyIDUpTo:
		at.ID = end
	case at.Kind == string(ItemAsk):
		at.Kind, at.ID = string(ItemComment), ""
	default:
		return texts, true, nil
	}
	return texts, false, nil
}

func copyUnowned(ctx context.Context, tx pgx.Tx, tables itemTables, text editedText, counts map[string]int) (left string, err error) {
	owner, _, err := sourceOwner(ctx, tx, text.Kind, text.ID)
	if err != nil {
		return "", err
	}
	if owner != nil {
		return "moved", nil
	}
	if held, err := holdUnownedEditions(ctx, tx, tables, text.ID); err != nil {
		return "", err
	} else if !held {
		return "locked", nil
	}
	return "", copyEditions(ctx, tx, []editedText{text}, counts)
}

func holdUnownedEditions(ctx context.Context, tx pgx.Tx, tables itemTables, id string) (bool, error) {
	held, err := tx.Exec(ctx, `select from `+tables.items+` where id = $1::uuid for update skip locked`, id)
	if err != nil {
		return false, fmt.Errorf("hold %s, which has no owner: %w", id, err)
	}
	if held.RowsAffected() == 0 {
		return false, nil
	}
	var free bool
	if err := tx.QueryRow(ctx, `
		select (select count(*) from `+tables.state+` where `+tables.item+` = $1::uuid)
			= (select count(*) from (select from `+tables.state+` where `+tables.item+` = $1::uuid for share skip locked) held)`, id).Scan(&free); err != nil {
		return false, fmt.Errorf("hold the index of %s, which has no owner: %w", id, err)
	}
	return free, nil
}

func copyEditions(ctx context.Context, tx pgx.Tx, texts []editedText, counts map[string]int) error {
	if len(texts) == 0 {
		return nil
	}
	kinds, ids := make([]string, len(texts)), make([]string, len(texts))
	for index, text := range texts {
		kinds[index], ids[index] = text.Kind, text.ID
	}
	for _, kind := range []ItemKind{ItemAsk, ItemComment} {
		if err := holdEditedTexts(ctx, tx, kind, kinds, ids); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `
		select public.text_editions_follow(text.kind, text.id)
		from unnest($1::text[], $2::uuid[]) as text (kind, id)`, kinds, ids); err != nil {
		return fmt.Errorf("copy the editions of %d texts, from %s %s: %w", len(texts), texts[0].Kind, texts[0].ID, err)
	}
	rows, err := tx.Query(ctx, `
		select o.kind, o.id, o.why, o.detail from table_copy_open o
		where o.copy = $1 and o.kind = 'comment' and o.id = any($2) and o.why = $3 and o.detail <> 'parts'
			and (select coalesce(sum(octet_length(h.body)), 0) from post_body_history h where h.comment_id = o.id::uuid) <= $4
		order by o.id`, TextEditionsCopy, ids, store.TableCopyToBuild, textEditionsMostHeld)
	if err != nil {
		return fmt.Errorf("read which comments the job has to build: %w", err)
	}
	build, err := pgx.CollectRows(rows, pgx.RowToStructByPos[store.OpenTableCopyItem])
	if err != nil {
		return fmt.Errorf("read which comments the job has to build: %w", err)
	}
	for _, item := range build {
		owed, err := textsOwed(ctx, tx, item.ID)
		if err != nil {
			return err
		}
		if owed {
			continue
		}
		built, err := buildCommentEditions(ctx, tx, item.ID, keepAwake(ctx, tx, buildSilentAtMost))
		if err != nil {
			return err
		}
		if built == nil {
			continue
		}
		if err := writeOpenComment(ctx, tx, item, built, nil, counts); err != nil {
			return err
		}
	}
	return nil
}

func holdEditedTexts(ctx context.Context, tx pgx.Tx, kind ItemKind, kinds, ids []string) error {
	if _, err := store.LockRows(ctx, tx, `
		select from `+string(kind)+`s item where item.id in (
			select text.id from unnest($1::text[], $2::uuid[]) as text (kind, id) where text.kind = $3)
		order by item.id for key share`, kinds, ids, string(kind)); err != nil {
		return fmt.Errorf("hold the %ss whose editions are copied: %w", kind, err)
	}
	return nil
}

func writeOpenComment(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem, built *builtComment, deadline *time.Time, counts map[string]int) error {
	if deadline != nil {
		if err := limitStatements(ctx, tx, *deadline); err != nil {
			return err
		}
	}
	switch {
	case built.gone:
		if _, err := tx.Exec(ctx, `delete from text_editions where comment_id = $1::uuid`, item.ID); err != nil {
			return fmt.Errorf("delete the editions of the gone comment %s: %w", item.ID, err)
		}
	case built.behind:
		return nil
	default:
		if err := built.write(ctx, tx, deadline); err != nil {
			return fmt.Errorf("write the editions of the comment %s: %w", item.ID, err)
		}
	}
	if built.counts[countGaveUp]+built.counts[countInexact] > 0 {
		slog.WarnContext(ctx, "dispatch: the old tables do not say every edition of a comment", "comment", item.ID,
			countGaveUp, built.counts[countGaveUp], countInexact, built.counts[countInexact])
	}
	for name, count := range built.counts {
		counts[name] += count
	}
	return store.CloseTableCopyOpen(ctx, tx, TextEditionsCopy, item)
}

func (c *TextEditions) commentAhead(ctx context.Context, tx pgx.Tx, id string) (*builtComment, error) {
	if ahead := c.ahead; ahead != nil && ahead.id == id {
		if version, err := commentVersion(ctx, tx, id); err != nil || version == ahead.version {
			return ahead, err
		}
		c.ahead = nil
		return nil, nil
	}
	c.ahead = nil
	if owed, err := textsOwed(ctx, tx, id); err != nil || owed {
		return nil, err
	}
	built, err := buildCommentEditions(ctx, tx, id, keepAwake(ctx, tx, buildSilentAtMost))
	if err != nil {
		return nil, err
	}
	c.ahead = built
	return built, nil
}

func textsOwed(ctx context.Context, tx pgx.Tx, id string) (bool, error) {
	var owed bool
	if err := tx.QueryRow(ctx, `select to_regclass('public.comment_block_texts_owed') is not null`).Scan(&owed); err != nil || !owed {
		return false, err
	}
	if err := tx.QueryRow(ctx, `select exists (select from comment_block_texts_owed where comment_id = $1::uuid)`, id).Scan(&owed); err != nil {
		return false, fmt.Errorf("read whether the texts of the parts of the comment %s are to come: %w", id, err)
	}
	return owed, nil
}

// Again copies the editions of one text that stands in table_copy_open. It builds a comment anew, and a
// question too where its mark says to build it. A question that the table refuses stays there as failed,
// and has no editions until a later call builds them all. Again leaves the text as it stands where it
// cannot hold it now, where the text changed or got another owner while it waited, and where no index has
// read the present words of a comment: the next index of it lets a later call build them. A step that finds
// the owner busy calls Again once more with the owner held, so c keeps the comment that it built until
// then. Again fails before it has held the owner for three seconds, since no save may wait longer. It
// copies a text as a whole, so more is always false.
func (c *TextEditions) Again(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem) (more bool, err error) {
	var built *builtComment
	if item.Kind == string(ItemComment) {
		if built, err = c.commentAhead(ctx, tx, item.ID); err != nil || built == nil {
			return false, err
		}
	}
	return false, c.againHeld(ctx, tx, item, built)
}

func (c *TextEditions) againHeld(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem, built *builtComment) error {
	kind := ItemKind(item.Kind)
	held, deadline, err := c.holdText(ctx, tx, kind, item.ID)
	if err != nil || !held {
		return err
	}
	if kind == ItemComment {
		c.ahead = nil
		if version, err := commentVersion(ctx, tx, item.ID); err != nil || version != built.version {
			return err
		}
		return writeOpenComment(ctx, tx, item, built, &deadline, map[string]int{})
	}
	if item.Why == store.TableCopyToBuild {
		if _, err := tx.Exec(ctx, `delete from text_editions where ask_id = $1::uuid`, item.ID); err != nil {
			return fmt.Errorf("delete the editions of the question %s: %w", item.ID, err)
		}
		if err := limitStatements(ctx, tx, deadline); err != nil {
			return err
		}
	}
	var outcome string
	if err := tx.QueryRow(ctx, `select public.text_editions_follow($1, $2::uuid)`, item.Kind, item.ID).Scan(&outcome); err != nil {
		return fmt.Errorf("copy the editions of the question %s again: %w", item.ID, err)
	}
	if outcome == "behind" {
		return store.CloseTableCopyOpen(ctx, tx, TextEditionsCopy, item)
	}
	return nil
}

func (c *TextEditions) holdText(ctx context.Context, tx pgx.Tx, kind ItemKind, id string) (held bool, deadline time.Time, err error) {
	tables, err := kind.tables()
	if err != nil {
		return false, deadline, err
	}
	lock, _, err := LockItemOwner(ctx, tx, kind, id)
	if err != nil {
		return false, deadline, err
	}
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&deadline); err != nil {
		return false, deadline, fmt.Errorf("read since when %s %s is held: %w", kind, id, err)
	}
	deadline = deadline.Add(cmp.Or(c.hold, textEditionsHold))
	if err := limitStatements(ctx, tx, deadline); err != nil {
		return false, deadline, err
	}
	owner, found, err := sourceOwner(ctx, tx, string(kind), id)
	if err != nil || owner != nil && lock.Covers(tx, *owner) != nil {
		return false, deadline, err
	}
	if found && owner == nil {
		if held, err := holdUnownedEditions(ctx, tx, tables, id); err != nil || !held {
			return false, deadline, err
		}
	}
	if err := holdEditedTexts(ctx, tx, kind, []string{string(kind)}, []string{id}); err != nil {
		return false, deadline, err
	}
	return true, deadline, limitStatements(ctx, tx, deadline)
}

func limitStatements(ctx context.Context, tx pgx.Tx, deadline time.Time) error {
	if _, err := tx.Exec(ctx, stopStatementsAt, deadline); err != nil {
		return fmt.Errorf("limit how long the owner of a text is held: %w", err)
	}
	return nil
}

// Equal compares one text again that table_copy_open names as different, and holds until tx ends the
// lock that a save of the text takes. So no save can lose the only trace of an edition that it could not
// copy, where the caller deletes the mark in tx. Equal says no where it cannot hold the text now, and
// where the text changed or got another owner while it waited. It fails before it has held the owner for
// three seconds, as Again does.
func (c *TextEditions) Equal(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem) (bool, error) {
	kind := ItemKind(item.Kind)
	if held, _, err := c.holdText(ctx, tx, kind, item.ID); err != nil || !held {
		return false, err
	}
	compared := store.TableCopyCompared{Counts: map[string]int64{}}
	skipped, err := compareTexts(ctx, tx, kind, []string{item.ID}, &compared)
	return err == nil && len(skipped)+len(compared.Differs) == 0, err
}

// Compare compares the next batch of texts on both sides.
func (c *TextEditions) Compare(ctx context.Context, tx pgx.Tx, place json.RawMessage) (store.TableCopyCompared, error) {
	return compareTextEditions(ctx, tx, place)
}
