package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func captureCarryRendering(ctx context.Context, rendered renderedTree) (renderedTree, pmdoc.SchemaContext) {
	schema := schemaContextOf(ctx)
	if rendered.schema != nil {
		facts := rendered.schema.Facts()
		rendered.layout, rendered.tasks = facts.Layout, facts.Tasks
		schema = facts.Context
	} else if rendered.layout != nil {
		schema = rendered.layout.SchemaContext()
	}
	rendered.schema = nil
	return rendered, schema
}

func captureCarryPair(ctx context.Context, rendered renderedTree, input carryInput) (renderedTree, carryInput, error) {
	approved, err := input.approvedSide()
	if err != nil {
		return renderedTree{}, carryInput{}, err
	}
	versionFacts, approvedFacts := pmdoc.CaptureSchemaRenderingPair(rendered.schema, approved.schema)
	if rendered.schema != nil {
		rendered.layout, rendered.tasks = versionFacts.Layout, versionFacts.Tasks
		input.context = versionFacts.Context
	} else if rendered.layout != nil {
		input.context = rendered.layout.SchemaContext()
	} else {
		input.context = schemaContextOf(ctx)
	}
	if !input.context.EqualEffective(approvedFacts.Context) {
		return renderedTree{}, carryInput{}, fmt.Errorf("carry renderings have different captured schema contexts")
	}
	input.approvedFacts = &approvedFacts
	rendered.schema = nil
	return rendered, input, nil
}

func storedTreeForSchema(schema pmdoc.SchemaContext, stored versions.Stored) (*pmdoc.Node, error) {
	if err := schema.AdmitDeclared(stored.SchemaVersion); err != nil {
		return nil, err
	}
	return schema.ParseRendering(stored.Text)
}

func holdsMarkedCheck(rendered renderedTree) bool {
	if blocks, measured := rendered.layout.MarkedCheckBlocks(); measured {
		return len(blocks) > 0
	}
	return holdsCheckMark(rendered.tree)
}

func holdsRenderedDecision(rendered renderedTree) bool {
	if rendered.layout != nil {
		for _, offset := range rendered.offsets {
			if offset.Type == decisionType {
				return true
			}
		}
		return false
	}
	return holdsDecision(rendered.tree)
}

func approvedCarryVersion(ctx context.Context, logger *slog.Logger, tx pgx.Tx, artifactID string, number int) (carryInput, bool, error) {
	production := pmdoc.BeginSchemaProduction()
	defer production.Close()
	ledgerFrom(ctx).holdSchemaUse()
	schema := production.Context()
	if number < 1 {
		return carryInput{}, false, nil
	}
	version := rereadVersion{artifactID: artifactID, number: number, cause: wholeCauseApprovedVersion, approved: true}
	entry := rereadEntryOf(ctx, tx, version)
	var hasMarkdown bool
	var stamp, declared *int
	var sum []byte
	if err := tx.QueryRow(ctx, `select `+versions.IsWhole("v")+`, v.renderer_version, `+versions.SchemaVersionOf("v")+`,
		case when $3::boolean and `+versions.IsWhole("v")+` then sha256(convert_to(`+versions.TextOf("v")+`, 'UTF8')) end
		from artifact_versions v where v.artifact_id = $1 and v.number = $2`, artifactID, number, entry != nil).Scan(&hasMarkdown, &stamp, &declared, &sum); err != nil {
		return carryInput{}, false, fmt.Errorf("read document version %d: %w", number, err)
	}
	if !hasMarkdown {
		return carryInput{}, false, nil
	}
	if declared != nil {
		if err := schema.AdmitDeclared(*declared); err != nil {
			return carryInput{}, false, skipUnreadableVersion(logger, artifactID, number, err)
		}
	}
	if entry != nil && !bytes.Equal(sum, entry.storedSum[:]) {
		entry = nil
	}
	if entry != nil {
		if err := entry.prepareUse(ctx, production); err != nil {
			return carryInput{}, false, err
		}
	}
	if entry != nil && entry.rendersAsStored {
		rereadKeep(ctx, tx, version, entry)
		return carryInput{approvedText: entry.text, approvedOtherRenderer: pmdoc.OtherRenderer(stamp), facts: func() (*rereadEntry, error) { return entry, nil }}, true, nil
	}
	stored, err := versions.Text(ctx, tx, artifactID, number)
	if err != nil {
		return carryInput{}, false, fmt.Errorf("read document version %d: %w", number, err)
	}
	version.stored = stored.Text
	if entry != nil {
		rereadKeep(ctx, tx, version, entry)
	} else {
		entry, err = rereadFactsFromProduction(ctx, tx, version, production)
		if err != nil {
			return carryInput{}, false, skipUnreadableVersion(logger, artifactID, number, err)
		}
	}
	return carryInput{approvedText: stored.Text, approvedOtherRenderer: pmdoc.OtherRenderer(stamp), facts: func() (*rereadEntry, error) { return entry, nil }}, true, nil
}

