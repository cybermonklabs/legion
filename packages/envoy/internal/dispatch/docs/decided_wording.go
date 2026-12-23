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

// decidedWordingEdits finds the wording a decided ask's decision was given on, where a task of an
// earlier release wrote a document's rewording into the row (LEGION-651): an answered or resolved
// ask with an ask.edited after its latest ask.answered or ask.resolved not marked quiet, and no
// ask.opened between, gets that edit's previous wording - the first such edit's - wherever its row
// asks something else (decidedWordingDiffers). An answer changed after the edit is a decision on
// the edited wording, so its ask is left as it is, as is a field an older event did not record. An
// ask.resolved marked quiet (model.AskEventPayload.Quiet) decides nothing: on a closed issue it is
// an earlier build's rewrite, at the delete or the restore of a document, of the resolution of an
// ask the close withdrew; no route of this build writes one. Taken for the latest decision, it
// would leave an edit written between the withdrawal and it before the decision, and the row would
// keep that edit's wording. Of the ask.answered and ask.resolved events, only such a rewrite
// carries the key, which is omitted when false, so every other one is distinct from 'true'. $1
// names the asks it may restore, through their primary key; null, it reads every decided ask.
// Either way it reads events through events_ask_payload_id (migration 0030); the condition on
// quiet filters the rows that index returns.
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

// decidedWordingProjects reads the projects whose copy lock the restoration of the asks $1 names
// takes (lockedCopiesOf), from what decidedWordingPlan reads with the same $1: the project of each
// project document holding the block of an ask the restoration restores, once each and in
// ProjectsInLockOrder's order, hashtext of the key and then the key.
const decidedWordingProjects = decidedWordingEdits + `
	select d.project_key
	from asks a join first_edit f on a.id = f.id join artifacts d on d.id = a.block_artifact_id
	where ` + decidedWordingDiffers + `
		and a.block_id is not null and d.issue_key is null and coalesce(d.project_key, '') <> ''
	group by d.project_key
	order by hashtext(d.project_key), d.project_key`

// decidedWordingRestore is the statement that gives each ask $1 names back its decided wording
// (decidedWordingEdits), returning the ids it restored. It is idempotent: a row it restored asks
// its first edit's previous wording, so it writes it no more.
//
// $2 is the answer the plan read for each of $1, in the same order, and a row whose answer is no
// longer that one is left alone. If a writer changes the answer without this transaction's
// owner lock, Postgres re-checks the row this update waited for against this statement's
// conditions alone: without the answer among them the restoration would go on, and
// the parts queued behind it would write the answer the plan read, which is no longer the ask's,
// and clear owed_at over it. A row the guard leaves alone is not returned, so the restoration is
// refused (errDecidedWordingsMoved) and rolls back.
const decidedWordingRestore = decidedWordingEdits + `
	update asks a
	set (question, options, multiple, urgency) = (` + decidedWordingColumns + `)
	from first_edit f, unnest($1::uuid[], $2::text[]) as p (id, answer)
	where ` + decidedWordingDiffers + `
		and a.id = p.id and a.answer::text is not distinct from p.answer
	returning a.id::text`

// errDecidedWordingsMoved refuses a restoration whose update restored other asks than its plan
// read: a decided ask's row or events changed in between, which only a writer holding no owner
// lock of the asks can do, for example a task of an earlier release during a rolling deploy. The
// ask's transaction rolls back; the leased runner retries, and the next settlement of the ask's
// document can restore it too (restoreDocumentDecidedWordings).
var errDecidedWordingsMoved = errors.New("the decided asks to restore changed between their plan and their restoration")

type restoredWording struct {
	ask      string
	document *string
	block    *string
	wording  model.AskEditPrevious
	// answer is the decision the restored wording was given on, which the restore leaves as it
	// is: the restored ask's parts are read with it beside the wording (restoreWordings).
	// answerText is that same answer as the row stores it, which the restore's update guards on
	// so a pod that changed it meanwhile refuses the restoration (decidedWordingRestore).
	answer     *model.AskAnswer
	answerText *string
	// author is the ask's author, whom the restored texts' short ids resolve for.
	author model.Actor
}

