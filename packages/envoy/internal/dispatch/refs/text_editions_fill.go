package refs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// TextEditionsCopy is the name of the copy of the editions of comments and questions into text_editions.
	TextEditionsCopy = "text_editions"

	textEditionsMostTexts = 500
	textEditionsFillTime  = 500 * time.Millisecond
	textEditionsHold      = 2500 * time.Millisecond
	textEditionsSlice     = 20_000

	textEditionsMostRemembered = 10_000

	everyIDUpTo = "ffffffff-ffff-ffff-ffff-ffffffffffff"
)

// TextEditions copies the editions of comments and questions that stood in comment_blocks,
// comment_block_texts, post_body_history, ask_blocks and ask_block_texts before the triggers of
// text_editions, and compares both places. Everything that it does while a save may wait for it is small or
// has a limit of time. All wordings of a long comment with many editions take hundreds of megabytes, and to
// build such a comment takes many seconds. So Fill, which holds the owner of its texts, builds no comment
// and leaves each one with more than one edition to Again. Again builds it before it asks for the lock of
// its owner, and Equal compares a text before it asks for that lock. Both read one wording after another.
// The server ends a session that is silent within a transaction for store.IdleTransactionTimeout, so a build
// sends a statement now and then. A TextEditions is for one caller at a time.
type TextEditions struct {
	ahead       *builtComment
	compared    *comparedAhead
	compareSize int

	log            *slog.Logger
	fillTime, hold time.Duration
	slice          int
}

type editedText struct{ Kind, ID string }

type textEditionsFillPlace struct {
	Walk  string                   `json:"walk"`
	Owner string                   `json:"owner,omitempty"`
	Kind  string                   `json:"kind,omitempty"`
	ID    string                   `json:"id,omitempty"`
	Left  *store.OpenTableCopyItem `json:"left,omitempty"`
}

