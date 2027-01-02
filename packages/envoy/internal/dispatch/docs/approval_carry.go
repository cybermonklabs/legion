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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func storedReview(ctx context.Context, tx pgx.Tx, artifactID string) (*model.ArtifactReview, error) {
	newest, err := NewestReview(ctx, tx, artifactID)
	if err == nil {
		queueFor(ctx, tx).keepStoredReview(artifactID, newest)
	}
	return newest, err
}

func (s *Service) carryApproval(ctx context.Context, tx pgx.Tx, artifactID string, version model.Version, rendered renderedTree, sink func(model.Event)) error {
	if err := refuseSecondCarry(ctx, tx, artifactID); err != nil {
		return err
	}
	newest, err := storedReview(ctx, tx, artifactID)
	if err != nil || newest == nil || newest.State != "approved" {
		return err
	}
	return s.carryStandingApproval(ctx, tx, artifactID, version, rendered, *newest, sink)
}

func (s *Service) carryStandingApproval(ctx context.Context, tx pgx.Tx, artifactID string, version model.Version, rendered renderedTree, newest model.ArtifactReview, sink func(model.Event)) error {
	return carryNewestApproval(ctx, s.logger, tx, s.events, s.gate(), artifactID, version, rendered, newest, sink)
}

func CarryUploadedApproval(ctx context.Context, tx pgx.Tx, broker *events.Broker, gate FormGate, artifactID string, version model.Version, markdown string, tree *pmdoc.Node) error {
	if err := refuseSecondCarry(ctx, tx, artifactID); err != nil {
		return err
	}
	newest, err := storedReview(ctx, tx, artifactID)
	if err != nil || newest == nil || newest.State != "approved" {
		return err
	}
	return carryNewestApproval(ctx, ledgerFrom(ctx).logger(), tx, broker, gate, artifactID, version, renderedTree{markdown: markdown, tree: tree}, *newest, eventSink(ctx))
}

func carryNewestApproval(ctx context.Context, logger *slog.Logger, tx pgx.Tx, broker *events.Broker, gate FormGate, artifactID string, version model.Version, rendered renderedTree, newest model.ArtifactReview, sink func(model.Event)) error {
	decision, err := repeatUnderDocumentSchema(ctx, artifactID, func(overtaken bool) (carryDecision, error) {
		judged := rendered
		if judged.tree == nil {
			parsed, err := pmdoc.ParseRendering(rendered.markdown)
			if err != nil {
				return carryDecision{unreadable: err}, nil
			}
			judged.tree, overtaken = parsed, false
		}
		return decideCarry(ctx, logger, tx, artifactID, judged, overtaken, newest)
	})
	switch {
	case err != nil:
		return err
	case decision.unreadable != nil:
		return skipUnreadableVersion(logger, artifactID, version.Number, decision.unreadable)
	case decision.reason == "":
		return nil
	}
	if len(decision.actors) != 0 {
		ctx = context.WithValue(ctx, copiedCarryActorsKey{}, decision.actors)
	}
	return writeCarriedReview(ctx, logger, tx, broker, gate, artifactID, version, newest, decision.reason, decision.origin, sink)
}

type carryDecision struct {
	reason     string
	origin     int
	actors     []model.Actor
	unreadable error
}

