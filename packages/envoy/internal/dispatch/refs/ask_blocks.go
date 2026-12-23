package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	AskQuestionPart = "question"
	AskOptionPart   = "option"
	AskAnswerPart   = "answer"
)

const askOptionJoin = " — "

func AskParts(ask model.Ask) []itemblocks.Block {
	parts := make([]itemblocks.Block, 0, len(ask.Options)+2)
	parts = append(parts, askPart(AskQuestionPart, ask.Question))
	for _, option := range ask.Options {
		parts = append(parts, askPart(AskOptionPart, askOptionText(option)))
	}
	if ask.Answer != nil {
		parts = append(parts, askAnswerPart(*ask.Answer))
	}
	return parts
}

func AskPartsAt(ask model.Ask) time.Time {
	if ask.Answer != nil {
		return ask.Answer.At
	}
	return time.Now().UTC()
}

func askPart(partType, partText string) itemblocks.Block {
	return itemblocks.Block{Type: partType, Text: partText, Hash: itemblocks.Hash(partType + "\n" + partText)}
}

func askAnswerPart(answer model.AskAnswer) itemblocks.Block {
	part := askPart(AskAnswerPart, answer.Line())
	part.Hash = itemblocks.Hash(AskAnswerPart + "\n" + answer.User + "\n" + part.Text)
	return part
}

func askOptionText(option model.AskOption) string {
	if option.Description == "" {
		return option.Label
	}
	return option.Label + askOptionJoin + option.Description
}

func askPartMakers(ask model.Ask, parts []itemblocks.Block) ([]*string, error) {
	if ask.Answer == nil || len(parts) == 0 {
		return nil, nil
	}
	encoded, err := json.Marshal(askAnswerer(*ask.Answer))
	if err != nil {
		return nil, fmt.Errorf("encode the answerer of ask %s: %w", ask.ID, err)
	}
	maker := string(encoded)
	makers := make([]*string, len(parts))
	makers[len(parts)-1] = &maker
	return makers, nil
}

func askAnswerer(answer model.AskAnswer) model.Actor {
	return model.Actor{Kind: "user", ID: answer.User}
}

func askPartsSum(parts []itemblocks.Block) string {
	hashes := make([]string, len(parts))
	for index, part := range parts {
		hashes[index] = part.Hash
	}
	return itemblocks.BodySHA256(strings.Join(hashes, "\n"))
}

func askPartPairs(parts []itemblocks.Block, ids []string, r, answered *Reader) []blockPair {
	var pairs []blockPair
	for index, part := range parts {
		reader := r
		if part.Type == AskAnswerPart {
			reader = answered
		}
		located := reader.Mentions(part.Text)
		if len(located) == 0 {
			continue
		}
		node := []model.ArtifactBlock{{ID: ids[index], From: 0, To: len(part.Text)}}
		pairs = append(pairs, blockPairs(node, located, nil)...)
	}
	return pairs
}

func PlanAskParts(index ItemIndex, r *Reader, ask model.Ask, at time.Time) (ItemIndexing, error) {
	if ask.EditedAt != nil {
		index = index.Edited()
	}
	parts := AskParts(ask)
	return planAskParts(index, ask, parts, askPartsSum(parts), r, at)
}

func planAskParts(
	index ItemIndex,
	ask model.Ask,
	parts []itemblocks.Block,
	sum string,
	r *Reader,
	at time.Time,
) (ItemIndexing, error) {
	source, err := askPartsSource(ask, parts, sum, r)
	if err != nil {
		return ItemIndexing{}, err
	}
	indexing, err := planItemBlocks(index, ItemAsk, ask.ID, at, source)
	if err != nil {
		return ItemIndexing{}, fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
	}
	return indexing, nil
}

func askPartsSource(ask model.Ask, parts []itemblocks.Block, sum string, r *Reader) (itemBlockSource, error) {
	makers, err := askPartMakers(ask, parts)
	if err != nil {
		return itemBlockSource{}, err
	}
	answered := r
	if ask.Answer != nil {
		answered = r.writtenBy(askAnswerer(*ask.Answer))
	}
	return itemBlockSource{
		blocks:  parts,
		bodySum: sum,
		origins: r.origins,
		madeBy:  makers,
		ids: func(stored []itemblocks.Stored, next []itemblocks.Block, _, counter int) ([]string, int, error) {
			ids, counter := itemblocks.Align(stored, next, counter, []string{AskAnswerPart})
			return ids, counter, nil
		},
		pairs: func(next []itemblocks.Block, ids []string) []blockPair {
			return askPartPairs(next, ids, r, answered)
		},
	}, nil
}

