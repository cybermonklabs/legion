package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// RebuildFrom is where the text of a rebuilt document came from.
type RebuildFrom string

const (
	FromStoredUpdates RebuildFrom = "stored_updates"
	FromSavedVersion  RebuildFrom = "saved_version"
	FromMarkdown      RebuildFrom = "markdown"
)

type RebuildReport struct {
	Head               int64       `json:"head"`
	RemovedCheckpoints int64       `json:"removed_checkpoints"`
	RemovedSnapshots   int64       `json:"removed_snapshots"`
	RemovedUpdates     int64       `json:"removed_updates"`
	Source             RebuildFrom `json:"source" enum:"stored_updates,saved_version,markdown"`
	SourceVersion      int         `json:"source_version"`
	ValidationError    string      `json:"validation_error"`
}

// RebuildDocument reads the count of deletes the caller made supplied markdown at from
// precondition (model.EditPrecondition.DeleteCount), and refuses supplied markdown made at
// another count than the document's (refuseStaleContent). Its content tokens are not read:
// the rebuild replaces a history no reader can load, which no token describes.
func (s *Service) RebuildDocument(ctx context.Context, artifactID string, markdown *string, actor model.Actor, precondition *model.EditPrecondition) (RebuildReport, VersionResult, error) {
	if markdown != nil {
		ctx = withCallerContent(ctx, s.safeDeleteHooks, precondition)
	}
	tx, joined := txFromContext(ctx)
	if !joined {
		return RebuildReport{}, VersionResult{}, errUnjoined
	}
	roomOpen := func(room string) bool { return s.srv.GetDoc(room) != nil }
	claim, cause, err := s.holdRoomForRebuild(ctx, tx, artifactID, roomOpen)
	if err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	if err := s.refuseLiveRebuild(ctx, tx, artifactID, cause); err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	if cause = s.closeKeptForRebuild(ctx, tx, artifactID, roomOpen); cause != "" {
		return RebuildReport{}, VersionResult{}, liveRebuildRefusal(ctx, tx, artifactID, cause, askAfterTwoMinutes)
	}
	var judged historyHead
	err = whileLoading(ctx, func() error {
		return loadTimedOut(store.Within(ctx, s.log(), coldReadTimeout, "a stored document's head", func(ctx context.Context) (err error) {
			judged, err = s.persistence.historyHead(ctx, artifactID)
			return err
		}))
	})
	if err != nil {
		return RebuildReport{}, VersionResult{}, fmt.Errorf("%w: read the document's head before rebuild: %v", ErrServiceUnavailable, err)
	}
	var validationErr error
	loaded, err := s.loadForWrite(ctx, artifactID)
	switch {
	case errors.Is(err, ErrDocumentUnloadable):
		validationErr = err
	case err != nil:
		return RebuildReport{}, VersionResult{}, fmt.Errorf("%w: load document before rebuild: %v", ErrServiceUnavailable, err)
	default:
		validationErr = validateUpdate(loaded.Update, s.maxPendingItems)
		judged = historyHead{head: int64(loaded.Version), generation: loaded.Generation}
	}
	if validationErr == nil {
		latest, err := versions.NewestNumber(ctx, tx, artifactID)
		if err != nil {
			return RebuildReport{}, VersionResult{}, err
		}
		return RebuildReport{}, VersionResult{}, fmt.Errorf("%w (document %s, latest saved version %d)", ErrDocumentLoads, artifactID, latest)
	}
	text, err := s.readRebuildText(ctx, tx, artifactID, judged.head)
	if err != nil {
		return RebuildReport{}, VersionResult{}, err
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
	if err := refuseStaleContent(ctx, tx, artifactID); err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	latest, err := latestVersion(ctx, tx, artifactID)
	if err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	working := s.stillWorkingIn(ctx)
	again := false
	prepare := func() (rebuiltDocument, error) {
		schema := pmdoc.ServedSchema()
		if again {
			var err error
			if text, err = s.readRebuildText(ctx, tx, artifactID, judged.head); err != nil {
				return rebuiltDocument{}, err
			}
		}
		again = true
		made := rebuiltDocument{rebuildReading: text.rebuildReading, from: FromStoredUpdates, seed: text.held.seed}
		switch {
		case markdown != nil:
			made.from = FromMarkdown
		case text.refused != nil:
			made.from = FromSavedVersion
		}
		var tree, stored *pmdoc.Node
		var written renderedTree
		var err error
		switch made.from {
		case FromStoredUpdates:
			tree = text.held.tree
		case FromSavedVersion:
			parsed, parseErr := latest.stored().TreeWith(ctx, s.codec)
			if doctext.Unanswered(ctx, parseErr) != nil {
				return rebuiltDocument{}, NoAnswer(artifactID, parseErr)
			}
			if newer := documentSchemaError(parseErr); errors.Is(newer, ErrDocNewerContent) {
				return rebuiltDocument{}, rebuildOfNewerContent(newer)
			}
			tree, err = uploadedInput(parsed, parseErr)
			stored = parsed
		case FromMarkdown:
			if !open {
				return rebuiltDocument{}, ErrIssueClosed
			}
			latestTree, latestErr := latest.stored().TreeWith(ctx, s.codec)
			if doctext.Unanswered(ctx, latestErr) != nil {
				return rebuiltDocument{}, NoAnswer(artifactID, latestErr)
			}
			if newer := documentSchemaError(latestErr); errors.Is(newer, ErrDocNewerContent) {
				return rebuiltDocument{}, rebuildOfNewerContent(newer)
			}
			if latestErr == nil {
				stored = latestTree
			}
			written, _, _, err = parseUploadWith(pmdoc.ParseWrittenOver, stored, *markdown)
			tree = written.tree
		}
		if err != nil {
			return rebuiltDocument{}, err
		}
		if made.from != FromStoredUpdates {
			content := validateWrittenAskBlocks
			if made.from == FromSavedVersion {
				content = validateStoredAskBlocks
			}
			if err := content(tree); err != nil {
				return rebuiltDocument{}, &ErrInvalidAskBlock{Reason: err}
			}
			if err := s.refuseDroppedAskBlocks(ctx, artifactID, tree, dropper{person: true, remover: personOf(actor), actor: actor}); err != nil {
				return rebuiltDocument{}, err
			}
		}
		if !open {
			// kept for one release: stored-ask-state
			closedStates, err := readIssueAskStateWrites(ctx, tx, artifactID, owner, tree, closedIssueAskState, true)
			if err != nil {
				return rebuiltDocument{}, err
			}
			made.wroteClosedStates = closedStates.repairLive(tree)
		}
		made.rendered.tree = tree
		switch made.from {
		case FromSavedVersion:
			var rendered *pmdoc.RenderedDocument
			if rendered, err = s.textOfVersion(artifactID, latest.stored(), stored, true).document(ctx, tree); err == nil {
				made.rendered = renderedTree{tree: tree, writer: rendered.Writer, markdown: rendered.Markdown, offsets: rendered.Offsets, layout: rendered.Layout}
			}
		case FromMarkdown:
			made.rendered, err = wholeDocumentRendering(written, working)
		}
		if err != nil {
			return rebuiltDocument{}, err
		}
		tree, made.rendered.schema = made.rendered.tree, schema
		if markdown != nil {
			if err := refuseWrittenBlocks(ctx, tx, artifactID, tree, stored, made.rendered.offsets); err != nil {
				return rebuiltDocument{}, err
			}
		}
		switch {
		case made.from != FromStoredUpdates:
			made.seed, err = encodeDocumentTreeHolding(tree, stored, nil)
		case made.wroteClosedStates:
			made.seed, err = text.held.seedWith(tree)
		}
		if err != nil {
			return rebuiltDocument{}, fmt.Errorf("seed rebuilt document tree: %w", err)
		}
		return made, nil
	}
	rebuilt, err := underDocumentSchema(ctx, artifactID, prepare)
	if err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	tree, canonical, offsets := rebuilt.rendered.tree, rebuilt.rendered.markdown, rebuilt.rendered.offsets

	if cause, err = s.rejudgeRebuildOwner(ctx, tx, artifactID, judged); err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	if err := s.refuseLiveRebuild(ctx, tx, artifactID, cause); err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	report, err := s.persistence.RebuildTx(ctx, tx, artifactID, persistence.Version(judged.head), judged.generation, rebuilt.seed, claim)
	if err != nil {
		return RebuildReport{}, VersionResult{}, s.askCatchUpOn(artifactID, err, ErrDocumentLive)
	}
	s.logDroppedImageLinks(artifactID, rebuilt.rendered.droppedLinks)
	report.Source = rebuilt.from
	report.SourceVersion = latest.Number
	report.ValidationError = validationErr.Error()
	if err := storeRetiredClients(ctx, tx, artifactID, rebuilt.clients); err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	owed, err := updateOwedStatement(artifactID, owedUpdates{})
	if err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	if err := owed.exec(ctx, tx); err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	ledger := ledgerFrom(ctx)
	ledger.owedSettlements = append(ledger.owedSettlements, artifactID)
	clients, refused, waiting := len(rebuilt.clients), rebuilt.refused, rebuilt.waiting
	ledger.AfterPublish(func() { s.logRebuild(artifactID, report, clients, refused, waiting) })
	unchanged := markdown == nil
	if !unchanged {
		if unchanged, err = latest.holds(ctx, s.codec, canonical); err != nil {
			return RebuildReport{}, VersionResult{}, NoAnswer(artifactID, err)
		}
	}
	if unchanged {
		if err := s.endWithoutVersion(ctx, tx, artifactID, tree, actor, nil); err != nil {
			return RebuildReport{}, VersionResult{}, err
		}
		return report, VersionResult{Version: latest.Version}, nil
	}
	capture, err := s.capturePendingAuthors(ctx, tx, artifactID, nil, &actor, everyCredit)
	if err != nil {
		return RebuildReport{}, VersionResult{}, err
	}
	written, err := s.writeVersionTx(ctx, tx, artifactID, renderedTree{
		tree: tree, writer: rebuilt.rendered.writer, markdown: canonical, offsets: offsets, schema: rebuilt.rendered.schema,
		again: func() (renderedTree, error) {
			return renderStorable(ctx, tx, artifactID, func() (*pmdoc.Node, error) { return stateTree(rebuilt.seed) }, func(*pmdoc.Node) (textPoint, error) {
				at := textPoint{room: s.withoutRoom(artifactID)}
				at.room.text.Publish(rebuilt.rendered.asText())
				return at, nil
			})
		},
	}, actor, &versionWrite{
		authors: actorSlice(capture.authors),
		capture: &capture,
		index:   indexWhole,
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

func (s *Service) logRebuild(room string, report RebuildReport, clients int, refused error, waiting rebuildWaiting) {
	fields := []any{"room", room, "source", report.Source, "head", report.Head, "replaced_history_clients", clients}
	fields = append(fields, waiting.fields()...)
	if report.Source == FromSavedVersion {
		fields = append(fields, "refused", LoggedError(refused))
	}
	s.log().Info("dispatch: rebuilt a document's history", fields...)
}

func (s *Service) holdRoomForRebuild(ctx context.Context, tx pgx.Tx, artifactID string, open func(room string) bool) (roomowner.Claim, string, error) {
	if _, loaded := s.rebuilding.LoadOrStore(artifactID, struct{}{}); loaded {
		return roomowner.Claim{}, "", fmt.Errorf("%w: document %s is already being rebuilt", ErrDocumentLive, artifactID)
	}
	ledgerFrom(ctx).holdRebuild(artifactID)
	if open(artifactID) && s.refusesRebuild(artifactID) {
		return roomowner.Claim{}, roomOpenHere, nil
	}
	standing, err := roomowner.Read(ctx, tx, artifactID)
	if err != nil {
		return roomowner.Claim{}, "", fmt.Errorf("%w: read the document's owner: %v", ErrServiceUnavailable, err)
	}
	if s.awarenessRelay.hearsRemote(artifactID) {
		return roomowner.Claim{}, roomOpenElsewhere, nil
	}
	querying, cancel := s.clock.WithTimeout(ctx, s.roomAnswerWait())
	defer cancel()
	answers, err := s.askRoomOwner(querying, standing, roombus.QueryHolds)
	for _, answer := range answers {
		if answer.Holds || answer.HearsRemote {
			return roomowner.Claim{}, roomOpenElsewhere, nil
		}
	}
	if err != nil && !errors.Is(err, roombus.ErrOwnerGone) {
		return roomowner.Claim{}, roomOwnerUnanswered, nil
	}
	return s.judgeRebuildOwner(querying, tx, artifactID)
}

func (s *Service) closeKeptForRebuild(ctx context.Context, tx pgx.Tx, artifactID string, open func(room string) bool) string {
	own := joinedLiveWrite(ctx, artifactID)
	if (open(artifactID) || own != nil && !own.cold) && !s.closeForRebuild(ctx, tx, artifactID, own) {
		return roomOpenHere
	}
	return ""
}

const closeForRebuildWait = 250 * time.Millisecond

func (s *Service) closeForRebuild(ctx context.Context, q store.Queryer, room string, own *liveWrite) bool {
	ctx, cancel := s.clock.WithTimeout(withRoomClose(ctx), closeForRebuildWait)
	defer cancel()
	for wait := time.Duration(0); ; {
		if !s.roomHeld(room) {
			return own == nil || own.cold
		}
		asked := s.roomIdleClock.Now()
		if s.refusesRebuild(room) || own == nil && s.personsTextOwed(ctx, q, room, asked) {
			return false
		}
		closed, err := s.retireRoom(ctx, room, func(state *roomState, _ *crdt.Doc) bool {
			return !state.refusesRebuildLocked() && (own != nil || s.unusedSince(room, asked))
		}, retireOptions{tryGate: true, leaveRows: true, forRebuild: true, own: own})
		if closed {
			return true
		}
		if err != nil && ctx.Err() == nil && !errors.Is(err, websocket.ErrRoomNotFound) {
			s.log().Warn("dispatch: close a document for its rebuild", "room", room, "error", err)
		}
		wait = roomInUseBackoff.Next(wait)
		if clock.Real().Sleep(ctx, wait) != nil {
			return false
		}
	}
}

func (s *Service) refusesRebuild(room string) bool {
	if s.srv.GetDoc(room) == nil && s.roomHeld(room) {
		return true
	}
	state := s.lockExistingState(room)
	if state == nil {
		return false
	}
	defer s.unlockState(room, state)
	return state.refusesRebuildLocked()
}

func (state *roomState) refusesRebuildLocked() bool {
	return !state.everKeptLocked() || len(state.connected) > 0 || state.admitting > 0
}

func (s *Service) personsTextOwed(ctx context.Context, q store.Queryer, room string, now time.Time) bool {
	if s.unusedSince(room, now.Add(-s.srv.RoomIdleTimeout)) {
		return false
	}
	owed, err := saveOwesPersonsText(ctx, q, room)
	if err != nil {
		s.log().Warn("dispatch: read whether a person's text waits for its save; the document stays open", "room", room, "error", err)
	}
	return err != nil || owed
}

func (s *Service) judgeRebuildOwner(ctx context.Context, tx pgx.Tx, artifactID string) (roomowner.Claim, string, error) {
	claim, err := s.roomOwners.Judge(ctx, tx, artifactID)
	if errors.Is(err, roomowner.ErrOwnedElsewhere) {
		return roomowner.Claim{}, roomOwnerUnanswered, nil
	}
	if err != nil {
		return roomowner.Claim{}, "", fmt.Errorf("%w: judge the document's owner for rebuild: %v", ErrServiceUnavailable, err)
	}
	if claim.Owner() == s.processID && !s.roomBus.Connected() && !s.roomBus.Alone() {
		return roomowner.Claim{}, roomOwnerCutOff, nil
	}
	return claim, "", nil
}

func (s *Service) rejudgeRebuildOwner(ctx context.Context, tx pgx.Tx, artifactID string, judged historyHead) (string, error) {
	if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
		return "", err
	}
	current, err := readHistoryHead(ctx, tx, artifactID)
	if err != nil {
		return "", err
	}
	if current != judged {
		return "", nil
	}
	_, cause, err := s.judgeRebuildOwner(ctx, tx, artifactID)
	return cause, err
}

func (s *Service) refuseLiveRebuild(ctx context.Context, tx pgx.Tx, artifactID, cause string) error {
	oneBuild, err := processes.EveryLiveServes(ctx, tx, s.buildCommit)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrServiceUnavailable, err)
	}
	next := askAfterTwoMinutes
	if !oneBuild {
		cause, next = cmp.Or(cause, roomOtherBuild), askAfterDeploy
	}
	if cause == "" {
		return nil
	}
	return liveRebuildRefusal(ctx, tx, artifactID, cause, next)
}

const (
	roomOpenHere        = "is open in this Dispatch process, or its last editor left it less than two minutes ago"
	roomOpenElsewhere   = "is open in another Dispatch process, or its last editor left it less than two minutes ago"
	roomOwnerUnanswered = "may be open because a room question was unanswered or refused, or the current owner's absence could not be confirmed"
	roomOwnerCutOff     = "is owned by this Dispatch process, which has lost its connection to the other processes, so it may be open in one of them"
	roomOtherBuild      = "may be open in a Dispatch process of another build, which a deploy runs beside this one"
	roomRebuilding      = "is being rebuilt by another request now"
	askAfterTwoMinutes  = "Stop. Ask a person whether to rebuild the document after two minutes"
	askAfterDeploy      = "Ask again after the deploy, in a few minutes. A person decides whether to rebuild the document"
	readAgainFirst      = "Another rebuild may already have repaired the document: read it again, and ask a person whether to rebuild it only if it still does not load"
	closeThenUpload     = "Close it in every browser, then upload again after two minutes"
	uploadAfterAnswer   = "Upload again after two minutes"
	readThenUpload      = "Read the document again, then upload again"
	closeThenEdit       = "Close it in every browser, then edit again after two minutes"
	editAfterAnswer     = "Edit again after two minutes"
	readThenEdit        = "Read the document again, then edit again"
)

type liveRebuildError struct {
	error
	cause string
}

func (e *liveRebuildError) Unwrap() error { return e.error }

func liveRebuildRefusal(ctx context.Context, tx pgx.Tx, artifactID, cause, next string) error {
	latest, err := versions.NewestNumber(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	return &liveRebuildError{
		error: fmt.Errorf("%w: document %s %s, so Dispatch refused the rebuild. A rebuild with no new text keeps every edit that Dispatch could add to its text, if its stored updates still give a document that Dispatch can read and store. If not, it restores the latest saved version, %d, and discards every edit made after it. %s",
			ErrDocumentLive, artifactID, cause, latest, next),
		cause: cause,
	}
}

type rebuiltDocument struct {
	rebuildReading
	from              RebuildFrom
	rendered          renderedTree
	seed              []byte
	wroteClosedStates bool
}