func (input carryInput) approvedSide() (*rereadEntry, error) {
	if input.facts == nil {
		return nil, fmt.Errorf("%w: carry has no captured approved rendering", pmdoc.ErrSchema)
	}
	return input.facts()
}

func answeredCarryAskBlocks(ctx context.Context, tx pgx.Tx, shown versionAsks, closing map[string]bool, schema pmdoc.SchemaContext) (map[string]bool, error) {
	var ids []string
	for id, node := range shown.nodes {
		if closing[id] || closesWithReadingsForSchema(schema, node) {
			ids = append(ids, id)
		}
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

func carryVerdictFromBlocks(input carryInput, cases []carryCase) (string, bool, error) {
	approved, err := input.approvedSide()
	if err != nil || !input.approvedOtherRenderer && !approved.rendersAsStored {
		return "", false, err
	}
	if input.approvedFacts == nil {
		facts := approved.schema.Facts()
		input.approvedFacts = &facts
	}
	approvedLayout := input.approvedFacts.Layout
	if input.context.Identity() == (pmdoc.StoredTaskContext{}) {
		input.context = approvedLayout.SchemaContext()
	}
	if !input.context.EqualEffective(approvedLayout.SchemaContext()) || !input.context.EqualEffective(input.layout.SchemaContext()) {
		return "", false, fmt.Errorf("%w: carry renderings have different captured contexts", pmdoc.ErrSchema)
	}
	typed := approved.typed
	if !input.context.EqualEffective(approved.sourceContext) {
		typed = nil
	}
	compare := func(mask pmdoc.CarryMask) (pmdoc.CarryStream, pmdoc.CarryStream, error) {
		opts := pmdoc.CarryOptions{Mask: mask, ApproverAnswered: input.approverAnswered, Answered: input.answered, ApprovedMarks: approved.checkMarks, Typed: typed}
		a, err := approvedLayout.CarryStream(approved.text, approved.offsets, opts)
		if err != nil {
			return a, pmdoc.CarryStream{}, err
		}
		opts.Version, opts.Typed = true, nil
		n, err := input.layout.CarryStream(input.markdown, input.offsets, opts)
		return a, n, err
	}
	var mask pmdoc.CarryMask
	for _, carried := range cases {
		mask |= carried.mask
	}
	a, n, err := compare(mask)
	if err != nil {
		return wholeCarryForGuard(input, cases, err)
	}
	if !a.Took && !n.Took || !a.Equal(n) {
		return "", false, nil
	}
	standing := n.TypedIDs()
	for id := range a.TypedIDs() {
		if _, stands := standing[id]; !stands {
			return "", false, nil
		}
	}
	var changes []string
	for _, carried := range cases {
		if carried.mask == 0 {
			continue
		}
		a, n, err := compare(mask &^ carried.mask)
		if err != nil {
			return wholeCarryForGuard(input, cases, err)
		}
		if a.Equal(n) {
			mask &^= carried.mask
		} else {
			changes = append(changes, carried.change)
		}
	}
	if len(changes) == 0 {
		return "", false, nil
	}
	if input.carriedTo > 0 {
		return strings.Join(changes, ", and ") + fmt.Sprintf(carriedChainReasonEnd, input.carriedTo), true, nil
	}
	return strings.Join(changes, ", and ") + carriedReasonEnd, true, nil
}

func wholeCarryForGuard(input carryInput, cases []carryCase, err error) (string, bool, error) {
	var whole *pmdoc.CarryWholeError
	if !errors.As(err, &whole) {
		return "", false, err
	}
	if holdsUnreadBlock(input.version) {
		if input.version, err = filledVersion(input.version, input.read); err != nil {
			return "", false, fmt.Errorf("the carry needs a whole tree (%s): %w", whole.Cause, err)
		}
	}
	if input.approved == nil {
		approved, readErr := input.approvedSide()
		if readErr != nil {
			return "", false, readErr
		}
		if input.approved, err = approved.originalTree(); err != nil {
			return "", false, err
		}
	}
	defer wholeRenderAt("carryVerdict", whole.Cause)()
	return carryVerdictOver(input, cases)
}

func filledVersion(tree *pmdoc.Node, read func(tops map[int]struct{}) (map[int]*pmdoc.Node, error)) (*pmdoc.Node, error) {
	unread := map[int]struct{}{}
	for index, child := range tree.Children {
		if child.Unfilled() {
			unread[index] = struct{}{}
		}
	}
	if read == nil {
		return nil, fmt.Errorf("%w: %d top-level blocks the edit never read, and the carry's caller reads none", pmdoc.ErrStandIn, len(unread))
	}
	blocks, err := read(unread)
	if err != nil {
		return nil, err
	}
	filled := *tree
	filled.Children = slices.Clone(tree.Children)
	for index := range unread {
		block := blocks[index]
		if block == nil {
			return nil, fmt.Errorf("%w: the carry's read answered no block for top-level block %d", pmdoc.ErrStandIn, index)
		}
		filled.Children[index] = block
	}
	return &filled, nil
}
