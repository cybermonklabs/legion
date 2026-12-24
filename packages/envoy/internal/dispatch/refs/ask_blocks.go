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

// AskText is what each of an ask's own indexes reads of its text (AskIndexedText).
type AskText struct {
	// Question is the text the ask's refs rows index: its question for an ask no document block
	// holds, and nothing for an ask a block holds, whose question the document indexes.
	Question string
	// block is whether a document block holds the ask, and answer the answer's own written
	// words, which are the links such an ask's answer part pairs (PartLinks).
	block  bool
	answer string
}

// AskIndexedText is what each of ask's own indexes reads of its text, which held - whether a
// document block holds the ask (AskBlockHeld) - decides, so a mention has one source:
//
//   - An ask no block holds - `dispatch ask`, POST /api/v1/issues/{key}/asks - is read whole:
//     its refs rows are the references of its question, and its part pairs (ask_block_refs) the
//     references of each part's own text.
//   - An ask a document block holds indexes its answer alone. The document's version scan and
//     its block index own the question and the options, which the block writes: an edit of such
//     an ask writes its text into the document (api's writeAskEdit through docs.SetAskBlockText),
//     so the ask's row is a copy of the block. So its refs rows are nothing, and of its parts only
//     the answer pairs links, from the answer's own written words (model.AskAnswer.Text): the
//     labels an answer selects are option labels, which the block's option lines already hold.
//   - An ask whose block has left its document - settlement retracted it, or a person took an
//     answered ask's block out - is read whole again, as an ask no block holds: no document holds
//     its question any more, and its own edges are that question's one source. Its row keeps its
//     block_id, so the block coming back holds it again.
//
// The parts themselves do not move: an ask holds the same parts, with the same texts, hashes and
// ids whichever way this reads it (AskParts). This decides the links each part pairs and the
// references the ask's row holds, and nothing else.
//
// Every writer of an ask's edges reads its text through this, and each one answers held where it
// has the ask: a writer that read the ask from the database asks the block index (AskBlockHeld),
// and one that holds the document's tree with the block in it - settlement, whose version index
// may write that block after it - takes the ask's own block_id, since the tree is what the index
// will record. The writers are the document service's (planAskReferences,
// planEditedAskReferences, planAskQuestionAfterParts and the part index under them), the routes'
// (api's queueNewAskReferences and writeAskEdit), the drain's repair of an owed ask
// (planAskIfOwed), and, in SQL, the rebuild's read of an ask's text (sourceRead).
func AskIndexedText(ask model.Ask, held bool) AskText {
	indexed := AskText{Question: ask.Question, block: held}
	if indexed.block {
		indexed.Question = ""
	}
	if ask.Answer != nil && ask.Answer.Text != nil {
		indexed.answer = *ask.Answer.Text
	}
	return indexed
}

// AskBlockType is the type a document's block index records an ask block under
// (document_blocks.type), the one kind of block that holds an ask's question.
const AskBlockType = "ask"

// AskBlockHeldSQL is AskBlockHeld in SQL over the asks row aliased alias: it names a block its
// document's block index holds as an ask block (AskBlockType). A writer that already reads the
// ask's row selects it as a column of that read, so the answer costs no statement of its own.
func AskBlockHeldSQL(alias string) string {
	return alias + `.block_id is not null and exists (
		select 1 from document_blocks held
		where held.artifact_id = ` + alias + `.block_artifact_id and held.block_id = ` + alias + `.block_id
		  and held.type = '` + AskBlockType + `')`
}

// AskBlockHeld reports whether a document block holds ask, for a writer of the ask's own edges
// that read the ask from the database: it names a block (model.Ask.BlockID) that its document's
// block index still holds as an ask block.
//
// Why the document's block index decides it, rather than the ask's own row. A block leaves its
// document in several ways the row records differently or not at all: settlement retracts an open
// ask in its own name, a person's editor takes an answered ask's block out and the row keeps its
// answer, and a closed issue's settlement retracts nothing. What every one of them changes is the
// document's block index (document_blocks), which the same version's index writes beside the
// block's own edges (block_refs): so the ask reads its question exactly while no block of the
// document indexes it, and a block that comes back takes the question back. A change of that index
// owes each ask whose block it adds or drops a new index. The block must be an ask block
// (AskBlockType): an id a block of another type carries holds no ask's question, and the same test
// runs here, in SQL (AskBlockHeldSQL) and in the trigger.
//
// It answers no reader: it tells a writer a fact of that index, not what anyone may see, so it
// binds no visibility predicate (visibility_census_test.go's readsWithoutAViewer).
func AskBlockHeld(ctx context.Context, q store.Queryer, ask model.Ask) (bool, error) {
	if ask.BlockID == nil || ask.BlockArtifactID == nil {
		return false, nil
	}
	held := false
	if err := q.QueryRow(ctx, `select exists (
		select 1 from document_blocks where artifact_id = $1::uuid and block_id = $2 and type = $3)
	`, *ask.BlockArtifactID, *ask.BlockID, AskBlockType).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether the document of ask %s holds its block: %w", ask.ID, err)
	}
	return held, nil
}

