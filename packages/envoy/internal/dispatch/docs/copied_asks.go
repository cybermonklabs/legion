package docs

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func copiedAskSources(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner artifactOwner,
	blocks []askBlock,
	unindexed []string,
) (map[string]copiedSource, error) {
	if err := lockProjectCopies(ctx, tx, owner); err != nil {
		return nil, err
	}
	return readCopiedAskSources(ctx, tx, artifactID, owner, blocks, unindexed)
}

func unindexedAskBlockIDs(blocks []askBlock, rows map[string]model.Ask) []string {
	var unindexed []string
	for _, block := range blocks {
		if _, indexed := rows[block.id]; !indexed {
			unindexed = append(unindexed, block.id)
		}
	}
	return unindexed
}

func readCopiedAskSources(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner artifactOwner,
	blocks []askBlock,
	unindexed []string,
) (map[string]copiedSource, error) {
	if len(unindexed) == 0 {
		return nil, nil
	}
	query, ownerKey := copiedAskSourcesQuery(ctx, owner)
	found, err := tx.Query(ctx, query, unindexed, artifactID, ownerKey)
	if err != nil {
		return nil, fmt.Errorf("load copied ask sources: %w", err)
	}
	defer found.Close()
	candidates := map[string][]copiedSource{}
	seen := map[string]struct{}{}
	for found.Next() {
		var issueKey *string
		var project, slug, kind string
		var primary bool
		ask, err := asks.Scan(found, &issueKey, &project, &slug, &kind, &primary)
		if err != nil {
			return nil, fmt.Errorf("scan copied ask source: %w", err)
		}
		if ask.BlockArtifactID != nil {
			if pending, queued := unsentAsks(ctx, tx).Blocks(*ask.BlockArtifactID)[*ask.BlockID]; queued && pending.ID == ask.ID {
				ask = pending
			}
		}
		if settlementRetracted(ask) || deleteWithdrawn(ask) {
			continue
		}
		document := refs.ArtifactRef(issueKey, project, nil, slug, kind, primary)
		candidates[*ask.BlockID] = append(candidates[*ask.BlockID], copiedSource{ask: ask, document: document})
		seen[ask.ID] = struct{}{}
	}
	if err := found.Err(); err != nil {
		return nil, fmt.Errorf("iterate copied ask sources: %w", err)
	}
	if ledger := queueFor(ctx, tx); ledger != nil {
		for document, pending := range ledger.Asks.OpeningBlocks() {
			if document == artifactID {
				continue
			}
			var eligible []model.Ask
			for _, ask := range pending {
				if _, stored := seen[ask.ID]; stored || ask.BlockID == nil ||
					!slices.Contains(unindexed, *ask.BlockID) || settlementRetracted(ask) || deleteWithdrawn(ask) {
					continue
				}
				eligible = append(eligible, ask)
			}
			if len(eligible) == 0 {
				continue
			}
			source, registered := ledger.registeredOwner(document)
			if held, locked := ledger.heldOwner(document); locked {
				source, registered = held.owner, true
			}
			var session *string
			kind := "doc"
			if !registered || source.Slug == "" {
				if err := tx.QueryRow(ctx, `
					select issue_key, coalesce(project_key, ''), session_id, slug, kind, is_primary
					from artifacts where id = $1
				`, document).Scan(&source.IssueKey, &source.Project, &session, &source.Slug, &kind, &source.Primary); err != nil {
					return nil, fmt.Errorf("read a queued copied ask's document: %w", err)
				}
			}
			sameOwner := source.IssueKey != nil && owner.IssueKey != nil && *source.IssueKey == *owner.IssueKey
			if owner.IssueKey == nil {
				sameOwner = source.IssueKey == nil && session == nil && source.Project == owner.Project
			}
			if !sameOwner {
				continue
			}
			ref := refs.ArtifactRef(source.IssueKey, source.Project, session, source.Slug, kind, source.Primary)
			for _, ask := range eligible {
				candidates[*ask.BlockID] = append(candidates[*ask.BlockID], copiedSource{ask: ask, document: ref})
				seen[ask.ID] = struct{}{}
			}
		}
	}
	for block, matches := range candidates {
		slices.SortFunc(matches, func(a, b copiedSource) int {
			if order := a.ask.CreatedAt.Compare(b.ask.CreatedAt); order != 0 {
				return order
			}
			return strings.Compare(a.ask.ID, b.ask.ID)
		})
		candidates[block] = matches
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	var earlier []string
	for _, block := range blocks {
		for _, candidate := range candidates[block.id] {
			if block.asks(model.NewAskEditPrevious(candidate.ask)) {
				break
			}
			earlier = append(earlier, candidate.ask.ID)
		}
	}
	var histories map[string]askHistory
	if len(earlier) > 0 {
		if histories, err = askHistories(ctx, tx, earlier); err != nil {
			return nil, err
		}
	}
	sources := map[string]copiedSource{}
	for _, block := range blocks {
		for _, candidate := range candidates[block.id] {
			if block.asks(model.NewAskEditPrevious(candidate.ask)) || histories[candidate.ask.ID].shownBy(block, candidate.ask) {
				sources[block.id] = candidate
				break
			}
		}
	}
	return sources, nil
}

type blockAsks struct {
	rows    map[string]model.Ask
	sources map[string]copiedSource
	owner   *artifactOwner
}

type copySourcesRead func(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner artifactOwner,
	blocks []askBlock,
	unindexed []string,
) (map[string]copiedSource, error)

func readBlockAsks(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner *artifactOwner,
	blocks []askBlock,
	copies copySourcesRead,
) (blockAsks, error) {
	rows, err := loadAskBlocks(ctx, tx, artifactID)
	if err != nil {
		return blockAsks{}, err
	}
	return blockAsksOf(ctx, tx, artifactID, rows, owner, blocks, copies)
}

func blockAsksOf(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	rows map[string]model.Ask,
	owner *artifactOwner,
	blocks []askBlock,
	copies copySourcesRead,
) (blockAsks, error) {
	read := blockAsks{rows: rows}
	unindexed := unindexedAskBlockIDs(blocks, rows)
	if len(unindexed) == 0 {
		return read, nil
	}
	if owner == nil {
		found, err := documentOwner(ctx, tx, artifactID)
		if err != nil {
			return blockAsks{}, err
		}
		owner = &found
	}
	read.owner = owner
	sources, err := copies(ctx, tx, artifactID, *owner, blocks, unindexed)
	if err != nil {
		return blockAsks{}, err
	}
	read.sources = sources
	return read, nil
}

func (read blockAsks) askIDs() []string {
	ids := make([]string, 0, len(read.rows)+len(read.sources))
	for _, ask := range read.rows {
		ids = append(ids, ask.ID)
	}
	for _, source := range read.sources {
		ids = append(ids, source.ask.ID)
	}
	return ids
}

type copiedSource struct {
	ask      model.Ask
	document string
}

const projectCopiesLock = `select pg_advisory_xact_lock($1, hashtext($2))`

const copiedAsksLockNamespace int32 = 0x434F5059

func lockProjectCopies(ctx context.Context, tx pgx.Tx, owner artifactOwner) error {
	if owner.IssueKey != nil || owner.Project == "" {
		return nil
	}
	if err := store.ExecLockWait(ctx, tx, projectCopiesLock, copiedAsksLockNamespace, owner.Project); err != nil {
		return fmt.Errorf("lock the project's copied asks: %w", err)
	}
	return nil
}

func ownerDocuments(owner artifactOwner) (string, string) {
	if owner.IssueKey != nil {
		return `d.issue_key = $3`, *owner.IssueKey
	}
	return `d.issue_key is null and d.session_id is null and d.project_key = $3`, owner.Project
}

func copiedAskSourcesQuery(ctx context.Context, owner artifactOwner) (string, string) {
	documents, ownerKey := ownerDocuments(owner)
	asks := askrows.Unchecked(append(slices.Clone(askrows.Bare), askrows.Named)...)
	return `
		select ` + askrows.BareOf("a") + `, place.issue_key, coalesce(place.project_key, ''), coalesce(place.slug, ''),
		       coalesce(place.kind, ''), coalesce(place.is_primary, false)
		from artifacts d
		join ` + asof.AsksOfDocuments(ctx, asks, documents, "$3") + ` on a.block_artifact_id = d.id
			and block_id_key(a.block_id) = any(array(select block_id_key(id) from unnest($1::text[]) id))
			and a.block_id = any($1)
		left join artifacts place on place.id = case when not a.named then d.id else (
			select part_of.id from artifacts part_of
			where part_of.ref_key = (
				select part.to_id from (` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.asserted, t.seq`,
		`t.from_kind = '`+graphstore.KindAsk+`' and t.from_id = a.id::text and t.kind = '`+graphstore.TuplePartOf+`'`) + ` offset 0) part
				where part.asserted and part.to_kind = '` + graphstore.KindArtifact + `' order by part.seq desc limit 1)) end
		where ` + documents + ` and d.id <> $2
		order by a.created_at, a.id
	`, ownerKey
}

func owedCopiesQuery(owner artifactOwner) (string, string) {
	documents, ownerKey := ownerDocuments(owner)
	return `
		select d.id::text
		from artifacts d
		join lateral (
			select ` + versions.TextOf("v") + ` as text from artifact_versions v
			where v.artifact_id = d.id order by v.number desc limit 1
		) latest on true
		where ` + documents + ` and d.id <> $2
			and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = d.id and deletion.deleted_at is not null)
			and exists (
				select 1 from unnest($1::text[], $4::text[]) as copied(block_id, pattern)
				where latest.text like copied.pattern and (
					select 1 from ` + askrows.Unchecked(askrows.BlockArtifactID, askrows.BlockID) + ` a
					where a.block_artifact_id = d.id and block_id_key(a.block_id) = block_id_key(copied.block_id)
						and a.block_id = copied.block_id
					limit 1
				) is null
			)
		order by d.id
	`, ownerKey
}

type documentAsks struct {
	artifactID string
	owner      artifactOwner
	asks       []model.Ask
}

func owedCopiesOf(ctx context.Context, tx pgx.Tx, ahead *blockWriteReads, documents ...documentAsks) ([]string, error) {
	copies, err := lockedCopiesOf(ctx, tx, ahead, documents...)
	if err != nil || len(copies) == 0 {
		return nil, err
	}
	if err := markSettlementPending(ctx, tx, copies, nil, false, true, nil, false); err != nil {
		return nil, err
	}
	return copies, nil
}

func oweIssueCopies(ctx context.Context, tx pgx.Tx, _ *blockWriteReads, documents ...documentAsks) ([]string, error) {
	var copies []string
	for _, document := range documents {
		if document.owner.IssueKey == nil {
			return nil, fmt.Errorf("read issue copies of %s: the document has no issue owner", document.artifactID)
		}
		found, err := copiesOf(ctx, tx, document)
		if err != nil {
			return nil, err
		}
		copies = append(copies, found...)
	}
	slices.Sort(copies)
	copies = slices.Compact(copies)
	if len(copies) > 0 {
		if err := markSettlementPending(ctx, tx, copies, nil, false, true, nil, false); err != nil {
			return nil, err
		}
	}
	return copies, nil
}

func lockedCopiesOf(ctx context.Context, tx pgx.Tx, ahead *blockWriteReads, documents ...documentAsks) ([]string, error) {
	var projects []string
	for _, document := range documents {
		if document.owner.IssueKey == nil && slices.ContainsFunc(document.asks, func(ask model.Ask) bool { return ask.BlockID != nil }) {
			projects = append(projects, document.owner.Project)
		}
	}
	ordered, err := ProjectsInLockOrder(ctx, tx, projects)
	if err != nil {
		return nil, err
	}
	for _, project := range ordered {
		if err := lockProjectCopies(ctx, tx, artifactOwner{Project: project}); err != nil {
			return nil, err
		}
	}
	var copies []string
	// kept for one release: stored-ask-state
	if ahead != nil {
		b := &pgx.Batch{}
		for _, document := range documents {
			queueCopiesOf(b, document, &copies)
		}
		ahead.queue(b)
		if err := tx.SendBatch(ctx, b).Close(); err != nil {
			return nil, err
		}
		ahead.keep()
	} else {
		for _, document := range documents {
			found, err := copiesOf(ctx, tx, document)
			if err != nil {
				return nil, err
			}
			copies = append(copies, found...)
		}
	}
	slices.Sort(copies)
	return slices.Compact(copies), nil
}

func ProjectsInLockOrder(ctx context.Context, tx pgx.Tx, projects []string) ([]string, error) {
	if len(projects) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select p from unnest($1::text[]) as p group by p order by hashtext(p), p`, projects)
	if err != nil {
		return nil, fmt.Errorf("read project lock order: %w", err)
	}
	ordered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read project lock order: %w", err)
	}
	return ordered, nil
}

