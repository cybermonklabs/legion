package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const (
	AskQuestionPart = "question"
	AskOptionPart   = "option"
	AskAnswerPart   = "answer"
)

// askOptionJoin is what stands between an option's label and its description in the option's part.
const askOptionJoin = " — "

// AskParts is the parts of the ask in order: its question, then each option in the ask's row
// order, then its current answer, which it has only while the ask holds one. A part's text is the
// ask row's own text: the question, an option as "<label> — <description>" or its label alone,
// and the answer as its one line (model.AskAnswer.Line).
//
// A part's identity hash, which the ids align on (itemblocks.Align), is salted with the part's
// type: itemblocks.matchKey matches on the hash alone, so an option whose text is the question's
// would otherwise take the question's id. An answer part's hash is salted with the answerer as
// well, since its maker is part of what it is: the same answer from another person is another
// answer, which takes a part of its own (askAnswerPart).
//
// A part is a text of its own, not a span of one body, since an ask has no body to take offsets
// into: every part's From and To are zero, a range no offset falls in (innermostBlocks), and
// nothing reads them. A part's mentions are read from the part's own text and paired to it
// (askPartPairs), where a comment's are placed by their offsets into its body.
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

// AskPartsAt is the time a write that did not change the ask's question or options records its
// parts at: the answer's own time when the ask holds one, since the answer is the part that
// write added, and now otherwise. It is what a transition and a restoration of a retracted ask
// index at, where a create and an edit index at the time their own write of the row carries.
func AskPartsAt(ask model.Ask) time.Time {
	if ask.Answer != nil {
		return ask.Answer.At
	}
	return time.Now().UTC()
}

func askPart(partType, partText string) itemblocks.Block {
	return itemblocks.Block{Type: partType, Text: partText, Hash: itemblocks.Hash(partType + "\n" + partText)}
}

// askAnswerPart is the ask's answer part: its text is the answer alone, as one line
// (model.AskAnswer.Line), where its identity hash is salted with the answerer too, so an answer
// another person gives is a part of its own and no part records a maker who did not make it. The
// maker the part row keeps is askPartMakers'.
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

// askPartMakers is the maker each part records in ask_blocks.made_by, in AskParts' order: null
// for the question and every option, which the ask's author made, and the answerer for the answer
// part, who is not the ask's author (askAnswerer). A part keeps the maker it was written with
// while its text stands, as it keeps its text.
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

// askAnswerer is who wrote answer, the person its row names: the maker its answer part records
// (askPartMakers), and the writer that part's short ids resolve for (askPartPairs).
func askAnswerer(answer model.AskAnswer) model.Actor {
	return model.Actor{Kind: "user", ID: answer.User}
}

// askPartsSum is the ask's ask_block_state.body_sha256: an ask has no body to hash, so the state
// records the hash of its parts' identity hashes, in order. Each is a fixed-length hex of the
// part's type and text, so no two readings of different parts give one sum.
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

// askPartPairs is each distinct link the parts hold, from the part that holds it. A part is its
// own text, so each part's mentions are read from that text alone and paired to it, with no
// offset arithmetic into one body (blockPairs over the one part). An ask's text is prose, never
// a typed block, so a part holds no block pointer and the pairs are its mentions alone. Every
// part is read through the Reader the ask's write built, r, which acts for the ask's author, who
// wrote the question and the options; the answer part, which its answerer wrote, is read through
// answered, that same reader for the answerer (Reader.writtenBy), so its short ids resolve among
// the nodes the answerer may see. Both share what does not depend on the writer, so the question
// and the parts resolve a bare key and a `#id` alike and the database answers once per kind for
// those.
//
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

