package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	ciCheckRuleSelfDependent   = "ci_check names merge-bot or merge-window, which proves no check: its run waits on the decision it would gate"
	ciCheckRuleRun             = "a check proved by CI carries no run"
	ciCheckRuleWhen            = "ci_check takes when of before_merge"
	ciCheckRuleNegativeControl = "a check proved by CI names its negative control"
	ciCheckRuleRecorded        = "this check already holds a recorded result, so it does not become CI's; write a new check block under a new id and delete this one"
)

const ciCheckRuleCIOK = "ci_check names the job that runs the check, never ci-ok, which judges every job of a run and passes on a run that tested nothing"

func introducesCIOK(check CheckAttributes, held string) bool {
	return contracts.NamesCIOK(check.CICheck) && check.CICheck != held
}

const ciRepoRuleRepository = "ci_repo names one GitHub repository as owner/repo"

const CheckWhenBeforeMerge = "before_merge"

type CheckAttributes struct {
	When            string
	Run             string
	NegativeControl string
	CICheck         string
	CIRepo          string
	Subject         string
	Program         string
}

func (check CheckAttributes) ruled() CheckAttributes {
	check.Subject, check.Program = "", ""
	return check
}

func CheckAttributesOf(node *pmdoc.Node) CheckAttributes {
	return CheckAttributesOfBlock(CheckBlockOf(node))
}

func CheckAttributesOfBlock(check displaymodel.CheckBlock) CheckAttributes {
	return CheckAttributes{
		When: check.When, Run: check.Run, NegativeControl: check.NegativeControl,
		CICheck: check.CICheck, CIRepo: check.CIRepo, Subject: check.Subject, Program: check.Program,
	}.Canonical()
}

func (check CheckAttributes) Canonical() CheckAttributes {
	when := strings.TrimSpace(check.When)
	if when == "" {
		when = CheckWhenBeforeMerge
	}
	return CheckAttributes{
		When:            when,
		Run:             strings.TrimSpace(check.Run),
		NegativeControl: strings.TrimSpace(check.NegativeControl),
		CICheck:         strings.TrimSpace(check.CICheck),
		CIRepo:          strings.TrimSpace(check.CIRepo),
		Subject:         strings.TrimSpace(check.Subject),
		Program:         strings.TrimSpace(check.Program),
	}
}

func CarriesCICheck(check CheckAttributes) bool {
	return check.CICheck != ""
}

func carriesCIRepo(check CheckAttributes) bool {
	return check.CIRepo != ""
}

func CICheckRule(check CheckAttributes) string {
	switch {
	case contracts.SelfDependentCheck(check.CICheck):
		return ciCheckRuleSelfDependent
	case check.Run != "":
		return ciCheckRuleRun
	case check.When != CheckWhenBeforeMerge:
		return ciCheckRuleWhen
	case check.NegativeControl == "":
		return ciCheckRuleNegativeControl
	}
	return ""
}

func ciRepoRule(check CheckAttributes) string {
	if !carriesCIRepo(check) {
		return ""
	}
	if _, _, err := refs.SplitGitHubRepo(check.CIRepo); err != nil {
		return ciRepoRuleRepository
	}
	return ""
}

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

func ciCheckRecorded(ctx context.Context, q store.Queryer, artifactID, blockID string) (bool, error) {
	var recorded bool
	if err := q.QueryRow(ctx, `
		select exists(select 1 from check_results where check_artifact_id is not distinct from nullif($1, '')::uuid and check_block_id = $2 and not ci_absent)
	`, artifactID, blockID).Scan(&recorded); err != nil {
		return false, fmt.Errorf("read whether check %s of document %s holds a result: %w", blockID, artifactID, err)
	}
	return recorded, nil
}

type ErrInvalidCICheck struct {
	BlockID   string
	Attribute string
	Value     string
	Rule      string
}

func (e *ErrInvalidCICheck) Error() string {
	return fmt.Sprintf("check %s (%s %q): %s", e.BlockID, e.Attribute, e.Value, e.Rule)
}

var ErrRequirementIsANode = errors.New("requirements and checks on this issue are nodes")

