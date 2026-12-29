package docs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const decidedWordingEdits = `
	with decided as (
		select a.id,
			(select max(d.id) from events d
			 where d.type in ('ask.answered', 'ask.resolved') and d.payload->>'id' = a.id::text
				and (d.payload->>'quiet') is distinct from 'true') as decision
		from asks a
		where a.state in ('answered', 'resolved') and ($1::uuid[] is null or a.id = any($1::uuid[]))
	),
	first_edit as (
		select distinct on (d.id) d.id, e.payload->'previous' as wording
		from decided d
		join events e on e.type = 'ask.edited' and e.payload->>'id' = d.id::text and e.id > d.decision
		where not exists (
			select 1 from events o
			where o.type = 'ask.opened' and o.payload->>'id' = d.id::text and o.id > d.decision and o.id < e.id)
		order by d.id, e.id
	)`

const decidedWordingColumns = `
	f.wording->>'question', coalesce(f.wording->'options', a.options),
	coalesce((f.wording->>'multiple')::boolean, a.multiple), coalesce(f.wording->>'urgency', a.urgency)`

const decidedWordingDiffers = `
	a.id = f.id
	and f.wording ? 'question'
	and (a.question, a.options, a.multiple, a.urgency) is distinct from (` + decidedWordingColumns + `)`

const decidedWordingPlan = decidedWordingEdits + `
	select a.id::text, a.block_artifact_id::text, a.block_id, ` + decidedWordingColumns + `, a.answer::text, a.author
	from asks a join first_edit f on a.id = f.id
	where ` + decidedWordingDiffers + `
	order by a.id`

const decidedWordingRestore = decidedWordingEdits + `
	update asks a
	set (question, options, multiple, urgency) = (` + decidedWordingColumns + `)
	from first_edit f, unnest($1::uuid[], $2::text[]) as p (id, answer)
	where ` + decidedWordingDiffers + `
		and a.id = p.id and a.answer::text is not distinct from p.answer
	returning a.id::text`

var errDecidedWordingsMoved = errors.New("the decided asks to restore changed between their plan and their restoration")

type restoredWording struct {
	ask        string
	document   *string
	block      *string
	wording    model.AskEditPrevious
	answer     *model.AskAnswer
	answerText *string
	author     model.Actor
}

const decidedWordingRollbackTimeout = 5 * time.Second

// RestoreDecidedWordings gives every decided ask a task of an earlier release reworded its
// decided wording back (decidedWordingRestore): the previous wording of the first ask.edited after
// its latest ask.answered or ask.resolved, without an intervening ask.opened
// (decidedWordingEdits). It plans from events, through events_ask_payload_id, rather than running
// in a migration. It marks owed, in the same transaction as each ask, the settlement of its
// block's own document and of every document showing a copy of it (owedSettlementsOfRestored),
// which it arms once that commits; a copy is a block in another latest document version of the
// same owner without its own ask at that block ID (lockedCopiesOf). The own document's
// block still asks the rewording beside the decision, and its settlement writes the decided
// wording back into it (reconcileAskBlocks); a copy settled while its source's row held the
// rewording matched that wording and shows the decision on it, and its next settlement opens the
// block's own ask, as an answer or a resolution of a copy's source settles it. It logs each ask it
// restored after its transaction commits ("dispatch: restored a decided ask's wording", with the
// ask, artifact and restored question) and returns the counts of committed restores and copy
// marks. The leased job selects only rows still reworded and rechecks each in its transaction.
// A task of an earlier release can reword one again during a roll; the document's next
// settlement restores it in that same settlement (restoreDocumentDecidedWordings).
// Per ask it takes the owner lock before planning references and parts, then takes the copy
// lock and reads the owed documents, holding no ask's row. That is the same order as settlement
// and ask transitions. It restores the wording, writes the references and parts and marks the
// documents owed back to back, then commits. Its update restores exactly the ask it planned or
// rolls back (errDecidedWordingsMoved).
func (s *Service) RestoreDecidedWordings(ctx context.Context) (restored, copies int, err error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	rows, err := s.store.Pool.Query(ctx, decidedWordingEdits+`
		select a.id::text, a.issue_key, a.artifact_id::text from asks a join first_edit f on a.id = f.id
		where `+decidedWordingDiffers+` order by a.id`, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("list the decided asks still reworded: %w", err)
	}
	type candidate struct {
		id    string
		owner store.Owner
	}
	asks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var id string
		var issue, artifact *string
		if err := row.Scan(&id, &issue, &artifact); err != nil {
			return candidate{}, err
		}
		if issue != nil {
			return candidate{id, store.IssueOwner(*issue)}, nil
		}
		return candidate{id, store.ArtifactOwner(*artifact)}, nil
	})
	if err != nil {
		return 0, 0, fmt.Errorf("list the decided asks still reworded: %w", err)
	}
	for _, ask := range asks {
		n, marked, err := s.restoreDecidedWording(ctx, ask.id, ask.owner)
		if err != nil {
			return restored, copies, err
		}
		restored += n
		copies += marked
	}
	return restored, copies, nil
}

