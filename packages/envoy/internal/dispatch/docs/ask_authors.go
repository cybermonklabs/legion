package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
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

func askBlockOrder(tree *pmdoc.Node) []string {
	var ids []string
	pmdoc.WalkCreditedBlocks(tree, func(id string) { ids = append(ids, id) })
	return ids
}

type stampedAsk struct {
	previous, minted string
	copied           bool
}

func stampedAskBlocks(before, after []string) []stampedAsk {
	var held map[string]struct{}
	var stamped []stampedAsk
	for index, previous := range before {
		if after[index] == previous {
			continue
		}
		if held == nil {
			held = make(map[string]struct{}, len(after))
			for _, id := range after {
				held[id] = struct{}{}
			}
		}
		_, copied := held[previous]
		stamped = append(stamped, stampedAsk{previous: previous, minted: after[index], copied: copied})
	}
	return stamped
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

func (state *roomState) observeAskBlocks(ids map[string]struct{}, author *model.Actor) map[string]model.Actor {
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
	var attributed map[string]model.Actor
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
			if attributed == nil {
				attributed = make(map[string]model.Actor)
			}
			attributed[id] = *author
		}
	}
	state.askBlocks = ids
	return attributed
}

type askBlockSources struct {
	observed map[string]struct{}
	authors  map[string]model.Actor
	recorded map[string]model.Actor
	reach    map[string]askBlockReach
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

type AskBlockReachCheck func(context.Context, pgx.Tx, string, []byte) (bool, error)

type askBlockReachPreparer = func(context.Context, []string) (AskBlockReachCheck, error)

// ErrAskBlockReachNotPrepared makes settlement retry outside the owner lock for a late author.
var ErrAskBlockReachNotPrepared = errors.New("docs: an ask block author arrived after reach was prepared")

func (s *Service) SetAskBlockReach(prepare func(context.Context, []string) (AskBlockReachCheck, error)) {
	s.askBlockReach.Store(&prepare)
}

type askBlockReach struct {
	session    string
	credential []byte
	allowed    bool
}

func (sources askBlockSources) reachOf(blockID string, author model.Actor) askBlockReach {
	reach := sources.reach[blockID]
	if author.Kind == "session" && author.Proven && author.ID == reach.session {
		return reach
	}
	return askBlockReach{}
}

func (s *Service) prepareAskBlockReach(ctx context.Context, room string) (AskBlockReachCheck, error) {
	prepare := s.askBlockReach.Load()
	if prepare == nil || *prepare == nil {
		return nil, nil
	}
	rows, err := s.store.Pool.Query(ctx, `
		select distinct actor->>'id' from doc_ask_block_authors
		where artifact_id = $1 and reach_credential is not null and actor->>'kind' = 'session'`, room)
	if err != nil {
		return nil, fmt.Errorf("read the document's ask block sessions: %w", err)
	}
	sessions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the document's ask block sessions: %w", err)
	}
	return (*prepare)(ctx, sessions)
}

