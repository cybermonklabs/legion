package docs

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CI-owned checks use either a named GitHub job or one Bazel target. Both keep
// the same rules, including the refusal to adopt a recorded manual result.
const (
	ciCheckRuleRun             = "a check proved by CI carries no run"
	ciCheckRuleWhen            = "ci_check takes when of before_merge"
	ciCheckRuleNegativeControl = "a check proved by CI names its negative control"
	ciTargetRuleExclusive      = "ci_target and ci_check are mutually exclusive"
	ciTargetRuleLabel          = "ci_target names one absolute Bazel test target, not a pattern"
	ciTestRuleTarget           = "ci_test requires ci_target"
	ciConfigRuleTarget         = "ci_config requires ci_target"
	ciConfigRuleNames          = "ci_config names at least one Bazel --config other than ci"
	ciCheckRuleRecorded        = "this check already holds a recorded result, so it does not become CI's; write a new check block under a new id and delete this one"
)

// The two rules a `check` block carrying `ci_repo` keeps, in the order ciRepoRule reads them.
// `ci_repo` names the repository whose CI runs the check's `ci_check`, so it means nothing
// without a CI selector, and it names one repository GitHub could hold.
const (
	ciRepoRuleCICheck    = "ci_repo requires ci_check or ci_target"
	ciRepoRuleRepository = "ci_repo names one GitHub repository as owner/repo"
)

// CheckWhenBeforeMerge is the `when` a check proved by CI takes, and the default of a check that
// names none (pmdoc/schema/blocks.json).
const CheckWhenBeforeMerge = "before_merge"

// CheckAttributes is what a check block says of how it is proved: the attributes the rules read
// and the results write path judges, read as the rules read them: `ci_check`, `ci_repo`, run and
// negative control with the spaces around them trimmed, as the editor cannot show them, and a
// blank `when` as the default, before_merge. The four rules of a check CI proves read `ci_check`,
// run, `when` and negative control (CICheckRuleIn), and the two of `ci_repo` read `ci_repo` and
// `ci_check` (ciRepoRule). Subject and Program are the check's marks, what it reads and the
// deployed program it reads, trimmed as `ci_check` is; no rule reads them, and the results write
// path keeps them beside each result. A check block as the results read serves it (CheckBlockOf)
// keeps its `ci_check`, `ci_repo`, run, negative control and marks as written.
type CheckAttributes struct {
	When            string
	Run             string
	NegativeControl string
	CICheck         string
	CITarget        string
	CITest          string
	CIConfig        string
	CIRepo          string
	Subject         string
	Program         string
}

// ruled is check with only the attributes the rules read, those of a check CI proves and
// `ci_repo`, so a change of a mark alone, which no rule reads, leaves a block one that a write
// does not introduce (refuseCICheckBlocks), and a change of `ci_repo` alone introduces it.
func (check CheckAttributes) ruled() CheckAttributes {
	check.Subject, check.Program = "", ""
	return check
}

// CheckAttributesOf is the CheckAttributes the check block node holds.
func CheckAttributesOf(node *pmdoc.Node) CheckAttributes {
	return CheckAttributesOfBlock(CheckBlockOf(node))
}

// CheckAttributesOfBlock is the CheckAttributes of check, read as the rules read them: its
// `ci_check`, `ci_repo`, run, negative control and marks trimmed, and a blank `when` given the
// default. It is the one place the rules' reading is made, so they hold for any check block,
// whoever built it.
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
		CITarget:        citarget.NormalizeLabel(check.CITarget),
		CITest:          strings.TrimSpace(check.CITest),
		CIConfig:        strings.TrimSpace(check.CIConfig),
		CIRepo:          strings.TrimSpace(check.CIRepo),
		Subject:         strings.TrimSpace(check.Subject),
		Program:         strings.TrimSpace(check.Program),
	}
}

// CarriesCICheck is the shared CI-owned predicate. A job selector or a target
// selector makes the check CI's; an orphan case selector does not.
func CarriesCICheck(check CheckAttributes) bool {
	return check.CICheck != "" || check.CITarget != ""
}

// carriesCIRepo reports whether check names a repository in `ci_repo`, read as CarriesCICheck
// reads `ci_check`: a blank value, or one of only spaces, names none.
func carriesCIRepo(check CheckAttributes) bool {
	return check.CIRepo != ""
}

