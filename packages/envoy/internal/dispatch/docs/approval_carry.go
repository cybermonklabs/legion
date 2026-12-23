package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// CarriedReviewReasonPrefix opens the reason of every review Dispatch carries forward to a later
// version: the number that follows it is the version the person approved. The reason is for a
// reader, and no code of Dispatch tells a carry by it: a person's own reason can hold the same
// words, so the carry is recorded on the review itself (carries_version, writeCarriedReview). The
// rule of migration 20261130181700 spells the sentences the releases before carries_version wrote,
// for the rows only those releases write, so a change of their words here changes no row.
const CarriedReviewReasonPrefix = "Carried forward from the approval of version "

const restoreReason = CarriedReviewReasonPrefix + "%d: this version's text is that version's, unchanged."

const restoreCarriedReason = CarriedReviewReasonPrefix + "%d: this version's text is version %d's, unchanged, which that approval was carried to."

const carriedReasonPrefix = CarriedReviewReasonPrefix + "%d: "

const carriedReasonEnd = ", were the whole change since it."

const carriedChainReasonEnd = ", were the whole change since version %d, which that approval was carried to."

// FormGate is the form gate of The Spec (R49) as a carry asks it, and the hold the gate's lock
// needs before the transaction that may carry begins.
//
// Breaks answers whether the approval the carry would write in the person's name - of document, at
// its version, answering request, the approval request open on it, or nil when none is - breaks
// the form. An approval that answers a request covers each document the request names, so the
// gate judges each of them, as it judges the person's own Approve of that request. The API
// package's form is the one implementation (api.SpecForm, whose gate api.NewSpecForm sets): one
// function gives the documents an approval covers and judges each, and it reads nothing more for a
// document that no root of The Spec covers. A carry writes no approval in the person's name, and
// answers no open request with Approve, when the gate finds a break: the person's own Approve then
// gets the gate's refusal. Breaks takes the lock of the list of terms it judges against inside the
// carry's transaction: it waits for it there, as it always has, unless the transaction's context is
// marked WithCarryTry, when it only tries it and answers an error that is ErrFormGateBusy where
// another transaction holds it.
//
// Hold is the step that holds that lock before the transaction begins, read through pool for the
// document artifactID: the lock of the list of terms of the root whose form the gate judges the
// document by, or no lock where the gate judges none. A caller can take it only as the last step
// of the original lock prefix, after owner, room and copies (LiveWriteReservation.Steps);
// otherwise it runs under WithCarryTry and retries the transaction after Breaks finds the lock
// busy.
//
// TryHold tries the lock of the document's current root inside the transaction, resolving the root
// there, under the document's owner lock. A transaction that changes its document's live room before
// it carries (a settlement's stamp and repairs) calls it, under WithCarryTry, before the first such
// change, so a hold that was stale or never taken retries while the room is as it was. It never
// waits and answers ErrFormGateBusy where another transaction holds the lock, as Breaks does.
type FormGate struct {
	Breaks  func(ctx context.Context, tx pgx.Tx, request *model.AskApproval, document model.AskApprovalDocument) (bool, error)
	Hold    func(ctx context.Context, pool *store.Pool, artifactID string) (store.HoldStep, error)
	TryHold func(ctx context.Context, tx pgx.Tx, artifactID string) error
}

// ErrFormGateBusy is FormGate.Breaks under WithCarryTry, or FormGate.TryHold, finding the lock of
// the list of terms it judges against held by another transaction: the carry's transaction rolls
// back, and its caller waits for the lock outside any transaction (waitForCarryHold) and makes it
// again.
var ErrFormGateBusy = errors.New("another transaction holds the lock of the list of terms the carry judges against")

type carryTryKey struct{}

// WithCarryTry is ctx for a transaction that may carry an approval and can roll back and be made
// again from its start: its carry's gate (FormGate.Breaks) only tries the lock of the list of
// terms, and answers ErrFormGateBusy rather than wait for it inside the transaction. Its caller
// answers that error by rolling the whole transaction back, waiting for the lock with no
// transaction open (waitForCarryHold, or the api package's own wait for its root), and making the
// transaction again.
func WithCarryTry(ctx context.Context) context.Context {
	return context.WithValue(ctx, carryTryKey{}, true)
}

// CarryTries reports whether ctx is marked WithCarryTry: what the gate reads.
func CarryTries(ctx context.Context) bool {
	tries, _ := ctx.Value(carryTryKey{}).(bool)
	return tries
}