func copiesOf(ctx context.Context, tx pgx.Tx, document documentAsks) ([]string, error) {
	query, args, blocks := copiesStatement(document)
	if !blocks {
		return nil, nil
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("find copies of asks: %w", err)
	}
	copies, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read copies of asks: %w", err)
	}
	return copies, nil
}

func queueCopiesOf(b *pgx.Batch, document documentAsks, copies *[]string) {
	query, args, blocks := copiesStatement(document)
	if !blocks {
		return
	}
	b.Queue(query, args...).Query(func(rows pgx.Rows) error {
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("read copies of asks: %w", err)
		}
		*copies = append(*copies, found...)
		return nil
	})
}

func copiesStatement(document documentAsks) (string, []any, bool) {
	var blockIDs []string
	for _, ask := range document.asks {
		if ask.BlockID != nil {
			blockIDs = append(blockIDs, *ask.BlockID)
		}
	}
	if len(blockIDs) == 0 {
		return "", nil, false
	}
	ids, patterns := copyOpenerArgs(blockIDs...)
	query, ownerKey := owedCopiesQuery(document.owner)
	return query, []any{ids, document.artifactID, ownerKey, patterns}, true
}

func copyOpenerArgs(blockIDs ...string) (ids, patterns []string) {
	for _, blockID := range blockIDs {
		for _, opener := range pmdoc.WaitingOpeners(blockID) {
			ids = append(ids, blockID)
			patterns = append(patterns, "%"+likeLiteral(opener)+"%")
		}
	}
	return ids, patterns
}

