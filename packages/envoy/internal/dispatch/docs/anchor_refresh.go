package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type anchoredMark struct {
	id       string
	markType string
	anchor   model.Anchor
	pending  *PendingAnchor
}

func (m anchoredMark) markRef() pmdoc.MarkRef {
	return pmdoc.MarkRef{Type: m.markType, ID: m.anchor.MarkID}
}

func openAnchoredMarksQuery(target anchorTarget) string {
	return fmt.Sprintf(`
			select id::text, anchor, %s
			from %s
			where %s and %s
			order by created_at, id
		`, commentMarkType(target.table), target.table, target.anchoredOn(), target.open)
}

func (s *Service) openAnchoredMarks(ctx context.Context, tx pgx.Tx, artifactID string) ([]anchoredMark, error) {
	pending := pendingAnchorsOf(ctx, artifactID)
	tables := make([][]anchoredMark, len(anchorTargets))
	b := &pgx.Batch{}
	for index, target := range anchorTargets {
		b.Queue(openAnchoredMarksQuery(target), artifactID).Query(func(rows pgx.Rows) error {
			for rows.Next() {
				var mark anchoredMark
				var encoded []byte
				if err := rows.Scan(&mark.id, &encoded, &mark.markType); err != nil {
					return fmt.Errorf("scan %s anchor: %w", target.table, err)
				}
				if err := model.DecodeAnchor(encoded, &mark.anchor); err != nil {
					return fmt.Errorf("decode %s anchor: %w", target.table, err)
				}
				tables[index] = append(tables[index], mark)
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("list %s anchors: %w", target.table, err)
			}
			return nil
		})
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return nil, err
	}
	var marks []anchoredMark
	for index, target := range anchorTargets {
		listed := make(map[string]struct{}, len(tables[index]))
		for _, mark := range tables[index] {
			listed[mark.id] = struct{}{}
			if row := pendingAnchor(pending, mark.id); row != nil {
				if !row.Open {
					continue
				}
				mark = anchoredMark{id: row.ID, markType: string(row.Kind), anchor: row.Anchor, pending: row}
			}
			marks = append(marks, mark)
		}
		for _, row := range pending {
			if _, stored := listed[row.ID]; stored || !row.Open || anchorTable(string(row.Kind)) != target.table {
				continue
			}
			marks = append(marks, anchoredMark{id: row.ID, markType: string(row.Kind), anchor: row.Anchor, pending: row})
		}
	}
	return marks, nil
}

func pendingAnchor(pending []*PendingAnchor, id string) *PendingAnchor {
	for _, row := range pending {
		if row.ID == id {
			return row
		}
	}
	return nil
}

func anchorTable(markType string) string {
	if markType == string(MarkComment) || markType == string(MarkSuggestion) {
		return "comments"
	}
	return "asks"
}

func commentMarkType(table string) string {
	if table == "comments" {
		return `case when suggestion is null then 'proofComment' else 'proofSuggestion' end`
	}
	return `'dispatchAsk'`
}

type changedAnchor struct {
	mark      anchoredMark
	refreshed model.Anchor
	comment   bool
	event     func() (model.Event, error)
}

type refreshedAnchors struct {
	table    string
	ids      []string
	quotes   []string
	orphaned []bool
}