// PlanAskParts plans the parts the ask holds, written at `at` (the created_at of the insert, the
// edited_at of an edit, the time of the answer), against index, what the ask's part index holds
// (ReadItemIndex): each part's id (itemblocks.Align, where an answer is replaced rather than
// reworded), the part rows and their texts at the new revision, the links the parts hold and the
// targets they move. It reads nothing and writes nothing, as PlanItemIndex does for a comment's
// blocks, so a transaction that decides before it writes plans here in its read phase and queues
// the index in its write phase (ItemIndexing.Queue), after the insert of the ask row its part
// rows reference. It bumps the revision only when the parts changed.
//
// The parts are read through r, the Reader of the write that holds the ask's text, which the
// write that reconciled the ask's own question through it passes on (PlanReplace, ReindexOwed),
// so one write asks the database once per kind for the question and its parts together. Each
// part's stored excerpt is cut around the dashboard URLs of r's deployment (BlockExcerpt).
//
// The parts are the rest of the ask's text beside its question, so the write that queues them
// is where it settles what the forms queue holds for the ask (RefsFormsOwed), after the parts'
// own delete from ask_block_refs, which owes that queue the ask (migration 20261117025910), and
// after the question's delete from refs (20261117025906). A write that queued the question's
// reconciliation before the parts settles it in the statement that ends the parts' index
// (ItemIndexing.SettlingForms); one that writes the parts alone - an answer, a resolution, a
// restoration, the block index of an owed ask - reconciles the question's own references after
// them, dated `at`, and settles it there (Replacement.SettlingForms). Either way the ask is left
// owing nothing once this build has indexed its whole text, and no write of it leaves the
// question's references to a build that read the ask with another grammar.
//
// An ask whose row carries an edited_at is planned as edited (ItemIndex.Edited), which is read
// from the row rather than from the index: an edit's own update of edited_at is queued and has
// not run when it plans, so the index it planned against shows the ask unedited. It matters at a
// first indexing alone, where it is the difference between parts made at the time of the edit and
// parts that record no making time, which is what an ask edited before the index first reached it
// has.
func PlanAskParts(index ItemIndex, r *Reader, ask model.Ask, indexed AskText, at time.Time) (ItemIndexing, error) {
	if ask.EditedAt != nil {
		index = index.Edited()
	}
	parts := AskParts(ask)
	return planAskParts(index, ask, parts, askPartsSum(parts), r, indexed, at)
}

// planAskParts is PlanAskParts over parts the caller has already read and summed, against index
// as the caller holds it: a repair of an owed index plans the parts it summed to find the index
// owed, and reads the ask's row without its edited_at.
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

// askPartsSource is the ask's parts as the core every item kind's blocks go through reads them
// (planItemBlocks): the parts in order, the sum its state row records for them, the maker each
// part records, the alignment that replaces an answer rather than rewording it, and the links
// each part's own text holds, read through r for the question and the options and, for the
// answer, through r for the answerer (askPartPairs). It is the one reading of an ask's blocks:
// every plan of them takes it, the owed repair's (planAskIfOwed) and a write's own
// (PlanAskParts) alike.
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

// planAskIfOwed is PlanItemIfOwed for an ask: it plans the index of the ask's parts when they
// are owed, which is when its state row is missing (a build older than the part index wrote the
// ask), owed (owed_at set by such a build's write, or by rebuild-refs), or indexed from other
// parts than the ask holds now, and the reconciliation of the question's own references with
// them, dated the time the ask was last written, which the repair queues after the parts
// (ItemRepair.Queue): so it settles the ask's row of the forms queue after the ask's whole text
// (Replacement.SettlingForms). The question's and the options' short ids resolve for the ask's
// author, whom its row records (NewReader), and the answer's for its answerer (askPartPairs).
// The caller holds the ask's owner.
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
	// The question's edges were read beside the parts' links when the ask's index was read
	// (ItemIndex.HeldRefs), so its reconciliation is planned against them with no read of its own.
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

// AskIDs is the part ids one read of an ask shows: the revision its parts have reached, the id
// of each of its options in the ask's order and the id of its answer. An option or an answer no
// current part stands for carries "", as every part of an ask the index has not reached does,
// whose revision is 0 as well.
type AskIDs struct {
	Revision int
	Options  []string
	Answer   string
}