// SetFormGate is the gate each carry of this service's version writes asks before it writes an
// approval (writeCarriedReview), and the hold every transaction that may carry takes last
// (carryHold). A service built without one carries no approval at all. Its one caller is
// api.NewSpecForm: the server's boot sets the gate before its restoration settles a document, and
// each backfill command sets it on the service it writes through, so each of their settlements
// carries an approval through the same gate.
func (s *Service) SetFormGate(gate FormGate) {
	s.formGate.Store(&gate)
}

func (s *Service) gate() FormGate {
	if gate := s.formGate.Load(); gate != nil {
		return *gate
	}
	return FormGate{}
}

// carryHold is the last hold step of a transaction that may carry an approval of artifactID: the
// gate's lock of the list of terms the carry judges against (FormGate.Hold), read on the service's
// pool, or no step without a gate.
func (s *Service) carryHold(ctx context.Context, artifactID string) ([]store.HoldStep, error) {
	gate := s.gate()
	if gate.Hold == nil {
		return nil, nil
	}
	step, err := gate.Hold(ctx, s.store.Pool, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the form hold of document %s: %w", artifactID, err)
	}
	return []store.HoldStep{step}, nil
}

// tryCarryHold is the gate's TryHold of artifactID in tx, nil without a gate: the try a transaction
// that changes its document's live room before it carries makes before that change.
func (s *Service) tryCarryHold(ctx context.Context, tx pgx.Tx, artifactID string) error {
	gate := s.gate()
	if gate.TryHold == nil {
		return nil
	}
	return gate.TryHold(ctx, tx, artifactID)
}

// waitForCarryHold waits, with no transaction of the caller's open, until the lock a carry of
// artifactID judges against is free (carryHold): it holds that lock before an empty transaction
// begins (store.Pool.BeginHolding), in tries of store.SessionLockTry, each an implicit transaction
// of its own, for as long as ctx lasts, and rolls the transaction back, which gives the lock back.
// A caller whose transaction met ErrFormGateBusy calls it once that transaction has rolled back,
// and then makes the transaction again. With no gate, or a document the gate judges by no root, it
// waits for nothing.
func (s *Service) waitForCarryHold(ctx context.Context, artifactID string) error {
	hold, err := s.carryHold(ctx, artifactID)
	if err != nil || len(hold) == 0 {
		return err
	}
	tx, err := s.store.Pool.BeginHolding(ctx, pgx.TxOptions{}, hold...)
	if err != nil {
		return fmt.Errorf("wait for the form hold of document %s: %w", artifactID, err)
	}
	return tx.Rollback(ctx)
}

// carryBusyError is a carry of artifactID's approval whose gate found the lock of the list of
// terms it judges against held (ErrFormGateBusy, under WithCarryTry): it names the document, so
// the transaction's caller waits for that document's lock (waitForBusyCarry). It is ErrFormGateBusy,
// and the gate's own error, to errors.Is and errors.As.
type carryBusyError struct {
	artifactID string
	err        error
}

func (e *carryBusyError) Error() string {
	return fmt.Sprintf("carry the approval of document %s: %v", e.artifactID, e.err)
}

func (e *carryBusyError) Unwrap() error { return e.err }

// waitForBusyCarry answers whether err is a carry's busy gate (carryBusyError) and, where it is,
// waits for the lock of the document it names with no transaction open (waitForCarryHold) and
// answers that wait's error: a caller whose transaction ended with err, rolled back, makes it again
// where this answers true and nil.
func (s *Service) waitForBusyCarry(ctx context.Context, err error) (bool, error) {
	var busy *carryBusyError
	if !errors.As(err, &busy) {
		return false, nil
	}
	return true, s.waitForCarryHold(ctx, busy.artifactID)
}

var errApprovalCarriedTwice = errors.New("a transaction carries one document's approval at most once")

func refuseSecondCarry(ctx context.Context, tx pgx.Tx, artifactID string) error {
	if _, carried := queueFor(ctx, tx).PendingReview(artifactID); carried {
		return fmt.Errorf("carry the approval of document %s twice in one transaction: %w", artifactID, errApprovalCarriedTwice)
	}
	return nil
}

