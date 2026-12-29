package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"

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

const CarriedReviewReasonPrefix = "Carried forward from the approval of version "

const restoreReason = CarriedReviewReasonPrefix + "%d: this version's text is that version's, unchanged."

const restoreCarriedReason = CarriedReviewReasonPrefix + "%d: this version's text is version %d's, unchanged, which that approval was carried to."

const carriedReasonPrefix = CarriedReviewReasonPrefix + "%d: "

const carriedReasonEnd = ", were the whole change since it."

const carriedChainReasonEnd = ", were the whole change since version %d, which that approval was carried to."

type FormGate func(ctx context.Context, tx pgx.Tx, request *model.AskApproval, document model.AskApprovalDocument) (bool, error)

func (s *Service) SetFormGate(gate FormGate) {
	s.formGate.Store(&gate)
}

func (s *Service) gate() FormGate {
	if gate := s.formGate.Load(); gate != nil {
		return *gate
	}
	return nil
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
	return carryNewestApproval(ctx, s.logger, tx, s.events, s.gate(), artifactID, number, rendered, newest, s.origins, steps, sink)
}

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
	return carryNewestApproval(ctx, logger, tx, broker, gate, artifactID, number, renderedTree{tree: tree, markdown: markdown}, *newest, origins, decisionStepCases{}, eventSink(ctx))
}

func carryNewestApproval(ctx context.Context, logger *slog.Logger, tx pgx.Tx, broker *events.Broker, gate FormGate, artifactID string, number int, rendered renderedTree, newest model.ArtifactReview, origins text.Origins, steps decisionStepCases, sink func(model.Event)) error {
	again := false
	decision, err := underDocumentSchema(ctx, artifactID, func() (carryDecision, error) {
		schema := pmdoc.ServedSchema()
		read := rendered.tree
		if again {
			read = nil
		}
		again = true
		return decideCarry(ctx, logger, tx, artifactID, schema, rendered.markdown, read, rendered.layout, newest, steps)
	})
	switch {
	case err != nil:
		return err
	case decision.unreadable != nil:
		return skipUnreadableVersion(logger, artifactID, number, decision.unreadable)
	case decision.reason == "":
		return nil
	}
	if len(decision.actors) != 0 {
		ctx = context.WithValue(ctx, copiedCarryActorsKey{}, decision.actors)
	}
	return writeCarriedReview(ctx, logger, tx, broker, gate, artifactID, number, newest, decision.reason, decision.origin, origins, sink)
}

type carryDecision struct {
	reason     string
	origin     int
	actors     []model.Actor
	unreadable error
}

func decideCarry(ctx context.Context, logger *slog.Logger, tx pgx.Tx, artifactID string, schema pmdoc.Schema, markdown string, tree *pmdoc.Node, rendering *pmdoc.Layout, newest model.ArtifactReview, steps decisionStepCases) (carryDecision, error) {
	layout, otherSchema := carryLayoutUnder(rendering, schema)
	if otherSchema {
		write := joinedLiveWrite(ctx, artifactID)
		defer write.wholeRenderAt("carryVerdict", wholeCauseSchemaInstall)()
		write.countWholeRender()
	}
	// kept for one release: decisions-step
	blocks := layout != nil && !steps.restore && !steps.conversion
	if tree == nil && !blocks {
		var err error
		if tree, err = pmdoc.ParseRendering(markdown); err != nil {
			return carryDecision{unreadable: err}, nil
		}
	}
	// The parent's decision names the child's exact versions, even after an equivalent edit.
	if newest.Kind == ReviewKindParentOwner {
		return carryDecision{}, nil
	}
	nodes, readable := versionAskNodes(tree, layout)
	shown, agrees, err := asksAgreeWithTheirNodes(ctx, tx, artifactID, nodes, readable)
	if err != nil || !agrees {
		return carryDecision{}, err
	}
	restored, err := restoresApprovedText(ctx, tx, artifactID, newest.Version, markdown, schema)
	if err != nil {
		return carryDecision{}, err
	}
	if restored {
		reason, origin := restoredReason(newest)
		return carryDecision{reason: reason, origin: origin}, nil
	}
	if len(shown.nodes) == 0 && !versionHoldsDecision(tree, layout) && !versionHoldsCheckMark(tree, layout) {
		return carryDecision{}, nil
	}
	if blocks {
		decision, whole, err := decideCarryFromBlocks(ctx, logger, tx, artifactID, schema, markdown, layout, newest, shown)
		if whole == "" {
			return decision, err
		}
		write := joinedLiveWrite(ctx, artifactID)
		defer write.wholeRenderAt("carryVerdict", whole)()
		write.countWholeRender()
		if tree == nil {
			if tree, err = pmdoc.ParseRendering(markdown); err != nil {
				return carryDecision{unreadable: err}, nil
			}
		}
	}
	approved, approvedText, otherRenderer, readable, err := approvedVersion(ctx, logger, tx, artifactID, newest.Version)
	if err != nil || !readable {
		return carryDecision{}, err
	}
	answered, err := answeredAskBlocks(ctx, tx, shown, approved)
	if err != nil {
		return carryDecision{}, err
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
		return carryDecision{unreadable: err}, nil
	}
	if !carried {
		return carryDecision{}, nil
	}
	return carryDecision{reason: fmt.Sprintf(carriedReasonPrefix, origin) + change, origin: origin, actors: copiedCarryActors(shown, askNodesOf(approved))}, nil
}

