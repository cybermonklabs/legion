package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func askBlockIDs(tree *pmdoc.Node) map[string]struct{} {
	ids := map[string]struct{}{}
	pmdoc.WalkCreditedBlocks(tree, func(id string) {
		if id != "" {
			ids[id] = struct{}{}
		}
	})
	return ids
}

func openAskBlockIDs(tree *pmdoc.Node) map[string]struct{} {
	ids := map[string]struct{}{}
	pmdoc.WalkAskBlocks(tree, func(id string) {
		if id != "" {
			ids[id] = struct{}{}
		}
	})
	return ids
}

type stampedAsk struct {
	previous, minted string
	copied           bool
}

func stampAskBlockIDs(tree *pmdoc.Node) []stampedAsk {
	_, stamped := stampAskBlockIDsWith(tree, nil)
	return stamped
}

func stampAskBlockIDsWith(tree *pmdoc.Node, mint func() string) (int, []stampedAsk) {
	blocks := pmdoc.CreditedBlocks(tree)
	before := make([]string, len(blocks))
	for index, block := range blocks {
		before[index] = block.ID()
	}
	minted := pmdoc.EnsureBlockIDsWith(tree, mint)
	var held map[string]struct{}
	var stamped []stampedAsk
	for index, previous := range before {
		id := blocks[index].ID()
		if id == previous {
			continue
		}
		if held == nil {
			held = make(map[string]struct{}, len(blocks))
			for _, block := range blocks {
				held[block.ID()] = struct{}{}
			}
		}
		_, copied := held[previous]
		stamped = append(stamped, stampedAsk{previous: previous, minted: id, copied: copied})
	}
	return minted, stamped
}

func (state *roomState) recordStampedAskBlocks(stamped []stampedAsk) map[string]model.Actor {
	var carried map[string]model.Actor
	for _, ask := range stamped {
		if state.askBlocks != nil {
			state.askBlocks[ask.minted] = struct{}{}
			if !ask.copied {
				delete(state.askBlocks, ask.previous)
			}
		}
		author, recorded := state.askAuthors[ask.previous]
		if !recorded || ask.copied {
			delete(state.askAuthors, ask.minted)
			continue
		}
		state.askAuthors[ask.minted] = author
		if state.pendingAskAuthors == nil {
			state.pendingAskAuthors = make(map[string]model.Actor)
		}
		state.pendingAskAuthors[ask.minted] = author
		if carried == nil {
			carried = make(map[string]model.Actor, len(stamped))
		}
		carried[ask.minted] = author
	}
	return carried
}

func (state *roomState) registerPendingAskAuthor(id string, actor model.Actor) {
	if _, registered := state.pendingAskAuthors[id]; registered {
		return
	}
	if state.pendingAskAuthors == nil {
		state.pendingAskAuthors = make(map[string]model.Actor)
	}
	state.pendingAskAuthors[id] = actor
}

func (state *roomState) registerAskAuthors(ids map[string]struct{}, actor model.Actor) {
	for id := range ids {
		state.registerPendingAskAuthor(id, actor)
	}
}

func (state *roomState) carriedAskAuthors(stamped []stampedAsk) map[string]model.Actor {
	var carried map[string]model.Actor
	for _, ask := range stamped {
		author, recorded := state.askAuthors[ask.previous]
		if !recorded || ask.copied {
			continue
		}
		if carried == nil {
			carried = make(map[string]model.Actor, len(stamped))
		}
		carried[ask.minted] = author
	}
	return carried
}

func (state *roomState) registerCarriedAskAuthors(authors map[string]model.Actor) {
	for id, author := range authors {
		state.registerPendingAskAuthor(id, author)
	}
}

type askEdits struct {
	authors map[string]model.Actor
	gone    []string
}