func (s *Service) carryApproval(ctx context.Context, tx pgx.Tx, artifactID string, version model.Version, rendered renderedTree, steps decisionStepCases, sink func(model.Event)) error {
	if err := refuseSecondCarry(ctx, tx, artifactID); err != nil {
		return err
	}
	newest, err := NewestReview(ctx, tx, artifactID)
	if err != nil || newest == nil || newest.State != "approved" {
		return err
	}
	return s.carryStandingApproval(ctx, tx, artifactID, version.Number, rendered, *newest, steps, sink)
}

func (s *Service) carryStandingApproval(ctx context.Context, tx pgx.Tx, artifactID string, number int, rendered renderedTree, newest model.ArtifactReview, steps decisionStepCases, sink func(model.Event)) error {
	return carryNewestApproval(ctx, s.logger, tx, s.events, s.gate(), artifactID, number, rendered.markdown, rendered.tree, newest, s.origins, steps, sink)
}

// CarryUploadedApproval is carryApproval for the route that writes a document version itself
// rather than through writeVersionTx - an upload that replaces a document (the api package's
// storeArtifact) - once that version, number, is queued with markdown (Ledger.QueueVersion) and
// the open approval request has moved to it (MoveApprovalAsk). tree is markdown's read-back, which
// the caller holds when its write left one, and nil otherwise, when markdown is parsed here. The
// upload runs the same rules as every other version write but the decisions step's: an upload
// that adds, edits or removes the readings of its decisions and answered asks, or that drops the
// server-owned attributes of an ask block, as every upload does, carries its approval where those
// are the whole change, and an upload that makes the change of the restore or of the conversion
// carries nothing by their cases (restoreCase, conversionCase), which no route can reach. Its
// reads run where it is called, the route's read phase, and its writes are queued there, as
// carryApproval's are; the events it appends reach the ledger of the transaction it runs in
// (eventSink), which publishes them after its Commit, beside the version move's own. gate judges
// the version's form, as every carry's (writeCarriedReview). Its lines go to the logger of that
// ledger's service (Ledger.logger).
func CarryUploadedApproval(ctx context.Context, tx pgx.Tx, broker *events.Broker, gate FormGate, artifactID string, number int, markdown string, tree *pmdoc.Node, origins text.Origins) error {
	if err := refuseSecondCarry(ctx, tx, artifactID); err != nil {
		return err
	}
	newest, err := NewestReview(ctx, tx, artifactID)
	if err != nil || newest == nil || newest.State != "approved" {
		return err
	}
	logger := ledgerFrom(ctx).logger()
	if tree == nil {
		if tree, err = pmdoc.ParseRendering(markdown); err != nil {
			return skipUnreadableVersion(logger, artifactID, number, err)
		}
	}
	return carryNewestApproval(ctx, logger, tx, broker, gate, artifactID, number, markdown, tree, *newest, origins, decisionStepCases{}, eventSink(ctx))
}

func carryNewestApproval(ctx context.Context, logger *slog.Logger, tx pgx.Tx, broker *events.Broker, gate FormGate, artifactID string, number int, markdown string, tree *pmdoc.Node, newest model.ArtifactReview, origins text.Origins, steps decisionStepCases, sink func(model.Event)) error {
	shown, agrees, err := asksAgreeWithTheirNodes(ctx, tx, artifactID, tree)
	if err != nil || !agrees {
		return err
	}
	restored, err := restoresApprovedText(ctx, tx, artifactID, newest.Version, markdown)
	if err != nil {
		return err
	}
	if restored {
		reason, origin := restoredReason(newest)
		return writeCarriedReview(ctx, logger, tx, broker, gate, artifactID, number, newest, reason, origin, origins, sink)
	}
	if len(shown.nodes) == 0 && !holdsDecision(tree) && !holdsCheckMark(tree) {
		return nil
	}
	approved, approvedText, otherRenderer, readable, err := approvedVersion(ctx, logger, tx, artifactID, newest.Version)
	if err != nil || !readable {
		return err
	}
	answered, err := answeredAskBlocks(ctx, tx, shown, approved)
	if err != nil {
		return err
	}
	input := carryInput{
		approved: approved, approvedText: approvedText, approvedOtherRenderer: otherRenderer, version: tree,
		approverAnswered: approverAnswers(shown, newest), answered: answered,
		// kept for one release: decisions-step
		decided: decidedAskBlocks(shown), steps: steps,
	}
	// kept for one release: decisions-step
	if steps.restore {
		input.restored = restoredAskBlocks(approved, tree, steps.restored, steps.restoredShaped)
	}
	origin := approvalOrigin(newest)
	if origin != newest.Version {
		input.carriedTo = newest.Version
	}
	change, carried, err := carryVerdict(input)
	if err != nil {
		return skipUnreadableVersion(logger, artifactID, number, err)
	}
	if !carried {
		return nil
	}
	return writeCarriedReview(ctx, logger, tx, broker, gate, artifactID, number, newest, fmt.Sprintf(carriedReasonPrefix, origin)+change, origin, origins, sink)
}

