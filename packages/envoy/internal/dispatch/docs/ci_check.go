package docs

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The four rules a `check` block carrying `ci_check` keeps, in the order CICheckRuleIn reads them.
// Such a check is proved by the GitHub check run its `ci_check` names, so no role runs it.
const (
	ciCheckRuleRun             = "a check proved by CI carries no run"
	ciCheckRuleWhen            = "ci_check takes when of before_merge"
	ciCheckRuleNegativeControl = "a check proved by CI names its negative control"
	ciCheckRuleRecorded        = "this check already holds a recorded result, so it does not become CI's; write a new check block under a new id and delete this one"
)

// CheckWhenBeforeMerge is the `when` a check proved by CI takes, and the default of a check that
// names none (pmdoc/schema/blocks.json).
const CheckWhenBeforeMerge = "before_merge"

// CheckAttributes is what a check block says of how it is proved: the attributes the four rules
// read and the results write path judges, read as the rules read them: `ci_check`, run and
// negative control with the spaces around them trimmed, as the editor cannot show them, and a
// blank `when` as the default, before_merge. Subject and Program are the check's marks, what it
// reads and the deployed program it reads, trimmed as `ci_check` is; no rule reads them, and the
// results write path keeps them beside each result. A check block as the results read serves it
// (CheckBlockOf) keeps its `ci_check`, run, negative control and marks as written.
type CheckAttributes struct {
	When            string
	Run             string
	NegativeControl string
	CICheck         string
	Subject         string
	Program         string
}

// ruled is check with only the attributes the four rules read, so a change of a mark alone, which
// no rule reads, leaves a block one that a write does not introduce (refuseCICheckBlocks).
func (check CheckAttributes) ruled() CheckAttributes {
	check.Subject, check.Program = "", ""
	return check
}

// CheckAttributesOf is the CheckAttributes the check block node holds.
func CheckAttributesOf(node *pmdoc.Node) CheckAttributes {
	return CheckAttributesOfBlock(CheckBlockOf(node))
}

// OwedCheckBlock finds a check in the latest version of a document whose block index is owed.
// It returns an empty digest if the check is absent or the stored tree does not render as the
// version's markdown; in the latter case only reconciliation can say what it will index.
// The caller supplies the prior row's version and sum if another block type held this id.
func (s *Service) OwedCheckBlock(ctx context.Context, q Queryer, artifactID, blockID, stored string, cursor int64, renderer *int, previousVersion int, previousSum string) (string, CheckAttributes, error) {
	if blockID == "" || len(blockID) > text.MaxBlockIDBytes || !text.Storable(blockID) {
		return "", CheckAttributes{}, nil
	}
	rendered, err := s.readOwedVersion(ctx, q, artifactID, stored, cursor, renderer)
	if err != nil {
		return "", CheckAttributes{}, err
	}
	for _, block := range rendered.offsets {
		if block.ID != blockID {
			continue
		}
		sum, err := owedCheckDigest(ctx, q, artifactID, rendered, block, OwedCheckPrior{previousVersion, previousSum})
		if err != nil || sum == "" {
			return "", CheckAttributes{}, err
		}
		var attributes CheckAttributes
		pmdoc.Walk(rendered.tree, func(node *pmdoc.Node) bool {
			if node.Type != "check" || blockID != node.Attrs[pmdoc.BlockIDAttr] {
				return true
			}
			attributes = CheckAttributesOf(node)
			return false
		})
		return sum, attributes, nil
	}
	return "", CheckAttributes{}, nil
}

// OwedCheckPrior is the index row, if any, under a missing check's id.
type OwedCheckPrior struct {
	Version int
	SHA256  string
}

// OwedCheckDigests uses the same stored rendering and digest rule as OwedCheckBlock, but
// renders it only once for all missing checks in the document.
func (s *Service) OwedCheckDigests(ctx context.Context, q Queryer, artifactID, stored string, cursor int64, renderer *int, prior map[string]OwedCheckPrior) (map[string]string, error) {
	rendered, err := s.readOwedVersion(ctx, q, artifactID, stored, cursor, renderer)
	if err != nil || len(rendered.offsets) == 0 {
		return nil, err
	}
	digests := make(map[string]string, len(prior))
	for _, block := range rendered.offsets {
		row, wanted := prior[block.ID]
		if !wanted {
			continue
		}
		if _, seen := digests[block.ID]; seen {
			continue
		}
		sum, err := owedCheckDigest(ctx, q, artifactID, rendered, block, row)
		if err != nil {
			return nil, err
		}
		digests[block.ID] = sum // A later holder of the same id cannot supply a digest.
		if len(digests) == len(prior) {
			break
		}
	}
	return digests, nil
}