func checkAskBlockReach(ctx context.Context, tx pgx.Tx, room string, check AskBlockReachCheck) (map[string]askBlockReach, error) {
	if check == nil {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		select block_id, coalesce(actor->>'id', ''), reach_credential
		from doc_ask_block_authors where artifact_id = $1`, room)
	if err != nil {
		return nil, fmt.Errorf("read the document's ask block credentials: %w", err)
	}
	recorded := make(map[string]askBlockReach)
	var blockID string
	var reach askBlockReach
	_, err = pgx.ForEachRow(rows, []any{&blockID, &reach.session, &reach.credential}, func() error {
		recorded[blockID] = reach
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the document's ask block credentials: %w", err)
	}
	for block, reach := range recorded {
		if len(reach.credential) == 0 {
			continue
		}
		reach.allowed, err = check(ctx, tx, reach.session, reach.credential)
		if err != nil {
			return nil, err
		}
		recorded[block] = reach
	}
	return recorded, nil
}

func carriedAskBlockReach(recorded map[string]askBlockReach, repairs []stampedAsk) map[string]askBlockReach {
	for _, repair := range repairs {
		if repair.copied || !storableAskBlockID(repair.previous) || !storableAskBlockID(repair.minted) {
			continue
		}
		source, was := recorded[repair.previous]
		if _, held := recorded[repair.minted]; was && !held {
			recorded[repair.minted] = source
		}
	}
	return recorded
}

func askBlockWriterCredential(ctx context.Context, author model.Actor) ([]byte, error) {
	caller, _ := ctx.Value(pointerCallerKey{}).(model.Actor)
	if caller.Kind != "session" || !caller.Proven || caller.ID == "" ||
		caller.Credential == nil || caller.Credential.Session != caller.ID ||
		!author.Proven || !caller.SameAs(author) {
		return nil, nil
	}
	return access.CredentialArgument(caller)
}

type askAuthorWrite struct {
	actor        model.Actor
	credential   []byte
	repairedFrom string
}

func askAuthorWrites(authors map[string]model.Actor, credential []byte) map[string]askAuthorWrite {
	writes := make(map[string]askAuthorWrite, len(authors))
	for block, actor := range authors {
		writes[block] = askAuthorWrite{actor: actor, credential: credential}
	}
	return writes
}

func storableAskBlockID(id string) bool {
	return id != "" && strings.IndexByte(id, 0) < 0
}

const askAuthorsStatement = `
	insert into doc_ask_block_authors (artifact_id, block_id, actor, reach_credential)
	select $1::uuid, incoming.block, coalesce(incoming.actor, prior.actor),
		case when incoming.previous is null then incoming.credential
		     when incoming.actor is null or (prior.actor->>'kind' = incoming.actor->>'kind'
		                                   and prior.actor->>'id' = incoming.actor->>'id')
		     then prior.reach_credential end
	from (
		select block, nullif(actor, '')::jsonb as actor, nullif(credential, '')::jsonb as credential,
		       nullif(previous, '') as previous
		from unnest($2::text[], $3::text[], $4::text[], $5::text[]) as authored(block, actor, credential, previous)
	) incoming
	left join doc_ask_block_authors prior
		on prior.artifact_id = $1 and block_id_key(prior.block_id) = block_id_key(incoming.previous)
		and prior.block_id = incoming.previous
	where coalesce(incoming.actor, prior.actor) is not null
	on conflict (artifact_id, block_id_key(block_id)) do nothing`

func askAuthorsArgs(room string, authors map[string]askAuthorWrite) ([]any, []string, error) {
	blocks := make([]string, 0, len(authors))
	encoded := make([]string, 0, len(authors))
	credentials := make([]string, 0, len(authors))
	repaired := make([]string, 0, len(authors))
	for block, write := range authors {
		if !storableAskBlockID(block) {
			continue
		}
		var raw []byte
		if write.actor.Kind != "" || write.repairedFrom == "" {
			var err error
			raw, err = json.Marshal(write.actor)
			if err != nil {
				return nil, nil, fmt.Errorf("encode an ask block's author: %w", err)
			}
		}
		blocks = append(blocks, block)
		encoded = append(encoded, string(raw))
		credentials = append(credentials, string(write.credential))
		repaired = append(repaired, write.repairedFrom)
	}
	if len(blocks) == 0 {
		return nil, nil, nil
	}
	return []any{room, blocks, encoded, credentials, repaired}, blocks, nil
}

func queueAskAuthors(ctx context.Context, tx pgx.Tx, plan *appendPlan, room string, authors map[string]askAuthorWrite) error {
	args, blocks, err := askAuthorsArgs(room, authors)
	if err != nil || args == nil {
		return err
	}
	plan.queue("record the document's ask block authors", askAuthorsStatement, args...)
	ledger := queueFor(ctx, tx)
	if ledger == nil {
		return nil
	}
	queued := make(map[string]model.Actor, len(blocks))
	for _, block := range blocks {
		write := authors[block]
		if write.actor.Kind != "" || write.repairedFrom == "" {
			queued[block] = write.actor
		}
	}
	ledger.queuedAskAuthors(room, queued)
	return nil
}

func recordAskAuthors(ctx context.Context, tx pgx.Tx, room string, authors map[string]askAuthorWrite) error {
	var plan appendPlan
	if err := queueAskAuthors(ctx, tx, &plan, room, authors); err != nil {
		return err
	}
	return plan.send(ctx, tx)
}

func recordStampedAskAuthors(ctx context.Context, tx pgx.Tx, room string, stamped []stampedAsk, carried map[string]model.Actor) error {
	renames := make([]stampedAsk, 0, len(stamped))
	for _, ask := range stamped {
		if ask.copied || !storableAskBlockID(ask.previous) || !storableAskBlockID(ask.minted) {
			continue
		}
		renames = append(renames, ask)
	}
	authors := askAuthorWrites(carried, nil)
	if len(renames) > 0 {
		recorded, err := transactionRecordedAskAuthors(ctx, tx, room)
		if err != nil {
			return err
		}
		for _, ask := range renames {
			write, held := authors[ask.minted]
			if !held {
				write.actor = recorded[ask.previous]
			}
			write.repairedFrom = ask.previous
			authors[ask.minted] = write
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
		if storableAskBlockID(block) {
			kept = append(kept, block)
		}
	}
	return writeExec(ctx, tx, "delete the authors of the document's settled ask blocks", `
		delete from doc_ask_block_authors
		where artifact_id = $1 and (block_id = any($2::text[]) or not block_id = any($3::text[]))
	`, room, indexed, kept)
}