func (s *Service) restoreDecidedWording(ctx context.Context, id string, owner store.Owner) (restored, copies int, err error) {
	tx, err := s.store.Pool.Begin(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("begin restoring decided asks' wordings: %w", err)
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), decidedWordingRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollbackCtx)
	}()
	if err := store.LockOwner(ctx, tx, owner); err != nil {
		return 0, 0, fmt.Errorf("lock the owner of ask %s: %w", id, err)
	}
	queued, ledger := queueWrites(ctx, tx)
	wordings, err := s.restoreWordings(queued, tx, []string{id})
	if err != nil {
		return 0, 0, err
	}
	if len(wordings) == 0 {
		return 0, 0, nil
	}
	owed, copies, err := owedSettlementsOfRestored(queued, tx, wordings[0])
	if err != nil {
		return 0, 0, err
	}
	if err := ledger.writes.Send(ctx); err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("commit restoring decided asks' wordings: %w", err)
	}
	logRestoredWordings(s.logger, wordings)
	for _, document := range owed {
		s.scheduleSettle(document)
	}
	return 1, copies, nil
}

func owedSettlementsOfRestored(ctx context.Context, tx pgx.Tx, wording restoredWording) ([]string, int, error) {
	if wording.document == nil || wording.block == nil {
		return nil, 0, nil
	}
	owner, err := documentOwner(ctx, tx, *wording.document)
	if err != nil {
		return nil, 0, err
	}
	document := documentAsks{
		artifactID: *wording.document,
		owner:      owner,
		asks:       []model.Ask{{ID: wording.ask, BlockID: wording.block, BlockArtifactID: wording.document}},
	}
	copies, err := lockedCopiesOf(ctx, tx, nil, document)
	if err != nil {
		return nil, 0, err
	}
	owed := append(copies, document.artifactID)
	slices.Sort(owed)
	owed = slices.Compact(owed)
	if err := markSettlementPending(ctx, tx, owed, nil, false, true, nil, false); err != nil {
		return nil, 0, err
	}
	return owed, len(copies), nil
}

func planDocumentDecidedWordings(ctx context.Context, tx pgx.Tx, rows map[string]model.Ask) ([]restoredWording, error) {
	var decided []string
	for _, ask := range rows {
		if ask.State != "open" {
			decided = append(decided, ask.ID)
		}
	}
	if len(decided) == 0 {
		return nil, nil
	}
	return planRestoredWordings(ctx, tx, decided)
}

func restoringAsks(rows map[string]model.Ask, restored []restoredWording) []model.Ask {
	if len(restored) == 0 {
		return nil
	}
	byID := make(map[string]model.Ask, len(rows))
	for _, ask := range rows {
		byID[ask.ID] = ask
	}
	asks := make([]model.Ask, 0, len(restored))
	for _, wording := range restored {
		asks = append(asks, byID[wording.ask])
	}
	return asks
}

func (s *Service) restoreDocumentDecidedWordings(ctx context.Context, tx pgx.Tx, rows map[string]model.Ask, restored []restoredWording) error {
	if len(restored) == 0 {
		return nil
	}
	if err := s.writeRestoredWordings(ctx, tx, restored); err != nil {
		return err
	}
	blocks := make(map[string]string, len(rows))
	for blockID, ask := range rows {
		blocks[ask.ID] = blockID
	}
	for _, wording := range restored {
		blockID := blocks[wording.ask]
		ask := rows[blockID]
		ask.Question = wording.wording.Question
		ask.Options = wording.wording.Options
		ask.Multiple = wording.wording.Multiple
		ask.Urgency = wording.wording.Urgency
		rows[blockID] = ask
		if ask.BlockArtifactID != nil {
			recordAskBlock(ctx, tx, *ask.BlockArtifactID, ask)
		}
	}
	logRestoredWordings(s.logger, restored)
	return nil
}

func (s *Service) restoreWordings(ctx context.Context, tx pgx.Tx, ids []string) ([]restoredWording, error) {
	restored, err := planRestoredWordings(ctx, tx, ids)
	if err != nil || len(restored) == 0 {
		return nil, err
	}
	return restored, s.writeRestoredWordings(ctx, tx, restored)
}