func owedCheckDigest(ctx context.Context, q Queryer, artifactID string, rendered renderedTree, block pmdoc.BlockOffset, prior OwedCheckPrior) (string, error) {
	// The index takes the first holder of the id, even if it is not a check.
	if block.Type != "check" || block.ID == "" || len(block.ID) > text.MaxBlockIDBytes || !text.Storable(block.ID) {
		return "", nil
	}
	body := rendered.markdown[block.From:block.To]
	sum := refs.BlockTextSum(body)
	if prior.Version != 0 {
		// An unchanged or respelled row keeps its old type.
		if sum == prior.SHA256 {
			return "", nil
		}
		respelled, err := refs.BlockIsRespelled(ctx, q, artifactID, rendered.offsets, block, body, prior.Version)
		if err != nil || respelled {
			return "", err
		}
	}
	return sum, nil
}

// CheckAttributesOfBlock is the CheckAttributes of check, read as the rules read them: its
// `ci_check`, run, negative control and marks trimmed, and a blank `when` given the default. It is
// the one place the rules' reading is made, so they hold for any check block, whoever built it.
func CheckAttributesOfBlock(check model.CheckBlock) CheckAttributes {
	when := check.When
	if when == "" {
		when = CheckWhenBeforeMerge
	}
	return CheckAttributes{
		When:            when,
		Run:             strings.TrimSpace(check.Run),
		NegativeControl: strings.TrimSpace(check.NegativeControl),
		CICheck:         strings.TrimSpace(check.CICheck),
		Subject:         strings.TrimSpace(check.Subject),
		Program:         strings.TrimSpace(check.Program),
	}
}

// CarriesCICheck reports whether check names a check run in `ci_check`. A blank value names none,
// as the editor hides an empty attribute, and a value of only spaces reads as blank.
func CarriesCICheck(check CheckAttributes) bool {
	return check.CICheck != ""
}

// CICheckRule is the first of the three attribute rules check breaks, read as a check carrying
// `ci_check` (CarriesCICheck), and "" when it breaks none: it carries no run, its `when` is
// before_merge, and it names its negative control. The fourth rule, that no result is recorded
// against it, is read from the database (CICheckRuleIn).
func CICheckRule(check CheckAttributes) string {
	switch {
	case check.Run != "":
		return ciCheckRuleRun
	case check.When != CheckWhenBeforeMerge:
		return ciCheckRuleWhen
	case check.NegativeControl == "":
		return ciCheckRuleNegativeControl
	}
	return ""
}

// CICheckRuleIn is the first of the four rules check, the check block blockID of the document
// artifactID, breaks, read as a check carrying `ci_check` (CarriesCICheck), and "" when it breaks
// none: the three of CICheckRule, then that no result is recorded against it, read through q
// (the pool, or the transaction of the write that asks) only when the other three leave that to
// decide (ciCheckRecorded). Settlement's repair of what a browser leaves (reconcileCICheckBlocks)
// and the refusal of a result against a check CI proves come here; a document write's refusal
// makes the three rules apart, before any check that reads the database (refuseCICheckText), and
// reads the fourth afterwards (refuseCICheckBlocks).
func CICheckRuleIn(ctx context.Context, q Queryer, artifactID, blockID string, check CheckAttributes) (string, error) {
	if rule := CICheckRule(check); rule != "" {
		return rule, nil
	}
	recorded, err := ciCheckRecorded(ctx, q, artifactID, blockID)
	if err != nil || !recorded {
		return "", err
	}
	return ciCheckRuleRecorded, nil
}

