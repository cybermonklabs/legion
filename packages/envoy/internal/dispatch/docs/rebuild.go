package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RebuildReport describes the durable history a rebuild replaced. SourceVersion is the artifact
// version whose markdown the fresh document state holds - the latest saved one, with a closed
// issue's ask states written into it (RebuildDocument), or the one a rebuild from supplied
// markdown that changed the document wrote; Head is the new monotonic update version.
type RebuildReport struct {
	Head               int64  `json:"head"`
	RemovedCheckpoints int64  `json:"removed_checkpoints"`
	RemovedSnapshots   int64  `json:"removed_snapshots"`
	RemovedUpdates     int64  `json:"removed_updates"`
	SourceVersion      int    `json:"source_version"`
	ValidationError    string `json:"validation_error"`
}

// RebuildDocument replaces a history ygo cannot load with one fresh update built from its latest
// saved markdown, or supplied markdown, inside the transaction the context's ledger joined. It is
// deliberately never a load fallback: a history that loads can contain unsettled edits newer than
// its latest version and is refused unchanged.
//
// Every refusal comes before the first write: a room resident in this server, or resident or still
// loading in another envoy-dispatch process (a holds query, holdRoomForRebuild, which says why the
// two differ), a history that loads, a history another
// rebuild or an append moved past the one this rebuild loaded (RebuildTx), a closed issue (for
// supplied markdown, which changes the document), a latest version holding an element this build
// does not know (ErrDocNewerContent, as every read of it answers), and markdown that is not a
// Proof document, drops an open ask block, introduces a check block that breaks a rule of a check
// CI proves or of `ci_repo` (refuseCICheckText, refuseCICheckBlocks), a block pointer at a block
// the attribute may not name (refuseBlockPointers), or a reading in an ask that holds no answer
// (refuseReadingsWithoutAnswers), each against the latest version. Supplied markdown is caller
// text: it is parsed as an upload is, and its rendering is weighed as a new document's is
// (SeedText). The latest version is the server's own rendering of the document, read back as
// every stored rendering is (pmdoc.ParseRendering), so a document whose version is past what one
// write may make - stored before that bound, or grown past it by browser edits - still rebuilds,
// and so does one holding an element this build reads but may not create yet, which the seed puts
// back rather than creates (encodeDocumentTreeHolding). Supplied markdown that differs from the
// latest version is a document change, so the same transaction writes its version, which moves
// the open approval request to it (writeVersionTx, MoveApprovalAsk); the VersionResult is what
// the caller's artifact.version event names. A rebuild of a closed issue's document from its
// latest version writes the close's ask states into the tree it seeds, as the close's final sweep
// writes them into the issue's other documents (closedIssueAskState), and marks the document
// owing the settlement those writes leave owed, so no ask block the close withdrew reads open
// again once the rebuild commits. A failure anywhere rolls the whole rebuild back with the
// transaction. The room refuses loads until that transaction ends
// (Ledger.holdRebuild): a load before the commit would read the old history, and a second rebuild
// would preflight against it. That is also why the close's states go into the seed rather than
// through a live write after it (WriteIssueAskStates): such a write's fork is refused while the
// rebuild holds the room, and would read the old history through the pool that owns loads.
//
// precondition carries the count of deletes the caller made supplied markdown at
// (model.EditPrecondition.DeleteCount), and supplied markdown made at another count than the
// document's is refused (refuseStaleContent). Its content tokens are not read: the rebuild
// replaces a history no reader can load, which no token describes.
func (s *Service) RebuildDocument(ctx context.Context, artifactID string, markdown *string, actor model.Actor, precondition *model.EditPrecondition) (RebuildReport, VersionResult, error) {
	if markdown != nil {
		// Supplied markdown is the caller's content, which it can have held from before a
		// delete; a rebuild from the latest saved version writes the server's own text, which
		// no caller holds (withCallerContent).
		ctx = withCallerContent(ctx, s.safeDeleteHooks, precondition)
	}
	tx, joined := txFromContext(ctx)
	if !joined {
		return RebuildReport{}, VersionResult{}, errUnjoined
	}
	cause, err := s.holdRoomForRebuild(ctx, tx, artifactID, func(room string) bool { return s.srv.GetDoc(room) != nil }, false)
	if err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	if cause != "" {
		return RebuildReport{}, VersionResult{}, liveRebuildRefusal(ctx, tx, artifactID, cause, askAfterTwoMinutes)
	}
	loadedHead, err := s.persistence.Head(ctx, artifactID)
	if err != nil {
		return RebuildReport{}, VersionResult{}, fmt.Errorf("%w: read the document's head before rebuild: %v", ErrServiceUnavailable, err)
	}
	var validationErr error
	loaded, err := s.persistence.Load(ctx, artifactID)
	switch {
	case errors.Is(err, ErrDocumentUnloadable):
		validationErr = err
	case err != nil:
		return RebuildReport{}, VersionResult{}, fmt.Errorf("%w: load document before rebuild: %v", ErrServiceUnavailable, err)
	default:
		validationErr = validateUpdate(loaded.Update, s.maxPendingItems)
		loadedHead = loaded.Version
	}
	if validationErr == nil {
		latest, err := savedVersionNumber(ctx, tx, artifactID)
		if err != nil {
			return RebuildReport{}, VersionResult{}, err
		}
		return RebuildReport{}, VersionResult{}, fmt.Errorf("%w (document %s, latest saved version %d)", ErrDocumentLoads, artifactID, latest)
	}
	owner, open, err := lockArtifactOwner(ctx, tx, artifactID)
	if err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	if err := s.retiredWriteRefusal(ctx, tx, artifactID, owner); err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	if owner.Removed {
		return RebuildReport{}, VersionResult{}, fmt.Errorf("%w: document %s", ErrDocumentDeleted, artifactID)
	}
	// The rebuild replaces the whole history rather than forking the document, so it reaches no
	// fork that judges the count supplied markdown was made at (forkLive): the count of deletes
	// is read here instead, under the owner's lock above, which a delete takes before it raises
	// the count, and before this transaction has written anything.
	if err := refuseStaleContent(ctx, tx, artifactID); err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	latest, err := latestVersion(ctx, tx, artifactID)
	if err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	var tree, stored *pmdoc.Node
	if markdown == nil {
		parsed, parseErr := latest.stored().Tree()
		if newer := documentSchemaError(parseErr); errors.Is(newer, ErrDocNewerContent) {
			return RebuildReport{}, VersionResult{}, newer
		}
		tree, err = uploadedInput(parsed, parseErr)
		stored = parsed
	} else {
		if !open {
			return RebuildReport{}, VersionResult{}, ErrIssueClosed
		}
		tree, err = parseInput(*markdown)
	}
	if err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	content := validateWrittenAskBlocks
	if markdown == nil {
		content = validateStoredAskBlocks
	}
	if err := content(tree); err != nil {
		return RebuildReport{}, VersionResult{}, &ErrInvalidAskBlock{Reason: err}
	}
	if err := s.refuseDroppedAskBlocks(ctx, artifactID, tree, dropper{person: true, remover: personOf(actor), actor: actor}); err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	var closedStates *issueAskStateWrites
	if !open {
		// kept for one release: roll-window-attributes
		// kept for one release: stored-ask-state
		twoBuilds, err := anotherBuildServes(ctx, tx)
		if err != nil {
			return RebuildReport{}, VersionResult{}, err
		}
		closedStates, err = readIssueAskStateWrites(ctx, tx, artifactID, owner, tree, closedIssueAskState, true, twoBuilds)
		if err != nil {
			return RebuildReport{}, VersionResult{}, err
		}
		if !closedStates.apply(tree) {
			closedStates = nil
		}
	}
	canonical, offsets, err := renderTreeWithOffsets(tree)
	if err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	if markdown != nil {
		if err := weighRendering("", canonical); err != nil {
			return RebuildReport{}, VersionResult{}, err
		}
		latestTree, err := latest.stored().Tree()
		if newer := documentSchemaError(err); errors.Is(newer, ErrDocNewerContent) {
			return RebuildReport{}, VersionResult{}, newer
		}
		var prior *pmdoc.Node
		if err == nil {
			prior = latestTree
		}
		checks := checkBlockNodes(tree)
		introduced := introducedCIChecks(checks, prior)
		if err := refuseCICheckText(introduced); err != nil {
			return RebuildReport{}, VersionResult{}, err
		}
		if err := refuseCheckBranches(checks, prior); err != nil {
			return RebuildReport{}, VersionResult{}, err
		}
		if err := refuseBlockPointers(ctx, tx, artifactID, tree, prior, offsets); err != nil {
			return RebuildReport{}, VersionResult{}, err
		}
		if err := refuseCICheckBlocks(ctx, tx, artifactID, introduced); err != nil {
			return RebuildReport{}, VersionResult{}, err
		}
		if err := refuseReadingsWithoutAnswers(ctx, tx, artifactID, tree, prior); err != nil {
			return RebuildReport{}, VersionResult{}, err
		}
	}
	seed, err := encodeDocumentTreeHolding(tree, stored, nil)
	if err != nil {
		return RebuildReport{}, VersionResult{}, fmt.Errorf("seed rebuilt document tree: %w", err)
	}

	report, err := s.persistence.RebuildTx(ctx, tx, artifactID, loadedHead, seed)
	if err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	report.SourceVersion = latest.Number
	report.ValidationError = validationErr.Error()
	if closedStates != nil {
		owed, err := updateOwedStatement(artifactID, owedUpdates{})
		if err != nil {
			return RebuildReport{}, VersionResult{}, err
		}
		if err := owed.exec(ctx, tx); err != nil {
			return RebuildReport{}, VersionResult{}, err
		}
		// kept for one release: roll-window-attributes
		logUnindexedAskBlocks(s.logger, *owner.IssueKey, closedStates.marked)
	}
	if markdown == nil || latest.holds(canonical) {
		return report, VersionResult{Version: latest.Version}, nil
	}
	capture, err := s.capturePendingAuthors(ctx, tx, artifactID, nil, &actor, everyCredit)
	if err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	written, err := s.writeVersionTx(ctx, tx, artifactID, renderedTree{tree: tree, markdown: canonical, offsets: offsets}, actor, &versionWrite{
		authors: actorSlice(capture.authors),
		capture: &capture,
	})
	if err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	if err := recordLatestEditSource(ctx, tx, artifactID, &actor); err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	if err := s.recordEditNotice(ctx, tx, artifactID, written.version.Number, actorSlice(capture.authors), &actor); err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	report.SourceVersion = written.version.Number
	return report, VersionResult{Version: written.version, Wrote: true, Changes: written.changes, Blocks: written.blocks}, nil
}