func restoredReason(newest model.ArtifactReview) (string, int) {
	origin := approvalOrigin(newest)
	if origin == newest.Version {
		return fmt.Sprintf(restoreReason, newest.Version), origin
	}
	return fmt.Sprintf(restoreCarriedReason, origin, newest.Version), origin
}

func approvalOrigin(newest model.ArtifactReview) int {
	if newest.CarriesVersion != nil {
		return *newest.CarriesVersion
	}
	return newest.Version
}

type versionAsks struct {
	nodes   map[string]*pmdoc.Node
	rows    map[string]model.Ask
	answers map[string]askNodeAnswer
	sources map[string]copiedSource
}

func asksAgreeWithTheirNodes(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node) (versionAsks, bool, error) {
	nodes, readable := askNodes(tree)
	if !readable || len(nodes) == 0 {
		return versionAsks{}, readable, nil
	}
	blocks := make([]askBlock, 0, len(nodes))
	for _, node := range nodes {
		if block, err := parseAskBlock(node); err == nil {
			blocks = append(blocks, block)
		}
	}
	read, err := readBlockAsks(ctx, tx, artifactID, nil, blocks, readCopiedAskSources)
	if err != nil {
		return versionAsks{}, false, err
	}
	// kept for one release: stored-ask-state
	answers, err := askNodeAnswers(ctx, tx, read.askIDs())
	if err != nil {
		return versionAsks{}, false, err
	}
	for id, node := range nodes {
		if ask, indexed := read.rows[id]; indexed {
			if !askAgreesWithItsNode(node, ask, onItsNode(ask, answers)) {
				return versionAsks{}, false, nil
			}
			continue
		}
		source, copied := read.sources[id]
		if !copied || !copyAgreesWithItsSource(node, source, onItsNode(source.ask, answers)) {
			return versionAsks{}, false, nil
		}
	}
	return versionAsks{nodes: nodes, rows: read.rows, answers: answers, sources: read.sources}, true, nil
}

func approverAnswers(shown versionAsks, newest model.ArtifactReview) map[string]bool {
	if newest.Actor.Kind != "user" {
		return nil
	}
	approver := model.CanonicalLogin(newest.Actor.ID)
	var answered map[string]bool
	for id := range shown.nodes {
		ask, indexed := shown.rows[id]
		if !indexed {
			continue
		}
		shown.answers[ask.ID].ApplyTo(&ask)
		answer := ask.Answer
		if ask.State != asks.StateAnswered || answer == nil || model.CanonicalLogin(answer.User) != approver ||
			!answer.At.After(newest.CreatedAt) || !answer.Act.Holds(model.ScopeApprove) {
			continue
		}
		if answered == nil {
			answered = map[string]bool{}
		}
		answered[id] = true
	}
	return answered
}

func answeredAskBlocks(ctx context.Context, tx pgx.Tx, shown versionAsks, approved *pmdoc.Node) (map[string]bool, error) {
	var before map[string]*pmdoc.Node
	read := false
	var ids []string
	for id, node := range shown.nodes {
		if !closesWithReadings(node) {
			if !read {
				before, _ = askNodes(approved)
				read = true
			}
			if held, approvedHeld := before[id]; !approvedHeld || !closesWithReadings(held) {
				continue
			}
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	answers, err := readingAnswers(ctx, tx, ids, shown.rows, shown.sources)
	if err != nil {
		return nil, err
	}
	answered := make(map[string]bool, len(answers))
	for id, answer := range answers {
		if answer.answered {
			answered[id] = true
		}
	}
	return answered, nil
}

func closesWithReadings(node *pmdoc.Node) bool {
	_, admitted := pmdoc.TypedContent(node)
	return len(admitted) > 0
}

func holdsDecision(tree *pmdoc.Node) bool {
	held := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		held = held || node.Type == decisionType
		return !held
	})
	return held
}

func copyAgreesWithItsSource(node *pmdoc.Node, source copiedSource, onNode model.Ask) bool {
	if _, flagged := pmdoc.AskOf(node).Invalid(); flagged {
		return false
	}
	return showsItsAsksState(node, source.ask, onNode, source.document)
}

