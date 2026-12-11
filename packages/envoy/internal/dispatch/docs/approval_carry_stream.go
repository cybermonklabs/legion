package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func holdsMarkedCheck(rendered renderedTree) bool {
	if rendered.layout != nil {
		return len(rendered.layout.MarkedCheckBlocks()) > 0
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

// approvedCarryVersion reads a version's immutable render records, not a retained whole tree.
// Both latest-version and approval comparisons populate the same two-slot room cache.
func approvedCarryVersion(ctx context.Context, logger *slog.Logger, tx pgx.Tx, artifactID string, number int) (carryInput, bool, error) {
	if number < 1 {
		return carryInput{}, false, nil
	}
	var stored *string
	var stamp *int
	if err := tx.QueryRow(ctx, `select markdown, renderer_version from artifact_versions where artifact_id = $1 and number = $2`, artifactID, number).Scan(&stored, &stamp); err != nil {
		return carryInput{}, false, fmt.Errorf("read document version %d: %w", number, err)
	}
	if stored == nil {
		return carryInput{}, false, nil
	}
	version := rereadVersion{artifactID: artifactID, number: number, stored: *stored, cause: wholeCauseApprovedVersion, approved: true}
	entry, err := rereadFacts(ctx, tx, version)
	if err != nil {
		return carryInput{}, false, skipUnreadableVersion(logger, artifactID, number, err)
	}
	return carryInput{approvedText: *stored, approvedOtherRenderer: pmdoc.OtherRenderer(stamp), facts: func() (*rereadEntry, error) { return entry, nil }}, true, nil
}

func (input carryInput) approvedSide() (*rereadEntry, error) {
	if input.facts != nil {
		return input.facts()
	}
	return rereadFactsOf(0, input.approvedText, input.approved, "")
}

// answeredCarryAskBlocks is answeredAskBlocks over the approved version's recorded closing
// facts. The new version's nodes are compact agreement facts from its layout too.
func answeredCarryAskBlocks(ctx context.Context, tx pgx.Tx, shown versionAsks, closing map[string]bool) (map[string]bool, error) {
	var ids []string
	for id, node := range shown.nodes {
		if closing[id] || closesWithReadings(node) {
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

// carryVerdictFromBlocks has the whole-tree oracle's case order and skip loop, but compares exact
// borrowed pieces. A new answer-set key never parses or renders the approved version again.
func carryVerdictFromBlocks(input carryInput, cases []carryCase) (string, bool, error) {
	approved, err := input.approvedSide()
	if err != nil || !input.approvedOtherRenderer && !approved.rendersAsStored {
		return "", false, err
	}
	compare := func(mask pmdoc.CarryMask) (pmdoc.CarryStream, pmdoc.CarryStream, error) {
		opts := pmdoc.CarryOptions{Mask: mask, ApproverAnswered: input.approverAnswered, Answered: input.answered, Unmarked: approved.unmarked, Typed: approved.typed}
		a, err := approved.layout.CarryStream(approved.text, approved.offsets, opts)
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
	for id := range a.Typed {
		if _, stands := n.Typed[id]; !stands {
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

// Only existing renderer guards reach the whole-tree oracle from a block verdict. Lifecycle
// restore/conversion writes choose that oracle directly; they are never an ordinary-edit guard.
func wholeCarryForGuard(input carryInput, cases []carryCase, err error) (string, bool, error) {
	var whole *pmdoc.CarryWholeError
	if !errors.As(err, &whole) {
		return "", false, err
	}
	if holdsUnreadBlock(input.version) {
		return "", false, fmt.Errorf("%w: the carry needs a whole tree (%s)", pmdoc.ErrStandIn, whole.Cause)
	}
	if input.approved == nil {
		if input.approved, err = pmdoc.ParseRendering(input.approvedText); err != nil {
			return "", false, err
		}
	}
	defer wholeRenderAt("carryVerdict", whole.Cause)()
	return carryVerdictOver(input, cases)
}
