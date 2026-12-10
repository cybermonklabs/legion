package docs

import (
	"context"
	"fmt"
	"slices"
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
	ciTargetRuleWhen           = "ci_target takes when of before_merge"
	ciTestRuleTarget           = "ci_test requires ci_target"
	ciConfigRuleTarget         = "ci_config requires ci_target"
	ciConfigRuleNames          = "ci_config names only Bazel --config values other than ci"
	ciCheckRuleRecorded        = "this check already holds a recorded result, so it does not become CI's; write a new check block under a new id and delete this one"
)

// The two rules a `check` block carrying `ci_repo` keeps, in the order ciRepoRule reads them.
// `ci_repo` names the repository whose CI proves the job or target check, so it
// means nothing without a CI selector, and it names one repository GitHub could hold.
const (
	ciRepoRuleCICheck    = "ci_repo requires ci_check or ci_target"
	ciRepoRuleRepository = "ci_repo names one GitHub repository as owner/repo"
)

// CheckWhenBeforeMerge is the `when` a check proved by CI takes, and the default of a check that
// names none (pmdoc/schema/blocks.json).
const CheckWhenBeforeMerge = "before_merge"

// CheckAttributes holds the attributes that decide how a check is proved.
// CI selectors (`ci_check`, `ci_target`, `ci_test`, `ci_config`), `ci_repo`, run,
// negative control and marks have surrounding spaces trimmed; target labels also
// use Bazel's main-repository normalization. A blank `when` means before_merge.
// CICheckRule judges selectors, run, when and negative control; CICheckRuleIn also
// checks for a recorded result. ciRepoRule judges the optional repository.
// Subject and Program are marks retained by the results writer, not judged here.
// The served CheckBlock preserves spelling but omits blank ci_config.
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
// selectors, `ci_repo`, run, negative control and marks normalized, and a blank `when`
// given the default. Every check rule uses this reading, whoever built the block.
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

// carriesCISelector includes orphan case/configuration attributes, which the
// selector rules must reject even though they do not confer CI ownership.
func carriesCISelector(check CheckAttributes) bool {
	return CarriesCICheck(check) || check.CITest != "" || check.CIConfig != ""
}

// carriesCIRepo reports whether check names a repository in `ci_repo`, read as CarriesCICheck
// reads `ci_check`: a blank value, or one of only spaces, names none.
func carriesCIRepo(check CheckAttributes) bool {
	return check.CIRepo != ""
}

// CICheckViolation is the first rule a check proved by CI breaks and the selector attribute
// responsible for it (ci_check, ci_target, ci_test or ci_config) with that attribute's value as
// the rules read it. The zero value, with no Rule, breaks no rule.
type CICheckViolation struct {
	Attribute string
	Value     string
	Rule      string
}

// ciOwnerViolation is rule broken by check's ownership selector: ci_target where check names
// one, else ci_check. A dependent selector's own rules name it instead (CICheckRule).
func ciOwnerViolation(check CheckAttributes, rule string) CICheckViolation {
	if check.CITarget != "" {
		return CICheckViolation{Attribute: "ci_target", Value: check.CITarget, Rule: rule}
	}
	return CICheckViolation{Attribute: "ci_check", Value: check.CICheck, Rule: rule}
}

// CICheckRule is the first attribute rule check breaks, with its responsible selector, or the
// zero CICheckViolation when it keeps them all. It judges ci_check/ci_target ownership,
// ci_test/ci_config dependencies, target/configuration shape, run, when and negative control.
// CICheckRuleIn additionally checks recorded results in the database.
func CICheckRule(check CheckAttributes) CICheckViolation {
	if !carriesCISelector(check) {
		return CICheckViolation{}
	}
	switch {
	case check.CITest != "" && check.CITarget == "":
		return CICheckViolation{Attribute: "ci_test", Value: check.CITest, Rule: ciTestRuleTarget}
	case check.CIConfig != "" && check.CITarget == "":
		return CICheckViolation{Attribute: "ci_config", Value: check.CIConfig, Rule: ciConfigRuleTarget}
	case check.CIConfig != "" && slices.Contains(strings.Fields(check.CIConfig), "ci"):
		return CICheckViolation{Attribute: "ci_config", Value: check.CIConfig, Rule: ciConfigRuleNames}
	case check.CITarget != "" && check.CICheck != "":
		return ciOwnerViolation(check, ciTargetRuleExclusive)
	case check.CITarget != "" && !citarget.ValidLabel(check.CITarget):
		return ciOwnerViolation(check, ciTargetRuleLabel)
	case check.Run != "":
		return ciOwnerViolation(check, ciCheckRuleRun)
	case check.When != CheckWhenBeforeMerge:
		if check.CITarget != "" {
			return ciOwnerViolation(check, ciTargetRuleWhen)
		}
		return ciOwnerViolation(check, ciCheckRuleWhen)
	case check.NegativeControl == "":
		return ciOwnerViolation(check, ciCheckRuleNegativeControl)
	}
	return CICheckViolation{}
}

// ciRepoRule is the first repository rule check breaks, or "" when it carries
// no ci_repo or keeps both: the check names ci_check or ci_target, and ci_repo
// names one repository as owner/repo. Writes and settlement share these rules;
// naming a repository alone does not make a check CI-owned.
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