func askAgreesWithItsNode(node *pmdoc.Node, ask, onNode model.Ask) bool {
	if _, flagged := pmdoc.AskOf(node).Invalid(); flagged {
		return false
	}
	if !showsItsAsksState(node, ask, onNode, "") {
		return false
	}
	if ask.State == asks.StateOpen {
		return true
	}
	block, err := parseAskBlock(node)
	return err == nil && block.asks(model.NewAskEditPrevious(ask))
}

func showsItsAsksState(node *pmdoc.Node, ask, onNode model.Ask, copied string) bool {
	return !withoutStoredAskAttributes(attributesOf(node)) ||
		// kept for one release: stored-ask-state
		!keptAskState(onNode, copied)(attributesOf(node)) ||
		// kept for one release: stored-ask-state
		!keptAskState(ask, copied)(attributesOf(node)) ||
		// kept for one release: roll-window-attributes
		!rollWindowAskAttributesWithheld(ask, copied)(attributesOf(node)) ||
		// kept for one release: roll-window-attributes
		!rollWindowAskAttributes(true, ask, copied)(attributesOf(node))
}

func attributesOf(node *pmdoc.Node) *pmdoc.Node {
	attributes := node.Attrs
	attributes.Block = maps.Clone(attributes.Block)
	return &pmdoc.Node{Type: node.Type, Attrs: attributes}
}

func writeCarriedReview(ctx context.Context, logger *slog.Logger, tx pgx.Tx, broker *events.Broker, gate FormGate, artifactID string, number int, review model.ArtifactReview, reason string, carries int, origins text.Origins, sink func(model.Event)) error {
	if gate.Breaks == nil {
		return nil
	}
	var askID *string
	open, err := openApprovalAsk(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	var request *model.AskApproval
	if open != nil {
		request = open.Approval
	}
	breaks, err := gate.Breaks(ctx, tx, request, model.AskApprovalDocument{ArtifactID: artifactID, Version: number})
	if errors.Is(err, ErrFormGateBusy) {
		return &carryBusyError{artifactID: artifactID, err: err}
	}
	if err != nil || breaks {
		return err
	}
	artifact, spec, err := reviewedArtifact(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	if open != nil {
		closes, err := namedDocumentsApproved(ctx, tx, open.Approval.Documents, artifactID, carriedAtNamedVersion(open, artifactID, number), queueFor(ctx, tx))
		if err != nil {
			return err
		}
		if closes {
			if err := answerApprovalAsk(ctx, tx, broker, artifactID, open, review.Actor, reason, spec, origins, sink); err != nil {
				return err
			}
		}
		askID = &open.ID
	}
	kind := cmp.Or(review.Kind, ReviewKindPerson)
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		return queueReview(logger, b, broker, artifact, number, "approved", kind, review.Actor, &reason, askID, &carries, func(_ model.ArtifactReview, event model.Event) {
			sink(event)
		})
	}); err != nil {
		return err
	}
	return recordPendingReview(ctx, tx, artifactID, model.ArtifactReview{
		ArtifactID:     artifactID,
		Version:        number,
		State:          "approved",
		Kind:           kind,
		CarriesVersion: &carries,
		Actor:          review.Actor,
		Reason:         &reason,
		AskID:          askID,
	})
}

func restoresApprovedText(ctx context.Context, tx pgx.Tx, artifactID string, earlier int, markdown string) (bool, error) {
	stored, stamp, declared, err := readVersionText(ctx, tx, artifactID, earlier, &markdown)
	if err != nil {
		return false, err
	}
	return stored != nil && holdsRendering(*stored, stamp, declared, markdown), nil
}

func carriedAtNamedVersion(open *model.Ask, carried string, version int) bool {
	named := open.Approval.Document(carried)
	return named == nil || named.Version == version
}

func skipUnreadableVersion(logger *slog.Logger, artifactID string, number int, err error) error {
	if errors.Is(err, pmdoc.ErrUnknownElement) {
		newer := newerContent(fmt.Errorf("version %d: %w", number, err))
		newer.Version = number
		return newer
	}
	if !errors.Is(err, pmdoc.ErrSchema) {
		return err
	}
	logTo(logger).Warn("dispatch: skip carrying an approval over a document version outside the Proof schema",
		"room", artifactID, "version", number, "error", LoggedError(err))
	return nil
}