const askPartColumns = `a.question, coalesce(a.options, '[]'::jsonb), a.answer, coalesce(a.edited_at, a.created_at)`

func scanAskForParts(row pgx.Row, askID string, extra ...any) (model.Ask, time.Time, error) {
	ask := model.Ask{ID: askID}
	var options, answer []byte
	var writtenAt time.Time
	targets := append([]any{&ask.Question, &options, &answer, &writtenAt}, extra...)
	if err := row.Scan(targets...); err != nil {
		return model.Ask{}, time.Time{}, err
	}
	if err := json.Unmarshal(options, &ask.Options); err != nil {
		return model.Ask{}, time.Time{}, fmt.Errorf("decode the options of ask %s: %w", askID, err)
	}
	if len(answer) > 0 {
		var value model.AskAnswer
		if err := json.Unmarshal(answer, &value); err != nil {
			return model.Ask{}, time.Time{}, fmt.Errorf("decode the answer of ask %s: %w", askID, err)
		}
		ask.Answer = &value
	}
	return ask, writtenAt, nil
}

func askForParts(ctx context.Context, q store.Queryer, askID string) (model.Ask, time.Time, bool, error) {
	ask, writtenAt, err := scanAskForParts(q.QueryRow(ctx, `
		select `+askPartColumns+` from asks a where a.id = $1::uuid
	`, askID), askID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return model.Ask{}, time.Time{}, false, nil
	case err != nil:
		return model.Ask{}, time.Time{}, false, fmt.Errorf("read the parts of ask %s: %w", askID, err)
	}
	return ask, writtenAt, true, nil
}

func planAskIfOwed(ctx context.Context, q store.Queryer, askID string, origins text.Origins) (ItemRepair, error) {
	var stated, owed bool
	var sum *string
	var author []byte
	ask, writtenAt, err := scanAskForParts(q.QueryRow(ctx, `
		select `+askPartColumns+`, s.ask_id is not null, s.owed_at is not null, s.body_sha256, a.author
		from asks a left join ask_block_state s on s.ask_id = a.id
		where a.id = $1::uuid
	`, askID), askID, &stated, &owed, &sum, &author)
	if err != nil {
		return ItemRepair{}, fmt.Errorf("read the block state of ask %s: %w", askID, err)
	}
	parts := AskParts(ask)
	partsSum := askPartsSum(parts)
	if stated && !owed && sum != nil && *sum == partsSum {
		return ItemRepair{kind: ItemAsk, itemID: askID}, nil
	}
	repair := ItemRepair{kind: ItemAsk, itemID: askID, owed: true}
	index, err := ReadItemIndex(ctx, q, ItemAsk, askID)
	if err != nil {
		return ItemRepair{}, fmt.Errorf("index the parts of ask %s: %w", askID, err)
	}
	writer, err := writerOf(author)
	if err != nil {
		return ItemRepair{}, fmt.Errorf("read the author of ask %s: %w", askID, err)
	}
	resolve := NewReader(ctx, q, writer, string(ItemAsk), askID, origins)
	if repair.indexing, err = planAskParts(index, ask, parts, partsSum, resolve, writtenAt); err != nil {
		return ItemRepair{}, err
	}
	found := text.Refs(resolve.Mentions(ask.Question))
	if held, read := index.HeldRefs(); read {
		repair.refs = PlanReplaceFrom(held, string(ItemAsk), askID, found, &writtenAt)
	} else if repair.refs, err = PlanReplace(ctx, q, string(ItemAsk), askID, found, &writtenAt); err != nil {
		return ItemRepair{}, fmt.Errorf("index ask %s: %w", askID, err)
	}
	repair.refs, repair.mentions = repair.refs.SettlingForms(), true
	return repair, nil
}

