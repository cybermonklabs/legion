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

// holdsMarkedCheck reads whether the rendering holds a marked check from its layout's records
// where they are measured, and from the tree otherwise.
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

// approvedCarryVersion reads a version's immutable render records, not a retained whole tree.
// Both latest-version and approval comparisons populate the same two-slot room cache. A version
// declaring a schema version this build does not read is refused before any cache entry or parse
// answers for it (pmdoc.AdmitDeclared), as every read of a stored version's text refuses it
// (versions.Stored.Tree). A cache entry answers only where the row's text is the bytes the entry
// was made of (rereadEntry.storedSum), which the row's read hashes where the room holds an entry;
// otherwise the text is read and parsed as an uncached read parses it, so it is refused where it
// holds what this build cannot read.
func approvedCarryVersion(ctx context.Context, logger *slog.Logger, tx pgx.Tx, artifactID string, number int) (carryInput, bool, error) {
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
		if err := pmdoc.AdmitDeclared(*declared); err != nil {
			return carryInput{}, false, skipUnreadableVersion(logger, artifactID, number, err)
		}
	}
	if entry != nil && !bytes.Equal(sum, entry.storedSum[:]) {
		entry = nil
	}
	if entry != nil && entry.rendersAsStored {
		rereadKeep(ctx, tx, version, entry)
		return carryInput{approvedText: entry.text, approvedOtherRenderer: pmdoc.OtherRenderer(stamp), facts: func() (*rereadEntry, error) { return entry, nil }}, true, nil
	}
	// The version holds its whole text (versions.IsWhole, above), which Text reads as it stands.
	stored, err := versions.Text(ctx, tx, artifactID, number)
	if err != nil {
		return carryInput{}, false, fmt.Errorf("read document version %d: %w", number, err)
	}
	version.stored = stored.Text
	if entry != nil {
		rereadKeep(ctx, tx, version, entry)
	} else {
		tree, err := pmdoc.ParseRendering(version.stored)
		if err == nil {
			entry, err = rereadFactsFrom(ctx, tx, version, tree)
		}
		if err != nil {
			return carryInput{}, false, skipUnreadableVersion(logger, artifactID, number, err)
		}
	}
	return carryInput{approvedText: stored.Text, approvedOtherRenderer: pmdoc.OtherRenderer(stamp), facts: func() (*rereadEntry, error) { return entry, nil }}, true, nil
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
		opts := pmdoc.CarryOptions{Mask: mask, ApproverAnswered: input.approverAnswered, Answered: input.answered, ApprovedMarks: approved.checkMarks, Typed: approved.typed}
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
	// The typed ids are read once, for the verdict's own comparison; the skip loop below compares
	// bytes alone and reads none.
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

// Only existing renderer guards reach the whole-tree oracle from a block verdict. Lifecycle
// restore/conversion writes choose that oracle directly; they are never an ordinary-edit guard.
// The oracle walks the version's whole tree, so a sparse one, an agent edit's, has each block the
// edit never read filled first, through the caller's reader (input.read), as the version's ask
// nodes are (versionAskNodes): into a copy of the tree's top level, leaving the edit's own tree
// as it stands.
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
		if input.approved, err = pmdoc.ParseRendering(input.approvedText); err != nil {
			return "", false, err
		}
	}
	defer wholeRenderAt("carryVerdict", whole.Cause)()
	return carryVerdictOver(input, cases)
}

// filledVersion is tree, a sparse version holding top-level blocks an agent edit never read, with
// each of those read through read: a shallow copy of its top level whose stand-ins are the blocks
// read, every other block the tree's own node. A caller that reads no block has the carry refused
// as one needing blocks it cannot read (pmdoc.ErrStandIn).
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