func (s *Service) holdRoomForRebuild(ctx context.Context, tx pgx.Tx, artifactID string, open func(room string) bool, every bool) (string, error) {
	if _, loaded := s.rebuilding.LoadOrStore(artifactID, struct{}{}); loaded {
		return "", fmt.Errorf("%w: document %s is already being rebuilt", ErrDocumentLive, artifactID)
	}
	ledgerFrom(ctx).holdRebuild(artifactID)
	if open(artifactID) {
		return roomOpenHere, nil
	}
	answers, members, unanswered, err := s.roomQueries.askMembers(ctx, tx, artifactID, roomQueryHolds)
	if err != nil {
		return "", fmt.Errorf("%w: ask the other processes whether they hold the document: %v", ErrServiceUnavailable, err)
	}
	for _, answer := range answers {
		if answer.holds {
			return roomOpenElsewhere, nil
		}
	}
	if !every {
		return "", nil
	}
	if len(unanswered) > 0 {
		return roomUnanswered, nil
	}
	live, err := processes.Live(ctx, tx)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrServiceUnavailable, err)
	}
	for _, process := range live {
		if process.Commit != s.buildCommit {
			return roomOtherBuild, nil
		}
	}
	if len(live) > len(members) {
		return roomUnanswered, nil
	}
	return "", nil
}

