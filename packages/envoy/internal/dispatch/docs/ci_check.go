package docs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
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
	ciCheckRuleRecorded        = "a result recorded by hand against these same words makes this check ordinary, so it does not become CI's; change its words, and the results recorded before stay as its history"
)

const ciCheckRuleCIOK = "ci_check names the job that runs the check, never ci-ok, which judges every job of a run and passes on a run that tested nothing"

const stagingTargetPrefix = "bazel://"

// StagingTargetSelector reads the local Bazel target and optional test case from ci_check.
func StagingTargetSelector(value string) (label, test string, ok bool) {
	selector, found := strings.CutPrefix(strings.TrimSpace(value), stagingTargetPrefix)
	if !found {
		return "", "", false
	}
	local, test, hasCase := strings.Cut(selector, "#")
	pkg, target, named := strings.Cut(local, ":")
	if !named || target == "." || !fs.ValidPath(target) || strings.Contains(target, ":") ||
		!validStagingBazelPackage(pkg) || strings.IndexFunc(local, func(r rune) bool { return r <= ' ' || r == '\x7f' || r == '\\' }) >= 0 {
		return "", "", false
	}
	if hasCase && (test == "" || strings.TrimSpace(test) != test || strings.ContainsAny(test, "#\r\n")) {
		return "", "", false
	}
	return "//" + local, test, true
}

func validStagingBazelPackage(pkg string) bool {
	if pkg == "" {
		return true
	}
	if !fs.ValidPath(pkg) || strings.IndexFunc(pkg, func(r rune) bool { return r > '~' }) >= 0 {
		return false
	}
	for segment := range strings.SplitSeq(pkg, "/") {
		if strings.Trim(segment, ".") == "" {
			return false
		}
	}
	return true
}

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
	when := check.When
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
	case strings.HasPrefix(check.CICheck, stagingTargetPrefix):
		if _, _, ok := StagingTargetSelector(check.CICheck); !ok {
			return `a staging test takes ci_check="bazel://package:target" with an optional "#TestCase" suffix`
		}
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

// CICheckRuleIn is the rule that a check carrying a ci_check breaks, or "": a rule of CICheckRule,
// or a result recorded by hand against the check's words as they stand. words answers the sum of
// their text, in each spelling that it can be stored in. A result recorded against other words, such
// as the check's words from before its ci_check, is the check's history and breaks no rule.
func CICheckRuleIn(ctx context.Context, q store.Queryer, artifactID, blockID string, check CheckAttributes, words func() ([]string, error)) (string, error) {
	if rule := CICheckRule(check); rule != "" {
		return rule, nil
	}
	recorded, err := ciCheckRecorded(ctx, q, artifactID, blockID, words)
	if err != nil || !recorded {
		return "", err
	}
	return ciCheckRuleRecorded, nil
}

func ciCheckRecorded(ctx context.Context, q store.Queryer, artifactID, blockID string, words func() ([]string, error)) (bool, error) {
	var sums []string
	if err := q.QueryRow(ctx, `
		select coalesce(array_agg(distinct check_sha256), '{}') from check_results
		where check_artifact_id = $1::uuid and check_block_id = $2 and not ci_absent
	`, artifactID, blockID).Scan(&sums); err != nil {
		return false, fmt.Errorf("read the words that the results of check %s of document %s were recorded against: %w", blockID, artifactID, err)
	}
	if len(sums) == 0 {
		return false, nil
	}
	held, err := words()
	return slices.ContainsFunc(held, func(sum string) bool { return slices.Contains(sums, sum) }), err
}

type checkWords struct {
	tree  *pmdoc.Node
	codec doctext.Codec
	sums  map[string][]string
}

func (w *checkWords) of(ctx context.Context, blockID string) func() ([]string, error) {
	return func() ([]string, error) {
		if w.sums != nil {
			return w.sums[blockID], nil
		}
		sums := map[string][]string{}
		add := func(markdown string, offsets []pmdoc.BlockOffset) {
			held := map[string]bool{}
			for _, offset := range offsets {
				if offset.Type == "check" && !held[offset.ID] {
					held[offset.ID] = true
					sums[offset.ID] = append(sums[offset.ID], refs.BlockTextSum(markdown[offset.From:offset.To]))
				}
			}
		}
		if markdown, offsets, err := pmdoc.RenderWithBlockOffsets(w.tree); err == nil {
			add(markdown, offsets)
		}
		if w.codec.Writer() != doctext.Go().Writer() {
			writing, err := doctext.WriteShown(ctx, w.codec, doctext.Run{Blocks: w.tree.Children, Place: doctext.Whole})
			if failed := doctext.Unanswered(ctx, err); failed != nil {
				return nil, failed
			}
			add(writing.Markdown, writing.Offsets)
		}
		w.sums = sums
		return sums[blockID], nil
	}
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

func refuseCICheckBlocks(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node, introduced []introducedCICheck) error {
	words := checkWords{tree: tree, codec: doctext.Go()}
	for _, block := range introduced {
		if !CarriesCICheck(block.check) {
			continue
		}
		recorded, err := ciCheckRecorded(ctx, tx, artifactID, block.blockID, words.of(ctx, block.blockID))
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
	words := checkWords{tree: tree, codec: r.codec}
	for _, node := range checkBlockNodes(tree) {
		block := CheckBlockOf(node)
		check := CheckAttributesOfBlock(block)
		var rule string
		if CarriesCICheck(check) {
			var err error
			if rule, err = CICheckRuleIn(ctx, tx, artifactID, block.BlockID, check, words.of(ctx, block.BlockID)); err != nil {
				return err
			}
			if rule == "" && contracts.NamesCIOK(check.CICheck) {
				if !heldRead {
					if held, heldReadable, err = ciOKBaseline(ctx, tx, r.codec, artifactID); err != nil {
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
			r.events = append(r.events, settlementEvent{event: documentOwnerEvent(model.BlockInvalid, owner, artifactID, actor, model.BlockInvalidEventPayload{
				BlockID:     block.BlockID,
				Reason:      rule,
				DisturbedBy: actor,
				BlockType:   "check",
			})})
		}
	}
	return nil
}

func ciOKBaseline(ctx context.Context, tx pgx.Tx, codec doctext.Codec, artifactID string) (map[string]CheckAttributes, bool, error) {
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
	tree, err := stored.TreeWith(ctx, codec)
	if err != nil {
		return nil, false, doctext.Unanswered(ctx, err)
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