// ciCheckRecorded reports whether a result is recorded against the check block blockID of the
// document artifactID, read through q: the fourth rule of a check CI proves, the one the database
// holds.
func ciCheckRecorded(ctx context.Context, q Queryer, artifactID, blockID string) (bool, error) {
	var recorded bool
	if err := q.QueryRow(ctx, `
		select exists(select 1 from check_results where check_artifact_id = $1::uuid and check_block_id = $2)
	`, artifactID, blockID).Scan(&recorded); err != nil {
		return false, fmt.Errorf("read whether check %s of document %s holds a result: %w", blockID, artifactID, err)
	}
	return recorded, nil
}

// ErrInvalidCICheck refuses a write that leaves a check block carrying `ci_check` that breaks one
// of the four rules (CICheckRuleIn). It is the caller's to fix, never a schema refusal.
type ErrInvalidCICheck struct {
	BlockID string
	CICheck string
	Rule    string
}

func (e *ErrInvalidCICheck) Error() string {
	return fmt.Sprintf("check %s (ci_check %q): %s", e.BlockID, e.CICheck, e.Rule)
}

// checkBlockNodes is every `check` block of tree in document order. A block repeating the id of a
// check block before it is left out, as the block index keeps the first holder of an id. A nil
// tree holds none.
func checkBlockNodes(tree *pmdoc.Node) []*pmdoc.Node {
	var nodes []*pmdoc.Node
	seen := map[string]struct{}{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "check" {
			return true
		}
		id, _ := node.Attrs[pmdoc.BlockIDAttr].(string)
		if _, repeated := seen[id]; repeated && id != "" {
			return true
		}
		seen[id] = struct{}{}
		nodes = append(nodes, node)
		return true
	})
	return nodes
}

// CheckBlockOf is the check block node holds, with the attributes a check block carries, each as
// written: its id, `ci_check`, run, `when`, negative control, surface, subject and program, the
// last two "" where the block names none, and `serves`, the references it names in its order (the
// parse splits the attribute's text at each space, pmdoc.ParseBlockPointerValue). Every reader of a
// check block's attributes comes here: the four rules through CheckAttributesOf, settlement and the
// results routes, which serve the block, and the carry of an approval, which reads its id and
// whether it holds a mark (checkBlockMarked). The rules read it through CheckAttributesOfBlock.
func CheckBlockOf(node *pmdoc.Node) model.CheckBlock {
	var check model.CheckBlock
	check.BlockID, _ = node.Attrs[pmdoc.BlockIDAttr].(string)
	check.CICheck, _ = node.Attrs["ci_check"].(string)
	check.Run, _ = node.Attrs["run"].(string)
	check.When, _ = node.Attrs["when"].(string)
	check.NegativeControl, _ = node.Attrs["negative_control"].(string)
	check.Surface, _ = node.Attrs["surface"].(string)
	check.Serves, _ = node.Attrs["serves"].([]string)
	check.Subject, _ = node.Attrs["subject"].(string)
	check.Program, _ = node.Attrs["program"].(string)
	// The results read served a blank `when` as before_merge before ci_check existed, so the
	// served block keeps that default. It is the served shape, not the rules' reading.
	if check.When == "" {
		check.When = CheckWhenBeforeMerge
	}
	return check
}

// introducedCICheck is a check block carrying `ci_check` that a write introduces: its id and its
// attributes as the rules read them.
type introducedCICheck struct {
	blockID string
	check   CheckAttributes
}

// introducedCIChecks is every check block of tree carrying `ci_check` that a write leaving tree
// introduces, in document order: a block is introduced when prior, the tree before the write,
// holds no check block under its id, or one whose `ci_check`, run, `when` or negative control
// differ; a nil prior (a new document, or one outside the schema) holds none. So an edit elsewhere
// in the document never meets a block another writer left broken: a browser's write never comes
// to the rules, and settlement repairs what it leaves. prior is walked only once tree holds a
// block carrying `ci_check`.
func introducedCIChecks(tree, prior *pmdoc.Node) []introducedCICheck {
	var introduced []introducedCICheck
	var held map[string]CheckAttributes
	for _, node := range checkBlockNodes(tree) {
		block := CheckBlockOf(node)
		check := CheckAttributesOfBlock(block)
		if !CarriesCICheck(check) {
			continue
		}
		if held == nil {
			held = map[string]CheckAttributes{}
			for _, before := range checkBlockNodes(prior) {
				earlier := CheckBlockOf(before)
				held[earlier.BlockID] = CheckAttributesOfBlock(earlier)
			}
		}
		if before, ok := held[block.BlockID]; ok && before.ruled() == check.ruled() {
			continue
		}
		introduced = append(introduced, introducedCICheck{blockID: block.BlockID, check: check})
	}
	return introduced
}