func (state *roomState) observeAskBlocks(ids map[string]struct{}, author *model.Actor) askEdits {
	var edits askEdits
	for id := range state.askBlocks {
		if _, held := ids[id]; !held {
			edits.gone = append(edits.gone, id)
		}
	}
	for id := range state.askAuthors {
		if _, held := ids[id]; !held {
			delete(state.askAuthors, id)
		}
	}
	for id := range ids {
		registered, pending := state.pendingAskAuthors[id]
		if !pending {
			continue
		}
		delete(state.pendingAskAuthors, id)
		if state.askAuthors == nil {
			state.askAuthors = make(map[string]model.Actor)
		}
		state.askAuthors[id] = registered
	}
	if state.askBlocks != nil && author != nil {
		for id := range ids {
			if _, seen := state.askBlocks[id]; seen {
				continue
			}
			if _, already := state.askAuthors[id]; already {
				continue
			}
			if state.askAuthors == nil {
				state.askAuthors = make(map[string]model.Actor)
			}
			state.askAuthors[id] = *author
			if edits.authors == nil {
				edits.authors = make(map[string]model.Actor)
			}
			edits.authors[id] = *author
		}
	}
	state.askBlocks = ids
	return edits
}

func (state *roomState) observeMoreAskBlocks(ids map[string]struct{}, author *model.Actor) map[string]model.Actor {
	if state.askBlocks == nil {
		return nil
	}
	known := maps.Clone(state.askBlocks)
	maps.Copy(known, ids)
	return state.observeAskBlocks(known, author).authors
}

func (state *roomState) forgetStoredAskAuthors() {
	unstored := map[string]struct{}{}
	for _, record := range state.inflight {
		for id := range record.asks.authors {
			unstored[id] = struct{}{}
		}
	}
	maps.DeleteFunc(state.askAuthors, func(id string, _ model.Actor) bool {
		_, held := unstored[id]
		return !held && storableID(id)
	})
}

type askBlockSources struct {
	observed map[string]struct{}
	authors  map[string]model.Actor
	recorded map[string]model.Actor
}

func (state *roomState) askSources() askBlockSources {
	return askBlockSources{observed: maps.Clone(state.askBlocks), authors: maps.Clone(state.askAuthors)}
}

func (sources askBlockSources) author(id string, fallback model.Actor) (model.Actor, bool) {
	if actor, recorded := sources.authors[id]; recorded {
		return actor, true
	}
	if actor, recorded := sources.recorded[id]; recorded {
		return actor, true
	}
	if sources.observed != nil {
		if _, seen := sources.observed[id]; !seen {
			return model.Actor{}, false
		}
	}
	return fallback, true
}

func storableID(id string) bool {
	return id != "" && strings.IndexByte(id, 0) < 0
}

const askAuthorsStatement = `
	insert into doc_ask_block_authors (artifact_id, block_id, actor)
	select $1::uuid, block, actor from unnest($2::text[], $3::jsonb[]) as author(block, actor)
	on conflict (artifact_id, block_id_key(block_id)) do nothing`

const chosenAskAuthorsStatement = `
	insert into doc_ask_block_authors (artifact_id, block_id, actor)
	select $1::uuid, block, actor from unnest($2::text[], $3::jsonb[]) as author(block, actor)
	on conflict (artifact_id, block_id_key(block_id)) do update set actor = excluded.actor`

const deleteGoneAskAuthorsStatement = `
	delete from doc_ask_block_authors
	where artifact_id = $1::uuid and block_id_key(block_id) = any(array(select block_id_key(id) from unnest($2::text[]) id))`

func askAuthorsArgs(room string, authors map[string]model.Actor) ([]any, []string, error) {
	blocks := make([]string, 0, len(authors))
	encoded := make([]string, 0, len(authors))
	for block, actor := range authors {
		if !storableID(block) {
			continue
		}
		raw, err := json.Marshal(actor)
		if err != nil {
			return nil, nil, fmt.Errorf("encode an ask block's author: %w", err)
		}
		blocks = append(blocks, block)
		encoded = append(encoded, string(raw))
	}
	if len(blocks) == 0 {
		return nil, nil, nil
	}
	return []any{room, blocks, encoded}, blocks, nil
}

func queueAskAuthors(ctx context.Context, tx pgx.Tx, plan *appendPlan, statement, room string, authors map[string]model.Actor) error {
	args, blocks, err := askAuthorsArgs(room, authors)
	if err != nil || args == nil {
		return err
	}
	plan.queue("record the document's ask block authors", statement, args...)
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return nil
	}
	queued := make(map[string]model.Actor, len(blocks))
	for _, block := range blocks {
		queued[block] = authors[block]
	}
	ledger.queuedAskAuthors(room, queued)
	return nil
}

