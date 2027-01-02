package refs

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// TextLinksCopy is the name of the copy of the four tables of links into text_links.
	TextLinksCopy = "text_links"

	unownedTextLockWait = "200ms"

	textLinksMostTexts   = 500
	textLinksBatchTarget = 200 * time.Millisecond
	textLinksBatchAtMost = 500 * time.Millisecond
)

// TextLinks copies the links that stood in refs, block_refs, comment_block_refs and ask_block_refs
// before the triggers of text_links, and compares both places. A message is the comment with its id.
// So it copies no row of refs that an older build wrote for a message, and counts none as unknown.
type TextLinks struct {
	log                    *slog.Logger
	hold                   time.Duration
	compareSize, countSize int
}

// NewTextLinks is the copy of the links for a process that logs to log.
func NewTextLinks(log *slog.Logger) *TextLinks { return &TextLinks{log: log, hold: textCopyAtMost} }

type textLinkSource struct {
	kind, items, links, item, blocks, blockStands string
}

var textLinkSources = func() []textLinkSource {
	sources := []textLinkSource{{
		kind: graphstore.KindArtifact, items: "artifacts", links: "block_refs", item: "artifact_id", blocks: "document_blocks", blockStands: "true",
	}}
	for _, kind := range []ItemKind{ItemAsk, ItemComment} {
		tables, err := kind.tables()
		if err != nil {
			panic(err)
		}
		sources = append(sources, textLinkSource{
			kind: string(kind), items: tables.items, links: tables.refs, item: tables.item, blocks: tables.blocks, blockStands: itemBlockCurrent,
		})
	}
	return sources
}()

func textLinkSourceOf(kind string) (textLinkSource, error) {
	index := slices.IndexFunc(textLinkSources, func(source textLinkSource) bool { return source.kind == kind })
	if index < 0 {
		return textLinkSource{}, fmt.Errorf("text_links holds no text of the kind %q", kind)
	}
	return textLinkSources[index], nil
}

type linkedText struct{ Kind, ID string }

type textLinksFillPlace struct {
	Walk  string                    `json:"walk,omitempty"`
	Owner string                    `json:"owner,omitempty"`
	Kind  string                    `json:"kind,omitempty"`
	ID    string                    `json:"id,omitempty"`
	Size  int                       `json:"size,omitempty"`
	Left  []store.OpenTableCopyItem `json:"left,omitempty"`
}

// Fill copies the next batch of texts after place. It walks the issues, then the documents of no
// issue, each under the lock that a save of their texts takes, and last every text of the old tables.
// There it copies the texts that no lock orders, and leaves to Again each one that the walk over the
// owners missed, because it moved from an owner still to come to one already done.
//
// A text that no lock orders is copied while tx holds its comment or question for update and
// each of its links for share. An index of its blocks that comes later waits for the first, through a
// foreign key, and a delete of its links for the second, and then their triggers see the copy. Where
// another transaction has one of these rows, Fill waits for none and leaves the text to Again. A step
// keeps the texts that it leaves in its place, and each step behind it marks one of them and does
// nothing else, as store.MarkTableCopyOpen asks.
//
// Every writer of the server holds one of these rows by then. One that held none could have written rows of
// text_links that the copy has to wait for. Fill and Again wait for a moment only, because an edit of the text
// waits for them meanwhile. Then they leave the text to a later try.
//
// A save waits for the whole step that holds its text. So a step stops a statement that runs for longer
// than textCopyAtMost, or than textLinksBatchAtMost for a batch of several texts: its size comes from the texts
// before, and those can have been cheap. Fill then takes a single text, and leaves one that is still too slow to Again.
// It copies no large text at all (text_links_large): Again does, a part in each step. The statements for a
// document have that time together, and so do those that hold texts without an owner, because the limit of a
// whole step counts only the lock of an owner (store.BackgroundStep).
//
// A document whose links name a block that it has no more goes into refs_forms_owed, because only
// another index of it drops those links. One that is too slow for that is copied by Again and not queued.
func (c *TextLinks) Fill(ctx context.Context, tx pgx.Tx, place json.RawMessage) (next json.RawMessage, texts int, done bool, err error) {
	at := textLinksFillPlace{}
	if len(place) > 0 {
		if err := json.Unmarshal(place, &at); err != nil {
			return nil, 0, false, fmt.Errorf("read the place of the fill of text_links: %w", err)
		}
	}
	if at.Walk == "" {
		at.Walk = walkIssues
	}
	switch {
	case len(at.Left) > 0:
		if at.Left[0].Detail == leftSlow {
			store.LogSlowTableCopyItem(c.log, TextLinksCopy, at.Left[0])
		}
		err = store.MarkTableCopyOpen(ctx, tx, TextLinksCopy, at.Left[:1])
		at.Left = at.Left[1:]
	case at.Walk == walkTexts:
		at, texts, done, err = c.fillTexts(ctx, tx, at)
	default:
		at, texts, err = c.fillOwner(ctx, tx, at)
	}
	if err != nil {
		return nil, 0, false, err
	}
	next, err = json.Marshal(at)
	return next, texts, done, err
}

