package docs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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

// CheckWords are a check's words as a write or a read holds them: the block index's changed
// version that holds them, 0 where no indexed version holds them yet, the sum of their text, and
// their text, "" where the block index's text of Version stands for it.
type CheckWords struct {
	Version int
	SHA256  string
	Text    string
}

// CICheckRuleIn is the rule that a check carrying a ci_check breaks, or "": a rule of CICheckRule,
// or a result recorded by hand against the check's words as they stand, which words answers. A
// result is recorded against those words when the results read finds its words not moved from
// them (CheckWordsMemo), and where words answers no text sum every hand result counts. A result
// recorded against other words, such as the check's words from before its ci_check, is the
// check's history and breaks no rule.
func CICheckRuleIn(ctx context.Context, q store.Queryer, artifactID, blockID string, check CheckAttributes, words func() (CheckWords, error)) (string, error) {
	if rule := CICheckRule(check); rule != "" {
		return rule, nil
	}
	recorded, err := ciCheckRecorded(ctx, q, artifactID, blockID, words)
	if err != nil || !recorded {
		return "", err
	}
	return ciCheckRuleRecorded, nil
}

func ciCheckRecorded(ctx context.Context, q store.Queryer, artifactID, blockID string, words func() (CheckWords, error)) (bool, error) {
	rows, err := q.Query(ctx, `
		select distinct coalesce(check_version, 0), coalesce(check_sha256, '') from check_results
		where check_artifact_id = $1::uuid and check_block_id = $2 and not ci_absent
	`, artifactID, blockID)
	if err != nil {
		return false, fmt.Errorf("read the words that the results of check %s of document %s were recorded against: %w", blockID, artifactID, err)
	}
	stamps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (displaymodel.CheckResult, error) {
		var stamp displaymodel.CheckResult
		err := row.Scan(&stamp.CheckVersion, &stamp.CheckSHA256)
		return stamp, err
	})
	if err != nil {
		return false, fmt.Errorf("read the words that the results of check %s of document %s were recorded against: %w", blockID, artifactID, err)
	}
	if len(stamps) == 0 {
		return false, nil
	}
	now, err := words()
	if err != nil {
		return false, err
	}
	if now.SHA256 == "" {
		return true, nil
	}
	var memo CheckWordsMemo
	if now.Text != "" {
		memo.HoldWords(artifactID, blockID, now.Version, now.Text, now.Version == 0)
	}
	check := displaymodel.CheckBlock{ArtifactID: artifactID, BlockID: blockID, Version: now.Version, SHA256: now.SHA256}
	for index := range stamps {
		moved, err := memo.Moved(ctx, q, &check, &stamps[index])
		if err != nil {
			return false, err
		}
		if !moved {
			return true, nil
		}
	}
	return false, nil
}

type checkWords struct {
	tree     *pmdoc.Node
	markdown string
	offsets  []pmdoc.BlockOffset
	texts    map[string]string
	kept     map[string]int
	keptRead bool
}

func (w *checkWords) of(ctx context.Context, q store.Queryer, artifactID, blockID string) func() (CheckWords, error) {
	return func() (CheckWords, error) {
		if w.texts == nil {
			w.texts = map[string]string{}
			if markdown, offsets, err := pmdoc.RenderWithBlockOffsets(w.tree); err == nil {
				w.markdown, w.offsets = markdown, offsets
				for _, offset := range offsets {
					if _, held := w.texts[offset.ID]; offset.Type == "check" && !held {
						w.texts[offset.ID] = markdown[offset.From:offset.To]
					}
				}
			}
		}
		text, held := w.texts[blockID]
		if !held {
			return CheckWords{}, nil
		}
		now := CheckWords{SHA256: refs.BlockTextSum(text), Text: text}
		if err := q.QueryRow(ctx, `
			select coalesce((
				select changed_version from document_blocks where artifact_id = $1::uuid and block_id = $2 and text_sha256 = $3
			), 0)
		`, artifactID, blockID, now.SHA256).Scan(&now.Version); err != nil {
			return CheckWords{}, fmt.Errorf("read the version the block index holds check %s of document %s at: %w", blockID, artifactID, err)
		}
		if now.Version != 0 {
			return now, nil
		}
		if !w.keptRead {
			kept, err := refs.KeptVersions(ctx, q, artifactID, w.markdown, w.offsets, slices.Collect(maps.Keys(w.texts)))
			if err != nil {
				return CheckWords{}, err
			}
			w.kept, w.keptRead = kept, true
		}
		now.Version = w.kept[blockID]
		return now, nil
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

func rewordedCIChecks(nodes []*pmdoc.Node, prior *pmdoc.Node) []introducedCICheck {
	var reworded []introducedCICheck
	var held map[string]*pmdoc.Node
	for _, node := range nodes {
		check := CheckAttributesOf(node)
		if !CarriesCICheck(check) {
			continue
		}
		if held == nil {
			held = heldCheckNodes(prior)
		}
		before, ok := held[node.ID()]
		if !ok || CheckAttributesOf(before).ruled() != check.ruled() || sameWrittenWordsButBranches(before, node) {
			continue
		}
		reworded = append(reworded, introducedCICheck{blockID: node.ID(), check: check})
	}
	return reworded
}

func heldCheckNodes(prior *pmdoc.Node) map[string]*pmdoc.Node {
	held := map[string]*pmdoc.Node{}
	for _, before := range checkBlockNodes(prior) {
		held[before.ID()] = before
	}
	return held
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
	words := checkWords{tree: tree}
	for _, block := range introduced {
		if !CarriesCICheck(block.check) {
			continue
		}
		recorded, err := ciCheckRecorded(ctx, tx, artifactID, block.blockID, words.of(ctx, tx, artifactID, block.blockID))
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
	words := checkWords{tree: tree}
	for _, node := range checkBlockNodes(tree) {
		block := CheckBlockOf(node)
		check := CheckAttributesOfBlock(block)
		var rule string
		if CarriesCICheck(check) {
			var err error
			if rule, err = CICheckRuleIn(ctx, tx, artifactID, block.BlockID, check, words.of(ctx, tx, artifactID, block.BlockID)); err != nil {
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
		judge := r.repair
		if rule == ciCheckRuleRecorded {
			judge = r.repairJudgedWords
		}
		if judge(node, block.BlockID, repair(check)) {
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