// PartLinks is the text the links of part, one of the ask's parts (AskParts), are read from: the
// part's own text for an ask no block holds, the answer's written words for the answer part of
// an ask a block holds, and nothing for the question and the options of such an ask, which the
// document's own index holds.
func (t AskText) PartLinks(part itemblocks.Block) string {
	switch {
	case !t.block:
		return part.Text
	case part.Type == AskAnswerPart:
		return t.answer
	}
	return ""
}

// Before is what the ask's refs rows read of previous, the question an edit replaced: the same
// rule over that text, so an edit of an ask a block holds moves the head of no edge, both texts
// being empty (EditedTargets).
func (t AskText) Before(previous string) string {
	if t.block {
		return ""
	}
	return previous
}

// What each part pairs is read from the text indexed names for it (AskText.PartLinks): the
// question and the options of an ask a document block holds pair no link, and its answer part
// pairs the links of the answer's written words. The part rows, their ids, texts and hashes are
// the same either way (AskParts).
func askPartPairs(parts []itemblocks.Block, ids []string, indexed AskText, r, answered *Reader) []blockPair {
	var pairs []blockPair
	for index, part := range parts {
		reader := r
		if part.Type == AskAnswerPart {
			reader = answered
		}
		located := reader.Mentions(indexed.PartLinks(part))
		if len(located) == 0 {
			continue
		}
		node := []model.ArtifactBlock{{ID: ids[index], From: 0, To: len(part.Text)}}
		pairs = append(pairs, blockPairs(node, located, nil)...)
	}
	return pairs
}

func PlanAskParts(index ItemIndex, r *Reader, ask model.Ask, indexed AskText, at time.Time) (ItemIndexing, error) {
	if ask.EditedAt != nil {
		index = index.Edited()
	}
	parts := AskParts(ask)
	return planAskParts(index, ask, parts, askPartsSum(parts), r, indexed, at)
}

func planAskParts(
	index ItemIndex,
	ask model.Ask,
	parts []itemblocks.Block,
	sum string,
	r *Reader,
	indexed AskText,
	at time.Time,
) (ItemIndexing, error) {
	source, err := askPartsSource(ask, parts, sum, r, indexed)
	if err != nil {
		return ItemIndexing{}, err
	}
	indexing, err := planItemBlocks(index, ItemAsk, ask.ID, at, source)
	if err != nil {
		return ItemIndexing{}, fmt.Errorf("index the parts of ask %s: %w", ask.ID, err)
	}
	return indexing, nil
}

func askPartsSource(ask model.Ask, parts []itemblocks.Block, sum string, r *Reader, indexed AskText) (itemBlockSource, error) {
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
			return askPartPairs(next, ids, indexed, r, answered)
		},
	}, nil
}

// askPartColumns selects the columns an ask's parts are read from, aliased a, in the order
// scanAskForParts reads them: the three texts the parts are made of, the time the row was last
// written, the block a document holds the ask as, and whether its document's block index still
// holds that block, which decide what each of the ask's own indexes reads of that text
// (AskIndexedText).
var askPartColumns = `a.question, coalesce(a.options, '[]'::jsonb), a.answer, coalesce(a.edited_at, a.created_at), a.block_id, ` +
	AskBlockHeldSQL("a")

// askRead is an ask as a plan of its parts reads it: the ask, the time its row was last written,
// and whether its document's block index holds its block (AskBlockHeld). One value, so that
// "held" and "the ask is there" are never two booleans a caller can swap.
type askRead struct {
	ask       model.Ask
	writtenAt time.Time
	held      bool
}

