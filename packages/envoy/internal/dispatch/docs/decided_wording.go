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

const decidedWordingProjects = decidedWordingEdits + `
	select d.project_key
	from asks a join first_edit f on a.id = f.id join artifacts d on d.id = a.block_artifact_id
	where ` + decidedWordingDiffers + `
		and a.block_id is not null and d.issue_key is null and coalesce(d.project_key, '') <> ''
	group by d.project_key
	order by hashtext(d.project_key), d.project_key`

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
// block's own document and of every document showing a copy of it (restoredSettlements), which
// it arms once that commits; a copy is a block in another latest document version of the same
// owner without its own ask at that block ID (lockedCopiesOf). The own document's block still asks
// the rewording beside the decision, and its settlement writes the decided wording back into it
// (reconcileAskBlocks); a copy settled while its source's row held the rewording matched that
// wording and shows the decision on it, and its next settlement opens the block's own ask, as an
// answer or a resolution of a copy's source settles it. It logs each ask it restored after its
// transaction commits ("dispatch: restored a decided ask's wording", with the ask, artifact and
// restored question) and returns the counts of committed restores and copy marks. The leased job
// selects only rows still reworded and rechecks each in its transaction. A task of an earlier
// release can reword one again during a roll; the document's next settlement restores it in that
// same settlement (restoreDocumentDecidedWordings).
//
// Each ask's attempt holds the ask's owner lock and then the copy locks of the projects whose
// documents it may mark (decidedWordingProjects), in their lock order, before its transaction
// begins (restoreDecidedWording), the order settlement and ask transitions take them in, so no
// transaction stays open while it waits for them; the transaction's own takes of them are granted
// at once. It restores the wording, writes the references and parts and marks the documents owed
// back to back, then commits. Its update restores exactly the ask it planned or the restoration is
// refused (errDecidedWordingsMoved). If the transaction finds a project its hold missed, it rolls
// back and reads fresh holds (store.ErrHoldStale). The mark of the comment lists replying to a
// restored ask's parts is a try (refs.ItemIndexing.Queue): where another transaction holds a
// list's watermark row the write phase is refused, the attempt rolls back, and the restoration
// waits for that row outside any transaction (store.Pool.WaitForRefusedTry) before it restores
// again. These retries have no attempt cap; only ctx ends them.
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
		n, marked, err := s.restoreDecidedWordingAgain(ctx, ask.id, ask.owner)
		if err != nil {
			return restored, copies, err
		}
		restored += n
		copies += marked
	}
	return restored, copies, nil
}

// restoreDecidedWordingAgain restores ask id, of owner, attempt after attempt: again after a hold a
// project of its documents missed (store.ErrHoldStale), and after waiting outside any transaction
// for a comment list's watermark row a refused try named (store.ErrRowsBusy).
func (s *Service) restoreDecidedWordingAgain(ctx context.Context, id string, owner store.Owner) (restored, copies int, err error) {
	for {
		if err := ctx.Err(); err != nil {
			return 0, 0, err
		}
		restored, copies, err := s.restoreDecidedWording(ctx, id, owner)
		if errors.Is(err, store.ErrRowsBusy) {
			refused, waitErr := s.store.Pool.WaitForRefusedTry(ctx, err)
			if waitErr != nil {
				return 0, 0, waitErr
			}
			if refused {
				continue
			}
		}
		if !errors.Is(err, store.ErrHoldStale) {
			return restored, copies, err
		}
	}
}