// Seed, edit and rebuild all check the rendered blocks in the owner's
// transaction. A previously stored block can still be removed or repaired.
func refuseNodeBlocks(ctx context.Context, tx pgx.Tx, artifactID string, prior *pmdoc.Node, offsets []pmdoc.BlockOffset) error {
	var held map[string]string
	for _, block := range offsets {
		if block.Type != "requirement" && block.Type != "check" {
			continue
		}
		if held == nil && prior != nil {
			held = make(map[string]string)
			pmdoc.Walk(prior, func(node *pmdoc.Node) bool {
				if node.Type == "requirement" || node.Type == "check" {
					held[node.ID()] = node.Type
				}
				return true
			})
		}
		if block.ID != "" && held[block.ID] == block.Type {
			continue
		}
		var marked bool
		if err := tx.QueryRow(ctx, `select exists (select from artifacts a where a.id=$1
			and `+graphstore.RequirementsAsNodesSQL("a.issue_key")+`)`, artifactID).Scan(&marked); err != nil {
			return err
		}
		if marked {
			return fmt.Errorf("%w. Use dispatch %s to add %s", ErrRequirementIsANode, block.Type, block.ID)
		}
		return nil
	}
	return nil
}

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

func CheckBlockOf(node *pmdoc.Node) displaymodel.CheckBlock {
	var check displaymodel.CheckBlock
	check.BlockID = node.ID()
	view := pmdoc.CheckOf(node)
	check.CICheck, _ = view.CICheck()
	check.CIRepo, _ = view.CIRepo()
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
	if check.When == "" {
		check.When = CheckWhenBeforeMerge
	}
	return check
}

type introducedCICheck struct {
	blockID string
	check   CheckAttributes
	held    string
}

func introducedCIChecks(nodes []*pmdoc.Node, prior *pmdoc.Node) []introducedCICheck {
	var introduced []introducedCICheck
	var held map[string]CheckAttributes
	for _, node := range nodes {
		block := CheckBlockOf(node)
		check := CheckAttributesOfBlock(block)
		if !CarriesCICheck(check) && !carriesCIRepo(check) {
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

func heldCheckAttributes(prior *pmdoc.Node) map[string]CheckAttributes {
	held := map[string]CheckAttributes{}
	for _, before := range checkBlockNodes(prior) {
		earlier := CheckBlockOf(before)
		held[earlier.BlockID] = CheckAttributesOfBlock(earlier)
	}
	return held
}

func ValidateNodeCheck(ctx context.Context, tx pgx.Tx, id, priorCI string, attrs CheckAttributes) error {
	changes := []introducedCICheck{{blockID: id, check: attrs.Canonical(), held: strings.TrimSpace(priorCI)}}
	if err := refuseCICheckText(changes); err != nil {
		return err
	}
	return refuseCICheckBlocks(ctx, tx, "", changes)
}

func refuseCICheckText(introduced []introducedCICheck) error {
	for _, block := range introduced {
		if CarriesCICheck(block.check) {
			rule := CICheckRule(block.check)
			if rule == "" && introducesCIOK(block.check, block.held) {
				rule = ciCheckRuleCIOK
			}
			if rule != "" {
				return &ErrInvalidCICheck{BlockID: block.blockID, Attribute: "ci_check", Value: block.check.CICheck, Rule: rule}
			}
		}
		if rule := ciRepoRule(block.check); rule != "" {
			return &ErrInvalidCICheck{BlockID: block.blockID, Attribute: "ci_repo", Value: block.check.CIRepo, Rule: rule}
		}
	}
	return nil
}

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
			return &ErrInvalidCICheck{BlockID: block.blockID, Attribute: "ci_check", Value: block.check.CICheck, Rule: ciCheckRuleRecorded}
		}
	}
	return nil
}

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
		if CarriesCICheck(check) {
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

func ciOKBaseline(ctx context.Context, tx pgx.Tx, artifactID string) (map[string]CheckAttributes, bool, error) {
	var stored versions.Stored
	err := tx.QueryRow(ctx, `
		select coalesce(`+versions.TextOf("")+`, ''), coalesce(`+versions.SchemaVersionOf("")+`, 0) from artifact_versions
		where artifact_id = $1::uuid and created_at < $2
		order by number desc limit 1
	`, artifactID, contracts.CIOKEvidenceEnd).Scan(&stored.Text, &stored.SchemaVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return map[string]CheckAttributes{}, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read document %s's newest version from before %s: %w", artifactID, contracts.CIOKEvidenceEnd.Format(time.RFC3339), err)
	}
	tree, err := stored.Tree()
	if err != nil {
		return nil, false, nil
	}
	return heldCheckAttributes(tree), true, nil
}

func deleteJudgedCICheck(judged CheckAttributes) func(*pmdoc.Node) bool {
	if ciRepoRule(judged) != "" {
		return deleteJudgedCheckAttributes(judged, pmdoc.CheckView.ClearCICheck, pmdoc.CheckView.ClearCIRepo)
	}
	return deleteJudgedCheckAttributes(judged, pmdoc.CheckView.ClearCICheck)
}

func deleteJudgedCIRepo(judged CheckAttributes) func(*pmdoc.Node) bool {
	return deleteJudgedCheckAttributes(judged, pmdoc.CheckView.ClearCIRepo)
}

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