const (
	roomOpenHere       = "is open in this Dispatch process, or its last editor left it less than two minutes ago"
	roomOpenElsewhere  = "is open in another Dispatch process, or its last editor left it less than two minutes ago"
	roomUnanswered     = "may be open in another Dispatch process, which did not answer whether it holds it"
	roomOtherBuild     = "may be open in a Dispatch process of another build, which a deploy runs beside this one"
	roomRebuilding     = "is being rebuilt by another request now"
	askAfterTwoMinutes = "Stop. Ask a person whether to rebuild the document after two minutes"
	readAgainFirst     = "Another rebuild may already have repaired the document: read it again, and ask a person whether to rebuild it only if it still does not load"
	closeThenUpload    = "Close it in every browser, then upload again after two minutes"
	uploadAfterAnswer  = "Upload again after two minutes"
	uploadAfterDeploy  = "Upload again once the deploy has ended, in a few minutes"
	readThenUpload     = "Read the document again, then upload again"
	closeThenEdit      = "Close it in every browser, then edit again after two minutes"
	editAfterAnswer    = "Edit again after two minutes"
	editAfterDeploy    = "Edit again once the deploy has ended, in a few minutes"
	readThenEdit       = "Read the document again, then edit again"
)

func liveRebuildRefusal(ctx context.Context, tx pgx.Tx, artifactID, cause, next string) error {
	latest, err := savedVersionNumber(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: document %s %s, so Dispatch refused the rebuild. A rebuild from the latest saved version, %d, discards every edit made after it. %s",
		ErrDocumentLive, artifactID, cause, latest, next)
}

func savedVersionNumber(ctx context.Context, q store.Queryer, artifactID string) (int, error) {
	var number int
	if err := q.QueryRow(ctx, `
		select coalesce(max(number), 0) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&number); err != nil {
		return 0, fmt.Errorf("read latest document version number: %w", err)
	}
	return number, nil
}
