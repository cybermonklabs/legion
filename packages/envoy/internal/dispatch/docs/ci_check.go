package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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
	ciCheckRuleRecorded        = "this check already holds a recorded result, so it does not become CI's; write a new check block under a new id and delete this one"
)

const ciCheckRuleCIOK = "ci_check names the job that runs the check, never ci-ok, which judges every job of a run and passes on a run that tested nothing"

func introducesCIOK(check CheckAttributes, held string) bool {
	return contracts.NamesCIOK(check.CICheck) && check.CICheck != held
}

const ciRepoRuleRepository = "ci_repo names one GitHub repository as owner/repo"

// CheckWhenBeforeMerge is the `when` a check proved by CI takes, and the default of a check that
// names none (pmdoc/schema/blocks.json).
const CheckWhenBeforeMerge = "before_merge"

// CheckAttributes is what a check block says of how it is proved: the attributes the rules read
// and the results write path judges, read as the rules read them: `ci_check`, `ci_repo`, run and
// negative control with the spaces around them trimmed, as the editor cannot show them, and a
// blank `when` as the default, before_merge. The five rules of a check CI proves read `ci_check`,
// run, `when` and negative control (CICheckRuleIn); ciRepoRule validates `ci_repo` independently.
// Subject and Program are the check's marks, what it reads and the
// deployed program it reads, trimmed as `ci_check` is; no rule reads them, and the results write
// path keeps them beside each result. A check block as the results read serves it (CheckBlockOf)
// keeps its `ci_check`, `ci_repo`, run, negative control and marks as written.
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

// CheckAttributesOf is the CheckAttributes the check block node holds.
func CheckAttributesOf(node *pmdoc.Node) CheckAttributes {
	return CheckAttributesOfBlock(CheckBlockOf(node))
}

// CheckAttributesOfBlock is the CheckAttributes of check, read as the rules read them: its
// `ci_check`, `ci_repo`, run, negative control and marks trimmed, and a blank `when` given the
// default. It is the one place the rules' reading is made, so they hold for any check block,
// whoever built it.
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

// CarriesCICheck reports whether check names a check run in `ci_check`. A blank value names none,
// as the editor hides an empty attribute, and a value of only spaces reads as blank.
func CarriesCICheck(check CheckAttributes) bool {
	return check.CICheck != ""
}

func carriesCIRepo(check CheckAttributes) bool {
	return check.CIRepo != ""
}

// CICheckRule is the first of the four attribute rules check breaks, read as a check carrying
// `ci_check` (CarriesCICheck), and "" when it breaks none: its `ci_check` names a run that can
// prove a check (contracts.SelfDependentCheck), it carries no run, its `when` is before_merge, and
// it names its negative control. The fifth rule, that no result is recorded against it, is read
// from the database (CICheckRuleIn).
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