func decideCarry(ctx context.Context, logger *slog.Logger, tx pgx.Tx, artifactID string, rendered renderedTree, overtaken bool, newest model.ArtifactReview) (carryDecision, error) {
	// The parent's decision names the child's exact versions, even after an equivalent edit: it carries
	// over an edit of how the child's work runs alone, never over a restore, an answer or a mark.
	parent := newest.Kind == ReviewKindParentOwner
	cases := carryCases[:]
	if parent {
		cases = executionCarryCases
	}
	tree := rendered.tree
	shown, agrees, err := asksAgreeWithTheirNodes(ctx, tx, artifactID, tree)
	if err != nil || !agrees {
		return carryDecision{}, err
	}
	if !parent {
		restored, from, err := restoresApprovedText(ctx, tx, artifactID, newest, rendered.markdown)
		if err != nil {
			return carryDecision{}, err
		}
		if restored {
			reason, origin := restoredReason(newest, from)
			return carryDecision{reason: reason, origin: origin}, nil
		}
	}
	if !provedByItsText(overtaken, rendered.markdown, tree) || len(shown.nodes) == 0 && !holdsDecision(tree) && !holdsBlockOf(tree, "check", "requirement") {
		return carryDecision{}, nil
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
	}
	origin := approvalOrigin(newest)
	if origin != newest.Version {
		input.carriedTo = newest.Version
	}
	change, carried, err := carryVerdictOver(input, cases)
	if err != nil {
		return carryDecision{unreadable: err}, nil
	}
	if !carried {
		return carryDecision{}, nil
	}
	return carryDecision{reason: fmt.Sprintf(carriedReasonPrefix, origin) + change, origin: origin, actors: copiedCarryActors(shown, approved)}, nil
}

func restoredReason(newest model.ArtifactReview, from int) (string, int) {
	origin := approvalOrigin(newest)
	if from == origin {
		return fmt.Sprintf(restoreReason, origin), origin
	}
	return fmt.Sprintf(restoreCarriedReason, origin, from), origin
}

func approvalOrigin(newest model.ArtifactReview) int {
	if newest.CarriesVersion != nil {
		return *newest.CarriesVersion
	}
	return newest.Version
}