// CICheckRule is the first of the three attribute rules check breaks, read as a check carrying
// `ci_check` (CarriesCICheck), and "" when it breaks none: it carries no run, its `when` is
// before_merge, and it names its negative control. The fourth rule, that no result is recorded
// against it, is read from the database (CICheckRuleIn).
func CICheckRule(check CheckAttributes) string {
	if !CarriesCICheck(check) && check.CITest == "" && check.CIConfig == "" {
		return ""
	}
	switch {
	case check.CITest != "" && check.CITarget == "":
		return ciTestRuleTarget
	case check.CIConfig != "" && check.CITarget == "":
		return ciConfigRuleTarget
	case check.CIConfig != "" && citarget.ConfigurationKey(check.CIConfig) == "":
		return ciConfigRuleNames
	case check.CITarget != "" && check.CICheck != "":
		return ciTargetRuleExclusive
	case check.CITarget != "" && !citarget.ValidLabel(check.CITarget):
		return ciTargetRuleLabel
	case check.Run != "":
		return ciCheckRuleRun
	case check.When != CheckWhenBeforeMerge:
		return ciCheckRuleWhen
	case check.NegativeControl == "":
		return ciCheckRuleNegativeControl
	}
	return ""
}

// ciRepoRule is the first of the two rules of `ci_repo` check breaks, and "" where it carries no
// `ci_repo` (carriesCIRepo) or keeps both: it carries `ci_check` (CarriesCICheck), the run whose
// repository `ci_repo` names, and its `ci_repo` is one repository as refs.SplitGitHubRepo reads
// one, an owner and a name GitHub allows. It reads the attributes alone, so a write's refusal
// (refuseCICheckText) and settlement's repair (reconcileCICheckBlocks) judge a block alike. A
// check CI proves is one by its `ci_check` rules alone: this rule does not make a check CI's or
// an ordinary one.
func ciRepoRule(check CheckAttributes) string {
	switch {
	case !carriesCIRepo(check):
		return ""
	case !CarriesCICheck(check):
		return ciRepoRuleCICheck
	}
	if _, _, err := refs.SplitGitHubRepo(check.CIRepo); err != nil {
		return ciRepoRuleRepository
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
func CICheckRuleIn(ctx context.Context, q store.Queryer, artifactID, blockID string, check CheckAttributes) (string, error) {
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
func ciCheckRecorded(ctx context.Context, q store.Queryer, artifactID, blockID string) (bool, error) {
	var recorded bool
	if err := q.QueryRow(ctx, `
		select exists(select 1 from check_results where check_artifact_id = $1::uuid and check_block_id = $2)
	`, artifactID, blockID).Scan(&recorded); err != nil {
		return false, fmt.Errorf("read whether check %s of document %s holds a result: %w", blockID, artifactID, err)
	}
	return recorded, nil
}

// ErrInvalidCICheck refuses a write that leaves a check block breaking one of the four rules of a
// check carrying `ci_check` (CICheckRuleIn) or one of the two of `ci_repo` (ciRepoRule). It names
// the block, the rule, and the attribute whose rule the block breaks with its value: `ci_check`
// for a rule of a check CI proves, `ci_repo` for a rule of `ci_repo`. It is the caller's to fix,
// never a schema refusal.
type ErrInvalidCICheck struct {
	BlockID   string
	Attribute string
	Value     string
	Rule      string
}

func (e *ErrInvalidCICheck) Error() string {
	return fmt.Sprintf("check %s (%s %q): %s", e.BlockID, e.Attribute, e.Value, e.Rule)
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
		id := node.ID()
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
// written: its id, `ci_check`, `ci_repo`, run, `when`, negative control, surface, subject and
// program, of which `ci_repo`, subject and program are "" where the block names none, and
// `serves`, the references it names in its order (the parse splits the attribute's text at each
// space, pmdoc.ParseBlockPointerValue). Every reader of a check block's attributes comes here: the
// rules through CheckAttributesOf, settlement and the results routes, which serve the block, and
// the carry of an approval, which reads its id and whether it holds a mark (checkBlockMarked). The
// rules read it through CheckAttributesOfBlock.
func CheckBlockOf(node *pmdoc.Node) model.CheckBlock {
	var check model.CheckBlock
	check.BlockID = node.ID()
	view := pmdoc.CheckOf(node)
	check.CICheck, _ = view.CICheck()
	check.CIRepo, _ = view.CIRepo()
	check.CITarget, _ = view.CITarget()
	check.CITest, _ = view.CITest()
	check.CIConfig, _ = view.CIConfig()
	check.Run, _ = view.Run()
	when, _ := view.When()
	check.When = string(when)
	check.NegativeControl, _ = view.NegativeControl()
	surface, _ := view.Surface()
	check.Surface = string(surface)
	check.Serves, _ = view.Serves()
	subject, _ := view.Subject()
	check.Subject = string(subject)
	check.Program, _ = view.Program()
	// The results read served a blank `when` as before_merge before ci_check existed, so the
	// served block keeps that default. It is the served shape, not the rules' reading.
	if check.When == "" {
		check.When = CheckWhenBeforeMerge
	}
	return check
}

// introducedCICheck is a check block carrying `ci_check` or `ci_repo` that a write introduces: its
// id and its attributes as the rules read them.
type introducedCICheck struct {
	blockID string
	check   CheckAttributes
}

// introducedCIChecks is every check block of tree carrying `ci_check` or `ci_repo` that a write
// leaving tree introduces, in document order: a block is introduced when prior, the tree before
// the write, holds no check block under its id, or one whose `ci_check`, `ci_repo`, run, `when` or
// negative control differ; a nil prior (a new document, or one outside the schema) holds none. A
// block carrying `ci_repo` and no `ci_check` is among them, so the rules of `ci_repo` judge it. So
// an edit elsewhere in the document never meets a block another writer left broken: a browser's
// write never comes to the rules, and settlement repairs what it leaves. prior is walked only once
// tree holds a block carrying `ci_check` or `ci_repo`.
func introducedCIChecks(tree, prior *pmdoc.Node) []introducedCICheck {
	var introduced []introducedCICheck
	var held map[string]CheckAttributes
	for _, node := range checkBlockNodes(tree) {
		block := CheckBlockOf(node)
		check := CheckAttributesOfBlock(block)
		if !CarriesCICheck(check) && check.CITest == "" && check.CIConfig == "" && !carriesCIRepo(check) {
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
// introduces carrying `ci_check` or `ci_repo`, over the tree before it) hold one that breaks a
// rule that reads its attributes alone, naming the first such block in document order
// (ErrInvalidCICheck). Each block is held to the three rules of a check CI proves where it carries
// `ci_check` (CICheckRule), then to the two of `ci_repo` (ciRepoRule). It reads nothing but those
// blocks, so every write runs it among its checks of the text alone, before any check that reads
// the database: a new document's seed in seedRendering, which a markdown round trip asked for a
// new document's refusals shares, and applyLive and a rebuild from markdown ahead of
// refuseBlockPointers. A write finds its introduced blocks once, for this and for
// refuseCICheckBlocks.
func refuseCICheckText(introduced []introducedCICheck) error {
	for _, block := range introduced {
		if rule := CICheckRule(block.check); rule != "" {
			attribute, value := ciSelector(block.check)
			return &ErrInvalidCICheck{BlockID: block.blockID, Attribute: attribute, Value: value, Rule: rule}
		}
		if rule := ciRepoRule(block.check); rule != "" {
			return &ErrInvalidCICheck{BlockID: block.blockID, Attribute: "ci_repo", Value: block.check.CIRepo, Rule: rule}
		}
	}
	return nil
}

// refuseCICheckBlocks refuses a write to artifactID whose introduced check blocks
// (introducedCIChecks) hold one carrying `ci_check` with a recorded result, the fourth rule of a
// check CI proves, naming the first such block in document order (ErrInvalidCICheck). A block
// carrying `ci_repo` alone is no check CI proves, so this reads nothing for it. The other rules
// were held already, before every check that reads the database (refuseCICheckText). Whether a
// result is recorded is read in the write's transaction.
func refuseCICheckBlocks(ctx context.Context, tx pgx.Tx, artifactID string, introduced []introducedCICheck) error {
	for _, block := range introduced {
		if !CarriesCICheck(block.check) {
			continue
		}
		recorded, err := ciCheckRecorded(ctx, tx, artifactID, block.blockID)
		if err != nil {
			return err
		}
		if recorded {
			attribute, value := ciSelector(block.check)
			return &ErrInvalidCICheck{BlockID: block.blockID, Attribute: attribute, Value: value, Rule: ciCheckRuleRecorded}
		}
	}
	return nil
}

// reconcileCICheckBlocks holds every check block of tree, the document settlement read, to the four
// rules of a check carrying `ci_check` and the two of `ci_repo`. A browser's write is never
// refused, so a check block it leaves breaking one is repaired here, in tree and, through
// repairLive, in the live document. A block whose `ci_check` breaks a rule loses its `ci_check`
// and its `ci_repo` in one repair, since a block left with `ci_repo` and no `ci_check` would break
// a rule of `ci_repo`. A block whose `ci_check` keeps every rule, or that carries none, and whose
// `ci_repo` breaks a rule of `ci_repo` loses its `ci_repo` alone. Each repair appends one
// block.invalid naming the block, the rule it broke and block_type "check", which the issue's
// Activity reads as the refusal. A repaired block carries nothing that breaks a rule, so a later
// settlement repairs it no more. Whether a result is recorded against a block is read in tx, the
// settlement's transaction, and only for a block carrying `ci_check` that keeps the other three
// rules. actor is the settlement's, as its ask events name.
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
		rule := CICheckRule(check)
		if rule == "" && CarriesCICheck(check) {
			var err error
			if rule, err = CICheckRuleIn(ctx, tx, artifactID, block.BlockID, check); err != nil {
				return err
			}
		}
		repair := deleteJudgedCICheck
		if rule == "" {
			rule, repair = ciRepoRule(check), deleteJudgedCIRepo
		}
		if rule == "" {
			continue
		}
		if r.repair(node, block.BlockID, repair(check)) {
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

// deleteJudgedCICheck deletes the `ci_check` and the `ci_repo` of a check block that still carries
// the attributes judged holds, the block settlement found breaking a rule of a check CI proves:
// the `ci_repo` goes with it, as it names where the deleted `ci_check` runs. A block a peer
// changed since is left as it is: the change schedules a settlement of its own, which judges it
// again.
func deleteJudgedCICheck(judged CheckAttributes) func(*pmdoc.Node) bool {
	return deleteJudgedCheckAttributes(judged, pmdoc.CheckView.ClearCICheck, pmdoc.CheckView.ClearCITarget, pmdoc.CheckView.ClearCITest, pmdoc.CheckView.ClearCIConfig, pmdoc.CheckView.ClearCIRepo)
}

// deleteJudgedCIRepo deletes the `ci_repo` alone of a check block that still carries the
// attributes judged holds, the block settlement found breaking a rule of `ci_repo` while its
// `ci_check`, where it carries one, keeps every rule. A block a peer changed since is left as
// deleteJudgedCICheck leaves it.
func deleteJudgedCIRepo(judged CheckAttributes) func(*pmdoc.Node) bool {
	return deleteJudgedCheckAttributes(judged, pmdoc.CheckView.ClearCIRepo)
}

// deleteJudgedCheckAttributes deletes, through each of clears, the attributes of a check block that
// still carries the attributes judged holds, and reports whether it deleted any; it changes nothing
// on any other block.
func deleteJudgedCheckAttributes(judged CheckAttributes, clears ...func(pmdoc.CheckView) bool) func(*pmdoc.Node) bool {
	return func(node *pmdoc.Node) bool {
		if CheckAttributesOf(node) != judged {
			return false
		}
		view := pmdoc.CheckOf(node)
		cleared := false
		for _, clear := range clears {
			if clear(view) {
				cleared = true
			}
		}
		return cleared
	}
}

// ciSelector names the attribute responsible for CI ownership in a refusal.
func ciSelector(check CheckAttributes) (string, string) {
	if check.CITarget != "" {
		return "ci_target", check.CITarget
	}
	if check.CITest != "" {
		return "ci_test", check.CITest
	}
	if check.CIConfig != "" {
		return "ci_config", check.CIConfig
	}
	return "ci_check", check.CICheck
}
