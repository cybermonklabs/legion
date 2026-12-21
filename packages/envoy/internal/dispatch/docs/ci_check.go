package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The rules a `check` block carrying a CI selector keeps, in the order CICheckRuleIn reads them.
// Such a check is proved by the GitHub check run its `ci_check` names or by CI's reports of the
// Bazel target its `ci_target` names, so no role runs it. `ci_test` and `ci_config` narrow a
// target and mean nothing without one.
const (
	ciTestRuleTarget           = "ci_test requires ci_target"
	ciConfigRuleTarget         = "ci_config requires ci_target"
	ciConfigRuleNames          = "ci_config names only Bazel --config values other than ci"
	ciTargetRuleExclusive      = "ci_target and ci_check are mutually exclusive"
	ciTargetRuleLabel          = "ci_target names one absolute Bazel test target, not a pattern"
	ciCheckRuleSelfDependent   = "ci_check names merge-bot or merge-window, which proves no check: its run waits on the decision it would gate"
	ciCheckRuleRun             = "a check proved by CI carries no run"
	ciCheckRuleWhen            = "ci_check takes when of before_merge"
	ciTargetRuleWhen           = "ci_target takes when of before_merge"
	ciCheckRuleNegativeControl = "a check proved by CI names its negative control"
	ciCheckRuleRecorded        = "this check already holds a recorded result, so it does not become CI's; write a new check block under a new id and delete this one"
)

// ciCheckRuleCIOK refuses a check whose `ci_check` names ci-ok (contracts.NamesCIOK) that the
// document did not already hold on that block: a document write's refusal, over the tree before the
// write (refuseCICheckText), and settlement's repair, over the newest version written before
// contracts.CIOKEvidenceEnd (reconcileCICheckBlocks), which removes every such ci_check that
// version did not hold, whoever wrote it, a browser or an API write a release before this one took.
// It is no rule of a check CI proves: a check that carried ci-ok before that instant keeps it, and the
// results read decides what its runs prove.
const ciCheckRuleCIOK = "ci_check names the job that runs the check, never ci-ok, which judges every job of a run and passes on a run that tested nothing"

// introducesCIOK reports whether check names ci-ok in `ci_check` where held, the `ci_check` the
// version before the write held on the same block ("" for none), was not that name.
func introducesCIOK(check CheckAttributes, held string) bool {
	return contracts.NamesCIOK(check.CICheck) && check.CICheck != held
}

// ci_repo scopes an ordinary or CI-derived check to one GitHub repository.
const ciRepoRuleRepository = "ci_repo names one GitHub repository as owner/repo"

// CheckWhenBeforeMerge is the `when` a check proved by CI takes, and the default of a check that
// names none (pmdoc/schema/blocks.json).
const CheckWhenBeforeMerge = "before_merge"