// decidedWordingRollbackTimeout bounds the rollback of a repair that did not commit, on a
// context of its own because the pass's may have ended.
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
	tx, err := s.store.Pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldKeys(keys...))
	if err != nil {
		return 0, 0, fmt.Errorf("begin restoring decided asks' wordings: %w", err)
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), decidedWordingRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollbackCtx)
	}()
	if err := store.LockOwner(ctx, tx, owner); err != nil {
		return 0, 0, fmt.Errorf("lock the owner of %s: %w", id, err)
	}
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

// restoreDocumentDecidedWordings runs the same restore for the decided asks loaded and locked
// for one document, before reconcileAskBlocks compares them with their blocks. It repairs
// changes by older processes during a roll. When a block still asks the reworded question,
// reconcileAskBlocks copies the decided wording back and logs
// "dispatch: wrote a decided ask's wording back into its block". It marks the restored asks'
// copies owed in the same way as copies of asks it retracts.
func (s *Service) restoreDocumentDecidedWordings(ctx context.Context, tx pgx.Tx, rows map[string]model.Ask) ([]model.Ask, error) {
	var decided []string
	blocks := map[string]string{}
	for blockID, ask := range rows {
		if ask.State != "open" {
			decided = append(decided, ask.ID)
			blocks[ask.ID] = blockID
		}
	}
	// decidedWordingPlan reads a null $1 as every decided ask, so an empty list never reaches it.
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

// restoreWordings gives the decided asks ids names, or every decided ask when ids is nil, their
// decided wording back, and indexes each restored ask again, as every write of an ask's question
// and options does: its own references (planAskReferences) and its parts (planAskPartIndex), the
// parts read from the plan's row - the restored wording with the answer the decision left on it.
// The parts are planned against what this transaction's own queued writes of the same ask leave,
// so a settlement that restores a wording and then settles the block reads the rows this plan
// queued. They are indexed at the time this restoration writes them, the change they record, and
// not at the time of the edit it undoes, which the restore leaves on the row (edited_at). No
// event carries the change, as none does for refs.RebuildAll's, so nothing counts what the
// restoration moved. Which asks it restores, their
// references and their parts are read and planned where it is called (decidedWordingPlan); the
// restoration, the references and the parts go through write, queued in that order, so an ask's
// parts are written after the update whose wording they hold. The restoration names the planned
// asks, with the answer each was read with, and refuses to have restored any other set
// (errDecidedWordingsMoved).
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
	// The parts are written in this transaction, so they are indexed at its time.
	at, err := transactionNow(ctx, tx)
	if err != nil {
		return nil, err
	}
	// The ids the restoration names and the answers it guards on go in one order, and the ids it
	// reports back are compared sorted, so the plan's order is sorted here rather than the ids
	// alone.
	slices.SortFunc(restored, func(first, second restoredWording) int {
		return cmp.Compare(first.ask, second.ask)
	})
	planned := make([]string, 0, len(restored))
	answers := make([]*string, 0, len(restored))
	steps := make([]WriteStep, 0, 2*len(restored))
	for _, wording := range restored {
		planned = append(planned, wording.ask)
		answers = append(answers, wording.answerText)
		// The question and the parts of the restored ask through one reader, which holds what
		// the database answered for the first of them and resolves their short ids for the ask's
		// author.
		reader := refs.NewReader(ctx, tx, wording.author, "ask", wording.ask, s.origins)
		_, step, err := planAskReferences(ctx, tx, reader, wording.ask, wording.wording.Question)
		if err != nil {
			return nil, fmt.Errorf("index the restored question of ask %s: %w", wording.ask, err)
		}
		steps = append(steps, step)
		// The restored ask's parts are its question, its restored options and the answer the
		// decision was given on, which the restore leaves on the row. Their write is queued
		// after the restore's, so the trigger that marks the ask's parts owed on that update has
		// already run when this index clears it, and after the question's, so the statement that
		// ends the parts' index settles the ask's row of the forms queue after both deletes
		// (refs.ItemIndexing.SettlingForms).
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

// logRestoredWordings logs each restored ask with its document and the question it asks again,
// and nothing of the wording it no longer asks, to logger, the restoring service's (logTo).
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
