package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// kept for one release: decisions-step
var DecisionStepActor = model.Actor{Kind: "system", ID: "dispatch-decisions-step"}

// kept for one release: decisions-step
type DecisionIssue struct {
	Issue                                       string
	Restored                                    []RestoredAsk
	Declined                                    []DeclinedAsk
	Decisions, Readings, Dropped, Removed, Left int
	Retired                                     bool
	SpecVersion, DecisionsVersion               int
	OtherVersions                               int
	SpecApproval                                string
	Superseded                                  []DecisionSupersededApproval
	Rebuilt                                     []RebuiltDocument
}

// kept for one release: decisions-step
type RebuiltDocument struct {
	Artifact                         string
	RemovedUpdates, RemovedSnapshots int64
	Head                             int64
	ReplacedHistoryClients           int
}

// kept for one release: decisions-step
type RestoredAsk struct {
	Ask, Shape, From, To, Read string
	NewID                      bool
}

const (
	restoreReadNoPerson  = "no_person"
	restoreReadNeverHeld = "never_held"
	restoreReadNoAuthors = "no_authors"
)

// kept for one release: decisions-step
type DeclinedAsk struct {
	Ask, Person string
	Version     int
}

// kept for one release: decisions-step
type DecisionSupersededApproval struct {
	Document string
	Approval model.SupersededApproval
	Asks     []string
	Nodes    []string
}

// kept for one release: decisions-step
func (approval *DecisionSupersededApproval) CarriesVersionText() string {
	if approval.Approval.CarriesVersion == nil {
		return "null"
	}
	return strconv.Itoa(*approval.Approval.CarriesVersion)
}

// kept for one release: decisions-step
type issueDocument struct {
	id, refKey, address, name string
}