const textsOfIssue = `
	select kind, id::text from (
		(select 'artifact' as kind, a.id from artifacts a where a.issue_key = $1 and ('artifact', a.id) > ($2, $3::uuid) order by a.id limit $4)
		union all
		(select 'ask', k.id from asks k where k.issue_key = $1 and ('ask', k.id) > ($2, $3::uuid) order by k.id limit $4)
		union all
		(select 'comment', c.id from comments c where c.issue_key = $1 and ('comment', c.id) > ($2, $3::uuid) order by c.id limit $4)
	) text order by kind, id limit $4`

const textsOfDocument = `
	select kind, id::text from (
		(select 'artifact' as kind, a.id from artifacts a where a.id = $1::uuid and a.issue_key is null and ('artifact', a.id) > ($2, $3::uuid))
		union all
		(select 'ask', k.id from asks k where k.artifact_id = $1::uuid and ('ask', k.id) > ($2, $3::uuid) order by k.id limit $4)
		union all
		(select 'comment', c.id from comments c where c.artifact_id = $1::uuid and ('comment', c.id) > ($2, $3::uuid) order by c.id limit $4)
	) text order by kind, id limit $4`

func (c *TextLinks) fillOwner(ctx context.Context, tx pgx.Tx, at textLinksFillPlace) (textLinksFillPlace, int, error) {
	if at.Owner == "" {
		owner, err := nextTextOwner(ctx, tx, at.Walk, "")
		if err != nil {
			return at, 0, err
		}
		if owner == "" {
			return textLinksFillPlace{Walk: afterWalk(at.Walk)}, 0, nil
		}
		at.Owner = owner
	}
	owner, textsOf := store.IssueOwner(at.Owner), textsOfIssue
	if at.Walk == walkDocuments {
		owner, textsOf = store.ArtifactOwner(at.Owner), textsOfDocument
	}
	if _, err := store.HoldOwner(ctx, tx, owner); err != nil {
		return at, 0, fmt.Errorf("hold %s for the fill of text_links: %w", owner.LockKey(), err)
	}
	started := clock.Real().Now()
	at.Size = max(at.Size, 1)
	after := linkedText{Kind: at.Kind, ID: at.ID}
	rows, err := tx.Query(ctx, textsOf, at.Owner, after.Kind, uuidAfter(after.ID), at.Size+1)
	if err != nil {
		return at, 0, fmt.Errorf("read the texts of %s: %w", owner.LockKey(), err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[linkedText])
	if err != nil {
		return at, 0, fmt.Errorf("read the texts of %s: %w", owner.LockKey(), err)
	}
	batch := found[:min(len(found), at.Size)]
	document := len(batch) > 0 && batch[0].Kind == graphstore.KindArtifact
	if document {
		batch = batch[:1]
	}
	stopped, err := copyInTime(ctx, tx, c.holdAtMost(len(batch)), func(tx pgx.Tx) error {
		if document {
			return c.followDocument(ctx, tx, batch[0])
		}
		if _, err := followTextLinks(ctx, tx, batch, false); err != nil {
			return err
		}
		return limitEachStatement(ctx, tx, c.hold)
	})
	if err != nil {
		return at, 0, err
	}
	copied := len(batch)
	if stopped != "" {
		if len(batch) > 1 {
			at.Size = 1
			return at, 0, nil
		}
		at.Left, copied = []store.OpenTableCopyItem{leftToAgain(batch[0], stopped)}, 0
	}
	if !document {
		at.Size = store.NextTimedBatch(at.Size, textLinksMostTexts, clock.Real().Now().Sub(started), textLinksBatchTarget, false)
	}
	if len(batch) < len(found) {
		last := batch[len(batch)-1]
		at.Kind, at.ID = last.Kind, last.ID
		return at, copied, nil
	}
	nextOwner, err := nextTextOwner(ctx, tx, at.Walk, at.Owner)
	if err != nil {
		return at, 0, err
	}
	if nextOwner == "" {
		return textLinksFillPlace{Walk: afterWalk(at.Walk), Left: at.Left}, copied, nil
	}
	return textLinksFillPlace{Walk: at.Walk, Owner: nextOwner, Size: at.Size, Left: at.Left}, copied, nil
}

func (c *TextLinks) holdAtMost(texts int) time.Duration {
	if texts > 1 {
		return min(c.hold, textLinksBatchAtMost)
	}
	return c.hold
}

func leftToAgain(text linkedText, detail string) store.OpenTableCopyItem {
	return store.OpenTableCopyItem{Kind: text.Kind, ID: text.ID, Why: store.TableCopyToBuild, Detail: detail}
}

func (c *TextLinks) followDocument(ctx context.Context, tx pgx.Tx, document linkedText) error {
	deadline, err := limitHold(ctx, tx, c.hold)
	if err != nil {
		return err
	}
	if err := oweGoneBlocks(ctx, tx, document.ID); err != nil {
		return err
	}
	if err := limitStatements(ctx, tx, deadline); err != nil {
		return err
	}
	if _, err := followTextLinks(ctx, tx, []linkedText{document}, false); err != nil {
		return err
	}
	return limitEachStatement(ctx, tx, c.hold)
}

func oweGoneBlocks(ctx context.Context, tx pgx.Tx, artifactID string) error {
	if _, err := tx.Exec(ctx, `
		insert into refs_forms_owed (kind, id)
		select 'artifact', $1::uuid
		where not `+DocumentRetired(`$1::uuid`)+` and exists (
			select from block_refs r where r.artifact_id = $1::uuid and not exists (
				select from document_blocks d where d.artifact_id = r.artifact_id and d.block_id = r.block_id))
		on conflict (kind, id) do nothing`, artifactID); err != nil {
		return fmt.Errorf("queue the document %s, whose links name a gone block: %w", artifactID, err)
	}
	return nil
}

func followTextLinks(ctx context.Context, tx pgx.Tx, texts []linkedText, anySize bool) (more bool, err error) {
	if len(texts) == 0 {
		return false, nil
	}
	kinds, ids := make([]string, len(texts)), make([]string, len(texts))
	for index, text := range texts {
		kinds[index], ids[index] = text.Kind, text.ID
	}
	if err := tx.QueryRow(ctx, `
		select bool_or(public.text_links_follow(text.kind, text.id, $3)) from unnest($1::text[], $2::uuid[]) as text (kind, id)`, kinds, ids, anySize).Scan(&more); err != nil {
		return false, fmt.Errorf("copy the links of %d texts, from %s %s: %w", len(texts), texts[0].Kind, texts[0].ID, err)
	}
	return more, nil
}

func (c *TextLinks) fillTexts(ctx context.Context, tx pgx.Tx, at textLinksFillPlace) (textLinksFillPlace, int, bool, error) {
	if at.Kind == "" {
		at.Kind = textLinkSources[0].kind
	}
	source, err := textLinkSourceOf(at.Kind)
	if err != nil {
		return at, 0, false, err
	}
	started := clock.Real().Now()
	size := max(at.Size, 1)
	walked, err := source.textsAfter(ctx, tx, at.ID, size, false)
	if err != nil {
		return at, 0, false, err
	}
	var unowned []string
	for _, id := range walked {
		owner, _, err := sourceOwner(ctx, tx, source.kind, id)
		if err != nil {
			return at, 0, false, err
		}
		if owner == nil {
			unowned = append(unowned, id)
			continue
		}
		var seen bool
		if err := tx.QueryRow(ctx, `
			select exists (select from text_links where from_kind = $1 and from_id = $2::uuid)
				or exists (select from table_copy_open where copy = $3 and kind = $1 and id = $2::uuid::text)`, source.kind, id, TextLinksCopy).Scan(&seen); err != nil {
			return at, 0, false, fmt.Errorf("read whether the walk over the owners saw %s %s: %w", source.kind, id, err)
		}
		if !seen {
			at.Left = append(at.Left, leftToAgain(linkedText{Kind: source.kind, ID: id}, "moved"))
		}
	}
	var left map[string]string
	atMost := c.holdAtMost(len(unowned))
	stopped, err := copyInTime(ctx, tx, atMost, func(tx pgx.Tx) (err error) {
		if left, err = source.followUnowned(ctx, tx, unowned, atMost); err != nil {
			return err
		}
		return limitEachStatement(ctx, tx, c.hold)
	})
	if err != nil {
		return at, 0, false, err
	}
	if stopped != "" && size > 1 {
		at.Left, at.Size = nil, 1
		return at, 0, false, nil
	}
	copied := 0
	for _, id := range unowned {
		if detail := cmp.Or(stopped, left[id]); detail != "" {
			at.Left = append(at.Left, leftToAgain(linkedText{Kind: source.kind, ID: id}, detail))
		} else {
			copied++
		}
	}
	at.Size = store.NextTimedBatch(size, textLinksMostTexts, clock.Real().Now().Sub(started), textLinksBatchTarget, false)
	if len(walked) == size || len(at.Left) > 0 {
		at.ID = walked[len(walked)-1]
		return at, copied, false, nil
	}
	at.Kind, at.ID, at.Size = kindAfter(source.kind), "", 0
	return at, copied, at.Kind == "", nil
}

func kindAfter(kind string) string {
	index := slices.IndexFunc(textLinkSources, func(source textLinkSource) bool { return source.kind == kind })
	if index+1 == len(textLinkSources) {
		return ""
	}
	return textLinkSources[index+1].kind
}

const isTextID = ` ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'`

func (s textLinkSource) textsAfter(ctx context.Context, tx pgx.Tx, after string, limit int, copied bool) ([]string, error) {
	nexts := `(select r.from_id from refs r where r.from_kind = $1 and r.from_id > walk.id::text and r.from_id` + isTextID + `
				order by r.from_id limit 1)::uuid,
			(select l.` + s.item + ` from ` + s.links + ` l where l.` + s.item + ` > walk.id order by l.` + s.item + ` limit 1)`
	if copied {
		nexts += `,
			(select t.from_id from text_links t where t.from_kind = $1 and t.from_id > walk.id order by t.from_id limit 1)`
	}
	rows, err := tx.Query(ctx, `
		with recursive walk as (
			select $2::uuid as id, 0 as step
			union all
			select next.id, walk.step + 1 from walk cross join lateral (select least(`+nexts+`) as id) next
			where next.id is not null and walk.step < $3
		)
		select id::text from walk where step > 0 order by id`, s.kind, uuidAfter(after), limit)
	if err != nil {
		return nil, fmt.Errorf("walk the %ss that have links: %w", s.kind, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("walk the %ss that have links: %w", s.kind, err)
	}
	return ids, nil
}

func (s textLinkSource) followUnowned(ctx context.Context, tx pgx.Tx, ids []string, atMost time.Duration) (left map[string]string, err error) {
	left = make(map[string]string, len(ids))
	held, deadline, err := s.holdUnowned(ctx, tx, ids, atMost)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select text.id::text from unnest($2::uuid[]) as text (id) where public.text_links_large($1, text.id)`, s.kind, ids)
	if err != nil {
		return nil, fmt.Errorf("find the large ones of %d %ss: %w", len(ids), s.kind, err)
	}
	large, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("find the large ones of %d %ss: %w", len(ids), s.kind, err)
	}
	for _, id := range large {
		left[id] = leftLarge
	}
	texts := make([]linkedText, 0, len(held))
	for _, id := range ids {
		if _, ours := held[id]; !ours {
			left[id] = leftLocked
		}
		if left[id] == "" {
			texts = append(texts, linkedText{Kind: s.kind, ID: id})
		}
	}
	if err := limitStatements(ctx, tx, deadline); err != nil {
		return nil, err
	}
	_, err = followTextLinks(ctx, tx, texts, false)
	return left, err
}

func (s textLinkSource) holdUnowned(ctx context.Context, tx pgx.Tx, ids []string, atMost time.Duration) (held map[string]struct{}, deadline time.Time, err error) {
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, unownedTextLockWait); err != nil {
		return nil, deadline, fmt.Errorf("limit how long a step holds %d %ss while it waits: %w", len(ids), s.kind, err)
	}
	if deadline, err = limitHold(ctx, tx, atMost); err != nil {
		return nil, deadline, err
	}
	rows, err := tx.Query(ctx, `select item.id::text from `+s.items+` item where item.id = any($1::uuid[]) for update skip locked`, ids)
	if err != nil {
		return nil, deadline, fmt.Errorf("hold %d %ss that have no owner: %w", len(ids), s.kind, err)
	}
	items, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, deadline, fmt.Errorf("hold %d %ss that have no owner: %w", len(ids), s.kind, err)
	}
	if err := limitStatements(ctx, tx, deadline); err != nil {
		return nil, deadline, err
	}
	rows, err = tx.Query(ctx, `
		with seen as (
			select id, count(*) as links from (
				select r.from_id::uuid as id from refs r where r.from_kind = $1 and r.from_id = any($2::text[])
				union all
				select l.`+s.item+` from `+s.links+` l where l.`+s.item+` = any($2::uuid[])
			) old group by id
		),
		held_mentions as (
			select r.from_id::uuid as id from refs r where r.from_kind = $1 and r.from_id = any($2::text[]) for share of r skip locked
		),
		held_links as (
			select l.`+s.item+` as id from `+s.links+` l where l.`+s.item+` = any($2::uuid[]) for share of l skip locked
		),
		held as (
			select id, count(*) as links from (select id from held_mentions union all select id from held_links) old group by id
		)
		select text.id from unnest($2::text[]) as text (id)
		left join seen on seen.id = text.id::uuid
		left join held on held.id = text.id::uuid
		where seen.links is not distinct from held.links
			and (text.id = any($3::text[]) or not exists (select from `+s.items+` item where item.id = text.id::uuid))`, s.kind, ids, items)
	if err != nil {
		return nil, deadline, fmt.Errorf("hold the links of %d %ss that have no owner: %w", len(ids), s.kind, err)
	}
	whole, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, deadline, fmt.Errorf("hold the links of %d %ss that have no owner: %w", len(ids), s.kind, err)
	}
	held = make(map[string]struct{}, len(whole))
	for _, id := range whole {
		held[id] = struct{}{}
	}
	return held, deadline, limitStatements(ctx, tx, deadline)
}

// Again copies the links of one text that stands in table_copy_open, of any size. Where it cannot hold
// the text now, or the text got another owner while it waited, it leaves the text as it stands.
func (c *TextLinks) Again(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem) (more bool, err error) {
	if _, held, err := c.holdText(ctx, tx, item); err != nil || !held {
		return false, err
	}
	return followTextLinks(ctx, tx, []linkedText{{Kind: item.Kind, ID: item.ID}}, true)
}

func (c *TextLinks) holdText(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem) (textLinkSource, bool, error) {
	source, err := textLinkSourceOf(item.Kind)
	if err != nil {
		return source, false, err
	}
	if err := limitEachStatement(ctx, tx, c.hold); err != nil {
		return source, false, err
	}
	owner, _, err := sourceOwner(ctx, tx, item.Kind, item.ID)
	if err != nil {
		return source, false, err
	}
	if owner == nil {
		held, _, err := source.holdUnowned(ctx, tx, []string{item.ID}, c.hold)
		return source, len(held) > 0, err
	}
	if _, err := store.HoldOwner(ctx, tx, *owner); err != nil {
		return source, false, fmt.Errorf("hold %s for the links of %s %s: %w", owner.LockKey(), item.Kind, item.ID, err)
	}
	now, _, err := sourceOwner(ctx, tx, item.Kind, item.ID)
	return source, now != nil && *now == *owner, err
}