func asksCitingTheDocument(param, seen string) string {
	ask := `'` + string(ItemAsk) + `', r.ask_id::text, max(r.created_at), max(r.source_seq), `
	visibleAsk := gatedKind(string(ItemAsk), `r.ask_id::text`, seen)
	return `select r.kind, ` + ask + `null::text
		from ` + itemBlockLinks(ItemAsk) + `
		where ` + itemBlockCurrent + ` and ` + visibleAsk + ` and r.to_kind = 'artifact' and r.to_id = ` + param + `
		group by r.kind, r.ask_id
		union all
		select r.kind, ` + ask + `r.to_id
		from ` + documentBlockIDs(param) + ` k (node_id)
		cross join lateral (
			select r.kind, r.ask_id, r.created_at, r.source_seq, r.to_id
			from ` + itemBlockLinks(ItemAsk) + `
			where ` + itemBlockCurrent + ` and ` + visibleAsk + ` and r.to_kind = 'block' and r.to_id = k.node_id
		) r
		where ` + gatedKind("block", "k.node_id", seen) + `
		group by r.kind, r.ask_id, r.to_id`
}

type AskIDs struct {
	Revision int
	Options  []string
	Answer   string
}

func QueueAskPartIDs(b *pgx.Batch, asks []*model.Ask, ids []AskIDs) {
	if len(asks) == 0 {
		return
	}
	b.Queue(AskPartRowsStatement, askRowIDs(asks)).Query(func(rows pgx.Rows) error {
		stored, err := scanAskPartRows(rows, len(asks))
		if err != nil {
			return err
		}
		askPartIDsOf(asks, stored, ids)
		return nil
	})
}

func askRowIDs(asks []*model.Ask) []string {
	askIDs := make([]string, 0, len(asks))
	for _, ask := range asks {
		askIDs = append(askIDs, ask.ID)
	}
	return askIDs
}

func askPartIDsOf(asks []*model.Ask, stored map[string]storedAskParts, ids []AskIDs) {
	for index, ask := range asks {
		ids[index] = AskIDs{Options: make([]string, len(ask.Options))}
		indexed, found := stored[ask.ID]
		if !found {
			continue
		}
		parts := indexed.idsOf(AskParts(*ask))
		ids[index].Revision = indexed.revision
		copy(ids[index].Options, parts[1:])
		if ask.Answer != nil {
			ids[index].Answer = parts[len(parts)-1]
		}
	}
}

type storedAskParts struct {
	revision         int
	ids, types, sums []string
}

func (stored storedAskParts) idsOf(parts []itemblocks.Block) []string {
	untaken := make(map[[2]string][]string, len(stored.ids))
	for index, id := range stored.ids {
		key := [2]string{stored.types[index], stored.sums[index]}
		untaken[key] = append(untaken[key], id)
	}
	ids := make([]string, len(parts))
	for index, part := range parts {
		key := [2]string{part.Type, part.Hash}
		if matches := untaken[key]; len(matches) > 0 {
			ids[index], untaken[key] = matches[0], matches[1:]
		}
	}
	return ids
}

const AskPartRowsStatement = `
		select s.ask_id::text, s.revision,
		       coalesce(array_agg(b.block_id order by b.position) filter (where b.block_id is not null), '{}') as ids,
		       coalesce(array_agg(b.type order by b.position) filter (where b.block_id is not null), '{}') as types,
		       coalesce(array_agg(b.text_sha256 order by b.position) filter (where b.block_id is not null), '{}') as sums
		from ask_block_state s
		left join ask_blocks b on b.ask_id = s.ask_id and b.position is not null
		where s.ask_id = any($1::uuid[])
		group by s.ask_id, s.revision
	`

type AskPartRows map[string]storedAskParts

func (parts AskPartRows) Scan(row pgx.Row) error {
	var askID string
	var stored storedAskParts
	if err := row.Scan(&askID, &stored.revision, &stored.ids, &stored.types, &stored.sums); err != nil {
		return fmt.Errorf("scan ask parts: %w", err)
	}
	parts[askID] = stored
	return nil
}

func (parts AskPartRows) IDs(asks []*model.Ask) []AskIDs {
	ids := make([]AskIDs, len(asks))
	askPartIDsOf(asks, parts, ids)
	return ids
}

func scanAskPartRows(rows pgx.Rows, expected int) (AskPartRows, error) {
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read ask parts: %w", err)
	}
	parts := make(AskPartRows, expected)
	for rows.Next() {
		if err := parts.Scan(rows); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read ask parts: %w", err)
	}
	return parts, nil
}