func (s *Service) refreshAnchors(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node, actor model.Actor) error {
	anchors, err := s.openAnchoredMarks(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	skippedMarkID, skipping := ctx.Value(skippedAnchorRefreshKey{}).(string)
	skipped := func(mark anchoredMark) bool { return skipping && mark.anchor.MarkID == skippedMarkID }
	keys := make([]pmdoc.MarkRef, 0, len(anchors))
	for _, mark := range anchors {
		if !skipped(mark) {
			keys = append(keys, mark.markRef())
		}
	}
	found, err := s.anchorMarks(ctx, artifactID, tree, keys)
	if err != nil {
		return err
	}
	var changed []changedAnchor
	for _, mark := range anchors {
		if skipped(mark) {
			continue
		}
		refreshed := mark.anchor
		if hit, ok := found[mark.markRef()]; ok {
			refreshed.Quote = anchorQuote(hit.Quote)
			refreshed.Orphaned = false
		} else {
			refreshed.Orphaned = true
		}
		if refreshed == mark.anchor {
			continue
		}
		comment := anchorTable(mark.markType) == "comments"
		changed = append(changed, changedAnchor{mark: mark, refreshed: refreshed, comment: comment})
	}
	if s.afterAnchorRefresh != nil {
		s.afterAnchorRefresh(artifactID, len(changed))
	}
	if len(changed) == 0 {
		return nil
	}
	changedAsks, changedComments := refreshedAnchors{table: "asks"}, refreshedAnchors{table: "comments"}
	var storedAskIDs, storedCommentIDs []string
	for _, anchor := range changed {
		into := &changedAsks
		stored := &storedAskIDs
		if anchor.comment {
			into, stored = &changedComments, &storedCommentIDs
		}
		into.ids = append(into.ids, anchor.mark.id)
		into.quotes = append(into.quotes, anchor.refreshed.Quote)
		into.orphaned = append(into.orphaned, anchor.refreshed.Orphaned)
		if anchor.mark.pending == nil || anchor.mark.pending.Event == nil {
			*stored = append(*stored, anchor.mark.id)
		}
	}
	asks, scopes, err := loadAnchorRefreshedAsks(ctx, tx, storedAskIDs)
	if err != nil {
		return err
	}
	comments, err := loadAnchorRefreshedCommentPayloads(ctx, tx, storedCommentIDs)
	if err != nil {
		return err
	}
	ledger := queueFor(ctx, tx)
	for index := range changed {
		anchor := &changed[index]
		if anchor.event, err = s.anchorRefreshEvent(ctx, tx, *anchor, asks, scopes, comments, actor); err != nil {
			return err
		}
		if ledger != nil {
			row := PendingAnchor{
				ID: anchor.mark.id, Kind: MarkKind(anchor.mark.markType), Anchor: anchor.refreshed, Open: true,
			}
			if anchor.mark.pending != nil {
				row.Event = anchor.mark.pending.Event
			}
			ledger.RegisterPendingAnchor(row)
		}
	}
	sink := eventSink(ctx)
	return write(ctx, tx, func(b *store.WriteBatch) error {
		for _, update := range []refreshedAnchors{changedAsks, changedComments} {
			if len(update.ids) == 0 {
				continue
			}
			b.Queue("update "+update.table+" anchor", fmt.Sprintf(`
				update %s as target
				set anchor = jsonb_set(
					jsonb_set(target.anchor, '{quote}', to_jsonb(refreshed.quote)),
					'{orphaned}', to_jsonb(refreshed.orphaned))
				from unnest($1::uuid[], $2::text[], $3::boolean[]) as refreshed(id, quote, orphaned)
				where target.id = refreshed.id
			`, update.table), update.ids, update.quotes, update.orphaned)
		}
		for _, anchor := range changed {
			event, err := anchor.event()
			if err != nil {
				return err
			}
			if err := s.events.QueueAppend(b, event, sink); err != nil {
				return fmt.Errorf("append anchor refresh event: %w", err)
			}
		}
		return nil
	})
}

// anchorMarks is where each of keys stands in the document a refresh judges: its quote, its
// range and its attributes, as pmdoc.FindMarks reads them over a whole tree. A key no text run
// carries is absent, which the refresh reads as orphaned.
//
// tree answers it wherever the caller holds the document whole, which is every refresh outside
// an agent edit's write. An agent edit's batch runs on a sparse document - every top-level block
// it never read is a stand-in holding none of that block's content (pmdoc.StandIn) - and a walk
// of that tree would miss every untouched mark and orphan it. openAnchoredMarks reads the keys
// under the owner's lock before this speculation. streamAnchorMarks then answers them from
// one streamed pass over the write's state, retaining anchored text but reading no block.
func (s *Service) anchorMarks(ctx context.Context, artifactID string, tree *pmdoc.Node, keys []pmdoc.MarkRef) (map[pmdoc.MarkRef]pmdoc.MarkFound, error) {
	if len(keys) == 0 {
		// Nothing runs where no anchor is open, whatever tree the caller holds.
		return nil, nil
	}
	if !holdsUnreadBlock(tree) {
		return pmdoc.FindMarks(tree, keys), nil
	}
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil {
		return nil, fmt.Errorf("refresh the document's anchors: the tree holds a block no read of this transaction filled, and the transaction holds no write of %s", artifactID)
	}
	return s.streamAnchorMarks(ctx, write, keys)
}

// streamAnchorMarks is where each of keys stands in the state write's operations left, read in
// one speculation on the document they ran on with the write's own updates as priors, which
// restores that document: the pass walks the live text item by item and builds each key's quote
// by pmdoc.FindMarks' rule (pmdoc.StreamAnchorQuotes), so it reads no block, holds no tree and
// allocates only in proportion to the anchored text. A key no text item holds is absent, as
// FindMarks leaves an orphan out.
func (s *Service) streamAnchorMarks(ctx context.Context, write *liveWrite, keys []pmdoc.MarkRef) (map[pmdoc.MarkRef]pmdoc.MarkFound, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	doc, err := s.operationDocument(ctx, write)
	if err != nil {
		return nil, err
	}
	var found map[pmdoc.MarkRef]pmdoc.MarkFound
	if _, _, _, err := s.speculateWrite(ctx, write, doc, func(txn *crdt.Transaction) error {
		currentBlockWork().streamedPass("anchors")
		var streamErr error
		found, streamErr = pmdoc.StreamAnchorQuotes(txn, txn.GetXmlFragment(fragmentName), keys)
		return streamErr
	}); err != nil {
		return nil, err
	}
	return found, nil
}

// holdsUnreadBlock reports whether tree is a sparse document holding a top-level block no read
// filled (pmdoc.StandIn): a walk of such a tree reads none of that block's content. A stand-in
// stands nowhere but a document's own children, so this reads those children and nothing under
// them, and every tree outside an agent edit's batch answers false in one pass over them.
func holdsUnreadBlock(tree *pmdoc.Node) bool {
	if tree == nil {
		return false
	}
	for _, child := range tree.Children {
		if child.Unfilled() {
			return true
		}
	}
	return false
}

func (s *Service) anchorRefreshEvent(
	ctx context.Context,
	tx pgx.Tx,
	anchor changedAnchor,
	asks map[string]model.Ask,
	scopes map[string]string,
	comments map[string]model.CommentEventPayload,
	actor model.Actor,
) (func() (model.Event, error), error) {
	if anchor.mark.pending != nil && anchor.mark.pending.Event != nil {
		build, err := anchor.mark.pending.Event(ctx, tx)
		if err != nil {
			return nil, err
		}
		refreshed := anchor.refreshed
		return func() (model.Event, error) { return build(refreshed) }, nil
	}
	var event model.Event
	if !anchor.comment {
		ask := asks[anchor.mark.id]
		if ask.Anchor != nil {
			ask.Anchor.Quote, ask.Anchor.Orphaned = anchor.refreshed.Quote, anchor.refreshed.Orphaned
		}
		event = model.Event{
			IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID,
			Type:    "ask.anchor_refreshed",
			Actor:   actor,
			Payload: model.NewAskEventPayload(ask, model.ReferenceChanges{}, scopes[ask.ID]),
		}
	} else {
		payload := comments[anchor.mark.id]
		if payload.Comment.Anchor != nil {
			payload.Comment.Anchor.Quote, payload.Comment.Anchor.Orphaned = anchor.refreshed.Quote, anchor.refreshed.Orphaned
		}
		event = model.Event{
			IssueKey: payload.IssueKey, ArtifactID: payload.ArtifactID,
			Type: "comment.anchor_refreshed", Actor: actor, Payload: payload,
		}
	}
	return func() (model.Event, error) { return event, nil }, nil
}

func loadAnchorRefreshedAsks(ctx context.Context, tx pgx.Tx, ids []string) (map[string]model.Ask, map[string]string, error) {
	asks := make(map[string]model.Ask, len(ids))
	scopes := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return asks, scopes, nil
	}
	rows, err := tx.Query(ctx, `
		select `+AskColumns+`, ba.id::text, ba.slug, ba.is_primary,
			aa.project_key, aa.slug, aa.name, aa.is_primary, `+refs.AskScopeColumn("a", "sp")+`::text
		from asks a
		left join artifacts ba on ba.id = a.block_artifact_id
		left join artifacts aa on aa.id = `+store.CastableUUID(`a.anchor->>'artifact_id'`)+`
		`+refs.AskScopeJoin("a", "sp")+`
		where a.id = any($1::uuid[])
	`, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("load refreshed asks: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var blockArtifactID, blockArtifactSlug *string
		var blockArtifactPrimary *bool
		var anchorProject, anchorSlug, anchorName *string
		var anchorPrimary *bool
		var scope *string
		ask, err := ScanAsk(rows, &blockArtifactID, &blockArtifactSlug, &blockArtifactPrimary, &anchorProject, &anchorSlug, &anchorName, &anchorPrimary, &scope)
		if err != nil {
			return nil, nil, fmt.Errorf("load refreshed asks: %w", err)
		}
		if blockArtifactID != nil {
			ask.BlockArtifact = &model.AskBlockArtifact{
				ID: *blockArtifactID, Slug: *blockArtifactSlug, Primary: *blockArtifactPrimary,
			}
		}
		if anchorProject != nil {
			ask.AnchorArtifact = &model.AskAnchorArtifact{
				Project: *anchorProject, Slug: *anchorSlug, Name: *anchorName, Primary: *anchorPrimary,
			}
		}
		asks[ask.ID] = ask
		if scope != nil {
			scopes[ask.ID] = *scope
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("load refreshed asks: %w", err)
	}
	rows.Close()
	for _, id := range ids {
		if _, found := asks[id]; !found {
			return nil, nil, fmt.Errorf("load refreshed ask %q: %w", id, pgx.ErrNoRows)
		}
	}
	openedEventIDs, err := events.OpenedEventIDs(ctx, tx, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("load refreshed asks' opened events: %w", err)
	}
	for _, id := range ids {
		openedEventID, ok := openedEventIDs[id]
		if !ok {
			return nil, nil, fmt.Errorf("load refreshed ask %q opened event: ask has no event", id)
		}
		ask := asks[id]
		ask.OpenedEventID = &openedEventID
		asks[id] = ask
	}
	return asks, scopes, nil
}

func loadAnchorRefreshedCommentPayloads(ctx context.Context, tx pgx.Tx, ids []string) (map[string]model.CommentEventPayload, error) {
	payloads := make(map[string]model.CommentEventPayload, len(ids))
	if len(ids) == 0 {
		return payloads, nil
	}
	comments, places, err := loadAnchorRefreshedComments(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if comments[id].Anchor == nil {
			return nil, fmt.Errorf("refreshed comment %q has no anchor", id)
		}
	}
	for _, id := range ids {
		place, found := places[id]
		if !found {
			return nil, fmt.Errorf("load refreshed comment %q artifact: %w", id, pgx.ErrNoRows)
		}
		payload := model.CommentEventPayload{
			Comment: comments[id], ArtifactName: place.name, ProjectKey: place.projectKey, ArtifactSlug: place.slug,
		}
		payload.Body, payload.BodyTruncated = model.EventBody(comments[id].Body)
		payloads[id] = payload
	}
	return payloads, nil
}

type anchorArtifactPlace struct{ name, projectKey, slug string }

func loadAnchorRefreshedComments(ctx context.Context, tx pgx.Tx, ids []string) (map[string]model.Comment, map[string]anchorArtifactPlace, error) {
	comments := make(map[string]model.Comment, len(ids))
	places := make(map[string]anchorArtifactPlace, len(ids))
	rows, err := tx.Query(ctx, `
		select c.id::text, c.issue_key, c.artifact_id::text, c.author, c.body, c.anchor, c.reply_to::text, c.ask_id::text, c.turn, c.resolved, c.resolved_by, c.resolved_at, c.edited_at, c.suggestion, c.created_at,
			c.deleted_at, c.deleted_by,
			aa.name, coalesce(aa.project_key, ''), aa.slug
		from comments c
		left join artifacts aa on aa.id = `+store.CastableUUID(`c.anchor->>'artifact_id'`)+`
		where c.id = any($1::uuid[])
	`, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("load refreshed comments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var comment model.Comment
		var author, anchor, resolvedBy, suggestion, deletedBy []byte
		var resolvedAt, editedAt, deletedAt *time.Time
		var anchorName, anchorSlug *string
		var anchorProject string
		if err := rows.Scan(
			&comment.ID, &comment.IssueKey, &comment.ArtifactID, &author, &comment.Body, &anchor, &comment.ReplyTo, &comment.AskID, &comment.Turn, &comment.Resolved,
			&resolvedBy, &resolvedAt, &editedAt, &suggestion, &comment.CreatedAt, &deletedAt, &deletedBy,
			&anchorName, &anchorProject, &anchorSlug,
		); err != nil {
			return nil, nil, fmt.Errorf("load refreshed comments: %w", err)
		}
		id := comment.ID
		if comment.DeletedAt, comment.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return nil, nil, fmt.Errorf("refreshed comment %q: %w", id, err)
		}
		if err := json.Unmarshal(author, &comment.Author); err != nil {
			return nil, nil, fmt.Errorf("decode refreshed comment %q author: %w", id, err)
		}
		if len(anchor) > 0 {
			value := model.Anchor{}
			if err := model.DecodeAnchor(anchor, &value); err != nil {
				return nil, nil, fmt.Errorf("decode refreshed comment %q anchor: %w", id, err)
			}
			comment.Anchor = &value
		}
		if len(resolvedBy) > 0 {
			value := model.Actor{}
			if err := json.Unmarshal(resolvedBy, &value); err != nil {
				return nil, nil, fmt.Errorf("decode refreshed comment %q resolver: %w", id, err)
			}
			comment.ResolvedBy = &value
		}
		comment.ResolvedAt = askTimestamp(resolvedAt)
		comment.EditedAt = askTimestamp(editedAt)
		if len(suggestion) > 0 {
			value := model.Suggestion{}
			if err := json.Unmarshal(suggestion, &value); err != nil {
				return nil, nil, fmt.Errorf("decode refreshed comment %q suggestion: %w", id, err)
			}
			comment.Suggestion = &value
		}
		comment.Mentions = []model.Mention{}
		comment.Deliveries = []model.CommentDelivery{}
		comments[id] = comment
		if anchorName != nil {
			places[id] = anchorArtifactPlace{name: *anchorName, projectKey: anchorProject, slug: *anchorSlug}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("load refreshed comments: %w", err)
	}
	rows.Close()
	for _, id := range ids {
		if _, found := comments[id]; !found {
			return nil, nil, fmt.Errorf("load refreshed comment %q: %w", id, pgx.ErrNoRows)
		}
	}
	if err := loadAnchorRefreshedCommentMentions(ctx, tx, ids, comments); err != nil {
		return nil, nil, err
	}
	if err := loadAnchorRefreshedCommentDeliveries(ctx, tx, ids, comments); err != nil {
		return nil, nil, err
	}
	return comments, places, nil
}

func loadAnchorRefreshedCommentMentions(ctx context.Context, tx pgx.Tx, ids []string, comments map[string]model.Comment) error {
	rows, err := tx.Query(ctx, `
		select comment_id::text, target, delivery, resolved_session_id
		from comment_mentions
		where comment_id = any($1::uuid[])
		order by comment_id, target
	`, ids)
	if err != nil {
		return fmt.Errorf("load refreshed comments' mentions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var commentID string
		mention := model.Mention{}
		if err := rows.Scan(&commentID, &mention.Target, &mention.Delivery, &mention.SessionID); err != nil {
			return fmt.Errorf("scan refreshed comment mention: %w", err)
		}
		comment := comments[commentID]
		comment.Mentions = append(comment.Mentions, mention)
		comments[commentID] = comment
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate refreshed comments' mentions: %w", err)
	}
	return nil
}

func loadAnchorRefreshedCommentDeliveries(ctx context.Context, tx pgx.Tx, ids []string, comments map[string]model.Comment) error {
	rows, err := tx.Query(ctx, `
		select comment_id::text, target, attempt, delivery, session_id, envelope_id, duplicate, state, error, resolve_error, reply_id::text, created_at
		from comment_deliveries
		where comment_id = any($1::uuid[])
		order by comment_id, target, attempt
	`, ids)
	if err != nil {
		return fmt.Errorf("load refreshed comments' deliveries: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		delivery := model.CommentDelivery{}
		if err := rows.Scan(
			&delivery.CommentID, &delivery.Target, &delivery.Attempt, &delivery.Delivery, &delivery.SessionID,
			&delivery.EnvelopeID, &delivery.Duplicate, &delivery.State, &delivery.Error, &delivery.ResolveError,
			&delivery.ReplyID, &delivery.CreatedAt,
		); err != nil {
			return fmt.Errorf("scan refreshed comment delivery: %w", err)
		}
		comment := comments[delivery.CommentID]
		comment.Deliveries = append(comment.Deliveries, delivery)
		comments[delivery.CommentID] = comment
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate refreshed comments' deliveries: %w", err)
	}
	return nil
}