// kept for one release: decisions-step
func readIssueDocument(ctx context.Context, tx pgx.Tx, query string, args ...any) (issueDocument, bool, error) {
	document, err := scanIssueDocument(tx.QueryRow(ctx, query, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return issueDocument{}, false, nil
	}
	if err != nil {
		return issueDocument{}, false, err
	}
	return document, true, nil
}

// kept for one release: decisions-step
func scanIssueDocument(row pgx.Row) (issueDocument, error) {
	var document issueDocument
	var issueKey, session *string
	var project, slug, kind string
	var primary bool
	if err := row.Scan(&document.id, &document.refKey, &issueKey, &project, &session, &slug, &kind, &primary, &document.name); err != nil {
		return issueDocument{}, err
	}
	document.address = refs.ArtifactRef(issueKey, project, session, slug, kind, primary)
	return document, nil
}

// kept for one release: decisions-step
const issueDocumentColumns = `a.id::text, a.ref_key, a.issue_key, coalesce(a.project_key, ''), a.session_id, a.slug, a.kind, a.is_primary, a.name`

// kept for one release: decisions-step
type restoredBlock struct {
	work     graphcensus.RestoreWork
	row      model.Ask
	rowless  bool
	joins    bool
	id       string
	from     string
	moved    *pmdoc.Node
	indexed  string
	held     *pmdoc.Node
	shaped   []string
	readings []*pmdoc.Node
	read     string
	shape    restoredShape
}

// kept for one release: decisions-step
type declinedAsk struct {
	ask, person string
	version     int
	at          time.Time
	event       int64
}

// kept for one release: decisions-step
func (r *restoredBlock) address(spec issueDocument) string {
	return refs.BlockAddress(spec.refKey, r.id)
}

// kept for one release: decisions-step
type sectionFate int

// kept for one release: decisions-step
const (
	fateUntouched sectionFate = iota
	fateDecision
	fateReading
	fateDropped
	fateRemovedAsk
	fateLeft
)

// kept for one release: decisions-step
type convertedSection struct {
	section     decisionSection
	fate        sectionFate
	ask         string
	decision    *pmdoc.Node
	decisionID  string
	reading     *pmdoc.Node
	author      model.Actor
	keep        *sectionKeep
	links       []string
	askDocument issueDocument
	askBlock    string
}

// kept for one release: decisions-step
type sectionKeep struct {
	keptBy  string
	keeper  model.Actor
	keptAt  time.Time
	matches bool
}

// kept for one release: decisions-step
type issueRestore struct {
	service           *Service
	tx                pgx.Tx
	issue             string
	convert           bool
	at                time.Time
	spec              issueDocument
	decisions         *issueDocument
	decisionsTree     *pmdoc.Node
	preliminary       func() error
	rows              map[string]model.Ask
	answered          map[string]bool
	specBlocks        map[string]bool
	documents         map[string]issueDocument
	askBlocks         map[string]map[string]string
	deleted           map[string]bool
	restores          []*restoredBlock
	declined          []*declinedAsk
	removed           map[string]bool
	roomRemovals      map[string]string
	present           map[string]*presentEdits
	sections          []*convertedSection
	sectionsLeft      int
	decisionsHoldAsks bool
	decisionsDropped  map[string]bool
	indexedVersion    int
	indexedBlocks     map[string]refs.BlockChange
	pointerLine       string
	headingAdded      bool
	shapedAdded       map[string]map[string][]string
	readingsWritten   map[string]map[string]bool
	result            *DecisionIssue
}

// kept for one release: decisions-step
type presentEdits struct {
	shaped   map[string][]string
	readings map[string][]*pmdoc.Node
}

// kept for one release: decisions-step
func (r *issueRestore) presentIn(document string) *presentEdits {
	edits := r.present[document]
	if edits == nil {
		edits = &presentEdits{shaped: map[string][]string{}, readings: map[string][]*pmdoc.Node{}}
		r.present[document] = edits
	}
	return edits
}

// kept for one release: decisions-step
var errBlockIndexOwed = errors.New("docs: a document of the issue owes its block index, so the decisions step leaves the issue for a later pass")

// kept for one release: decisions-step
func (s *Service) restoreIssueDecisions(ctx context.Context, tx pgx.Tx, issue string, work []graphcensus.RestoreWork, convert bool) (DecisionIssue, error) {
	result := DecisionIssue{Issue: issue}
	ctx = withOwnerVerified(ctx)
	r := &issueRestore{
		service: s, tx: tx, issue: issue, convert: convert, result: &result, present: map[string]*presentEdits{},
		shapedAdded: map[string]map[string][]string{}, readingsWritten: map[string]map[string]bool{},
	}
	if err := tx.QueryRow(ctx, `select now()`).Scan(&r.at); err != nil {
		return result, fmt.Errorf("read the time of the restore of %s: %w", issue, err)
	}
	spec, found, err := readIssueDocument(ctx, tx, `
		select `+issueDocumentColumns+` from artifacts a
		where a.issue_key = $1 and a.is_primary and a.kind = 'doc' and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
	`, issue)
	if err != nil {
		return result, fmt.Errorf("read the spec of %s: %w", issue, err)
	}
	if !found {
		return result, fmt.Errorf("issue %s holds no spec to restore its answered asks to", issue)
	}
	r.spec = spec
	if _, _, err := lockArtifactOwner(ctx, tx, spec.id); err != nil {
		return result, err
	}
	decisions, found, err := readIssueDocument(ctx, tx, `select `+issueDocumentColumns+` `+refs.DecisionsDocumentOf("$1", false), issue)
	if err != nil {
		return result, fmt.Errorf("read the decisions document of %s: %w", issue, err)
	}
	var prior *documentRetirement
	if found {
		retired, err := documentRetired(ctx, tx, decisions.id)
		if err != nil {
			return result, err
		}
		if retired {
			cleared, err := clearRetirement(ctx, tx, decisions.id)
			if err != nil {
				return result, fmt.Errorf("clear the retirement of the decisions document of %s: %w", issue, err)
			}
			prior = &cleared
		}
		r.decisions = &decisions
	}
	var unretired *string
	if prior != nil {
		unretired = &r.decisions.id
	}
	var owing string
	if err := tx.QueryRow(ctx, `
		select coalesce((select a.ref_key from artifacts a
		                 join document_block_versions owed on owed.artifact_id = a.id and owed.version is null
		                 where a.issue_key = $1 and a.kind = 'doc' and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
		                   and a.id is distinct from $2::uuid
		                 order by a.created_at, a.id limit 1), '')
	`, issue, unretired).Scan(&owing); err != nil {
		return result, fmt.Errorf("read whether the documents of %s owe their block index: %w", issue, err)
	}
	if owing != "" {
		return result, fmt.Errorf("%w: %s owes its block index", errBlockIndexOwed, owing)
	}
	if err := r.readState(ctx, prior != nil); err != nil {
		return result, err
	}
	if r.decisions != nil {
		if err := r.holdDecisionsRoomRemovals(ctx); err != nil {
			return result, err
		}
	}
	if err := r.planRestores(ctx, work); err != nil {
		return result, err
	}
	prepared, err := r.prepareRooms(ctx)
	if err != nil {
		return result, err
	}
	if r.preliminary != nil {
		if err := r.preliminary(); err != nil {
			return result, fmt.Errorf("settle rollback edits of the decisions document of %s: %w", issue, err)
		}
	}
	specApproval, err := newestApproval(ctx, tx, spec.id)
	if err != nil {
		return result, err
	}
	var decisionsApproval *model.SupersededApproval
	if r.decisions != nil {
		if decisionsApproval, err = standingApproval(ctx, tx, r.decisions.id); err != nil {
			return result, err
		}
	}
	if prepared != nil {
		r.restores, r.present, r.sections = prepared.restores, prepared.present, prepared.sections
		r.sectionsLeft, r.decisionsDropped = prepared.sectionsLeft, prepared.decisionsDropped
		r.indexedBlocks, r.indexedVersion = prepared.indexedBlocks, prepared.indexedVersion
		*r.result = *prepared.result
	}
	if err := r.moveRows(ctx); err != nil {
		return result, err
	}
	var cause int64 = graphstore.NoEvent
	if r.decisions != nil {
		event, err := r.writeDecisionsDocument(ctx)
		if err != nil {
			return result, err
		}
		cause = event
	}
	if event, err := r.writeSpec(ctx); err != nil {
		return result, err
	} else if event != graphstore.NoEvent {
		cause = event
	}
	if err := r.writePresentDocuments(ctx); err != nil {
		return result, err
	}
	if err := r.refuseUnwrittenReadings(); err != nil {
		return result, err
	}
	if err := r.writeFacts(ctx, cause); err != nil {
		return result, err
	}
	if err := r.reportApprovals(ctx, specApproval, decisionsApproval); err != nil {
		return result, err
	}
	if r.convert && r.decisions != nil && r.sectionsLeft == 0 && !r.decisionsHoldAsks {
		retirement, err := retireDocument(ctx, tx, r.decisions.id, DecisionStepActor,
			"The decisions step converted every section of the issue's decisions document into the spec's decisions and readings, and moved every ask block it held into the spec.", prior)
		if err != nil {
			return result, err
		}
		eventSink(ctx)(retirement.Event)
		if retirement.SupersededApproval != nil {
			result.Superseded = append(result.Superseded, DecisionSupersededApproval{
				Document: r.decisions.address, Approval: *retirement.SupersededApproval,
			})
		}
		result.Retired = true
	} else if prior != nil {
		if err := prior.putBack(ctx, tx, r.decisions.id); err != nil {
			return result, fmt.Errorf("put back the retirement of the decisions document of %s: %w", issue, err)
		}
	}
	return result, nil
}

// kept for one release: decisions-step
func (r *issueRestore) readState(ctx context.Context, settleDecisions bool) error {
	rows, err := r.tx.Query(ctx, `
		select `+AskColumns+` from asks a
		where a.issue_key = $1 and a.kind = 'question'
		order by a.id
		for no key update
	`, r.issue)
	if err != nil {
		return fmt.Errorf("read the asks of %s: %w", r.issue, err)
	}
	r.rows = map[string]model.Ask{}
	for rows.Next() {
		ask, err := ScanAsk(rows)
		if err != nil {
			rows.Close()
			return fmt.Errorf("read an ask of %s: %w", r.issue, err)
		}
		r.rows[ask.ID] = ask
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the asks of %s: %w", r.issue, err)
	}
	if settleDecisions {
		if err := r.service.JoinWrite(ctx, r.decisions.id); err != nil {
			return err
		}
		var finish func() error
		written, err := r.service.snapshotVersionWithApproval(ctx, r.decisions.id, DecisionStepActor, true, decisionStepCases{}, &finish)
		if err != nil {
			return fmt.Errorf("settle rollback edits of the decisions document of %s: %w", r.issue, err)
		}
		if !written.Wrote {
			if err := r.indexHeldVersion(ctx, *r.decisions, written); err != nil {
				return err
			}
		} else {
			r.result.DecisionsVersion = written.Version.Number
			r.preliminary = func() error {
				if finish != nil {
					if err := finish(); err != nil {
						return err
					}
				}
				_, err := r.recordVersionEvent(ctx, *r.decisions, written)
				return err
			}
		}
	}
	removed, err := r.tx.Query(ctx, `
		select k.id::text from asks k
		where k.issue_key = $1 and k.kind = 'question' and `+graphcensus.RemovedByAPerson, r.issue)
	if err != nil {
		return fmt.Errorf("read the asks a person removed of %s: %w", r.issue, err)
	}
	removedIDs, err := pgx.CollectRows(removed, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the asks a person removed of %s: %w", r.issue, err)
	}
	r.removed = make(map[string]bool, len(removedIDs))
	for _, id := range removedIDs {
		r.removed[id] = true
	}
	var answeredRows []string
	for id, ask := range r.rows {
		if ask.State == asks.StateAnswered {
			answeredRows = append(answeredRows, id)
		}
	}
	nodes, err := askAnswers(ctx, r.tx, answeredRows)
	if err != nil {
		return err
	}
	r.answered = map[string]bool{}
	for id, answer := range nodes {
		r.answered[id] = answer.answered
	}
	documents, err := r.tx.Query(ctx, `
		select `+issueDocumentColumns+` from artifacts a
		where a.issue_key = $1 and a.kind = 'doc'
		  and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
		  and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
		order by a.created_at, a.id
	`, r.issue)
	if err != nil {
		return fmt.Errorf("read the documents of %s: %w", r.issue, err)
	}
	r.documents = map[string]issueDocument{}
	for documents.Next() {
		document, err := scanIssueDocument(documents)
		if err != nil {
			documents.Close()
			return fmt.Errorf("read a document of %s: %w", r.issue, err)
		}
		r.documents[document.id] = document
	}
	documents.Close()
	if err := documents.Err(); err != nil {
		return fmt.Errorf("read the documents of %s: %w", r.issue, err)
	}
	deleted, err := r.tx.Query(ctx, `
		select a.id::text from artifacts a join artifact_deletions d on d.artifact_id = a.id
		where a.issue_key = $1 and a.kind = 'doc' and d.deleted_at is not null and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
	`, r.issue)
	if err != nil {
		return fmt.Errorf("read the deleted documents of %s: %w", r.issue, err)
	}
	deletedIDs, err := pgx.CollectRows(deleted, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the deleted documents of %s: %w", r.issue, err)
	}
	r.deleted = make(map[string]bool, len(deletedIDs))
	for _, id := range deletedIDs {
		r.deleted[id] = true
	}
	blocks, err := r.tx.Query(ctx, `
		select b.artifact_id::text, b.block_id, b.type from document_blocks b
		join artifacts a on a.id = b.artifact_id
		where a.issue_key = $1 and a.kind = 'doc'
		  and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null)
		  and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id) and (b.artifact_id = $2::uuid or b.type = any($3::text[]))
	`, r.issue, r.spec.id, pmdoc.WaitingTypes())
	if err != nil {
		return fmt.Errorf("read the blocks of the documents of %s: %w", r.issue, err)
	}
	r.specBlocks, r.askBlocks = map[string]bool{}, map[string]map[string]string{}
	for blocks.Next() {
		var artifact, id, typ string
		if err := blocks.Scan(&artifact, &id, &typ); err != nil {
			blocks.Close()
			return fmt.Errorf("read a block of the documents of %s: %w", r.issue, err)
		}
		if artifact == r.spec.id {
			r.specBlocks[id] = true
		}
		if pmdoc.TypeWaitsOnPerson(typ) {
			if r.askBlocks[artifact] == nil {
				r.askBlocks[artifact] = map[string]string{}
			}
			r.askBlocks[artifact][id] = typ
		}
	}
	blocks.Close()
	return blocks.Err()
}

// kept for one release: decisions-step
func (r *issueRestore) holdDecisionsRoomRemovals(ctx context.Context) error {
	var live *pmdoc.Node
	err := r.service.applyLive(ctx, r.decisions.id, DecisionStepActor, func(_ *crdt.Doc, current pmdoc.ValidDocument, _ func(func(*crdt.Transaction))) error {
		live = current.Node()
		return nil
	})
	if err != nil && !errors.Is(err, websocket.ErrNoChanges) {
		return err
	}
	r.decisionsTree = live
	authors, err := r.service.pendingRoomAuthors(ctx, r.tx, r.decisions.id, joinedLiveWrite(ctx, r.decisions.id))
	if err != nil {
		return err
	}
	if err := holdRoomRemovals(ctx, r.tx, r.decisions.id, live, authors); err != nil {
		return err
	}
	r.roomRemovals = map[string]string{}
	ledger := ledgerFrom(ctx)
	if ledger == nil {
		return nil
	}
	for ask, removal := range ledger.removals[r.decisions.id] {
		if !r.removed[ask] {
			r.roomRemovals[ask] = removal.person
			r.removed[ask] = true
		}
	}
	return nil
}

func (r *issueRestore) prepareRooms(ctx context.Context) (*issueRestore, error) {
	var planned *issueRestore
	if r.decisions != nil {
		if r.decisionsTree == nil {
			return nil, fmt.Errorf("the decisions document of %s is outside the Proof schema, so the decisions step cannot read its sections", r.issue)
		}
		projection := *r
		projectedResult := *r.result
		projection.result = &projectedResult
		projection.rows = maps.Clone(r.rows)
		projection.present = map[string]*presentEdits{}
		projection.restores = make([]*restoredBlock, len(r.restores))
		for index, restore := range r.restores {
			copied := *restore
			copied.shaped, copied.readings = slices.Clone(restore.shaped), slices.Clone(restore.readings)
			projection.restores[index] = &copied
			if !restore.rowless {
				row := restore.row
				row.BlockID, row.BlockArtifactID = new(restore.id), new(r.spec.id)
				projection.rows[row.ID] = row
			}
		}
		var err error
		if projection.decisionsDropped, err = projection.planSections(ctx, r.decisionsTree); err != nil {
			return nil, err
		}
		planned = &projection
	}
	selected := []string{r.spec.id}
	if planned != nil {
		for _, id := range slices.Sorted(maps.Keys(planned.present)) {
			if id != r.spec.id && id != r.decisions.id {
				if _, found := r.documents[id]; !found {
					return nil, fmt.Errorf("the decisions step selected a document outside issue %s: %s", r.issue, id)
				}
				selected = append(selected, id)
			}
		}
	}
	for _, id := range selected {
		if err := r.service.JoinWrite(ctx, id); err != nil {
			return nil, err
		}
	}
	for _, id := range selected {
		if _, _, err := headUnderDocumentLock(ctx, r.tx, id); err != nil {
			return nil, err
		}
	}
	return planned, nil
}

// kept for one release: decisions-step
func (r *issueRestore) moveRows(ctx context.Context) error {
	for _, restore := range r.restores {
		if restore.rowless || *restore.row.BlockID == restore.id && *restore.row.BlockArtifactID == r.spec.id {
			continue
		}
		if _, err := r.tx.Exec(ctx, `update asks set block_id = $2, block_artifact_id = $3::uuid where id = $1::uuid`,
			restore.row.ID, restore.id, r.spec.id); err != nil {
			return fmt.Errorf("point ask %s at its block in the spec of %s: %w", restore.row.ID, r.issue, err)
		}
		restore.row.BlockID, restore.row.BlockArtifactID = new(restore.id), new(r.spec.id)
		r.rows[restore.row.ID] = restore.row
	}
	return nil
}

// kept for one release: decisions-step
func (r *issueRestore) writeVersion(ctx context.Context, document issueDocument, number *int, settles bool) (int64, error) {
	var written VersionResult
	var err error
	if settles {
		written, err = r.service.SettleVersion(ctx, document.id, DecisionStepActor)
	} else {
		written, err = r.service.snapshotVersion(ctx, document.id, DecisionStepActor, false, r.stepCasesFor(document.id))
	}
	if err != nil {
		return graphstore.NoEvent, err
	}
	if !written.Wrote {
		if settles {
			return graphstore.NoEvent, r.indexHeldVersion(ctx, document, written)
		}
		return graphstore.NoEvent, nil
	}
	*number = written.Version.Number
	return r.recordVersionEvent(ctx, document, written)
}

func (r *issueRestore) recordVersionEvent(ctx context.Context, document issueDocument, written VersionResult) (int64, error) {
	event, err := r.service.events.Append(ctx, r.tx, model.Event{
		IssueKey: new(r.issue), Type: "artifact.version", Actor: DecisionStepActor,
		Payload: ArtifactVersionEventPayload(document.id, document.name, written.Version, nil, written.Changes),
	})
	if err != nil {
		return graphstore.NoEvent, fmt.Errorf("append the version event of %s: %w", document.address, err)
	}
	if err := refs.Stamp(ctx, r.tx, "artifact", document.id, event.ID); err != nil {
		return graphstore.NoEvent, err
	}
	if err := graphstore.Caused(ctx, r.tx, written.Blocks, event.ID); err != nil {
		return graphstore.NoEvent, err
	}
	eventSink(ctx)(event)
	return event.ID, nil
}

// kept for one release: decisions-step
func (r *issueRestore) indexHeldVersion(ctx context.Context, document issueDocument, written VersionResult) error {
	var owed bool
	if err := r.tx.QueryRow(ctx, `
		select exists (select 1 from document_block_versions b
		               where b.artifact_id = $1 and (`+owedBlockIndexCondition+`))
	`, document.id, r.service.markingRule).Scan(&owed); err != nil {
		return fmt.Errorf("read whether %s owes its block index: %w", document.address, err)
	}
	if !owed {
		return nil
	}
	held := written.held
	published, err := r.service.indexStoredVersion(ctx, r.tx, artifactOwner{IssueKey: &r.issue}, document.id,
		written.Version.Number, written.Version.CreatedAt, held.markdown, offsetBlocks(held.offsets), held.tree)
	if err != nil {
		return fmt.Errorf("index version %d of %s: %w", written.Version.Number, document.address, err)
	}
	if published.ID != 0 {
		eventSink(ctx)(published)
	}
	return nil
}

// kept for one release: decisions-step
func (r *issueRestore) stepCasesFor(document string) decisionStepCases {
	steps := decisionStepCases{restore: true, conversion: r.convert, shaped: r.shapedAdded[document]}
	if document != r.spec.id {
		return steps
	}
	steps.restored, steps.decisions, steps.headingAdded = map[string]bool{}, map[string]bool{}, r.headingAdded
	steps.restoredShaped = map[string]restoredShape{}
	for _, restore := range r.restores {
		if !restore.joins {
			steps.restored[restore.id] = true
			steps.restoredShaped[restore.id] = restore.shape
		}
	}
	for _, converted := range r.sections {
		if converted.fate == fateDecision {
			steps.decisions[converted.decisionID] = true
		}
	}
	if r.pointerLine != "" {
		steps.pointerLines = []string{r.pointerLine}
	}
	return steps
}

// kept for one release: decisions-step
func (r *issueRestore) writeFacts(ctx context.Context, cause int64) error {
	var nodes []graphstore.Node
	var tuples []graphstore.Tuple
	var claims []graphstore.Claim
	moved := func(from, to string) {
		tuples = append(tuples, graphstore.Tuple{
			FromKind: refs.BlockNodeKind, FromID: from, Kind: graphstore.TupleMovedTo,
			ToKind: refs.BlockNodeKind, ToID: to, At: r.at, Who: DecisionStepActor, SourceEvent: cause, Asserted: true,
		})
	}
	people := map[string]bool{}
	person := func(login string, at time.Time, event int64) {
		if !people[login] {
			people[login] = true
			nodes = append(nodes, graphstore.PersonNode(login, DecisionStepActor, at, event))
		}
	}
	for _, declined := range r.declined {
		person(declined.person, declined.at, declined.event)
		tuples = append(tuples, graphstore.Tuple{
			FromKind: graphstore.KindAsk, FromID: declined.ask, Kind: graphstore.TupleRemovedBy,
			ToKind: graphstore.KindPerson, ToID: declined.person,
			At: declined.at, Who: DecisionStepActor, SourceEvent: declined.event, Asserted: true,
		})
	}
	for _, restore := range r.restores {
		if restore.from == "" {
			continue
		}
		moved(restore.from, restore.address(r.spec))
		if restore.work.Shape == graphcensus.RestoreMoves && !restore.rowless {
			places, err := graphstore.ReadAskPlaces(ctx, r.tx, &r.spec.id, nil, &r.spec.id)
			if err != nil {
				return err
			}
			claims = append(claims, graphstore.AskClaims(restore.row.ID, places, DecisionStepActor, r.at, cause)...)
		}
	}
	type keepRow struct {
		block, sum, keptBy string
		keptAt             time.Time
	}
	var keepRows []keepRow
	for _, converted := range r.sections {
		heading := refs.BlockAddress(r.decisions.refKey, converted.section.headingID())
		switch converted.fate {
		case fateDecision:
			address := refs.BlockAddress(r.spec.refKey, converted.decisionID)
			moved(heading, address)
			if converted.keep == nil || converted.keep.keptBy == "" {
				continue
			}
			words, err := refs.DecisionWords(converted.decision)
			if err != nil {
				return err
			}
			sum := decisionread.TextSum(words)
			login := model.CanonicalLogin(converted.keep.keptBy)
			keeper := converted.keep.keeper
			person(login, r.at, cause)
			tuples = append(tuples, graphstore.Tuple{
				FromKind: refs.BlockNodeKind, FromID: address, Kind: refs.TupleKeptBy,
				ToKind: graphstore.KindPerson, ToID: login, At: converted.keep.keptAt, Who: keeper, SourceEvent: cause, Asserted: true,
			})
			keptSum := converted.keep.sumOr(sum)
			if converted.keep.matches {
				tuples = append(tuples, graphstore.Tuple{
					FromKind: refs.BlockNodeKind, FromID: address, Kind: refs.ValueKeptTextSum,
					ToKind: graphstore.KindValue, ToID: sum, At: converted.keep.keptAt, Who: keeper, SourceEvent: cause, Asserted: true,
				})
			}
			keepRows = append(keepRows, keepRow{block: converted.decisionID, sum: keptSum, keptBy: login, keptAt: converted.keep.keptAt})
		case fateReading, fateDropped:
			moved(heading, refs.BlockAddress(converted.askDocument.refKey, converted.askBlock))
		case fateRemovedAsk:
			tuples = append(tuples, graphstore.Tuple{
				FromKind: refs.BlockNodeKind, FromID: heading, Kind: graphstore.TupleMovedTo,
				ToKind: graphstore.KindAsk, ToID: converted.ask, At: r.at, Who: DecisionStepActor, SourceEvent: cause, Asserted: true,
			})
		}
	}
	if len(nodes)+len(tuples)+len(claims) > 0 {
		arms, params, err := graphstore.WriteArms(1, nodes, tuples, claims)
		if err != nil {
			return err
		}
		if _, err := r.tx.Exec(ctx, "with "+arms+"\nselect 1", params...); err != nil {
			return fmt.Errorf("state the moves, the removals and the Keeps of the restore of %s: %w", r.issue, err)
		}
	}
	for _, keep := range keepRows {
		if _, err := r.tx.Exec(ctx, `
			insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by, kept_at)
			values ($1::uuid, $2, $3, $4, $5, $6)
			on conflict (artifact_id, block_id) do update
				set text_sha256 = excluded.text_sha256, changed_version = excluded.changed_version,
					kept_by = excluded.kept_by, kept_at = excluded.kept_at
		`, r.spec.id, keep.block, keep.sum, r.result.SpecVersion, keep.keptBy, keep.keptAt); err != nil {
			return fmt.Errorf("project the Keep of a converted decision of %s: %w", r.issue, err)
		}
	}
	return nil
}

// kept for one release: decisions-step
func (keep *sectionKeep) sumOr(sum string) string {
	if keep.matches {
		return sum
	}
	return ""
}