// refuseCICheckText refuses a write whose introduced check blocks (introducedCIChecks: those it
// introduces carrying `ci_check`, over the tree before it) hold one that breaks one of the three
// rules that read its attributes alone (CICheckRule), naming the first such block in document
// order (ErrInvalidCICheck). It reads nothing but those blocks, so every write runs it among its
// checks of the text alone, before any check that reads the database: a new document's seed in
// seedRendering, which a markdown round trip asked for a new document's refusals shares, and
// applyLive and a rebuild from markdown ahead of refuseBlockPointers. A write finds its introduced
// blocks once, for this and for refuseCICheckBlocks.
func refuseCICheckText(introduced []introducedCICheck) error {
	for _, block := range introduced {
		if rule := CICheckRule(block.check); rule != "" {
			return &ErrInvalidCICheck{BlockID: block.blockID, CICheck: block.check.CICheck, Rule: rule}
		}
	}
	return nil
}

// refuseCICheckBlocks refuses a write to artifactID whose introduced check blocks
// (introducedCIChecks) hold one with a recorded result, the fourth rule of a check CI proves,
// naming the first such block in document order (ErrInvalidCICheck). The other three were held
// already, before every check that reads the database (refuseCICheckText). Whether a result is
// recorded is read in the write's transaction.
func refuseCICheckBlocks(ctx context.Context, tx pgx.Tx, artifactID string, introduced []introducedCICheck) error {
	for _, block := range introduced {
		recorded, err := ciCheckRecorded(ctx, tx, artifactID, block.blockID)
		if err != nil {
			return err
		}
		if recorded {
			return &ErrInvalidCICheck{BlockID: block.blockID, CICheck: block.check.CICheck, Rule: ciCheckRuleRecorded}
		}
	}
	return nil
}

// reconcileCICheckBlocks holds every check block of tree, the document settlement read, to the four
// rules. A browser's write is never refused, so a check block it leaves carrying a `ci_check` that
// breaks a rule is repaired here: its `ci_check` is deleted, in tree and, through repairLive, in the
// live document, and one block.invalid names the block, the rule it broke and block_type "check",
// which the issue's Activity reads as the refusal. A repaired block carries no `ci_check`, so a
// later settlement repairs it no more. Whether a result is recorded against a block is read in tx,
// the settlement's transaction, and only for a block that keeps the other three rules. actor is
// the settlement's, as its ask events name.
func (r *settlementReconciliation) reconcileCICheckBlocks(
	ctx context.Context,
	tx pgx.Tx,
	artifactID string,
	owner artifactOwner,
	tree *pmdoc.Node,
	actor model.Actor,
) error {
	for _, node := range checkBlockNodes(tree) {
		block := CheckBlockOf(node)
		check := CheckAttributesOfBlock(block)
		if !CarriesCICheck(check) {
			continue
		}
		rule, err := CICheckRuleIn(ctx, tx, artifactID, block.BlockID, check)
		if err != nil {
			return err
		}
		if rule == "" {
			continue
		}
		if r.repair(node, block.BlockID, deleteJudgedCICheck(check)) {
			r.events = append(r.events, documentAskEvent(owner, artifactID, "block.invalid", actor, model.BlockInvalidEventPayload{
				BlockID:     block.BlockID,
				Reason:      rule,
				DisturbedBy: actor,
				BlockType:   "check",
			}))
		}
	}
	return nil
}

// deleteJudgedCICheck deletes the `ci_check` of a check block that still carries the attributes
// judged holds, the block settlement found breaking a rule. A block a peer changed since is left
// as it is: the change schedules a settlement of its own, which judges it again.
func deleteJudgedCICheck(judged CheckAttributes) func(*pmdoc.Node) bool {
	return func(node *pmdoc.Node) bool {
		if CheckAttributesOf(node) != judged {
			return false
		}
		delete(node.Attrs, "ci_check")
		return true
	}
}