type versionAsks struct {
	nodes   map[string]*pmdoc.Node
	rows    map[string]asks.Ask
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

type copiedCarryActorsKey struct{}

// CopiedCarryActors names the people whose decisions a carry is applying to a copy.
// These are not document authors. The caller must not modify the slice.
func CopiedCarryActors(ctx context.Context) []model.Actor {
	actors, _ := ctx.Value(copiedCarryActorsKey{}).([]model.Actor)
	return actors
}

func copiedCarryActors(shown versionAsks, approved *pmdoc.Node) []model.Actor {
	if len(shown.sources) == 0 {
		return nil
	}
	before, _ := askNodes(approved)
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

func copyAgreesWithItsSource(node *pmdoc.Node, source copiedSource, onNode asks.Ask) bool {
	if _, flagged := pmdoc.AskOf(node).Invalid(); flagged {
		return false
	}
	return showsItsAsksState(node, source.ask, onNode, source.document)
}

func askAgreesWithItsNode(node *pmdoc.Node, ask, onNode asks.Ask) bool {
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
	return err == nil && block.asks(ask.Previous())
}

func showsItsAsksState(node *pmdoc.Node, ask, onNode asks.Ask, copied string) bool {
	return !withoutStoredAskAttributes(attributesOf(node)) ||
		// kept for one release: stored-ask-state
		!keptAskState(onNode, copied)(attributesOf(node)) ||
		// kept for one release: stored-ask-state
		!keptAskState(ask, copied)(attributesOf(node))
}

func attributesOf(node *pmdoc.Node) *pmdoc.Node {
	attributes := node.Attrs
	attributes.Block = maps.Clone(attributes.Block)
	return &pmdoc.Node{Type: node.Type, Attrs: attributes}
}

// writeCarriedReview writes the approval review again for version, and the answer that it gives to an open request. It stays
// the approver's, and the authors of version are its causes: their edits brought it about.
func writeCarriedReview(ctx context.Context, logger *slog.Logger, tx pgx.Tx, broker *events.Broker, gate FormGate, artifactID string, version model.Version, review model.ArtifactReview, reason string, carries int, sink func(model.Event)) error {
	if gate == nil {
		return nil
	}
	actor := review.Actor.After(version.Authors...)
	var askID *string
	unsent, lock, err := lockedAsks(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	open, err := asks.OpenRequest(ctx, unsent, lock, artifactID)
	if err != nil {
		return err
	}
	var request *model.AskApproval
	if open != nil {
		request = open.Approval
	}
	breaks, err := underDocumentSchema(ctx, artifactID, func() (bool, error) {
		return gate(ctx, tx, request, model.AskApprovalDocument{ArtifactID: artifactID, Version: version.Number})
	})
	if err != nil || breaks {
		return err
	}
	artifact, err := reviewedArtifact(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	kind := cmp.Or(review.Kind, ReviewKindPerson)
	// A parent's approval answers no person's request: the request stays open for the person, as the
	// parent approval route leaves it.
	if open != nil && kind != ReviewKindParentOwner {
		closes, err := namedDocumentsApproved(ctx, tx, open.Approval.Documents, artifactID,
			kind == ReviewKindPerson && carriedAtNamedVersion(open, artifactID, version.Number), queueFor(ctx, tx))
		if err != nil {
			return err
		}
		if closes {
			answeredAt, err := transactionNow(ctx, tx)
			if err != nil {
				return err
			}
			answer := model.AskAnswer{User: review.Actor.ID, Selected: []string{ApprovalOptionApprove}, Text: &reason, At: answeredAt.UTC()}
			_, answered, err := asks.Settle(ctx, unsent, lock, open.ID, asks.NowCarried(answer, actor))
			if err != nil {
				return fmt.Errorf("answer approval ask: %w", err)
			}
			if err := appendAskEvent(ctx, tx, broker, answered); err != nil {
				return err
			}
		}
		askID = &open.ID
	}
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		// A parent's approval carried keeps the parent that gave it, which the standing approval read checks.
		return queueReview(logger, b, broker, artifact, version.Number, "approved", kind, actor, &reason, askID, &carries, review.ParentIssueKey, func(_ model.ArtifactReview, event model.Event) {
			sink(event)
		})
	}); err != nil {
		return err
	}
	return recordPendingReview(ctx, tx, artifactID, model.ArtifactReview{
		ArtifactID:     artifactID,
		Version:        version.Number,
		State:          "approved",
		Kind:           kind,
		CarriesVersion: &carries,
		Actor:          review.Actor,
		Reason:         &reason,
		AskID:          askID,
		ParentIssueKey: review.ParentIssueKey,
	})
}

func restoresApprovedText(ctx context.Context, tx pgx.Tx, artifactID string, newest model.ArtifactReview, markdown string) (bool, int, error) {
	for _, earlier := range approvedTextVersions(newest) {
		restored, err := restoresVersionText(ctx, tx, artifactID, earlier, markdown)
		if err != nil {
			return false, 0, err
		}
		if restored {
			return true, earlier, nil
		}
	}
	return false, 0, nil
}

func restoresVersionText(ctx context.Context, tx pgx.Tx, artifactID string, number int, markdown string) (bool, error) {
	stored, stamp, declared, _, err := readVersionText(ctx, tx, artifactID, number, &markdown)
	if err != nil {
		return false, err
	}
	return stored != nil && holdsRendering(*stored, stamp, declared, markdown), nil
}

func approvedTextVersions(newest model.ArtifactReview) []int {
	if origin := approvalOrigin(newest); origin != newest.Version {
		return []int{newest.Version, origin}
	}
	return []int{newest.Version}
}

func carriedAtNamedVersion(open *asks.Ask, carried string, version int) bool {
	named := open.Approval.Document(carried)
	return named == nil || named.Version == version
}

func holdsNewerContent(err error) bool { return errors.Is(err, pmdoc.ErrUnknownElement) }

func skipUnreadableVersion(logger *slog.Logger, artifactID string, number int, err error) error {
	if holdsNewerContent(err) {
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

func WithoutAskBlocks(node *pmdoc.Node) *pmdoc.Node {
	cut, _ := withoutBlocksFilled(node, func(child *pmdoc.Node) bool { return pmdoc.TypeWaitsOnPerson(child.Type) })
	return cut
}