// CICheckRuleIn is the first of the five rules check, the check block blockID of the document
// artifactID, breaks, read as a check carrying `ci_check` (CarriesCICheck), and "" when it breaks
// none: the four of CICheckRule, then that no result is recorded against it, read through q
// (the pool, or the transaction of the write that asks) only when the other four leave that to
// decide (ciCheckRecorded). Settlement's repair of what a browser leaves (reconcileCICheckBlocks)
// and the refusal of a result against a check CI proves come here; a document write's refusal
// makes the four rules apart, before any check that reads the database (refuseCICheckText), and
// reads the fifth afterwards (refuseCICheckBlocks).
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
		select exists(select 1 from check_results where check_artifact_id = $1::uuid and check_block_id = $2)
	`, artifactID, blockID).Scan(&recorded); err != nil {
		return false, fmt.Errorf("read whether check %s of document %s holds a result: %w", blockID, artifactID, err)
	}
	return recorded, nil
}

// ErrInvalidCICheck refuses a write that leaves a check block breaking one of the five rules of a
// check carrying `ci_check` (CICheckRuleIn), a write that introduces a `ci_check` naming ci-ok
// (ciCheckRuleCIOK), or the repository rule of `ci_repo` (ciRepoRule). It names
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
	baseline string,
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
					if held, heldReadable, err = ciOKBaseline(ctx, tx, baseline, artifactID); err != nil {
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

var ciOKBaselineQuery = `
		select coalesce(` + versions.TextOf("") + `, ''), coalesce(` + versions.SchemaVersionOf("") + `, 0) from artifact_versions
		where artifact_id = $1::uuid and created_at < $2
		order by number desc limit 1
	`

// ciOKBaselineBound bounds ciOKBaseline's read inside the settlement's transaction. The read walks
// the document's versions down artifact_versions' (artifact_id, number) key from the newest to the
// first written before contracts.CIOKEvidenceEnd, one heap row for each version written after it,
// so its cost grows with every version the document gains after that instant: at 0.687 ms a page
// read cold, a second reads about 1,450 of them. Unbounded, a document past that count would hold
// each settlement's transaction past its 5 s, and the settlement would roll back and run again for
// as long as the document lives.
const ciOKBaselineBound = time.Second

// The bound is in force before the read is parsed, as a try's lock_timeout is (store's rowTrySet),
// set in the read's savepoint and put back before it is released.
const (
	ciOKBaselineBoundSet     = `select set_config('dispatch.ci_ok_statement_timeout', current_setting('statement_timeout'), true), set_config('statement_timeout', $1, true)`
	ciOKBaselineBoundRestore = `select set_config('statement_timeout', current_setting('dispatch.ci_ok_statement_timeout'), true)`
)

// ciOKBaselineReadOf is s's read of a document's newest version from before
// contracts.CIOKEvidenceEnd: ciOKBaselineQuery, or the read a test set (ciOKBaselineRead).
func (s *Service) ciOKBaselineReadOf() string {
	if s.ciOKBaselineRead != "" {
		return s.ciOKBaselineRead
	}
	return ciOKBaselineQuery
}

// ciOKBaseline is the check blocks of the newest version of artifactID written before
// contracts.CIOKEvidenceEnd, by block id as the rules read them, read through tx by read, and
// whether its text reads back: none, read back, where the document has no version from before
// then, so each ci_check naming ci-ok in it is one a write introduced. The read runs in a
// savepoint under ciOKBaselineBound, or what is left of ctx's deadline where that is less; a read
// Postgres ends there rolls the savepoint back and answers that it does not read back. The text is
// admitted by the schema version the version declares before its parse (versions.Stored.Tree); a
// version this build does not admit reads back no more than one that does not parse.
func ciOKBaseline(ctx context.Context, tx pgx.Tx, read string, artifactID string) (map[string]CheckAttributes, bool, error) {
	bound := ciOKBaselineBound
	if deadline, ok := ctx.Deadline(); ok {
		bound = min(bound, time.Until(deadline))
	}
	if bound < time.Millisecond {
		return nil, false, nil
	}
	failed := func(err error) error {
		return fmt.Errorf("read document %s's newest version from before %s: %w", artifactID, contracts.CIOKEvidenceEnd.Format(time.RFC3339), err)
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return nil, false, failed(err)
	}
	defer savepoint.Rollback(ctx)
	if _, err := savepoint.Exec(ctx, ciOKBaselineBoundSet, strconv.FormatInt(bound.Milliseconds(), 10)); err != nil {
		return nil, false, failed(err)
	}
	var stored versions.Stored
	err = savepoint.QueryRow(ctx, read, artifactID, contracts.CIOKEvidenceEnd).Scan(&stored.Text, &stored.SchemaVersion)
	var pgErr *pgconn.PgError
	if ctx.Err() == nil && errors.As(err, &pgErr) && pgErr.Code == "57014" {
		if err := savepoint.Rollback(ctx); err != nil {
			return nil, false, failed(err)
		}
		return nil, false, nil
	}
	found := !errors.Is(err, pgx.ErrNoRows)
	if err != nil && found {
		return nil, false, failed(err)
	}
	if _, err := savepoint.Exec(ctx, ciOKBaselineBoundRestore); err != nil {
		return nil, false, failed(err)
	}
	if err := savepoint.Commit(ctx); err != nil {
		return nil, false, failed(err)
	}
	if !found {
		return map[string]CheckAttributes{}, true, nil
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