// CheckAttributes is what a check block says of how it is proved: the attributes the rules read
// and the results write path judges, read as the rules read them: the CI selectors `ci_check`,
// `ci_target`, `ci_test` and `ci_config`, `ci_repo`, run and negative control with the spaces
// around them trimmed, as the editor cannot show them, `ci_target` also in Bazel's main-repository
// spelling (citarget.NormalizeLabel), and a blank `when` as the default, before_merge. The rules of
// a check CI proves read the selectors, run, `when` and negative control (CICheckRuleIn);
// ciRepoRule validates `ci_repo` independently. Subject and Program are the check's marks, what it
// reads and the deployed program it reads, trimmed as `ci_check` is; no rule reads them, and the
// results write path keeps them beside each result. A check block as the results read serves it
// (CheckBlockOf) keeps its selectors, `ci_repo`, run, negative control and marks as written.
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
// selectors, `ci_repo`, run, negative control and marks trimmed, its `ci_target` normalized, and
// a blank `when` given the default. It is the one place the rules' reading is made, so they hold
// for any check block, whoever built it.
func CheckAttributesOfBlock(check displaymodel.CheckBlock) CheckAttributes {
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

// CarriesCICheck reports whether CI proves check: it names a check run in `ci_check` or a Bazel
// target in `ci_target`. A blank value names none, as the editor hides an empty attribute, and a
// value of only spaces reads as blank. A `ci_test` or `ci_config` alone makes no check CI's.
func CarriesCICheck(check CheckAttributes) bool {
	return check.CICheck != "" || check.CITarget != ""
}

// carriesCISelector reports whether check names any CI selector, `ci_test` and `ci_config`
// included: those make no check CI's (CarriesCICheck), but the rules refuse them without a target.
func carriesCISelector(check CheckAttributes) bool {
	return CarriesCICheck(check) || check.CITest != "" || check.CIConfig != ""
}

// carriesCIRepo reports whether check names a repository in `ci_repo`, read as CarriesCICheck
// reads `ci_check`: a blank value, or one of only spaces, names none.
func carriesCIRepo(check CheckAttributes) bool {
	return check.CIRepo != ""
}

// CICheckRule is the first attribute rule check breaks, read as a check carrying a CI selector
// (carriesCISelector), and "" when it breaks none (ciCheckViolation).
func CICheckRule(check CheckAttributes) string {
	_, _, rule := ciCheckViolation(check)
	return rule
}

// ciCheckViolation is the first attribute rule check breaks, with the attribute it holds to blame
// and that attribute's value as the rules read it, and three "" when it breaks none or carries no
// CI selector. `ci_test` and `ci_config` need a target and `ci_config` names no ci; a target
// excludes `ci_check` and names one absolute Bazel test target; a `ci_check` names a run that can
// prove a check (contracts.SelfDependentCheck); and a check CI proves carries no run, takes `when`
// before_merge and names its negative control. A dependent selector's own rule names it, and
// every other rule names the check's owning selector, `ci_target` where it carries one. The last
// rule of a check CI proves, that no result is recorded against it, is read from the database
// (CICheckRuleIn).
func ciCheckViolation(check CheckAttributes) (attribute, value, rule string) {
	if !carriesCISelector(check) {
		return "", "", ""
	}
	attribute, value = "ci_check", check.CICheck
	if check.CITarget != "" {
		attribute, value = "ci_target", check.CITarget
	}
	switch {
	case check.CITest != "" && check.CITarget == "":
		return "ci_test", check.CITest, ciTestRuleTarget
	case check.CIConfig != "" && check.CITarget == "":
		return "ci_config", check.CIConfig, ciConfigRuleTarget
	case check.CIConfig != "" && slices.Contains(strings.Fields(check.CIConfig), "ci"):
		return "ci_config", check.CIConfig, ciConfigRuleNames
	case check.CITarget != "" && check.CICheck != "":
		rule = ciTargetRuleExclusive
	case check.CITarget != "" && !citarget.ValidLabel(check.CITarget):
		rule = ciTargetRuleLabel
	case contracts.SelfDependentCheck(check.CICheck):
		rule = ciCheckRuleSelfDependent
	case check.Run != "":
		rule = ciCheckRuleRun
	case check.When != CheckWhenBeforeMerge && check.CITarget != "":
		rule = ciTargetRuleWhen
	case check.When != CheckWhenBeforeMerge:
		rule = ciCheckRuleWhen
	case check.NegativeControl == "":
		rule = ciCheckRuleNegativeControl
	default:
		return "", "", ""
	}
	return attribute, value, rule
}

// ciRepoRule validates repository applicability independently of how the check is proved.
// Both document writes and settlement use GitHub's repository grammar.
//
// Every Dispatch process and daemon reader must preserve ordinary `ci_repo` scope before a
// release enables its creation.
func ciRepoRule(check CheckAttributes) string {
	if !carriesCIRepo(check) {
		return ""
	}
	if _, _, err := refs.SplitGitHubRepo(check.CIRepo); err != nil {
		return ciRepoRuleRepository
	}
	return ""
}

// CICheckRuleIn is the first rule check, the check block blockID of the document artifactID,
// breaks, read as a check carrying a CI selector, and "" when it breaks none: the attribute rules
// of CICheckRule, then that no result is recorded against it, read through q (the pool, or the
// transaction of the write that asks) only when the attribute rules leave that to decide
// (ciCheckRecorded). Settlement's repair of what a browser leaves (reconcileCICheckBlocks) and the
// refusal of a result against a check CI proves come here; a document write's refusal makes the
// attribute rules apart, before any check that reads the database (refuseCICheckText), and reads
// the last one afterwards (refuseCICheckBlocks).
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
// document artifactID, read through q: the last rule of a check CI proves, the one the database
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

// ErrInvalidCICheck refuses a write that leaves a check block breaking a rule of a check carrying a
// CI selector (CICheckRuleIn), a write that introduces a `ci_check` naming ci-ok (ciCheckRuleCIOK),
// or the repository rule of `ci_repo` (ciRepoRule). It names the block, the rule, and the
// attribute whose rule the block breaks with its value: the selector ciCheckViolation blames for a
// rule of a check CI proves, `ci_repo` for a rule of `ci_repo`. It is the caller's to fix, never a
// schema refusal.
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
// written: its id, `ci_check`, `ci_target`, `ci_test`, `ci_config`, `ci_repo`, run, `when`,
// negative control, surface, subject and program, of which the selectors, `ci_repo`, subject and
// program are "" where the block names none, and a blank or space-only `ci_config` is "" too, and
// `serves`, the references it names in its order (the parse splits the attribute's text at each
// space, pmdoc.ParseBlockPointerValue). The rules read it through CheckAttributesOf and
// CheckAttributesOfBlock, the write refusals and settlement's repair among them, and the results
// routes serve it. It reads an absent mark and an empty one alike, so the carry of an approval
// reads whether a block holds each mark by the attribute's presence instead (checkMarksOf).
// It also splits `branches` with strings.Fields, keeping the entries as written. The results
// comparison parses their scope once; attribute and approval readers need no parsed branch map.
func CheckBlockOf(node *pmdoc.Node) displaymodel.CheckBlock {
	var check displaymodel.CheckBlock
	check.BlockID = node.ID()
	view := pmdoc.CheckOf(node)
	check.CICheck, _ = view.CICheck()
	check.CIRepo, _ = view.CIRepo()
	check.CITarget, _ = view.CITarget()
	check.CITest, _ = view.CITest()
	if config, _ := view.CIConfig(); strings.TrimSpace(config) != "" {
		check.CIConfig = config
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
	if branches, present := view.Branches(); present {
		check.Branches = strings.Fields(branches)
	}
	// The results read served a blank `when` as before_merge before ci_check existed, so the
	// served block keeps that default. It is the served shape, not the rules' reading.
	if check.When == "" {
		check.When = CheckWhenBeforeMerge
	}
	return check
}

// introducedCICheck is a check block carrying a CI selector or `ci_repo` that a write introduces:
// its id, its attributes as the rules read them, and held, the `ci_check` the tree before the write
// held on a check block under its id, trimmed ("" for none).
type introducedCICheck struct {
	blockID string
	check   CheckAttributes
	held    string
}

// introducedCIChecks is every check block of nodes carrying a CI selector or `ci_repo` that a write
// introduces, in document order (checkBlockNodes): a block is introduced when prior, the tree
// before the write, holds no check block under its id, or one whose selectors, `ci_repo`, run,
// `when` or negative control differ; a nil prior (a new document, or one outside the schema) holds
// none. A block carrying `ci_repo`, `ci_test` or `ci_config` and neither `ci_check` nor `ci_target`
// is among them, so the rules judge it. So an edit elsewhere in the document never meets a block
// another writer left broken: a browser's write never comes to the rules, and settlement repairs
// what it leaves. The prior tree is walked only if nodes contains a block carrying a CI selector
// or `ci_repo`.
func introducedCIChecks(nodes []*pmdoc.Node, prior *pmdoc.Node) []introducedCICheck {
	var introduced []introducedCICheck
	var held map[string]CheckAttributes
	for _, node := range nodes {
		block := CheckBlockOf(node)
		check := CheckAttributesOfBlock(block)
		if !carriesCISelector(check) && !carriesCIRepo(check) {
			continue
		}
		if held == nil {
			held = heldCheckAttributes(prior)
		}
		before, ok := held[block.BlockID]
		if ok && before.ruled() == check.ruled() {
			continue
		}
		introduced = append(introduced, introducedCICheck{blockID: block.BlockID, check: check, held: before.CICheck})
	}
	return introduced
}

// heldCheckAttributes is the attributes of each check block of prior, by its id, as the rules read
// them; a nil prior holds none.
func heldCheckAttributes(prior *pmdoc.Node) map[string]CheckAttributes {
	held := map[string]CheckAttributes{}
	for _, before := range checkBlockNodes(prior) {
		earlier := CheckBlockOf(before)
		held[earlier.BlockID] = CheckAttributesOfBlock(earlier)
	}
	return held
}

// refuseCICheckText refuses a write whose introduced check blocks (introducedCIChecks: those it
// introduces carrying a CI selector or `ci_repo`, over the tree before it) hold one that breaks a
// rule that reads its attributes alone, naming the first such block in document order
// (ErrInvalidCICheck). Each block is held to the attribute rules of a check CI proves
// (ciCheckViolation), then to the refusal of a `ci_check` naming ci-ok that the tree before held
// not on it (introducesCIOK), then to the repository rule of `ci_repo` (ciRepoRule). It reads
// nothing but those blocks, so every write runs it among its checks of the text alone, before any
// check that reads the database: a new document's seed in seedRendering, which a markdown round
// trip asked for a new document's refusals shares, and applyLive and a rebuild from markdown ahead
// of refuseBlockPointers. A write finds its introduced blocks once, for this and for
// refuseCICheckBlocks.
func refuseCICheckText(introduced []introducedCICheck) error {
	for _, block := range introduced {
		attribute, value, rule := ciCheckViolation(block.check)
		if rule == "" && introducesCIOK(block.check, block.held) {
			attribute, value, rule = "ci_check", block.check.CICheck, ciCheckRuleCIOK
		}
		if rule != "" {
			return &ErrInvalidCICheck{BlockID: block.blockID, Attribute: attribute, Value: value, Rule: rule}
		}
		if rule := ciRepoRule(block.check); rule != "" {
			return &ErrInvalidCICheck{BlockID: block.blockID, Attribute: "ci_repo", Value: block.check.CIRepo, Rule: rule}
		}
	}
	return nil
}

// refuseCICheckBlocks refuses a write to artifactID whose introduced check blocks
// (introducedCIChecks) hold one CI proves (CarriesCICheck) with a recorded result, the last rule
// of a check CI proves, naming the first such block in document order and its owning selector
// (ErrInvalidCICheck). A block carrying no `ci_check` and no `ci_target` is no check CI proves, so
// this reads nothing for it. The other rules were held already, before every check that reads the
// database (refuseCICheckText). Whether a result is recorded is read in the write's transaction.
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
			attribute, value := "ci_check", block.check.CICheck
			if block.check.CITarget != "" {
				attribute, value = "ci_target", block.check.CITarget
			}
			return &ErrInvalidCICheck{BlockID: block.blockID, Attribute: attribute, Value: value, Rule: ciCheckRuleRecorded}
		}
	}
	return nil
}