func documentOwner(ctx context.Context, tx pgx.Tx, artifactID string) (artifactOwner, error) {
	if address, pending := pendingArtifact(ctx, artifactID); pending {
		owner := artifactOwner{Project: address.Project}
		if address.IssueKey != "" {
			owner.IssueKey = &address.IssueKey
		}
		return owner, nil
	}
	if registered, read := queueFor(ctx, tx).registeredOwner(artifactID); read {
		return artifactOwner{IssueKey: registered.IssueKey, Project: registered.Project}, nil
	}
	var owner artifactOwner
	if err := tx.QueryRow(ctx, `
		select issue_key, coalesce(project_key, '') from artifacts where id = $1
	`, artifactID).Scan(&owner.IssueKey, &owner.Project); err != nil {
		return artifactOwner{}, fmt.Errorf("load the document's owner: %w", err)
	}
	return owner, nil
}

func (s *Service) SettleCopiesOf(ctx context.Context, ask model.Ask) error {
	tx, document, err := blockAskDocument(ctx, ask)
	if err != nil {
		return err
	}
	// kept for one release: stored-ask-state
	ahead, err := readAheadOfBlockWrite(ctx, tx, document.artifactID)
	if err != nil {
		return err
	}
	copies, err := owedCopiesOf(ctx, tx, ahead, document)
	if err != nil {
		return err
	}
	ledger := ledgerFrom(ctx)
	ledger.owedSettlements = append(ledger.owedSettlements, copies...)
	return nil
}