func decideCarryFromBlocks(ctx context.Context, logger *slog.Logger, tx pgx.Tx, artifactID string, schema pmdoc.Schema, markdown string, layout *pmdoc.Layout, newest model.ArtifactReview, shown versionAsks) (decision carryDecision, wholeCause string, err error) {
	approved, readable, err := approvedCarryOf(ctx, logger, tx, artifactID, newest.Version, schema)
	if err != nil || !readable {
		return carryDecision{}, "", err
	}
	if approved.schema != schema {
		return carryDecision{}, wholeCauseSchemaInstall, nil
	}
	answered, err := answeredCarryAskBlocks(ctx, tx, shown, approved.closing)
	if err != nil {
		return carryDecision{}, "", err
	}
	input := carryInput{approverAnswered: approverAnswers(shown, newest), answered: answered}
	origin := approvalOrigin(newest)
	if origin != newest.Version {
		input.carriedTo = newest.Version
	}
	change, carried, err := carryVerdictFromBlocks(approved, layout, markdown, input, carryCases[:])
	var whole *pmdoc.CarryWholeError
	switch {
	case errors.As(err, &whole):
		return carryDecision{}, whole.Cause, nil
	case err != nil:
		return carryDecision{unreadable: err}, "", nil
	case !carried:
		return carryDecision{}, "", nil
	}
	return carryDecision{reason: fmt.Sprintf(carriedReasonPrefix, origin) + change, origin: origin, actors: copiedCarryActors(shown, approved.asks)}, "", nil
}

func versionAskNodes(tree *pmdoc.Node, layout *pmdoc.Layout) (map[string]*pmdoc.Node, bool) {
	if layout != nil {
		return layout.CarryAskNodes()
	}
	return askNodes(tree)
}

func versionHoldsDecision(tree *pmdoc.Node, layout *pmdoc.Layout) bool {
	if layout != nil {
		held, _ := layout.HoldsDecision()
		return held
	}
	return holdsDecision(tree)
}

func versionHoldsCheckMark(tree *pmdoc.Node, layout *pmdoc.Layout) bool {
	if layout != nil {
		ids, _ := layout.MarkedCheckIDs()
		return len(ids) > 0
	}
	return holdsCheckMark(tree)
}

func askNodesOf(tree *pmdoc.Node) map[string]*pmdoc.Node {
	nodes, _ := askNodes(tree)
	return nodes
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

func asksAgreeWithTheirNodes(ctx context.Context, tx pgx.Tx, artifactID string, nodes map[string]*pmdoc.Node, readable bool) (versionAsks, bool, error) {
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

type copiedCarryActorsKey struct{}

// CopiedCarryActors names the people whose decisions a carry is applying to a copy.
// These are not document authors. The caller must not modify the slice.
func CopiedCarryActors(ctx context.Context) []model.Actor {
	actors, _ := ctx.Value(copiedCarryActorsKey{}).([]model.Actor)
	return actors
}

func copiedCarryActors(shown versionAsks, before map[string]*pmdoc.Node) []model.Actor {
	if len(shown.sources) == 0 {
		return nil
	}
	var actors []model.Actor
	for id, source := range shown.sources {
		current := shown.nodes[id]
		if old := before[id]; old != nil && !copiedStateChanged(old, current) {
			continue
		}
		ask := onItsNode(source.ask, shown.answers)
		switch {
		case ask.Answer != nil:
			actors = append(actors, model.Actor{Kind: "user", ID: ask.Answer.User})
		case ask.Resolution != nil:
			actors = append(actors, ask.Resolution.Actor)
		}
	}
	return actors
}

func copiedStateChanged(old, current *pmdoc.Node) bool {
	for _, key := range pmdoc.ServerAttributesInMarkdown(current.Type) {
		if !reflect.DeepEqual(old.Attrs.Block[key], current.Attrs.Block[key]) {
			return true
		}
	}
	return false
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
		// kept for one release: catch-up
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
	if gate == nil {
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
	if breaks, err := gate(ctx, tx, request, model.AskApprovalDocument{ArtifactID: artifactID, Version: number}); err != nil || breaks {
		return err
	}
	artifact, spec, err := reviewedArtifact(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	kind := cmp.Or(review.Kind, ReviewKindPerson)
	if open != nil {
		closes, err := namedDocumentsApproved(ctx, tx, open.Approval.Documents, artifactID,
			kind == ReviewKindPerson && carriedAtNamedVersion(open, artifactID, number), queueFor(ctx, tx))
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
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		return queueReview(logger, b, broker, artifact, number, "approved", kind, review.Actor, &reason, askID, &carries, nil, func(_ model.ArtifactReview, event model.Event) {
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

func restoresApprovedText(ctx context.Context, tx pgx.Tx, artifactID string, earlier int, markdown string, schema pmdoc.Schema) (bool, error) {
	stored, stamp, declared, err := readVersionText(ctx, tx, artifactID, earlier, &markdown)
	if err != nil {
		return false, err
	}
	if stored == nil {
		return false, nil
	}
	return *stored == markdown || pmdoc.OtherRenderer(stamp) && approvedCarryReadsAs(ctx, artifactID, earlier, *stored, markdown, stamp, declared, schema), nil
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
		answered, refs.AskIndexedText(answered, false), answer.At, false, model.ReferenceChanges{})
	if err != nil {
		return fmt.Errorf("index the parts of approval ask %s: %w", ask.ID, err)
	}
	unsentAsks(ctx, tx).KeepApproval(artifactID, &answered)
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

func WithoutAskBlocks(node *pmdoc.Node) *pmdoc.Node {
	cut, _ := withoutBlocksFilled(node, func(child *pmdoc.Node) bool { return pmdoc.TypeWaitsOnPerson(child.Type) })
	return cut
}