// reconcileCICheckBlocks repairs invalid CI derivation and repository applicability independently.
// A broken CI selector removes every selector (`ci_check`, `ci_target`, `ci_test`, `ci_config`)
// without deleting valid repository applicability. An invalid repository is removed too. Each
// repaired block emits block.invalid at the settled version. Recorded results are read only for a
// check CI proves whose attribute rules hold. A ci_check that keeps the rules and names ci-ok is
// removed where the document's newest version written before
// contracts.CIOKEvidenceEnd did not hold it on the block (ciOKBaseline, introducesCIOK): a
// browser's write of one is refused as a document write's is (refuseCICheckText), and a check
// that carried it before ci-ok stopped proving checks keeps it. The baseline is that version and
// not the latest one, since other writers store the live room as a version without this repair
// (a document edit's snapshot, a comment's anchor), and a browser's check they stored would read as
// held. Where that version's text does not read back, settlement cannot tell such a check from one
// the document held, leaves every ci_check naming ci-ok as it is, and logs so to logger.
func (r *settlementReconciliation) reconcileCICheckBlocks(
	ctx context.Context,
	tx pgx.Tx,
	logger *slog.Logger,
	artifactID string,
	owner artifactOwner,
	tree *pmdoc.Node,
	actor model.Actor,
) error {
	var held map[string]CheckAttributes
	heldRead, heldReadable := false, false
	for _, node := range checkBlockNodes(tree) {
		block := CheckBlockOf(node)
		check := CheckAttributesOfBlock(block)
		var rule string
		if carriesCISelector(check) {
			var err error
			if rule, err = CICheckRuleIn(ctx, tx, artifactID, block.BlockID, check); err != nil {
				return err
			}
			if rule == "" && contracts.NamesCIOK(check.CICheck) {
				if !heldRead {
					if held, heldReadable, err = ciOKBaseline(ctx, tx, artifactID); err != nil {
						return err
					}
					heldRead = true
					if !heldReadable {
						logger.Warn("dispatch: settlement leaves each ci_check naming ci-ok as it is: the document's newest version from before ci-ok stopped proving checks does not read back",
							"room", artifactID, "ci_ok_evidence_end", contracts.CIOKEvidenceEnd)
					}
				}
				if heldReadable && introducesCIOK(check, held[block.BlockID].CICheck) {
					rule = ciCheckRuleCIOK
				}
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

// ciOKBaseline is the check blocks of the newest version of artifactID written before
// contracts.CIOKEvidenceEnd, by block id as the rules read them, read through tx, and whether its
// text reads back: none, read back, where the document has no version from before then, so each
// ci_check naming ci-ok in it is one a write introduced.
func ciOKBaseline(ctx context.Context, tx pgx.Tx, artifactID string) (map[string]CheckAttributes, bool, error) {
	var markdown string
	err := tx.QueryRow(ctx, `
		select coalesce(markdown, '') from artifact_versions
		where artifact_id = $1::uuid and created_at < $2
		order by number desc limit 1
	`, artifactID, contracts.CIOKEvidenceEnd).Scan(&markdown)
	if errors.Is(err, pgx.ErrNoRows) {
		return map[string]CheckAttributes{}, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read document %s's newest version from before %s: %w", artifactID, contracts.CIOKEvidenceEnd.Format(time.RFC3339), err)
	}
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		return nil, false, nil
	}
	return heldCheckAttributes(tree), true, nil
}

// deleteJudgedCICheck removes broken CI derivation, every selector at once (`ci_check`,
// `ci_target`, `ci_test`, `ci_config`), keeping independently valid applicability. A peer's
// intervening edit is left for its own settlement.
func deleteJudgedCICheck(judged CheckAttributes) func(*pmdoc.Node) bool {
	clears := []func(pmdoc.CheckView) bool{pmdoc.CheckView.ClearCICheck, pmdoc.CheckView.ClearCITarget, pmdoc.CheckView.ClearCITest, pmdoc.CheckView.ClearCIConfig}
	if ciRepoRule(judged) != "" {
		clears = append(clears, pmdoc.CheckView.ClearCIRepo)
	}
	return deleteJudgedCheckAttributes(judged, clears...)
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