// QueueAskPartIDs queues in b the read of the part ids of each of asks, in the order they were
// given, in one statement over the part rows PlanAskParts plans and ItemIndexing.Queue writes, and
// reads its rows into ids once the batch is closed. A reader shows them beside each option and the
// answer, so a reference to either can be written: `dispatch://<key>/ask/<id>#b-<part id>`, pinned
// to the ask's revision with `@v<N>`. The same ask may be given twice - two event payloads of one
// ask - and each is matched on its own.
//
// A part is matched to the option or the answer it stands for by what identifies it: its type
// and the identity hash of its own text (AskParts, which salts an answer's with its answerer),
// never by its place among the parts. Each stored part stands for one of them, so an ask
// holding one option twice gives its two parts' ids in order, as the index gave them
// (itemblocks.Align). An option or an answer no stored part stands for - the index is behind the
// ask's row, or the options are an event payload's and the ask has moved past them - carries no
// id rather than another part's; the revision the ask's parts have reached is still its own. An
// ask with no state row, which no build with the part index has written, carries no id and
// revision 0, so a read of an ask never depends on the index being current.
//
// ids holds one entry per ask; no ask queues nothing and leaves ids as it is, so a caller need not
// ask whether it has any.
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

// askRowIDs is the id of each ask, in the order the asks were given: the argument the part rows
// are read by, which lists the same ask twice when the caller did - two event payloads of one
// ask - since the statement matches each by id.
func askRowIDs(asks []*model.Ask) []string {
	askIDs := make([]string, 0, len(asks))
	for _, ask := range asks {
		askIDs = append(askIDs, ask.ID)
	}
	return askIDs
}

// askPartIDsOf fills ids with the part ids of each ask from the parts stored for it, matching
// them as QueueAskPartIDs describes: an ask with no stored parts carries no id and revision 0, and
// every ask carries one entry per option whatever the index holds.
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

// storedAskParts is one ask's indexed parts as scanAskPartRows reads them: the revision its parts
// have reached, and the id, the type and the identity hash of the text of each current part, in
// position order (AskParts' order: the question, then the options, then the answer the ask holds
// now).
type storedAskParts struct {
	revision         int
	ids, types, sums []string
}

// idsOf is the stored id of each of parts, "" where no stored part stands for one: a part is
// matched by its type and the identity hash of its text, and each stored part stands for one
// part, so an ask holding one option twice gives its two parts' ids in order, as the index gave
// them (itemblocks.Align).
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

// AskPartRowsStatement reads the indexed parts of each ask, one row per ask with a state row,
// with the parts of each as arrays in position order, as a comment's blocks are read; an ask
// whose state row holds no part yet reads as an empty list. One statement for the whole list
// (QueueAskPartIDs, and the Inbox's one read, which splices it in over the asks of its page).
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

// AskPartRows is AskPartRowsStatement's rows keyed by ask id, read one row at a time (Scan).
type AskPartRows map[string]storedAskParts

// Scan reads one row of AskPartRowsStatement into parts.
func (parts AskPartRows) Scan(row pgx.Row) error {
	var askID string
	var stored storedAskParts
	if err := row.Scan(&askID, &stored.revision, &stored.ids, &stored.types, &stored.sums); err != nil {
		return fmt.Errorf("scan ask parts: %w", err)
	}
	parts[askID] = stored
	return nil
}

// IDs is the part ids of each of asks from parts, as QueueAskPartIDs matches them.
func (parts AskPartRows) IDs(asks []*model.Ask) []AskIDs {
	ids := make([]AskIDs, len(asks))
	askPartIDsOf(asks, parts, ids)
	return ids
}

// scanAskPartRows reads the rows AskPartRowsStatement returns, keyed by ask id. The batch hands it
// rows that can already hold the statement's own error, which it wraps as it wraps a scan's.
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