// restoreDecidedWording is one attempt of restoreDecidedWordingAgain, whose transaction it rolls
// back before it returns unless it committed. It holds owner's lock and the copy locks of the
// projects of the documents it may mark before the transaction begins.
func (s *Service) restoreDecidedWording(ctx context.Context, id string, owner store.Owner) (restored, copies int, err error) {
	held, err := decidedWordingCopyProjects(ctx, s.store.Pool, id)
	if err != nil {
		return 0, 0, err
	}
	keys := make([]store.AdvisoryKey, 0, len(held))
	for _, project := range held {
		keys = append(keys, ProjectCopiesKey(project))
	}
	tx, err := s.store.Pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldOwners(owner), store.HoldKeys(keys...))
	if err != nil {
		return 0, 0, fmt.Errorf("begin restoring decided asks' wordings: %w", err)
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), decidedWordingRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollbackCtx)
	}()
	queued, ledger := queueWrites(ctx, tx)
	defer ledger.Discard()
	wordings, err := s.restoreWordings(queued, tx, []string{id})
	if err != nil {
		return 0, 0, err
	}
	if len(wordings) == 0 {
		return 0, 0, nil
	}
	owed, copies, err := restoredSettlements(queued, tx, wordings, held)
	if err != nil {
		return 0, 0, err
	}
	if len(owed) > 0 {
		if err := markSettlementPending(queued, tx, owed, nil, false, true, nil, false); err != nil {
			return 0, 0, err
		}
	}
	if err := ledger.runQueue(ctx, nil); err != nil {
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

// decidedWordingCopyProjects reads, through q, the projects whose copy locks the restoration of ask
// id takes (decidedWordingProjects), in their lock order.
func decidedWordingCopyProjects(ctx context.Context, q store.Queryer, id string) ([]string, error) {
	rows, err := q.Query(ctx, decidedWordingProjects, []string{id})
	if err != nil {
		return nil, fmt.Errorf("read the projects of the decided asks to restore: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the projects of the decided asks to restore: %w", err)
	}
	return projects, nil
}

// restoredSettlements is the documents a restoration leaves owed - each restored block ask's own
// document and every document showing a copy of one of them - under their projects' copy locks
// (lockedCopiesOf), and how many are copies. held is the projects whose copy locks the restoration
// held before its transaction began; a project of the documents that held does not name answers
// store.ErrHoldStale, for the hold to be read and taken again, so no take of a copy lock here waits.
func restoredSettlements(ctx context.Context, tx pgx.Tx, restored []restoredWording, held []string) ([]string, int, error) {
	var documents []documentAsks
	index := map[string]int{}
	for _, wording := range restored {
		if wording.document == nil || wording.block == nil {
			continue
		}
		at, found := index[*wording.document]
		if !found {
			owner, err := documentOwner(ctx, tx, *wording.document)
			if err != nil {
				return nil, 0, err
			}
			at = len(documents)
			index[*wording.document] = at
			documents = append(documents, documentAsks{artifactID: *wording.document, owner: owner})
		}
		documents[at].asks = append(documents[at].asks, model.Ask{ID: wording.ask, BlockID: wording.block, BlockArtifactID: wording.document})
	}
	for _, project := range copyProjects(documents) {
		if project != "" && !slices.Contains(held, project) {
			return nil, 0, fmt.Errorf("%w: project %s's copy lock was not held before the restoration began", store.ErrHoldStale, project)
		}
	}
	copies, err := lockedCopiesOf(ctx, tx, nil, documents...)
	if err != nil {
		return nil, 0, err
	}
	owed := slices.Clone(copies)
	for _, document := range documents {
		owed = append(owed, document.artifactID)
	}
	slices.Sort(owed)
	return slices.Compact(owed), len(copies), nil
}

func (s *Service) restoreDocumentDecidedWordings(ctx context.Context, tx pgx.Tx, rows map[string]model.Ask) ([]model.Ask, error) {
	var decided []string
	blocks := map[string]string{}
	for blockID, ask := range rows {
		if ask.State != "open" {
			decided = append(decided, ask.ID)
			blocks[ask.ID] = blockID
		}
	}
	if len(decided) == 0 {
		return nil, nil
	}
	restored, err := s.restoreWordings(ctx, tx, decided)
	if err != nil {
		return nil, err
	}
	asks := make([]model.Ask, 0, len(restored))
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
		asks = append(asks, ask)
	}
	logRestoredWordings(s.logger, restored)
	return asks, nil
}

func (s *Service) restoreWordings(ctx context.Context, tx pgx.Tx, ids []string) ([]restoredWording, error) {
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
	if len(restored) == 0 {
		return nil, nil
	}
	at, err := transactionNow(ctx, tx)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(restored, func(first, second restoredWording) int {
		return cmp.Compare(first.ask, second.ask)
	})
	planned := make([]string, 0, len(restored))
	answers := make([]*string, 0, len(restored))
	steps := make([]WriteStep, 0, 2*len(restored))
	for _, wording := range restored {
		planned = append(planned, wording.ask)
		answers = append(answers, wording.answerText)
		reader := refs.NewReader(ctx, tx, wording.author, "ask", wording.ask, s.origins)
		_, step, err := planAskReferences(ctx, tx, reader, wording.ask, wording.wording.Question)
		if err != nil {
			return nil, fmt.Errorf("index the restored question of ask %s: %w", wording.ask, err)
		}
		steps = append(steps, step)
		ask := model.Ask{
			ID:       wording.ask,
			Question: wording.wording.Question,
			Options:  wording.wording.Options,
			Answer:   wording.answer,
		}
		indexing, _, err := planAskPartIndex(ctx, tx, reader, ask, at)
		if err != nil {
			return nil, fmt.Errorf("index the parts of the restored ask %s: %w", wording.ask, err)
		}
		indexing = indexing.SettlingForms()
		steps = append(steps, func(b *store.WriteBatch) error {
			indexing.Queue(b)
			return nil
		})
	}
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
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
	}); err != nil {
		return nil, err
	}
	return restored, nil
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