func (s *Service) SettleCopiesOfWithdrawn(ctx context.Context, asks ...model.Ask) error {
	if len(asks) == 0 {
		return nil
	}
	tx, documents, err := blockAskDocuments(ctx, asks)
	if err != nil {
		return err
	}
	copies, err := owedCopiesOf(ctx, tx, nil, documents...)
	if err != nil {
		return err
	}
	ledger := ledgerFrom(ctx)
	ledger.owedSettlements = append(ledger.owedSettlements, copies...)
	return nil
}

func blockAskDocument(ctx context.Context, ask model.Ask) (pgx.Tx, documentAsks, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return nil, documentAsks{}, errUnjoined
	}
	if ask.BlockID == nil || ask.BlockArtifactID == nil {
		return nil, documentAsks{}, fmt.Errorf("ask %q is not a block ask", ask.ID)
	}
	owner, err := documentOwner(ctx, tx, *ask.BlockArtifactID)
	if err != nil {
		return nil, documentAsks{}, err
	}
	return tx, documentAsks{artifactID: *ask.BlockArtifactID, owner: owner, asks: []model.Ask{ask}}, nil
}

func blockAskDocuments(ctx context.Context, asks []model.Ask) (pgx.Tx, []documentAsks, error) {
	tx, joined := txFromContext(ctx)
	if !joined {
		return nil, nil, errUnjoined
	}
	documents := make([]documentAsks, 0, 1)
	for _, ask := range asks {
		if ask.BlockID == nil || ask.BlockArtifactID == nil {
			return nil, nil, fmt.Errorf("ask %q is not a block ask", ask.ID)
		}
		i := slices.IndexFunc(documents, func(document documentAsks) bool { return document.artifactID == *ask.BlockArtifactID })
		if i < 0 {
			owner, err := documentOwner(ctx, tx, *ask.BlockArtifactID)
			if err != nil {
				return nil, nil, err
			}
			i = len(documents)
			documents = append(documents, documentAsks{artifactID: *ask.BlockArtifactID, owner: owner})
		}
		documents[i].asks = append(documents[i].asks, ask)
	}
	return tx, documents, nil
}