func askNodes(tree *pmdoc.Node) (map[string]*pmdoc.Node, bool) {
	var nodes map[string]*pmdoc.Node
	repeated := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if !pmdoc.TypeWaitsOnPerson(node.Type) {
			return true
		}
		id := node.ID()
		if _, repeated = nodes[id]; repeated {
			return false
		}
		if nodes == nil {
			nodes = map[string]*pmdoc.Node{}
		}
		nodes[id] = node
		return true
	})
	if repeated {
		return nil, false
	}
	return nodes, true
}

func approvedVersion(ctx context.Context, logger *slog.Logger, q store.Queryer, artifactID string, number int) (tree *pmdoc.Node, markdown string, otherRenderer, readable bool, err error) {
	if number < 1 {
		return nil, "", false, false, nil
	}
	stored, err := versions.Text(ctx, q, artifactID, number)
	if err != nil {
		return nil, "", false, false, fmt.Errorf("read document version %d: %w", number, err)
	}
	if stored.File {
		return nil, "", false, false, nil
	}
	if tree, err = stored.Tree(); err != nil {
		return nil, "", false, false, skipUnreadableVersion(logger, artifactID, number, err)
	}
	return tree, stored.Text, pmdoc.OtherRenderer(stored.RendererVersion), true, nil
}

func answerApprovalAsk(ctx context.Context, tx pgx.Tx, broker *events.Broker, artifactID string, ask *model.Ask, actor model.Actor, reason, spec string, origins text.Origins, sink func(model.Event)) error {
	answeredAt, err := transactionNow(ctx, tx)
	if err != nil {
		return err
	}
	answer := model.AskAnswer{User: actor.ID, Selected: []string{ApprovalOptionApprove}, Text: &reason, At: answeredAt.UTC()}
	var held graphstore.Uncaused
	change := asks.Answered(answer)
	change.From, change.Who, change.At, change.Held = asks.StateOpen, actor, answer.At, &held
	settled, err := planSettle(ctx, tx, ask.ID, change)
	if err != nil {
		return fmt.Errorf("answer approval ask: %w", err)
	}
	answered := *ask
	answered.State, answered.Answer, answered.Resolution = settled.Ask.State, settled.Ask.Answer, settled.Ask.Resolution
	changes, parts, err := planAskPartsCounted(ctx, tx, refs.NewReader(ctx, tx, ask.Author, "ask", ask.ID, origins),
		answered, answer.At, false, model.ReferenceChanges{})
	if err != nil {
		return fmt.Errorf("index the parts of approval ask %s: %w", ask.ID, err)
	}
	recordPendingApproval(ctx, tx, artifactID, &answered)
	return write(ctx, tx, func(b *store.WriteBatch) error {
		if err := settled.Queue(b); err != nil {
			return fmt.Errorf("answer approval ask: %w", err)
		}
		if err := parts(b); err != nil {
			return fmt.Errorf("index the parts of approval ask %s: %w", ask.ID, err)
		}
		if err := broker.QueueAppendWithLogins(b, model.Event{
			IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID,
			Type: "ask.answered", Actor: actor,
			Payload: model.AskAnsweredEventPayload{AskEventPayload: model.NewAskEventPayload(answered, changes, refs.AskScopeOf(answered, spec))},
		}, events.ThreadLoginsOf(ask.ID), sink); err != nil {
			return fmt.Errorf("append approval ask answer: %w", err)
		}
		refs.QueueStamp(b, "ask", ask.ID)
		graphstore.QueueCaused(b, settled.Held, graphstore.LatestEvent)
		ask.State, ask.Answer, ask.Resolution = answered.State, answered.Answer, answered.Resolution
		return nil
	})
}

// WithoutAskBlocks is a copy of node's tree with every ask block left out, wherever it stands, for
// a reader that compares two versions apart from their ask blocks, as the change set of two
// versions does (GET /api/v1/artifacts/{id}/changes). A container the cut empties - a blockquote
// or a callout that held only ask blocks - is left holding one empty paragraph, which is what both
// parsers read an empty container as (withoutBlocksFilled). Each container on the way to an ask
// block is a fresh node; every other node is the parsed tree's own, which nothing here changes.
func WithoutAskBlocks(node *pmdoc.Node) *pmdoc.Node {
	cut, _ := withoutBlocksFilled(node, func(child *pmdoc.Node) bool { return pmdoc.TypeWaitsOnPerson(child.Type) })
	return cut
}
