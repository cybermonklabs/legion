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

func (s *Service) carryApproval(ctx context.Context, tx pgx.Tx, artifactID string, version model.Version, rendered renderedTree, read func(tops map[int]struct{}) (map[int]*pmdoc.Node, error), steps decisionStepCases, sink func(model.Event)) error {
	if err := refuseSecondCarry(ctx, tx, artifactID); err != nil {
		return err
	}
	newest, err := NewestReview(ctx, tx, artifactID)
	if err != nil || newest == nil || newest.State != "approved" {
		return err
	}
	return carryNewestApproval(ctx, s.logger, tx, s.events, s.gate(), artifactID, version.Number, rendered, read, *newest, s.origins, steps, sink)
}

func (s *Service) carryStandingApproval(ctx context.Context, tx pgx.Tx, artifactID string, number int, rendered renderedTree, newest model.ArtifactReview, steps decisionStepCases, sink func(model.Event)) error {
	return carryNewestApproval(ctx, s.logger, tx, s.events, s.gate(), artifactID, number, rendered, nil, newest, s.origins, steps, sink)
}

// carryBlockReader answers owned top-level blocks the edit never read, which tree represents
// with pmdoc.StandIn nodes. Comparisons that need those nodes read them from the state this
// transaction's write left, inside one speculation that restores it (readTopLevelBlocks).
// Each block is read once, even when several comparisons request it.
func (s *Service) carryBlockReader(ctx context.Context, artifactID string, tree *pmdoc.Node) func(tops map[int]struct{}) (map[int]*pmdoc.Node, error) {
	read := map[int]*pmdoc.Node{}
	return func(tops map[int]struct{}) (map[int]*pmdoc.Node, error) {
		var unread map[int]struct{}
		for top := range tops {
			if _, held := read[top]; held {
				continue
			}
			if unread == nil {
				unread = make(map[int]struct{}, len(tops))
			}
			unread[top] = struct{}{}
		}
		if len(unread) == 0 {
			return read, nil
		}
		write := joinedLiveWrite(ctx, artifactID)
		if write == nil {
			return nil, fmt.Errorf("%w: the carry verdict reads %d top-level blocks the edit never read, and the transaction holds no write of %s", pmdoc.ErrStandIn, len(unread), artifactID)
		}
		blocks, err := s.readTopLevelBlocks(ctx, write, tree, unread)
		if err != nil {
			return nil, err
		}
		maps.Copy(read, blocks)
		return read, nil
	}
}

func CarryUploadedApproval(ctx context.Context, tx pgx.Tx, broker *events.Broker, gate FormGate, artifactID string, number int, markdown string, tree *pmdoc.Node, origins text.Origins) error {
	if err := refuseSecondCarry(ctx, tx, artifactID); err != nil {
		return err
	}
	newest, err := NewestReview(ctx, tx, artifactID)
	if err != nil || newest == nil || newest.State != "approved" {
		return err
	}
	production := pmdoc.BeginSchemaProduction()
	defer production.Close()
	logger := ledgerFrom(ctx).logger()
	rendered := renderedTree{tree: tree, markdown: markdown}
	schema := production.Context()
	if ledger := ledgerFrom(ctx); ledger != nil {
		if written, held := ledger.wholeTexts[artifactID]; held && written.markdown == markdown {
			rendered.schema = written.schema
			schema = written.schema.SourceContext()
		}
	}
	if tree == nil || rendered.schema == nil {
		if tree, err = schema.ParseRendering(markdown); err != nil {
			return skipUnreadableVersion(logger, artifactID, number, err)
		}
		rendered.tree = tree
	}
	ctx = context.WithValue(ctx, schemaContextKey{}, schema)
	return carryNewestApproval(ctx, logger, tx, broker, gate, artifactID, number, rendered, nil, *newest, origins, decisionStepCases{}, eventSink(ctx))
}