func likeLiteral(text string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(text)
}

func (block askBlock) asks(content model.AskEditPrevious) bool {
	return block.question == lineending.ToLF(content.Question) &&
		slices.EqualFunc(block.options, content.Options, func(read, stored model.AskOption) bool {
			return read.ID == stored.ID && read.Label == lineending.ToLF(stored.Label) &&
				read.Description == lineending.ToLF(stored.Description)
		}) &&
		block.multiple == content.Multiple && block.urgency == content.Urgency
}

const copiedAskHistoryTypes = `('ask.opened', 'ask.edited', 'ask.answered', 'ask.resolved')`

const copiedAskHistoryQuery = `
	select id, payload->>'id', type, payload
	from events
	where type in ` + copiedAskHistoryTypes + ` and payload->>'id' = any($1)
`

func copiedAskHistoryStatement(ctx context.Context) string {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut {
		return copiedAskHistoryQuery
	}
	return `
	select e.id, e.payload->>'id', e.type, e.payload
	from ` + asof.AskEventsAtCut("$1::text[]", cut.Literal()) + `
	where e.type in ` + copiedAskHistoryTypes + `
`
}

type askHistory struct {
	wordings    []askWording
	answers     []askDecision
	resolutions []askDecision
}

type askWording struct {
	content     model.AskEditPrevious
	from, until int64
}

type askDecision struct {
	event int64
	at    time.Time
}

func (history askHistory) shownBy(block askBlock, ask model.Ask) bool {
	decided, known := history.decidedAt(ask)
	for _, wording := range history.wordings {
		if wording.until == 0 || !block.asks(wording.content) {
			continue
		}
		if ask.State == "open" || known && decided >= wording.from && decided < wording.until {
			return true
		}
	}
	return false
}

func (history askHistory) decidedAt(ask model.Ask) (event int64, known bool) {
	decisions, at := history.answers, time.Time{}
	switch {
	case ask.State == "answered" && ask.Answer != nil:
		at = ask.Answer.At
	case ask.State == "resolved" && ask.Resolution != nil:
		decisions, at = history.resolutions, ask.Resolution.At
	default:
		return 0, false
	}
	for _, decision := range decisions {
		if decision.at.Equal(at) {
			return decision.event, true
		}
	}
	return 0, false
}

func askHistories(ctx context.Context, tx pgx.Tx, ids []string) (map[string]askHistory, error) {
	rows, err := tx.Query(ctx, copiedAskHistoryStatement(ctx), ids)
	if err != nil {
		return nil, fmt.Errorf("load copied asks' histories: %w", err)
	}
	defer rows.Close()
	type askEvent struct {
		id      int64
		ask     string
		kind    string
		payload []byte
	}
	var events []askEvent
	for rows.Next() {
		var event askEvent
		if err := rows.Scan(&event.id, &event.ask, &event.kind, &event.payload); err != nil {
			return nil, fmt.Errorf("scan a copied ask's event: %w", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate copied asks' events: %w", err)
	}
	slices.SortFunc(events, func(a, b askEvent) int { return cmp.Compare(a.id, b.id) })
	histories := map[string]askHistory{}
	for _, event := range events {
		var payload struct {
			model.AskEditPrevious
			Previous   *model.AskEditPrevious `json:"previous"`
			Answer     *model.AskAnswer       `json:"answer"`
			Resolution *model.AskResolution   `json:"resolution"`
		}
		if err := json.Unmarshal(event.payload, &payload); err != nil {
			return nil, fmt.Errorf("decode copied ask %s's %s event: %w", event.ask, event.kind, err)
		}
		history := histories[event.ask]
		switch event.kind {
		case "ask.opened", "ask.edited":
			if last := len(history.wordings) - 1; last >= 0 && history.wordings[last].until == 0 {
				history.wordings[last].until = event.id
			} else if payload.Previous != nil {
				history.wordings = append(history.wordings, askWording{content: *payload.Previous, until: event.id})
			}
			history.wordings = append(history.wordings, askWording{content: payload.AskEditPrevious, from: event.id})
		case "ask.answered":
			if payload.Answer != nil {
				history.answers = append(history.answers, askDecision{event: event.id, at: payload.Answer.At})
			}
		case "ask.resolved":
			if payload.Resolution != nil && !settlementRetraction(*payload.Resolution) {
				history.resolutions = append(history.resolutions, askDecision{event: event.id, at: payload.Resolution.At})
			}
		}
		histories[event.ask] = history
	}
	return histories, nil
}
