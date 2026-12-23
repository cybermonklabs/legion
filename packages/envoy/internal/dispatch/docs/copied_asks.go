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
	query, ownerKey := copiedAskSourcesQuery(owner)
	found, err := tx.Query(ctx, query, unindexed, artifactID, ownerKey)
	if err != nil {
		return nil, fmt.Errorf("load copied ask sources: %w", err)
	}
	defer found.Close()
	candidates := map[string][]copiedSource{}
	for found.Next() {
		var issueKey *string
		var project, slug, kind string
		var primary bool
		ask, err := ScanAsk(found, &issueKey, &project, &slug, &kind, &primary)
		if err != nil {
			return nil, fmt.Errorf("scan copied ask source: %w", err)
		}
		if ledger := queueFor(ctx, tx); ledger != nil && ask.BlockArtifactID != nil {
			if pending, queued := ledger.askBlocks[*ask.BlockArtifactID][*ask.BlockID]; queued && pending.ID == ask.ID {
				ask = pending
			}
		}
		if settlementRetracted(ask) || deleteWithdrawn(ask) {
			continue
		}
		document := refs.ArtifactRef(issueKey, project, nil, slug, kind, primary)
		candidates[*ask.BlockID] = append(candidates[*ask.BlockID], copiedSource{ask: ask, document: document})
	}
	if err := found.Err(); err != nil {
		return nil, fmt.Errorf("iterate copied ask sources: %w", err)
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
	if read.sources, err = copies(ctx, tx, artifactID, *owner, blocks, unindexed); err != nil {
		return blockAsks{}, err
	}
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

// The copy lock is spelled four ways (ProjectCopiesKey): projectCopiesLock takes it in a
// transaction, as every build takes it; projectCopiesHold waits for it at session level before a
// transaction begins, naming itself so a reader of pg_stat_activity tells that wait from another
// hold's; projectCopiesUnlock gives the session hold back; and projectCopiesTry takes it in a
// settlement's transaction without waiting (withCopyTries).
const (
	projectCopiesLock   = `select pg_advisory_xact_lock($1, hashtext($2))`
	projectCopiesHold   = `select pg_advisory_lock($1, hashtext($2)) as copy_lock_hold`
	projectCopiesUnlock = `select pg_advisory_unlock($1, hashtext($2))`
	projectCopiesTry    = `select pg_try_advisory_xact_lock($1, hashtext($2))`
)

// ProjectCopiesKey is project's copy lock (lockProjectCopies) as a hold takes it before its
// transaction begins (store.HoldKeys), so that the transaction's own take of it is granted at once
// and no transaction stays open while it waits. Each caller holds it in the place its transaction
// takes it: a settlement after its document's owner and room (settlementHold), the answer, the
// resolution or the decline of a block ask after the ask's owner (the api package's
// beginAskClosing), and the boot's restoration of decided wordings before anything else
// (RestoreDecidedWordings). A session-level hold and a transaction-level take of the same key
// exclude each other, so a holder of this build and a writer of an earlier build, which waits for
// the lock inside its transaction, still take it in turn.
func ProjectCopiesKey(project string) store.AdvisoryKey {
	return store.AdvisoryKey{
		What:    "copy lock of project " + project,
		Session: projectCopiesHold,
		Xact:    projectCopiesLock,
		Unlock:  projectCopiesUnlock,
		Args:    []any{copiedAsksLockNamespace, project},
	}
}

type copyTriesKey struct{}

// withCopyTries marks ctx as a settlement's, whose takes of its project's copy lock
// (lockProjectCopies) try it rather than wait for it: a lock another transaction holds ends the
// take with copiesHeldError, the settlement's attempt ends with nothing written, and its next
// attempt holds the lock before its transaction begins (settlementHold).
func withCopyTries(ctx context.Context) context.Context {
	return context.WithValue(ctx, copyTriesKey{}, true)
}

// triesCopies reports whether ctx is marked withCopyTries.
func triesCopies(ctx context.Context) bool {
	tries, _ := ctx.Value(copyTriesKey{}).(bool)
	return tries
}

// copiesHeldError is a try of project's copy lock (withCopyTries) that found another transaction
// holding it.
type copiesHeldError struct{ project string }

func (e *copiesHeldError) Error() string {
	return "the copy lock of project " + e.project + " is held by another transaction"
}

const copiedAsksLockNamespace int32 = 0x434F5059

func lockProjectCopies(ctx context.Context, tx pgx.Tx, owner artifactOwner) error {
	if owner.IssueKey != nil || owner.Project == "" {
		return nil
	}
	key := ProjectCopiesKey(owner.Project)
	// No transaction waits here: every caller holds the lock before BEGIN, and a settlement only tries it.
	if triesCopies(ctx) {
		var taken bool
		if err := tx.QueryRow(ctx, projectCopiesTry, key.Args...).Scan(&taken); err != nil {
			return fmt.Errorf("try the project's copied asks lock: %w", err)
		}
		if !taken {
			return &copiesHeldError{project: owner.Project}
		}
		return nil
	}
	if _, err := tx.Exec(ctx, key.Xact, key.Args...); err != nil {
		return fmt.Errorf("lock the project's copied asks: %w", err)
	}
	return nil
}

func mayTakeProjectCopies(ctx context.Context, tx pgx.Tx, artifactID string, owner artifactOwner, tree *pmdoc.Node) (bool, error) {
	if owner.IssueKey != nil || owner.Project == "" {
		return false, nil
	}
	holds := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		holds = pmdoc.TypeWaitsOnPerson(node.Type)
		return !holds
	})
	if holds {
		return true, nil
	}
	var named bool
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from asks a where a.block_artifact_id = $1 and a.block_id is not null)
	`, artifactID).Scan(&named); err != nil {
		return false, fmt.Errorf("read whether the document's asks name its blocks: %w", err)
	}
	return named, nil
}

func ownerDocuments(owner artifactOwner) (string, string) {
	if owner.IssueKey != nil {
		return `d.issue_key = $3`, *owner.IssueKey
	}
	return `d.issue_key is null and d.session_id is null and d.project_key = $3`, owner.Project
}

func copiedAskSourcesQuery(owner artifactOwner) (string, string) {
	documents, ownerKey := ownerDocuments(owner)
	return `
		select ` + AskColumns + `, place.issue_key, coalesce(place.project_key, ''), coalesce(place.slug, ''),
		       coalesce(place.kind, ''), coalesce(place.is_primary, false)
		from artifacts d
		join asks a on a.block_artifact_id = d.id
			and block_id_key(a.block_id) = any(array(select block_id_key(id) from unnest($1::text[]) id))
			and a.block_id = any($1)
		left join artifacts place on place.id = case when a.node_kind is null then d.id else (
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
					select 1 from asks a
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

func lockedCopiesOf(ctx context.Context, tx pgx.Tx, ahead *blockWriteReads, documents ...documentAsks) ([]string, error) {
	ordered, err := ProjectsInLockOrder(ctx, tx, copyProjects(documents))
	if err != nil {
		return nil, err
	}
	for _, project := range ordered {
		if err := lockProjectCopies(ctx, tx, artifactOwner{Project: project}); err != nil {
			return nil, err
		}
	}
	var copies []string
	// kept for one release: roll-window-attributes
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

// copyProjects is the project of each of documents whose copy lock lockedCopiesOf takes: a project
// document holding the block of one of its asks, "" for a document of no project, which
// lockProjectCopies skips.
func copyProjects(documents []documentAsks) []string {
	var projects []string
	for _, document := range documents {
		if document.owner.IssueKey == nil && slices.ContainsFunc(document.asks, func(ask model.Ask) bool { return ask.BlockID != nil }) {
			projects = append(projects, document.owner.Project)
		}
	}
	return projects
}

// ProjectsInLockOrder returns each of projects once, ordered by hashtext of the key and then by
// key. It is the one order every caller holding several projects' locks takes them in: the copy
// lock (lockProjectCopies, whose second key is that hashtext) and the API's dependency lock
// (lockProjectIssueDependencies in package api, whose id is the same hashtext). Postgres computes
// the order so it is hashtext's own; ties break by key so two colliding keys sit next to each
// other.
func ProjectsInLockOrder(ctx context.Context, q store.Queryer, projects []string) ([]string, error) {
	if len(projects) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select p from unnest($1::text[]) as p group by p order by hashtext(p), p`, projects)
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

// SettleCopiesOf marks owed, in the transaction ctx joined, the settlement of every other document
// of ask's owner showing a copy of it (owedCopiesOf), and arms each once that transaction commits
// (Ledger.Commit), so a copy shows an answer or a resolution of its source a settlement delay after
// it, rather than at its own next edit. ask is a block ask, its BlockID and BlockArtifactID set.
// The caller holds ask's owner lock, under which it read the ask, and calls this before it writes
// the source's block or appends an event: the copy lock and the copies' pending rows come before
// the source's room lock, its own pending row and its events. Every caller writes ask's block
// right after it (KeepAskBlockInStep), so on a ledger that queues its writes this first takes the
// document owner's lock with the read of the issue's state and the retirement beside it, which
// that write's retire check takes from the ledger, and sends the reads that write makes next with
// the copies read, in one batch after the copy lock (readAheadOfBlockWrite).
func (s *Service) SettleCopiesOf(ctx context.Context, ask model.Ask) error {
	tx, document, err := blockAskDocument(ctx, ask)
	if err != nil {
		return err
	}
	// kept for one release: roll-window-attributes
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

func likeLiteral(text string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(text)
}

func (block askBlock) asks(content model.AskEditPrevious) bool {
	return block.question == pmdoc.LineFeeds(content.Question) &&
		slices.EqualFunc(block.options, content.Options, func(read, stored model.AskOption) bool {
			return read.ID == stored.ID && read.Label == pmdoc.LineFeeds(stored.Label) &&
				read.Description == pmdoc.LineFeeds(stored.Description)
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