// scanAskForParts reads one asks row through askPartColumns into an askRead; extra receives the
// columns after them.
func scanAskForParts(row pgx.Row, askID string, extra ...any) (askRead, error) {
	read := askRead{ask: model.Ask{ID: askID}}
	var options, answer []byte
	targets := append([]any{&read.ask.Question, &options, &answer, &read.writtenAt, &read.ask.BlockID, &read.held}, extra...)
	if err := row.Scan(targets...); err != nil {
		return askRead{}, err
	}
	if err := json.Unmarshal(options, &read.ask.Options); err != nil {
		return askRead{}, fmt.Errorf("decode the options of ask %s: %w", askID, err)
	}
	if len(answer) > 0 {
		var value model.AskAnswer
		if err := json.Unmarshal(answer, &value); err != nil {
			return askRead{}, fmt.Errorf("decode the answer of ask %s: %w", askID, err)
		}
		read.ask.Answer = &value
	}
	return read, nil
}

// askForParts reads the ask askID for a plan of its parts, and answers found false for an ask that
// is gone.
func askForParts(ctx context.Context, q store.Queryer, askID string) (read askRead, found bool, err error) {
	read, err = scanAskForParts(q.QueryRow(ctx, `
		select `+askPartColumns+` from asks a where a.id = $1::uuid
	`, askID), askID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return askRead{}, false, nil
	case err != nil:
		return askRead{}, false, fmt.Errorf("read the parts of ask %s: %w", askID, err)
	}
	return read, true, nil
}

func planAskIfOwed(ctx context.Context, q store.Queryer, askID string, origins text.Origins) (ItemRepair, error) {
	var stated, owed bool
	var sum *string
	var author []byte
	scanned, err := scanAskForParts(q.QueryRow(ctx, `
		select `+askPartColumns+`, s.ask_id is not null, s.owed_at is not null, s.body_sha256, a.author
		from asks a left join ask_block_state s on s.ask_id = a.id
		where a.id = $1::uuid
	`, askID), askID, &stated, &owed, &sum, &author)
	if err != nil {
		return ItemRepair{}, fmt.Errorf("read the block state of ask %s: %w", askID, err)
	}
	ask, writtenAt := scanned.ask, scanned.writtenAt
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
	indexed := AskIndexedText(ask, scanned.held)
	if repair.indexing, err = planAskParts(index, ask, parts, partsSum, resolve, indexed, writtenAt); err != nil {
		return ItemRepair{}, err
	}
	found := text.Refs(resolve.Mentions(indexed.Question))
	if held, read := index.HeldRefs(); read {
		repair.refs = PlanReplaceFrom(held, string(ItemAsk), askID, found, &writtenAt)
	} else if repair.refs, err = PlanReplace(ctx, q, string(ItemAsk), askID, found, &writtenAt); err != nil {
		return ItemRepair{}, fmt.Errorf("index ask %s: %w", askID, err)
	}
	repair.refs, repair.mentions = repair.refs.SettlingForms(), true
	return repair, nil
}

// asksCitingTheDocument lists, as the ask itself, every ask holding a current part that cites
// the document whose ref_key is the numbered parameter param, or one of that document's current
// blocks: the arms a whole-document "in" read adds (readEdgeRows). Each ask is listed once per
// target it cites, at the latest time one of its parts took that link; the read's own dedupe
// (ReferencedBy) keeps it once overall, as it does for a comment citing the document from two
// blocks. The arm over the document's blocks reads their ids once and then ask_block_refs by its
// index of targets for each id, as keyedBlockArm reads every link table.
//
// seen names the acting credential, bound by the read these arms belong to: an ask the acting
// person may not see cites nothing here, and neither does a part that cites one of the
// document's blocks the acting person may not see. Each predicate is bound where the gate keeps
// it (gatedKind, authorOnlyGate): the block's is, and an ask's is not, since the store reserves
// no ask for its author, so every ask is one the acting person may see. An ask's link is no
// depends_on edge, so each row answers a null dependency kind, the read's last column.
func asksCitingTheDocument(param, seen string) string {
	ask := `'` + string(ItemAsk) + `', r.ask_id::text, max(r.created_at), max(r.source_seq), `
	visibleAsk := gatedKind(string(ItemAsk), `r.ask_id::text`, seen)
	return `select r.kind, ` + ask + `null::text, null::text
		from ` + itemBlockLinks(ItemAsk) + `
		where ` + itemBlockCurrent + ` and ` + visibleAsk + ` and r.to_kind = 'artifact' and r.to_id = ` + param + `
		group by r.kind, r.ask_id
		union all
		select r.kind, ` + ask + `r.to_id, null::text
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