// Fill copies the next batch of texts after place. It walks the issues, then the documents of no issue,
// each under the lock that a save of their texts takes. It copies one text after another and ends its
// step once that has taken textEditionsFillTime. It stops a text that takes longer than textCopyAtMost, and
// leaves it to Again, so that no text can stop the whole fill. Last it walks the texts that have no row yet.
// There it copies those that have no owner, and leaves to Again each one that moved meanwhile from an
// owner still to come to one already done. Few texts are left by then, so it looks for them in slices of
// the index. No lock of an owner orders the writes of a text that has none. So it locks the text itself,
// for which each new row of a part, a wording or an index has to wait, and the row of its index. A step
// ends at a text that it leaves to Again, and the next one marks that text and nothing else, as
// store.MarkTableCopyOpen asks.
func (c *TextEditions) Fill(ctx context.Context, tx pgx.Tx, place json.RawMessage) (next json.RawMessage, texts int, done bool, err error) {
	at := textEditionsFillPlace{Walk: walkIssues}
	if len(place) > 0 {
		if err := json.Unmarshal(place, &at); err != nil {
			return nil, 0, false, fmt.Errorf("read the place of the fill of text_editions: %w", err)
		}
	}
	switch left := at.Left; {
	case left != nil:
		if left.Detail == leftSlow {
			store.LogSlowTableCopyItem(cmp.Or(c.log, slog.Default()), TextEditionsCopy, *left)
		}
		at.Left = nil
		err = store.MarkTableCopyOpen(ctx, tx, TextEditionsCopy, []store.OpenTableCopyItem{*left})
	case at.Walk == walkTexts:
		texts, done, err = c.fillUnowned(ctx, tx, &at)
	default:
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
	rows, err := tx.Query(ctx, `
		select kind, id::text from (
			(select 'ask' as kind, a.id from asks a where a.`+of+` and ('ask', a.id) > ($2, $3::uuid) order by a.id limit $4)
			union all
			(select 'comment', c.id from comments c where c.`+of+` and ('comment', c.id) > ($2, $3::uuid) order by c.id limit $4)
		) text order by kind, id limit $4`, at.Owner, at.Kind, uuidAfter(at.ID), textEditionsMostTexts)
	if err != nil {
		return 0, fmt.Errorf("read the texts of %s: %w", owner.LockKey(), err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[editedText])
	if err != nil {
		return 0, fmt.Errorf("read the texts of %s: %w", owner.LockKey(), err)
	}
	if err := holdEditedTexts(ctx, tx, found...); err != nil {
		return 0, err
	}
	for index, text := range found {
		stopped, err := c.followInTime(ctx, tx, text)
		if err != nil {
			return 0, err
		}
		at.Kind, at.ID = text.Kind, text.ID
		if stopped != "" {
			at.leave(text, stopped)
			return index, nil
		}
		if c.filledLongEnough(started) {
			return index + 1, nil
		}
	}
	if len(found) == textEditionsMostTexts {
		return len(found), nil
	}
	at.Kind, at.ID = "", ""
	if at.Owner, err = nextTextOwner(ctx, tx, at.Walk, at.Owner); err != nil {
		return 0, err
	}
	if at.Owner == "" {
		at.Walk = afterWalk(at.Walk)
	}
	return len(found), nil
}

func (at *textEditionsFillPlace) leave(text editedText, detail string) {
	at.Left = &store.OpenTableCopyItem{Kind: text.Kind, ID: text.ID, Why: store.TableCopyToBuild, Detail: detail}
}

func (c *TextEditions) followInTime(ctx context.Context, tx pgx.Tx, text editedText) (stopped string, err error) {
	return copyInTime(ctx, tx, cmp.Or(c.hold, textCopyAtMost), func(tx pgx.Tx) error { return followText(ctx, tx, text) })
}

func (c *TextEditions) filledLongEnough(started time.Time) bool {
	return clock.Real().Now().Sub(started) >= cmp.Or(c.fillTime, textEditionsFillTime)
}

func (c *TextEditions) fillUnowned(ctx context.Context, tx pgx.Tx, at *textEditionsFillPlace) (int, bool, error) {
	if at.Kind == "" {
		at.Kind = string(ItemAsk)
	}
	tables, err := ItemKind(at.Kind).tables()
	if err != nil {
		return 0, false, err
	}
	from, end := uuidAfter(at.ID), everyIDUpTo
	if err := tx.QueryRow(ctx, `select s.`+tables.item+`::text from `+tables.state+` s where s.`+tables.item+` > $1::uuid order by s.`+tables.item+` offset $2 limit 1`,
		from, cmp.Or(c.slice, textEditionsSlice)-1).Scan(&end); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, fmt.Errorf("read the next slice of the %ss: %w", at.Kind, err)
	}
	rows, err := tx.Query(ctx, `
		select s.`+tables.item+`::text from `+tables.state+` s
		where s.`+tables.item+` > $1::uuid and s.`+tables.item+` <= $5::uuid and s.revision > 0
			and not exists (select from text_editions e where e.`+tables.item+` = s.`+tables.item+` and e.words_in = 'item')
			and not exists (select from table_copy_open o where o.copy = $2 and o.kind = $3 and o.id = s.`+tables.item+`::text)
		order by s.`+tables.item+` limit $4`, from, TextEditionsCopy, at.Kind, textEditionsMostTexts, end)
	if err != nil {
		return 0, false, fmt.Errorf("read the %ss without editions: %w", at.Kind, err)
	}
	missing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, false, fmt.Errorf("read the %ss without editions: %w", at.Kind, err)
	}
	if len(missing) == textEditionsMostTexts {
		end = missing[len(missing)-1]
	}
	started := clock.Real().Now()
	for index, id := range missing {
		text := editedText{Kind: at.Kind, ID: id}
		left, err := c.copyUnowned(ctx, tx, tables, text)
		if err != nil {
			return 0, false, err
		}
		at.ID = id
		if left != "" {
			at.leave(text, left)
			return index, false, nil
		}
		if c.filledLongEnough(started) {
			return index + 1, false, nil
		}
	}
	texts := len(missing)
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

func (c *TextEditions) copyUnowned(ctx context.Context, tx pgx.Tx, tables itemTables, text editedText) (left string, err error) {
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
		return leftLocked, nil
	}
	if err := holdEditedTexts(ctx, tx, text); err != nil {
		return "", err
	}
	return c.followInTime(ctx, tx, text)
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

func followText(ctx context.Context, tx pgx.Tx, text editedText) error {
	if _, err := tx.Exec(ctx, `select public.text_editions_follow($1, $2::uuid)`, text.Kind, text.ID); err != nil {
		return fmt.Errorf("copy the editions of the %s %s: %w", text.Kind, text.ID, err)
	}
	return nil
}

func holdEditedTexts(ctx context.Context, tx pgx.Tx, texts ...editedText) error {
	kinds, ids := make([]string, len(texts)), make([]string, len(texts))
	for index, text := range texts {
		kinds[index], ids[index] = text.Kind, text.ID
	}
	for _, kind := range []ItemKind{ItemAsk, ItemComment} {
		if !slices.Contains(kinds, string(kind)) {
			continue
		}
		if _, err := store.LockRows(ctx, tx, `
			select from `+string(kind)+`s item where item.id in (
				select text.id from unnest($1::text[], $2::uuid[]) as text (kind, id) where text.kind = $3)
			order by item.id for key share`, kinds, ids, string(kind)); err != nil {
			return fmt.Errorf("hold the %ss whose editions are copied: %w", kind, err)
		}
	}
	return nil
}

func writeOpenComment(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem, built *builtComment, deadline time.Time) error {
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
	if built.gaveUp > 0 || built.inexact {
		slog.WarnContext(ctx, "dispatch: the old tables do not say every edition of a comment", "comment", item.ID,
			"gave_up", built.gaveUp, "inexact", built.inexact)
	}
	if built.unread {
		return nil
	}
	return store.CloseTableCopyOpen(ctx, tx, TextEditionsCopy, item)
}

func (c *TextEditions) commentAhead(ctx context.Context, tx pgx.Tx, id string) (*builtComment, error) {
	if ahead := c.ahead; ahead != nil && ahead.id == id {
		return ahead, nil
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
//
// Between the save and the copy, a comment list showed the text with the parts of its older words. So a copy
// raises the mark of each list that shows them.
func (c *TextEditions) Again(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem) (more bool, err error) {
	if copied, err := c.again(ctx, tx, item); err != nil || !copied {
		return false, err
	}
	return false, store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		queueReplyListsRaise(b, raisedItem{kind: ItemKind(item.Kind), id: item.ID, late: true})
		return nil
	})
}

func (c *TextEditions) again(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem) (copied bool, err error) {
	var built *builtComment
	if item.Kind == string(ItemComment) {
		if built, err = c.commentAhead(ctx, tx, item.ID); err != nil || built == nil {
			return false, err
		}
	}
	return c.againHeld(ctx, tx, item, built)
}

func (c *TextEditions) againHeld(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem, built *builtComment) (copied bool, err error) {
	kind := ItemKind(item.Kind)
	held, deadline, err := c.holdText(ctx, tx, kind, item.ID)
	if err != nil || !held {
		return false, err
	}
	if kind == ItemComment {
		c.ahead = nil
		if version, err := textVersion(ctx, tx, ItemComment, item.ID); err != nil || version != built.version {
			return false, err
		}
		if err := limitStatements(ctx, tx, deadline); err != nil {
			return false, err
		}
		return !built.gone && !built.behind, writeOpenComment(ctx, tx, item, built, deadline)
	}
	if item.Why == store.TableCopyToBuild {
		if _, err := tx.Exec(ctx, `delete from text_editions where ask_id = $1::uuid`, item.ID); err != nil {
			return false, fmt.Errorf("delete the editions of the question %s: %w", item.ID, err)
		}
		if err := limitStatements(ctx, tx, deadline); err != nil {
			return false, err
		}
	}
	var outcome string
	if err := tx.QueryRow(ctx, `select public.text_editions_follow($1, $2::uuid, true)`, item.Kind, item.ID).Scan(&outcome); err != nil {
		return false, fmt.Errorf("copy the editions of the question %s again: %w", item.ID, err)
	}
	if outcome == "behind" {
		return false, store.CloseTableCopyOpen(ctx, tx, TextEditionsCopy, item)
	}
	return true, nil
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
	if deadline, err = limitHold(ctx, tx, cmp.Or(c.hold, textEditionsHold)); err != nil {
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
	if err := holdEditedTexts(ctx, tx, editedText{Kind: string(kind), ID: id}); err != nil {
		return false, deadline, err
	}
	return true, deadline, limitStatements(ctx, tx, deadline)
}

type comparedAhead struct {
	text    editedText
	version string
	equal   bool
}

// Equal compares one text again that table_copy_open names as different. To compare a large text takes
// seconds, so Equal does it before it asks for the lock that a save of the text takes. It then holds that
// lock until tx ends, and says yes only if the text is still the one that it compared. So no save can lose
// the only trace of an edition that it could not copy, where the caller deletes the mark in tx. Equal says
// no where it cannot hold the text now, and where the text changed or got another owner while it waited.
// As with Again, c keeps what it compared for the call with the owner held.
func (c *TextEditions) Equal(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem) (bool, error) {
	kind := ItemKind(item.Kind)
	ahead, err := c.comparedAhead(ctx, tx, editedText{Kind: item.Kind, ID: item.ID})
	if err != nil || !ahead.equal {
		return false, err
	}
	if held, _, err := c.holdText(ctx, tx, kind, item.ID); err != nil || !held {
		return false, err
	}
	c.compared = nil
	version, err := textVersion(ctx, tx, kind, item.ID)
	return err == nil && version == ahead.version, err
}

func (c *TextEditions) comparedAhead(ctx context.Context, tx pgx.Tx, text editedText) (*comparedAhead, error) {
	if ahead := c.compared; ahead != nil && ahead.text == text {
		return ahead, nil
	}
	c.compared = nil
	ahead := &comparedAhead{text: text}
	var err error
	if ahead.version, err = textVersion(ctx, tx, ItemKind(text.Kind), text.ID); err != nil {
		return nil, err
	}
	compared := store.TableCopyCompared{Counts: map[string]int64{}}
	skipped, err := compareTexts(ctx, tx, ItemKind(text.Kind), []string{text.ID}, &compared)
	if err != nil {
		return nil, err
	}
	if ahead.equal = len(skipped)+len(compared.Differs) == 0; ahead.equal {
		c.compared = ahead
	}
	return ahead, nil
}

// Compare compares the next batch of texts on both sides. A batch that ran into the time limit of a
// statement comes again with half the texts.
func (c *TextEditions) Compare(ctx context.Context, tx pgx.Tx, place json.RawMessage) (store.TableCopyCompared, error) {
	by := textEditionsComparison{texts: cmp.Or(c.compareSize, textEditionsMostTexts), remembered: textEditionsMostRemembered}
	compared, err := by.next(ctx, tx, place)
	if store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) && ctx.Err() == nil {
		c.compareSize = max(by.texts/2, 1)
	}
	return compared, err
}