func queueGoneAskAuthors(ctx context.Context, tx pgx.Tx, plan *appendPlan, room string, gone []string) {
	gone = slices.DeleteFunc(gone, func(id string) bool { return !storableID(id) })
	if len(gone) == 0 {
		return
	}
	plan.queue("delete the authors of the document's removed ask blocks", deleteGoneAskAuthorsStatement, room, gone)
	if ledger := queueFor(ctx, tx); ledger != nil {
		ledger.queuedGoneAskAuthors(room, gone)
	}
}

func recordAskAuthors(ctx context.Context, tx pgx.Tx, room string, authors map[string]model.Actor) error {
	return writeAskAuthors(ctx, tx, askAuthorsStatement, room, authors)
}

func recordChosenAskAuthors(ctx context.Context, tx pgx.Tx, room string, chosen map[string]model.Actor) error {
	return writeAskAuthors(ctx, tx, chosenAskAuthorsStatement, room, chosen)
}

func writeAskAuthors(ctx context.Context, tx pgx.Tx, statement, room string, authors map[string]model.Actor) error {
	var plan appendPlan
	if err := queueAskAuthors(ctx, tx, &plan, statement, room, authors); err != nil {
		return err
	}
	return plan.send(ctx, tx)
}

func recordStampedAskAuthors(ctx context.Context, tx pgx.Tx, room string, stamped []stampedAsk, carried map[string]model.Actor) error {
	renames := make([]stampedAsk, 0, len(stamped))
	for _, ask := range stamped {
		if ask.copied || !storableID(ask.previous) || !storableID(ask.minted) {
			continue
		}
		renames = append(renames, ask)
	}
	authors := maps.Clone(carried)
	if len(renames) > 0 {
		recorded, err := transactionRecordedAskAuthors(ctx, tx, room)
		if err != nil {
			return err
		}
		for _, ask := range renames {
			author, replaced := recorded[ask.previous]
			if _, held := authors[ask.minted]; held || !replaced {
				continue
			}
			if authors == nil {
				authors = make(map[string]model.Actor, len(renames))
			}
			authors[ask.minted] = author
		}
	}
	return recordAskAuthors(ctx, tx, room, authors)
}

func transactionRecordedAskAuthors(ctx context.Context, tx pgx.Tx, room string) (map[string]model.Actor, error) {
	recorded, err := readRecordedAskAuthors(ctx, tx, room)
	if err != nil {
		return nil, err
	}
	if ledger := queueFor(ctx, tx); ledger != nil {
		for block := range ledger.goneAskAuthors[room] {
			delete(recorded, block)
		}
		for block, actor := range ledger.askAuthors[room] {
			if _, held := recorded[block]; !held {
				recorded[block] = actor
			}
		}
	}
	return recorded, nil
}

func readRecordedAskAuthors(ctx context.Context, q store.Queryer, room string) (map[string]model.Actor, error) {
	rows, err := q.Query(ctx, `select block_id, actor from doc_ask_block_authors where artifact_id = $1`, room)
	if err != nil {
		return nil, fmt.Errorf("read the document's ask block authors: %w", err)
	}
	defer rows.Close()
	recorded := make(map[string]model.Actor)
	for rows.Next() {
		var block string
		var encoded []byte
		if err := rows.Scan(&block, &encoded); err != nil {
			return nil, fmt.Errorf("read the document's ask block authors: %w", err)
		}
		var actor model.Actor
		if err := json.Unmarshal(encoded, &actor); err != nil {
			return nil, fmt.Errorf("decode an ask block author of the document: %w", err)
		}
		recorded[block] = actor
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the document's ask block authors: %w", err)
	}
	return recorded, nil
}

func deleteSettledAskAuthors(ctx context.Context, tx pgx.Tx, room string, indexed []string, held map[string]struct{}) error {
	if indexed == nil {
		indexed = []string{}
	}
	kept := make([]string, 0, len(held))
	for block := range held {
		if storableID(block) {
			kept = append(kept, block)
		}
	}
	return writeExec(ctx, tx, "delete the authors of the document's settled ask blocks", `
		delete from doc_ask_block_authors
		where artifact_id = $1 and (block_id = any($2::text[]) or not block_id = any($3::text[]))
	`, room, indexed, kept)
}