// CICheckRuleIn checks the selectors and other attributes with CICheckRule,
// then whether blockID of artifactID already holds a recorded result, which
// names the check's ownership selector. The database read occurs only after
// every attribute rule succeeds.
func CICheckRuleIn(ctx context.Context, q store.Queryer, artifactID, blockID string, check CheckAttributes) (CICheckViolation, error) {
	if violation := CICheckRule(check); violation.Rule != "" {
		return violation, nil
	}
	recorded, err := ciCheckRecorded(ctx, q, artifactID, blockID)
	if err != nil || !recorded {
		return CICheckViolation{}, err
	}
	return ciOwnerViolation(check, ciCheckRuleRecorded), nil
}

// ciCheckRecorded reports whether blockID of artifactID holds a manual result.
func ciCheckRecorded(ctx context.Context, q store.Queryer, artifactID, blockID string) (bool, error) {
	var recorded bool
	if err := q.QueryRow(ctx, `
		select exists(select 1 from check_results where check_artifact_id = $1::uuid and check_block_id = $2)
	`, artifactID, blockID).Scan(&recorded); err != nil {
		return false, fmt.Errorf("read whether check %s of document %s holds a result: %w", blockID, artifactID, err)
	}
	return recorded, nil
}

// ErrInvalidCICheck refuses a document write that introduces a broken CI check
// or repository attribute. It names the block, responsible selector or ci_repo,
// its value and the rule, so the caller can repair it without a schema change.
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

// CheckBlockOf reads a node's check attributes as written: identity, CI selectors
// (ci_check, ci_target, ci_test, ci_config), ci_repo, run, when, negative control
// and marks. Serves keeps reference order as pmdoc.ParseBlockPointerValue reads it.
// Rules normalize through CheckAttributesOfBlock; the served projection omits
// blank ci_config but otherwise preserves spelling. The stored node is unchanged.
func CheckBlockOf(node *pmdoc.Node) model.CheckBlock {
	var check model.CheckBlock
	check.BlockID = node.ID()
	view := pmdoc.CheckOf(node)
	check.CICheck, _ = view.CICheck()
	check.CIRepo, _ = view.CIRepo()
	check.CITarget, _ = view.CITarget()
	check.CITest, _ = view.CITest()
	check.CIConfig, _ = view.CIConfig()
	if strings.TrimSpace(check.CIConfig) == "" {
		check.CIConfig = ""
	}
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

// introducedCICheck identifies a check whose CI selectors or repository a write
// introduces, with attributes normalized as the rules read them.
type introducedCICheck struct {
	blockID string
	check   CheckAttributes
}

// introducedCIChecks returns introduced CI-related blocks in document order.
// A block is introduced when its id is new or its ruled attributes differ:
// ci_check, ci_target, ci_test, ci_config, ci_repo, run, when or negative control.
// Orphan selectors and ci_repo are included so their dependency rules run too.
// A nil prior holds none; otherwise it is walked only when tree needs a comparison.
// Unchanged blocks are left for browser settlement to repair.
func introducedCIChecks(tree, prior *pmdoc.Node) []introducedCICheck {
	var introduced []introducedCICheck
	var held map[string]CheckAttributes
	for _, node := range checkBlockNodes(tree) {
		block := CheckBlockOf(node)
		check := CheckAttributesOfBlock(block)
		if !carriesCISelector(check) && !carriesCIRepo(check) {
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

// refuseCICheckText rejects the first introduced block whose CI selectors or
// repository break an attribute rule. It runs before database-reading checks;
// refuseCICheckBlocks then judges recorded results in the write transaction.
func refuseCICheckText(introduced []introducedCICheck) error {
	for _, block := range introduced {
		if violation := CICheckRule(block.check); violation.Rule != "" {
			return &ErrInvalidCICheck{BlockID: block.blockID, Attribute: violation.Attribute, Value: violation.Value, Rule: violation.Rule}
		}
		if rule := ciRepoRule(block.check); rule != "" {
			return &ErrInvalidCICheck{BlockID: block.blockID, Attribute: "ci_repo", Value: block.check.CIRepo, Rule: rule}
		}
	}
	return nil
}

// refuseCICheckBlocks rejects the first introduced ci_check or ci_target block
// that already holds a recorded result. Attribute rules ran before the database
// read; orphan selectors and ci_repo alone need no recorded-result query.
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
			violation := ciOwnerViolation(block.check, ciCheckRuleRecorded)
			return &ErrInvalidCICheck{BlockID: block.blockID, Attribute: violation.Attribute, Value: violation.Value, Rule: violation.Rule}
		}
	}
	return nil
}

// reconcileCICheckBlocks repairs CI selectors and ci_repo after a browser write.
// A broken selector rule clears ci_check, ci_target, ci_test, ci_config and ci_repo
// together. Otherwise a broken repository rule clears ci_repo alone.
// Each repair appends block.invalid with the block, rule and actor. A later
// settlement leaves the repaired block alone. Recorded results are read in tx
// only for CI-owned blocks whose other selector rules have succeeded.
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
		var rule string
		if carriesCISelector(check) {
			violation, err := CICheckRuleIn(ctx, tx, artifactID, block.BlockID, check)
			if err != nil {
				return err
			}
			rule = violation.Rule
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

// deleteJudgedCICheck clears the CI selectors (ci_check, ci_target, ci_test,
// ci_config) and ci_repo only while the block still has the judged attributes.
// A peer's intervening edit is left for its own settlement to judge.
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