func carryNewestApproval(ctx context.Context, logger *slog.Logger, tx pgx.Tx, broker *events.Broker, gate FormGate, artifactID string, number int, rendered renderedTree, read func(tops map[int]struct{}) (map[int]*pmdoc.Node, error), newest model.ArtifactReview, origins text.Origins, steps decisionStepCases, sink func(model.Event)) error {
	if newest.Kind == ReviewKindParentOwner {
		return nil
	}
	initial, schema := captureCarryRendering(ctx, rendered)
	tree := initial.tree
	shown, agrees, err := asksAgreeWithTheirNodesForSchema(ctx, tx, artifactID, initial, read, schema)
	if err != nil || !agrees {
		return err
	}
	restored, err := restoresApprovedText(context.WithValue(ctx, schemaContextKey{}, schema), tx, artifactID, newest.Version, rendered.markdown)
	if err != nil {
		return err
	}
	if restored {
		reason, origin := restoredReason(newest)
		return writeCarriedReview(ctx, logger, tx, broker, gate, artifactID, number, newest, reason, origin, origins, sink)
	}
	if len(shown.nodes) == 0 && !holdsRenderedDecision(initial) && !holdsMarkedCheck(initial) {
		return nil
	}
	var input carryInput
	input.context = schema
	var approvedAsks func() map[string]*pmdoc.Node
	if steps.restore || steps.conversion || rendered.layout == nil {
		rendered = initial
		approved, approvedText, otherRenderer, readable, err := approvedVersion(context.WithValue(ctx, schemaContextKey{}, schema), logger, tx, artifactID, newest.Version)
		if err != nil || !readable {
			return err
		}
		answered, err := answeredAskBlocksForSchema(ctx, tx, shown, approved, schema)
		if err != nil {
			return err
		}
		input = carryInput{context: schema, approved: approved, approvedText: approvedText, approvedOtherRenderer: otherRenderer, answered: answered}
		if steps.restore {
			input.restored = restoredAskBlocksForSchema(schema, approved, tree, steps.restored, steps.restoredShaped)
		}
		approvedAsks = func() map[string]*pmdoc.Node {
			nodes, _ := askNodesForSchema(schema, approved)
			return nodes
		}
	} else {
		var readable bool
		input, readable, err = approvedCarryVersion(ctx, logger, tx, artifactID, newest.Version)
		if err != nil || !readable {
			return err
		}
		rendered, input, err = captureCarryPair(ctx, rendered, input)
		if err != nil {
			return err
		}
		if !schema.EqualEffective(input.context) {
			shown, agrees, err = carryAsksRecaptured(shown, rendered, read, input.context)
			if err != nil || !agrees {
				return err
			}
		}
		approved, err := input.approvedSide()
		if err != nil {
			return err
		}
		closing := approved.closing
		if !input.context.EqualEffective(approved.sourceContext) {
			closing = input.approvedFacts.Layout.CarryClosingAsks()
		}
		input.answered, err = answeredCarryAskBlocks(ctx, tx, shown, closing, input.context)
		if err != nil {
			return err
		}
		approvedAsks = func() map[string]*pmdoc.Node {
			nodes, _ := input.approvedFacts.Layout.CarryAskNodes()
			return nodes
		}
	}
	input.version, input.approverAnswered = tree, approverAnswers(shown, newest)
	input.decided, input.steps = decidedAskBlocks(shown), steps
	input.markdown, input.offsets, input.layout, input.read = rendered.markdown, rendered.offsets, rendered.layout, read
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
	if actors := copiedCarryActorsForSchema(input.context, shown, approvedAsks); len(actors) != 0 {
		ctx = context.WithValue(ctx, copiedCarryActorsKey{}, actors)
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

func asksAgreeWithTheirNodes(ctx context.Context, tx pgx.Tx, artifactID string, rendered renderedTree, readBlocks func(tops map[int]struct{}) (map[int]*pmdoc.Node, error)) (versionAsks, bool, error) {
	return asksAgreeWithTheirNodesForSchema(ctx, tx, artifactID, rendered, readBlocks, schemaContextOf(ctx))
}

func asksAgreeWithTheirNodesForSchema(ctx context.Context, tx pgx.Tx, artifactID string, rendered renderedTree, readBlocks func(tops map[int]struct{}) (map[int]*pmdoc.Node, error), schema pmdoc.SchemaContext) (versionAsks, bool, error) {
	nodes, readable, err := versionAskNodesForSchema(rendered, readBlocks, schema)
	if err != nil {
		return versionAsks{}, false, err
	}
	if !readable || len(nodes) == 0 {
		return versionAsks{}, readable, nil
	}
	blocks := make([]askBlock, 0, len(nodes))
	for _, node := range nodes {
		if block, err := parseAskBlockForSchema(schema, node); err == nil {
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
			if !askAgreesWithItsNodeForSchema(schema, node, ask, onItsNode(ask, answers)) {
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

func carryAsksRecaptured(shown versionAsks, rendered renderedTree, read func(map[int]struct{}) (map[int]*pmdoc.Node, error), schema pmdoc.SchemaContext) (versionAsks, bool, error) {
	nodes, readable, err := versionAskNodesForSchema(rendered, read, schema)
	if err != nil || !readable {
		return shown, false, err
	}
	for id, node := range nodes {
		if ask, indexed := shown.rows[id]; indexed {
			if !askAgreesWithItsNodeForSchema(schema, node, ask, onItsNode(ask, shown.answers)) {
				return shown, false, nil
			}
			continue
		}
		source, copied := shown.sources[id]
		if !copied || !copyAgreesWithItsSource(node, source, onItsNode(source.ask, shown.answers)) {
			return shown, false, nil
		}
	}
	shown.nodes = nodes
	return shown, true, nil
}

func carryAsksStillAgree(shown versionAsks, rendered renderedTree, read func(map[int]struct{}) (map[int]*pmdoc.Node, error), schema pmdoc.SchemaContext) (bool, error) {
	_, agrees, err := carryAsksRecaptured(shown, rendered, read, schema)
	return agrees, err
}

type copiedCarryActorsKey struct{}

// CopiedCarryActors names the people whose decisions a carry is applying to a copy.
// These are not document authors. The caller must not modify the slice.
func CopiedCarryActors(ctx context.Context) []model.Actor {
	actors, _ := ctx.Value(copiedCarryActorsKey{}).([]model.Actor)
	return actors
}

func copiedCarryActors(shown versionAsks, approvedAsks func() map[string]*pmdoc.Node) []model.Actor {
	return copiedCarryActorsForSchema(pmdoc.CurrentSchemaContext(), shown, approvedAsks)
}

func copiedCarryActorsForSchema(schema pmdoc.SchemaContext, shown versionAsks, approvedAsks func() map[string]*pmdoc.Node) []model.Actor {
	if len(shown.sources) == 0 {
		return nil
	}
	before := approvedAsks()
	var actors []model.Actor
	for id, source := range shown.sources {
		current := shown.nodes[id]
		if old := before[id]; old != nil && !copiedStateChangedForSchema(schema, old, current) {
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
	return copiedStateChangedForSchema(pmdoc.CurrentSchemaContext(), old, current)
}

func copiedStateChangedForSchema(schema pmdoc.SchemaContext, old, current *pmdoc.Node) bool {
	for _, key := range schema.ServerAttributesInMarkdown(current.Type) {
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
	return answeredAskBlocksForSchema(ctx, tx, shown, approved, schemaContextOf(ctx))
}

func answeredAskBlocksForSchema(ctx context.Context, tx pgx.Tx, shown versionAsks, approved *pmdoc.Node, schema pmdoc.SchemaContext) (map[string]bool, error) {
	var before map[string]*pmdoc.Node
	read := false
	var ids []string
	for id, node := range shown.nodes {
		if !closesWithReadingsForSchema(schema, node) {
			if !read {
				before, _ = askNodesForSchema(schema, approved)
				read = true
			}
			if held, approvedHeld := before[id]; !approvedHeld || !closesWithReadingsForSchema(schema, held) {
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
	return closesWithReadingsForSchema(pmdoc.CurrentSchemaContext(), node)
}

func closesWithReadingsForSchema(schema pmdoc.SchemaContext, node *pmdoc.Node) bool {
	_, admitted := schema.TypedContent(node)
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

func versionAskNodes(rendered renderedTree, read func(tops map[int]struct{}) (map[int]*pmdoc.Node, error)) (map[string]*pmdoc.Node, bool, error) {
	return versionAskNodesForSchema(rendered, read, pmdoc.CurrentSchemaContext())
}

func versionAskNodesForSchema(rendered renderedTree, read func(tops map[int]struct{}) (map[int]*pmdoc.Node, error), schema pmdoc.SchemaContext) (map[string]*pmdoc.Node, bool, error) {
	if rendered.layout != nil {
		nodes, readable := rendered.layout.CarryAskNodes()
		return nodes, readable, nil
	}
	if !holdsUnreadBlock(rendered.tree) {
		nodes, readable := askNodesForSchema(schema, rendered.tree)
		return nodes, readable, nil
	}
	blocks := renderedAskBlocks(rendered.offsets)
	if len(blocks) == 0 {
		return nil, true, nil
	}
	placed, tops := topLevelBlocksOf(rendered.offsets, blocks)
	if tops != len(rendered.tree.Children) {
		return nil, false, fmt.Errorf("the carry placed the version's ask blocks among %d top-level blocks, against the tree's %d", tops, len(rendered.tree.Children))
	}
	holders := make(map[string]int, len(blocks))
	var unread map[int]struct{}
	for _, block := range blocks {
		if _, repeated := holders[block.id]; repeated {
			return nil, false, nil
		}
		top, found := placed[block.id]
		if !found {
			return nil, false, fmt.Errorf("the carry placed no top-level block for the version's ask block %s", block.id)
		}
		holders[block.id] = top
		if rendered.tree.Children[top].Unfilled() {
			if unread == nil {
				unread = make(map[int]struct{}, len(blocks))
			}
			unread[top] = struct{}{}
		}
	}
	var filled map[int]*pmdoc.Node
	if len(unread) > 0 {
		if read == nil {
			return nil, false, fmt.Errorf("%w: the carry reads %d top-level blocks the edit never read, and its caller reads none", pmdoc.ErrStandIn, len(unread))
		}
		var err error
		if filled, err = read(unread); err != nil {
			return nil, false, err
		}
	}
	nodes := make(map[string]*pmdoc.Node, len(holders))
	for id, top := range holders {
		holder := rendered.tree.Children[top]
		if holder.Unfilled() {
			holder = filled[top]
		}
		node := askBlockNodeOf(holder, id)
		if node == nil {
			return nil, false, fmt.Errorf("the carry found no ask block %s in top-level block %d of the version", id, top)
		}
		nodes[id] = node
	}
	return nodes, true, nil
}

func copyAgreesWithItsSource(node *pmdoc.Node, source copiedSource, onNode model.Ask) bool {
	if _, flagged := pmdoc.AskOf(node).Invalid(); flagged {
		return false
	}
	return showsItsAsksState(node, source.ask, onNode, source.document)
}

func askAgreesWithItsNode(node *pmdoc.Node, ask, onNode model.Ask) bool {
	return askAgreesWithItsNodeForSchema(pmdoc.CurrentSchemaContext(), node, ask, onNode)
}

func askAgreesWithItsNodeForSchema(schema pmdoc.SchemaContext, node *pmdoc.Node, ask, onNode model.Ask) bool {
	if _, flagged := pmdoc.AskOf(node).Invalid(); flagged {
		return false
	}
	if !showsItsAsksState(node, ask, onNode, "") {
		return false
	}
	if ask.State == asks.StateOpen {
		return true
	}
	block, err := parseAskBlockForSchema(schema, node)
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

func restoresApprovedText(ctx context.Context, tx pgx.Tx, artifactID string, earlier int, markdown string) (bool, error) {
	stored, stamp, declared, err := readVersionText(ctx, tx, artifactID, earlier, &markdown)
	if err != nil {
		return false, err
	}
	if stored == nil {
		return false, nil
	}
	version := rereadVersion{artifactID: artifactID, number: earlier, stored: *stored, cause: wholeCauseApprovedVersion, approved: true}
	if *stored == markdown {
		return true, nil
	}
	if !pmdoc.OtherRenderer(stamp) {
		return false, nil
	}
	schema := schemaContextOf(ctx)
	if schema.AdmitDeclared(declared) != nil {
		return false, nil
	}
	entry, err := rereadFacts(ctx, tx, version)
	return err == nil && entry.sum == pmdoc.RenderingSum(markdown), nil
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
	return askNodesForSchema(pmdoc.CurrentSchemaContext(), tree)
}

func askNodesForSchema(schema pmdoc.SchemaContext, tree *pmdoc.Node) (map[string]*pmdoc.Node, bool) {
	var nodes map[string]*pmdoc.Node
	repeated := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if !schema.TypeWaitsOnPerson(node.Type) {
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
	if tree, err = storedTreeForSchema(schemaContextOf(ctx), stored); err != nil {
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

func WithoutAskBlocks(node *pmdoc.Node) *pmdoc.Node {
	cut, _ := withoutBlocksFilled(node, func(child *pmdoc.Node) bool { return pmdoc.TypeWaitsOnPerson(child.Type) })
	return cut
}