func planRestoredWordings(ctx context.Context, tx pgx.Tx, ids []string) ([]restoredWording, error) {
	rows, err := tx.Query(ctx, decidedWordingPlan, ids)
	if err != nil {
		return nil, fmt.Errorf("read the decided asks' wordings to restore: %w", err)
	}
	restored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (restoredWording, error) {
		var wording restoredWording
		var options, author []byte
		if err := row.Scan(&wording.ask, &wording.document, &wording.block, &wording.wording.Question, &options,
			&wording.wording.Multiple, &wording.wording.Urgency, &wording.answerText, &author); err != nil {
			return restoredWording{}, err
		}
		if err := json.Unmarshal(options, &wording.wording.Options); err != nil {
			return restoredWording{}, fmt.Errorf("decode the options of ask %s: %w", wording.ask, err)
		}
		if err := json.Unmarshal(author, &wording.author); err != nil {
			return restoredWording{}, fmt.Errorf("decode the author of ask %s: %w", wording.ask, err)
		}
		if wording.answerText != nil {
			var decided model.AskAnswer
			if err := json.Unmarshal([]byte(*wording.answerText), &decided); err != nil {
				return restoredWording{}, fmt.Errorf("decode the answer of ask %s: %w", wording.ask, err)
			}
			wording.answer = &decided
		}
		return wording, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the decided asks' wordings to restore: %w", err)
	}
	return restored, nil
}

func (s *Service) writeRestoredWordings(ctx context.Context, tx pgx.Tx, restored []restoredWording) error {
	at, err := transactionNow(ctx, tx)
	if err != nil {
		return err
	}
	slices.SortFunc(restored, func(first, second restoredWording) int {
		return cmp.Compare(first.ask, second.ask)
	})
	planned := make([]string, 0, len(restored))
	answers := make([]*string, 0, len(restored))
	steps := make([]writequeue.Step, 0, 2*len(restored))
	for _, wording := range restored {
		planned = append(planned, wording.ask)
		answers = append(answers, wording.answerText)
		// The restored ask as the row leaves it: its restored wording, the answer the decision
		// was given on, which the restore leaves as it is, and the block a document holds it as,
		// which the plan read with the wording (decidedWordingPlan). Whether that document still
		// holds the block decides what each of the ask's own indexes reads of that text
		// (refs.AskIndexedText, refs.AskBlockHeld): a decided wording restored into a block
		// the document holds is the block's question, which the document indexes, so the ask
		// writes no reference of its own and only its answer's part pairs links; one whose block
		// a person took out of the document is read whole.
		ask := model.Ask{
			ID:              wording.ask,
			BlockID:         wording.block,
			BlockArtifactID: wording.document,
			Question:        wording.wording.Question,
			Options:         wording.wording.Options,
			Answer:          wording.answer,
		}
		held, err := refs.AskBlockHeld(ctx, tx, ask)
		if err != nil {
			return err
		}
		indexed := refs.AskIndexedText(ask, held)
		reader := refs.NewReader(ctx, tx, wording.author, "ask", wording.ask, s.origins)
		_, step, err := planAskReferences(ctx, tx, reader, ask, indexed)
		if err != nil {
			return fmt.Errorf("index the restored question of ask %s: %w", wording.ask, err)
		}
		steps = append(steps, step)
		indexing, _, err := planAskPartIndex(ctx, tx, reader, ask, indexed, at)
		if err != nil {
			return fmt.Errorf("index the parts of the restored ask %s: %w", wording.ask, err)
		}
		indexing = indexing.SettlingForms()
		steps = append(steps, func(b *store.WriteBatch) error {
			indexing.Queue(b)
			return nil
		})
	}
	return write(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("restore decided asks' wordings", decidedWordingRestore, planned, answers).Query(func(rows pgx.Rows) error {
			written, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return fmt.Errorf("restore decided asks' wordings: %w", err)
			}
			slices.Sort(written)
			if !slices.Equal(written, planned) {
				return fmt.Errorf("%w: planned %v, restored %v", errDecidedWordingsMoved, planned, written)
			}
			return nil
		})
		for _, step := range steps {
			if err := step(b); err != nil {
				return err
			}
		}
		return nil
	})
}

func logRestoredWordings(logger *slog.Logger, restored []restoredWording) {
	for _, wording := range restored {
		document := ""
		if wording.document != nil {
			document = *wording.document
		}
		logTo(logger).Info("dispatch: restored a decided ask's wording",
			"ask", wording.ask, "artifact", document, "question", wording.wording.Question)
	}
}
